package daemon

import (
	"net/http"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The cleanup proves the sibling's head on main, then reads the pull request before it closes it.
// A push of main processed in that read moves the ref the proof used: the cleanup must not close
// on that proof, and proves the head again on its retry. A rewind that drops the head leaves the
// pull request open; a push that keeps the head still closes it.
func TestSiblingCleanupDoesNotWriteAfterTheProvedDefaultRefMoves(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		rewind    bool
		wantState string
		wantCalls int
	}{
		{name: "rewind", rewind: true, wantState: "open"},
		{name: "forward", wantState: "closed", wantCalls: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b", needs: []string{"a"}})
			closing := &closingGitHub{}
			branch := rig.branch(t, "a")
			rig.pullRequestsOnGitHub(t, closing, branch, rig.branch(t, "b"))
			rewind := rig.github.Head(t, "main")
			client := githubrest.Client{Token: "test", API: githubrest.RepositoryAPI(rig.runner.githubAPI, ghrepo.MustParse("acme/widgets"))}
			if err := client.Post(t.Context(), "/merges", map[string]string{"base": "main", "head": branch}, nil); err != nil {
				t.Fatal(err)
			}
			proved := rig.github.Head(t, "main")
			if proved == rewind {
				t.Fatal("the sibling was not integrated into the default branch")
			}
			rig.merge(t, 2)
			var id int64
			if err := rig.pool.QueryRow(t.Context(), `select id from outbox where kind = $1`, string(record.OutboxKindTaskPullRequestsClose)).Scan(&id); err != nil {
				t.Fatalf("read the cleanup row: %v", err)
			}

			// The push in the read moves main back to before the merge, or forward to a commit on
			// top of it, made here and taken off main again until the read.
			after := rewind
			if !tc.rewind {
				after = rig.github.Commit(t, "main", map[string]string{"later.txt": "later work\n"}, "Advance main")
				if output, err := exec.Command("git", "--git-dir", rig.github.Dir(), "update-ref", "refs/heads/main", proved, after).CombinedOutput(); err != nil {
					t.Fatalf("take the later commit off main until the read: %v: %s", err, output)
				}
			}

			// The executor compares before it reads the live pull request. Move main in that
			// read, and commit the push's fact before the write is authorized.
			var moved atomic.Bool
			rig.runner.githubAPI = githubtest.Server(t, githubtest.Spec{Record: closing.closed, Handle: func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/pulls/1" && moved.CompareAndSwap(false, true) {
					cmd := exec.CommandContext(r.Context(), "git", "--git-dir", rig.github.Dir(), "update-ref", "refs/heads/main", after, proved)
					if output, err := cmd.CombinedOutput(); err != nil {
						t.Errorf("move main before the close checkpoint: %v: %s", err, output)
						http.Error(w, "test could not move main", http.StatusInternalServerError)
						return
					}
					if _, err := intake.ApplyFact(r.Context(), rig.pool, "test", "push-during-cleanup", intake.BasePush{
						Repo: "acme/widgets", Branch: "main", Before: proved, After: after,
					}, rig.runner.handlers...); err != nil {
						t.Errorf("apply the default-branch push before the checkpoint: %v", err)
						http.Error(w, "test could not record the push", http.StatusInternalServerError)
						return
					}
				}
				if !closing.comment(w, r) && !rig.github.Handler(w, r) {
					githubtest.Unexpected(t, w, r)
				}
			}})
			err := rig.execute(id)
			if !moved.Load() || rig.github.Head(t, "main") != after {
				t.Fatal("the push never reached the default branch")
			}
			if err == nil || !strings.Contains(err.Error(), "moved after the ancestry read") || len(closing.calls()) != 0 {
				t.Fatalf("cleanup after the processed push answered %v and GitHub received %q; want a retry to prove the head again and no writes",
					err, closing.calls())
			}
			var due time.Time
			if err := rig.pool.QueryRow(t.Context(), `select next_at from outbox where id = $1`, id).Scan(&due); err != nil {
				t.Fatalf("read the retried cleanup: %v", err)
			}
			if err := rig.executeAt(id, due.Add(time.Second)); err != nil {
				t.Fatalf("retry the cleanup at the moved main: %v", err)
			}
			if got := rig.pullRequestStates()[1]; got != tc.wantState || len(closing.calls()) != tc.wantCalls {
				t.Fatalf("after the retry at the moved main, #1 is %s and GitHub received %q; want %s and %d writes",
					got, closing.calls(), tc.wantState, tc.wantCalls)
			}
		})
	}
}
