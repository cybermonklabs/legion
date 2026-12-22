package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// baseGitHub is GitHub's REST API for acme/widgets as an implementer's completion reads it: the
// list of the open pull requests on the branch the read asks for, which lists the pull request
// open holds for that branch, its head and its base branches of acme/widgets itself, and none for
// any other branch. A test changes open between calls.
type baseGitHub struct {
	mu   sync.Mutex
	open map[string]openPull
}

// openPull is one open pull request of baseGitHub. An empty head uses headSHA.
type openPull struct {
	number int
	base   string
	head   string
}

// newBaseGitHub serves a baseGitHub that lists nothing, and answers the harness's view of it.
func newBaseGitHub(t *testing.T) (*baseGitHub, *handoffGitHub) {
	t.Helper()
	g := &baseGitHub{open: map[string]openPull{}}
	url := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/pulls" {
			githubtest.Unexpected(t, w, r)
			return
		}
		_, branch, _ := strings.Cut(r.URL.Query().Get("head"), ":")
		g.mu.Lock()
		pull, ok := g.open[branch]
		g.mu.Unlock()
		if !ok {
			_, _ = io.WriteString(w, "[]")
			return
		}
		key, _ := claim.BranchIssue(branch)
		head := pull.head
		if head == "" {
			head = headSHA
		}
		_, _ = fmt.Fprintf(w, `[{"number":%d,"state":"open","html_url":"https://github.com/acme/widgets/pull/%d","body":"Dispatch: %s",`+
			`"head":{"ref":%q,"sha":%q,"repo":{"full_name":"acme/widgets"}},"base":{"ref":%q,"repo":{"full_name":"acme/widgets"}},"updated_at":"2026-11-22T06:00:00Z"}]`,
			pull.number, pull.number, key, branch, head, pull.base)
	}})
	return g, &handoffGitHub{url: url}
}

// opens makes pull the open pull request on branch.
func (g *baseGitHub) opens(branch string, pull openPull) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.open[branch] = pull
}

// seedTasksOfBases gives key five implementation tasks: a and b need nothing, c needs b,
// d needs a and c, and z needs d. The first four are running on distinct branches, with a on
// the issue's own branch. Only the completing task's run names the implementer's claim.
// The needs distinguish a stacked task from one that can start on the default branch.
// z waits so that completing one of the other tasks is not the end of the plan.
func seedTasksOfBases(t *testing.T, h *harness, key, completing string) {
	t.Helper()
	ctx, records := context.Background(), record.NewStore()
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 22, 6, 0, 0, 0, time.UTC)}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for i, task := range []struct {
		id    string
		needs []string
	}{{"a", nil}, {"b", nil}, {"c", []string{"b"}}, {"d", []string{"a", "c"}}, {"z", []string{"d"}}} {
		agent := claim.Agent(fmt.Sprintf("implementer-%d", i+2))
		if task.id == completing {
			agent = "implementer"
		}
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: task.id, PlanVersion: 1, BlockText: "Task " + task.id + ".", Needs: task.needs, State: record.TaskWaiting})
		steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 1, Role: "implementer", Type: "implementation", Agent: agent})
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		for _, task := range []string{"a", "b", "c", "d"} {
			if _, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, task)); err != nil {
				return err
			}
			if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, task), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	for _, step := range steps {
		if step.Task == "z" {
			continue
		}
		token, err := claim.AgentToken(testProject, key, step.Agent)
		if err != nil {
			t.Fatal(err)
		}
		ranStep(t, h, key, step.Task, step.Position, token, true)
	}
}

// completeImplementing is the completion of implementing of key's implementer, live on the
// issue, with a handoff record of its own.
func completeImplementing(t *testing.T, h *harness, key string) func() *httptest.ResponseRecorder {
	t.Helper()
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
	written := implementer.report("implement", 1)
	return func() *httptest.ResponseRecorder {
		t.Helper()
		return h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, Report: written})
	}
}

// An implementation task with needs can complete on a pull request whose base is neither
// the default branch nor one inferred from its needs. The pull request must still be at the
// reported head.
func TestACompletionOnAPullRequestAgainstAnotherBaseIsAccepted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, task, key, branch string
		number                  int
	}{
		{"a task with one need", "c", "LEGION-212", "legion/LEGION-212.c", 7},
		{"a task with several needs", "d", "LEGION-213", "legion/LEGION-213.d", 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github, served := newBaseGitHub(t)
			h, facts := newHandoffHarness(t, served, nil, nil)
			seedTasksOfBases(t, h, tc.key, tc.task)
			seedIssueAt(t, h, tc.key, phase.Implementing)
			const base = "legion/LEGION-300"
			complete := completeImplementing(t, h, tc.key)

			github.opens(tc.branch, openPull{number: tc.number, base: base, head: pushedSHA})
			message := refused(t, complete(), http.StatusConflict, "HANDOFF_NO_PULL_REQUEST")
			if !strings.Contains(message, "at head "+pushedSHA+", not at this completion's commit "+headSHA) {
				t.Fatalf("wrong-head refusal = %q, want both heads", message)
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("the wrong-head completion applied %#v, want nothing", got)
			}

			github.opens(tc.branch, openPull{number: tc.number, base: base})
			completion(t, complete())
			if fact := lastCompletion(t, facts); fact.Task != tc.task || fact.Role != claim.RoleImplementer || fact.GitHubUnread {
				t.Fatalf("the completion applied %+v, want the implementer's completion of task %s with GitHub read", fact, tc.task)
			}
			applied := facts.recorded()
			if len(applied) != 2 {
				t.Fatalf("the completion applied %#v, want the pull request opened and the completion", applied)
			}
			if opened, ok := applied[0].(intake.PullRequestOpened); !ok || opened.Number != tc.number ||
				opened.Branch != tc.branch || opened.Base != base || opened.HeadSHA != headSHA || !opened.ForCompletion {
				t.Fatalf("the first fact applied = %#v, want #%d on %s at %s against %s, opened for completion", applied[0], tc.number, tc.branch, headSHA, base)
			}
		})
	}
}

func TestACompletionPrefersAPullRequestAgainstTheDefaultBranch(t *testing.T) {
	t.Parallel()
	const key, branch = "LEGION-219", "legion/LEGION-219.c"
	h, facts := newHandoffHarness(t, branchGitHub(t, branch,
		branchOpenPull{number: 19, base: "main"},
		branchOpenPull{number: 18, base: "legion/LEGION-219.b"}), nil, nil)
	seedTasksOfBases(t, h, key, "c")
	seedIssueAt(t, h, key, phase.Implementing)

	completion(t, completeImplementing(t, h, key)())
	if fact := lastCompletion(t, facts); fact.Task != "c" || fact.Role != claim.RoleImplementer || fact.GitHubUnread {
		t.Fatalf("the completion applied %+v, want the implementer's completion of task c with GitHub read", fact)
	}
	applied := facts.recorded()
	if len(applied) != 3 {
		t.Fatalf("the completion applied %#v, want both open pull requests and the completion", applied)
	}
	if opened, ok := applied[0].(intake.PullRequestOpened); !ok || opened.Number != 19 || opened.Base != "main" || !opened.ForCompletion {
		t.Fatalf("the first fact applied = %#v, want #19 against main opened for completion instead of the older #18", applied[0])
	}
	if opened, ok := applied[1].(intake.PullRequestOpened); !ok || opened.Number != 18 || opened.ForCompletion {
		t.Fatalf("the second fact applied = %#v, want #18 opened without selecting it for completion", applied[1])
	}
}

func TestATaskWithoutNeedsMayOpenItsPullRequestOnAStackedBase(t *testing.T) {
	t.Parallel()
	t.Run("the one task of a plan", func(t *testing.T) {
		t.Parallel()
		github, served := newBaseGitHub(t)
		h, facts := newHandoffHarness(t, served, nil, nil)
		const key = "LEGION-214"
		// The plan's rows first and the issue seeded over them (recordtest.SeedAt), which starts task
		// a's implementer step: seeded first, the issue would run the default plan's task instead.
		seedTaskPlan(t, h, key, taskStanding{task: "a", state: record.TaskWaiting})
		seedIssueAt(t, h, key, phase.Implementing)
		github.opens("legion/LEGION-214", openPull{number: 9, base: "legion/LEGION-300"})

		completion(t, completeImplementing(t, h, key)())
		if fact := lastCompletion(t, facts); fact.Role != claim.RoleImplementer || fact.Task != "a" {
			t.Fatalf("the completion applied %+v, want the implementer's completion of the issue's one task a", fact)
		}
	})

	t.Run("a task that needs none", func(t *testing.T) {
		t.Parallel()
		github, served := newBaseGitHub(t)
		h, facts := newHandoffHarness(t, served, nil, nil)
		const key = "LEGION-215"
		seedTasksOfBases(t, h, key, "b")
		seedIssueAt(t, h, key, phase.Implementing)
		github.opens("legion/LEGION-215.b", openPull{number: 10, base: "legion/LEGION-300"})

		completion(t, completeImplementing(t, h, key)())
		if fact := lastCompletion(t, facts); fact.Role != claim.RoleImplementer || fact.Task != "b" {
			t.Fatalf("the completion applied %+v, want the implementer's completion of task b", fact)
		}
	})
}

// The HANDOFF_NO_PULL_REQUEST remedy of a completion whose pull request stands at another head
// runs its jj commands in the working copy of the completing task (Options.WorkingCopyArg, the
// workflow's Engine.WorkingCopyArg): for task c, on its own branch, the
// directory the working copy line of c's task text names (Config.WorkspaceDir of c's working copy
// key), and for task a, on the issue's own branch, "$LEGION_WORKSPACE", today's words.
// Each refusal applies nothing.
//
// The fault it catches is the implementer of a task on its own branch told to fetch and move `@`
// in the issue's working copy, which the task on the issue's own branch works in (its control:
// handoff's `working := s.workingCopyArg(*issue, branch)` made
// `working := "\"$LEGION_WORKSPACE\""`, under which c's refusal names "$LEGION_WORKSPACE").
func TestARefusalAtAnotherHeadNamesTheCompletingTasksWorkingCopy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, task, key, branch, base, working string
		number                                 int
	}{
		{"a task on a branch of its own", "c", "LEGION-216", "legion/LEGION-216.c", "legion/LEGION-216.b", "/workspaces/LEGION-216.c", 11},
		{"the task on the issue's own branch", "a", "LEGION-217", "legion/LEGION-217", "main", `"$LEGION_WORKSPACE"`, 12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github, served := newBaseGitHub(t)
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
				WorkspaceDir: func(key string, _ ghrepo.Repository) string { return "/workspaces/" + key }},
				slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
			h, facts := newHandoffHarnessWith(t, served, nil, nil, func(opts *Options) { opts.WorkingCopyArg = engine.WorkingCopyArg })
			seedTasksOfBases(t, h, tc.key, tc.task)
			seedIssueAt(t, h, tc.key, phase.Implementing)
			github.opens(tc.branch, openPull{number: tc.number, base: tc.base, head: pushedSHA})

			message := refused(t, completeImplementing(t, h, tc.key)(), http.StatusConflict, "HANDOFF_NO_PULL_REQUEST")
			for _, want := range []string{
				"at head " + pushedSHA + ", not at this completion's commit " + headSHA,
				"stand on it (`jj -R " + tc.working + " git fetch`, then, if it succeeds, `jj -R " + tc.working + " new 'exactly(remote_bookmarks(exact:\"" + tc.branch + "\", exact:\"origin\"), 1)'`)",
				"(`jj -R " + tc.working + " new --no-edit --insert-after @- -m '" + tc.key + ": carry the pull request to the pushed commit'`)",
			} {
				if !strings.Contains(message, want) {
					t.Fatalf("the wrong-head refusal of task %s = %q, want it to say %q", tc.task, message, want)
				}
			}
			if tc.task == "c" && strings.Contains(message, "$LEGION_WORKSPACE") {
				t.Fatalf("the wrong-head refusal of task c on its own branch = %q, want no command in the issue's working copy $LEGION_WORKSPACE", message)
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("the wrong-head completion applied %#v, want nothing", got)
			}
		})
	}
}

func TestHandoffRecoverySelectsTheRemoteBranchNotItsTag(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		withTag    bool
		conflicted bool
	}{
		{name: "without-tag"},
		{name: "with-tag", withTag: true},
		{name: "conflicted-origin", conflicted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const key = "LEGION-218"
			const branch = "legion/" + key + ".c"
			run, clone, heads, tag := fixturegit.RemoteBranchFixture(t, tc.withTag, branch, "first-racing-tip", "second-racing-tip")
			want := heads[branch]
			var origin string
			if tc.conflicted {
				// In a colocated checkout, `jj new` would import the last fetch's Git ref.
				origin = run.Run(clone, "git", "remote", "get-url", "origin")
				clone = filepath.Join(t.TempDir(), "race")
				run.Run(filepath.Dir(clone), "jj", "git", "clone", "--no-colocate", origin, clone)
			}

			github, served := newBaseGitHub(t)
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
				WorkspaceDir: func(name string, _ ghrepo.Repository) string {
					if name == key+".c" {
						return clone
					}
					return ""
				}},
				slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
			h, facts := newHandoffHarnessWith(t, served, nil, nil, func(opts *Options) { opts.WorkingCopyArg = engine.WorkingCopyArg })
			seedTasksOfBases(t, h, key, "c")
			seedIssueAt(t, h, key, phase.Implementing)
			github.opens(branch, openPull{number: 13, base: "legion/" + key + ".b", head: want})

			message := refused(t, completeImplementing(t, h, key)(), http.StatusConflict, "HANDOFF_NO_PULL_REQUEST")
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("the wrong-head completion applied %#v, want nothing", got)
			}
			var fetch, stand string
			for i, command := range strings.Split(message, "`") {
				if i%2 == 0 || !strings.HasPrefix(command, "jj ") {
					continue
				}
				switch {
				case strings.HasSuffix(command, " git fetch"):
					fetch = command
				case strings.Contains(command, " new ") && !strings.Contains(command, " --no-edit "):
					stand = command
				}
			}
			if fetch == "" || stand == "" {
				t.Fatalf("the wrong-head refusal lacks its fetch or checkout command: %q", message)
			}
			if tc.conflicted {
				beforeBoth := run.Run(clone, "jj", "--ignore-working-copy", "op", "log", "--no-graph", "-n", "1", "-T", "id")
				run.Run(clone, "git", "--git-dir="+origin, "update-ref", "refs/heads/"+branch, heads["first-racing-tip"])
				run.Run(clone, "jj", "--at-op", beforeBoth, "git", "fetch")
				run.Run(clone, "git", "--git-dir="+origin, "update-ref", "refs/heads/"+branch, heads["second-racing-tip"])
				run.Run(clone, "jj", "--at-op", beforeBoth, "git", "fetch")
				rows := run.Out(clone, "jj", "--ignore-working-copy", "bookmark", "list", "--all-remotes", "exact:"+branch,
					"-T", `if(remote == "origin" && conflict, added_targets.map(|c| c.commit_id()).join("\n"))`)
				for _, name := range []string{"first-racing-tip", "second-racing-tip"} {
					if !strings.Contains(rows, heads[name]) {
						t.Fatalf("fixture did not retain the conflicted origin tip %s: %q", heads[name], rows)
					}
				}
				working := func() string {
					return run.Out(clone, "jj", "log", "-r", "@", "--no-graph", "-T", "commit_id")
				}
				before := working()
				out, err := run.Try(clone, "sh", "-uc", stand)
				if err == nil {
					t.Fatalf("recovery %q made a merge on a conflicted origin: %s", stand, out)
				}
				if !strings.Contains(out, "expected 1 revisions") {
					t.Fatalf("recovery %q failed for another reason than the origin branch's two tips: %s", stand, out)
				}
				if after := working(); after != before {
					t.Fatalf("refused recovery moved @ from %s to %s", before, after)
				}
				return
			}
			recovery := fetch + " && " + stand
			run.Run(clone, "sh", "-uc", recovery)
			if got := strings.TrimSpace(run.Out(clone, "jj", "log", "-r", "@-", "--no-graph", "-T", `commit_id ++ "\n"`)); got != want {
				t.Fatalf("recovery %q left @- at %q, want origin branch %s at %s (tag target %s)", recovery, got, branch, want, tag)
			}
		})
	}
}
