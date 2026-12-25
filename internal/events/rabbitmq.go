package events

import (
	"context"
	"log"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

// RabbitMQ topology for domain-event consumption. The internal
// critical/normal work queue stays in-process (internal/queue); this
// consumer only turns broker events into notifications.
const (
	// Exchange is the shared topic exchange; routing key = event type.
	Exchange = "platform.events"
	// QueueName is this service's durable subscription queue.
	QueueName = "notification-service.events"
)

// RoutingKeys are the event types this service subscribes to.
var RoutingKeys = []string{
	"user.registered",
	"user.password_reset_requested",
	"order.placed",
	"payment.confirmed",
	"order.status_changed",
	"notification.requested",
}

// RabbitMQConsumer is the production transport. Run reconnects with a
// fixed delay until ctx is cancelled, so a broker restart does not
// kill the service. It is only started when RABBITMQ_URL is set.
//
// Ack policy: manual ack after Handler.Handle succeeds. Malformed
// JSON is acked and dropped (poison message; redelivering it can never
// succeed). A handler error on first delivery nacks with requeue; on
// redelivery it nacks without requeue (poison guard) and logs — the
// eventId idempotency in the handler makes the retry safe.
type RabbitMQConsumer struct {
	URL string
	// ReconnectDelay between connection attempts (default 5s).
	ReconnectDelay time.Duration
}

func (c *RabbitMQConsumer) Run(ctx context.Context, handler *Handler) error {
	delay := c.ReconnectDelay
	if delay <= 0 {
		delay = 5 * time.Second
	}
	for {
		err := c.consumeOnce(ctx, handler)
		if ctx.Err() != nil {
			return nil
		}
		log.Printf("events: rabbitmq consumer stopped (%v); reconnecting in %s", err, delay)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
	}
}

func (c *RabbitMQConsumer) consumeOnce(ctx context.Context, handler *Handler) error {
	conn, err := amqp.Dial(c.URL)
	if err != nil {
		return err
	}
	defer conn.Close()

	ch, err := conn.Channel()
	if err != nil {
		return err
	}
	defer ch.Close()

	if err := ch.ExchangeDeclare(Exchange, "topic", true, false, false, false, nil); err != nil {
		return err
	}
	if _, err := ch.QueueDeclare(QueueName, true, false, false, false, nil); err != nil {
		return err
	}
	for _, key := range RoutingKeys {
		if err := ch.QueueBind(QueueName, key, Exchange, false, nil); err != nil {
			return err
		}
	}
	if err := ch.Qos(10, 0, false); err != nil {
		return err
	}
	deliveries, err := ch.Consume(QueueName, "notification-service", false, false, false, false, nil)
	if err != nil {
		return err
	}
	log.Printf("events: consuming %v from exchange %s queue %s", RoutingKeys, Exchange, QueueName)

	// Closing the connection unblocks the deliveries loop on shutdown.
	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()

	for delivery := range deliveries {
		event, err := DecodeEvent(delivery.Body)
		if err != nil {
			log.Printf("events: dropping malformed message (routing key %s): %v", delivery.RoutingKey, err)
			_ = delivery.Ack(false)
			continue
		}
		if event.Type == "" {
			event.Type = delivery.RoutingKey
		}
		if err := handler.Handle(ctx, event); err != nil {
			if delivery.Redelivered {
				log.Printf("events: dropping %s after redelivery failure: %v", event.Type, err)
				_ = delivery.Nack(false, false)
			} else {
				log.Printf("events: handling %s failed, requeueing once: %v", event.Type, err)
				_ = delivery.Nack(false, true)
			}
			continue
		}
		_ = delivery.Ack(false)
	}
	return ctx.Err()
}
