package notify

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mahadiul-hasan/ecommerce-notification-service/internal/email"
	"github.com/mahadiul-hasan/ecommerce-notification-service/internal/queue"
)

// failingProvider always errors, to exercise retry + DLQ.
type failingProvider struct{ calls int }

func (p *failingProvider) Name() string { return "failing" }
func (p *failingProvider) Send(_ context.Context, _ email.Message) error {
	p.calls++
	return errors.New("provider down")
}

// okProvider records sent mail.
type okProvider struct{ sent []email.Message }

func (p *okProvider) Name() string { return "ok" }
func (p *okProvider) Send(_ context.Context, msg email.Message) error {
	p.sent = append(p.sent, msg)
	return nil
}

func TestEmailDelivered(t *testing.T) {
	provider := &okProvider{}
	svc := NewService(NewMemoryStore(), queue.NewMemoryQueue(), provider, "no-reply@example.com")
	ctx := context.Background()
	n, err := svc.EnqueueEmail(ctx, "user-1", "a@example.com", email.TemplateVerifyEmail,
		map[string]any{"Name": "A", "ActionURL": "https://example.com/verify?token=x"},
		queue.PriorityCritical)
	if err != nil {
		t.Fatal(err)
	}
	if !svc.ProcessOne(ctx) {
		t.Fatal("ProcessOne should process the queued message")
	}
	if len(provider.sent) != 1 || provider.sent[0].To != "a@example.com" {
		t.Fatalf("sent = %+v", provider.sent)
	}
	stored, _ := svc.store.GetNotification(ctx, n.ID)
	if stored.Status != StatusSent {
		t.Fatalf("status = %s, want sent", stored.Status)
	}
}

func TestRetryThenDLQThenRequeue(t *testing.T) {
	provider := &failingProvider{}
	store := NewMemoryStore()
	q := queue.NewMemoryQueue()
	svc := NewService(store, q, provider, "no-reply@example.com")
	// Fast-forward time so backoff delays are always due. Start far in
	// the past so scheduled retries are immediately due in real time.
	now := time.Now().Add(-100 * time.Hour)
	svc.now = func() time.Time { now = now.Add(2 * time.Hour); return now }

	ctx := context.Background()
	n, err := svc.EnqueueEmail(ctx, "user-1", "a@example.com", email.TemplateVerifyEmail,
		map[string]any{"Name": "A", "ActionURL": "https://example.com/verify"},
		queue.PriorityCritical)
	if err != nil {
		t.Fatal(err)
	}

	// 1 initial attempt + MaxRetries retries, all failing -> DLQ.
	for i := 0; i < 1+queue.MaxRetries; i++ {
		if !svc.ProcessOne(ctx) {
			t.Fatalf("attempt %d: nothing processed", i+1)
		}
	}
	if provider.calls != 1+queue.MaxRetries {
		t.Fatalf("provider calls = %d, want %d", provider.calls, 1+queue.MaxRetries)
	}
	stored, _ := store.GetNotification(ctx, n.ID)
	if stored.Status != StatusDLQ {
		t.Fatalf("status = %s, want dlq", stored.Status)
	}
	entries, _ := svc.ListDLQ(ctx, 10)
	if len(entries) != 1 || entries[0].NotificationID != n.ID {
		t.Fatalf("dlq entries = %+v", entries)
	}

	// Admin re-queue with a now-healthy provider delivers the mail.
	healthy := &okProvider{}
	svc.provider = healthy
	if err := svc.RequeueDLQ(ctx, entries[0].ID); err != nil {
		t.Fatal(err)
	}
	if !svc.ProcessOne(ctx) {
		t.Fatal("re-queued message not processed")
	}
	if len(healthy.sent) != 1 {
		t.Fatalf("healthy provider sent %d, want 1", len(healthy.sent))
	}
	stored, _ = store.GetNotification(ctx, n.ID)
	if stored.Status != StatusSent {
		t.Fatalf("status after requeue = %s, want sent", stored.Status)
	}
	// Re-queueing the same DLQ entry twice is rejected.
	if err := svc.RequeueDLQ(ctx, entries[0].ID); err == nil {
		t.Fatal("double re-queue should fail")
	}
}

func TestInAppNotification(t *testing.T) {
	svc := NewService(NewMemoryStore(), queue.NewMemoryQueue(), &okProvider{}, "no-reply@example.com")
	ctx := context.Background()
	if _, err := svc.EnqueueInApp(ctx, "user-9", "Order update", "Your order is shipped.", nil); err != nil {
		t.Fatal(err)
	}
	items, err := svc.ListInApp(ctx, "user-9", 10)
	if err != nil || len(items) != 1 || items[0].Status != StatusSent {
		t.Fatalf("in-app items = %+v, err=%v", items, err)
	}
}
