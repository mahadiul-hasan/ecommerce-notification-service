// Package email abstracts the transactional email provider so the
// platform can switch between Resend, Brevo, and Amazon SES by
// configuration only. All templates are English (international platform).
package email

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"
)

// Message is one outbound email.
type Message struct {
	From    string
	To      string
	Subject string
	HTML    string
	Text    string
}

// Provider sends one email. Implementations must return an error for
// transient failures so the queue retry/DLQ machinery can take over.
type Provider interface {
	Send(ctx context.Context, msg Message) error
	Name() string
}

// LogProvider is the development provider: it logs instead of sending,
// so local flows (register -> verification email) work without keys.
type LogProvider struct{}

func (LogProvider) Name() string { return "log" }

func (LogProvider) Send(_ context.Context, msg Message) error {
	log.Printf("[email:log] to=%s subject=%q\n%s", msg.To, msg.Subject, msg.Text)
	return nil
}

// ResendProvider sends via the Resend HTTP API (https://resend.com).
type ResendProvider struct {
	APIKey string
	Client *http.Client
}

func (p *ResendProvider) Name() string { return "resend" }

func (p *ResendProvider) Send(ctx context.Context, msg Message) error {
	if p.APIKey == "" {
		return errors.New("resend: RESEND_API_KEY is not set")
	}
	body, err := json.Marshal(map[string]any{
		"from": msg.From, "to": []string{msg.To},
		"subject": msg.Subject, "html": msg.HTML, "text": msg.Text,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://api.resend.com/emails", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+p.APIKey)
	req.Header.Set("Content-Type", "application/json")
	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("resend: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("resend: unexpected status %s", resp.Status)
	}
	return nil
}

// BrevoProvider is the Brevo (formerly Sendinblue) adapter skeleton.
// TODO: POST https://api.brevo.com/v3/smtp/email with the "api-key"
// header and {sender, to, subject, htmlContent, textContent} body.
type BrevoProvider struct{ APIKey string }

func (p *BrevoProvider) Name() string { return "brevo" }
func (p *BrevoProvider) Send(_ context.Context, _ Message) error {
	return errors.New("brevo provider not wired yet")
}

// SESProvider is the Amazon SES adapter skeleton.
// TODO: use the AWS SDK sesv2 SendEmail with IAM credentials from the
// environment / instance role; never hard-code keys.
type SESProvider struct{ Region string }

func (p *SESProvider) Name() string { return "ses" }
func (p *SESProvider) Send(_ context.Context, _ Message) error {
	return errors.New("ses provider not wired yet")
}
