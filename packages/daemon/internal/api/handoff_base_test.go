package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type baseGitHub struct {
	mu   sync.Mutex
	open map[string]openPull
}

type openPull struct {
	number int
	base   string
	head   string
}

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

func (g *baseGitHub) opens(branch string, pull openPull) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.open[branch] = pull
}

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

func completeImplementing(t *testing.T, h *harness, key string, consume ReportCompleter) func(id string) (string, string, error) {
	t.Helper()
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
	written := implementer.report("implement", 1)
	launch := portALaunch(t, h, implementer)
	return func(id string) (string, string, error) {
		t.Helper()
		return consume(t.Context(), launch, portAReceipt(launch, id, HandoffCompleteRequest{Summary: "implemented", Commit: headSHA, Report: written}))
	}
}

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
			var consume ReportCompleter
			h, facts := newHandoffHarnessWith(t, served, nil, nil, func(o *Options) { consume = NewReportCompleter(*o) })
			seedTasksOfBases(t, h, tc.key, tc.task)
			seedIssueAt(t, h, tc.key, phase.Implementing)
			const base = "legion/LEGION-300"
			complete := completeImplementing(t, h, tc.key, consume)

			github.opens(tc.branch, openPull{number: tc.number, base: base, head: pushedSHA})
			status, message, err := complete("0f7d2c1e-8a4b-4c3d-9e2f-1a6b7c8d9e01")
			if status != report.Returned || err != nil {
				t.Fatalf("the wrong-head report = %q, %q, %v; want it returned", status, message, err)
			}
			if !strings.Contains(message, "at head "+pushedSHA+", not at this completion's commit "+headSHA) {
				t.Fatalf("wrong-head refusal = %q, want both heads", message)
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("the wrong-head completion applied %#v, want nothing", got)
			}

			github.opens(tc.branch, openPull{number: tc.number, base: base})
			if status, reason, err := complete("6c2e9a4b-3d5f-4a7e-b1c0-2d8e4f6a8b03"); status != report.Applied || reason != "" || err != nil {
				t.Fatalf("the report at the pull request's head = %q, %q, %v; want applied", status, reason, err)
			}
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
	var consume ReportCompleter
	h, facts := newHandoffHarnessWith(t, branchGitHub(t, branch,
		branchOpenPull{number: 19, base: "main"},
		branchOpenPull{number: 18, base: "legion/LEGION-219.b"}), nil, nil, func(o *Options) { consume = NewReportCompleter(*o) })
	seedTasksOfBases(t, h, key, "c")
	seedIssueAt(t, h, key, phase.Implementing)

	if status, reason, err := completeImplementing(t, h, key, consume)("9b4d6f8a-1c3e-4a5b-8d7f-0e2a4c6e8a05"); status != report.Applied || reason != "" || err != nil {
		t.Fatalf("the implementer's report = %q, %q, %v; want applied", status, reason, err)
	}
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
