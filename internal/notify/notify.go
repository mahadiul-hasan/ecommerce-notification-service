// Package notify is the core of the notification service: it accepts
// notification requests, queues them by priority, delivers them
// (email or in-app), retries failures with exponential backoff, and
// dead-letters messages that exhaust retries for admin re-queue.
package notify

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/mahadiul-hasan/ecommerce-notification-service/internal/email"
	"github.com/mahadiul-hasan/ecommerce-notification-service/internal/queue"
)

// Channel is how a notification is delivered.
type Channel string

const (
	ChannelEmail Channel = "email"
	ChannelInApp Channel = "in_app"
	// ChannelPush exists in the proto contract but has no provider yet;
	// Send rejects it with ErrUnsupportedChannel instead of queueing a
	// notification that can never be delivered.
	ChannelPush Channel = "push"
)

var (
	ErrNotFound            = errors.New("notification not found")
	ErrIdempotencyConflict = errors.New("idempotency key already used")
	ErrUnsupportedChannel  = errors.New("unsupported notification channel")
	ErrInvalidRequest      = errors.New("invalid notification request")
)

// Status is the lifecycle state of a notification.
type Status string

const (
	StatusQueued Status = "queued"
	StatusSent   Status = "sent"
	StatusFailed Status = "failed" // retrying
	StatusDLQ    Status = "dlq"    // retries exhausted
	StatusRead   Status = "read"   // in-app, read by the user
)

// Notification is one notification (email or in-app) for one user.
type Notification struct {
	ID        string
	UserID    string
	Channel   Channel
	Template  string         // email template name (email channel)
	ToEmail   string         // recipient (email channel)
	Title     string         // in-app title
	Body      string         // in-app body
	Data      map[string]any // template data
	Priority  queue.Priority
	Status    Status
	Attempts  int
	LastError string
	// IdempotencyKey (optional, caller-supplied): a second Send with
	// the same key returns the original notification, no duplicate.
	IdempotencyKey string
	CreatedAt      time.Time
	SentAt         *time.Time
	ReadAt         *time.Time
}

// DLQEntry is a dead-lettered notification awaiting admin action.
type DLQEntry struct {
	ID             string
	NotificationID string
	Reason         string
	Attempts       int
	FailedAt       time.Time
	RequeuedAt     *time.Time
}

// Store persists notifications and DLQ entries. Production: Postgres
// (see migrations). All queries parameterized ($1, $2, ...).
type Store interface {
	// CreateNotification must return ErrIdempotencyConflict when a
	// non-empty IdempotencyKey already exists.
	CreateNotification(ctx context.Context, n *Notification) error
	GetNotification(ctx context.Context, id string) (*Notification, error)
	GetNotificationByIdempotencyKey(ctx context.Context, key string) (*Notification, error)
	UpdateNotification(ctx context.Context, n *Notification) error
	ListInApp(ctx context.Context, userID string, limit int) ([]*Notification, error)
	// ListInAppPage is ListInApp with unread filtering + pagination;
	// total counts all matching rows before limit/offset.
	ListInAppPage(ctx context.Context, userID string, unreadOnly bool, limit, offset int) (items []*Notification, total int, err error)
	CountUnreadInApp(ctx context.Context, userID string) (int, error)
	MarkAllInAppRead(ctx context.Context, userID string, now time.Time) (int, error)
	CreateDLQEntry(ctx context.Context, e *DLQEntry) error
	GetDLQEntry(ctx context.Context, id string) (*DLQEntry, error)
	ListDLQ(ctx context.Context, limit int) ([]*DLQEntry, error)
	MarkDLQRequeued(ctx context.Context, id string, now time.Time) error
}

// Service wires the queue, store, and email provider together.
type Service struct {
	store    Store
	queue    queue.Queue
	provider email.Provider
	from     string
	now      func() time.Time
}

func NewService(store Store, q queue.Queue, provider email.Provider, from string) *Service {
	return &Service{store: store, queue: q, provider: provider, from: from, now: time.Now}
}

func newID() string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

// EnqueueEmail queues a templated email. Critical priority is for
// verification/OTP/password-reset mail; everything else is normal.
func (s *Service) EnqueueEmail(ctx context.Context, userID, toEmail, template string, data map[string]any, priority queue.Priority) (*Notification, error) {
	return s.enqueueEmail(ctx, userID, toEmail, template, data, priority, "")
}

func (s *Service) enqueueEmail(ctx context.Context, userID, toEmail, template string, data map[string]any, priority queue.Priority, idempotencyKey string) (*Notification, error) {
	n := &Notification{
		ID: newID(), UserID: userID, Channel: ChannelEmail,
		Template: email.NormalizeTemplate(template), ToEmail: toEmail, Data: data,
		Priority: priority, Status: StatusQueued, CreatedAt: s.now(),
		IdempotencyKey: idempotencyKey,
	}
	if err := s.store.CreateNotification(ctx, n); err != nil {
		if errors.Is(err, ErrIdempotencyConflict) && idempotencyKey != "" {
			return s.store.GetNotificationByIdempotencyKey(ctx, idempotencyKey)
		}
		return nil, err
	}
	err := s.queue.Enqueue(ctx, &queue.Message{
		ID: newID(), NotificationID: n.ID, Priority: priority,
		NextAttemptAt: s.now(), CreatedAt: s.now(),
	})
	return n, err
}

// EnqueueInApp creates an in-app notification (shown in the user's
// notification bell). Delivery is just persistence, so it is marked
// sent immediately; the queue is not involved.
func (s *Service) EnqueueInApp(ctx context.Context, userID, title, body string, data map[string]any) (*Notification, error) {
	return s.enqueueInApp(ctx, userID, title, body, data, queue.PriorityNormal, "")
}

func (s *Service) enqueueInApp(ctx context.Context, userID, title, body string, data map[string]any, priority queue.Priority, idempotencyKey string) (*Notification, error) {
	now := s.now()
	n := &Notification{
		ID: newID(), UserID: userID, Channel: ChannelInApp,
		Title: title, Body: body, Data: data,
		Priority: priority, Status: StatusSent,
		CreatedAt: now, SentAt: &now, IdempotencyKey: idempotencyKey,
	}
	if err := s.store.CreateNotification(ctx, n); err != nil {
		if errors.Is(err, ErrIdempotencyConflict) && idempotencyKey != "" {
			return s.store.GetNotificationByIdempotencyKey(ctx, idempotencyKey)
		}
		return nil, err
	}
	return n, nil
}

// SendRequest is the transport-agnostic form of the proto
// SendNotificationRequest (also used by the event consumer).
type SendRequest struct {
	UserID         string
	Email          string // required for the email channel
	Channel        Channel
	Priority       queue.Priority
	TemplateKey    string // email template, or in-app fallback title
	Title          string // in-app; falls back to Data["title"], then TemplateKey
	Body           string // in-app; falls back to Data["body"]
	Data           map[string]any
	IdempotencyKey string
}

// Send validates and queues/persists one notification. A repeated
// IdempotencyKey returns the original notification unchanged.
func (s *Service) Send(ctx context.Context, req SendRequest) (*Notification, error) {
	if req.UserID == "" {
		return nil, fmt.Errorf("%w: user_id is required", ErrInvalidRequest)
	}
	if req.IdempotencyKey != "" {
		if existing, err := s.store.GetNotificationByIdempotencyKey(ctx, req.IdempotencyKey); err == nil {
			return existing, nil
		}
	}
	switch req.Channel {
	case ChannelEmail:
		if req.Email == "" || req.TemplateKey == "" {
			return nil, fmt.Errorf("%w: email channel requires email and template_key", ErrInvalidRequest)
		}
		return s.enqueueEmail(ctx, req.UserID, req.Email, req.TemplateKey, req.Data, req.Priority, req.IdempotencyKey)
	case ChannelInApp:
		title := req.Title
		if title == "" {
			title, _ = req.Data["title"].(string)
		}
		if title == "" {
			title = req.TemplateKey
		}
		body := req.Body
		if body == "" {
			body, _ = req.Data["body"].(string)
		}
		if title == "" {
			return nil, fmt.Errorf("%w: in_app channel requires a title (data.title or template_key)", ErrInvalidRequest)
		}
		return s.enqueueInApp(ctx, req.UserID, title, body, req.Data, req.Priority, req.IdempotencyKey)
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedChannel, req.Channel)
	}
}

// GetForUser returns one notification only if it belongs to the user;
// another user's notification looks exactly like a missing one.
func (s *Service) GetForUser(ctx context.Context, userID, notificationID string) (*Notification, error) {
	n, err := s.store.GetNotification(ctx, notificationID)
	if err != nil || n.UserID != userID {
		return nil, ErrNotFound
	}
	return n, nil
}

// ListInAppPage returns one page of a user's in-app notifications,
// newest first, plus the total matching count.
func (s *Service) ListInAppPage(ctx context.Context, userID string, unreadOnly bool, page, pageSize int) ([]*Notification, int, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 10
	}
	if pageSize > 100 {
		pageSize = 100
	}
	return s.store.ListInAppPage(ctx, userID, unreadOnly, pageSize, (page-1)*pageSize)
}

// MarkAsRead marks one in-app notification read (idempotent).
func (s *Service) MarkAsRead(ctx context.Context, userID, notificationID string) error {
	n, err := s.GetForUser(ctx, userID, notificationID)
	if err != nil {
		return err
	}
	if n.Channel != ChannelInApp || n.Status == StatusRead {
		return nil
	}
	now := s.now()
	n.Status = StatusRead
	n.ReadAt = &now
	return s.store.UpdateNotification(ctx, n)
}

// MarkAllAsRead marks every unread in-app notification of the user read.
func (s *Service) MarkAllAsRead(ctx context.Context, userID string) error {
	_, err := s.store.MarkAllInAppRead(ctx, userID, s.now())
	return err
}

// UnreadCount counts the user's unread in-app notifications.
func (s *Service) UnreadCount(ctx context.Context, userID string) (int, error) {
	return s.store.CountUnreadInApp(ctx, userID)
}

// ProcessOne dequeues and delivers a single message. It returns false
// when ctx is cancelled. On delivery failure it schedules the next
// retry with backoff, or dead-letters after queue.MaxRetries.
func (s *Service) ProcessOne(ctx context.Context) bool {
	msg, err := s.queue.Dequeue(ctx)
	if err != nil {
		return false
	}
	n, err := s.store.GetNotification(ctx, msg.NotificationID)
	if err != nil {
		return true // notification vanished; drop the message
	}
	if err := s.deliver(ctx, n); err != nil {
		s.handleFailure(ctx, msg, n, err)
		return true
	}
	now := s.now()
	n.Status = StatusSent
	n.SentAt = &now
	n.Attempts = msg.Attempts + 1
	_ = s.store.UpdateNotification(ctx, n)
	return true
}

func (s *Service) deliver(ctx context.Context, n *Notification) error {
	switch n.Channel {
	case ChannelEmail:
		rendered, err := email.Render(n.Template, n.Data)
		if err != nil {
			return err
		}
		return s.provider.Send(ctx, email.Message{
			From: s.from, To: n.ToEmail,
			Subject: rendered.Subject, HTML: rendered.HTML, Text: rendered.Text,
		})
	case ChannelInApp:
		return nil // persistence is delivery
	default:
		return fmt.Errorf("unknown channel %q", n.Channel)
	}
}

func (s *Service) handleFailure(ctx context.Context, msg *queue.Message, n *Notification, cause error) {
	msg.Attempts++
	n.Attempts = msg.Attempts
	n.LastError = cause.Error()
	if delay, ok := queue.Backoff(msg.Attempts); ok {
		n.Status = StatusFailed
		_ = s.store.UpdateNotification(ctx, n)
		msg.NextAttemptAt = s.now().Add(delay)
		_ = s.queue.Enqueue(ctx, msg) // retry later, same lane
		return
	}
	// Retries exhausted: dead-letter for admin inspection/re-queue.
	n.Status = StatusDLQ
	_ = s.store.UpdateNotification(ctx, n)
	_ = s.store.CreateDLQEntry(ctx, &DLQEntry{
		ID: newID(), NotificationID: n.ID,
		Reason: cause.Error(), Attempts: msg.Attempts, FailedAt: s.now(),
	})
}

// RunWorker processes messages until ctx is cancelled.
func (s *Service) RunWorker(ctx context.Context) {
	for s.ProcessOne(ctx) {
	}
}

// RequeueDLQ is the admin action: put a dead-lettered notification back
// on its queue lane with a fresh attempt budget.
func (s *Service) RequeueDLQ(ctx context.Context, dlqEntryID string) error {
	entry, err := s.store.GetDLQEntry(ctx, dlqEntryID)
	if err != nil {
		return err
	}
	if entry.RequeuedAt != nil {
		return errors.New("dlq entry already re-queued")
	}
	n, err := s.store.GetNotification(ctx, entry.NotificationID)
	if err != nil {
		return err
	}
	n.Status = StatusQueued
	n.Attempts = 0
	n.LastError = ""
	if err := s.store.UpdateNotification(ctx, n); err != nil {
		return err
	}
	if err := s.store.MarkDLQRequeued(ctx, entry.ID, s.now()); err != nil {
		return err
	}
	return s.queue.Enqueue(ctx, &queue.Message{
		ID: newID(), NotificationID: n.ID, Priority: n.Priority,
		NextAttemptAt: s.now(), CreatedAt: s.now(),
	})
}

// ListDLQ returns recent dead-letter entries for the admin panel.
func (s *Service) ListDLQ(ctx context.Context, limit int) ([]*DLQEntry, error) {
	return s.store.ListDLQ(ctx, limit)
}

// ListInApp returns a user's in-app notifications, newest first.
func (s *Service) ListInApp(ctx context.Context, userID string, limit int) ([]*Notification, error) {
	return s.store.ListInApp(ctx, userID, limit)
}

// --- In-memory store (local dev + tests) ---

type MemoryStore struct {
	mu            sync.Mutex
	notifications map[string]*Notification
	dlq           map[string]*DLQEntry
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		notifications: make(map[string]*Notification),
		dlq:           make(map[string]*DLQEntry),
	}
}

func cloneNotification(n *Notification) *Notification {
	c := *n
	if n.Data != nil {
		c.Data = make(map[string]any, len(n.Data))
		for k, v := range n.Data {
			c.Data[k] = v
		}
	}
	return &c
}
func cloneDLQ(e *DLQEntry) *DLQEntry { c := *e; return &c }

func (m *MemoryStore) CreateNotification(_ context.Context, n *Notification) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n.IdempotencyKey != "" {
		for _, existing := range m.notifications {
			if existing.IdempotencyKey == n.IdempotencyKey {
				return ErrIdempotencyConflict
			}
		}
	}
	m.notifications[n.ID] = cloneNotification(n)
	return nil
}

func (m *MemoryStore) GetNotificationByIdempotencyKey(_ context.Context, key string) (*Notification, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, n := range m.notifications {
		if n.IdempotencyKey == key && key != "" {
			return cloneNotification(n), nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) GetNotification(_ context.Context, id string) (*Notification, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, ok := m.notifications[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneNotification(n), nil
}

func (m *MemoryStore) UpdateNotification(_ context.Context, n *Notification) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.notifications[n.ID] = cloneNotification(n)
	return nil
}

func (m *MemoryStore) ListInApp(_ context.Context, userID string, limit int) ([]*Notification, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Notification
	for _, n := range m.notifications {
		if n.UserID == userID && n.Channel == ChannelInApp {
			out = append(out, cloneNotification(n))
		}
	}
	sortNewestFirst(out)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) CreateDLQEntry(_ context.Context, e *DLQEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dlq[e.ID] = cloneDLQ(e)
	return nil
}

func (m *MemoryStore) GetDLQEntry(_ context.Context, id string) (*DLQEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.dlq[id]
	if !ok {
		return nil, errors.New("dlq entry not found")
	}
	return cloneDLQ(e), nil
}

func (m *MemoryStore) ListDLQ(_ context.Context, limit int) ([]*DLQEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*DLQEntry
	for _, e := range m.dlq {
		out = append(out, cloneDLQ(e))
	}
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j].FailedAt.After(out[i].FailedAt) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) MarkDLQRequeued(_ context.Context, id string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.dlq[id]
	if !ok {
		return errors.New("dlq entry not found")
	}
	e.RequeuedAt = &now
	return nil
}

func sortNewestFirst(ns []*Notification) {
	for i := 0; i < len(ns); i++ {
		for j := i + 1; j < len(ns); j++ {
			if ns[j].CreatedAt.After(ns[i].CreatedAt) {
				ns[i], ns[j] = ns[j], ns[i]
			}
		}
	}
}

func (m *MemoryStore) ListInAppPage(_ context.Context, userID string, unreadOnly bool, limit, offset int) ([]*Notification, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var all []*Notification
	for _, n := range m.notifications {
		if n.UserID != userID || n.Channel != ChannelInApp {
			continue
		}
		if unreadOnly && n.Status == StatusRead {
			continue
		}
		all = append(all, cloneNotification(n))
	}
	sortNewestFirst(all)
	total := len(all)
	if offset > total {
		offset = total
	}
	all = all[offset:]
	if limit > 0 && len(all) > limit {
		all = all[:limit]
	}
	return all, total, nil
}

func (m *MemoryStore) CountUnreadInApp(_ context.Context, userID string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	for _, n := range m.notifications {
		if n.UserID == userID && n.Channel == ChannelInApp && n.Status != StatusRead {
			count++
		}
	}
	return count, nil
}

func (m *MemoryStore) MarkAllInAppRead(_ context.Context, userID string, now time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	for _, n := range m.notifications {
		if n.UserID == userID && n.Channel == ChannelInApp && n.Status != StatusRead {
			n.Status = StatusRead
			readAt := now
			n.ReadAt = &readAt
			count++
		}
	}
	return count, nil
}
