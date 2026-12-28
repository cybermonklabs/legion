package machine

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

func DeviceScope(form url.Values) (string, error) {
	raw, named := form["scope"]
	if !named || len(raw) != 1 {
		return "", scopeInvalid()
	}
	scope, ok := oauthwire.DeviceScope(raw[0])
	if !ok {
		return "", scopeInvalid()
	}
	return scope, nil
}

func scopeInvalid() *oauth.Refusal {
	return &oauth.Refusal{Status: http.StatusBadRequest, OAuthError: "invalid_scope", Code: "SCOPE_INVALID",
		Message: "a device login names exactly one scope, machine or dispatch"}
}

func (s *Service) servedScope(raw string) (string, error) {
	scope, ok := oauthwire.DeviceScope(raw)
	switch {
	case !ok:
		return "", scopeInvalid()
	case scope == oauthwire.ScopeDispatch && !s.servesDispatchSignIn():
		return "", oauth.DispatchSignInOff()
	}
	return scope, nil
}

func (s *Service) servesDispatchSignIn() bool {
	return s.OAuth != nil && s.OAuth.ServesDispatchSignIn()
}

func scopeNotConsentable(word string) *oauth.Refusal {
	return &oauth.Refusal{Status: http.StatusBadRequest, OAuthError: "invalid_scope", Code: "SCOPE_NOT_CONSENTABLE",
		Message: fmt.Sprintf("the scope %q is not consentable; a Dispatch sign-in may approve only %s", word, strings.Join(oauthwire.ConsentableScopes, ", "))}
}

func decisionScopes(asked *[]string, approve bool, input *[]string) (*[]string, error) {
	switch {
	case !approve && input != nil:
		return nil, ErrDenialTakesNoScopes
	case !approve:
		return nil, nil
	case asked == nil && input != nil:
		return nil, ErrMachineLoginTakesNoScopes
	case asked == nil:
		return nil, nil
	case input == nil:
		return nil, ErrScopesRequired
	}
	scopes := slices.Clone(*input)
	slices.Sort(scopes)
	scopes = slices.Compact(scopes)
	if scopes == nil {
		scopes = []string{}
	}
	for _, scope := range scopes {
		if !oauthwire.Consentable(scope) {
			return nil, scopeNotConsentable(scope)
		}
		if !slices.Contains(*asked, scope) {
			return nil, ErrScopeNotAsked
		}
	}
	return &scopes, nil
}
