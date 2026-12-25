// Package events consumes domain events from other services and turns
// them into notifications. Transport is RabbitMQ (or Kafka) in
// production; the handler logic here is transport-agnostic and unit
// tested directly.
package events

import (
	"context"
	"fmt"

	"github.com/mahadiul-hasan/notification-service/internal/email"
	"github.com/mahadiul-hasan/notification-service/internal/notify"
	"github.com/mahadiul-hasan/notification-service/internal/queue"
)

// Event is one domain event as published by another service.
// Payload keys are snake_case, matching the publishers.
type Event struct {
	Type    string         `json:"type"`
	Payload map[string]any `json:"payload"`
}

// Consumer is the transport contract (RabbitMQ/Kafka adapter).
// Implementations decode messages into Events and call Handler.Handle,
// acking only after Handle succeeds so events are never lost.
type Consumer interface {
	Run(ctx context.Context, handler *Handler) error
}

// Handler maps event types to notifications.
type Handler struct {
	svc        *notify.Service
	appBaseURL string
}

func NewHandler(svc *notify.Service, appBaseURL string) *Handler {
	return &Handler{svc: svc, appBaseURL: appBaseURL}
}

func str(payload map[string]any, key string) string {
	if v, ok := payload[key].(string); ok {
		return v
	}
	return ""
}

// Handle processes one event. Unknown event types are ignored (nil) so
// new events from other services never break this consumer.
func (h *Handler) Handle(ctx context.Context, event Event) error {
	switch event.Type {
	case "user.registered":
		// Critical lane: the user is waiting on this email to activate.
		token := str(event.Payload, "verification_token")
		_, err := h.svc.EnqueueEmail(ctx,
			str(event.Payload, "user_id"),
			str(event.Payload, "email"),
			email.TemplateVerifyEmail,
			map[string]any{
				"Name":      str(event.Payload, "name"),
				"ActionURL": fmt.Sprintf("%s/verify-email?token=%s", h.appBaseURL, token),
			},
			queue.PriorityCritical,
		)
		return err

	case "user.password_reset_requested":
		token := str(event.Payload, "reset_token")
		_, err := h.svc.EnqueueEmail(ctx,
			str(event.Payload, "user_id"),
			str(event.Payload, "email"),
			email.TemplatePasswordReset,
			map[string]any{
				"Name":      str(event.Payload, "name"),
				"ActionURL": fmt.Sprintf("%s/reset-password?token=%s", h.appBaseURL, token),
			},
			queue.PriorityCritical,
		)
		return err

	case "order.status_changed":
		// Normal lane: email + in-app notification.
		orderID := str(event.Payload, "order_id")
		status := str(event.Payload, "status")
		if _, err := h.svc.EnqueueEmail(ctx,
			str(event.Payload, "user_id"),
			str(event.Payload, "email"),
			email.TemplateOrderUpdate,
			map[string]any{
				"Name":      str(event.Payload, "name"),
				"OrderID":   orderID,
				"Status":    status,
				"StoreName": str(event.Payload, "store_name"),
				"ActionURL": fmt.Sprintf("%s/orders/%s", h.appBaseURL, orderID),
			},
			queue.PriorityNormal,
		); err != nil {
			return err
		}
		_, err := h.svc.EnqueueInApp(ctx,
			str(event.Payload, "user_id"),
			"Order update",
			fmt.Sprintf("Your order %s is now %s.", orderID, status),
			map[string]any{"order_id": orderID, "status": status},
		)
		return err

	default:
		return nil
	}
}

// RabbitMQConsumer is the production transport skeleton.
//
// TODO(phase-1 wiring): dial RABBITMQ_URL, declare exchange "events"
// (topic), queue "notification-service.events" bound to
// "user.registered", "user.password_reset_requested",
// "order.status_changed"; consume with manual ack, decode JSON into
// Event, call handler.Handle, ack on success / nack-requeue on error
// (with a poison-message guard after N redeliveries).
type RabbitMQConsumer struct{ URL string }

func (c *RabbitMQConsumer) Run(_ context.Context, _ *Handler) error {
	return queue.ErrNotWired
}
