# Notification Service

Delivers email and in-app notifications for the microservice e-commerce
platform. Independent Go service: own database, own repo, driven by domain
events from other services (`user.registered`,
`user.password_reset_requested`, `order.status_changed`).

## Design

- **Two queue lanes**
  - `critical` — verification emails, OTPs, password resets. Always drained
    before the normal lane; a user waiting to activate an account never sits
    behind bulk mail.
  - `normal` — order updates, promotions, digests.
- **Retry with exponential backoff**: 5s → 30s → 2m → 10m → 1h,
  max 5 retries after the first attempt.
- **Dead-letter queue (DLQ)**: messages that exhaust retries land in
  `notification_dlq` with the failure reason. Admins list them
  (`GET /admin/dlq`) and re-queue with a fresh attempt budget
  (`POST /admin/dlq/{id}/requeue`).
- **Email providers** behind one interface (`internal/email`): Resend
  (implemented over its HTTP API), Brevo and Amazon SES (skeletons),
  `log` for local development. Switch with `EMAIL_PROVIDER`.
- **Templates** (English): `verify_email`, `password_reset`,
  `order_update`, rendered to HTML + plain text with auto-escaping.
- **In-app notifications**: persisted per user, listed via
  `GET /users/{id}/notifications` (gateway authenticates).
- **Event consumer**: transport-agnostic handler; RabbitMQ adapter
  skeleton in `internal/events` (topic exchange `events`, manual ack).
  Unknown event types are ignored so new events never break the consumer.

## Layout

```
cmd/server/          entrypoint: 2 queue workers + HTTP API
internal/queue/      Queue interface, priority lanes, backoff policy,
                     in-memory implementation, RabbitMQ adapter skeleton
internal/email/      Provider interface (Resend/Brevo/SES/log) + templates
internal/notify/     Notification/DLQ models, store interface + in-memory
                     store, enqueue/process/retry/DLQ/re-queue logic
internal/events/     domain-event handler (user.registered -> verification
                     email on the critical lane, etc.) + consumer skeleton
migrations/          0001_init.sql — notifications, notification_dlq
```

## HTTP API

| Endpoint | Purpose |
|---|---|
| `GET /healthz` | liveness |
| `GET /readyz` | readiness + queue depths |
| `GET /admin/dlq` | list dead-letter entries (admin only via gateway) |
| `POST /admin/dlq/{id}/requeue` | re-queue a dead-lettered notification |
| `GET /users/{id}/notifications` | a user's in-app notifications |

## Run locally

```bash
cp .env.example .env   # EMAIL_PROVIDER=log prints mail instead of sending
export $(cat .env | xargs)
go run ./cmd/server
curl localhost:8085/readyz
```

## Test

```bash
go vet ./...
go test ./...
```

Tests cover the backoff schedule, critical-lane priority, delayed retries,
delivery, retry→DLQ→admin re-queue, in-app notifications, and the
`user.registered` → verification-email flow.

## Configuration

See `.env.example`. No secrets in code; provider keys come from the
environment.

## Next wiring (Phase 1 follow-ups)

- RabbitMQ queue + event consumer (topology documented in
  `internal/queue/rabbitmq.go` and `internal/events/consumer.go`).
- Postgres store implementation against `migrations/0001_init.sql`
  (parameterized queries, same `notify.Store` interface).
- Brevo/SES provider bodies.
