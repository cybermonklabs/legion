package appauth

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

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
			fmt.Fprint(w, mintedFor(fmt.Sprintf("installation-%d", exchange), now.Add(time.Hour), asked.Permissions, asked.Repositories...))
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
	scoped, ok := any(tokens).(RepositoryTokens)
	if !ok {
		t.Fatal("the token manager serves no repository-scoped write credential")
	}
	role := RepositoryLeaseRole{App: Review, Profile: "reviewer"}
	narrow, err := scoped.RepositoryToken(context.Background(), role, repo)
	if err != nil {
		t.Fatalf("repository write token: %v", err)
	}
	wide, err := tokens.Token(context.Background(), Review, "acme")
	if err != nil {
		t.Fatalf("owner-wide write token: %v", err)
	}
	again, err := scoped.RepositoryToken(context.Background(), role, repo)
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
	if _, err := tokens.RepositoryToken(context.Background(), RepositoryLeaseRole{App: Review}, ghrepo.Repository{}); err == nil ||
		!strings.Contains(err.Error(), "requires its repository") {
		t.Fatalf("a token asked with no repository answered %v, want a refusal naming the claim's repository", err)
	}
}

func TestARepositoryWriteTokenRefusesATokenCommandThatCannotNarrow(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	github := &fakeTokenGitHub{slug: "review", appID: "67890", repos: []string{"acme/legion", "acme/other"}}
	server := github.serve(t)
	command := fmt.Sprintf(`test "$LEGION_GITHUB_OWNER" = acme/legion && test "$LEGION_GITHUB_ROLE" = reviewer && `+
		`printf '%%s' '{"installations":{"acme":{"installation_id":77,"token":"ghs_fixture","expires_at":%q}}}'`,
		now.Add(time.Hour).Format(time.RFC3339))
	role := RepositoryLeaseRole{App: Review, Profile: "reviewer"}
	repo := ghrepo.MustParse("acme/legion")
	mint := func() (Lease, error) {
		tokens := New(config.GitHubApps{Review: config.GitHubApp{AppID: "67890", TokenCommand: command}}, Options{
			BaseURL: server.URL, HTTPClient: server.Client(), Now: func() time.Time { return now },
		})
		defer tokens.Close()
		return tokens.RepositoryToken(t.Context(), role, repo)
	}
	if lease, err := mint(); err == nil || lease.Token != "" {
		t.Fatalf("the installation-wide command result released a repository write lease: %v", err)
	}
	github.mu.Lock()
	github.repos = []string{"acme/legion"}
	github.mu.Unlock()
	if lease, err := mint(); err != nil || lease.Token == "" {
		t.Fatalf("the command did not release the exact repository: %v", err)
	}
}
