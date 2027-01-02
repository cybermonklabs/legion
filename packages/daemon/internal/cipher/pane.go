package cipher

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"time"
)

const (
	paneSessionsPath       = "/v1/oauth/exchange/pane-sessions"
	paneReleasePath        = "/v1/oauth/exchange/pane-sessions/release"
	subjectTokenTypeHeader = "X-Subject-Token-Type"
)

type MachineIdentity interface {
	Token(ctx context.Context) (token, tokenType string, err error)
}

type paneSessionBody struct {
	Session    string `json:"session"`
	Thumbprint string `json:"thumbprint"`
	Generation int64  `json:"generation"`
}

type paneReleaseBody struct {
	Session    string `json:"session"`
	Generation int64  `json:"generation"`
}

type PaneSessionRow struct {
	Machine   string
	ExpiresAt time.Time
}

func (c *Client) RegisterPaneSession(ctx context.Context, session, thumbprint string, generation int64) (PaneSessionRow, error) {
	if thumbprint == "" {
		return PaneSessionRow{}, &MissingThumbprintError{Session: session}
	}
	present, err := c.machineBearer(ctx)
	if err != nil {
		return PaneSessionRow{}, fmt.Errorf("agent-secrets pane registration: %w", err)
	}
	if err := c.awaitRoute(ctx, http.MethodPost, paneSessionsPath); err != nil {
		return PaneSessionRow{}, err
	}
	status, _, raw, cut, err := c.do(ctx, http.MethodPost, paneSessionsPath, paneSessionBody{Session: session, Thumbprint: thumbprint, Generation: generation}, answerBytes, present)
	if err != nil {
		return PaneSessionRow{}, err
	}
	if status != http.StatusOK {
		return PaneSessionRow{}, refusal(status, raw, cut)
	}
	var answer struct {
		Machine    string    `json:"machine"`
		Session    string    `json:"session"`
		Thumbprint string    `json:"thumbprint"`
		Generation int64     `json:"generation"`
		ExpiresAt  time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return PaneSessionRow{}, fmt.Errorf("broker answered %d with a body that is not the contract's shape: %w", status, err)
	}
	switch {
	case answer.Session != session:
		return PaneSessionRow{}, &AnswerMismatchError{Field: "session", Session: session, Sent: session, Answered: answer.Session}
	case answer.Generation > generation:
		return PaneSessionRow{}, &SupersededError{Session: session, Sent: generation, Answered: answer.Generation}
	case answer.Thumbprint != thumbprint:
		return PaneSessionRow{}, &AnswerMismatchError{Field: "thumbprint", Session: session, Sent: thumbprint, Answered: answer.Thumbprint}
	case answer.Machine == "":
		return PaneSessionRow{}, fmt.Errorf("broker answered %d with no machine, the registrar a pane-session row is keyed by", status)
	case answer.ExpiresAt.IsZero():
		return PaneSessionRow{}, fmt.Errorf("broker answered %d with no expires_at", status)
	}
	return PaneSessionRow{Machine: answer.Machine, ExpiresAt: answer.ExpiresAt}, nil
}

func (c *Client) ReleasePaneSession(ctx context.Context, session string, generation int64) error {
	present, err := c.machineBearer(ctx)
	if err != nil {
		return fmt.Errorf("agent-secrets pane release: %w", err)
	}
	if err := c.awaitRoute(ctx, http.MethodPost, paneReleasePath); err != nil {
		return err
	}
	status, _, raw, cut, err := c.do(ctx, http.MethodPost, paneReleasePath, paneReleaseBody{Session: session, Generation: generation}, answerBytes, present)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return refusal(status, raw, cut)
	}
	var answer struct {
		Session  *string `json:"session"`
		Released *int    `json:"released"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return fmt.Errorf("broker answered %d with a body that is not the contract's shape: %w", status, err)
	}
	if answer.Session == nil || *answer.Session != session || answer.Released == nil {
		return fmt.Errorf("broker answered %d to the release of the pane session %s without naming that session and a count of the rows it released: an answer it cannot read, so it takes the session as not released", status, session)
	}
	return nil
}

func (c *Client) machineBearer(ctx context.Context) (func(*http.Request), error) {
	if c.Machine == nil {
		return nil, errors.New("the daemon holds no machine identity to present")
	}
	token, tokenType, err := c.Machine.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the box's machine identity: %w", err)
	}
	return func(req *http.Request) {
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(subjectTokenTypeHeader, tokenType)
	}, nil
}

func NewPaneKey() (keyPEM []byte, thumb string, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, "", fmt.Errorf("generate the pane's key: %w", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, "", fmt.Errorf("encode the pane's key: %w", err)
	}
	if thumb, err = thumbprint(&key.PublicKey); err != nil {
		return nil, "", fmt.Errorf("the pane's key's thumbprint: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), thumb, nil
}

// PaneKeyThumbprint is the RFC 7638 thumbprint of the public half of a key that NewPaneKey made.
func PaneKeyThumbprint(keyPEM []byte) (string, error) {
	block, _ := pem.Decode(keyPEM)
	if block == nil || block.Type != "PRIVATE KEY" {
		return "", errors.New("the pane's key holds no PRIVATE KEY block")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return "", fmt.Errorf("the pane's key is no PKCS#8 key: %w", err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return "", errors.New("the pane's key is no P-256 key")
	}
	return thumbprint(&key.PublicKey)
}
