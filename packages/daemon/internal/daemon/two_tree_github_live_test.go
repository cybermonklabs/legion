//go:build e2e

package daemon

import (
	"bytes"
	"io"
	"net/http"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func (r *lateCompletionLive) setGitHubPull(merged bool) {
	pull := map[string]any{"number": r.number, "state": "open", "mergeable": true, "mergeable_state": "clean",
		"base": map[string]any{"ref": "main", "sha": r.head, "repo": map[string]string{"full_name": liveRepo}},
		"head": map[string]any{"ref": claim.IssueBranch(r.key), "sha": r.head, "repo": map[string]string{"full_name": liveRepo}}}
	listed := []any{pull}
	if merged {
		pull["state"] = "closed"
		pull["merged"] = true
		pull["merge_commit_sha"] = r.head
		listed = []any{}
	}
	r.github.mu.Lock()
	r.github.also["/pulls/"+strconv.Itoa(r.number)] = pull
	r.github.also["/pulls"] = listed
	r.github.also["/git/ref/heads/main"] = map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": r.head}}
	r.github.mu.Unlock()
}

func (r *lateCompletionLive) serveLateGitHub(w http.ResponseWriter, request *http.Request) {
	if request.URL.Path == "/repos/"+liveRepo+"/pulls/"+strconv.Itoa(r.number) {
		r.github.mu.Lock()
		pull, ok := r.github.also["/pulls/"+strconv.Itoa(r.number)]
		r.github.mu.Unlock()
		if ok {
			r.github.write(w, pull)
			return
		}
	}
	r.github.ServeHTTP(w, request)
}

func (r *lateCompletionLive) proxyGitHub(w http.ResponseWriter, request *http.Request) bool {
	if request.URL.Path == "/graphql" {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return true
		}
		request.Body = io.NopCloser(bytes.NewReader(body))
		_, batch := liveBatchQuery(request)
		request.Body = io.NopCloser(bytes.NewReader(body))
		if !batch {
			return false
		}
		r.github.ServeHTTP(w, request)
		return true
	}
	if len(request.URL.Path) >= len("/repos/") && request.URL.Path[:len("/repos/")] == "/repos/" {
		r.serveLateGitHub(w, request)
		return true
	}
	return false
}

func legionPlanted206() {
	x := 206
	x = x // planted 206
	_ = x
}
