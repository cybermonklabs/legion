package oauthstore

import (
	"context"
	"slices"
	"time"

	"authelia.com/provider/oauth2"
	"authelia.com/provider/oauth2/handler/rfc8693"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

var (
	_ rfc8693.Client               = exchangeRegisteredClient{}
	_ oauth2.ScopeStrategyProvider = exchangeRegisteredClient{}
)

type exchangeRegisteredClient struct {
	*oauth2.DefaultRegisteredClient
}

func (exchangeRegisteredClient) GetAllowActorTokenWithoutMayAct() bool { return true }

func (exchangeRegisteredClient) GetScopeStrategy(context.Context) oauth2.ScopeStrategy {
	return readScopeStrategy
}

func readScopeStrategy(haystack []string, needle string) bool {
	return needle == oauthwire.ScopeRead || oauth2.WildcardScopeStrategy(haystack, needle)
}

const authMethodNone = "none"

func (s *Store) GetClient(_ context.Context, id string) (oauth2.Client, error) {
	switch id {
	case oauthwire.ClientID:
		return machineClient(), nil
	case oauthwire.ExchangeClientID:
		return s.exchangeClient(), nil
	}
	return nil, oauth2.ErrNotFound
}

func machineClient() *oauth2.DefaultRegisteredClient {
	return &oauth2.DefaultRegisteredClient{
		DefaultClient: &oauth2.DefaultClient{
			ID:         oauthwire.ClientID,
			Public:     true,
			GrantTypes: []string{string(oauth2.GrantTypeDeviceCode), string(oauth2.GrantTypeRefreshToken)},
			Scopes:     []string{oauthwire.Scope, oauthwire.ScopeDispatch},
		},
		TokenEndpointAuthMethod:         authMethodNone,
		TokenExchangePermittedClientIDs: []string{oauthwire.ExchangeClientID},
	}
}

// sessions, pane sessions and access-token actors are added here because their verification
// belongs to the broker, not an external identity provider. The token handlers enforce the
// permitted pairs.
func (s *Store) ExchangeTypes(subject, actor []string) {
	s.exchangeSubjectTypes = append(slices.Clone(subject), oauthwire.SubjectTokenTypeAccessToken, oauthwire.SubjectTokenTypeRegisteredSession, oauthwire.SubjectTokenTypePaneSession)
	s.exchangeActorTypes = append(slices.Clone(actor), oauthwire.SubjectTokenTypeAccessToken)
}

const noActorTokenType = "urn:envoy:params:oauth:token-type:no-actor"

func (s *Store) exchangeClient() oauth2.Client {
	subject := s.exchangeSubjectTypes
	if subject == nil {
		subject = []string{oauthwire.SubjectTokenTypeAccessToken}
	}
	actor := s.exchangeActorTypes
	if len(actor) == 0 {
		actor = []string{noActorTokenType}
	}
	return exchangeRegisteredClient{&oauth2.DefaultRegisteredClient{
		DefaultClient: &oauth2.DefaultClient{
			ID:         oauthwire.ExchangeClientID,
			GrantTypes: []string{string(oauth2.GrantTypeTokenExchange)},
			Scopes:     []string{oauthwire.Scope, oauthwire.ScopeRead},
		},
		TokenExchangeSubjectTokenTypes: slices.Clone(subject),
		TokenExchangeRequestTokenTypes: []string{oauthwire.SubjectTokenTypeAccessToken, oauthwire.TokenTypeProxyPlaceholder},
		TokenExchangeActorTokenTypes:   slices.Clone(actor),
	}}
}

func (s *Store) ClientAssertionJWTValid(context.Context, string) error { return nil }

func (s *Store) SetClientAssertionJWT(context.Context, string, time.Time) error {
	return oauth2.ErrNotFound
}

func (s *Store) CreateClient(context.Context, oauth2.Client) error { return oauth2.ErrNotFound }

func (s *Store) UpdateClient(context.Context, string, oauth2.Client) error {
	return oauth2.ErrNotFound
}

func (s *Store) DeleteClient(context.Context, string) error { return oauth2.ErrNotFound }
