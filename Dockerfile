# Multi-stage build: compile with Go, ship a tiny static binary.
FROM golang:1.23-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/notification-service ./cmd/server

FROM alpine:3.20
RUN adduser -D -u 10001 appuser
USER appuser
WORKDIR /app
COPY --from=build /out/notification-service ./notification-service
COPY migrations ./migrations
EXPOSE 8085 50055
ENTRYPOINT ["./notification-service"]
