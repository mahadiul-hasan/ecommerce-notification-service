# Notification Service

Delivers email and in-app notifications for the microservice e-commerce
platform. Independent Go service: own database, own repo
(`github.com/mahadiul-hasan/ecommerce-notification-service`), driven by
domain events from other services and by gRPC (all 6 `platform.v1`
NotificationService RPCs on `:50055`; vendored contract in
`contracts/`, generated code committed in `internal/gen/platformv1/`).
When `RABBITMQ_URL` is set it consumes exchange `platform.events`
(queue `notification-service.events`, routing key = event type):
`user.registered` (verification email, critical lane),
`user.password_reset_requested` (critical), `order.placed`,
`payment.confirmed`, `order.status_changed` (in-app; email only when
the payload carries an address — the contract payloads do not), and
`notification.requested`. Events dedupe on `eventId`.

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
  `order_update`, `order_placed`, `payment_confirmed`, rendered to
  HTML + plain text with auto-escaping. Contract keys
  (`auth.verify_email`, `order.placed`, ...) are normalized.
- **gRPC**: Send (idempotency-key aware; push = `Unimplemented`, no
  provider yet), Get, List (in-app bell, paginated, unread filter),
  MarkAsRead, MarkAllAsRead, GetUnreadCount. Caller identity metadata
  `x-user-id`/`x-permissions`/`x-store-ids`/`x-roles` is enforced on
  user-scoped RPCs when present.
- **In-app notifications**: persisted per user, listed via
  `GET /users/{id}/notifications` (gateway authenticates).
- **Event consumer**: real RabbitMQ consumer in `internal/events`
  (topic exchange `platform.events`, manual ack, one requeue then
  poison-drop, reconnect loop), started only when `RABBITMQ_URL` is
  set. Unknown event types are ignored so new events never break it.
  Handler logic is unit-tested without a broker; it has NOT been
  verified against a live RabbitMQ yet.

## Layout

```
cmd/server/          entrypoint: 2 queue workers + gRPC + HTTP API + consumer
contracts/           vendored notification.proto/common.proto + regeneration guide
internal/gen/        generated platform.v1 Go code (committed; no protoc to build)
internal/grpcapi/    real platform.v1 NotificationServiceServer implementation
internal/queue/      Queue interface, priority lanes, backoff policy,
                     in-memory implementation (RabbitMQ work queue deferred)
internal/email/      Provider interface (Resend/Brevo/SES/log) + templates
internal/notify/     Notification/DLQ models, store interface + in-memory
                     store, enqueue/process/retry/DLQ/re-queue logic
internal/events/     domain-event handler + RabbitMQ consumer
migrations/          0001_init.sql — notifications, notification_dlq
                     0002_idempotency.sql — idempotency_key column + index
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
go run ./cmd/server    # HTTP :8085, gRPC :50055; consumer only if RABBITMQ_URL set
curl localhost:8085/readyz
```

Windows PowerShell (after installing Go from https://go.dev/dl):

```powershell
go run ./cmd/server
# in another terminal, live gRPC smoke test against the running server:
$env:NOTIFICATION_GRPC_ADDR = "localhost:50055"
go test ./internal/grpcapi/ -run TestLiveGRPCSmoke -v
```

## Test

```bash
go vet ./...
go test ./...
```

Tests cover the backoff schedule, critical-lane priority, delayed retries,
delivery, retry→DLQ→admin re-queue, in-app notifications, the
`user.registered` → verification-email flow, envelope decoding + eventId
dedupe, order/payment/status events → in-app, and the full gRPC surface
through a real generated client (bufconn; plus the env-gated live-TCP
smoke test above). No live RabbitMQ/Postgres is needed.

## Configuration

See `.env.example`. No secrets in code; provider keys come from the
environment.

## Next wiring (follow-ups)

- Postgres store implementation against `migrations/` (parameterized
  queries, same `notify.Store` interface). Until then the store and
  work queue are in-memory: notifications do not survive a restart
  and `DATABASE_URL` is ignored (with a startup warning).
- Push provider (gRPC push channel is `Unimplemented` today).
- Brevo/SES provider bodies.
- Master contracts: replace the `example.com` `go_package` placeholder.
