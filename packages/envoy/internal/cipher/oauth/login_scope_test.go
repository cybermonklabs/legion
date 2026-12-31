package oauth

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestOnlyAPersonScopeMakesALoginShared(t *testing.T) {
	t.Parallel()
	for scope, want := range map[string]bool{
		oauthwire.ProjectScopePerson:     true,
		oauthwire.ProjectScopeReadPerson: true,
		oauthwire.ProjectScopeNamed:      false,
		oauthwire.ProjectScopeReadNamed:  false,
		oauthwire.ProjectScopeResults:    false,
		oauthwire.ProjectScopeConsented:  false,
		oauthwire.ProjectScopeDelegated:  false,
		oauthwire.ProjectScopePublic:     false,
		oauthwire.ProjectScopeDeploys:    false,
		oauthwire.ProjectScopeNone:       false,
		oauthwire.ProjectScopeReadNone:   false,
	} {
		if got := sharedLogin(oauthwire.SubjectTokenTypeKubernetes, oauthwire.Claims{PersonPod: true, ProjectScope: scope}); got != want {
			t.Errorf("a person's pod of the scope %s is a shared login: %t, want %t", scope, got, want)
		}
		if got := sharedLogin(tokenTypeAccessToken, oauthwire.Claims{ProjectScope: scope}); got != want {
			t.Errorf("a machine login of the scope %s is a shared login: %t, want %t", scope, got, want)
		}
	}
	for _, other := range []string{oauthwire.SubjectTokenTypeKubernetes, oauthwire.SubjectTokenTypePerson} {
		if sharedLogin(other, oauthwire.Claims{ProjectScope: oauthwire.ProjectScopePerson}) {
			t.Errorf("a login of the type %s that is no person's pod is a shared login", other)
		}
	}
}
