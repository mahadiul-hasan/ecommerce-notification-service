package grpcapi

import (
	"context"
	"os"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	platformv1 "github.com/mahadiul-hasan/ecommerce-notification-service/internal/gen/platformv1"
)

// TestLiveGRPCSmoke dials a running notification-service over TCP. It
// is skipped unless NOTIFICATION_GRPC_ADDR is set, e.g.:
//
//	NOTIFICATION_GRPC_ADDR=localhost:50055 go test ./internal/grpcapi/ -run TestLiveGRPCSmoke -v
func TestLiveGRPCSmoke(t *testing.T) {
	addr := os.Getenv("NOTIFICATION_GRPC_ADDR")
	if addr == "" {
		t.Skip("NOTIFICATION_GRPC_ADDR not set; skipping live smoke test")
	}
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	client := platformv1.NewNotificationServiceClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sent, err := client.SendNotification(ctx, &platformv1.SendNotificationRequest{
		UserId: "smoke-user", Channel: platformv1.NotificationChannel_NOTIFICATION_CHANNEL_IN_APP,
		Data: map[string]string{"title": "Smoke", "body": "Live gRPC smoke test."},
	})
	if err != nil {
		t.Fatal(err)
	}
	unread, err := client.GetUnreadCount(ctx, &platformv1.GetUnreadCountRequest{UserId: "smoke-user"})
	if err != nil || unread.GetUnreadCount() < 1 {
		t.Fatalf("unread = %+v err=%v (sent %s)", unread, err, sent.GetNotificationId())
	}
}
