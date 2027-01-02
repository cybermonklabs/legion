package cipherclient

import (
	"context"
	"fmt"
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

// ProjectedToken reads a token from the file Path names, again at every trade, since whatever
// writes the file (the kubelet, or a refresher) replaces the token in place before it lapses.
type ProjectedToken struct {
	Path    string
	Setting string
	// TokenType is the subject_token_type the token is sent with. Empty is the Kubernetes type, a
	// pod's projected service-account token; oauthwire.SubjectTokenTypeJWT is a JWT that a broker
	// provider of kind oidc verifies against its configured issuers.
	TokenType string
}

func NewProjectedToken(path string) *ProjectedToken { return &ProjectedToken{Path: path} }

// NewOIDCToken reads a JWT from the file path names and sends it as oauthwire.SubjectTokenTypeJWT.
func NewOIDCToken(path string) *ProjectedToken {
	return &ProjectedToken{Path: path, TokenType: oauthwire.SubjectTokenTypeJWT}
}

func (p *ProjectedToken) Token(context.Context) (string, string, error) {
	data, err := readDispatchFile(p.Path)
	if err != nil {
		return "", "", fmt.Errorf("read %s: %w", p.Describe(), credentialFileError(err))
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", "", fmt.Errorf("%s is empty", p.Describe())
	}
	return token, p.tokenType(), nil
}

func (p *ProjectedToken) Describe() string {
	setting := p.Setting
	if setting == "" {
		setting = MachineTokenFileVar
	}
	if p.tokenType() == oauthwire.SubjectTokenTypeKubernetes {
		return "the projected service-account token " + setting + " names"
	}
	return "the OIDC token " + setting + " names"
}

func (p *ProjectedToken) tokenType() string {
	if p.TokenType == "" {
		return oauthwire.SubjectTokenTypeKubernetes
	}
	return p.TokenType
}

type MetadataIdentity struct {
	Audience   string
	FromBroker bool
	getenv     func(string) string
}

// NewMetadataIdentity reads this machine's identity token for audience from the metadata server
// whose host getenv gives for googleidentity.MetadataHostVar.
func NewMetadataIdentity(audience string, getenv func(string) string) *MetadataIdentity {
	return &MetadataIdentity{Audience: audience, getenv: getenv}
}

func (m *MetadataIdentity) setting(name string) string {
	if m.getenv == nil {
		return ""
	}
	return m.getenv(name)
}

func (m *MetadataIdentity) environment() func(string) string {
	if m.getenv != nil {
		return m.getenv
	}
	return os.Getenv
}

func (m *MetadataIdentity) Token(ctx context.Context) (string, string, error) {
<<<<<<< HEAD
	token, err := googleidentity.TokenWithEnv(ctx, m.Audience, m.setting)
=======
	token, err := googleidentity.TokenWithEnv(ctx, m.Audience, m.environment())
>>>>>>> b79892a6e63e4e59d184ec3ba02194f9eebe43dd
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
<<<<<<< HEAD
	if m.setting(googleidentity.MetadataHostVar) != "" {
=======
	if m.environment()(googleidentity.MetadataHostVar) != "" {
>>>>>>> b79892a6e63e4e59d184ec3ba02194f9eebe43dd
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
