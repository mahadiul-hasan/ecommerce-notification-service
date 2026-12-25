// Package events consumes domain events from other services and turns
// them into notifications. Transport is RabbitMQ (see rabbitmq.go:
// topic exchange "platform.events", routing key = event type); the
// handler logic here is transport-agnostic and unit tested directly
// without a broker.
//
// Envelope: {eventId, eventType, occurredAt, version, producer,
// payload} with camelCase payload keys per master/contracts/events/*.json.
// Legacy snake_case payload keys (user_id, verification_token, ...)
// are still accepted so older publishers keep working. The handler
// dedupes on eventId (in-memory, bounded) and also passes an
// idempotency key derived from the eventId into notify.Send, so a
// redelivery after a restart still cannot double-send.
package events

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/mahadiul-hasan/ecommerce-notification-service/internal/email"
	"github.com/mahadiul-hasan/ecommerce-notification-service/internal/notify"
	"github.com/mahadiul-hasan/ecommerce-notification-service/internal/queue"
)

// Event is one domain event envelope as published by another service.
type Event struct {
	EventID    string         `json:"eventId"`
	Type       string         `json:"eventType"`
	OccurredAt string         `json:"occurredAt"`
	Version    int            `json:"version"`
	Producer   string         `json:"producer"`
	Payload    map[string]any `json:"payload"`
}

// DecodeEvent parses one message body. It accepts the platform
// envelope and the legacy {type, payload} shape.
func DecodeEvent(body []byte) (Event, error) {
	var raw struct {
		Event
		LegacyType string `json:"type"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return Event{}, err
	}
	event := raw.Event
	if event.Type == "" {
		event.Type = raw.LegacyType
	}
	if event.Payload == nil {
		event.Payload = map[string]any{}
	}
	return event, nil
}

// Consumer is the transport contract. Implementations decode messages
// into Events and call Handler.Handle, acking only after Handle
// succeeds so events are never lost.
type Consumer interface {
	Run(ctx context.Context, handler *Handler) error
}

// Handler maps event types to notifications.
type Handler struct {
	svc        *notify.Service
	appBaseURL string

	mu   sync.Mutex
	seen map[string]bool
	// seenOrder bounds the dedupe set (FIFO eviction); durable dedupe
	// is the notification idempotency key, this is just the fast path.
	seenOrder []string
}

const maxSeenEventIDs = 10000

func NewHandler(svc *notify.Service, appBaseURL string) *Handler {
	return &Handler{
		svc: svc, appBaseURL: strings.TrimRight(appBaseURL, "/"),
		seen: make(map[string]bool),
	}
}

// str returns the first present string among keys (camelCase contract
// key first, legacy snake_case second).
func str(payload map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := payload[key].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// number reads a JSON number payload field (amounts are minor units).
func number(payload map[string]any, keys ...string) (int64, bool) {
	for _, key := range keys {
		if v, ok := payload[key].(float64); ok {
			return int64(v), true
		}
	}
	return 0, false
}

// formatMoney renders integer minor units as e.g. "BDT 1,234.50"
// (without thousands separators; currency is whatever the event says).
func formatMoney(amountMinor int64, currency string) string {
	if currency == "" {
		currency = "BDT"
	}
	sign := ""
	if amountMinor < 0 {
		sign = "-"
		amountMinor = -amountMinor
	}
	return fmt.Sprintf("%s%s %d.%02d", sign, currency, amountMinor/100, amountMinor%100)
}

func (h *Handler) alreadySeen(eventID string) bool {
	if eventID == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.seen[eventID]
}

// markSeen records an eventId after successful handling, so a failed
// delivery that the broker redelivers is processed again (the
// notification idempotency key prevents duplicates if the first
// attempt partly succeeded).
func (h *Handler) markSeen(eventID string) {
	if eventID == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.seen[eventID] {
		return
	}
	h.seen[eventID] = true
	h.seenOrder = append(h.seenOrder, eventID)
	if len(h.seenOrder) > maxSeenEventIDs {
		delete(h.seen, h.seenOrder[0])
		h.seenOrder = h.seenOrder[1:]
	}
}

// idempotencyKey derives a stable per-channel key from the event id so
// broker redelivery (even after this process restarts) cannot create
// a duplicate notification. Empty when the event has no id.
func idempotencyKey(event Event, suffix string) string {
	if event.EventID == "" {
		return ""
	}
	return "event:" + event.EventID + ":" + suffix
}

func nameOrDefault(payload map[string]any) string {
	if name := str(payload, "fullName", "name"); name != "" {
		return name
	}
	return "there"
}

// Handle processes one event. Unknown event types are ignored (nil) so
// new events from other services never break this consumer. A repeated
// eventId is also ignored (nil) — consumers must be idempotent.
func (h *Handler) Handle(ctx context.Context, event Event) error {
	if h.alreadySeen(event.EventID) {
		return nil
	}
	err := h.handle(ctx, event)
	if err == nil {
		h.markSeen(event.EventID)
	}
	return err
}

func (h *Handler) handle(ctx context.Context, event Event) error {
	p := event.Payload

	switch event.Type {
	case "user.registered":
		// Critical lane: the user is waiting on this email to activate.
		// NOTE: the master schema for user.registered does not yet
		// declare verificationToken; auth-service sends it anyway
		// because the link is useless without it (schema fix needed
		// in the master repo, reported separately).
		token := str(p, "verificationToken", "verification_token")
		actionURL := h.appBaseURL + "/verify-email"
		if token != "" {
			actionURL += "?token=" + token
		}
		_, err := h.svc.Send(ctx, notify.SendRequest{
			UserID: str(p, "userId", "user_id"), Email: str(p, "email"),
			Channel: notify.ChannelEmail, Priority: queue.PriorityCritical,
			TemplateKey: email.TemplateVerifyEmail,
			Data: map[string]any{
				"Name": nameOrDefault(p), "ActionURL": actionURL,
			},
			IdempotencyKey: idempotencyKey(event, "email"),
		})
		return err

	case "user.password_reset_requested":
		token := str(p, "resetToken", "reset_token", "verificationToken", "verification_token")
		actionURL := h.appBaseURL + "/reset-password"
		if token != "" {
			actionURL += "?token=" + token
		}
		_, err := h.svc.Send(ctx, notify.SendRequest{
			UserID: str(p, "userId", "user_id"), Email: str(p, "email"),
			Channel: notify.ChannelEmail, Priority: queue.PriorityCritical,
			TemplateKey: email.TemplatePasswordReset,
			Data: map[string]any{
				"Name": nameOrDefault(p), "ActionURL": actionURL,
			},
			IdempotencyKey: idempotencyKey(event, "email"),
		})
		return err

	case "order.placed":
		// Contract payload has no email/name, so this is in-app by
		// default; email is sent only when a publisher includes one.
		orderID := str(p, "orderId", "order_id")
		userID := str(p, "customerUserId", "userId", "user_id")
		amount := ""
		if total, ok := number(p, "grandTotalMinor", "grand_total_minor"); ok {
			amount = formatMoney(total, str(p, "currency"))
		}
		body := fmt.Sprintf("Your order %s has been placed.", orderID)
		if amount != "" {
			body = fmt.Sprintf("Your order %s has been placed. Total: %s.", orderID, amount)
		}
		if _, err := h.svc.Send(ctx, notify.SendRequest{
			UserID: userID, Channel: notify.ChannelInApp,
			Priority: queue.PriorityNormal, Title: "Order placed", Body: body,
			Data:           map[string]any{"order_id": orderID, "status": "pending"},
			IdempotencyKey: idempotencyKey(event, "in_app"),
		}); err != nil {
			return err
		}
		if to := str(p, "email"); to != "" {
			_, err := h.svc.Send(ctx, notify.SendRequest{
				UserID: userID, Email: to, Channel: notify.ChannelEmail,
				Priority: queue.PriorityNormal, TemplateKey: email.TemplateOrderPlaced,
				Data: map[string]any{
					"Name": nameOrDefault(p), "OrderID": orderID, "Amount": amount,
					"ActionURL": fmt.Sprintf("%s/orders/%s", h.appBaseURL, orderID),
				},
				IdempotencyKey: idempotencyKey(event, "email"),
			})
			return err
		}
		return nil

	case "payment.confirmed":
		orderID := str(p, "orderId", "order_id")
		userID := str(p, "customerUserId", "userId", "user_id")
		amount := ""
		if total, ok := number(p, "amountMinor", "amount_minor"); ok {
			amount = formatMoney(total, str(p, "currency"))
		}
		body := fmt.Sprintf("Payment confirmed for order %s.", orderID)
		if amount != "" {
			body = fmt.Sprintf("Payment of %s confirmed for order %s.", amount, orderID)
		}
		if _, err := h.svc.Send(ctx, notify.SendRequest{
			UserID: userID, Channel: notify.ChannelInApp,
			Priority: queue.PriorityNormal, Title: "Payment confirmed", Body: body,
			Data:           map[string]any{"order_id": orderID, "payment_id": str(p, "paymentId", "payment_id")},
			IdempotencyKey: idempotencyKey(event, "in_app"),
		}); err != nil {
			return err
		}
		if to := str(p, "email"); to != "" {
			_, err := h.svc.Send(ctx, notify.SendRequest{
				UserID: userID, Email: to, Channel: notify.ChannelEmail,
				Priority: queue.PriorityNormal, TemplateKey: email.TemplatePaymentConfirm,
				Data: map[string]any{
					"Name": nameOrDefault(p), "OrderID": orderID, "Amount": amount,
					"ActionURL": fmt.Sprintf("%s/orders/%s", h.appBaseURL, orderID),
				},
				IdempotencyKey: idempotencyKey(event, "email"),
			})
			return err
		}
		return nil

	case "order.status_changed":
		orderID := str(p, "orderId", "order_id")
		userID := str(p, "customerUserId", "userId", "user_id")
		status := str(p, "newStatus", "status")
		if _, err := h.svc.Send(ctx, notify.SendRequest{
			UserID: userID, Channel: notify.ChannelInApp,
			Priority: queue.PriorityNormal, Title: "Order update",
			Body:           fmt.Sprintf("Your order %s is now %s.", orderID, status),
			Data:           map[string]any{"order_id": orderID, "status": status},
			IdempotencyKey: idempotencyKey(event, "in_app"),
		}); err != nil {
			return err
		}
		// Contract payload has no email; send only when present.
		if to := str(p, "email"); to != "" {
			storeName := str(p, "storeName", "store_name")
			if storeName == "" {
				storeName = "the store"
			}
			_, err := h.svc.Send(ctx, notify.SendRequest{
				UserID: userID, Email: to, Channel: notify.ChannelEmail,
				Priority: queue.PriorityNormal, TemplateKey: email.TemplateOrderUpdate,
				Data: map[string]any{
					"Name": nameOrDefault(p), "OrderID": orderID,
					"Status": status, "StoreName": storeName,
					"ActionURL": fmt.Sprintf("%s/orders/%s", h.appBaseURL, orderID),
				},
				IdempotencyKey: idempotencyKey(event, "email"),
			})
			return err
		}
		return nil

	case "notification.requested":
		// Direct request contract (master/contracts/events/
		// notification.requested.json): channel/priority/templateKey.
		channel := notify.Channel(str(p, "channel"))
		priority := queue.PriorityNormal
		if str(p, "priority") == "critical" {
			priority = queue.PriorityCritical
		}
		data := map[string]any{}
		if raw, ok := p["data"].(map[string]any); ok {
			data = raw
		}
		key := str(p, "idempotencyKey", "idempotency_key")
		if key == "" {
			key = idempotencyKey(event, string(channel))
		}
		_, err := h.svc.Send(ctx, notify.SendRequest{
			UserID: str(p, "userId", "user_id"), Email: str(p, "email"),
			Channel: channel, Priority: priority,
			TemplateKey: str(p, "templateKey", "template_key"),
			Data:        data, IdempotencyKey: key,
		})
		return err

	default:
		return nil
	}
}
