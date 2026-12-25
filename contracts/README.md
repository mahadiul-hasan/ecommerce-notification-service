# Contracts (vendored)

`notification.proto` and `common.proto` are vendored copies of the
master repo's `contracts/` files (package `platform.v1`). The only
change from the master copies is `go_package`, which in master still
points at the `example.com` placeholder; here it points at this module:

```proto
option go_package = "github.com/mahadiul-hasan/ecommerce-notification-service/internal/gen/platformv1;platformv1";
```

Generated Go code lives in `internal/gen/platformv1/` and is committed,
so building/running the service needs **no protoc** — only Go.

## Regenerate (only when the .proto files change)

Prerequisites: Go 1.23+ (https://go.dev/dl) and protoc
(https://github.com/protocolbuffers/protobuf/releases — unzip and put
`bin/protoc` on PATH). Install the Go plugins once, pinned to versions
compatible with Go 1.23 (newer `@latest` plugins require newer Go):

```powershell
# Windows PowerShell
go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.2
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.5.1
# make sure %USERPROFILE%\go\bin is on PATH, then from this repo root:
protoc -I contracts --go_out=. --go_opt=module=github.com/mahadiul-hasan/ecommerce-notification-service --go-grpc_out=. --go-grpc_opt=module=github.com/mahadiul-hasan/ecommerce-notification-service contracts/notification.proto contracts/common.proto
```

```bash
# Linux/macOS — same commands; ensure $(go env GOPATH)/bin is on PATH
go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.2
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.5.1
protoc -I contracts --go_out=. --go_opt=module=github.com/mahadiul-hasan/ecommerce-notification-service --go-grpc_out=. --go-grpc_opt=module=github.com/mahadiul-hasan/ecommerce-notification-service contracts/notification.proto contracts/common.proto
```

Runtime dependency versions in `go.mod`: `google.golang.org/grpc
v1.69.2`, `google.golang.org/protobuf v1.36.2`,
`github.com/rabbitmq/amqp091-go v1.10.0`.

## Rules

- Additive changes only within `platform.v1`; breaking changes need
  `platform.v2` in the master contracts first, then re-vendor here.
- Keep the vendored copies in sync with master except for `go_package`.
