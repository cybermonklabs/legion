package answertools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/ciphertest"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

type ghMint struct {
	rig    *ciphertest.GitHubRig
	world  *githubtest.World
	writes int
	reads  int
	mu     sync.Mutex
	minted []mintObservation
}

type mintObservation struct {
	requested []string
	grant     githubtest.Grant
}

func newGHMint(t *testing.T, w *githubtest.World) *ghMint {
	t.Helper()
	m := &ghMint{world: w}
	server := httptest.NewServer(http.HandlerFunc(m.github))
	t.Cleanup(server.Close)
	m.rig = ciphertest.NewGitHubRig(t, server.URL, "101", "acme", []string{"acme/claim", "acme/sibling"})
	return m
}

func (m *ghMint) Read(ctx context.Context, agent ghtool.Agent) (ghconfig.Bundle, error) {
	if agent.Session != m.rig.RuntimeID() {
		return ghconfig.Bundle{}, fmt.Errorf("Cipher read does not name the registered fixture session")
	}
	m.mu.Lock()
	m.reads++
	m.mu.Unlock()
	read, err := m.rig.Mint(ctx, "GITHUB_READ", agent.Repository.Owner(), agent.Repository.Name())
	if err != nil {
		return ghconfig.Bundle{}, err
	}
	return ghconfig.Bundle{Default: "acme", Dirs: map[string]ghconfig.Rendered{"acme": ghconfig.Render(read.Token, "agent", read.ExpiresAt)}}, nil
}

func (m *ghMint) Write(ctx context.Context, agent ghtool.Agent, repo ghrepo.Repository) (ghconfig.Rendered, error) {
	if agent.Session != m.rig.RuntimeID() {
		return ghconfig.Rendered{}, fmt.Errorf("Cipher write does not name the registered fixture session")
	}
	m.writes++
	write, err := m.rig.Mint(ctx, "GITHUB_WRITE", repo.Owner(), repo.Name())
	if err != nil {
		return ghconfig.Rendered{}, err
	}
	return ghconfig.Render(write.Token, "agent", write.ExpiresAt), nil
}

// requested is how many read credentials the tool asked for, and how many tokens Cipher minted.
func (m *ghMint) requested() (reads, mints int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reads, len(m.minted)
}

func (m *ghMint) github(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	const installations = "/app/installations"
	const tokenMint = installations + "/1000003/access_tokens"
	if r.URL.Path != "/installation/token" && strings.Count(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ".") != 2 {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == installations:
		_, _ = fmt.Fprint(w, `[{"id":1000003,"account":{"login":"acme"},"permissions":{"contents":"write","metadata":"read","issues":"write","pull_requests":"write"}}]`)
	case r.Method == http.MethodPost && r.URL.Path == tokenMint:
		var request struct {
			Repositories []string          `json:"repositories"`
			Permissions  map[string]string `json:"permissions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		grant, err := m.world.Token("agent", "acme", request.Permissions["contents"] != "write", request.Repositories...)
		if err != nil {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		repos := make([]map[string]string, 0, len(grant.Repositories))
		for _, name := range grant.Repositories {
			repos = append(repos, map[string]string{"name": name})
		}
		selection := "selected"
		if len(repos) == 0 {
			selection = "all"
		}
		m.mu.Lock()
		m.minted = append(m.minted, mintObservation{request.Repositories, grant})
		m.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"token": grant.Token, "expires_at": time.Now().Add(time.Hour),
			"permissions": request.Permissions, "repository_selection": selection, "repositories": repos})
	case r.Method == http.MethodDelete && r.URL.Path == "/installation/token":
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (m *ghMint) assertGrant(t *testing.T, role, method, path string, status int, access string, want ...string) githubtest.Grant {
	t.Helper()
	m.mu.Lock()
	observations := slices.Clone(m.minted)
	m.mu.Unlock()
	for _, req := range m.world.Requests() {
		if req.Method != method || req.Path != path || req.Status != status {
			continue
		}
		for _, mint := range observations {
			if mint.grant.Token != req.Token {
				continue
			}
			got := m.repositories(t, mint.grant.Token)
			if !slices.Equal(mint.requested, want) || !slices.Equal(got, want) || req.Access != access || req.App != "agent" || req.Owner != "acme" {
				t.Fatalf("the %s token is not limited to the claim's repository grant: asked %v, listed %v (%s)", role, mint.requested, got, req.Access)
			}
			return mint.grant
		}
	}
	t.Fatalf("the successful %s call used no token minted by Cipher", role)
	return githubtest.Grant{}
}

func (m *ghMint) repositories(t *testing.T, token string) []string {
	t.Helper()
	next := m.world.URL() + "/installation/repositories?per_page=1"
	var repos []string
	for page := 0; next != "" && page < 10; page++ {
		code, link, body := httpCall(t, token, http.MethodGet, next, "")
		var list struct {
			Total        int `json:"total_count"`
			Repositories []struct {
				Name string `json:"name"`
			} `json:"repositories"`
		}
		if code != http.StatusOK || json.Unmarshal(body, &list) != nil || len(list.Repositories) != 1 {
			t.Fatalf("installation repository page %d did not return one repository (HTTP %d)", page+1, code)
		}
		repos = append(repos, list.Repositories[0].Name)
		if link == "" {
			if len(repos) != list.Total {
				t.Fatalf("installation listing ended after %d of %d repositories", len(repos), list.Total)
			}
			return repos
		}
		path, _, ok := strings.Cut(strings.TrimPrefix(link, "<"), `>; rel="next"`)
		if !ok || !strings.HasPrefix(path, m.world.URL()+"/installation/repositories?") {
			t.Fatal("installation repository listing returned no valid next page")
		}
		next = path
	}
	t.Fatal("installation repository listing did not finish")
	return nil
}

func httpCall(t *testing.T, token, method, target, data string) (int, string, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, target, strings.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, response.Header.Get("Link"), body
}
