package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestTheForwardCarryReadUsesGitHubsCommitGraph(t *testing.T) {
	t.Parallel()
	const repo, issue, branch = "acme/widgets", "LEGION-208", "legion/LEGION-208"
	origin := githubtest.GitRepository(t, "acme", "widgets", "main")
	origin.Commit(t, "main", map[string]string{"a.go": "base\n", "b.go": "same\n", "c.go": "old\n"}, "starting tree")
	passed := origin.Commit(t, branch, map[string]string{"a.go": "task\n"}, "task changes a.go")
	main := origin.Commit(t, "main", map[string]string{"a.go": "main\n", "c.go": "new\n"}, "main changes a.go and c.go")
	other := origin.Commit(t, "other", map[string]string{"a.go": "other\n"}, "another task starts at main")
	plain := origin.Commit(t, branch, map[string]string{"b.go": "ordinary edit\n"}, "ordinary commit")

	git := fixturegit.Isolated(t, t.TempDir()).With("GIT_AUTHOR_NAME=Legion test", "GIT_AUTHOR_EMAIL=legion@example.invalid",
		"GIT_COMMITTER_NAME=Legion test", "GIT_COMMITTER_EMAIL=legion@example.invalid", "GIT_ALLOW_PROTOCOL=file")
	root := t.TempDir()
	work := filepath.Join(root, "worker")
	git.Run(root, "git", "clone", "--quiet", origin.Dir(), work)
	merge := func(name, left, right, edit string) string {
		t.Helper()
		git.Run(work, "git", "checkout", "--quiet", "--detach", left)
		if out, err := git.Try(work, "git", "merge", "--no-ff", "--no-commit", right); err == nil || !strings.Contains(out, "CONFLICT") {
			t.Fatalf("merge %s did not produce the fixture conflict: %v: %s", name, err, out)
		}
		git.Run(work, "git", "checkout", "--ours", "--", "a.go")
		git.Run(work, "git", "add", "a.go")
		if edit == "b.go" {
			git.Run(work, "git", "checkout", plain, "--", "b.go")
		} else if edit == "c.go" {
			git.Run(work, "git", "checkout", passed, "--", "c.go")
		}
		git.Run(work, "git", "commit", "--quiet", "-m", name)
		git.Run(work, "git", "push", "--quiet", "origin", "HEAD:refs/heads/"+name)
		return strings.TrimSpace(git.Out(work, "git", "rev-parse", "HEAD"))
	}
	resolved := merge("resolved", passed, main, "")
	extra := merge("extra", passed, main, "b.go")
	dropped := merge("dropped", passed, main, "c.go")
	reverse := merge("reverse", main, passed, "")
	foreign := merge("foreign", passed, other, "")
	laterMain := origin.Commit(t, "main", map[string]string{"d.go": "later\n"}, "main moves again")
	git.Run(work, "git", "fetch", "--quiet", "origin", "main")
	git.Run(work, "git", "checkout", "--quiet", "--detach", extra)
	git.Run(work, "git", "merge", "--quiet", "--no-ff", "-m", "merge main again", laterMain)
	git.Run(work, "git", "push", "--quiet", "origin", "HEAD:refs/heads/twice")
	twice := strings.TrimSpace(git.Out(work, "git", "rev-parse", "HEAD"))

	for _, tc := range []struct {
		name, head         string
		want, fail, legacy bool
	}{
		{name: "conflict resolution", head: resolved, want: true},
		{name: "extra edit", head: extra, want: true},
		{name: "dropped main edit", head: dropped, want: true},
		{name: "reversed parents", head: reverse, want: true},
		{name: "two main merges", head: twice, want: true},
		{name: "other task contains main but is not on main", head: foreign},
		{name: "ordinary commit", head: plain},
		{name: "parent read unavailable", head: resolved, fail: true},
		{name: "legacy observation needs no read", head: resolved, legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			read := record.ForwardMergeRead{ID: "carry-read", Generation: 1, Task: planwords.DefaultTask,
				Repo: repo, Number: 42, From: passed, Head: tc.head, BaseBranch: "join", Carry: !tc.legacy}
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: issue, Project: "LEGION", Tree: issue, Repo: repo,
					GitHubRepo: repo, DefaultBranch: "main", Title: "forward carry", Phase: phase.Merging, Generation: 1,
					Status: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Merging); err != nil {
					return err
				}
				return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: issue, Repo: repo,
					Number: read.Number, Branch: branch, Base: read.BaseBranch, HeadSHA: read.Head, Failing: []string{},
					ForwardRead: &record.ForwardRead{ForwardMergeRead: read}})
			}); err != nil {
				t.Fatal(err)
			}
			var requests atomic.Int32
			github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
				requests.Add(1)
				if pair, ok := strings.CutPrefix(req.URL.Path, "/repos/"+repo+"/compare/"); ok && req.Method == http.MethodGet {
					if tc.fail {
						http.Error(w, "parent read unavailable", http.StatusServiceUnavailable)
						return
					}
					from, to, ok := strings.Cut(pair, "...")
					if from == "main" {
						from = laterMain
					}
					out, err := git.Try(work, "git", "rev-list", "--reverse", "--parents", to, "^"+from, "--")
					back, errBack := git.Try(work, "git", "rev-list", "--count", from, "^"+to, "--")
					if !ok || err != nil || errBack != nil {
						http.NotFound(w, req)
						return
					}
					commits := make([]map[string]any, 0)
					for line := range strings.Lines(out) {
						parts := strings.Fields(line)
						parents := make([]map[string]string, 0, len(parts)-1)
						for _, sha := range parts[1:] {
							parents = append(parents, map[string]string{"sha": sha})
						}
						commits = append(commits, map[string]any{"sha": parts[0], "parents": parents})
					}
					status := "identical"
					switch ahead, behind := len(commits) > 0, strings.TrimSpace(back) != "0"; {
					case ahead && behind:
						status = "diverged"
					case ahead:
						status = "ahead"
					case behind:
						status = "behind"
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"status": status, "total_commits": len(commits),
						"base_commit": map[string]string{"sha": from}, "commits": commits})
					return
				}
				if !origin.Handler(w, req) {
					http.NotFound(w, req)
				}
			}})
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
			runner := &outbox{pool: pool, records: records, log: quietLogger(), tokens: outboxTokens{}, githubAPI: github,
				handlers: []intake.Handler{engine}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, issue, read, time.Now().UTC()))
			err := runner.execute(t.Context(), row)
			if tc.fail {
				if err == nil || !strings.Contains(err.Error(), "503") {
					t.Fatalf("execute = %v, want an unread parent response for retry", err)
				}
			} else if err != nil {
				t.Fatalf("read commit graph from GitHub: %v", err)
			}
			var answer *dispatch.ForwardMergeAnswer
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				pr, err := records.PullRequestByNumber(ctx, tx, repo, read.Number)
				if err == nil && pr != nil && pr.ForwardRead != nil {
					answer = pr.ForwardRead.Answer
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if tc.fail {
				if answer != nil {
					t.Fatalf("unread graph recorded an answer: %+v", answer)
				}
				return
			}
			if tc.legacy {
				if requests.Load() != 0 || answer == nil || answer.Read {
					t.Fatalf("legacy row sent %d GitHub reads and recorded %+v, want no read", requests.Load(), answer)
				}
				return
			}
			if answer == nil || tc.want && answer.Base != laterMain || answer.From != passed || answer.To != tc.head {
				t.Fatalf("answer = %+v, want the GitHub graph result of %s to %s (base %s for a carry)", answer, passed, tc.head, laterMain)
			}
			if got, decided := answer.Carries(); !decided || got != tc.want {
				t.Fatalf("answer = %+v, want carry = %v", answer, tc.want)
			}
			first := requests.Load()
			if err := runner.execute(t.Context(), row); err != nil || requests.Load() != first || first == 0 {
				t.Fatalf("replay = %v with %d GitHub requests, want nil and the first attempt's %d requests", err, requests.Load(), first)
			}
		})
	}
}
