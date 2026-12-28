package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// PullCreationRoute checks whether a launch can open a pull with its branch preparation credential.
const PullCreationRoute = "/legion/v1/reviews/pull-creation"

// PullCreationRequest names the exact pull the authenticated launch intends to open.
type PullCreationRequest struct {
	BootToken  string `json:"bootToken"`
	Generation uint64 `json:"generation"`
	Repository string `json:"repository"`
	Branch     string `json:"branch"`
	Base       string `json:"base"`
}

// PullCreationResponse confirms the request matches a permitted preparation of the current launch.
type PullCreationResponse struct {
	PreparesBranch bool `json:"preparesBranch"`
}

// RetainedPullPending is the refusal when the current retained comparison does not permit opening a pull.
const RetainedPullPending = "RETAINED_REVIEW_PENDING"

func (s *server) pullCreation(w http.ResponseWriter, r *http.Request) {
	var req PullCreationRequest
	if !s.readBody(w, r, &req, nil) {
		return
	}
	if s.bootTokens == nil || s.supervisor == nil || req.BootToken == "" {
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidBootToken.Status, claim.InvalidBootToken)
		return
	}
	token, machine, ok := s.claimByBootToken(w, r, claim.BootCaller{BootToken: req.BootToken}, req.Generation, "pull creation")
	if !ok {
		return
	}
	if _, err := ghrepo.Parse("repository", req.Repository); err != nil || req.Branch == "" || req.Base == "" {
		s.refuse(w, r, http.StatusBadRequest, "name the pull request's repository, head branch and base branch")
		return
	}
	if s.pool == nil || s.records == nil {
		s.writeFailure(w, r, http.StatusServiceUnavailable, "RECORD_UNAVAILABLE", "the pull request's preparation could not be read")
		return
	}
	var permitted, pending bool
	err := store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		worker := machine.Claim()
		if worker.Generation != req.Generation {
			return nil
		}
		issue, err := s.records.Issue(ctx, tx, worker.Issue)
		if err != nil || issue == nil || issue.Lingers() || !record.InWorkflow(*issue) {
			return err
		}
		repo := issue.GitHubRepo
		if repo == "" {
			repo = issue.Repo
		}
		if !strings.EqualFold(req.Repository, repo) {
			return nil
		}
		run, found, err := s.records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, token)
		if err != nil || !found || run.Claim != token || run.Role != worker.Role || run.Mark != record.RunOpen || run.Ref.Kind() != record.PlaceStep {
			return err
		}
		planned, err := s.records.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil || planned == nil {
			return err
		}
		task, found := planned.TaskOf(run.Ref.Task().String())
		if !found || planned.Implements(task.Task) || task.BranchOf(issue.Key) != req.Branch {
			return nil
		}
		given, _, err := record.ResolveRunPreparation(ctx, tx, s.records, planned, run)
		place := run.Ref.Place().TaskPlace()
		if err != nil || planned.PreparesStartedStepAt(task.Task, place, given) != place.Position {
			return err
		}
		target, retained := record.RetainedReviewOf(*issue, planned, run)
		if !retained {
			permitted = true
			return nil
		}
		generation, entry := worker.ServingAt(issue.Generation, phase.Reviewing, run.Role)
		if generation != issue.Generation || entry <= 0 || entry != run.Entry.Entry {
			return nil
		}
		served, found, err := s.records.RunOfEntry(ctx, tx, issue.Key, generation, token, run.Role, entry)
		if err != nil || !found || served.Ref != run.Ref || served.Mark != record.RunOpen {
			return err
		}
		input, found := planned.TaskOf(task.Needs[0])
		if !found || input.PassedHead != target.InputHead || !input.State.StepsPassed() || req.Base != target.BaseRef {
			return nil
		}
		receipt, err := s.records.RetainedReview(ctx, tx, run.Ref)
		if err == nil {
			permitted = target.ResultOf(receipt) == record.RetainedReviewChanged
			pending = !permitted
		}
		return err
	})
	switch {
	case err != nil:
		s.logRequestFailure(r, err, "api: read permission to open a scoped pull")
		s.writeFailure(w, r, http.StatusServiceUnavailable, "RECORD_UNAVAILABLE", "the pull request's preparation could not be read")
	case pending:
		s.writeFailure(w, r, http.StatusConflict, RetainedPullPending, "Opening this pull request requires the current saved review's changed comparison.")
	case !permitted:
		s.writeFailure(w, r, http.StatusConflict, "PULL_CREATION_NOT_CURRENT", "the pull request does not match this launch's current branch preparation")
	default:
		s.writeUnparsedAnswer(w, r, http.StatusOK, PullCreationResponse{PreparesBranch: true})
	}
}
