// Package queue defines the two-lane work queue used by the
// notification service:
//
//   - Critical lane: verification emails, OTPs, password resets.
//     Always drained before the normal lane — a user waiting on a
//     verification email must never sit behind marketing mail.
//   - Normal lane: order updates, promotions, digests.
//
// Failed deliveries retry with exponential backoff
// (5s -> 30s -> 2m -> 10m -> 1h, max 5 attempts) and then land in the
// dead-letter queue (DLQ) for admin inspection and re-queue.
package queue

import (
	"context"
	"sync"
	"time"
)

// Priority is the queue lane.
type Priority int

const (
	PriorityNormal Priority = iota
	PriorityCritical
)

func (p Priority) String() string {
	if p == PriorityCritical {
		return "critical"
	}
	return "normal"
}

// MaxRetries is the maximum number of retries after the first failed
// attempt before a message is dead-lettered (so up to 6 sends total,
// with the five backoff delays below between them).
const MaxRetries = 5

// BackoffSchedule is the delay before each retry:
// after attempt 1 fails wait 5s, then 30s, 2m, 10m, 1h.
var BackoffSchedule = []time.Duration{
	5 * time.Second,
	30 * time.Second,
	2 * time.Minute,
	10 * time.Minute,
	1 * time.Hour,
}

// Backoff returns the delay before the next attempt, given how many
// attempts have already failed. ok=false means retries are exhausted
// and the message belongs in the DLQ.
func Backoff(failedAttempts int) (delay time.Duration, ok bool) {
	if failedAttempts < 1 || failedAttempts > MaxRetries {
		return 0, false
	}
	if failedAttempts-1 < len(BackoffSchedule) {
		return BackoffSchedule[failedAttempts-1], true
	}
	return BackoffSchedule[len(BackoffSchedule)-1], true
}

// Message is one unit of notification work.
type Message struct {
	ID             string
	NotificationID string
	Priority       Priority
	Attempts       int // failed attempts so far
	NextAttemptAt  time.Time
	CreatedAt      time.Time
}

// Queue is the queue contract. Production implementation: RabbitMQ with
// two queues (notifications.critical, notifications.normal), a delayed
// retry exchange (x-delayed-message or TTL + dead-letter routing), and
// notifications.dlq. See rabbitmq.go.
type Queue interface {
	Enqueue(ctx context.Context, msg *Message) error
	// Dequeue blocks until a due message is available (critical lane
	// first) or ctx is cancelled.
	Dequeue(ctx context.Context) (*Message, error)
	// Depth reports queued counts per lane (for /readyz and metrics).
	Depth() (critical, normal int)
}

// MemoryQueue is a goroutine-safe in-memory Queue for local development
// and tests. Delayed (retry) messages become visible at NextAttemptAt.
type MemoryQueue struct {
	mu       sync.Mutex
	critical []*Message
	normal   []*Message
	notify   chan struct{}
	now      func() time.Time
}

func NewMemoryQueue() *MemoryQueue {
	return &MemoryQueue{notify: make(chan struct{}, 1), now: time.Now}
}

func (q *MemoryQueue) Enqueue(_ context.Context, msg *Message) error {
	q.mu.Lock()
	if msg.Priority == PriorityCritical {
		q.critical = append(q.critical, msg)
	} else {
		q.normal = append(q.normal, msg)
	}
	q.mu.Unlock()
	select {
	case q.notify <- struct{}{}:
	default:
	}
	return nil
}

// popDue removes and returns the first due message from a lane.
func popDue(lane *[]*Message, now time.Time) *Message {
	for i, msg := range *lane {
		if !msg.NextAttemptAt.After(now) {
			*lane = append((*lane)[:i], (*lane)[i+1:]...)
			return msg
		}
	}
	return nil
}

func (q *MemoryQueue) Dequeue(ctx context.Context) (*Message, error) {
	for {
		q.mu.Lock()
		now := q.now()
		// Critical lane always wins over normal.
		if msg := popDue(&q.critical, now); msg != nil {
			q.mu.Unlock()
			return msg, nil
		}
		if msg := popDue(&q.normal, now); msg != nil {
			q.mu.Unlock()
			return msg, nil
		}
		q.mu.Unlock()

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-q.notify:
		case <-time.After(200 * time.Millisecond):
			// Re-check for delayed retries becoming due.
		}
	}
}

func (q *MemoryQueue) Depth() (critical, normal int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.critical), len(q.normal)
}
