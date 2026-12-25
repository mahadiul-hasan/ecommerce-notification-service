package queue

import (
	"context"
	"testing"
	"time"
)

func TestBackoffSchedule(t *testing.T) {
	want := []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute, 10 * time.Minute, 1 * time.Hour}
	for failed := 1; failed <= MaxRetries; failed++ {
		delay, ok := Backoff(failed)
		if !ok || delay != want[failed-1] {
			t.Errorf("Backoff(%d) = %v,%v want %v,true", failed, delay, ok, want[failed-1])
		}
	}
	if _, ok := Backoff(MaxRetries + 1); ok {
		t.Error("Backoff beyond max retries should report exhausted (DLQ)")
	}
	if _, ok := Backoff(0); ok {
		t.Error("Backoff(0) should not schedule a retry")
	}
}

func TestCriticalLaneDrainsFirst(t *testing.T) {
	q := NewMemoryQueue()
	ctx := context.Background()
	now := time.Now()
	// Normal enqueued first, critical second — critical must come out first.
	_ = q.Enqueue(ctx, &Message{ID: "normal-1", Priority: PriorityNormal, NextAttemptAt: now})
	_ = q.Enqueue(ctx, &Message{ID: "critical-1", Priority: PriorityCritical, NextAttemptAt: now})
	_ = q.Enqueue(ctx, &Message{ID: "normal-2", Priority: PriorityNormal, NextAttemptAt: now})

	first, err := q.Dequeue(ctx)
	if err != nil || first.ID != "critical-1" {
		t.Fatalf("first dequeue = %v, %v; want critical-1", first, err)
	}
	second, _ := q.Dequeue(ctx)
	if second.ID != "normal-1" {
		t.Fatalf("second dequeue = %s; want normal-1 (FIFO within lane)", second.ID)
	}
	if c, n := q.Depth(); c != 0 || n != 1 {
		t.Fatalf("depth = %d critical, %d normal; want 0,1", c, n)
	}
}

func TestDelayedMessageNotDueYet(t *testing.T) {
	q := NewMemoryQueue()
	now := time.Now()
	q.now = func() time.Time { return now }
	_ = q.Enqueue(context.Background(), &Message{
		ID: "retry", Priority: PriorityCritical, NextAttemptAt: now.Add(time.Hour),
	})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := q.Dequeue(ctx); err == nil {
		t.Fatal("delayed retry message should not be dequeued before its time")
	}
	// Advance the clock past the delay: now it is due.
	q.now = func() time.Time { return now.Add(2 * time.Hour) }
	msg, err := q.Dequeue(context.Background())
	if err != nil || msg.ID != "retry" {
		t.Fatalf("dequeue after delay = %v, %v", msg, err)
	}
}
