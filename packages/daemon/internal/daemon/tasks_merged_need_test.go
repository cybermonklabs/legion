package daemon

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestAnAttesterStartsWhenItsInputWaitsAtTheMergeGate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps string
		owner bool
	}{
		{name: "review pass", steps: "implementer reviewer"},
		{name: "owner sign-off", steps: reviewAndAccept, owner: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTasksRig(t, false)
			r.giveTasksPlan(tasksPlan{
				order: []string{"a", "t"}, needs: map[string][]string{"t": {"a"}},
				attests: map[string][]string{"t": {"a"}},
				steps:   map[string]string{"a": tc.steps, "t": "tester"}, merges: []string{"a"},
			})
			r.openGate(phase.Implementing)
			a := r.workPlannedMergeStep("a", phase.Implementing)
			if row := r.taskRows()["t"]; row.state != record.TaskWaiting {
				t.Fatalf("t before a's last step passes = %+v, want waiting", row)
			}
			r.workPlannedMergeStep("a", phase.Reviewing)
			if tc.owner {
				owner := r.worker(claim.RoleArchitect)
				owner.ownTurn()
				status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", api.SignOffRequest{GrantID: owner.grant(), Issue: r.key, Task: "a"}, false)
				if status != http.StatusOK {
					t.Fatalf("sign off a = %d %s, want 200", status, body)
				}
			}
			if row := r.taskRows()["a"]; row.state != record.TaskRunning || row.wait != record.StepWaitAttestation || row.open {
				t.Fatalf("a after its last step passes = %+v, want its step ended and waiting for t's attestation", row)
			}
			if row := r.taskRows()["t"]; row.state != record.TaskRunning {
				t.Fatalf("t after a reached its merge gate = %+v, want running", row)
			}
			_, tested := r.takeMergeStep("t", phase.Testing)
			if head := r.repo.Head(t, a.branch); !r.ancestor(head, r.repo.Head(t, tested.branch)) {
				t.Fatalf("t started without a's head %s", head)
			}
		})
	}
}

func TestAPlanVersionKeepsAnImplicitMergeWhenItAddsANeeder(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	before := tasksPlan{order: []string{"a", "x"}, steps: map[string]string{"a": reviewAndAccept, "x": reviewAndAccept}}
	artifact := r.document("plan.md", r.planText(before))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register version 1 with two implicit merges = %d %s, want 200", status, body)
	}
	r.openGate(phase.Implementing)
	r.workPlannedMergeStep("a", phase.Implementing)
	r.workPlannedMergeStep("x", phase.Implementing)
	landed := r.finishIndependentMerge("a")
	if row := r.taskRows()["a"]; row.state != record.TaskDone {
		t.Fatalf("a after its merge = %+v, want done", row)
	}

	after := tasksPlan{
		order: []string{"a", "x", "b"}, needs: map[string][]string{"b": {"a"}},
		steps: map[string]string{"a": reviewAndAccept, "x": reviewAndAccept, "b": reviewAndAccept},
	}
	r.document("plan.md", r.planText(after))
	if status, body := r.registerPlan(artifact, 2); status != http.StatusOK {
		t.Fatalf("register version 2 with b needing a = %d %s, want 200", status, body)
	}
	records := record.NewStore()
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		take, taken, err := record.TakenMergeOf(ctx, tx, r.key, 1, "a")
		if err != nil {
			return err
		}
		if !taken {
			t.Fatal("version 2 lost a's recorded merge take")
		}
		pull, err := records.PullRequestByNumber(ctx, tx, take.Repo, int(take.Number))
		if err != nil {
			return err
		}
		if pull == nil || pull.MergeSHA != landed.sha {
			t.Fatalf("a's recorded take names pull request %+v, want the merge at %s", pull, landed.sha)
		}
		stored, err := records.Plan(ctx, tx, r.key, 1)
		if err != nil {
			return err
		}
		a, ok := stored.TaskOf("a")
		if !ok || !stored.MergedByItself(a) {
			t.Errorf("version 2 did not count a's recorded take at %s as merged", landed.sha)
		}
		if !ok || !stored.PassedFor("b", a) {
			t.Errorf("the gate did not let ordinary needer b read a after its merge at %s", landed.sha)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
