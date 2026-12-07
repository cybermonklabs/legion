// packages/envoy/internal/cipher/requests/target_mint_test.go
// A release of a GitHub profile for a request whose target names repositories, through the
// broker's own minter against the GitHub stand-in: the access_tokens body GitHub is sent names
// exactly the target's repositories.
package requests

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

// TestATargetOfRepositoriesMintsATokenThatNamesExactlyThem: a release of a github-app profile for
// a request whose target names repositories sends GitHub an access_tokens body whose repositories
// are exactly the target's names, each once and in the profile's words, and no other name: a
// repository the target names twice, or in another case than the profile, is sent once, as the
// profile writes it. A target of the account alone sends the profile's repositories of that
// account, and, for a profile that names no repository, a body with no repositories field at all,
// which GitHub reads as every repository the installation reaches. Each row is the path cipherd
// runs: Create, then a release (Values) through the minter the broker runs (secrets.GitHubApp)
// against the GitHub stand-in, which keeps each body it is sent.
func TestATargetOfRepositoriesMintsATokenThatNamesExactlyThem(t *testing.T) {
	t.Parallel()
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(service.Close)
	service.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations: map[string]int64{"acme": 1001},
	}).Answer)

	m, enrollmentID, key := targetFixture(t, policy.TierAgent, policytest.ProfilesFile(
		`{"name": "APP_KEY", "github": {"accounts": ["acme"], "repositories": ["acme/a", "acme/b", "acme/c"], "permissions": {"contents": "read", "metadata": "read"}}}`,
		`{"name": "APP_KEY_ACME", "source": "APP_KEY", "github": {"accounts": ["acme"], "permissions": {"contents": "read", "metadata": "read"}}}`,
	))
	m.Minters = map[string]Minter{policy.TypeGitHubApp: secrets.GitHubApp{Base: service.URL()}.Mint}

	for _, row := range []struct {
		name, profile string
		locations     []string
		// want is the body's repositories, and nil where the body holds no repositories field.
		want []string
	}{
		{"two of the profile's repositories", "APP_KEY", []string{"https://github.com/acme/a", "https://github.com/acme/c"}, []string{"a", "c"}},
		{"the account", "APP_KEY", []string{"https://github.com/acme"}, []string{"a", "b", "c"}},
		{"one repository named twice", "APP_KEY", []string{"https://github.com/acme/a", "https://github.com/acme/a"}, []string{"a"}},
		{"a repository in another case than the profile's", "APP_KEY", []string{"https://github.com/acme/A"}, []string{"a"}},
		{"the account of a profile that names no repository", "APP_KEY_ACME", []string{"https://github.com/acme"}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(service.Requests())
			request, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, row.profile, row.locations...), "", nil)
			if err != nil || request.GrantID == nil {
				t.Fatalf("Create(%s, target %v) = %+v, %v; want a grant at once", row.profile, row.locations, request, err)
			}
			if _, err := m.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{}); err != nil {
				t.Fatalf("Values(%s, target %v): %v", row.profile, row.locations, err)
			}
			var asked []proxyrulestest.Request
			for _, seen := range service.Requests()[before:] {
				if seen.Method == http.MethodPost && strings.HasSuffix(seen.Path, "/access_tokens") {
					asked = append(asked, seen)
				}
			}
			if len(asked) != 1 || asked[0].Path != "/app/installations/1001/access_tokens" {
				t.Fatalf("token requests = %+v; want one, to installation 1001", asked)
			}
			var body map[string]json.RawMessage
			if err := json.Unmarshal([]byte(asked[0].Body), &body); err != nil {
				t.Fatalf("decode the access_tokens body %q: %v", asked[0].Body, err)
			}
			field, named := body["repositories"]
			var repositories []string
			if named {
				if err := json.Unmarshal(field, &repositories); err != nil {
					t.Fatalf("decode the access_tokens body's repositories %s: %v", field, err)
				}
			}
			switch {
			case row.want == nil && named:
				t.Errorf("the access_tokens body %s sends repositories %v; want no repositories field, so the token reaches every repository the installation does", asked[0].Body, repositories)
			case row.want != nil && !slices.Equal(repositories, row.want):
				t.Errorf("the access_tokens body %s sends repositories %v; want %v", asked[0].Body, repositories, row.want)
			}
		})
	}
}
