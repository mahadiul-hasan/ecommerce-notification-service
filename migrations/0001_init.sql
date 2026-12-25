-- Notification service schema. All application queries against these
-- tables are parameterized ($1, $2, ...).

CREATE TABLE IF NOT EXISTS notifications (
    id         TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL,
    channel    TEXT NOT NULL CHECK (channel IN ('email','in_app')),
    template   TEXT NOT NULL DEFAULT '',      -- email template name
    to_email   TEXT NOT NULL DEFAULT '',
    title      TEXT NOT NULL DEFAULT '',      -- in-app
    body       TEXT NOT NULL DEFAULT '',      -- in-app
    data       JSONB NOT NULL DEFAULT '{}',   -- template data
    priority   TEXT NOT NULL DEFAULT 'normal'
               CHECK (priority IN ('critical','normal')),
    status     TEXT NOT NULL DEFAULT 'queued'
               CHECK (status IN ('queued','sent','failed','dlq','read')),
    attempts   INT NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    sent_at    TIMESTAMPTZ,
    read_at    TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_notifications_user_inapp
    ON notifications (user_id, created_at DESC) WHERE channel = 'in_app';
CREATE INDEX IF NOT EXISTS idx_notifications_status
    ON notifications (status, created_at);

-- Dead-letter queue: notifications that exhausted all retries
-- (5s -> 30s -> 2m -> 10m -> 1h backoff). Admins inspect these in the
-- panel and re-queue them (requeued_at is stamped when they do).
CREATE TABLE IF NOT EXISTS notification_dlq (
    id              TEXT PRIMARY KEY,
    notification_id TEXT NOT NULL REFERENCES notifications(id) ON DELETE CASCADE,
    reason          TEXT NOT NULL,
    attempts        INT NOT NULL,
    failed_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    requeued_at     TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_notification_dlq_failed
    ON notification_dlq (failed_at DESC);
