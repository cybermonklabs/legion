package secrets_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

type tokenRequest struct {
	installation string
	body         string
	contentType  string
}

type profileGitHub struct {
	server *httptest.Server

	mu           sync.Mutex
	requests     int
	tokens       []tokenRequest
	revoked      []string
	answer       func(installation string, body []byte) (int, any)
	headers      http.Header
	revokeStatus int
	held         map[string]map[string]string
}

var everyGrant = map[string]string{
	"actions": "write", "checks": "write", "contents": "write", "issues": "write", "metadata": "read", "pull_requests": "write", "statuses": "write",
}

func newProfileGitHub(t *testing.T) *profileGitHub {
	t.Helper()
	g := &profileGitHub{answer: asGitHubAnswers, revokeStatus: http.StatusNoContent}
	g.server = githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.requests++
		answer, headers, revokeStatus, held := g.answer, g.headers, g.revokeStatus, g.held
		g.mu.Unlock()
		holds := func(installation string) map[string]string {
			if grant, set := held[installation]; set {
				return grant
			}
			return everyGrant
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 1, "account": map[string]string{"login": "Acme-Org"}, "permissions": holds("1")},
				{"id": 2, "account": map[string]string{"login": "ada"}, "permissions": holds("2")},
				{"id": 3, "account": map[string]string{"login": "outsider"}, "permissions": holds("3")},
			})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/installations/") && strings.HasSuffix(r.URL.Path, "/access_tokens"):
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read token request body: %v", err)
			}
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/app/installations/"), "/access_tokens")
			g.mu.Lock()
			g.tokens = append(g.tokens, tokenRequest{installation: id, body: string(body), contentType: r.Header.Get("Content-Type")})
			g.mu.Unlock()
			var asked struct {
				Permissions map[string]string `json:"permissions"`
			}
			_ = json.Unmarshal(body, &asked)
			status, reply := http.StatusUnprocessableEntity, any(map[string]string{"message": "The permissions requested are not granted to this installation."})
			if heldAll(holds(id), asked.Permissions) {
				status, reply = answer(id, body)
			}
			for name, values := range headers {
				w.Header()[name] = values
			}
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(reply)
		case r.Method == http.MethodDelete && r.URL.Path == "/installation/token":
			g.mu.Lock()
			g.revoked = append(g.revoked, r.Header.Get("Authorization"))
			g.mu.Unlock()
			w.WriteHeader(revokeStatus)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}})
	return g
}

func heldAll(held, asked map[string]string) bool {
	for permission, level := range asked {
		if githubname.LevelRank(held[permission]) < githubname.LevelRank(level) {
			return false
		}
	}
	return true
}

func (g *profileGitHub) setHeld(installation string, held map[string]string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.held == nil {
		g.held = map[string]map[string]string{}
	}
	g.held[installation] = held
}

func (g *profileGitHub) setAnswer(answer func(installation string, body []byte) (int, any)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answer = answer
}

func (g *profileGitHub) setHeaders(headers http.Header) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.headers = headers
}

func (g *profileGitHub) setRevokeStatus(status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.revokeStatus = status
}

func (g *profileGitHub) takeRevoked() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	revoked := g.revoked
	g.revoked = nil
	return revoked
}

func (g *profileGitHub) take() (int, []tokenRequest) {
	g.mu.Lock()
	defer g.mu.Unlock()
	requests, tokens := g.requests, g.tokens
	g.requests, g.tokens = 0, nil
	return requests, tokens
}

func asGitHubAnswers(installation string, body []byte) (int, any) {
	var asked struct {
		Repositories []string          `json:"repositories"`
		Permissions  map[string]string `json:"permissions"`
	}
	_ = json.Unmarshal(body, &asked)
	answer := map[string]any{
		"token": "token-" + installation, "expires_at": "2026-10-23T13:00:00Z", "repository_selection": "all",
		"permissions": map[string]string{"administration": "write", "contents": "write", "metadata": "read"},
	}
	if asked.Permissions != nil {
		answer["permissions"] = asked.Permissions
	}
	if len(asked.Repositories) > 0 {
		var repositories []map[string]string
		for _, name := range asked.Repositories {
			repositories = append(repositories, map[string]string{"name": name, "full_name": "owner/" + name})
		}
		answer["repository_selection"] = "selected"
		answer["repositories"] = repositories
	}
	return http.StatusCreated, answer
}

func readScope(accounts ...string) *secrets.GitHubScope {
	return &secrets.GitHubScope{Accounts: accounts, Permissions: map[string]string{"contents": "read", "metadata": "read"}, Value: githubname.ValueInstallations}
}

func TestAProfileMintAsksForItsPermissionsCutToTheInstallation(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	github := newProfileGitHub(t)
	github.setHeld("2", map[string]string{"contents": "read", "issues": "write"})
	app := secrets.GitHubApp{Base: github.server.URL, HTTP: github.server.Client()}
	value := githubAppValue(t, "123456", key)
	profile := map[string]string{"contents": "write", "issues": "read", "members": "read"}

	for _, tc := range []struct {
		name         string
		repositories []string
		body         map[string]any
	}{
		{"every repository the installation reaches", nil, map[string]any{"permissions": map[string]any{"contents": "read", "issues": "read"}}},
		{"named repositories", []string{"ada/lean", "ada/proofs"}, map[string]any{"permissions": map[string]any{"contents": "read", "issues": "read"}, "repositories": []any{"lean", "proofs"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github.take()
			minted, err := app.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: &secrets.GitHubScope{
				Accounts: []string{"ada"}, Repositories: tc.repositories, Permissions: profile, Value: githubname.ValueInstallations,
			}})
			if err != nil {
				t.Fatalf("Mint: %v", err)
			}
			_, tokens := github.take()
			if len(tokens) != 1 || tokens[0].installation != "2" || tokens[0].contentType != "application/json" {
				t.Fatalf("token requests = %+v, want one JSON request for ada's installation (2)", tokens)
			}
			var body map[string]any
			if err := json.Unmarshal([]byte(tokens[0].body), &body); err != nil {
				t.Fatalf("token request body %q: %v", tokens[0].body, err)
			}
			if !reflect.DeepEqual(body, tc.body) {
				t.Fatalf("token request body = %v, want %v", body, tc.body)
			}
			if want := map[string][]string{"ada": {"contents:write", "members"}}; !reflect.DeepEqual(minted.LeftOut, want) {
				t.Fatalf("LeftOut = %v, want %v", minted.LeftOut, want)
			}
			var got mintedGitHubApp
			if err := json.Unmarshal([]byte(minted.Value), &got); err != nil || got.Installations["ada"].Token != "token-2" || len(got.Installations) != 1 {
				t.Fatalf("Mint value = %q (%v), want ada's installation alone", minted.Value, err)
			}
			if want := map[string]string{"contents": "read", "issues": "read"}; !reflect.DeepEqual(got.Installations["ada"].Permissions, want) {
				t.Fatalf("released permissions = %v, want GitHub's actual grant %v", got.Installations["ada"].Permissions, want)
			}
		})
	}

	github.take()
	whole, err := app.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: &secrets.GitHubScope{
		Accounts: []string{"acme-org"}, Permissions: map[string]string{"contents": "write", "issues": "read"}, Value: githubname.ValueInstallations,
	}})
	if err != nil || whole.LeftOut != nil {
		t.Fatalf("Mint of a profile the installation holds whole = LeftOut %v, %v; want nothing left out", whole.LeftOut, err)
	}
	if _, tokens := github.take(); len(tokens) != 1 || tokens[0].body != `{"permissions":{"contents":"write","issues":"read"}}` {
		t.Fatalf("token requests = %+v, want one naming the profile's permissions as they are", tokens)
	}
}

func TestAnEmptyCutRefusesWithNoRequestToGitHub(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	github := newProfileGitHub(t)
	github.setHeld("2", map[string]string{"metadata": "read"})
	app := secrets.GitHubApp{Base: github.server.URL, HTTP: github.server.Client()}
	value := githubAppValue(t, "123456", key)

	for _, tc := range []struct {
		name     string
		accounts []string
	}{
		{"one account", []string{"ada"}},
		{"two accounts, the second's cut empty", []string{"acme-org", "ada"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github.take()
			minted, err := app.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: readScope(tc.accounts...)})
			if minted.Value != "" || !errors.Is(err, secrets.ErrMintEmptyCut) || !errors.Is(err, secrets.ErrMintNarrowingRefused) ||
				!strings.Contains(err.Error(), "installation on ada holds none of contents: read") {
				t.Fatalf("Mint with a cut of metadata alone = %q, %v; want ErrMintEmptyCut naming the account and the permission it lacks", minted.Value, err)
			}
			if _, tokens := github.take(); len(tokens) != 0 {
				t.Fatalf("token requests %+v for an empty cut, want none", tokens)
			}
			if revoked := github.takeRevoked(); len(revoked) != 0 {
				t.Fatalf("revokes %q for an empty cut, want none", revoked)
			}
		})
	}
}

func TestAProfileOfMetadataAloneMintsOnAnInstallationOfMetadataAlone(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	github := newProfileGitHub(t)
	github.setHeld("2", map[string]string{"metadata": "read"})
	app := secrets.GitHubApp{Base: github.server.URL, HTTP: github.server.Client()}
	scope := readScope("ada")
	scope.Permissions = map[string]string{"metadata": "read"}

	minted, err := app.Mint(t.Context(), secrets.MintRequest{Value: githubAppValue(t, "123456", key), GitHub: scope})
	if err != nil || minted.LeftOut != nil {
		t.Fatalf("Mint of a profile of metadata alone = LeftOut %v, %v; want it minted with nothing left out", minted.LeftOut, err)
	}
	var got mintedGitHubApp
	if err := json.Unmarshal([]byte(minted.Value), &got); err != nil || got.Installations["ada"].Token != "token-2" || len(got.Installations) != 1 {
		t.Fatalf("Mint value = %q (%v), want ada's installation alone", minted.Value, err)
	}
	if _, tokens := github.take(); len(tokens) != 1 || tokens[0].body != `{"permissions":{"metadata":"read"}}` {
		t.Fatalf("token requests = %+v, want one naming metadata at read", tokens)
	}
}

func TestATokenPastTheRequestIsRefusedAndRevokedForEveryProfile(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	value := githubAppValue(t, "123456", key)
	read := map[string]string{"contents": "read", "pull_requests": "read"}
	write := map[string]string{"contents": "write", "pull_requests": "write"}

	t.Run("the stand-in's widened token", func(t *testing.T) {
		service, stand := gitHubCheckStand(t)
		stand.Answers(proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensWider})
		app := secrets.GitHubApp{Base: service.URL(), HTTP: http.DefaultClient}
		for _, profile := range []struct {
			name        string
			permissions map[string]string
		}{{"a read profile", read}, {"a write profile", write}} {
			t.Run(profile.name, func(t *testing.T) {
				seen := len(service.Requests())
				minted, err := app.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: &secrets.GitHubScope{
					Accounts: []string{"ada"}, Repositories: []string{"ada/lean"}, Permissions: profile.permissions, Value: githubname.ValueInstallations,
				}})
				if minted.Value != "" || secrets.MintErrorClass(err) != "upstream" {
					t.Fatalf("Mint of a widened token = %q, %v (class %s), want nothing released and class upstream", minted.Value, err, secrets.MintErrorClass(err))
				}
				var revokes int
				for _, request := range service.Requests()[seen:] {
					if request.Method == http.MethodDelete && request.Path == "/installation/token" {
						revokes++
					}
				}
				if revokes != 1 {
					t.Fatalf("Mint sent %d revokes of the widened token, want one", revokes)
				}
			})
		}
	})

	github := newProfileGitHub(t)
	app := secrets.GitHubApp{Base: github.server.URL, HTTP: github.server.Client()}
	answering := func(change func(map[string]any)) func(string, []byte) (int, any) {
		return func(installation string, body []byte) (int, any) {
			status, answer := asGitHubAnswers(installation, body)
			change(answer.(map[string]any))
			return status, answer
		}
	}
	scope := func(permissions map[string]string, repositories ...string) *secrets.GitHubScope {
		return &secrets.GitHubScope{Accounts: []string{"ada"}, Repositories: repositories, Permissions: permissions, Value: githubname.ValueInstallations}
	}
	gitHubValues := []string{"administration", "secrets", `"all"`, "SECRETS", "admin"}

	for _, tc := range []struct {
		name     string
		scope    *secrets.GitHubScope
		change   func(map[string]any)
		mentions string
	}{
		{"write contents, to a read profile", scope(read), func(a map[string]any) {
			a["permissions"] = map[string]string{"contents": "write", "pull_requests": "read"}
		}, "a level past the request"},
		{"admin contents, to a write profile", scope(write), func(a map[string]any) {
			a["permissions"] = map[string]string{"contents": "admin", "pull_requests": "write"}
		}, "a level past the request"},
		{"another permission, to a read profile", scope(read), func(a map[string]any) {
			a["permissions"] = map[string]string{"administration": "read", "contents": "read", "pull_requests": "read"}
		}, "a permission the request did not name"},
		{"another permission, to a write profile", scope(write), func(a map[string]any) {
			a["permissions"] = map[string]string{"administration": "write", "contents": "write", "pull_requests": "write"}
		}, "a permission the request did not name"},
		{"metadata at write", scope(read), func(a map[string]any) {
			a["permissions"] = map[string]string{"contents": "read", "metadata": "write"}
		}, "a permission the request did not name"},
		{"metadata at read, which the profile did not ask for", scope(read), func(a map[string]any) {
			a["permissions"] = map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read"}
		}, "a permission the request did not name"},
		{"no permissions named", scope(write), func(a map[string]any) { delete(a, "permissions") }, "names no permissions"},
		{"every repository", scope(read, "ada/proofs"), func(a map[string]any) { a["repository_selection"] = "all"; delete(a, "repositories") }, "repository selection"},
		{"another repository", scope(write, "ada/proofs"), func(a map[string]any) {
			a["repositories"] = []map[string]string{{"name": "proofs"}, {"name": "SECRETS"}}
		}, "a repository the request does not name"},
		{"no repositories named", scope(read, "ada/proofs"), func(a map[string]any) { delete(a, "repositories") }, "names no repositories"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github.setAnswer(answering(tc.change))
			release, err := app.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: tc.scope})
			if release.Value != "" || secrets.MintErrorClass(err) != "upstream" || !strings.Contains(err.Error(), tc.mentions) || strings.Contains(err.Error(), "token-") {
				t.Fatalf("Mint = %q, %v (class %s), want nothing released, class upstream naming %q and no token", release.Value, err, secrets.MintErrorClass(err), tc.mentions)
			}
			for _, quoted := range gitHubValues {
				if strings.Contains(err.Error(), quoted) {
					t.Fatalf("Mint = %v quotes %q from GitHub's answer", err, quoted)
				}
			}
			if revoked := github.takeRevoked(); !reflect.DeepEqual(revoked, []string{"Bearer token-2"}) {
				t.Fatalf("revokes at GitHub = %q, want one DELETE /installation/token as the refused token", revoked)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		scope  *secrets.GitHubScope
		change func(map[string]any)
	}{
		{"the repository in GitHub's own case", scope(read, "ada/proofs"), func(a map[string]any) { a["repositories"] = []map[string]string{{"name": "Proofs"}} }},
		{"metadata at read, which the profile asked for", scope(map[string]string{"contents": "read", "metadata": "read"}), func(map[string]any) {}},
		{"less than the request", scope(write), func(a map[string]any) { a["permissions"] = map[string]string{"contents": "read"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github.setAnswer(answering(tc.change))
			if release, err := app.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: tc.scope}); err != nil || !strings.Contains(release.Value, "token-2") {
				t.Fatalf("Mint = %q, %v; want ada's token", release.Value, err)
			}
			if revoked := github.takeRevoked(); len(revoked) != 0 {
				t.Fatalf("revokes of a released token = %q, want none", revoked)
			}
		})
	}
}

func TestAValueTokenProfileReleasesTheBareToken(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	github := newProfileGitHub(t)
	app := secrets.GitHubApp{Base: github.server.URL, HTTP: github.server.Client()}
	minted, err := app.Mint(t.Context(), secrets.MintRequest{Value: githubAppValue(t, "123456", key), GitHub: &secrets.GitHubScope{
		Accounts: []string{"ada"}, Permissions: map[string]string{"contents": "read"}, Value: githubname.ValueToken,
	}})
	if err != nil || minted.Value != "token-2" {
		t.Fatalf("Mint of a value-token profile = %q, %v; want ada's token alone", minted.Value, err)
	}
	if want := "2026-10-23T13:00:00Z"; minted.Expires.UTC().Format("2006-01-02T15:04:05Z") != want {
		t.Fatalf("Mint expires = %v, want the token's own, %s", minted.Expires, want)
	}
}

func TestAValueTokenScopeOfTwoInstalledAccountsGetsNoToken(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	github := newProfileGitHub(t)
	app := secrets.GitHubApp{Base: github.server.URL, HTTP: github.server.Client()}
	minted, err := app.Mint(t.Context(), secrets.MintRequest{Value: githubAppValue(t, "123456", key), GitHub: &secrets.GitHubScope{
		Accounts: []string{"acme-org", "ada"}, Permissions: map[string]string{"contents": "read"}, Value: githubname.ValueToken,
	}})
	if minted.Value != "" || !errors.Is(err, secrets.ErrMintSeveralInstallations) || !strings.Contains(err.Error(), "Acme-Org") || !strings.Contains(err.Error(), "ada") {
		t.Fatalf("Mint of a value-token scope of two installed accounts = %q, %v; want ErrMintSeveralInstallations naming both installations", minted.Value, err)
	}
	if _, tokens := github.take(); len(tokens) != 0 {
		t.Fatalf("GitHub received %d token requests, want none", len(tokens))
	}
}

func TestAValueTokenProfileOfAnAccountWithTwoInstallationsIsRefusedBeforeAnyToken(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	stand := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"Ada": 3, "ada": 2}})
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(service.Close)
	service.AnswerWith(stand.Answer)
	app := secrets.GitHubApp{Base: service.URL(), HTTP: http.DefaultClient}
	value := githubAppValue(t, "123456", key)
	tokenRequests := func() int {
		asked := 0
		for _, seen := range service.Requests() {
			if seen.Method == http.MethodPost && strings.HasSuffix(seen.Path, "/access_tokens") {
				asked++
			}
		}
		return asked
	}

	bare := readScope("ada")
	bare.Value = githubname.ValueToken
	for _, check := range []bool{false, true} {
		minted, err := app.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: bare, Check: check})
		if minted.Value != "" || !errors.Is(err, secrets.ErrMintSeveralInstallations) || !errors.Is(err, secrets.ErrMintNarrowingRefused) || !strings.Contains(err.Error(), "ada") || !strings.Contains(err.Error(), "more than one installation") {
			t.Fatalf("Mint (check %t) of a value-token profile of an account with two installations = %q, %v; want ErrMintSeveralInstallations, inside ErrMintNarrowingRefused, naming the account and its installations", check, minted.Value, err)
		}
		if asked := tokenRequests(); asked != 0 {
			t.Fatalf("Mint (check %t) sent GitHub %d token requests; want none", check, asked)
		}
	}

	minted, err := app.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: readScope("ada")})
	if err != nil || !strings.Contains(minted.Value, `"Ada"`) || !strings.Contains(minted.Value, `"ada"`) {
		t.Fatalf("Mint of the installations form of that scope = %q, %v; want a token of each installation", minted.Value, err)
	}
}

func TestAMintWithNoProfileScopeIsRefused(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	github := newProfileGitHub(t)
	app := secrets.GitHubApp{Base: github.server.URL, HTTP: github.server.Client()}
	for _, check := range []bool{false, true} {
		minted, err := app.Mint(t.Context(), secrets.MintRequest{Value: githubAppValue(t, "123456", key), Check: check})
		if minted.Value != "" || secrets.MintErrorClass(err) != "refused" || !strings.Contains(err.Error(), "profile") {
			t.Fatalf("Mint (check %t) with no scope = %q, %v (class %s); want class refused naming the profile", check, minted.Value, err, secrets.MintErrorClass(err))
		}
	}
	if requests, _ := github.take(); requests != 0 {
		t.Fatalf("GitHub received %d requests, want none", requests)
	}
}

func TestAnAppScopeSignsAndAsksGitHubNothing(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	github := newProfileGitHub(t)
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	app := secrets.GitHubApp{Base: github.server.URL, HTTP: github.server.Client(), Now: func() time.Time { return now }}
	scope := &secrets.GitHubScope{Accounts: []string{"acme-org"}, Permissions: map[string]string{"metadata": "read"}, Value: githubname.ValueApp}
	var released string
	for _, check := range []bool{false, true} {
		minted, err := app.Mint(t.Context(), secrets.MintRequest{Value: githubAppValue(t, "123456", key), GitHub: scope, Check: check})
		if err != nil {
			t.Fatalf("Mint (check %t) of an app scope: %v", check, err)
		}
		verifyAppJWT(t, "Bearer "+minted.Value, &key.PublicKey, "123456", now)
		if want := now.Add(9 * time.Minute); !minted.Expires.Equal(want) || minted.LeftOut != nil {
			t.Errorf("Mint (check %t) of an app scope expires %v, leaving out %v; want the token's exp, %v, and nothing left out", check, minted.Expires, minted.LeftOut, want)
		}
		released = minted.Value
	}
	app.GiveBack(t.Context(), "github.alice.app", released, githubname.ValueApp)
	if requests, tokens := github.take(); requests != 0 || len(tokens) != 0 {
		t.Errorf("GitHub received %d requests, %d of them token requests; want none for the App's own token", requests, len(tokens))
	}
	if revoked := github.takeRevoked(); len(revoked) != 0 {
		t.Errorf("GitHub was asked to revoke %d tokens; want none for a JSON Web Token", len(revoked))
	}
}

func TestAProfileOfRepositoriesOfTwoAccountsMintsEachAccountWithItsOwn(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	github := newProfileGitHub(t)
	app := secrets.GitHubApp{Base: github.server.URL, HTTP: github.server.Client()}
	value := githubAppValue(t, "123456", key)

	minted, err := app.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: &secrets.GitHubScope{
		Accounts: []string{"acme-org", "ada"}, Repositories: []string{"acme-org/proofs", "ada/lean"}, Permissions: map[string]string{"contents": "read"}, Value: githubname.ValueInstallations,
	}})
	if err != nil {
		t.Fatalf("Mint of repositories of two accounts: %v", err)
	}
	bodies := map[string]string{}
	_, tokens := github.take()
	for _, token := range tokens {
		bodies[token.installation] = token.body
	}
	if want := map[string]string{
		"1": `{"repositories":["proofs"],"permissions":{"contents":"read"}}`,
		"2": `{"repositories":["lean"],"permissions":{"contents":"read"}}`,
	}; len(tokens) != 2 || !reflect.DeepEqual(bodies, want) {
		t.Fatalf("token requests = %+v; want acme-org's (1) naming proofs alone and ada's (2) naming lean alone", tokens)
	}
	var got mintedGitHubApp
	if err := json.Unmarshal([]byte(minted.Value), &got); err != nil || got.Installations["Acme-Org"].Token != "token-1" || got.Installations["ada"].Token != "token-2" || len(got.Installations) != 2 {
		t.Fatalf("Mint value = %q (%v); want both accounts' tokens", minted.Value, err)
	}

	refused, err := app.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: &secrets.GitHubScope{
		Accounts: []string{"acme-org", "ada"}, Repositories: []string{"ada/lean"}, Permissions: map[string]string{"contents": "read"}, Value: githubname.ValueInstallations,
	}})
	if refused.Value != "" || !errors.Is(err, secrets.ErrMintNarrowingRefused) || !strings.Contains(err.Error(), "acme-org") {
		t.Fatalf("Mint of an account holding none of the scope's repositories = %q, %v; want ErrMintNarrowingRefused naming acme-org", refused.Value, err)
	}
	if requests, _ := github.take(); requests != 0 {
		t.Fatalf("GitHub received %d requests, want none", requests)
	}
}

func TestAProfileAccountWithNoInstallationMintsNothing(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	github := newProfileGitHub(t)
	app := secrets.GitHubApp{Base: github.server.URL, HTTP: github.server.Client()}
	value := githubAppValue(t, "123456", key)

	_, err = app.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: readScope("grace")})
	if !errors.Is(err, secrets.ErrMintNoInstallation) || secrets.MintErrorClass(err) != "refused" || !strings.Contains(err.Error(), "grace") || !strings.Contains(err.Error(), "has no installation on") {
		t.Fatalf("Mint for an account with no installation = %v (class %s); want ErrMintNoInstallation naming the account", err, secrets.MintErrorClass(err))
	}
	if _, tokens := github.take(); len(tokens) != 0 {
		t.Fatalf("token requests %v for an account with no installation, want none", tokens)
	}

	minted, err := app.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: readScope("ada", "grace")})
	if err != nil || !strings.Contains(minted.Value, "token-2") {
		t.Fatalf("Mint for ada and grace = %q, %v; want ada's token", minted.Value, err)
	}
	if _, tokens := github.take(); len(tokens) != 1 || tokens[0].installation != "2" {
		t.Fatalf("token requests = %+v, want ada's alone", tokens)
	}
}

func TestGitHubsRefusalOfAProfilesTokenNamesTheLikelyCause(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	github := newProfileGitHub(t)
	github.setAnswer(func(string, []byte) (int, any) {
		return http.StatusUnprocessableEntity, map[string]string{"message": "There is at least one repository that does not exist or is not accessible to the parent installation."}
	})
	app := secrets.GitHubApp{Base: github.server.URL, HTTP: github.server.Client()}
	value := githubAppValue(t, "123456", key)

	for _, tc := range []struct {
		name     string
		scope    *secrets.GitHubScope
		mentions []string
	}{
		{"repositories", &secrets.GitHubScope{Accounts: []string{"ada"}, Repositories: []string{"ada/proofs", "ada/widgets"}, Permissions: map[string]string{"contents": "read"}, Value: githubname.ValueInstallations},
			[]string{"422", "ada", "proofs, widgets"}},
		{"every repository", readScope("ada"), []string{"422", "ada", "contents: read"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := app.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: tc.scope})
			if secrets.MintErrorClass(err) != "narrowing" || !errors.Is(err, secrets.ErrMintNarrowingRefused) {
				t.Fatalf("Mint = %v (class %s), want class narrowing", err, secrets.MintErrorClass(err))
			}
			for _, want := range tc.mentions {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("Mint = %v, want it to name %q", err, want)
				}
			}
			if strings.Contains(err.Error(), "parent installation") {
				t.Fatalf("Mint = %v quotes GitHub's own text", err)
			}
			if errors.Is(err, secrets.ErrMintEmptyCut) {
				t.Fatalf("Mint = %v reads as an empty cut; GitHub refused a request that named permissions", err)
			}
		})
	}
}

func TestGitHubAppMintKeepsARateLimited422Upstream(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	github := newProfileGitHub(t)
	retry, clock, _ := testRetry(atTheTop)
	app := secrets.GitHubApp{Base: github.server.URL, HTTP: github.server.Client(), Retry: retry}
	value := githubAppValue(t, "123456", key)
	scope := &secrets.GitHubScope{Accounts: []string{"ada"}, Repositories: []string{"ada/proofs"}, Permissions: map[string]string{"contents": "read"}, Value: githubname.ValueInstallations}

	for _, tc := range []struct {
		name    string
		headers http.Header
		message string
	}{
		{"no requests left", http.Header{"X-Ratelimit-Remaining": {"0"}}, "Validation Failed"},
		{"a secondary rate limit", nil, "You have exceeded a secondary rate limit. Please wait a few minutes before you try again."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github.setHeaders(tc.headers)
			github.setAnswer(func(string, []byte) (int, any) {
				return http.StatusUnprocessableEntity, map[string]string{"message": tc.message}
			})
			github.take()
			_, err := app.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: scope})
			if secrets.MintErrorClass(err) != "upstream" || !strings.Contains(err.Error(), "rate limit") || strings.Contains(err.Error(), "proofs") || strings.Contains(err.Error(), "few minutes") {
				t.Fatalf("Mint = %v (class %s), want class upstream naming the rate limit, not the scope or GitHub's text", err, secrets.MintErrorClass(err))
			}
			if _, tokens := github.take(); len(tokens) != 1 || secrets.MintAttempts(err) != 1 {
				t.Fatalf("Mint made %d token requests (%d attempts); want one, since a rate limit naming no wait ends the mint", len(tokens), secrets.MintAttempts(err))
			}
		})
	}
	if waits := clock.slept(); len(waits) != 0 {
		t.Fatalf("the mints waited %v; want no wait", waits)
	}
}

func TestGitHubAppMintStillRefusesWhenGitHubDoesNotRevoke(t *testing.T) {
	t.Parallel()
	var logged logtest.Buffer
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	github := newProfileGitHub(t)
	github.setRevokeStatus(http.StatusInternalServerError)
	github.setAnswer(func(installation string, body []byte) (int, any) {
		status, answer := asGitHubAnswers(installation, body)
		answer.(map[string]any)["permissions"] = map[string]string{"contents": "write", "metadata": "read"}
		return status, answer
	})
	retry, _, _ := testRetry(atTheTop)
	app := secrets.GitHubApp{Base: github.server.URL, HTTP: github.server.Client(), Retry: retry, Log: slog.New(slog.NewTextHandler(&logged, nil))}

	release, err := app.Mint(t.Context(), secrets.MintRequest{Value: githubAppValue(t, "123456", key), GitHub: readScope("ada")})
	if release.Value != "" || secrets.MintErrorClass(err) != "upstream" {
		t.Fatalf("Mint = %q, %v (class %s), want nothing released and class upstream", release.Value, err, secrets.MintErrorClass(err))
	}
	if revoked := github.takeRevoked(); !reflect.DeepEqual(revoked, []string{"Bearer token-2", "Bearer token-2", "Bearer token-2"}) {
		t.Fatalf("revokes at GitHub = %q, want three, each as the refused token", revoked)
	}
	if line := logged.String(); !strings.Contains(line, "level=WARN") || !strings.Contains(line, "did not revoke") || strings.Contains(line, "token-2") {
		t.Fatalf("log = %q, want a WARN line that GitHub did not revoke the token, without the token", line)
	}
}

func TestGitHubAppMintReadsARetriedRevokesRefusalAsRevoked(t *testing.T) {
	t.Parallel()
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	wider := reply{status: http.StatusCreated, body: `{"token":"token-7","expires_at":"2026-11-14T13:00:00Z","permissions":{"contents":"write","metadata":"read"}}`}
	revokedAndLost := reply{lost: true}
	badCredentials := reply{status: http.StatusUnauthorized, body: `{"message":"Bad credentials"}`}
	notFound := reply{status: http.StatusNotFound, body: `{"message":"Not Found"}`}
	for _, tc := range []struct {
		name    string
		revokes []reply
		warned  bool
	}{
		{"the first answer lost, then GitHub's 401", []reply{revokedAndLost, badCredentials}, false},
		{"the first answer lost, then a 404", []reply{revokedAndLost, notFound}, false},
		{"a 401 to the first DELETE", []reply{badCredentials}, true},
		{"a 404 to the first DELETE", []reply{notFound}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var logged logtest.Buffer
			retry, _, _ := testRetry(atTheBottom)
			up := newScripted(t, append([]reply{installed, wider}, tc.revokes...)...)
			app := secrets.GitHubApp{Base: up.server.URL, HTTP: up.server.Client(), Retry: retry, Log: slog.New(slog.NewTextHandler(&logged, nil))}
			release, err := app.Mint(t.Context(), secrets.MintRequest{Type: "github-app", Value: githubAppValue(t, "1", key), GitHub: readScope("acme")})
			if release.Value != "" || secrets.MintErrorClass(err) != "upstream" || !strings.Contains(err.Error(), "a level past the request") {
				t.Fatalf("Mint = %q, %v (class %s); want nothing released and class upstream naming the level", release.Value, err, secrets.MintErrorClass(err))
			}
			var deletes int
			for _, request := range up.requests() {
				if request.method == http.MethodDelete && request.path == "/installation/token" {
					deletes++
				}
			}
			if deletes != len(tc.revokes) {
				t.Fatalf("Mint sent %d revokes; want %d", deletes, len(tc.revokes))
			}
			if warned := strings.Contains(logged.String(), "did not revoke"); warned != tc.warned {
				t.Fatalf("log = %q; a line saying GitHub did not revoke the token: %t, want %t", logged.String(), warned, tc.warned)
			}
		})
	}
}

func TestGitHubAppMintReadsTheAnswerToAScopeAtTheMaximum(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	github := newProfileGitHub(t)
	github.setAnswer(func(installation string, body []byte) (int, any) {
		status, answer := asGitHubAnswers(installation, body)
		repositories := answer.(map[string]any)["repositories"].([]map[string]string)
		for _, repository := range repositories {
			repository["description"] = strings.Repeat("x", 40<<10)
		}
		return status, answer
	})
	app := secrets.GitHubApp{Base: github.server.URL, HTTP: github.server.Client(), Retry: &secrets.Retry{
		Bound: func(time.Duration, func()) func() bool { return func() bool { return true } },
	}}
	names := make([]string, githubname.MaxNarrowedRepositories)
	for i := range names {
		names[i] = fmt.Sprintf("ada/repo-%03d", i)
	}

	release, err := app.Mint(t.Context(), secrets.MintRequest{Value: githubAppValue(t, "123456", key), GitHub: &secrets.GitHubScope{
		Accounts: []string{"ada"}, Repositories: names, Permissions: map[string]string{"contents": "read"}, Value: githubname.ValueInstallations,
	}})
	if err != nil || !strings.Contains(release.Value, "token-2") {
		t.Fatalf("Mint naming %d repositories = %q, %v; want ada's token", len(names), release.Value, err)
	}
	if revoked := github.takeRevoked(); len(revoked) != 0 {
		t.Fatalf("revokes at GitHub = %q, want none", revoked)
	}
}
