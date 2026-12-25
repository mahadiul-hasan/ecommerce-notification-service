package grpcapi

import (
	"context"
	"net"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/mahadiul-hasan/ecommerce-notification-service/internal/email"
	platformv1 "github.com/mahadiul-hasan/ecommerce-notification-service/internal/gen/platformv1"
	"github.com/mahadiul-hasan/ecommerce-notification-service/internal/notify"
	"github.com/mahadiul-hasan/ecommerce-notification-service/internal/queue"
)

func newTestClient(t *testing.T) platformv1.NotificationServiceClient {
	t.Helper()
	svc := notify.NewService(notify.NewMemoryStore(), queue.NewMemoryQueue(),
		email.LogProvider{}, "no-reply@example.com")
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	platformv1.RegisterNotificationServiceServer(server, NewServer(svc))
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return platformv1.NewNotificationServiceClient(conn)
}

func TestGRPCSendListMarkReadUnread(t *testing.T) {
	client := newTestClient(t)
	ctx := metadata.AppendToOutgoingContext(context.Background(),
		"x-user-id", "user-1", "x-roles", "customer")

	sent, err := client.SendNotification(ctx, &platformv1.SendNotificationRequest{
		UserId: "user-1", Channel: platformv1.NotificationChannel_NOTIFICATION_CHANNEL_IN_APP,
		Priority:    platformv1.NotificationPriority_NOTIFICATION_PRIORITY_NORMAL,
		TemplateKey: "order.update",
		Data: map[string]string{
			"title": "Order update", "body": "Your order o1 is now shipped.",
			"order_id": "o1",
		},
		IdempotencyKey: "key-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Same idempotency key returns the original, no duplicate.
	again, err := client.SendNotification(ctx, &platformv1.SendNotificationRequest{
		UserId: "user-1", Channel: platformv1.NotificationChannel_NOTIFICATION_CHANNEL_IN_APP,
		Data: map[string]string{"title": "Duplicate"}, IdempotencyKey: "key-1",
	})
	if err != nil || again.GetNotificationId() != sent.GetNotificationId() {
		t.Fatalf("idempotent resend = %+v err=%v", again, err)
	}

	unread, err := client.GetUnreadCount(ctx, &platformv1.GetUnreadCountRequest{UserId: "user-1"})
	if err != nil || unread.GetUnreadCount() != 1 {
		t.Fatalf("unread = %+v err=%v", unread, err)
	}

	list, err := client.ListNotifications(ctx, &platformv1.ListNotificationsRequest{
		UserId: "user-1", UnreadOnly: true,
		Pagination: &platformv1.PaginationRequest{Page: 1, PageSize: 10},
	})
	if err != nil || len(list.GetNotifications()) != 1 ||
		list.GetPagination().GetTotalItems() != 1 ||
		list.GetNotifications()[0].GetTitle() != "Order update" {
		t.Fatalf("list = %+v err=%v", list, err)
	}

	got, err := client.GetNotification(ctx, &platformv1.GetNotificationRequest{
		UserId: "user-1", NotificationId: sent.GetNotificationId(),
	})
	if err != nil || got.GetBody() != "Your order o1 is now shipped." {
		t.Fatalf("get = %+v err=%v", got, err)
	}

	if _, err := client.MarkAsRead(ctx, &platformv1.MarkAsReadRequest{
		UserId: "user-1", NotificationId: sent.GetNotificationId(),
	}); err != nil {
		t.Fatal(err)
	}
	unread, err = client.GetUnreadCount(ctx, &platformv1.GetUnreadCountRequest{UserId: "user-1"})
	if err != nil || unread.GetUnreadCount() != 0 {
		t.Fatalf("unread after mark-read = %+v err=%v", unread, err)
	}

	// Second notification + MarkAllAsRead.
	if _, err := client.SendNotification(ctx, &platformv1.SendNotificationRequest{
		UserId: "user-1", Channel: platformv1.NotificationChannel_NOTIFICATION_CHANNEL_IN_APP,
		Data: map[string]string{"title": "Payment confirmed", "body": "Paid."},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.MarkAllAsRead(ctx, &platformv1.MarkAllAsReadRequest{UserId: "user-1"}); err != nil {
		t.Fatal(err)
	}
	unread, _ = client.GetUnreadCount(ctx, &platformv1.GetUnreadCountRequest{UserId: "user-1"})
	if unread.GetUnreadCount() != 0 {
		t.Fatalf("unread after mark-all = %d", unread.GetUnreadCount())
	}
}

func TestGRPCIdentityMismatchAndPushUnimplemented(t *testing.T) {
	client := newTestClient(t)
	otherCtx := metadata.AppendToOutgoingContext(context.Background(), "x-user-id", "someone-else")
	if _, err := client.GetUnreadCount(otherCtx, &platformv1.GetUnreadCountRequest{UserId: "user-1"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("identity mismatch err=%v, want PermissionDenied", err)
	}
	adminCtx := metadata.AppendToOutgoingContext(context.Background(),
		"x-user-id", "admin-1", "x-roles", "admin")
	if _, err := client.GetUnreadCount(adminCtx, &platformv1.GetUnreadCountRequest{UserId: "user-1"}); err != nil {
		t.Fatalf("admin should be allowed: %v", err)
	}
	if _, err := client.SendNotification(context.Background(), &platformv1.SendNotificationRequest{
		UserId: "user-1", Channel: platformv1.NotificationChannel_NOTIFICATION_CHANNEL_PUSH,
		TemplateKey: "order.update",
	}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("push err=%v, want Unimplemented", err)
	}
	// Email send queues on the critical lane with a contract template key.
	sent, err := client.SendNotification(context.Background(), &platformv1.SendNotificationRequest{
		UserId: "user-1", Email: "a@example.com",
		Channel:     platformv1.NotificationChannel_NOTIFICATION_CHANNEL_EMAIL,
		Priority:    platformv1.NotificationPriority_NOTIFICATION_PRIORITY_CRITICAL,
		TemplateKey: "auth.verify_email",
		Data:        map[string]string{"Name": "A", "ActionURL": "https://shop.example.com/verify-email?token=x"},
	})
	if err != nil || sent.GetStatus() != platformv1.NotificationStatus_NOTIFICATION_STATUS_QUEUED {
		t.Fatalf("email send = %+v err=%v", sent, err)
	}
}
