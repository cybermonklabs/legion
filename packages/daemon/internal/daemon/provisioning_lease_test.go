package daemon

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

type provisioningTokenRequest struct {
	installation string
	permissions  map[string]string
}

type provisioningInstallation struct {
	id      string
	owner   string
	granted map[string]string
	answer  func(w http.ResponseWriter, permissions map[string]string)
}

type provisioningGitHub struct {
	tokens *appauth.Manager

	mu       sync.Mutex
	requests []provisioningTokenRequest
}

func (g *provisioningGitHub) requestsTo(installation string) []provisioningTokenRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	var requests []provisioningTokenRequest
	for _, request := range g.requests {
		if request.installation == installation {
			requests = append(requests, request)
		}
	}
	return requests
}

func provisioningStandIn(t *testing.T, installations ...provisioningInstallation) *provisioningGitHub {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	privatePEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	byID := make(map[string]provisioningInstallation, len(installations))
	for _, installation := range installations {
		byID[installation.id] = installation
	}
	github := &provisioningGitHub{}
	server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/app/installations":
			discovered := make([]string, 0, len(installations))
			for _, installation := range installations {
				discovered = append(discovered, fmt.Sprintf(`{"id":%s,"account":{"login":%q}}`, installation.id, installation.owner))
			}
			fmt.Fprintf(w, "[%s]", strings.Join(discovered, ","))
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/app/installations/"), "/access_tokens")
			installation, known := byID[id]
			if !known {
				t.Errorf("a token request for the unknown installation %q", id)
				http.NotFound(w, r)
				return
			}
			permissions := exchangeBody(t, r)
			github.mu.Lock()
			github.requests = append(github.requests, provisioningTokenRequest{installation: id, permissions: permissions})
			github.mu.Unlock()
			installation.answer(w, permissions)
		case strings.HasPrefix(r.URL.Path, "/app/installations/"):
			id := strings.TrimPrefix(r.URL.Path, "/app/installations/")
			installation, known := byID[id]
			if !known {
				t.Errorf("a permissions read of the unknown installation %q", id)
				http.NotFound(w, r)
				return
			}
			granted, err := json.Marshal(installation.granted)
			if err != nil {
				t.Errorf("encode %s's granted permissions: %v", installation.owner, err)
			}
			fmt.Fprintf(w, `{"id":%s,"permissions":%s}`, id, granted)
		case r.URL.Path == "/app":
			fmt.Fprint(w, `{"slug":"legion-test"}`)
		case strings.HasPrefix(r.URL.Path, "/users/"):
			fmt.Fprint(w, `{"id":42}`)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	github.tokens = appauth.New(config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", PrivateKey: privatePEM},
		Review:    config.GitHubApp{AppID: "2", PrivateKey: privatePEM},
	}, appauth.Options{BaseURL: server.URL, HTTPClient: server.Client(), Stderr: io.Discard})
	return github
}

func exchangeBody(t *testing.T, r *http.Request) map[string]string {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("read a token request's body: %v", err)
		return nil
	}
	if len(body) == 0 {
		return nil
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Errorf("decode the token request body %q: %v", body, err)
		return nil
	}
	for _, field := range []string{"repositories", "repository_ids"} {
		if _, present := payload[field]; present {
			t.Errorf("the installation-wide token request names %q: %s", field, body)
		}
	}
	var permissions map[string]string
	if raw, present := payload["permissions"]; present {
		if err := json.Unmarshal(raw, &permissions); err != nil {
			t.Errorf("decode token request permissions: %v", err)
		}
	}
	return permissions
}

func mintedToken(w http.ResponseWriter, token string, permissions map[string]string) {
	held, _ := json.Marshal(permissions)
	fmt.Fprintf(w, `{"token":%q,"expires_at":%q,"repository_selection":"all","permissions":%s}`,
		token, time.Now().Add(time.Hour).Format(time.RFC3339), held)
}

func provisioningRefusal(w http.ResponseWriter) {
	w.WriteHeader(http.StatusUnprocessableEntity)
	fmt.Fprint(w, `{"message":"Validation Failed","errors":[{"resource":"Permission","code":"invalid"}]}`)
}

// The Sandbox runtime's provisioning token is a reading lease: implementTokens mints the
// implement App's installation token on the owner of the repository the pod clones, narrowed to
// the read lease's set cut to what the installation is granted — here contents, pull requests,
// Actions, metadata, checks and commit statuses — each at read: reads alone, which is all a
// clone, a fetch and a repository cache need (INFRA-1254, INFRA-513).
// Four installations, one per case, so no case's mints or cached leases reach another's:
//
//   - one granted writeSet, an installation grant wider than the implement App's write set in
//     statuses, less issues, security events and attestations: the one request names the reading
//     set cut to that grant (readingSet) and no repository, and that token is served;
//   - one not granted Actions: the mint asks for what the installation is granted of the reading
//     set, so the one request leaves actions out and the adapter is served that token, with no
//     second call;
//   - one that refuses the reading request: the refusal is returned as it came and nothing else
//     is minted: the App's own write token would be a wider credential, handed to the process
//     that provisions a pod, so a refused reading lease fails the mint rather than hand it out;
//   - one in GitHub's trouble (a 500): the error is returned as it came, with no second mint and
//     nothing logged.
func TestTheProvisioningTokenIsAReadingLease(t *testing.T) {
	t.Parallel()
	const (
		readingOwner = "acme-reading"
		narrowOwner  = "acme-no-actions"
		refusedOwner = "acme-no-reading"
		flakyOwner   = "acme-flaky"

		readingInstallation = "11"
		narrowInstallation  = "22"
		refusedInstallation = "33"
		flakyInstallation   = "44"
	)
	readingRepo := ghrepo.MustParse(readingOwner + "/legion")
	narrowRepo := ghrepo.MustParse(narrowOwner + "/legion")
	refusedRepo := ghrepo.MustParse(refusedOwner + "/legion")
	flakyRepo := ghrepo.MustParse(flakyOwner + "/legion")
	readingSet := map[string]string{"contents": "read", "pull_requests": "read", "actions": "read",
		"metadata": "read", "checks": "read", "statuses": "read"}
	withoutActions := map[string]string{"contents": "read", "pull_requests": "read", "metadata": "read",
		"checks": "read", "statuses": "read"}
	writeSet := map[string]string{"actions": "write", "checks": "read", "contents": "write",
		"metadata": "read", "pull_requests": "write", "statuses": "write", "workflows": "write"}
	withoutActionsGranted := map[string]string{"checks": "read", "contents": "write",
		"metadata": "read", "pull_requests": "write", "statuses": "write", "workflows": "write"}
	allRead := func(permissions map[string]string) bool {
		for _, access := range permissions {
			if access != "read" {
				return false
			}
		}
		return len(permissions) > 0
	}

	github := provisioningStandIn(t,
		provisioningInstallation{id: readingInstallation, owner: readingOwner, granted: writeSet,
			answer: func(w http.ResponseWriter, permissions map[string]string) {
				mintedToken(w, "reading-lease", permissions)
			}},
		provisioningInstallation{id: narrowInstallation, owner: narrowOwner, granted: withoutActionsGranted,
			answer: func(w http.ResponseWriter, permissions map[string]string) {
				if permissions["actions"] != "" {
					provisioningRefusal(w)
					return
				}
				mintedToken(w, "narrowed-lease", permissions)
			}},
		provisioningInstallation{id: refusedInstallation, owner: refusedOwner, granted: writeSet,
			answer: func(w http.ResponseWriter, permissions map[string]string) {
				if allRead(permissions) {
					provisioningRefusal(w)
					return
				}
				mintedToken(w, "own-installation-token", permissions)
			}},
		provisioningInstallation{id: flakyInstallation, owner: flakyOwner, granted: writeSet,
			answer: func(w http.ResponseWriter, _ map[string]string) {
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, `{"message":"Server Error"}`)
			}},
	)
	adapter := newImplementTokens(github.tokens, func(repo ghrepo.Repository) ghrepo.Repository { return repo })
	ctx := context.Background()

	token, err := adapter.Token(ctx, readingRepo)
	if err != nil || token != "reading-lease" {
		t.Fatalf("the token for %s = %q, %v; want the reading lease", readingRepo, token, err)
	}
	requests := github.requestsTo(readingInstallation)
	if len(requests) != 1 {
		t.Fatalf("%d token requests for %s, want the one read mint: %+v", len(requests), readingRepo, requests)
	}
	if !maps.Equal(requests[0].permissions, readingSet) {
		t.Fatalf("the token request asked for %v, want %v", requests[0].permissions, readingSet)
	}

	token, err = adapter.Token(ctx, narrowRepo)
	if err != nil || token != "narrowed-lease" {
		t.Fatalf("the token for %s = %q, %v; want the lease narrowed past actions", narrowRepo, token, err)
	}
	requests = github.requestsTo(narrowInstallation)
	if len(requests) != 1 {
		t.Fatalf("%d token requests for %s, want the one mint the granted cut makes: %+v", len(requests), narrowRepo, requests)
	}
	if !maps.Equal(requests[0].permissions, withoutActions) {
		t.Fatalf("the token request asked for %v, want %v: the reading set without actions", requests[0].permissions, withoutActions)
	}

	token, err = adapter.Token(ctx, refusedRepo)
	if !appauth.NarrowingRefused(err) || token != "" {
		t.Fatalf("the token for %s = %q, %v; want the refusal returned and no token", refusedRepo, token, err)
	}
	requests = github.requestsTo(refusedInstallation)
	if len(requests) != 1 {
		t.Fatalf("%d token requests for %s, want the read mint alone: %+v", len(requests), refusedRepo, requests)
	}
	if !maps.Equal(requests[0].permissions, readingSet) {
		t.Fatalf("the token request asked for %v, want the reading set %v", requests[0].permissions, readingSet)
	}

	token, err = adapter.Token(ctx, flakyRepo)
	var transient *appauth.TransientError
	if !errors.As(err, &transient) || token != "" {
		t.Fatalf("the token for %s = %q, %v; want GitHub's trouble returned", flakyRepo, token, err)
	}
	if errors.Is(err, appauth.ErrNarrowingRefused) {
		t.Fatalf("a 500 = %v, want it never read as the narrowing the installation refused", err)
	}
	requests = github.requestsTo(flakyInstallation)
	if len(requests) == 0 {
		t.Fatalf("no token request for %s, want the read mint that failed", flakyRepo)
	}
	for _, request := range requests {
		if request.permissions["contents"] != "read" {
			t.Fatalf("a token request for %s asked for %v, want no mint of the App's write token: %+v", flakyRepo, request.permissions, requests)
		}
	}
}

// Provisioning two repositories on the same owner reuses one installation-wide reading lease.
func TestProvisioningReusesTheInstallationReadingLeaseAcrossRepositories(t *testing.T) {
	t.Parallel()
	grant := map[string]string{"contents": "write", "metadata": "read"}
	github := provisioningStandIn(t, provisioningInstallation{
		id: "77", owner: "acme", granted: grant,
		answer: func(w http.ResponseWriter, permissions map[string]string) {
			mintedToken(w, "installation-read", permissions)
		},
	})
	adapter := newImplementTokens(github.tokens, func(repo ghrepo.Repository) ghrepo.Repository { return repo })
	for _, name := range []string{"acme/widgets", "acme/gadgets"} {
		token, err := adapter.Token(context.Background(), ghrepo.MustParse(name))
		if err != nil || token != "installation-read" {
			t.Fatalf("the token for %s = %q, %v; want the installation reading lease", name, token, err)
		}
	}
	requests := github.requestsTo("77")
	if len(requests) != 1 {
		t.Fatalf("the two repositories made %d token requests, want one shared lease: %+v", len(requests), requests)
	}
	if want := map[string]string{"contents": "read", "metadata": "read"}; !maps.Equal(requests[0].permissions, want) {
		t.Errorf("the shared lease requested %v, want %v", requests[0].permissions, want)
	}
}

// A 422 carrying GitHub's rate limit is GitHub's trouble and not its answer about the
// installation, and the adapter tells the two apart so that a caller reading its failure reads
// a rate limit as nothing about what the account grants: the trouble is returned as it came,
// and the next provisioning asks again.
func TestARateLimited422OfTheProvisioningReadIsNoFallbackToTheWriteToken(t *testing.T) {
	t.Parallel()
	const (
		limitedOwner        = "acme-rate-limited"
		limitedInstallation = "55"
	)
	limitedRepo := ghrepo.MustParse(limitedOwner + "/legion")
	writeSet := map[string]string{"actions": "write", "checks": "read", "contents": "write",
		"metadata": "read", "pull_requests": "write", "statuses": "write", "workflows": "write"}

	github := provisioningStandIn(t,
		provisioningInstallation{id: limitedInstallation, owner: limitedOwner, granted: writeSet,
			answer: func(w http.ResponseWriter, _ map[string]string) {
				w.WriteHeader(http.StatusUnprocessableEntity)
				fmt.Fprint(w, `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`)
			}},
	)
	adapter := newImplementTokens(github.tokens, func(repo ghrepo.Repository) ghrepo.Repository { return repo })

	token, err := adapter.Token(context.Background(), limitedRepo)
	var transient *appauth.TransientError
	if !errors.As(err, &transient) || token != "" {
		t.Fatalf("the token for %s = %q, %v; want GitHub's trouble returned", limitedRepo, token, err)
	}
	if appauth.NarrowingRefused(err) {
		t.Fatalf("a rate-limited 422 = %v, want it never read as the narrowing the installation refused", err)
	}
	for _, request := range github.requestsTo(limitedInstallation) {
		if request.permissions["contents"] != "read" {
			t.Fatalf("a token request asked for %v, want the reading lease and no second mint", request.permissions)
		}
	}
}
