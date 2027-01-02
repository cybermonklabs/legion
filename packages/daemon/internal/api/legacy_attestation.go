package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun/workflowcore"
	"github.com/cybermonklabs/legion/packages/daemon/internal/credential"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func (p completionPosition) attestationPlace() record.TaskPlace {
	if run := p.run.Ref.Place(); run.Task == p.task && run.Kind == record.PlaceStep {
		return run.TaskPlace()
	}
	return p.at
}

func (s *server) legacyAttestation(ctx context.Context, grant credential.Grant, worker supervise.Claim, req HandoffCompleteRequest) (*completionProblem, error) {
	var stored supervise.Claim
	p, err := s.handoffPosition(ctx, grant.Issue, grant.Role, grant.Claim, nil, &stored, false)
	if err != nil || p.issue == nil || p.lingers || p.plan == nil || !p.plan.TaskAttestations || p.at.Kind != record.PlaceStep {
		return nil, err
	}
	if stored.Generation != worker.Generation || stored.Session != worker.Session {
		return refusingCompletion(http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE", "this claim no longer serves the report's launch; nothing was recorded"), nil
	}
	role := p.stepRole(grant.Role)
	place := p.attestationPlace()
	step, found := record.StepAt(p.steps, place)
	if !found || !record.AttestingStep(step) {
		return nil, nil
	}
	if refusal := intake.StepWorkerFence(grant.Issue, role, grant.Claim, p.stepClaim); refusal != nil {
		return &completionProblem{refusal: *refusal}, nil
	}
	row, run := p.roleRow(role), p.roleEntry(role)
	serving, entry, _ := p.claimServes(stored, role, run.Entry.Entry)
	if serving == 0 {
		return nil, nil
	}
	if serving != p.issue.Generation {
		return refusingCompletion(http.StatusConflict, "HANDOFF_STALE_GENERATION", staleCompletion(grant.Issue, p.issue.Generation, serving, stored.Pending)), nil
	}
	task, _ := p.plan.TaskOf(p.task)
	of, _ := selectCompletion(p, &stored, grant.Claim)
	if of == "" {
		of = p.phase
	}
	keys := []string{phaseHandoffKey(p, grant, of, serving, entry, p.pass, req)}
	if task.StepWait == record.StepWaitNone && !row.CompletedAt.IsZero() {
		for pass := range p.pass {
			keys = append(keys, phaseHandoffKey(p, grant, of, serving, entry, pass, req))
		}
	}
	matched, err := s.appliedLegacyCompletion(ctx, grant.Issue, keys)
	if err != nil {
		return nil, err
	}
	if matched == keys[0] {
		return refusingCompletion(http.StatusConflict, workflowcore.AlreadyRecordedCode, "this completion was already received; this call changed nothing"), nil
	}
	if matched != "" {
		return refusingCompletion(http.StatusConflict, "ATTESTATION_WAITING", "this step started again after it took this completion; "+
			"the completion its earlier run sent stands; this call recorded nothing"), nil
	}
	if !lateLegacyAttestationReport(p.plan, task, place.Position, row, run, req.Commit) {
		if problem := waitingAttestation(p.plan, task, row, run); problem != nil {
			return problem, nil
		}
	}
	if record.EntriesDiffer(entry, run.Entry.Entry) {
		return refusingCompletion(http.StatusConflict, "HANDOFF_STALE_ENTRY", fmt.Sprintf("this report is for entry %d, and %s is at entry %d; nothing was recorded",
			entry, grant.Issue, run.Entry.Entry)), nil
	}
	return nil, nil
}

func staleCompletion(issue string, current, serving uint64, pending *supervise.Delivery) string {
	stale := fmt.Sprintf("%s is on generation %d and this completion is generation %d's; nothing was recorded", issue, current, serving)
	if pending != nil && pending.Generation == current {
		return fmt.Sprintf("%s: your turn began before the daemon's generation-%d task (%s) reached this session. End this turn without completing; that task arrives as your next prompt, and the same handoff_complete in its turn is applied",
			stale, current, pending.ID)
	}
	return fmt.Sprintf("%s: the daemon has queued no task of generation %d for this claim, and may queue none (the new run's phase may be another claim's). End this turn without completing and tell the architect; if that task arrives, call the same handoff_complete in its turn", stale, current)
}

func (s *server) appliedLegacyCompletion(ctx context.Context, issue string, keys []string) (string, error) {
	applied, err := intake.Applied(ctx, s.pool, "api", keys)
	if err != nil || len(applied) == 0 {
		return "", err
	}
	return store.ReadOnly(ctx, s.pool, "read which legacy completion the workflow took", func(ctx context.Context, tx pgx.Tx) (string, error) {
		for _, key := range keys {
			if !applied[key] {
				continue
			}
			refused, err := workflowcore.SpentOnRefusal(ctx, tx, issue, key)
			if err != nil {
				return "", err
			}
			if !refused {
				return key, nil
			}
		}
		return "", nil
	})
}

func failedTasksKey(tasks []string) string {
	ordered := slices.Clone(tasks)
	slices.Sort(ordered)
	encoded, _ := json.Marshal(ordered)
	return ":failedTasks:" + string(encoded)
}

func lateLegacyAttestationReport(stored *record.StoredPlan, task record.PlanTask, position int, row record.PhaseRow, run record.Run, head string) bool {
	if stored.Implements(task.Task) || run.Role != claim.RoleReviewer || task.StepWait != record.StepWaitAttestation ||
		run.Ref == (record.StepRef{}) || run.Ref.Task() != task.ID ||
		run.Ref.Place() != (record.StepPlace{Task: task.Task, Kind: record.PlaceStep, Place: position}) ||
		row.StepTask != task.Task || row.StepPlace != position || task.Place.Kind != record.PlaceStep ||
		task.Place.Position < 1 || position < task.Place.Position {
		return false
	}
	for at := task.Place.Position + 1; at <= position; at++ {
		step, ok := record.StepAt(stored.Steps[task.Task], record.TaskPlace{Kind: record.PlaceStep, Position: at})
		if !ok || !step.Together {
			return false
		}
	}
	return !row.Completed() && run.Entry.Task != "" && row.Decision != nil &&
		row.Decision.State == "changes_requested" && row.Decision.Head == head && head != ""
}

func waitingAttestation(stored *record.StoredPlan, task record.PlanTask, row record.PhaseRow, run record.Run) *completionProblem {
	switch {
	case task.StepWait == record.StepWaitNone:
		return nil
	case task.StepWait == record.StepWaitJoin && !row.CompletedAt.IsZero() && !row.CompletedAt.Before(run.StartedAt):
		return retryingCompletion(http.StatusConflict, "ATTESTATION_WAITING", "this step waits for the join of its inputs and accepts no completion now; "+
			"a completion this step's run already sent stands; this call recorded nothing")
	default:
		return retryingCompletion(http.StatusConflict, "ATTESTATION_WAITING", attestationWaitingMessage(stored, task))
	}
}

func attestationWaitingMessage(stored *record.StoredPlan, task record.PlanTask) string {
	if task.StepWait != record.StepWaitVerifying {
		return "This step waits for its inputs or its gate. Nothing was recorded."
	}
	of := "its issue"
	if over, ok := stored.VerifyingTask(); ok {
		of = "task " + over
	}
	return fmt.Sprintf("task %s waits for the verifying of %s, while which nothing re-attests, "+
		"and accepts no completion until that verifying ends; nothing was recorded", task.Task, of)
}
