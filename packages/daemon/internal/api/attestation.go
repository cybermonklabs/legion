package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (p completionPosition) attestationPlace() record.TaskPlace {
	if run := p.run.Ref.Place(); run.Task == p.task && run.Kind == record.PlaceStep {
		return run.TaskPlace()
	}
	return p.at
}

const AttestationCaller = "attestation"

func (s *completionWork) readAttestation(ctx context.Context, p completionPosition, req HandoffCompleteRequest, role claim.Role, entry int64) (*intake.AttestationRead, *completionProblem) {
	head := req.Commit
	if p.plan == nil || !p.plan.TaskAttestations || p.at.Kind != record.PlaceStep {
		return nil, nil
	}
	if run := p.run; run.Mark == record.RunEnded && run.Role == role && run.Entry.Entry == entry {
		if at := run.Ref.Place(); at.Kind == record.PlaceStep && at.Task == p.task {
			return nil, nil
		}
	}
	place := p.attestationPlace()
	step, ok := record.StepAt(p.steps, place)
	if !ok || !record.AttestingStep(step) && step.Type != plan.TypeImplementation {
		return nil, nil
	}
	task, _ := p.plan.TaskOf(p.task)
	row, run := p.roleRow(role), p.roleEntry(role)
	if intake.LateAttestationReport(p.plan, p.task, place.Position, row, run, head) {
		return nil, nil
	}
	if problem := waitingAttestation(p.plan, task, row, run); problem != nil {
		return nil, problem
	}
	inputs, ready := p.plan.CompletionInputs(p.task, place.Position)
	if !ready {
		inputs, ready = workflowcore.SharedReturnReadInputs(*p.issue, p.plan, p.task, place.Position, row, role, req.Verdict, req.FailedTasks)
	}
	if !ready {
		return nil, retryingCompletion(http.StatusConflict, "ATTESTATION_INPUT_RUNNING", "An input has no usable recorded pass. Nothing was recorded.")
	}
	if len(inputs) == 0 {
		return nil, nil
	}
	if head == "" {
		return nil, refusingCompletion(http.StatusBadRequest, "ATTESTATION_HEAD_REQUIRED", "an attesting completion must name the commit it read; nothing was recorded")
	}
	proof := &intake.AttestationRead{Task: p.task, Position: place.Position, Entry: p.readEntry(run, place.Position), Attempt: task.JoinAttempt, Head: head, Inputs: inputs}
	ctx = githubrate.WithCaller(ctx, AttestationCaller)
	var github githubrest.Client
	for id, source := range inputs {
		if source == head || task.JoinedHead == head && task.JoinedInputs[id] == source {
			continue
		}
		if github.Token == "" {
			if s.tokens == nil {
				return nil, retryingCompletion(http.StatusBadGateway, "ATTESTATION_READ_FAILED", "GitHub token source is unavailable; nothing was recorded; retry this completion")
			}
			repo, err := p.issue.Repository()
			if err == nil {
				repo = s.serving(repo)
				lease, mintErr := s.tokens.Token(ctx, appauth.Implement, repo.Owner())
				err = mintErr
				github = githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(s.githubAPI, repo)}
			}
			if err != nil {
				return nil, retryingCompletion(http.StatusBadGateway, "ATTESTATION_READ_FAILED", fmt.Sprintf("could not read input ancestry: %v; nothing was recorded; retry this completion", err))
			}
		}
		comparison, err := github.Compare(ctx, source, head)
		if err != nil {
			return nil, retryingCompletion(http.StatusBadGateway, "ATTESTATION_READ_FAILED", fmt.Sprintf("could not compare input %s at %s with read head %s: %v; nothing was recorded; retry this completion", id, source, head, err))
		}
		switch comparison.Status {
		case "ahead", "identical":
		case "behind", "diverged":
			return nil, refusingCompletion(http.StatusConflict, "ATTESTATION_OLD_HEAD", fmt.Sprintf("read head %s does not contain input %s at %s; nothing was recorded", head, id, source))
		default:
			return nil, retryingCompletion(http.StatusBadGateway, "ATTESTATION_READ_FAILED", "GitHub returned an unknown comparison status; nothing was recorded; retry this completion")
		}
	}
	return proof, nil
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
	if !intake.LateAttestationReport(p.plan, p.task, place.Position, row, run, req.Commit) {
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

func (p completionPosition) readEntry(run record.Run, place int) int64 {
	if own := p.run.Ref.Place(); own.Task == p.task && own.Kind == record.PlaceStep && own.Place == place {
		return p.run.Entry.Entry
	}
	return run.Entry.Entry
}

func attestationWaitingMessage(stored *record.StoredPlan, task record.PlanTask) string {
	if task.StepWait != record.StepWaitVerifying {
		return "this step waits for its inputs or its gate and accepts no completion; nothing was recorded"
	}
	of := "its issue"
	if over, ok := stored.VerifyingTask(); ok {
		of = "task " + over
	}
	return fmt.Sprintf("task %s waits for the verifying of %s, while which nothing re-attests, "+
		"and accepts no completion until that verifying ends; nothing was recorded", task.Task, of)
}
