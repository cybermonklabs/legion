package githubtest

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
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

// Pull and check responses are read while the background check completes and a merge writes
// the pull's state. The combined status must describe one locked snapshot, not a conclusion
// from after its output was read. Run this path under the race detector too.
func TestPullResponsesStayConsistentWhileChecksFinishAndMerge(t *testing.T) {
	repo := GitRepository(t, "scratch", "concurrent", "main")
	release := filepath.Join(t.TempDir(), "finish-check")
	repo.Commit(t, "fix", map[string]string{
		"check.sh": "while [ ! -f " + strconv.Quote(release) + " ]; do sleep 0.01; done\nprintf 'check passed\\n'\n",
	}, "a checked change")
	pulls := NewPulls(repo, "check.sh", "scratch-check", time.Minute)
	call := func(method, path string, body any) (int, map[string]any) {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Error(err)
			return 0, nil
		}
		response := httptest.NewRecorder()
		if !pulls.Handler(response, httptest.NewRequest(method, "/repos/scratch/concurrent"+path, bytes.NewReader(encoded))) {
			t.Errorf("Pulls did not serve %s %s", method, path)
		}
		var answer map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Errorf("%s %s answered %s: %v", method, path, response.Body, err)
		}
		return response.Code, answer
	}
	if status, answer := call(http.MethodPost, "/pulls", map[string]string{"title": "fix", "head": "fix", "base": "main"}); status != http.StatusCreated {
		t.Fatalf("create = %d %v, want 201", status, answer)
	}
	stop := make(chan struct{})
	started := make(chan struct{}, 4)
	var readers sync.WaitGroup
	readers.Add(4)
	for range 4 {
		go func() {
			defer readers.Done()
			first := true
			for {
				select {
				case <-stop:
					return
				default:
				}
				if status, answer := call(http.MethodGet, "/pulls/1", nil); status != http.StatusOK {
					t.Errorf("read = %d %v, want 200", status, answer)
				}
				if status, answer := call(http.MethodGet, "/commits/fix/check-runs", nil); status != http.StatusOK || answer["total_count"] != float64(1) {
					t.Errorf("check-runs = %d %v, want 200 with one check", status, answer)
				}
				status, answer := call(http.MethodGet, "/commits/fix/status", nil)
				if status != http.StatusOK || answer["total_count"] != float64(1) {
					t.Errorf("combined status = %d %v, want 200 with one status", status, answer)
				} else if answer["state"] == "success" {
					statuses := answer["statuses"].([]any)
					if description := statuses[0].(map[string]any)["description"]; description != "check passed" {
						t.Errorf("successful combined status describes %v, want check passed", description)
					}
				}
				if first {
					started <- struct{}{}
					first = false
				}
			}
		}()
	}
	defer func() { close(stop); readers.Wait() }()
	for range 4 {
		testwait.Receive(t, "a reader observes the in-progress check", started)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	sha := repo.Head(t, "fix")
	testwait.Eventually(t, "the concurrent pull's check passes", func() bool {
		status, conclusion, _, ok := pulls.CheckOf(sha)
		return ok && status == "completed" && conclusion == "success"
	})
	if status, answer := call(http.MethodPut, "/pulls/1/merge", nil); status != http.StatusOK || answer["merged"] != true {
		t.Fatalf("merge = %d %v, want 200 merged", status, answer)
	}
	if status, answer := call(http.MethodGet, "/pulls/1", nil); status != http.StatusOK || answer["state"] != "closed" || answer["merged"] != true {
		t.Fatalf("read after merge = %d %v, want the closed merged pull", status, answer)
	}
}
