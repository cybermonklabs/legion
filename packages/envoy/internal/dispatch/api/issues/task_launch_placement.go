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

func taskLaunchAssignment(attempt *workflowstore.TaskAttempt, opening *report.ResultPullRequest) *report.ResultPullRequest {
	if opening != nil {
		bound := *opening
		return &bound
	}
	if attempt.Definition.PullRequest > 0 {
		return &report.ResultPullRequest{Repository: attempt.Definition.Repository, Number: attempt.Definition.PullRequest}
	}
	return nil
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
	imported, err := importedTaskWorktreePlacement(ctx, tx, workflow.Issue, a.ID, latest.Placement)
	if err != nil || !imported {
		return nil, err
	}
	return latest, nil
}

func importedTaskWorktreePlacement(ctx context.Context, tx pgx.Tx, issue, attempt string, place *report.Placement) (bool, error) {
	if place == nil || place.Workspace != "worktree" || place.PlaceKey == "" || place.Repository == "" {
		return false, nil
	}
	placement := *place
	placement.RepositoryID, placement.PullID = 0, 0
	var imported bool
	err := tx.QueryRow(ctx, `select exists (
		select from (
			select imported.attempt
			from workflow_task_imports i
			cross join lateral jsonb_array_elements(nullif(i.contents->'attempts', 'null'::jsonb)) imported(attempt)
			where i.issue_key = $1
			union all
			select c.contents->'attempt'
			from workflow_task_import_continuations c
			where c.issue_key = $1 and c.run_id = $2::uuid
		) saved(attempt)
		cross join lateral jsonb_array_elements(saved.attempt->'launches') l(launch)
		where saved.attempt->>'id' = $2::uuid::text
		  and saved.attempt->>'legacy_task' <> '' and (saved.attempt->>'legacy_place')::int > 0
		  and ((l.launch->'placement') - array['repository_id', 'pull_id']) = $3::jsonb
	)`, issue, attempt, placement).Scan(&imported)
	return imported, err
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
	if placement.RepositoryID > 0 && (placement.PullRequest == 0 || placement.PullID > 0) {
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

func assignedTaskPullConflict(number int) error {
	return core.Errorf(apicode.RunReportConflict,
		"the task for pull request #%d cannot launch because Dispatch could not confirm the assigned pull and its current head", number)
}

func assignedTaskPullIdentity(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, pull report.ResultPullRequest) (report.ResultPullRequest, error) {
	var identity workflowstore.ReportPullIdentity
	var err error
	switch {
	case pull.RepositoryID > 0 && pull.PullID > 0:
		return pull, nil
	case pull.PullID > 0:
		pull.RepositoryID, err = workflowstore.ReadRepositoryIDByPullID(ctx, tx, pull.Number, pull.PullID)
	default:
		if pull.RepositoryID == 0 {
			pull.RepositoryID, err = workflowstore.ReadProjectRepositoryID(ctx, tx, workflow.Project, pull.Repository)
		}
		if err == nil && pull.RepositoryID > 0 {
			identity, _, err = workflowstore.ReadReportPullIdentityInRepository(ctx, tx, workflow.Issue, pull.Repository, pull.Number, pull.RepositoryID, true)
			pull.PullID = identity.PullID
		}
	}
	if errors.Is(err, workflowstore.ErrReportPullObservationsDisagree) {
		return pull, conflictingReportPull(&pull, "Dispatch holds observations of the assigned pull request with different IDs")
	}
	return pull, err
}

func confirmAssignedTaskPull(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, pull report.ResultPullRequest,
	input report.Binding, openingPull bool, prepared *report.Placement, readHead taskPullHeadReader) (report.ResultPullRequest, workflowstore.TaskPullHead, error) {
	original := pull
	pull, err := assignedTaskPullIdentity(ctx, tx, workflow, pull)
	if err != nil {
		return pull, workflowstore.TaskPullHead{}, err
	}
	current, err := readHead(pull)
	if err != nil {
		return pull, current, err
	}
	if !launchRepositoryMatches(input.Repository, pull.Repository, current.Repository, "") {
		return pull, current, core.ErrReportStale
	}
	if current.Repository == "" && (original.RepositoryID > 0 || original.PullID > 0 || prepared != nil && pull.RepositoryID > 0) {
		named, err := readHead(report.ResultPullRequest{Repository: pull.Repository, Number: pull.Number})
		if err != nil {
			return pull, current, err
		}
		if named.Ambiguous || pull.RepositoryID > 0 && named.RepositoryID > 0 && pull.RepositoryID != named.RepositoryID ||
			pull.PullID > 0 && named.PullRequestID > 0 && pull.PullID != named.PullRequestID {
			if prepared != nil {
				return pull, current, preparedPullRefusal(pull.Number, "the recorded pull identity differs from the prepared placement")
			}
			if openingPull {
				return pull, current, assignedTaskPullConflict(pull.Number)
			}
			return pull, current, conflictingReportPull(&pull, "Dispatch's observation has different IDs from the assigned pull")
		}
		if pull.RepositoryID > 0 && pull.PullID > 0 {
			observed, _, err := workflowstore.ReadReportPullIdentityInRepository(ctx, tx, workflow.Issue, pull.Repository, pull.Number, pull.RepositoryID, true)
			if errors.Is(err, workflowstore.ErrReportPullObservationsDisagree) || err == nil && observed.Known() && observed.PullID != pull.PullID {
				return pull, current, conflictingReportPull(&pull, "Dispatch's observation has a different pull ID from the one this launch must match")
			}
			if err != nil {
				return pull, current, err
			}
		}
	}
	if pull.RepositoryID > 0 && pull.PullID > 0 {
		name := pull
		name.Repository = cmp.Or(current.Repository, pull.Repository)
		if !openingPull && input.Repository != "" && input.Revision != "" {
			name.Repository = input.Repository
		}
		if err := requireFormerTaskPullName(ctx, tx, name, current.Repository, readHead); err != nil {
			return pull, current, err
		}
	}
	if pull.RepositoryID <= 0 || pull.PullID <= 0 || !current.Identified() {
		if prepared != nil {
			return pull, current, core.Errorf(apicode.RunReportPullIdentityUnavailable,
				"Dispatch cannot confirm the prepared launch for pull request #%d because the observed pull identity is incomplete. Retry after Dispatch receives the signed GitHub pull request event.", pull.Number)
		}
		return pull, current, unconfirmedLaunchPull(pull, "the observed pull identity is incomplete")
	}
	if prepared != nil && current.Repository != "" {
		switch {
		case !current.AttributionComplete || current.Issue != workflow.Issue:
			return pull, current, preparedPullRefusal(pull.Number, "the current observation does not attribute the pull to this issue and repository")
		case current.State != "open":
			return pull, current, preparedPullRefusal(pull.Number, "the pull is no longer open")
		case current.Head != prepared.Revision:
			return pull, current, preparedPullRefusal(pull.Number, "the pull head changed after the placement was prepared")
		case current.InRepository != nil && !*current.InRepository:
			return pull, current, preparedPullRefusal(pull.Number, "Dispatch lacks current own-repository proof")
		}
	}
	if current.Ambiguous || !pull.MatchesIdentity(current.RepositoryID, current.PullRequestID) {
		return pull, current, conflictingReportPull(&pull, "Dispatch holds conflicting observations of the assigned pull identity")
	}
	if !current.SignedLaunchObservation || current.InRepository == nil {
		return pull, current, unconfirmedLaunchPull(pull, "Dispatch needs a signed GitHub event for the current head and base")
	}
	if !*current.InRepository || !current.AttributionComplete || current.Issue != workflow.Issue ||
		current.State != "open" && current.State != "merged" {
		return pull, current, core.ErrReportStale
	}
	return pull, current, nil
}

func taskLaunchPlacement(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt,
	input report.Binding, turn workflowstore.LaunchTurn, opening *report.ResultPullRequest, defaultHead taskLaunchHead, pullHead taskPullHeadReader) (*report.Placement, error) {
	capabilityRepository, err := taskLaunchCapabilityRepository(workflow, a, "")
	if err != nil {
		return nil, err
	}
	requested := input.Repository
	if requested == "" {
		requested = capabilityRepository
	}
	assigned := taskLaunchAssignment(a, opening)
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
	legacyOpening := opening != nil && !production && opening.RepositoryID == 0 && opening.PullID == 0
	legacyOpeningTester := legacyOpening && workflowstore.PlanTask(a.Definition).Testing()
	legacyReplay := legacyOpeningTester && sameBinding && saved.Placement != nil &&
		saved.Placement.RepositoryID == 0 && saved.Placement.PullID == 0
	var boundLegacyOpening *report.ResultPullRequest
	if legacyOpening {
		bound := *opening
		err := tx.QueryRow(ctx, `
			select coalesce(original_repository_id, 0), coalesce(original_pull_request_id, 0)
			from workflow_task_pull_requests where repo = $1 and number = $2 and issue_key = $3`,
			strings.ToLower(opening.Repository), opening.Number, workflow.Issue).Scan(&bound.RepositoryID, &bound.PullID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if bound.RepositoryID != 0 || bound.PullID != 0 {
			if !mayTakeNewTaskPlace(a, turn) && (bound.RepositoryID <= 0 || bound.PullID <= 0) {
				return nil, core.ErrReportStale
			}
			boundLegacyOpening = &bound
		}
	}
	explicit := !production && opening == nil && assigned != nil
	plannedPull := explicit && !workflowstore.GeneratedMerger(a.TaskKey) && !workflowstore.IsGeneratedRetro(a)
	requiresSignedAssignment := !production && assigned != nil && mayTakeNewTaskPlace(a, turn)
	if boundLegacyOpening != nil {
		assigned = boundLegacyOpening
	} else if explicit && a.BoundPull != nil {
		assigned.RepositoryID, assigned.PullID = a.BoundPull.RepositoryID, a.BoundPull.PullID
	} else if explicit && (plannedPull || requiresSignedAssignment) {
		identity, err := workflowstore.TaskBoundPullIdentity(ctx, tx, workflow.Issue, a.TaskKey, assigned.Repository, assigned.Number)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		assigned.RepositoryID, assigned.PullID = identity.RepositoryID, identity.PullID
	}
	if requiresSignedAssignment {
		if source := workflow.GeneratedMergeTaskSource(a); source != nil {
			if recorded := workflow.RecordedResultPull(source); recorded != nil && recorded.Number == assigned.Number {
				if assigned.RepositoryID > 0 && recorded.RepositoryID > 0 && assigned.RepositoryID != recorded.RepositoryID ||
					assigned.PullID > 0 && recorded.PullID > 0 && assigned.PullID != recorded.PullID {
					return nil, conflictingReportPull(assigned, "the assignment differs from the pull recorded by the producer")
				}
				assigned.RepositoryID = cmp.Or(assigned.RepositoryID, recorded.RepositoryID)
				assigned.PullID = cmp.Or(assigned.PullID, recorded.PullID)
			}
		}
	}
	if prepared := a.PreparedPlacement; prepared != nil && turn.First {
		if production || assigned == nil || assigned.Number != prepared.PullRequest ||
			!strings.EqualFold(assigned.Repository, prepared.Repository) {
			return nil, preparedPullRefusal(prepared.PullRequest, "the assigned pull differs from the prepared placement")
		}
		return preparedTaskLaunchPlacement(ctx, tx, workflow, a, input, pullHead, *assigned, boundLegacyOpening != nil, sameBinding)
	}
	if !requiresSignedAssignment && plannedPull && assigned.RepositoryID == 0 && assigned.PullID == 0 &&
		saved != nil && saved.Placement != nil && saved.Placement.PullRequest == assigned.Number &&
		saved.Placement.RepositoryID > 0 && saved.Placement.PullID > 0 {
		assigned.RepositoryID, assigned.PullID = saved.Placement.RepositoryID, saved.Placement.PullID
	}
	input.Repository = requested
	var currentHead, currentRepository string
	if requiresSignedAssignment {
		resolved, current, err := confirmAssignedTaskPull(ctx, tx, workflow, *assigned, input, opening != nil, nil, pullHead)
		if err != nil {
			return nil, err
		}
		assigned = &resolved
		currentRepository, currentHead = current.Repository, current.Head
	} else if assigned != nil {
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
			}
			proved := current.InRepository != nil && *current.InRepository
			if !production {
				pull = workflow.Pull(currentRepository, assigned.Number)
			}
			replaysUnread := legacyReplay && pull != nil && pull.Head == "" && current.InRepository == nil &&
				current.State == "open" && current.AttributionComplete && current.Issue == workflow.Issue &&
				current.Head == saved.Placement.Revision
			if current.Ambiguous || pull == nil || current.State != pull.State ||
				plannedPull && a.BoundPull != nil && !strings.EqualFold(a.BoundPull.Repository, currentRepository) ||
				!replaysUnread && (!proved || current.Head != pull.Head) ||
				!assigned.MatchesIdentity(pull.RepositoryID, pull.PullID) ||
				!assigned.MatchesIdentity(current.RepositoryID, current.PullRequestID) {
				return nil, assignedTaskPullConflict(assigned.Number)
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
		keepFormerName := plannedPull && a.BoundPull != nil && input.Revision != ""
		if keepFormerName && strings.EqualFold(requested, assigned.Repository) && !strings.EqualFold(requested, currentRepository) {
			if input.Revision != currentHead || assigned.RepositoryID <= 0 || assigned.PullID <= 0 {
				return nil, core.ErrReportStale
			}
			if !requiresSignedAssignment {
				if err := requireFormerTaskPullName(ctx, tx, *assigned, currentRepository, pullHead); err != nil {
					return nil, err
				}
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
func requireFormerTaskPullName(ctx context.Context, tx pgx.Tx, pull report.ResultPullRequest, currentRepository string, readHead taskPullHeadReader) error {
	if !strings.EqualFold(pull.Repository, currentRepository) {
		if _, err := readHead(report.ResultPullRequest{Repository: pull.Repository, Number: pull.Number}); err != nil {
			return err
		}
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
		return conflictingReportPull(&pull, "the requested repository name now identifies a different repository or pull request")
	}
	return nil
}

func launchRepositoryMatches(requested, assigned, current, saved string) bool {
	return requested == "" || strings.EqualFold(requested, assigned) ||
		strings.EqualFold(requested, current) || strings.EqualFold(requested, saved)
}

func preparedTaskLaunchPlacement(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt,
	input report.Binding, pullHead taskPullHeadReader, assigned report.ResultPullRequest, boundLegacyOpening, replay bool) (*report.Placement, error) {
	prepared := attempt.PreparedPlacement
	placement := prepared
	latest := attempt.LatestLaunch()
	if latest == nil && (input.Repository == "" || input.Revision == "" || input.PullRequest == 0) ||
		input.Repository != "" && !strings.EqualFold(input.Repository, placement.Repository) ||
		input.Revision != "" && input.Revision != placement.Revision ||
		input.PullRequest != 0 && input.PullRequest != placement.PullRequest {
		return nil, preparedPullRefusal(placement.PullRequest, "the requested repository, head or pull differs from the prepared placement")
	}
	if assigned.RepositoryID > 0 && prepared.RepositoryID > 0 && assigned.RepositoryID != prepared.RepositoryID ||
		assigned.PullID > 0 && prepared.PullID > 0 && assigned.PullID != prepared.PullID {
		return nil, preparedPullRefusal(prepared.PullRequest, "the assigned pull identity differs from the prepared placement")
	}
	if latest == nil {
		assigned.RepositoryID = cmp.Or(assigned.RepositoryID, prepared.RepositoryID)
		assigned.PullID = cmp.Or(assigned.PullID, prepared.PullID)
		pull, _, err := confirmAssignedTaskPull(ctx, tx, workflow, assigned, input, false, prepared, pullHead)
		if err != nil {
			return nil, err
		}
		confirmed := *prepared
		confirmed.RepositoryID, confirmed.PullID = pull.RepositoryID, pull.PullID
		return &confirmed, nil
	}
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
	subject := report.ResultPullRequest{Repository: placement.Repository, Number: placement.PullRequest}
	current, err := pullHead(subject)
	if err != nil {
		return nil, err
	}
	imported := report.ResultPullRequest{RepositoryID: prepared.RepositoryID, PullID: prepared.PullID}
	proved := current.InRepository != nil && *current.InRepository
	legacyExact := current.LegacyOwnRepositoryObservation && current.Identified() &&
		current.RepositoryID == placement.RepositoryID && current.PullRequestID == placement.PullID
	replaysUnread := !boundLegacyOpening && replay && current.InRepository == nil &&
		(legacyExact || current.RepositoryID == 0 && current.PullRequestID == 0)
	if current.Repository != "" {
		switch {
		case current.Ambiguous:
			return nil, preparedPullRefusal(placement.PullRequest, "Dispatch holds conflicting observations of the pull identity")
		case !current.AttributionComplete || current.Issue != workflow.Issue:
			return nil, preparedPullRefusal(placement.PullRequest, "the current observation does not attribute the pull to this issue and repository")
		case current.State != "open":
			return nil, preparedPullRefusal(placement.PullRequest, "the pull is no longer open")
		case current.Head != placement.Revision:
			return nil, preparedPullRefusal(placement.PullRequest, "the pull head changed after the placement was prepared")
		case current.RepositoryID != 0 && placement.RepositoryID != 0 && placement.RepositoryID != current.RepositoryID,
			current.PullRequestID != 0 && placement.PullID != 0 && placement.PullID != current.PullRequestID:
			return nil, preparedPullRefusal(placement.PullRequest, "the recorded pull identity differs from the prepared placement")
		case !imported.MatchesIdentity(current.RepositoryID, current.PullRequestID):
			return nil, preparedPullRefusal(placement.PullRequest, "the observed pull identity is incomplete")
		case !proved && !replaysUnread:
			return nil, preparedPullRefusal(placement.PullRequest, "Dispatch lacks current own-repository proof")
		}
	}
	if boundLegacyOpening && (current.Repository == "" || !assigned.MatchesIdentity(current.RepositoryID, current.PullRequestID)) {
		return nil, preparedPullRefusal(placement.PullRequest, "Dispatch cannot confirm the original pull identity")
	}
	return placement, nil
}

func preparedPullRefusal(number int, cause string) error {
	return core.Errorf(apicode.RunReportConflict, "the prepared launch for pull request #%d was refused because %s", number, cause)
}
