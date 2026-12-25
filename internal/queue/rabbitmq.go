package queue

import "errors"

// RabbitMQQueue is the production Queue adapter skeleton.
//
// Topology to declare on connect:
//   - exchange "notifications" (direct)
//   - queue "notifications.critical" (durable, x-max-priority optional)
//     bound with routing key "critical"
//   - queue "notifications.normal" bound with routing key "normal"
//   - queue "notifications.retry" with per-message TTL: messages wait
//     out their backoff here, then dead-letter back to "notifications"
//     with their original routing key (x-dead-letter-exchange)
//   - queue "notifications.dlq" for messages that exhausted retries;
//     the admin panel lists and re-queues from here (see notify.Service)
//
// Consumer: prefetch 10, manual ack after successful delivery; on
// failure publish to the retry queue with the Backoff() delay as TTL
// and an incremented attempt header, then ack the original.
//
// This skeleton intentionally has no amqp dependency yet; it is wired
// in when the platform's RabbitMQ instance lands (Phase 1 infra task).
type RabbitMQQueue struct {
	URL string
}

var ErrNotWired = errors.New("rabbitmq adapter not wired yet; use MemoryQueue for local dev")

// NewRabbitMQQueue validates configuration; connection setup is TODO.
func NewRabbitMQQueue(url string) (*RabbitMQQueue, error) {
	if url == "" {
		return nil, errors.New("RABBITMQ_URL is empty")
	}
	// TODO: dial, declare exchange/queues above, start consumer.
	return &RabbitMQQueue{URL: url}, nil
}
