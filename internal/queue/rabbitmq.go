package queue

import "errors"

// NOTE: domain-event consumption from RabbitMQ is implemented in
// internal/events (exchange "platform.events"). This file is about the
// internal critical/normal work queue, which still runs in-process
// (MemoryQueue): notifications are persisted in the store and the
// queue only schedules delivery attempts, so a restart re-queues from
// the store in a future iteration. Moving this queue to RabbitMQ is
// deliberately deferred until the Postgres store lands, because retry
// state (attempts, DLQ) already lives in the store.
//
// Topology when it does move:
//   - exchange "notifications" (direct)
//   - queue "notifications.critical" bound with routing key "critical"
//   - queue "notifications.normal" bound with routing key "normal"
//   - queue "notifications.retry" with per-message TTL: messages wait
//     out their backoff here, then dead-letter back to "notifications"
//     with their original routing key (x-dead-letter-exchange)
//   - queue "notifications.dlq" for messages that exhausted retries
//
// Consumer then: prefetch 10, manual ack after successful delivery; on
// failure publish to the retry queue with the Backoff() delay as TTL
// and an incremented attempt header, then ack the original.
type RabbitMQQueue struct {
	URL string
}

var ErrNotWired = errors.New("rabbitmq work queue not wired yet; use MemoryQueue (event consumption is in internal/events)")

// NewRabbitMQQueue validates configuration; the adapter itself is not
// implemented yet (see package note above). Nothing calls this today.
func NewRabbitMQQueue(url string) (*RabbitMQQueue, error) {
	if url == "" {
		return nil, errors.New("RABBITMQ_URL is empty")
	}
	return &RabbitMQQueue{URL: url}, nil
}
