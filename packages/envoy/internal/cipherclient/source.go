package cipherclient

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/googleidentity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

type Source interface {
	Token(ctx context.Context) (token string, tokenType string, err error)
	Describe() string
}

type ProjectedToken struct {
	Path    string
	Setting string
}

func NewProjectedToken(path string) *ProjectedToken { return &ProjectedToken{Path: path} }

func (p *ProjectedToken) Token(context.Context) (string, string, error) {
	data, err := os.ReadFile(p.Path)
	if err != nil {
		return "", "", fmt.Errorf("read %s: %w", p.Describe(), redact.File(err))
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", "", fmt.Errorf("%s is empty", p.Describe())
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

type MetadataIdentity struct {
	Audience   string
	FromBroker bool
}

func NewMetadataIdentity(audience string) *MetadataIdentity {
	return &MetadataIdentity{Audience: audience}
}

func (m *MetadataIdentity) Token(ctx context.Context) (string, string, error) {
	token, err := googleidentity.Token(ctx, m.Audience)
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
