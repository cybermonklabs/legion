//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
)

// assertChildWaiting fails if task of issue has left its wait while child is still open. It reads
// the task first and the child after, so a child that closes in between fails nothing.
func (f *composedOutside) assertChildWaiting(label, issue, task, child string) {
	f.t.Helper()
	slot := f.workflow(label, issue).slot(f.t, task)
	if (slot.Ready || slot.Attempt != "") && f.readClose(label+"-child", child).State != "closed" {
		f.t.Fatalf("%s: %s/%s left its wait before the child's verified close: %+v", label, issue, task, slot)
	}
}

// sourceGitHub sends one request to the source repository's GitHub stand-in and fails unless it answers want.
func (f *composedOutside) sourceGitHub(label, method, path string, body any, want int) []byte {
	f.t.Helper()
	status, answer := dispatchAnswerWith(f.t, f.home.github, method, "/repos/"+composedSourceRepo+path, body, func(*http.Request) {})
	if status != want {
		f.t.Fatalf("%s: HTTP %d %s, want %d", label, status, answer, want)
	}
	return answer
}

func (f *composedOutside) sourceGitHubInto(label, method, path string, body any, want int, into any) {
	f.t.Helper()
	if answer := f.sourceGitHub(label, method, path, body, want); json.Unmarshal(answer, into) != nil {
		f.t.Fatalf("%s: undecodable answer %s", label, answer)
	}
}

// sourceTreeBlob answers the blob id of file in the tree of commit, or "" where the tree holds none.
func (f *composedOutside) sourceTreeBlob(commit, file string) string {
	f.t.Helper()
	var tree struct {
		Tree []struct {
			Path string `json:"path"`
			Type string `json:"type"`
			SHA  string `json:"sha"`
		} `json:"tree"`
	}
	f.sourceGitHubInto("read the tree of "+commit, http.MethodGet, "/git/trees/"+commit+"?recursive=1", nil, http.StatusOK, &tree)
	for _, entry := range tree.Tree {
		if entry.Path == file && entry.Type == "blob" {
			return entry.SHA
		}
	}
	return ""
}
