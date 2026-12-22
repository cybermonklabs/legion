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
	"github.com/sjawhar/legion/daemon/internal/plan"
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

// seedTasksOfBases gives key, at generation 1, an owner's plan of five tasks, each of one
// implementer's step: default and b need nothing, c needs b, d needs default and c, and z, the task
// that merges, needs d. Their starts gave default the issue's own branch, b legion/<KEY>.b,
// c legion/<KEY>.c and d legion/<KEY>.d (record.Store.AssignTaskBranch), and default, b, c and d
// stand at their implementer's step while z waits. The completing task's stored run names the
// implementer's own claim; each other run names its step's agent. So the base of c's pull request
// is b's branch, d's is its join branch legion/<KEY>.d.join, and default's and b's are the
// default branch (record.StoredPlan.BaseOf).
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
	}{{plan.DefaultTask, nil}, {"b", nil}, {"c", []string{"b"}}, {"d", []string{plan.DefaultTask, "c"}}, {"z", []string{"d"}}} {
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
		for _, task := range []string{plan.DefaultTask, "b", "c", "d"} {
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

// An implementer's completion of a task whose base is a need's branch or its join branch is held to
// that base (record.StoredPlan.BaseOf): c needs b, so its base is b's branch, and d needs
// default and c, so its base is its join branch. With GitHub's open pull request on the task's branch
// against the default branch, the completion is refused 409 HANDOFF_PULL_REQUEST_BASE, naming the task's base
// and the command that sets it, and nothing is applied. After correcting the base, an open pull
// request at the wrong head is still refused without applying a fact. The same completion is
// accepted as a completion of that task only once the pull request has the right base and head.
//
// The fault it catches is a task's work in a pull request against a base the plan does not give,
// which its review reads with work that is not the task's (its control: the completion read with
// no base check, `if position.base != "" && pull.Base.Ref != position.base {` made `if false {`,
// under which the first completion is applied).
func TestACompletionOnAPullRequestAgainstAnotherBaseIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, task, key, branch, base string
		number                        int
	}{
		{"a task with one need", "c", "LEGION-212", "legion/LEGION-212.c", "legion/LEGION-212.b", 7},
		{"a task with several needs", "d", "LEGION-213", "legion/LEGION-213.d", "legion/LEGION-213.d.join", 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github, served := newBaseGitHub(t)
			h, facts := newHandoffHarness(t, served, nil, nil)
			seedTasksOfBases(t, h, tc.key, tc.task)
			seedIssueAt(t, h, tc.key, phase.Implementing)
			github.opens(tc.branch, openPull{number: tc.number, base: "main"})
			complete := completeImplementing(t, h, tc.key)

			refusedSaying(t, complete(), http.StatusConflict, "HANDOFF_PULL_REQUEST_BASE", fmt.Sprintf(
				"pull request #%d on %s is against main, and the base of task %s is %s; nothing was recorded. Set it with gh pr edit %d --base %s, then complete again.",
				tc.number, tc.branch, tc.task, tc.base, tc.number, tc.base))
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("the refused completion applied %#v, want nothing", got)
			}

			github.opens(tc.branch, openPull{number: tc.number, base: tc.base, head: pushedSHA})
			message := refused(t, complete(), http.StatusConflict, "HANDOFF_NO_PULL_REQUEST")
			if !strings.Contains(message, "at head "+pushedSHA+", not at this completion's commit "+headSHA) {
				t.Fatalf("wrong-head refusal = %q, want both heads", message)
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("the wrong-head completion applied %#v, want nothing", got)
			}

			github.opens(tc.branch, openPull{number: tc.number, base: tc.base})
			completion(t, complete())
			if fact := lastCompletion(t, facts); fact.Task != tc.task || fact.Role != claim.RoleImplementer || fact.GitHubUnread {
				t.Fatalf("the completion applied %+v, want the implementer's completion of task %s with GitHub read", fact, tc.task)
			}
			if opened, ok := facts.recorded()[0].(intake.PullRequestOpened); !ok || opened.Number != tc.number ||
				opened.Branch != tc.branch || opened.Base != tc.base || opened.HeadSHA != headSHA || !opened.ForCompletion {
				t.Fatalf("the first fact applied = %#v, want #%d on %s at %s against %s, opened for completion", facts.recorded()[0], tc.number, tc.branch, headSHA, tc.base)
			}
		})
	}
}

// The one task of a plan, and a task that needs none, may open its pull request against the
// branch of another issue, as a stacked change does: neither has a need's branch or a join branch
// for its base, so its implementer's completion reads no base.
// The one task a of a plan of one, with its open pull request on
// its issue's branch against another issue's branch, completes, a completion of task a; task b of a plan
// of several, which needs nothing, with its open pull request on its task's branch against
// that same other issue's branch, completes too, a completion of task b.
//
// The fault it catches is a task that needs none held to the default branch as its base, so its
// stacked pull request is refused HANDOFF_PULL_REQUEST_BASE (its control: the position's base read
// for every task, `if base != issue.DefaultBranch {` made `if true {`, under which the one task of
// a plan is refused, its base being the default branch).
func TestATaskOnTheDefaultBaseMayOpenItsPullRequestOnAStackedBase(t *testing.T) {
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

// A started task's implementer completion is held to the base the task started on where a later
// version moved the plan's answer (record.PlanTask.StartedBase): c needs b, so the plan gives c b's
// branch, but c started on main and keeps it, as a version that changes whether c or a task it needs
// merges leaves it (workflow's keepStartedBases). With GitHub's open pull request on c's branch
// against main, the completion is taken as c's.
//
// The fault it catches is a started task whose pull request a version's new base refuses, so its
// work cannot complete without moving its pull request's base (its control: handoffPosition reading
// BaseOf alone, under which the completion is refused HANDOFF_PULL_REQUEST_BASE, as
// TestACompletionOnAPullRequestAgainstAnotherBaseIsRefused shows for c with no started base).
func TestACompletionOfAStartedTaskIsHeldToTheBaseItStartedOn(t *testing.T) {
	t.Parallel()
	const key = "LEGION-218"
	github, served := newBaseGitHub(t)
	h, facts := newHandoffHarness(t, served, nil, nil)
	seedTasksOfBases(t, h, key, "c")
	if _, err := h.store.Pool().Exec(context.Background(),
		`update plan_tasks set started_base = 'main' where issue = $1 and generation = 1 and task = 'c'`, key); err != nil {
		t.Fatal(err)
	}
	seedIssueAt(t, h, key, phase.Implementing)
	github.opens("legion/"+key+".c", openPull{number: 13, base: "main"})

	completion(t, completeImplementing(t, h, key)())
	if fact := lastCompletion(t, facts); fact.Task != "c" || fact.Role != claim.RoleImplementer {
		t.Fatalf("the completion applied %+v, want the implementer's completion of task c on the base it started on", fact)
	}
}

// The HANDOFF_NO_PULL_REQUEST remedy of a completion whose pull request stands at another head
// runs its jj commands in the working copy of the completing task (Options.WorkingCopyArg, the
// workflow's Engine.WorkingCopyArg): for task c, on its own branch, the
// directory the working copy line of c's task text names (Config.WorkspaceDir of c's working copy
// key), and for task default, on the issue's own branch, "$LEGION_WORKSPACE", today's words.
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
		{"the task on the issue's own branch", plan.DefaultTask, "LEGION-217", "legion/LEGION-217", "main", `"$LEGION_WORKSPACE"`, 12},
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
