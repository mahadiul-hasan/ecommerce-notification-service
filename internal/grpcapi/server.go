// Package grpcapi is the real gRPC surface of notification-service:
// it implements platformv1.NotificationServiceServer (generated from
// the vendored contracts/notification.proto + contracts/common.proto)
// on top of internal/notify, which owns the critical/normal queues,
// retry/DLQ, and the store. This package only translates proto <->
// domain and maps errors to gRPC status codes.
//
// Caller identity: the gateway forwards x-user-id, x-permissions,
// x-store-ids, x-roles metadata (comma-separated lists). For the
// user-scoped RPCs (Get/List/MarkAsRead/MarkAllAsRead/GetUnreadCount),
// when x-user-id is present it must match the request user_id (or
// x-roles must contain admin/super_admin), otherwise PermissionDenied.
// When absent, the internal caller is trusted — the gateway must
// always set it in production. SendNotification is service-to-service
// and is not identity-checked.
//
// Semantics:
//   - ListNotifications returns the user's in-app notifications only
//     (the notification bell), newest first, paginated (default page
//     size 10, max 100). Email notifications are reachable by id via
//     GetNotification.
//   - SendNotification in_app: title/body come from data["title"] /
//     data["body"], falling back to template_key as the title (the
//     proto request has no title/body fields).
//   - SendNotification push: Unimplemented (no push provider yet).
//   - Idempotency: a repeated idempotency_key returns the original
//     notification id/status and sends nothing new.
package grpcapi

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	platformv1 "github.com/mahadiul-hasan/ecommerce-notification-service/internal/gen/platformv1"
	"github.com/mahadiul-hasan/ecommerce-notification-service/internal/notify"
	"github.com/mahadiul-hasan/ecommerce-notification-service/internal/queue"
)

// Server implements platformv1.NotificationServiceServer.
type Server struct {
	platformv1.UnimplementedNotificationServiceServer
	svc *notify.Service
}

func NewServer(svc *notify.Service) *Server {
	return &Server{svc: svc}
}

type callerIdentity struct {
	UserID      string
	Permissions []string
	StoreIDs    []string
	Roles       []string
}

func identityFromContext(ctx context.Context) callerIdentity {
	md, _ := metadata.FromIncomingContext(ctx)
	first := func(key string) string {
		if values := md.Get(key); len(values) > 0 {
			return strings.TrimSpace(values[0])
		}
		return ""
	}
	split := func(key string) []string {
		raw := first(key)
		if raw == "" {
			return nil
		}
		parts := strings.Split(raw, ",")
		out := parts[:0]
		for _, part := range parts {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
		return out
	}
	return callerIdentity{
		UserID:      first("x-user-id"),
		Permissions: split("x-permissions"),
		StoreIDs:    split("x-store-ids"),
		Roles:       split("x-roles"),
	}
}

// authorizeUser enforces the identity rule for user-scoped RPCs.
func authorizeUser(ctx context.Context, userID string) error {
	identity := identityFromContext(ctx)
	if identity.UserID == "" || identity.UserID == userID {
		return nil
	}
	for _, role := range identity.Roles {
		if role == "admin" || role == "super_admin" {
			return nil
		}
	}
	return status.Error(codes.PermissionDenied,
		"caller identity does not match the requested user")
}

func channelFromProto(channel platformv1.NotificationChannel) (notify.Channel, error) {
	switch channel {
	case platformv1.NotificationChannel_NOTIFICATION_CHANNEL_EMAIL:
		return notify.ChannelEmail, nil
	case platformv1.NotificationChannel_NOTIFICATION_CHANNEL_IN_APP:
		return notify.ChannelInApp, nil
	case platformv1.NotificationChannel_NOTIFICATION_CHANNEL_PUSH:
		return notify.ChannelPush, nil
	default:
		return "", status.Error(codes.InvalidArgument, "channel is required")
	}
}

func channelToProto(channel notify.Channel) platformv1.NotificationChannel {
	switch channel {
	case notify.ChannelEmail:
		return platformv1.NotificationChannel_NOTIFICATION_CHANNEL_EMAIL
	case notify.ChannelInApp:
		return platformv1.NotificationChannel_NOTIFICATION_CHANNEL_IN_APP
	case notify.ChannelPush:
		return platformv1.NotificationChannel_NOTIFICATION_CHANNEL_PUSH
	default:
		return platformv1.NotificationChannel_NOTIFICATION_CHANNEL_UNSPECIFIED
	}
}

func priorityFromProto(priority platformv1.NotificationPriority) queue.Priority {
	if priority == platformv1.NotificationPriority_NOTIFICATION_PRIORITY_CRITICAL {
		return queue.PriorityCritical
	}
	return queue.PriorityNormal
}

func priorityToProto(priority queue.Priority) platformv1.NotificationPriority {
	if priority == queue.PriorityCritical {
		return platformv1.NotificationPriority_NOTIFICATION_PRIORITY_CRITICAL
	}
	return platformv1.NotificationPriority_NOTIFICATION_PRIORITY_NORMAL
}

func statusToProto(s notify.Status) platformv1.NotificationStatus {
	switch s {
	case notify.StatusQueued:
		return platformv1.NotificationStatus_NOTIFICATION_STATUS_QUEUED
	case notify.StatusSent:
		return platformv1.NotificationStatus_NOTIFICATION_STATUS_SENT
	case notify.StatusFailed:
		return platformv1.NotificationStatus_NOTIFICATION_STATUS_FAILED
	case notify.StatusDLQ:
		return platformv1.NotificationStatus_NOTIFICATION_STATUS_DEAD_LETTER
	case notify.StatusRead:
		return platformv1.NotificationStatus_NOTIFICATION_STATUS_READ
	default:
		return platformv1.NotificationStatus_NOTIFICATION_STATUS_UNSPECIFIED
	}
}

func toProto(n *notify.Notification) *platformv1.Notification {
	data := make(map[string]string, len(n.Data))
	for key, value := range n.Data {
		if text, ok := value.(string); ok {
			data[key] = text
		} else {
			data[key] = fmt.Sprint(value)
		}
	}
	out := &platformv1.Notification{
		NotificationId: n.ID,
		UserId:         n.UserID,
		Channel:        channelToProto(n.Channel),
		Priority:       priorityToProto(n.Priority),
		Status:         statusToProto(n.Status),
		TemplateKey:    n.Template,
		Title:          n.Title,
		Body:           n.Body,
		Data:           data,
		Attempts:       int32(n.Attempts),
		CreatedAt:      n.CreatedAt.Unix(),
	}
	if n.SentAt != nil {
		out.SentAt = n.SentAt.Unix()
	}
	if n.ReadAt != nil {
		out.ReadAt = n.ReadAt.Unix()
	}
	return out
}

func mapError(err error) error {
	switch {
	case errors.Is(err, notify.ErrNotFound):
		return status.Error(codes.NotFound, "notification not found")
	case errors.Is(err, notify.ErrUnsupportedChannel):
		return status.Error(codes.Unimplemented, err.Error())
	case errors.Is(err, notify.ErrInvalidRequest):
		return status.Error(codes.InvalidArgument, err.Error())
	default:
		return status.Error(codes.Internal, "internal error")
	}
}

func (s *Server) SendNotification(ctx context.Context, req *platformv1.SendNotificationRequest) (*platformv1.SendNotificationResponse, error) {
	channel, err := channelFromProto(req.GetChannel())
	if err != nil {
		return nil, err
	}
	data := make(map[string]any, len(req.GetData()))
	for key, value := range req.GetData() {
		data[key] = value
	}
	n, err := s.svc.Send(ctx, notify.SendRequest{
		UserID: req.GetUserId(), Email: req.GetEmail(), Channel: channel,
		Priority:    priorityFromProto(req.GetPriority()),
		TemplateKey: req.GetTemplateKey(), Data: data,
		IdempotencyKey: req.GetIdempotencyKey(),
	})
	if err != nil {
		return nil, mapError(err)
	}
	return &platformv1.SendNotificationResponse{
		NotificationId: n.ID, Status: statusToProto(n.Status),
	}, nil
}

func (s *Server) GetNotification(ctx context.Context, req *platformv1.GetNotificationRequest) (*platformv1.Notification, error) {
	if err := authorizeUser(ctx, req.GetUserId()); err != nil {
		return nil, err
	}
	n, err := s.svc.GetForUser(ctx, req.GetUserId(), req.GetNotificationId())
	if err != nil {
		return nil, mapError(err)
	}
	return toProto(n), nil
}

func (s *Server) ListNotifications(ctx context.Context, req *platformv1.ListNotificationsRequest) (*platformv1.ListNotificationsResponse, error) {
	if err := authorizeUser(ctx, req.GetUserId()); err != nil {
		return nil, err
	}
	page := int(req.GetPagination().GetPage())
	pageSize := int(req.GetPagination().GetPageSize())
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 10
	}
	if pageSize > 100 {
		pageSize = 100
	}
	items, total, err := s.svc.ListInAppPage(ctx, req.GetUserId(), req.GetUnreadOnly(), page, pageSize)
	if err != nil {
		return nil, mapError(err)
	}
	out := make([]*platformv1.Notification, 0, len(items))
	for _, item := range items {
		out = append(out, toProto(item))
	}
	totalPages := int32(0)
	if total > 0 {
		totalPages = int32((total + pageSize - 1) / pageSize)
	}
	return &platformv1.ListNotificationsResponse{
		Notifications: out,
		Pagination: &platformv1.PaginationResponse{
			Page: int32(page), PageSize: int32(pageSize),
			TotalItems: int64(total), TotalPages: totalPages,
		},
	}, nil
}

func (s *Server) MarkAsRead(ctx context.Context, req *platformv1.MarkAsReadRequest) (*platformv1.Empty, error) {
	if err := authorizeUser(ctx, req.GetUserId()); err != nil {
		return nil, err
	}
	if err := s.svc.MarkAsRead(ctx, req.GetUserId(), req.GetNotificationId()); err != nil {
		return nil, mapError(err)
	}
	return &platformv1.Empty{}, nil
}

func (s *Server) MarkAllAsRead(ctx context.Context, req *platformv1.MarkAllAsReadRequest) (*platformv1.Empty, error) {
	if err := authorizeUser(ctx, req.GetUserId()); err != nil {
		return nil, err
	}
	if err := s.svc.MarkAllAsRead(ctx, req.GetUserId()); err != nil {
		return nil, mapError(err)
	}
	return &platformv1.Empty{}, nil
}

func (s *Server) GetUnreadCount(ctx context.Context, req *platformv1.GetUnreadCountRequest) (*platformv1.GetUnreadCountResponse, error) {
	if err := authorizeUser(ctx, req.GetUserId()); err != nil {
		return nil, err
	}
	count, err := s.svc.UnreadCount(ctx, req.GetUserId())
	if err != nil {
		return nil, mapError(err)
	}
	return &platformv1.GetUnreadCountResponse{UnreadCount: int64(count)}, nil
}
