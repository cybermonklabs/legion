package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func failedTasksKey(tasks []string) string {
	ordered := slices.Clone(tasks)
	slices.Sort(ordered)
	encoded, _ := json.Marshal(ordered)
	return ":failedTasks:" + string(encoded)
}

// attestationPlace is the reporting run's step, or the task's standing where no step run was read.
func (p completionPosition) attestationPlace() record.TaskPlace {
	if run := p.run.Ref.Place(); run.Task == p.task && run.Kind == record.PlaceStep {
		return run.TaskPlace()
	}
	return p.at
}

// attestationCaller is the caller kind (githubrate.WithCaller) of an attesting completion's reads
// of its inputs' ancestry (readAttestation), which the daemon's rate reading counts its calls on
// each installation by.
const attestationCaller = "attestation"

// readAttestation does GitHub I/O before the fact lock. An unchanged joined read already has
// ancestry evidence from the outbox. Every other read must contain each recorded source SHA;
// a failed read is refused, so no completion can silently turn an outage into a passing proof.
// The read is of the entry of the run the workflow core holds it to, never the entry the claim
// serves: a claim still on the entry before, whose completion at the recorded head the core takes,
// would otherwise send a read no core accepts (INFRA-9239). That run is the completion's own where
// it is the step's, whatever its start raised (readEntry), else role's run where the task stands
// (roleEntry).
func (s *server) readAttestation(w http.ResponseWriter, r *http.Request, p completionPosition, head string, role claim.Role) (*intake.AttestationRead, bool) {
	if read := p.run.AuxiliaryRead; read != nil {
		if head != read.Head {
			s.writeFailure(w, r, http.StatusConflict, "ATTESTATION_OLD_HEAD", "The report must name the tested head of its extra attestation run.")
			return nil, false
		}
		// This run delivers exact commits to read independently, not a new ancestry claim
		// about the attester's already-merged branch.
		return &intake.AttestationRead{Task: p.task, Position: p.run.Ref.Position(), Entry: p.run.Entry.Entry,
			Head: read.Head, Inputs: read.Inputs}, true
	}
	if p.plan == nil || !p.plan.TaskAttestations || p.at.Kind != record.PlaceStep {
		return nil, true
	}
	// The task stands at the first step of a join, while each member reports the step its run
	// names. Keep p.at for the standing fence and use the run's place for the proof.
	place := p.attestationPlace()
	step, ok := record.StepAt(p.steps, place)
	if !ok || !record.AttestingStep(step) && step.Type != plan.TypeImplementation {
		return nil, true
	}
	task, _ := p.plan.TaskOf(p.task)
	row, run := p.roleRow(role), p.roleEntry(role)
	if intake.LateAttestationReport(p.plan, p.task, place.Position, row, run, head) {
		return nil, true
	}
	switch {
	case task.StepWait == record.StepWaitNone:
	case task.StepWait == record.StepWaitJoin && !row.CompletedAt.IsZero() && !row.CompletedAt.Before(run.StartedAt):
		// A step joined again waits for the join of its inputs. Where the role's row holds a
		// completion this run made, the completion stands: a retry of it carries the pass the join
		// raised in its key, so it reaches this refusal rather than the applied check, and must not
		// read as lost. A join of a run that has sent nothing gets the words below.
		s.writeFailure(w, r, http.StatusConflict, "ATTESTATION_WAITING", "this step waits for the join of its inputs and accepts no completion now; "+
			"a completion this step's run already sent stands; this call recorded nothing")
		return nil, false
	default:
		s.writeFailure(w, r, http.StatusConflict, "ATTESTATION_WAITING", attestationWaitingMessage(p.plan, task))
		return nil, false
	}
	inputs, ready := p.plan.CompletionInputs(p.task, place.Position)
	if !ready {
		s.writeFailure(w, r, http.StatusConflict, "ATTESTATION_INPUT_RUNNING", "An input has no usable recorded pass. Nothing was recorded.")
		return nil, false
	}
	if len(inputs) == 0 {
		return nil, true
	}
	if head == "" {
		s.writeFailure(w, r, http.StatusBadRequest, "ATTESTATION_HEAD_REQUIRED", "an attesting completion must name the commit it read; nothing was recorded")
		return nil, false
	}
	proof := &intake.AttestationRead{Task: p.task, Position: place.Position, Entry: p.readEntry(run, place.Position), Attempt: task.JoinAttempt, Head: head, Inputs: inputs}
	ctx := githubrate.WithCaller(r.Context(), attestationCaller)
	var github githubrest.Client
	for id, source := range inputs {
		if source == head || task.JoinedHead == head && task.JoinedInputs[id] == source {
			continue
		}
		if github.Token == "" {
			if s.tokens == nil {
				s.writeFailure(w, r, http.StatusBadGateway, "ATTESTATION_READ_FAILED", "GitHub token source is unavailable; nothing was recorded; retry this completion")
				return nil, false
			}
			repo, err := p.issue.Repository()
			if err == nil {
				repo = s.serving(repo)
				lease, mintErr := s.tokens.Token(ctx, appauth.Implement, repo.Owner())
				err = mintErr
				github = githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(s.githubAPI, repo)}
			}
			if err != nil {
				s.writeFailure(w, r, http.StatusBadGateway, "ATTESTATION_READ_FAILED", fmt.Sprintf("could not read input ancestry: %v; nothing was recorded; retry this completion", err))
				return nil, false
			}
		}
		comparison, err := github.Compare(ctx, source, head)
		if err != nil {
			s.writeFailure(w, r, http.StatusBadGateway, "ATTESTATION_READ_FAILED", fmt.Sprintf("could not compare input %s at %s with read head %s: %v; nothing was recorded; retry this completion", id, source, head, err))
			return nil, false
		}
		switch comparison.Status {
		case "ahead", "identical":
		case "behind", "diverged":
			s.writeFailure(w, r, http.StatusConflict, "ATTESTATION_OLD_HEAD", fmt.Sprintf("read head %s does not contain input %s at %s; nothing was recorded", head, id, source))
			return nil, false
		default:
			s.writeFailure(w, r, http.StatusBadGateway, "ATTESTATION_READ_FAILED", "GitHub returned an unknown comparison status; nothing was recorded; retry this completion")
			return nil, false
		}
	}
	return proof, true
}

// readEntry is the entry an ancestry read names: the entry of the position's own run where that run
// is the step's at place, since the core reads the report against it, whatever its start raised (a
// run a restore left uncounted raised none, record.RunEntry); else the entry of run, role's run
// where the task stands (roleEntry).
func (p completionPosition) readEntry(run record.Run, place int) int64 {
	if own := p.run.Ref.Place(); own.Task == p.task && own.Kind == record.PlaceStep && own.Place == place {
		return p.run.Entry.Entry
	}
	return run.Entry.Entry
}

// attestationWaitingMessage is why a completion of task, whose step waits, is refused: a task held
// while a task of the issue verifies (a passed task, or a running one that waited for its
// attestation) waits for that verifying, while which nothing re-attests, and its words name the task
// the verifying stands over (record.StoredPlan.VerifyingTask), not the plan's sink, which a version
// that adds a task needing that task moves; any other wait is its inputs' or its gate's. The refusal
// is the same for every wait; only its words differ.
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
