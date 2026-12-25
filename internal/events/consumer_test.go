package events

import (
	"context"
	"strings"
	"testing"

	"github.com/mahadiul-hasan/ecommerce-notification-service/internal/email"
	"github.com/mahadiul-hasan/ecommerce-notification-service/internal/notify"
	"github.com/mahadiul-hasan/ecommerce-notification-service/internal/queue"
)

type recordingProvider struct{ sent []email.Message }

func (p *recordingProvider) Name() string { return "recording" }
func (p *recordingProvider) Send(_ context.Context, msg email.Message) error {
	p.sent = append(p.sent, msg)
	return nil
}

func TestUserRegisteredSendsVerificationEmail(t *testing.T) {
	provider := &recordingProvider{}
	q := queue.NewMemoryQueue()
	svc := notify.NewService(notify.NewMemoryStore(), q, provider, "no-reply@example.com")
	handler := NewHandler(svc, "https://shop.example.com")
	ctx := context.Background()

	err := handler.Handle(ctx, Event{
		Type: "user.registered",
		Payload: map[string]any{
			"user_id": "user-1", "email": "a@example.com",
			"name": "A", "verification_token": "tok-123",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Verification mail must be on the critical lane.
	if critical, normal := q.Depth(); critical != 1 || normal != 0 {
		t.Fatalf("queue depth critical=%d normal=%d, want 1/0", critical, normal)
	}
	if !svc.ProcessOne(ctx) {
		t.Fatal("nothing processed")
	}
	if len(provider.sent) != 1 {
		t.Fatalf("sent %d emails, want 1", len(provider.sent))
	}
	msg := provider.sent[0]
	if msg.To != "a@example.com" || !strings.Contains(msg.Text, "https://shop.example.com/verify-email?token=tok-123") {
		t.Fatalf("unexpected verification email: %+v", msg)
	}
}

func TestUnknownEventIgnored(t *testing.T) {
	svc := notify.NewService(notify.NewMemoryStore(), queue.NewMemoryQueue(), &recordingProvider{}, "no-reply@example.com")
	handler := NewHandler(svc, "https://shop.example.com")
	if err := handler.Handle(context.Background(), Event{Type: "something.else"}); err != nil {
		t.Fatalf("unknown event should be ignored, got %v", err)
	}
}
