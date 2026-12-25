package email

import (
	"bytes"
	"fmt"
	htmltemplate "html/template"
	texttemplate "text/template"
)

// Template names for the built-in English email templates.
const (
	TemplateVerifyEmail   = "verify_email"
	TemplatePasswordReset = "password_reset"
	TemplateOrderUpdate   = "order_update"
)

type templateDef struct {
	subject string
	html    string
	text    string
}

// Built-in templates. Data fields used: Name, ActionURL, OrderID,
// Status, StoreName. html/template auto-escapes interpolated values.
var templates = map[string]templateDef{
	TemplateVerifyEmail: {
		subject: "Verify your email address",
		html: `<p>Hi {{.Name}},</p>
<p>Welcome! Please confirm your email address to activate your account:</p>
<p><a href="{{.ActionURL}}">Verify my email</a></p>
<p>This link expires in 24 hours. If you did not create an account, you can ignore this email.</p>`,
		text: `Hi {{.Name}},

Welcome! Please confirm your email address to activate your account:
{{.ActionURL}}

This link expires in 24 hours. If you did not create an account, you can ignore this email.`,
	},
	TemplatePasswordReset: {
		subject: "Reset your password",
		html: `<p>Hi {{.Name}},</p>
<p>We received a request to reset your password:</p>
<p><a href="{{.ActionURL}}">Reset my password</a></p>
<p>This link expires in 1 hour. If you did not request this, ignore this email — your password stays unchanged.</p>`,
		text: `Hi {{.Name}},

We received a request to reset your password:
{{.ActionURL}}

This link expires in 1 hour. If you did not request this, ignore this email.`,
	},
	TemplateOrderUpdate: {
		subject: "Your order {{.OrderID}} is {{.Status}}",
		html: `<p>Hi {{.Name}},</p>
<p>Your order <strong>{{.OrderID}}</strong> from {{.StoreName}} is now <strong>{{.Status}}</strong>.</p>
<p><a href="{{.ActionURL}}">View your order</a></p>`,
		text: `Hi {{.Name}},

Your order {{.OrderID}} from {{.StoreName}} is now {{.Status}}.
View your order: {{.ActionURL}}`,
	},
}

// Rendered is a fully rendered email ready for a Provider.
type Rendered struct {
	Subject string
	HTML    string
	Text    string
}

// Render renders a built-in template with data (map or struct).
func Render(name string, data any) (*Rendered, error) {
	def, ok := templates[name]
	if !ok {
		return nil, fmt.Errorf("unknown email template %q", name)
	}
	subject, err := renderText(def.subject, data)
	if err != nil {
		return nil, err
	}
	text, err := renderText(def.text, data)
	if err != nil {
		return nil, err
	}
	htmlTmpl, err := htmltemplate.New(name).Parse(def.html)
	if err != nil {
		return nil, err
	}
	var htmlBuf bytes.Buffer
	if err := htmlTmpl.Execute(&htmlBuf, data); err != nil {
		return nil, err
	}
	return &Rendered{Subject: subject, HTML: htmlBuf.String(), Text: text}, nil
}

func renderText(tmpl string, data any) (string, error) {
	t, err := texttemplate.New("t").Parse(tmpl)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return "", err
	}
	return buf.String(), nil
}
