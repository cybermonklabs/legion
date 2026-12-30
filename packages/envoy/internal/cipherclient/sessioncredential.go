package cipherclient

import (
	"context"
	"log/slog"
	"net/http"
)

type SessionCredentialConfig struct {
	Getenv    func(string) string
	Origin    string
	Session   string
	Read      bool
	AsOf      string
	UserAgent string
	Log       *slog.Logger
}

type SessionCredential struct {
	newClient   func(context.Context, func(string) string, string, *ReadTrade, SessionClientOptions) (*SessionClient, error)
	principal   func(func(string) string) (string, error)
	brokerRoute func(func(string) string) error
}

func NewSessionCredential(SessionCredentialConfig) (*SessionCredential, error) {
	return &SessionCredential{}, nil
}

func (c *SessionCredential) Transport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		return http.DefaultTransport
	}
	return base
}
