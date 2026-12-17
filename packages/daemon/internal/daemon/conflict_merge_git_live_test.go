//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type conflictFilesMergeGate struct {
	mu                sync.Mutex
	t                 *testing.T
	github            *liveGitHub
	worker, base      string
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
	if approved != head {
		question := req.Clone(req.Context())
		question.URL = &url.URL{RawQuery: url.Values{"base": {conflictBase}, "from": {approved}, "to": {head}}.Encode()}
		answer := httptest.NewRecorder()
		conflictFilesForward(g.t, g.worker, liveRepo, g.base, answer, question)
		var carry dispatch.ForwardMergeAnswer
		if answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &carry) != nil || !carry.Read {
			g.t.Errorf("the review rule could not read the real worker: HTTP %d, %s", answer.Code, answer.Body.String())
			http.Error(w, "the review carry could not be read", http.StatusBadGateway)
			return
		}
		if !carry.Carries() {
			http.Error(w, "the required approval does not stand at the head", http.StatusMethodNotAllowed)
			return
		}
	}
	if err := json.NewEncoder(w).Encode(map[string]any{"merged": true, "sha": head}); err != nil {
		g.t.Error(err)
	}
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
