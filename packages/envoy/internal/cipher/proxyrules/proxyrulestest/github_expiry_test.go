// packages/envoy/internal/cipher/proxyrules/proxyrulestest/github_expiry_test.go
//
// A token of the GitHub stand-in lasts until the expires_at its token route answered, on every
// route that takes an installation token.
package proxyrulestest

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestGitHubStandRefusesATokenPastItsExpiry: GitHub refuses an installation token past its
// expires_at as bad credentials, so the stand answers such a token 401 on each of the twelve
// routes that take one: the repository and commits reads, the installation's repositories, the
// three routes that read what a token holds, a job's log, git, the App's bot user, the API's root,
// gh's repository query and the revoke. A minute before its expiry the same token is served on
// each of them, and a token the revoke gives back then is answered 204.
func TestGitHubStandRefusesATokenPastItsExpiry(t *testing.T) {
	f := newGitFixture(t)
	service := newService(t, ServiceOptions{Plain: true})
	held := map[string]string{
		"actions": "read", "administration": "read", "contents": "write", "metadata": "read",
		"organization_administration": "read", "statuses": "write",
	}
	const lifetime = 10 * time.Minute
	// ahead is how far the stand's clock runs past the real one.
	var ahead atomic.Int64
	stand := NewGitHubStand(GitHubOptions{
		Installations: map[string]int64{"acme": 7}, Permissions: map[string]map[string]string{"acme": held},
		Lifetime: lifetime, Now: func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) },
		GitRoot: f.root, Git: f.git, LogsURL: "https://127.0.0.2:443", DistinctTokens: true,
	})
	service.AnswerWith(stand.Answer)
	token, givenBack := standToken(t, service, held), standToken(t, service, held)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	call := func(method, path, body, credential string, git bool) int {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), method, service.URL()+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if git {
			request.SetBasicAuth("x-access-token", credential)
		} else {
			request.Header.Set("Authorization", "Bearer "+credential)
		}
		answer, err := client.Do(request)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer answer.Body.Close()
		_, _ = io.Copy(io.Discard, answer.Body)
		return answer.StatusCode
	}

	routes := []struct {
		name, method, path, body string
		git                      bool
		live                     int
	}{
		{"the repository read", http.MethodGet, "/repos/acme/widget", "", false, http.StatusOK},
		{"the commits read", http.MethodGet, "/repos/acme/widget/commits", "", false, http.StatusOK},
		{"the installation's repositories", http.MethodGet, "/installation/repositories", "", false, http.StatusOK},
		{"a deploy-key list", http.MethodGet, "/repos/acme/widget/keys", "", false, http.StatusOK},
		{"an organization's installations", http.MethodGet, "/orgs/acme/installations", "", false, http.StatusOK},
		{"a commit status", http.MethodPost, "/repos/acme/widget/statuses/" + GitHubCommitSHA, `{"state":"success","context":"stand-in"}`, false, http.StatusCreated},
		{"a job's log", http.MethodGet, "/repos/acme/widget/actions/jobs/42/logs", "", false, http.StatusFound},
		{"git's refs", http.MethodGet, "/acme/widget.git/info/refs?service=git-upload-pack", "", true, http.StatusOK},
		{"the App's bot user", http.MethodGet, "/users/" + GitHubAppSlug + "[bot]", "", false, http.StatusOK},
		{"the API's root", http.MethodGet, "/", "", false, http.StatusOK},
		{"gh's repository query", http.MethodPost, "/graphql", `{"query":"query RepositoryInfo($owner: String!, $name: String!) { repository(owner: $owner, name: $name) { id } }","variables":{"owner":"acme","name":"widget"}}`, false, http.StatusOK},
	}
	revoke := func(credential string) int {
		return call(http.MethodDelete, "/installation/token", "", credential, false)
	}

	ahead.Store(int64(lifetime - time.Minute))
	for _, r := range routes {
		if status := call(r.method, r.path, r.body, token, r.git); status != r.live {
			t.Errorf("%s, a minute before the token's expiry: answered %d; want %d", r.name, status, r.live)
		}
	}
	if status := revoke(givenBack); status != http.StatusNoContent {
		t.Errorf("the revoke, a minute before the token's expiry: answered %d; want 204", status)
	}

	ahead.Store(int64(lifetime + time.Minute))
	for _, r := range routes {
		if status := call(r.method, r.path, r.body, token, r.git); status != http.StatusUnauthorized {
			t.Errorf("%s, a minute past the token's expiry: answered %d; want 401", r.name, status)
		}
	}
	if status := revoke(token); status != http.StatusUnauthorized {
		t.Errorf("the revoke, a minute past the token's expiry: answered %d; want 401", status)
	}
	if !recorded(stand, token, http.StatusUnauthorized, "/repos/acme/widget") {
		t.Errorf("the stand recorded %+v; want the expired token's refusals recorded as 401 under a token it minted", stand.Calls())
	}
}
