package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

const rejectedKeyMark = ":rejected:"

func failedTasksKey(tasks []string) string {
	ordered := slices.Clone(tasks)
	slices.Sort(ordered)
	encoded, _ := json.Marshal(ordered)
	return ":failedTasks:" + string(encoded)
}

func (s *server) takenAs(ctx context.Context, keys ...string) ([]string, error) {
	var taken []string
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		taken = nil
		for _, key := range keys {
			key = storetext.Text(key)
			under, err := record.ProcessedUnder(ctx, tx, "api", key)
			if err != nil {
				return err
			}
			taken = append(taken, slices.DeleteFunc(under, func(id string) bool {
				return id != key && !strings.HasPrefix(id, key+rejectedKeyMark)
			})...)
		}
		return nil
	})
	return taken, err
}

func (p completionPosition) attestationPlace() record.TaskPlace {
	if run := p.run.Ref.Place(); run.Task == p.task && run.Kind == record.PlaceStep {
		return run.TaskPlace()
	}
	return p.at
}

const AttestationCaller = "attestation"

func (s *server) readAttestation(w http.ResponseWriter, r *http.Request, p completionPosition, req HandoffCompleteRequest, role claim.Role, entry int64, completionKey func(pass int, rejection *record.ReviewDecision) string) (*intake.AttestationRead, bool) {
	head := req.Commit
	if p.plan == nil || !p.plan.TaskAttestations || p.at.Kind != record.PlaceStep {
		return nil, true
	}
	if run := p.run; run.Mark == record.RunEnded && run.Role == role && run.Entry.Entry == entry {
		if at := run.Ref.Place(); at.Kind == record.PlaceStep && at.Task == p.task {
			return nil, true
		}
	}
	if p.retainedHead != "" && p.pullRequest == nil {
		switch {
		case p.retainedResult != record.RetainedReviewEqual:
			s.writeFailure(w, r, http.StatusConflict, "RETAINED_REVIEW_PENDING", "Report the saved input's comparison with the base, and open its pull request if the trees differ. Nothing was recorded.")
			return nil, false
		case head != p.retainedHead:
			s.writeFailure(w, r, http.StatusConflict, "RETAINED_REVIEW_NOT_CURRENT", "Complete this read-only review at the pinned input it compared. Nothing was recorded.")
			return nil, false
		}
	}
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
	if task.StepWait == record.StepWaitNone && record.AttestingStep(step) && !row.CompletedAt.IsZero() && p.pass > 0 {
		keys := make([]string, p.pass)
		for pass := range p.pass {
			keys[pass] = completionKey(pass, nil)
		}
		earlier, err := s.takenAs(r.Context(), keys...)
		if err != nil {
			s.logRequestFailure(r, err, "api: read whether an earlier pass took this completion", "issue", p.issue.Key)
			s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read whether this completion was already received")
			return nil, false
		}
		for _, key := range earlier {
			refused, err := s.spentOnRefusal(r.Context(), p.issue.Key, key)
			if err != nil {
				s.logRequestFailure(r, err, "api: read whether the workflow core refused a completion", "issue", p.issue.Key)
				s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read whether this completion was already received")
				return nil, false
			}
			if !refused {
				s.writeFailure(w, r, http.StatusConflict, "ATTESTATION_WAITING", "this step started again after it took this completion; "+
					"the completion its earlier run sent stands; this call recorded nothing")
				return nil, false
			}
		}
	}
	switch {
	case task.StepWait == record.StepWaitNone:
	case task.StepWait == record.StepWaitJoin && !row.CompletedAt.IsZero() && !row.CompletedAt.Before(run.StartedAt):
		s.writeFailure(w, r, http.StatusConflict, "ATTESTATION_WAITING", "this step waits for the join of its inputs and accepts no completion now; "+
			"a completion this step's run already sent stands; this call recorded nothing")
		return nil, false
	default:
		s.writeFailure(w, r, http.StatusConflict, "ATTESTATION_WAITING", attestationWaitingMessage(p.plan, task))
		return nil, false
	}
	inputs, ready := p.plan.CompletionInputs(p.task, place.Position)
	if !ready {
		inputs, ready = workflowcore.SharedReturnReadInputs(*p.issue, p.plan, p.task, place.Position, row, role, req.Verdict, req.FailedTasks)
	}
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
	ctx := githubrate.WithCaller(r.Context(), AttestationCaller)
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
