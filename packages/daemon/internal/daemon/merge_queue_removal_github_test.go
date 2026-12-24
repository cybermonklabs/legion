package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

type dequeueAnswer string

const (
	dequeueOpen        dequeueAnswer = "open"
	dequeueMerged      dequeueAnswer = "merged"
	dequeueUnavailable dequeueAnswer = "unavailable"
)

type dequeueGitHub struct {
	url   string
	mu    sync.Mutex
	pulls map[int]*dequeuePull
}

type dequeuePull struct {
	issue     dequeueIssue
	answer    dequeueAnswer
	reads     int
	mergedAt  time.Time
	hold      chan struct{}
	heldReads int
}

func newDequeueGitHub(t *testing.T) *dequeueGitHub {
	t.Helper()
	g := &dequeueGitHub{pulls: map[int]*dequeuePull{}}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+workflowAppToken+"-read" {
			if answerRoleFileRead(w, r) {
				return
			}
			t.Logf("the GitHub stand-in has no answer for the read token's %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		if !fromTheDaemon(t, w, r, workflowAppToken) {
			return
		}
		g.wait(r)
		if r.Method == http.MethodGet && g.answered(w, r.URL.Path) {
			return
		}
		t.Logf("the GitHub stand-in has no answer for %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}})
	return g
}

func (g *dequeueGitHub) serve(issue dequeueIssue) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[issue.number] = &dequeuePull{issue: issue, answer: dequeueOpen}
}

func (g *dequeueGitHub) answer(number int, answer dequeueAnswer) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[number].answer = answer
}

func (g *dequeueGitHub) reads(number int) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pulls[number].reads
}

func (g *dequeueGitHub) startRead(number int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pulls[number].reads >= 1
}

func (g *dequeueGitHub) holdRead(number int) (release func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	hold := make(chan struct{})
	g.pulls[number].hold = hold
	var once sync.Once
	return func() { once.Do(func() { close(hold) }) }
}

func (g *dequeueGitHub) heldReads(number int) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pulls[number].heldReads
}

func (g *dequeueGitHub) wait(r *http.Request) {
	g.mu.Lock()
	pull, _, tail := g.pullAt(r.URL.Path)
	if r.Method != http.MethodGet || pull == nil || tail != "" || pull.hold == nil {
		g.mu.Unlock()
		return
	}
	hold := pull.hold
	pull.hold = nil
	pull.heldReads++
	g.mu.Unlock()
	select {
	case <-hold:
	case <-r.Context().Done():
	}
}

func (g *dequeueGitHub) answered(w http.ResponseWriter, path string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	rest, ours := strings.CutPrefix(path, "/repos/"+startedAgainRepo)
	if !ours {
		other, isRepository := strings.CutPrefix(path, "/repos/")
		if parts := strings.Split(other, "/"); !isRepository || len(parts) != 2 {
			return false
		}
		return g.write(w, map[string]string{"full_name": other, "default_branch": "main"})
	}
	switch {
	case rest == "":
		return g.write(w, map[string]string{"full_name": startedAgainRepo, "default_branch": "main"})
	case rest == "/pulls":
		return g.write(w, []any{})
	}
	pull, n, tail := g.pullAt(path)
	if pull == nil {
		return false
	}
	if tail != "" {
		return false
	}
	pull.reads++
	answer := map[string]any{
		"number": n, "state": "open", "merged": false, "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", startedAgainRepo, n),
		"mergeable": true, "mergeable_state": "clean", "base": map[string]string{"ref": "main"},
		"head": map[string]string{"ref": claim.IssueBranch(pull.issue.key), "sha": pull.issue.head},
	}
	switch pull.answer {
	case dequeueMerged:
		answer["state"], answer["merged"], answer["merge_commit_sha"] = "closed", true, dequeueHead(7000+n)
		if !pull.mergedAt.IsZero() {
			answer["merged_at"] = pull.mergedAt
		}
	case dequeueUnavailable:
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `{"message":"Server Error"}`)
		return true
	}
	return g.write(w, answer)
}

func answerRoleFileRead(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
	parts := strings.SplitN(rest, "/", 3)
	if !isRepository || len(parts) != 3 {
		return false
	}
	switch tail := parts[2]; {
	case tail == "git/ref/heads/main":
		_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"`+repositoriesGitHubHead+`","type":"commit"}}`)
	case strings.HasPrefix(tail, "contents/.legion/roles/"):
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	case tail == "git/trees/"+repositoriesGitHubHead:
		_, _ = io.WriteString(w, `{"sha":"`+repositoriesGitHubHead+`","tree":[],"truncated":false}`)
	default:
		return false
	}
	return true
}

func (g *dequeueGitHub) pullAt(path string) (*dequeuePull, int, string) {
	numbered, isPull := strings.CutPrefix(path, "/repos/"+startedAgainRepo+"/pulls/")
	number, tail, _ := strings.Cut(numbered, "/")
	n, err := strconv.Atoi(number)
	if !isPull || err != nil {
		return nil, 0, ""
	}
	return g.pulls[n], n, tail
}

func (g *dequeueGitHub) write(w http.ResponseWriter, value any) bool {
	_ = json.NewEncoder(w).Encode(value)
	return true
}
