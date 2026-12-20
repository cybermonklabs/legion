package appauth

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// A role working in one repository can use the other repositories its App is installed on,
// including those of another owner which has no repository in the role's claim.
func TestRoleCredentialReachesTheWholeInstallation(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	var stderr bytes.Buffer
	github := &keyModeGitHub{owners: []string{"acme", "globex"}, slug: "legion-implementer"}
	github.answer = func(exchange int, body accessTokensBody) (int, string) {
		_, named, _ := namedInExchange(t, github.exchangeTexts()[exchange-1])
		if len(named) == 0 {
			named = []string{"widgets", "gadgets"}
		}
		return http.StatusOK, mintedFor(fmt.Sprintf("ghs_%d", exchange), now.Add(time.Hour), body.Permissions, named...)
	}
	tokens := keyModeManager(t, github, &now, &stderr)
	credential := GitHubCredential(tokens, servesOneOf("acme/widgets"), ghrepo.Renames{}, nil, nil, RoleApps{}, nil, quietBundleLog())

	bundle, err := credential(context.Background(), "BET-2132", claim.RoleImplementer, ghrepo.MustParse("acme/widgets"))
	if err != nil {
		t.Fatalf("build the role's credential: %v", err)
	}
	if got, want := bundle.DirNames(), []string{"acme", "globex"}; !slices.Equal(got, want) {
		t.Errorf("role credential owners = %q, want every installed owner %q", got, want)
	}
	texts := github.exchangeTexts()
	if len(texts) == 0 {
		t.Fatal("the role credential minted no installation token")
	}
	for _, text := range texts {
		keys, repositories, _ := namedInExchange(t, text)
		if slices.Contains(keys, "repositories") {
			t.Errorf("role token request restricted repositories to %q; want every repository of its installation", repositories)
		}
	}
}
