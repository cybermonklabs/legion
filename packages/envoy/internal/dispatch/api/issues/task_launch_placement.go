package issues

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func taskLaunchOpeningPull(workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt) (*report.ResultPullRequest, error) {
	if workflow.Plan == nil || attempt.PlanID != workflow.Plan.ID {
		return nil, nil
	}
	opening, err := workflow.TaskOpeningPull(workflowstore.PlanTask(attempt.Definition))
	if errors.Is(err, workflowstore.ErrTaskStale) {
		return nil, core.ErrReportStale
	}
	return opening, err
}

func mayTakeNewTaskPlace(a *workflowstore.TaskAttempt, turn workflowstore.LaunchTurn) bool {
	latest := a.LatestLaunch()
	return latest == nil || turn.Next &&
		(latest.EndResult == report.CheckoutMismatch ||
			a.Definition.PullRequest > 0 && (workflowstore.GeneratedMerger(a.TaskKey) || workflowstore.IsGeneratedRetro(a)))
}

func retainedTaskLaunch(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt, turn workflowstore.LaunchTurn) (*workflowstore.AttemptLaunch, error) {
	latest := a.LatestLaunch()
	if !mayTakeNewTaskPlace(a, turn) || workflow.ConvertedMerger(a) {
		return latest, nil
	}
	if latest == nil {
		return nil, nil
	}
	imported, err := workflowstore.ImportedTaskWorktreePlacement(ctx, tx, workflow.Issue, a.ID, latest.Placement)
	if err != nil || !imported {
		return nil, err
	}
	return latest, nil
}

func taskLaunchRepository(workflow *workflowstore.TaskWorkflow, task workflowstore.PlanTask, requested string) (string, error) {
	if task.Repository != "" {
		if requested != "" && !strings.EqualFold(requested, task.Repository) {
			return "", core.ErrReportStale
		}
		return strings.ToLower(task.Repository), nil
	}
	if requested == "" && workflow.Repository != nil {
		return strings.ToLower(*workflow.Repository), nil
	}
	return strings.ToLower(requested), nil
}

func taskLaunchCapabilityRepository(workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, requested string) (string, error) {
	capability := attempt.Authority.Capability
	if capability == nil {
		return requested, nil
	}
	_, task := workflow.MatchTask(attempt.TaskKey)
	if task == nil || task.TaskKey() != attempt.TaskKey || task.Role != capability.Role ||
		!strings.EqualFold(workflow.TaskSourceRepository(*task), capability.Repository) ||
		requested != "" && !strings.EqualFold(requested, capability.Repository) {
		return "", core.ErrReportStale
	}
	return capability.Repository, nil
}

func (write *runReportWrite) anchorTaskPlacement(placement *report.Placement) error {
	if placement.PullRequest == 0 && placement.RepositoryID > 0 {
		return nil
	}
	ctx := write.request.Context()
	pull := report.ResultPullRequest{Repository: placement.Repository, Number: placement.PullRequest}
	projectID, err := workflowstore.ReadProjectRepositoryID(ctx, write.tx, write.project, placement.Repository)
	if err != nil {
		return err
	}
	if placement.RepositoryID > 0 && projectID > 0 && placement.RepositoryID != projectID {
		return conflictingReportPull(&pull, "the launch's repository ID differs from the project's recorded repository ID")
	}
	repositoryID := cmp.Or(placement.RepositoryID, projectID)
	if pull.Number == 0 {
		placement.RepositoryID = repositoryID
		return nil
	}

	var observed workflowstore.ReportPullIdentity
	switch {
	case placement.RepositoryID == 0 && placement.PullID > 0:
		observed.RepositoryID, err = workflowstore.ReadRepositoryIDByPullID(ctx, write.tx, pull.Number, placement.PullID)
	case repositoryID > 0:
		observed, _, err = workflowstore.ReadReportPullIdentityInRepository(ctx, write.tx, write.Issue,
			pull.Repository, pull.Number, repositoryID, true)
	default:
		observed, err = workflowstore.ReadNamedPullIdentity(ctx, write.tx, write.Issue, pull.Repository, pull.Number)
	}
	if errors.Is(err, workflowstore.ErrReportPullObservationsDisagree) {
		return conflictingReportPull(&pull, "Dispatch holds observations of the pull request with different IDs")
	}
	if err != nil {
		return err
	}
	if placement.RepositoryID == 0 && placement.PullID > 0 && observed.RepositoryID == 0 {
		return unconfirmedLaunchPull(pull, "Dispatch has no recorded repository ID for the launch's pull ID")
	}
	if repositoryID > 0 && observed.RepositoryID > 0 && repositoryID != observed.RepositoryID {
		return conflictingReportPull(&pull, "the observed pull ID belongs to a different repository from the one this launch must match")
	}
	if placement.PullID > 0 && observed.PullID > 0 && placement.PullID != observed.PullID {
		return conflictingReportPull(&pull, "Dispatch's observation has a different pull ID from the one this launch must match")
	}
	placement.RepositoryID = cmp.Or(repositoryID, observed.RepositoryID)
	placement.PullID = cmp.Or(placement.PullID, observed.PullID)
	return nil
}

func unconfirmedLaunchPull(pull report.ResultPullRequest, reason string) error {
	return core.Errorf(apicode.RunReportPullIdentityUnavailable,
		"Dispatch cannot confirm the identity of %s#%d yet: %s. A GitHub pull_request webhook (/webhook/github) records both IDs when the pull request is opened or updated. Confirm the launch again.", pull.Repository, pull.Number, reason)
}

func taskLaunchPlacement(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt,
	input report.Binding, turn workflowstore.LaunchTurn, opening *report.ResultPullRequest, defaultHead taskLaunchHead, pullHead taskPullHeadReader) (*report.Placement, error) {
	place, _, err := selectTaskLaunchPlacement(ctx, tx, workflow, a, input, turn, opening, defaultHead, pullHead)
	return place, err
}

func selectTaskLaunchPlacement(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt,
	input report.Binding, turn workflowstore.LaunchTurn, opening *report.ResultPullRequest, defaultHead taskLaunchHead, pullHead taskPullHeadReader) (*report.Placement, workflowstore.JoinedLaunchBasis, error) {
	if opening == nil && a.Definition.PullRequest == 0 && a.PreparedPlacement == nil {
		if _, production := workflow.ProductionSource(a); !production {
			place, basis, err := joinedTaskLaunchPlacement(ctx, tx, workflow, a, input, turn, pullHead)
			if err != nil || place != nil {
				return place, basis, err
			}
		}
	}
	place, err := ordinaryTaskLaunchPlacement(ctx, tx, workflow, a, input, turn, opening, defaultHead, pullHead)
	return place, workflowstore.JoinedLaunchBasis{}, err
}

func joinedTaskLaunchPlacement(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt,
	input report.Binding, turn workflowstore.LaunchTurn, pullHead taskPullHeadReader) (*report.Placement, workflowstore.JoinedLaunchBasis, error) {
	var basis workflowstore.JoinedLaunchBasis
	var place *report.Placement
	if latest := a.LatestLaunch(); latest != nil {
		basis = workflow.JoinedLaunchBasis(a, latest.Number)
		if basis.Attempt != "" {
			if latest.Placement == nil || !joinedCheckoutMatches(input, latest.Placement) && !basis.MatchesRequest(input) {
				return nil, basis, core.ErrReportStale
			}
			place = latest.Placement
		} else if latest.Retired && turn.Next && a.Report == nil {
			var err error
			place, basis, err = workflow.LegacyJoinedSuccessor(ctx, tx, a, latest)
			if errors.Is(err, workflowstore.ErrTaskStale) {
				return nil, basis, core.ErrReportStale
			}
			if err != nil || place == nil {
				return nil, basis, err
			}
			original := latest.Placement
			earlierRequest := latest.EndResult == "" && input.PullRequest == 0 && input.Revision == original.Revision &&
				strings.EqualFold(input.Repository, original.Repository)
			if !earlierRequest && !joinedCheckoutMatches(input, place) {
				return nil, basis, core.ErrReportStale
			}
		} else {
			return nil, basis, nil
		}
	} else if turn.Next {
		repository, problem := workflow.JoinedCheckRepository(a)
		if problem != "" {
			return nil, basis, core.Errorf(apicode.RunReportInput, "%s", problem)
		}
		if repository == "" {
			return nil, basis, nil
		}
		if _, err := taskLaunchCapabilityRepository(workflow, a, repository); err != nil {
			return nil, basis, err
		}
		joined, unjoined, err := workflow.JoinedAttestationInput(ctx, tx, a, repository)
		if err != nil {
			return nil, basis, err
		}
		if joined == nil {
			return nil, basis, core.Errorf(apicode.RunReportInput,
				"task %s has no reported join of its attested inputs (%s). Run a join that took those inputs", a.Definition.ID, strings.Join(unjoined, ", "))
		}
		place = &report.Placement{Workspace: "issue", PlaceKey: workflow.Issue, Repository: repository, Revision: joined.Report.Commit}
		if a.Definition.Workspace != nil && *a.Definition.Workspace != "issue" {
			place.Workspace = *a.Definition.Workspace
			place.PlaceKey += "/" + a.TaskKey
		}
		basis = workflowstore.JoinedLaunchBasis{Attempt: joined.ID, Pull: workflow.JoinedReportPull(joined, repository)}
		if basis.Pull != nil {
			place.PullRequest, place.RepositoryID, place.PullID = basis.Pull.Number, basis.Pull.RepositoryID, basis.Pull.PullID
		} else if workflowstore.ResultPullRequest(joined) != nil {
			return nil, basis, core.ErrReportStale
		}
		if input.PullRequest == 0 {
			inputAtJoin := input
			inputAtJoin.Revision = ""
			if !joinedCheckoutMatches(inputAtJoin, place) {
				return nil, basis, core.ErrReportStale
			}
		} else if !joinedCheckoutMatches(input, place) {
			return nil, basis, core.ErrReportStale
		}
	}
	if place == nil {
		return nil, basis, nil
	}
	return confirmJoinedPlacement(workflow, place, basis.WithRequest(input), pullHead)
}

func confirmJoinedPlacement(workflow *workflowstore.TaskWorkflow, place *report.Placement, basis workflowstore.JoinedLaunchBasis,
	pullHead taskPullHeadReader) (*report.Placement, workflowstore.JoinedLaunchBasis, error) {
	if !commitid.Valid(place.Revision) || commitid.Zero(place.Revision) || (basis.Pull == nil) != (place.PullRequest == 0) {
		return nil, basis, core.ErrReportStale
	}
	if basis.Pull != nil {
		if basis.Pull.RepositoryID <= 0 || basis.Pull.PullID <= 0 || basis.Pull.Number != place.PullRequest ||
			basis.Pull.RepositoryID != place.RepositoryID || basis.Pull.PullID != place.PullID ||
			!strings.EqualFold(basis.Pull.Repository, place.Repository) {
			return nil, basis, core.ErrReportStale
		}
		current, err := pullHead(*basis.Pull)
		if err != nil {
			return nil, basis, err
		}
		observed := workflow.ObservedJoinedPull(basis.Pull)
		if observed == nil || observed.Head != place.Revision || !strings.EqualFold(observed.HeadRepository, place.Repository) ||
			current.Ambiguous || current.InRepository == nil || !*current.InRepository || current.Head != place.Revision ||
			current.State != observed.State || current.State != "open" && current.State != "merged" ||
			!strings.EqualFold(current.Repository, place.Repository) ||
			current.RepositoryID != basis.Pull.RepositoryID || current.PullRequestID != basis.Pull.PullID {
			return nil, basis, core.ErrReportStale
		}
	}
	return place, basis, nil
}

func joinedCheckoutMatches(input report.Binding, place *report.Placement) bool {
	return (input.Repository == "" || strings.EqualFold(input.Repository, place.Repository)) &&
		(input.Revision == "" || input.Revision == place.Revision) &&
		(input.PullRequest == 0 || input.PullRequest == place.PullRequest)
}

func ordinaryTaskLaunchPlacement(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt,
	input report.Binding, turn workflowstore.LaunchTurn, opening *report.ResultPullRequest, defaultHead taskLaunchHead, pullHead taskPullHeadReader) (*report.Placement, error) {
	capabilityRepository, err := taskLaunchCapabilityRepository(workflow, a, "")
	if err != nil {
		return nil, err
	}
	requested := input.Repository
	if requested == "" {
		requested = capabilityRepository
	}
	assigned := opening
	if assigned == nil && a.Definition.PullRequest > 0 {
		assigned = &report.ResultPullRequest{Repository: a.Definition.Repository, Number: a.Definition.PullRequest}
	}
	delivery, merge, production := workflow.ProductionMerge(a)
	if production {
		if delivery == nil || !commitid.Valid(merge) || commitid.Zero(merge) ||
			requested != "" && !strings.EqualFold(requested, delivery.Repository) {
			return nil, core.ErrReportStale
		}
		assigned = &report.ResultPullRequest{Repository: delivery.Repository, Number: delivery.Number,
			RepositoryID: delivery.RepositoryID, PullID: delivery.PullID}
		requested = delivery.Repository
	}
	if capabilityRepository != "" && (assigned == nil && !launchRepositoryMatches(requested, capabilityRepository, "", "") ||
		assigned != nil && !strings.EqualFold(assigned.Repository, capabilityRepository)) {
		return nil, core.ErrReportStale
	}
	saved := a.LatestLaunch()
	active := saved != nil && !saved.Retired && saved.Number == turn.Number && saved.Session != "" && saved.Session == input.Session
	sameBinding := active && workflow.LaunchHasBinding(a.ID, turn.Number, input.BindingID)
	sameLaunchBinding := saved != nil && !saved.Retired && saved.Number == turn.Number &&
		(saved.Session == "" || saved.Session == input.Session) && workflow.LaunchHasBinding(a.ID, turn.Number, input.BindingID)
	legacyOpeningTester := opening != nil && assigned == opening && opening.RepositoryID == 0 && opening.PullID == 0 &&
		workflowstore.PlanTask(a.Definition).Testing()
	legacyReplay := legacyOpeningTester && sameBinding && saved.Placement != nil &&
		saved.Placement.RepositoryID == 0 && saved.Placement.PullID == 0
	var boundLegacyOpening *report.ResultPullRequest
	if legacyOpeningTester {
		bound := *opening
		err := tx.QueryRow(ctx, `
			select coalesce(original_repository_id, 0), coalesce(original_pull_request_id, 0)
			from workflow_task_pull_requests where repo = $1 and number = $2 and issue_key = $3`,
			strings.ToLower(opening.Repository), opening.Number, workflow.Issue).Scan(&bound.RepositoryID, &bound.PullID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if bound.RepositoryID != 0 || bound.PullID != 0 {
			if bound.RepositoryID <= 0 || bound.PullID <= 0 {
				return nil, core.ErrReportStale
			}
			boundLegacyOpening = &bound
		}
	}
	if prepared := a.PreparedPlacement; prepared != nil && turn.First {
		if production || assigned == nil || assigned.Number != prepared.PullRequest ||
			!strings.EqualFold(assigned.Repository, prepared.Repository) {
			return nil, preparedPullRefusal(prepared.PullRequest, "the assigned pull differs from the prepared placement")
		}
		if !assigned.MatchesIdentity(prepared.RepositoryID, prepared.PullID) {
			return nil, preparedPullRefusal(prepared.PullRequest, "the assigned pull identity differs from the prepared placement")
		}
		return preparedTaskLaunchPlacement(workflow.Issue, a, input, pullHead, boundLegacyOpening, sameBinding)
	}
	if boundLegacyOpening != nil {
		assigned = boundLegacyOpening
	}
	task := workflowstore.PlanTask(a.Definition)
	plannedPull := !production && opening == nil && assigned != nil &&
		(task.Checking() || task.Role == "implementer" || task.Type == "implementation")
	if plannedPull && a.BoundPull != nil {
		assigned.RepositoryID, assigned.PullID = a.BoundPull.RepositoryID, a.BoundPull.PullID
	} else if plannedPull {
		identity, err := workflowstore.TaskBoundPullIdentity(ctx, tx, workflow.Issue, a.TaskKey, assigned.Repository, assigned.Number)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		assigned.RepositoryID, assigned.PullID = identity.RepositoryID, identity.PullID
	}
	input.Repository = requested
	var currentHead, currentRepository string
	if assigned != nil {
		currentRepository = assigned.Repository
		pull := delivery
		if !production && assigned.RepositoryID == 0 && assigned.PullID == 0 {
			pull = workflow.Pull(assigned.Repository, assigned.Number)
		}
		if assigned.RepositoryID != 0 || assigned.PullID != 0 {
			subject := *assigned
			if production {
				subject = report.ResultPullRequest{Repository: delivery.Repository, Number: delivery.Number}
			}
			current, err := pullHead(subject)
			if err != nil {
				return nil, err
			}
			if !production {
				currentRepository = current.Repository
				pull = workflow.Pull(currentRepository, assigned.Number)
			}
			proved := current.InRepository != nil && *current.InRepository
			replaysUnread := legacyReplay && pull != nil && pull.Head == "" && current.InRepository == nil &&
				current.State == "open" && current.AttributionComplete && current.Issue == workflow.Issue &&
				current.Head == saved.Placement.Revision
			if current.Ambiguous || pull == nil || current.State != pull.State ||
				plannedPull && a.BoundPull != nil && !strings.EqualFold(a.BoundPull.Repository, currentRepository) ||
				!replaysUnread && (!proved || current.Head != pull.Head) ||
				!assigned.MatchesIdentity(pull.RepositoryID, pull.PullID) ||
				!assigned.MatchesIdentity(current.RepositoryID, current.PullRequestID) {
				return nil, core.Errorf(apicode.RunReportConflict,
					"the task for pull request #%d cannot launch because Dispatch could not confirm the assigned pull and its current head", assigned.Number)
			}
		}
		if pull != nil && strings.EqualFold(pull.HeadRepository, currentRepository) &&
			(pull.State == "open" || pull.State == "merged") {
			currentHead = pull.Head
		}
		if production {
			currentHead = merge
		}
	}
	placementRepository := strings.ToLower(currentRepository)
	if assigned != nil {
		replayRepository := ""
		if sameLaunchBinding && saved.Placement != nil && assigned.RepositoryID > 0 && assigned.PullID > 0 &&
			assigned.MatchesIdentity(saved.Placement.RepositoryID, saved.Placement.PullID) {
			replayRepository = saved.Placement.Repository
		}
		if !launchRepositoryMatches(requested, assigned.Repository, currentRepository, replayRepository) {
			return nil, core.ErrReportStale
		}
		// Older daemons require an exact confirmation to keep the requested name.
		if plannedPull && a.BoundPull != nil && input.Revision != "" &&
			strings.EqualFold(requested, assigned.Repository) && !strings.EqualFold(requested, currentRepository) {
			if input.Revision != currentHead || assigned.RepositoryID <= 0 || assigned.PullID <= 0 {
				return nil, core.ErrReportStale
			}
			if err := requireFormerTaskPullName(ctx, tx, *assigned); err != nil {
				return nil, err
			}
			placementRepository = requested
		}
	}
	reviewInputs := report.IsReviewTaskRole(a.Definition.Role, a.Definition.Type) &&
		slices.ContainsFunc(a.Inputs, func(input workflowstore.AttemptInput) bool { return input.Attests })
	latest, err := retainedTaskLaunch(ctx, tx, workflow, a, turn)
	if err != nil {
		return nil, err
	}
	if latest != nil {
		p := latest.Placement
		if p != nil && turn.Next && workflow.ConvertedMerger(a) && p.Revision != currentHead {
			moved := *p
			moved.Revision = currentHead
			if !workflow.ConvertedMergerHeadApproved(&moved) {
				return nil, core.ErrReportStale
			}
			p = &moved
		}
		if p == nil {
			return nil, core.ErrReportStale
		}
		retainedIdentity := assigned != nil && assigned.RepositoryID > 0 && assigned.PullID > 0 &&
			assigned.MatchesIdentity(p.RepositoryID, p.PullID)
		if assigned == nil && !launchRepositoryMatches(input.Repository, p.Repository, "", "") ||
			input.Revision != "" && input.Revision != p.Revision || input.PullRequest != 0 && input.PullRequest != p.PullRequest {
			return nil, core.ErrReportStale
		}
		active := !latest.Retired && latest.Number == turn.Number && latest.Session != "" && latest.Session == input.Session
		legacyProduction := production && p.RepositoryID == 0 && p.PullID == 0
		legacyOpening := boundLegacyOpening != nil && p.RepositoryID == 0 && p.PullID == 0
		legacyPlanned := plannedPull && assigned.RepositoryID > 0 && assigned.PullID > 0 && p.RepositoryID == 0 && p.PullID == 0 &&
			strings.EqualFold(p.Repository, assigned.Repository) &&
			(turn.Next || sameLaunchBinding && strings.EqualFold(p.Repository, currentRepository) &&
				(sameBinding || p.Revision == currentHead))
		if assigned != nil && (p.PullRequest != assigned.Number ||
			(!launchRepositoryMatches(p.Repository, assigned.Repository, currentRepository, "") && !(retainedIdentity && (sameLaunchBinding || turn.Next))) ||
			(!legacyProduction && !legacyOpening && !legacyPlanned && !assigned.MatchesIdentity(p.RepositoryID, p.PullID)) ||
			(production || !active) && (!commitid.Valid(currentHead) || p.Revision != currentHead)) {
			return nil, core.ErrReportStale
		}
		if mayTakeNewTaskPlace(a, turn) && assigned == nil && p.PullRequest > 0 {
			if reviewInputs && workflow.ReviewInputPull(a, p) == nil {
				return nil, core.ErrReportStale
			}
			if !reviewInputs && input.PullRequest != 0 && input.Revision != "" {
				if pull := workflow.Pull(p.Repository, p.PullRequest); pull != nil && p.Revision != pull.Head {
					return nil, core.ErrReportStale
				}
			}
		}
		if legacyProduction && turn.Number > latest.Number {
			placement := *p
			placement.RepositoryID, placement.PullID = assigned.RepositoryID, assigned.PullID
			return &placement, nil
		}
		if !production && turn.Next && (legacyPlanned || retainedIdentity && !strings.EqualFold(p.Repository, placementRepository)) {
			placement := *p
			placement.Repository = placementRepository
			placement.RepositoryID, placement.PullID = assigned.RepositoryID, assigned.PullID
			return &placement, nil
		}
		return p, nil
	}
	workspace := "issue"
	if a.Definition.Workspace != nil {
		workspace = *a.Definition.Workspace
	}
	repo := requested
	if !production {
		if assigned != nil {
			repo = assigned.Repository
		}
		repo, err = taskLaunchRepository(workflow, workflowstore.PlanTask(a.Definition), repo)
		if err != nil {
			return nil, err
		}
	}
	place := &report.Placement{Workspace: workspace, PlaceKey: workflow.Issue, Repository: repo,
		Revision: input.Revision, PullRequest: input.PullRequest}
	if assigned != nil {
		if input.PullRequest != 0 && input.PullRequest != assigned.Number ||
			!commitid.Valid(currentHead) || input.Revision != "" && input.Revision != currentHead {
			return nil, core.ErrReportStale
		}
		place.Repository, place.PullRequest, place.Revision = placementRepository, assigned.Number, currentHead
		place.RepositoryID, place.PullID = assigned.RepositoryID, assigned.PullID
	} else if reviewInputs {
		pull := workflow.ReviewInputPull(a, place)
		if input.PullRequest != 0 && (pull == nil || input.PullRequest != pull.Number) {
			return nil, core.ErrReportStale
		}
		if pull != nil {
			place.PullRequest, place.Revision = pull.Number, pull.Head
		}
	} else if pull := workflow.Pull(place.Repository, place.PullRequest); pull != nil {
		if place.Revision != "" && place.Revision != pull.Head {
			return nil, core.ErrReportStale
		}
		place.Revision = pull.Head
	}
	if workspace != "issue" {
		if place.Revision == "" && defaultHead.repository == place.Repository {
			place.Revision = defaultHead.revision
			place.RepositoryID = defaultHead.repositoryID
		}
		place.PlaceKey += "/" + a.TaskKey
	}
	if place.Revision != "" && !commitid.Valid(place.Revision) || place.PullRequest < 0 ||
		place.PullRequest > 0 && place.Repository == "" || workspace != "issue" && (place.Revision == "" || place.Repository == "") {
		return nil, core.Errorf(apicode.RunReportInput, "the placement requires a valid repository, revision and pull request where applicable")
	}
	return place, nil
}

// requireFormerTaskPullName permits a renamed pull's previous name until the
// provider records a replacement there, even on a different pull number.
func requireFormerTaskPullName(ctx context.Context, tx pgx.Tx, pull report.ResultPullRequest) error {
	if err := lockTaskPullHead(ctx, tx, pull.Repository, pull.Number); err != nil {
		return err
	}
	var replaced bool
	err := tx.QueryRow(ctx, `
		with named as (
			select number, pull_repository_id, pull_request_id, coalesce(event_at, checked_at) as observed_at
			from pull_request_heads where lower(repo) = lower($1)
		)
		select exists (
			select from named other
			where (other.number = $2 and (
				other.pull_repository_id > 0 and other.pull_repository_id <> $3
				or other.pull_request_id > 0 and other.pull_request_id <> $4))
			or (other.pull_repository_id > 0 and other.pull_repository_id <> $3 and other.pull_request_id > 0
				and not exists (
					select from named held
					where held.pull_repository_id = $3 and held.pull_request_id > 0
					  and held.observed_at >= other.observed_at)))`,
		pull.Repository, pull.Number, pull.RepositoryID, pull.PullID).Scan(&replaced)
	if err != nil {
		return err
	}
	if replaced {
		return core.ErrReportStale
	}
	return nil
}

func launchRepositoryMatches(requested, assigned, current, saved string) bool {
	return requested == "" || strings.EqualFold(requested, assigned) ||
		strings.EqualFold(requested, current) || strings.EqualFold(requested, saved)
}

func preparedTaskLaunchPlacement(issue string, attempt *workflowstore.TaskAttempt, input report.Binding,
	pullHead taskPullHeadReader, boundOpening *report.ResultPullRequest, replay bool) (*report.Placement, error) {
	prepared := attempt.PreparedPlacement
	placement := prepared
	latest := attempt.LatestLaunch()
	if latest == nil && (input.Repository == "" || input.Revision == "" || input.PullRequest == 0) ||
		input.Repository != "" && !strings.EqualFold(input.Repository, placement.Repository) ||
		input.Revision != "" && input.Revision != placement.Revision ||
		input.PullRequest != 0 && input.PullRequest != placement.PullRequest {
		return nil, preparedPullRefusal(placement.PullRequest, "the requested repository, head or pull differs from the prepared placement")
	}
	if latest != nil {
		if len(attempt.Launches) != 1 || latest.Retired || latest.Placement == nil {
			return nil, core.ErrReportStale
		}
		confirmed := *latest.Placement
		if prepared.RepositoryID == 0 {
			confirmed.RepositoryID = 0
		}
		if prepared.PullID == 0 {
			confirmed.PullID = 0
		}
		if confirmed != *prepared {
			return nil, core.ErrReportStale
		}
		placement = latest.Placement
	}
	current, err := pullHead(report.ResultPullRequest{Repository: placement.Repository, Number: placement.PullRequest})
	if err != nil {
		return nil, err
	}
	proved := current.InRepository != nil && *current.InRepository
	legacyExact := current.LegacyOwnRepositoryObservation && current.Identified() &&
		current.RepositoryID == placement.RepositoryID && current.PullRequestID == placement.PullID
	replaysUnread := boundOpening == nil && replay && current.InRepository == nil &&
		(legacyExact || current.RepositoryID == 0 && current.PullRequestID == 0)
	if current.Repository != "" {
		switch {
		case current.Ambiguous:
			return nil, preparedPullRefusal(placement.PullRequest, "Dispatch holds conflicting observations of the pull identity")
		case !current.AttributionComplete || current.Issue != issue || !strings.EqualFold(current.Repository, placement.Repository):
			return nil, preparedPullRefusal(placement.PullRequest, "the current observation does not attribute the pull to this issue and repository")
		case current.State != "open":
			return nil, preparedPullRefusal(placement.PullRequest, "the pull is no longer open")
		case current.Head != placement.Revision:
			return nil, preparedPullRefusal(placement.PullRequest, "the pull head changed after the placement was prepared")
		case current.RepositoryID != 0 && placement.RepositoryID != 0 && placement.RepositoryID != current.RepositoryID,
			current.PullRequestID != 0 && placement.PullID != 0 && placement.PullID != current.PullRequestID:
			return nil, preparedPullRefusal(placement.PullRequest, "the recorded pull identity differs from the prepared placement")
		case !(report.ResultPullRequest{RepositoryID: prepared.RepositoryID, PullID: prepared.PullID}).MatchesIdentity(current.RepositoryID, current.PullRequestID):
			return nil, preparedPullRefusal(placement.PullRequest, "the observed pull identity is incomplete")
		case !proved && !replaysUnread:
			return nil, preparedPullRefusal(placement.PullRequest, "Dispatch lacks current own-repository proof")
		}
	}
	if boundOpening != nil {
		if current.Repository == "" || !boundOpening.MatchesIdentity(current.RepositoryID, current.PullRequestID) {
			return nil, preparedPullRefusal(placement.PullRequest, "Dispatch cannot confirm the original pull identity")
		}
		if latest == nil {
			confirmed := *placement
			confirmed.RepositoryID, confirmed.PullID = boundOpening.RepositoryID, boundOpening.PullID
			return &confirmed, nil
		}
	}
	return placement, nil
}

func preparedPullRefusal(number int, cause string) error {
	return core.Errorf(apicode.RunReportConflict, "the prepared launch for pull request #%d was refused because %s", number, cause)
}
