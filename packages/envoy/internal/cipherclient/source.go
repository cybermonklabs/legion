package cipherclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/redact"
)

type Source interface {
	Token(ctx context.Context) (token string, tokenType string, err error)
	Describe() string
}

// ProjectedTokenError distinguishes a local token file failure from a broker refusal.
type ProjectedTokenError struct{ err error }

func (e *ProjectedTokenError) Error() string { return e.err.Error() }
func (e *ProjectedTokenError) Unwrap() error { return e.err }

type ProjectedToken struct {
	Path    string
	Setting string
}

func NewProjectedToken(path string) *ProjectedToken { return &ProjectedToken{Path: path} }

func (p *ProjectedToken) Token(context.Context) (string, string, error) {
	data, err := os.ReadFile(p.Path)
	if err != nil {
		return "", "", &ProjectedTokenError{fmt.Errorf("read %s: %w", p.Describe(), redact.File(err))}
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", "", &ProjectedTokenError{errors.New(p.Describe() + " is empty")}
	}
	return token, oauthwire.SubjectTokenTypeKubernetes, nil
}

func (p *ProjectedToken) Describe() string {
	setting := p.Setting
	if setting == "" {
		setting = MachineTokenFileVar
	}
	return "the projected service-account token " + setting + " names"
}

type MetadataTokenError = googleidentity.TokenError

type MetadataIdentity struct {
	Audience      string
	FromBroker    bool
	WrapTransport func(http.RoundTripper) http.RoundTripper
}

func NewMetadataIdentity(audience string) *MetadataIdentity {
	return &MetadataIdentity{Audience: audience}
}

func (m *MetadataIdentity) Token(ctx context.Context) (string, string, error) {
	token, err := googleidentity.TokenWithTransport(ctx, m.Audience, m.WrapTransport)
	if err != nil {
		return "", "", err
	}
	return token, oauthwire.SubjectTokenTypeGoogle, nil
}

func (m *MetadataIdentity) Describe() string {
	audience := audienceText(m.Audience)
	if m.FromBroker {
		audience = "the Google exchange audience the broker names"
		if redact.Clean(m.Audience) {
			audience = m.Audience
		}
	}
	described := "this machine's Google identity token for " + audience
	if os.Getenv(googleidentity.MetadataHostVar) != "" {
		described += " (" + googleidentity.MetadataHostVar + " names the metadata server)"
	}
	return described
}

func audienceText(audience string) string {
	if redact.Clean(audience) {
		return audience + " (" + MachineAudienceVar + ")"
	}
	return "the audience " + MachineAudienceVar + " names"
}
