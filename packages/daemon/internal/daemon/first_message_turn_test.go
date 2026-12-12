package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAFirstMessageStartWaitsUntilItsMessageStartsATurn(t *testing.T) {
	t.Parallel()
	rig := newAgentStartRig(t, false)
	putTwoStepPlan(t, rig)
	rig.runner.engine = workflow.New(rig.runner.records, workflow.Config{Project: "LEGION"}, quietLogger())
	token := mustClaimToken(t, rig.issue.Key, claim.RoleReviewer)
	row := mustOutboxRow(t, rig.issue.Key, record.SuperviseRequest{
		Op: "start", Tree: rig.issue.Tree, Role: claim.RoleReviewer, Agent: "step:2:p",
		Generation: 1, WakeKind: pods.WakeRoleMessage, WakeDetail: string(token),
	}, time.Now())
	row.ID = 903
	row.CreatedAt = time.Now().UTC()
	var waiting routineWaiting
	if err := rig.runner.execute(context.Background(), row); !errors.As(err, &waiting) || !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("start before the message's turn = %v, want a routine wait (wait.ErrWaiting)", err)
	}
	machine, found := rig.runner.supervisor.Machine(token)
	if !found {
		t.Fatal("the first-message start did not create the future role's claim")
	}
	generation := machine.Claim().Generation
	for _, event := range []supervise.Event{
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-first-message", SessionFile: filepath.Join(t.TempDir(), "session.jsonl")},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-first-message"},
		supervise.StreamTurnStart{Claim: token},
	} {
		if err := machine.Handle(context.Background(), event); err != nil {
			t.Fatalf("apply %T: %v", event, err)
		}
	}
	if err := rig.runner.execute(context.Background(), row); err != nil {
		t.Fatalf("start after the message's turn = %v, want it to finish", err)
	}
}
