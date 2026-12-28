package appauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// A stopped reviewer's approval writes with a lease narrowed to its claim's own repository. The
// exchange must name that repository, the lease must be cached apart from the owner-wide write
// lease, and a request that names no repository must be refused rather than served a wider token.
func TestARepositoryWriteTokenNamesItsRepositoryAndIsCachedApart(t *testing.T) {
	key, privatePEM := testAppKey(t)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jwt := r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/app/installations":
			fmt.Fprint(w, `[{"id":77,"account":{"login":"acme"}}]`)
		case "/app/installations/77":
			verifyAppJWT(t, jwt[len("Bearer "):], &key.PublicKey, now, "67890")
			fmt.Fprint(w, installationGranting("77", grantedEverythingAsked))
		case "/app/installations/77/access_tokens":
			verifyAppJWT(t, jwt[len("Bearer "):], &key.PublicKey, now, "67890")
			raw, asked := askedInExchange(t, r)
			mu.Lock()
			bodies = append(bodies, raw)
			exchange := len(bodies)
			mu.Unlock()
			fmt.Fprint(w, mintedFor(fmt.Sprintf("installation-%d", exchange), now.Add(time.Hour), asked.Permissions))
		case "/app":
			fmt.Fprint(w, `{"slug":"legion-implementer"}`)
		case "/users/legion-implementer[bot]":
			fmt.Fprint(w, `{"id":100000001}`)
		default:
			t.Fatalf("unexpected GitHub path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	tokens := New(config.GitHubApps{
		Implement: config.GitHubApp{AppID: "12345", PrivateKey: privatePEM},
		Review:    config.GitHubApp{AppID: "67890", PrivateKey: privatePEM},
	}, Options{BaseURL: server.URL, HTTPClient: server.Client(), Now: func() time.Time { return now }})

	repo, err := ghrepo.Parse("the claim's repository", "Acme/legion")
	if err != nil {
		t.Fatal(err)
	}
	scoped, ok := any(tokens).(RepositoryWriteTokens)
	if !ok {
		t.Fatal("the token manager serves no repository-scoped write credential")
	}
	narrow, err := scoped.RepositoryWriteToken(context.Background(), Review, repo)
	if err != nil {
		t.Fatalf("repository write token: %v", err)
	}
	wide, err := tokens.Token(context.Background(), Review, "acme")
	if err != nil {
		t.Fatalf("owner-wide write token: %v", err)
	}
	again, err := scoped.RepositoryWriteToken(context.Background(), Review, repo)
	if err != nil {
		t.Fatalf("cached repository write token: %v", err)
	}
	if narrow.Token != "installation-1" || wide.Token != "installation-2" || again.Token != "installation-1" {
		t.Fatalf("narrow=%q wide=%q again=%q, want installation-1, installation-2, installation-1: the narrowed lease was served for the owner-wide ask or the other way about",
			narrow.Token, wide.Token, again.Token)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("GitHub took %d exchanges, want 2: %v", len(bodies), bodies)
	}
	if !strings.Contains(bodies[0], `"repositories":["legion"]`) {
		t.Errorf("the narrowed exchange asked %s, and it names no single repository", bodies[0])
	}
	if strings.Contains(bodies[1], `"repositories"`) {
		t.Errorf("the owner-wide exchange asked %s, and it names repositories, which narrows live behaviour", bodies[1])
	}
}

func TestARepositoryWriteTokenRefusesWithNoRepository(t *testing.T) {
	t.Parallel()
	_, privatePEM := testAppKey(t)
	tokens := New(config.GitHubApps{Review: config.GitHubApp{AppID: "67890", PrivateKey: privatePEM}}, Options{})
	if _, err := tokens.RepositoryWriteToken(context.Background(), Review, ghrepo.Repository{}); err == nil ||
		!strings.Contains(err.Error(), "requires the claim's repository") {
		t.Fatalf("a token asked with no repository answered %v, want a refusal naming the claim's repository", err)
	}
}

// A token command is given the owner, the read-only flag and the lease role, never a repository,
// so it cannot mint a lease narrowed to one. The ask is refused, and no owner-wide token is
// served in its place: the command must not even run.
func TestARepositoryWriteTokenRefusesATokenCommandThatCannotNarrow(t *testing.T) {
	t.Parallel()
	ran := filepath.Join(t.TempDir(), "ran")
	tokens := New(config.GitHubApps{
		Review: config.GitHubApp{AppID: "67890", TokenCommand: "touch " + ran + "; printf '{\"token\":\"owner-wide\",\"expires_at\":\"2099-01-01T00:00:00Z\"}'"},
	}, Options{})
	repo, err := ghrepo.Parse("the claim's repository", "Acme/legion")
	if err != nil {
		t.Fatal(err)
	}
	lease, err := tokens.RepositoryWriteToken(context.Background(), Review, repo)
	if err == nil || !errors.Is(err, ErrNoRepositoryScope) {
		t.Fatalf("a narrowed ask of a token-command App answered lease %+v, error %v, want a refusal naming no repository scope", lease, err)
	}
	if lease.Token != "" {
		t.Errorf("the refusal carried token %q: no owner-wide token may be served for a narrowed ask", lease.Token)
	}
	if _, statErr := os.Stat(ran); statErr == nil {
		t.Error("the token command ran for an ask it cannot serve; it must be refused before the command")
	}
}
