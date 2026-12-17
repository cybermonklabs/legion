//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// conflictFilesMergeGate is GitHub's merge of the proof's pull request under the repository's rules
// (PUT /pulls/{number}/merge): the head's required check passed, and an approval of the head, or of
// a head the head merges the base into (carries). Every other request goes to the proof's GitHub.
type conflictFilesMergeGate struct {
	mu                sync.Mutex
	t                 *testing.T
	github            *liveGitHub
	approved, checked string
}

func (g *conflictFilesMergeGate) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPut || req.URL.Path != "/repos/"+liveRepo+"/pulls/"+strconv.Itoa(g.github.number)+"/merge" {
		g.github.ServeHTTP(w, req)
		return
	}
	var input struct {
		SHA string `json:"sha"`
	}
	if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	g.mu.Lock()
	approved, checked := g.approved, g.checked
	g.mu.Unlock()
	g.github.mu.Lock()
	head := g.github.sha
	g.github.mu.Unlock()
	if input.SHA != head {
		http.Error(w, "the requested commit is not the pull request's head", http.StatusConflict)
		return
	}
	if checked != head {
		http.Error(w, "the required check has not passed at the head", http.StatusMethodNotAllowed)
		return
	}
	if approved == "" {
		http.Error(w, "the required approval has not been submitted", http.StatusMethodNotAllowed)
		return
	}
	if approved != head && !g.carries(approved, head) {
		http.Error(w, "the required approval does not stand at the head", http.StatusMethodNotAllowed)
		return
	}
	if err := json.NewEncoder(w).Encode(map[string]any{"merged": true, "sha": head}); err != nil {
		g.t.Error(err)
	}
}

// carries says whether the repository's rule carries an approval of approved to head, whoever
// pushed it: head is a merge commit whose parents are approved and a commit of the pull request's
// base, its head or an ancestor of it, as the proof's repository holds them.
func (g *conflictFilesMergeGate) carries(approved, head string) bool {
	github := g.github
	github.mu.Lock()
	repo, base := github.repository(), github.base
	github.mu.Unlock()
	out, err := github.git.Try(repo, "git", "--git-dir", repo, "rev-list", "--parents", "-n", "1", head)
	parents := strings.Fields(out)
	if err != nil || len(parents) < 3 || parents[0] != head || !slices.Contains(parents[1:], approved) {
		return false
	}
	for _, parent := range parents[1:] {
		if parent == approved {
			continue
		}
		if _, err := github.git.Try(repo, "git", "--git-dir", repo, "merge-base", "--is-ancestor", parent, "refs/heads/"+base); err == nil {
			return true
		}
	}
	return false
}

func (g *conflictFilesMergeGate) approve(head string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.approved = head
}

func (g *conflictFilesMergeGate) settle(head string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checked = head
}

func (g *conflictFilesMergeGate) attempt(head string, want int) {
	g.t.Helper()
	body, err := json.Marshal(map[string]string{"sha": head})
	if err != nil {
		g.t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPut, fmt.Sprintf("%s/repos/%s/pulls/%d/merge", g.github.url, liveRepo, g.github.number), bytes.NewReader(body))
	if err != nil {
		g.t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		g.t.Fatal(err)
	}
	defer response.Body.Close()
	message, err := io.ReadAll(response.Body)
	if err != nil {
		g.t.Fatal(err)
	}
	if response.StatusCode != want {
		g.t.Fatalf("merge of %s answered HTTP %d, want %d: %s", head, response.StatusCode, want, message)
	}
	g.t.Logf("merge gate at %s: HTTP %d: %s", head, response.StatusCode, bytes.TrimSpace(message))
}
