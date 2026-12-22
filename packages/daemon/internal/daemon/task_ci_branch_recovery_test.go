package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestBootRecoversBranchCIWithoutAPullRequestOrANewPush(t *testing.T) {
	const issue, branch = "CAPTURE-1", "legion/CAPTURE-1"
	const ref = "refs/heads/" + branch
	serial := treelock.Serial()
	treelock.UseSerial(false)
	t.Cleanup(func() { treelock.UseSerial(serial) })
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	old := repo.Commit(t, branch, map[string]string{"first.txt": "the previous pass\n"}, "Previous pass")
	head := repo.Commit(t, branch, map[string]string{"next.txt": "the current change\n"}, "Current change")
	pool := isolatedOutboxPool(t)
	seedUnrecorded(t, pool, "")
	if _, err := pool.Exec(t.Context(), `update plan_tasks set passed_head = $2 where issue = $1`, issue, old); err != nil {
		t.Fatal(err)
	}
	pushedAt := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var answer any
		switch req.URL.Path {
		case "/repos/acme/widgets/pulls":
			answer = []any{}
		case "/repos/acme/widgets/git/ref/heads/" + branch:
			live, err := repo.TryHead(branch)
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			answer = map[string]any{"ref": ref, "object": map[string]string{"sha": live, "type": "commit"}}
		case "/repos/acme/widgets/activity":
			if got := req.URL.Query().Get("ref"); got != ref {
				t.Errorf("activity read for %q, want %q", got, ref)
			}
			answer = []any{map[string]any{"ref": ref, "activity_type": "push", "before": old, "after": head, "timestamp": pushedAt}}
		default:
			t.Errorf("unexpected GitHub request %s %s", req.Method, req.URL.RequestURI())
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(github.Close)
	w := readRuntime(pool, github.URL, quietLogger())
	records := record.NewStore()
	w.engine = workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories}, w.log,
		func(records record.Store, engine *workflow.Engine) workflow.CoreEvents {
			adapter := workflowcore.New(records, engine)
			w.runner = workflowcore.Runner(w.pool, adapter).WithClock(engine)
			return workflowcore.NewEvents(w.runner, adapter)
		})
	settler := &branchRecoverySettler{Engine: w.engine}
	w.handlers = []intake.Handler{settler}
	w.readIssuesAtStart(t.Context())
	if !settler.reached {
		t.Fatal("the branch recovery never opened a fact")
	}
	if err := settler.projectRead; err != nil {
		t.Fatalf("the first recovery attempt could not read admission across the project: %v", err)
	}
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		const check = "k-ci"
		for i, commit := range []string{old, head} {
			seq, state, ciCase := int64(i+1), "yes", "success"
			if commit == head {
				state, ciCase = "no", "failure"
			}
			if _, err := records.PutCheckSet(ctx, tx, issue, "acme/widgets", commit, []string{check}, seq); err != nil {
				return err
			}
			if _, err := records.PutCheckState(ctx, tx, record.HeldCheckState{Issue: issue, Repo: "acme/widgets", Head: commit,
				Check: check, State: state, CICase: ciCase, Seq: seq}); err != nil {
				return err
			}
		}
		adapter := workflowcore.New(records, w.engine)
		state, err := adapter.Load(ctx, tx, issue, coreworkflow.Event{Kind: coreworkflow.EventDelivered}, corerun.Kept[coreworkflow.Effect]{})
		if err != nil {
			return err
		}
		if len(state.Tasks) != 1 {
			t.Fatalf("loaded %d tasks, want one", len(state.Tasks))
		}
		task := state.Tasks[0]
		if task.BranchHead != head || coreworkflow.CIHead(task) != head || task.PullHead != "" {
			t.Fatalf("after boot: branch head %q, CI head %q, pull head %q; want live branch %s instead of old passed head %s", task.BranchHead, coreworkflow.CIHead(task), task.PullHead, head, old)
		}
		if len(state.Tested) != 1 || state.Tested[0].Head != head {
			t.Fatalf("the daemon loaded CI evidence at %+v; want just the live head %s", state.Tested, head)
		}
		if failed := coreworkflow.CIFailedChecks(state.Tested[0]); len(failed) != 1 || failed[0] != check {
			t.Fatalf("the daemon found failed checks %v at %s, want %s", failed, head, check)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

type branchRecoverySettler struct {
	*workflow.Engine
	reached     bool
	projectRead error
}

func (s *branchRecoverySettler) OpenFact(ctx context.Context) context.Context {
	// Observe the first take: an automatic retry under the exclusive
	// barrier must not hide a shared scope at the start of the recovery.
	if !s.reached {
		s.reached = true
		if held := treelock.HeldOf(ctx); held == nil || !held.Mark() {
			s.projectRead = errors.New("recovery held no project barrier")
		} else {
			s.projectRead = treelock.ProjectRead(ctx)
		}
	}
	return s.Engine.OpenFact(ctx)
}
