-- Caller-supplied idempotency keys for SendNotification / event dedupe.
-- Apply after 0001_init.sql. Additive only; safe on existing data.
ALTER TABLE notifications ADD COLUMN IF NOT EXISTS idempotency_key TEXT;
CREATE UNIQUE INDEX IF NOT EXISTS idx_notifications_idempotency
    ON notifications (idempotency_key) WHERE idempotency_key IS NOT NULL;
