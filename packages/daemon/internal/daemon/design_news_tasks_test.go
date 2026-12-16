package daemon

import (
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// acceptingAheadOfB records key, a child of the root in implementing, and the plan its owner gave
// it for generation 1: task a, `implementer reviewer acceptance:owner` on agents implementer-2 and
// reviewer-2, at its acceptance, and task b, `implementer reviewer` on agents implementer-3 and
// reviewer-3, at its implementer's step. The child's copy of its phase stands at implementing,
// where b, the least finished task, stands. It answers the child as the store reads it, its running
// steps among it.
func (r *newsReconcileRig) acceptingAheadOfB(key string) record.Issue {
	r.t.Helper()
	r.member(key, reconcileRoot, phase.Implementing)
	version := record.PlanVersion{Issue: key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: mustClaimToken(r.t, reconcileRoot, claim.RoleArchitect), GivenAt: time.Now().UTC().Add(-time.Hour)}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Do a.", State: record.TaskWaiting},
		{Issue: key, Generation: 1, Task: "b", PlanVersion: 2, BlockText: "Do b.", State: record.TaskWaiting},
	}
	places := map[string]record.TaskPlace{"a": {Kind: record.PlaceStep, Position: 3}, "b": {Kind: record.PlaceStep, Position: 1}}
	roles := planwords.BuiltinRoles()
	step := func(task string, position int, role, key string, agent claim.Agent) record.PlanStep {
		return record.PlanStep{Issue: tasks[0].Issue, Generation: 1, Task: task, Position: position, Role: role, AgentKey: key,
			Type: roles[role].Type, Agent: agent}
	}
	steps := []record.PlanStep{
		step("a", 1, "implementer", "", "implementer-2"), step("a", 2, "reviewer", "", "reviewer-2"), step("a", 3, "acceptance", "owner", ""),
		step("b", 1, "implementer", "", "implementer-3"), step("b", 2, "reviewer", "", "reviewer-3"),
	}
	var member *record.Issue
	r.inTx(func(tx pgx.Tx) error {
		if err := r.records.PutPlan(r.ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		for task, place := range places {
			if err := r.records.MoveTask(r.ctx, tx, storedTaskID(r.t, tx, r.records, key, 1, task), place, record.TaskRunning); err != nil {
				return err
			}
		}
		var err error
		member, err = r.records.Issue(r.ctx, tx, key)
		return err
	})
	if member == nil || member.Phase != phase.Implementing || len(member.RunningAt(phase.Accepting)) != 1 || member.RunningAt(phase.Accepting)[0].Task != "a" {
		r.t.Fatalf("UNKNOWN: %s reads as %+v, want it at implementing with task a's acceptance running: the case's premise", key, member)
	}
	return *member
}

// The agent of task a's acceptance, while task b implements behind it and keeps the member at
// implementing, is held by the architect that owns the member, its own here, at accepting. The
// fault: the holder read the member's phase, implementing, and asked the phase workers alone,
// whose steps take work, so the acceptance had no holder and its news was not sent (its control:
// HolderOf reading `member.Phase != phase.Accepting` before the owner walk).
func TestTheAcceptanceOfATaskAheadOfAnotherIsHeldByItsOwner(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	root := r.member(reconcileRoot, "", phase.Implementing)
	member := r.acceptingAheadOfB(reconcileChild)
	own := r.holder(reconcileChild, claim.RoleArchitect, supervise.StateWorking, "", 0)
	var holder record.NewsHolder
	var held bool
	r.inTx(func(tx pgx.Tx) error {
		var err error
		holder, held, err = record.NewNewsClaims(root, nil).HolderOf(r.ctx, tx, r.records, member, member.RunningAt(phase.Accepting)[0].RunsAsAgent)
		return err
	})
	if !held || holder.Token != own || holder.Phase != phase.Accepting {
		t.Fatalf("the holder of a's acceptance = %+v (held %t), want %s at accepting", holder, held, own)
	}
}

// The root architect's summary answers the acceptance of task a, while task b implements behind
// it, as the acceptance it holds: the member's line for that agent names accepting and the move
// back of task a's line, implementing and reviewing. The fault: the summary named the member's
// phase and read the move back from the line of the task the member's phase names, b's, which
// holds no acceptance, so the summary failed (its control: moveBackOf reading workflow.LineOf of
// the issue's standing task).
func TestTheSummaryAnswersTheAcceptanceOfATaskAheadOfAnother(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Implementing)
	r.acceptingAheadOfB(reconcileChild)
	r.told(reconcileRoot, record.AudienceHolder, 5)
	r.told(reconcileChild, record.AudienceHolder, 4)
	r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateWorking, "", 0)
	var drafts []memberDraft
	r.inTx(func(tx pgx.Tx) error {
		root, err := r.records.Issue(r.ctx, tx, reconcileRoot)
		if err != nil {
			return err
		}
		drafts, err = readTreeMembers(r.ctx, tx, r.records, config.DesignGateRootIssues.Steps(), record.NewNewsClaims(*root, nil))
		return err
	})
	answered := 0
	for _, draft := range drafts {
		if draft.issue.Key != reconcileChild || draft.state != workflow.NewsYouAnswer {
			continue
		}
		answered++
		if draft.phase != phase.Accepting || !reflect.DeepEqual(draft.back, []phase.Phase{phase.Implementing, phase.Reviewing}) {
			t.Fatalf("the summary's answer of %s is at %s with move back %v, want accepting with a's implementing and reviewing",
				reconcileChild, draft.phase, draft.back)
		}
	}
	if answered != 1 {
		t.Fatalf("the summary's drafts = %+v, want one the root architect answers for %s", drafts, reconcileChild)
	}
}
