package githubtest

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestAPullRequestMergesOnlyOnceItsCheckPasses opens a pull request whose head's check fails, is
// refused its merge, moves its head to a commit whose check passes, and merges it: base then holds
// a merge commit whose second parent is the head.
func TestAPullRequestMergesOnlyOnceItsCheckPasses(t *testing.T) {
	repo := GitRepository(t, "scratch", "calc", "main")
	repo.Commit(t, "main", map[string]string{"check.sh": "test \"$(cat answer)\" = 4\n", "answer": "5\n"}, "a wrong answer")
	repo.Commit(t, "fix", map[string]string{"answer": "3\n"}, "another wrong answer")
	pulls := NewPulls(repo, "check.sh", "scratch-check", time.Minute)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !pulls.Handler(w, r) {
			Unexpected(t, w, r)
		}
	}))
	defer server.Close()
	call := func(method, path string, body any) (int, map[string]any) {
		t.Helper()
		encoded, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, server.URL+path, bytes.NewReader(encoded))
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var answer map[string]any
		_ = json.NewDecoder(response.Body).Decode(&answer)
		return response.StatusCode, answer
	}
	status, created := call(http.MethodPost, "/repos/scratch/calc/pulls", map[string]string{"title": "fix", "head": "fix", "base": "main"})
	if status != http.StatusCreated || created["number"] != float64(1) {
		t.Fatalf("create = %d %v", status, created)
	}
	settled := func(sha string) string {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			if state, conclusion, _, ok := pulls.CheckOf(sha); ok && state == "completed" {
				return conclusion
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("the check of %s did not complete", sha)
		return ""
	}
	if got := settled(repo.Head(t, "fix")); got != "failure" {
		t.Fatalf("the check of a wrong answer = %s, want failure", got)
	}
	if status, answer := call(http.MethodPut, "/repos/scratch/calc/pulls/1/merge", nil); status != http.StatusMethodNotAllowed {
		t.Fatalf("merge of a failing head = %d %v, want 405", status, answer)
	}
	head := repo.Commit(t, "fix", map[string]string{"answer": "4\n"}, "the right answer")
	if status, read := call(http.MethodGet, "/repos/scratch/calc/pulls/1", nil); status != http.StatusOK || read["head"].(map[string]any)["sha"] != head {
		t.Fatalf("read = %d %v, want head %s", status, read, head)
	}
	if got := settled(head); got != "success" {
		t.Fatalf("the check of the right answer = %s, want success", got)
	}
	if status, runs := call(http.MethodGet, "/repos/scratch/calc/commits/"+head+"/check-runs", nil); status != http.StatusOK || runs["total_count"] != float64(1) {
		t.Fatalf("check-runs = %d %v", status, runs)
	}
	status, merged := call(http.MethodPut, "/repos/scratch/calc/pulls/1/merge", nil)
	if status != http.StatusOK || merged["merged"] != true {
		t.Fatalf("merge = %d %v", status, merged)
	}
	if got := repo.Head(t, "main"); got != merged["sha"] {
		t.Fatalf("main is %s after the merge, want %v", got, merged["sha"])
	}
	if status, again := call(http.MethodPut, "/repos/scratch/calc/pulls/1/merge", nil); status != http.StatusMethodNotAllowed {
		t.Fatalf("a second merge = %d %v, want 405", status, again)
	}
	if calls := pulls.Calls(); len(calls) != 6 {
		t.Fatalf("the stand-in recorded %d calls, want the 6 the test made: %v", len(calls), calls)
	}
	// CheckRef starts the check of main's merge commit, which no pull request's head is.
	if sha, _, _, _ := pulls.CheckRef("main"); sha != merged["sha"] {
		t.Fatalf("CheckRef(main) = %s, want %v", sha, merged["sha"])
	}
	if got := settled(repo.Head(t, "main")); got != "success" {
		t.Fatalf("the check of main after the merge = %s, want success", got)
	}
	if sha, _, _, _ := pulls.CheckRef("no-such-branch"); sha != "" {
		t.Fatalf("CheckRef(no-such-branch) = %q, want none", sha)
	}
}
