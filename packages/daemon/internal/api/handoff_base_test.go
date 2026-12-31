package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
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

func completeImplementing(t *testing.T, h *harness, key string) func() *httptest.ResponseRecorder {
	t.Helper()
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
	written := implementer.report("implement", 1)
	return func() *httptest.ResponseRecorder {
		t.Helper()
		return h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, Report: written})
	}
}
