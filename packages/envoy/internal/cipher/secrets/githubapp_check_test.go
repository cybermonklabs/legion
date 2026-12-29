package secrets_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
)

func gitHubCheckStand(t *testing.T) (*proxyrulestest.Service, *proxyrulestest.GitHubStand) {
	t.Helper()
	stand := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"acme-org": 1, "ada": 2}})
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(service.Close)
	service.AnswerWith(stand.Answer)
	return service, stand
}

func reachesWith(t *testing.T, service *proxyrulestest.Service, token string) int {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, service.URL()+"/repos/ada/lean", nil)
	if err != nil {
		t.Fatalf("build the read: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("read ada/lean with the token GitHub minted: %v", err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	return response.StatusCode
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestAGitHubAppCheckOfAProfileBeforeApprovalReleasesNoToken(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	service, stand := gitHubCheckStand(t)
	app := secrets.GitHubApp{Base: service.URL(), HTTP: http.DefaultClient}
	value := githubAppValue(t, "123456", key)
	lean := readScope("ada")
	lean.Repositories = []string{"ada/lean"}
	leanWithIssues := readScope("ada")
	leanWithIssues.Repositories = []string{"ada/lean"}
	leanWithIssues.Permissions = map[string]string{"contents": "read", "issues": "write", "metadata": "read"}
	noneHeld := readScope("ada")
	noneHeld.Permissions = map[string]string{"administration": "write", "metadata": "read"}
	const (
		installations = "GET /app/installations"
		tokenRequest  = "POST /app/installations/2/access_tokens"
		revoke        = "DELETE /installation/token"
	)

	for _, tc := range []struct {
		name         string
		scope        *secrets.GitHubScope
		answer       proxyrulestest.GitHubAnswer
		class        string
		wraps        error
		leftOut      map[string][]string
		releaseCalls []string
		checkCalls   []string
	}{
		{
			name:         "a scope GitHub serves",
			scope:        lean,
			answer:       proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensOrdinary},
			releaseCalls: []string{installations, tokenRequest},
			checkCalls:   []string{installations, tokenRequest, revoke},
		},
		{
			name:         "a scope GitHub refuses",
			scope:        lean,
			answer:       proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensRefused},
			class:        "narrowing",
			releaseCalls: []string{installations, tokenRequest},
			checkCalls:   []string{installations, tokenRequest},
		},
		{
			name:         "a token GitHub mints wider than the scope",
			scope:        lean,
			answer:       proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensWider},
			class:        "upstream",
			releaseCalls: []string{installations, tokenRequest, revoke},
			checkCalls:   []string{installations, tokenRequest, revoke},
		},
		{
			name:         "a scope of every repository of an account the App is installed on",
			scope:        readScope("ada"),
			answer:       proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensOrdinary},
			releaseCalls: []string{installations, tokenRequest},
			checkCalls:   []string{installations, tokenRequest, revoke},
		},
		{
			name:         "a scope the cut leaves part of",
			scope:        leanWithIssues,
			answer:       proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensOrdinary},
			leftOut:      map[string][]string{"ada": {"issues"}},
			releaseCalls: []string{installations, tokenRequest},
			checkCalls:   []string{installations, tokenRequest, revoke},
		},
		{
			name:         "a scope of an account the App is not installed on",
			scope:        readScope("grace"),
			answer:       proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensOrdinary},
			class:        "refused",
			wraps:        secrets.ErrMintNoInstallation,
			releaseCalls: []string{installations},
			checkCalls:   []string{installations},
		},
		{
			name:         "a scope whose permissions the installation holds none of but metadata",
			scope:        noneHeld,
			answer:       proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensOrdinary},
			class:        "narrowing",
			wraps:        secrets.ErrMintEmptyCut,
			releaseCalls: []string{installations},
			checkCalls:   []string{installations},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stand.Answers(tc.answer)
			seen := len(service.Requests())
			callsSince := func() []string {
				requests := service.Requests()
				made := []string{}
				for _, request := range requests[seen:] {
					made = append(made, request.Method+" "+request.Path)
				}
				seen = len(requests)
				return made
			}
			wrapsAsWanted := func(err error) bool {
				for _, refusal := range []error{secrets.ErrMintNoInstallation, secrets.ErrMintEmptyCut} {
					if errors.Is(err, refusal) != (tc.wraps == refusal) {
						return false
					}
				}
				return true
			}

			release, releaseErr := app.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: tc.scope})
			class := ""
			if releaseErr != nil {
				class = secrets.MintErrorClass(releaseErr)
			}
			if class != tc.class || !wrapsAsWanted(releaseErr) {
				t.Fatalf("the release answered %v (class %q), want class %q wrapping %v", releaseErr, class, tc.class, tc.wraps)
			}
			if !reflect.DeepEqual(release.LeftOut, tc.leftOut) {
				t.Fatalf("the release says the cut left out %v, want %v", release.LeftOut, tc.leftOut)
			}
			if made := callsSince(); !reflect.DeepEqual(made, tc.releaseCalls) {
				t.Fatalf("the release made the calls %v, want %v", made, tc.releaseCalls)
			}
			var token string
			if releaseErr == nil {
				var handed mintedGitHubApp
				if err := json.Unmarshal([]byte(release.Value), &handed); err != nil {
					t.Fatalf("the release's value: %v", err)
				}
				token = handed.Installations["ada"].Token
				if status := reachesWith(t, service, token); status != http.StatusOK {
					t.Fatalf("a read made with the released token answered %d, want 200: a release hands over a token that works", status)
				}
				seen = len(service.Requests())
			}

			checked, checkErr := app.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: tc.scope, Check: true})
			if errorText(checkErr) != errorText(releaseErr) || !wrapsAsWanted(checkErr) {
				t.Fatalf("the check answered %v, want the release's own answer, %v", checkErr, releaseErr)
			}
			if checked.Value != "" || !checked.Expires.IsZero() || checked.LeftOut != nil {
				t.Fatalf("the check handed back %q, expiring %v, leaving out %v; want no value at all", checked.Value, checked.Expires, checked.LeftOut)
			}
			if made := callsSince(); !reflect.DeepEqual(made, tc.checkCalls) {
				t.Fatalf("the check made the calls %v, want %v", made, tc.checkCalls)
			}
			if token == "" || !slices.Contains(tc.checkCalls, tokenRequest) {
				return
			}
			if status := reachesWith(t, service, token); status != http.StatusUnauthorized {
				t.Fatalf("a read made with the token the check minted answered %d, want 401: a check holds no token past GitHub's answer", status)
			}
		})
	}

	t.Run("a check that carries no scope", func(t *testing.T) {
		seen := len(service.Requests())
		checked, err := app.Mint(t.Context(), secrets.MintRequest{Value: value, Check: true})
		if checked.Value != "" || secrets.MintErrorClass(err) != "refused" || !strings.Contains(err.Error(), "scope") {
			t.Fatalf("a check with no scope = %q, %v (class %s); want nothing released and class refused, naming the scope",
				checked.Value, err, secrets.MintErrorClass(err))
		}
		if made := service.Requests()[seen:]; len(made) != 0 {
			t.Fatalf("the check made %d calls to GitHub, want none: it is refused before any", len(made))
		}
	})
}
