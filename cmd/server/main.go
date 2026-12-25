// Command server runs notification-service: queue workers delivering
// email/in-app notifications, plus a small HTTP API for health checks
// and admin DLQ inspection/re-queue.
package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/mahadiul-hasan/notification-service/internal/email"
	"github.com/mahadiul-hasan/notification-service/internal/events"
	"github.com/mahadiul-hasan/notification-service/internal/notify"
	"github.com/mahadiul-hasan/notification-service/internal/queue"
)

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func providerFromEnv() email.Provider {
	switch env("EMAIL_PROVIDER", "log") {
	case "resend":
		return &email.ResendProvider{APIKey: os.Getenv("RESEND_API_KEY")}
	case "brevo":
		return &email.BrevoProvider{APIKey: os.Getenv("BREVO_API_KEY")}
	case "ses":
		return &email.SESProvider{Region: env("AWS_REGION", "us-east-1")}
	default:
		return email.LogProvider{}
	}
}

func main() {
	// In-memory queue/store for local dev. Production wiring swaps in
	// RabbitMQ (queue.RabbitMQQueue) and the Postgres store; the
	// service layer does not change.
	q := queue.NewMemoryQueue()
	store := notify.NewMemoryStore()
	provider := providerFromEnv()
	svc := notify.NewService(store, q, provider, env("EMAIL_FROM", "no-reply@example.com"))
	handler := events.NewHandler(svc, env("APP_BASE_URL", "http://localhost:3000"))
	_ = handler // consumed by RabbitMQConsumer once wired; see internal/events

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Two workers: the queue itself guarantees critical-lane priority.
	for i := 0; i < 2; i++ {
		go svc.RunWorker(ctx)
	}
	log.Printf("notification workers started (email provider: %s)", provider.Name())

	mux := http.NewServeMux()
	health := func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
	mux.HandleFunc("GET /healthz", health)
	mux.HandleFunc("GET /health", health)
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		critical, normal := q.Depth()
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "ready", "queue_critical": critical, "queue_normal": normal,
		})
	})
	// Admin DLQ endpoints (gateway restricts these to admin roles).
	mux.HandleFunc("GET /admin/dlq", func(w http.ResponseWriter, r *http.Request) {
		entries, err := svc.ListDLQ(r.Context(), 50)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
			return
		}
		if entries == nil {
			entries = []*notify.DLQEntry{}
		}
		writeJSON(w, http.StatusOK, entries)
	})
	mux.HandleFunc("POST /admin/dlq/{id}/requeue", func(w http.ResponseWriter, r *http.Request) {
		if err := svc.RequeueDLQ(r.Context(), r.PathValue("id")); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "re-queued"})
	})
	// A user's in-app notifications (gateway authenticates the user).
	mux.HandleFunc("GET /users/{id}/notifications", func(w http.ResponseWriter, r *http.Request) {
		items, err := svc.ListInApp(r.Context(), r.PathValue("id"), 50)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
			return
		}
		if items == nil {
			items = []*notify.Notification{}
		}
		writeJSON(w, http.StatusOK, items)
	})

	server := &http.Server{
		Addr:              ":" + env("HEALTH_PORT", env("HTTP_PORT", "8085")),
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		log.Printf("notification-service listening on %s", server.Addr)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("http server: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	cancel()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Printf("shutdown: %v", err)
	}
	log.Print("notification-service stopped")
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
