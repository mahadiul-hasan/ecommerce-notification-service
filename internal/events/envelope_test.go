package events

import (
	"context"
	"strings"
	"testing"

	"github.com/mahadiul-hasan/ecommerce-notification-service/internal/notify"
	"github.com/mahadiul-hasan/ecommerce-notification-service/internal/queue"
)

func newTestHandler() (*Handler, *notify.Service, *queue.MemoryQueue, *recordingProvider) {
	provider := &recordingProvider{}
	q := queue.NewMemoryQueue()
	svc := notify.NewService(notify.NewMemoryStore(), q, provider, "no-reply@example.com")
	return NewHandler(svc, "https://shop.example.com"), svc, q, provider
}

func TestDecodeEnvelopeAndUserRegisteredCritical(t *testing.T) {
	handler, svc, q, provider := newTestHandler()
	body := []byte(`{
		"eventId": "11111111-1111-4111-8111-111111111111",
		"eventType": "user.registered",
		"occurredAt": "2026-12-25T12:00:00Z",
		"version": 1,
		"producer": "auth-service",
		"payload": {"userId": "u1", "email": "a@example.com", "fullName": "A",
			"role": "customer", "verificationToken": "tok-9"}
	}`)
	event, err := DecodeEvent(body)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := handler.Handle(ctx, event); err != nil {
		t.Fatal(err)
	}
	if critical, normal := q.Depth(); critical != 1 || normal != 0 {
		t.Fatalf("queue depth critical=%d normal=%d, want 1/0", critical, normal)
	}
	// Redelivery of the same eventId is a no-op (dedupe).
	if err := handler.Handle(ctx, event); err != nil {
		t.Fatal(err)
	}
	if critical, _ := q.Depth(); critical != 1 {
		t.Fatalf("duplicate event queued again, critical=%d", critical)
	}
	if !svc.ProcessOne(ctx) || len(provider.sent) != 1 {
		t.Fatalf("sent=%+v", provider.sent)
	}
	if !strings.Contains(provider.sent[0].Text, "https://shop.example.com/verify-email?token=tok-9") {
		t.Fatalf("verification email = %+v", provider.sent[0])
	}
}

func TestOrderAndPaymentEventsCreateInApp(t *testing.T) {
	handler, svc, _, _ := newTestHandler()
	ctx := context.Background()

	events := []Event{
		{EventID: "e1", Type: "order.placed", Version: 1, Payload: map[string]any{
			"orderId": "o1", "customerUserId": "u1", "storeId": "s1",
			"grandTotalMinor": float64(123450), "currency": "BDT",
			"paymentMethodCode": "cod",
		}},
		{EventID: "e2", Type: "payment.confirmed", Version: 1, Payload: map[string]any{
			"paymentId": "p1", "orderId": "o1", "customerUserId": "u1",
			"amountMinor": float64(123450), "currency": "BDT", "methodCode": "cod",
		}},
		{EventID: "e3", Type: "order.status_changed", Version: 1, Payload: map[string]any{
			"orderId": "o1", "customerUserId": "u1", "storeId": "s1",
			"previousStatus": "pending", "newStatus": "shipped",
		}},
	}
	for _, event := range events {
		if err := handler.Handle(ctx, event); err != nil {
			t.Fatalf("%s: %v", event.Type, err)
		}
	}
	items, err := svc.ListInApp(ctx, "u1", 10)
	if err != nil || len(items) != 3 {
		t.Fatalf("in-app items=%d err=%v", len(items), err)
	}
	bodies := map[string]bool{}
	for _, item := range items {
		bodies[item.Body] = true
	}
	for _, want := range []string{
		"Your order o1 has been placed. Total: BDT 1234.50.",
		"Payment of BDT 1234.50 confirmed for order o1.",
		"Your order o1 is now shipped.",
	} {
		if !bodies[want] {
			t.Fatalf("missing in-app body %q in %v", want, bodies)
		}
	}
	if count, _ := svc.UnreadCount(ctx, "u1"); count != 3 {
		t.Fatalf("unread=%d, want 3", count)
	}
}

func TestNotificationRequestedEvent(t *testing.T) {
	handler, svc, q, _ := newTestHandler()
	ctx := context.Background()
	err := handler.Handle(ctx, Event{
		EventID: "e9", Type: "notification.requested", Version: 1,
		Payload: map[string]any{
			"userId": "u2", "email": "b@example.com", "channel": "email",
			"priority": "critical", "templateKey": "auth.password_reset",
			"idempotencyKey": "reset-1",
			"data":           map[string]any{"Name": "B", "ActionURL": "https://shop.example.com/reset-password?token=t"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if critical, _ := q.Depth(); critical != 1 {
		t.Fatalf("critical=%d, want 1", critical)
	}
	_ = svc
}
