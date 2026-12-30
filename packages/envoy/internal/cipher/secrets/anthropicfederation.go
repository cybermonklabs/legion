package secrets

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/redirects"
)

const anthropicTokenURL = "https://api.anthropic.com/v1/oauth/token"

const AnthropicAudience = "https://api.anthropic.com"

const anthropicJWTBearer = "urn:ietf:params:oauth:grant-type:jwt-bearer"

const anthropicTokenPrefix = "sk-ant-oat01-"

type AnthropicFederation struct {
	Accounts      map[string]string
	IdentityToken func(context.Context, *http.Client, string) (string, error)
	IdentityHTTP  *http.Client
	TokenURL      string
	HTTP          *http.Client
	Retry         *Retry
	Now           func() time.Time
}

// anthropicExchange is one exchange's JSON body. WorkspaceID is left out when empty: Anthropic
// then scopes the token to the rule's sole workspace.
type anthropicExchange struct {
	GrantType        string `json:"grant_type"`
	Assertion        string `json:"assertion"`
	FederationRuleID string `json:"federation_rule_id"`
	OrganizationID   string `json:"organization_id"`
	ServiceAccountID string `json:"service_account_id"`
	WorkspaceID      string `json:"workspace_id,omitempty"`
}

// anthropicToken is the exchange's answer (RFC 6749 §5.1).
type anthropicToken struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int64  `json:"expires_in"`
}

var errNoIdentityReader = errors.New("the broker reads no Google identity token for this type")

const federationLifetimeMax = time.Hour

func (m *AnthropicFederation) Mint(ctx context.Context, req MintRequest) (Minted, error) {
	const what = "exchange an Anthropic federation token"
	secret, bound, err := m.federation(req)
	if err != nil {
		return Minted{}, err
	}
	if m.IdentityToken == nil {
		return Minted{}, fmt.Errorf("%w: %s: %w", ErrMintUpstream, what, errNoIdentityReader)
	}
	if err := checkMintSend(ctx); err != nil {
		return Minted{}, err
	}
	identityCtx, client, stop := checkedMintClient(context.WithoutCancel(ctx), cmp.Or(m.IdentityHTTP, http.DefaultClient))
	defer stop()
	assertion, err := m.IdentityToken(identityCtx, client, bound)
	if err != nil {
		if refused := mintSendRefusalOf(identityCtx, err); refused != nil {
			return Minted{}, refused
		}
		return Minted{}, fmt.Errorf("%w: %s: %s", ErrMintUpstream, what, err)
	}
	body, _ := json.Marshal(anthropicExchange{
		GrantType: anthropicJWTBearer, Assertion: assertion, FederationRuleID: secret.FederationRuleID,
		OrganizationID: secret.OrganizationID, ServiceAccountID: secret.ServiceAccountID, WorkspaceID: secret.WorkspaceID,
	})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, cmp.Or(m.TokenURL, anthropicTokenURL), bytes.NewReader(body))
	if err != nil {
		return Minted{}, fmt.Errorf("%w: create the Anthropic token exchange request: %w", ErrMintUpstream, err)
	}
	request.Header.Set("Content-Type", "application/json")
	now := time.Now
	if m.Now != nil {
		now = m.Now
	}
	asked := now()
	payload, err := mintCall(m.Retry.startOnce(req.Type), redirects.Refused(cmp.Or(m.HTTP, ownClient)), request, what, "Anthropic", http.StatusOK, mintResponseLimit, false, nil)
	if err != nil {
		return Minted{}, err
	}
	var token anthropicToken
	if json.Unmarshal(payload, &token) != nil {
		return Minted{}, fmt.Errorf("%w: decode the Anthropic token exchange's answer: not a JSON object of its fields", ErrMintUpstream)
	}
	if !strings.HasPrefix(token.AccessToken, anthropicTokenPrefix) || len(token.AccessToken) == len(anthropicTokenPrefix) {
		return Minted{}, fmt.Errorf("%w: Anthropic answered no %s token", ErrMintUpstream, anthropicTokenPrefix)
	}
	if token.ExpiresIn <= 0 {
		return Minted{}, fmt.Errorf("%w: Anthropic answered a token with no lifetime", ErrMintUpstream)
	}
	lifetime := time.Duration(token.ExpiresIn) * time.Second
	if lifetime > federationLifetimeMax {
		return Minted{}, fmt.Errorf("%w: secret %s: Anthropic answered a token that lives %d seconds, longer than the grant's hour: set the federation rule's token_lifetime_seconds to %d or less",
			ErrMintRefused, req.Name, token.ExpiresIn, int(federationLifetimeMax.Seconds()))
	}
	return Minted{Value: token.AccessToken, Expires: asked.Add(lifetime)}, nil
}

// Metadata is what Mint would release for req without the exchange: the refusals Mint makes
// before any call, of a stored value the decoder does not read and of a secret the deployment
// binds to no account or to another one than the stored value names (boundAccount). The release
// is one bare token, so it answers nothing else, and reads no identity token.
func (m *AnthropicFederation) Metadata(_ context.Context, req MintRequest) (Metadata, error) {
	if _, _, err := m.federation(req); err != nil {
		return Metadata{}, err
	}
	return Metadata{}, nil
}

// federation is the opening Mint and Metadata share: req's stored federation (ParseValue) and the
// account the deployment binds to its secret (boundAccount), with each refusal either makes before
// any call.
func (m *AnthropicFederation) federation(req MintRequest) (AnthropicFederationValue, string, error) {
	parsed, err := ParseValue(typeAnthropicFederation, req.Value)
	if err != nil {
		return AnthropicFederationValue{}, "", err
	}
	bound, err := boundAccount(m.Accounts, req, parsed.AnthropicFederation.ServiceAccount)
	if err != nil {
		return AnthropicFederationValue{}, "", err
	}
	return parsed.AnthropicFederation, bound, nil
}
