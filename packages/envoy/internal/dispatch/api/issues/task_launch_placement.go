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

func assignedTaskPullIdentity(ctx context.Context, tx pgx.Tx, issue, project string, pull report.ResultPullRequest) (workflowstore.ReportPullIdentity, error) {
	repositoryID, err := workflowstore.ReadProjectRepositoryID(ctx, tx, project, pull.Repository)
	if err != nil {
		return workflowstore.ReportPullIdentity{}, err
	}
	if repositoryID == 0 {
		return workflowstore.ReportPullIdentity{}, core.Errorf(apicode.RunReportPullIdentityUnavailable,
			"Dispatch has no recorded project repository ID for %s while confirming pull #%d. Retry after Dispatch records the repository identity.", pull.Repository, pull.Number)
	}
	identity, _, err := workflowstore.ReadReportPullIdentityInRepository(ctx, tx, issue, pull.Repository, pull.Number, repositoryID, true)
	if errors.Is(err, workflowstore.ErrReportPullObservationsDisagree) {
		return identity, conflictingReportPull(&pull, "Dispatch holds observations of the assigned pull request with different IDs")
	}
	if err != nil || identity.Known() {
		return identity, err
	}
	return workflowstore.ReportPullIdentity{}, unconfirmedLaunchPull(pull, "Dispatch has not recorded the assigned pull in the project's repository")
}

func unconfirmedAssignedTaskPull(ctx context.Context, tx pgx.Tx, issue string, pull report.ResultPullRequest, current workflowstore.TaskPullHead) error {
	if current.Repository == "" && pull.RepositoryID > 0 && pull.PullID > 0 {
		observed, _, err := workflowstore.ReadReportPullIdentityInRepository(ctx, tx, issue, pull.Repository, pull.Number, pull.RepositoryID, true)
		if errors.Is(err, workflowstore.ErrReportPullObservationsDisagree) || err == nil && observed.Known() && observed.PullID != pull.PullID {
			return conflictingReportPull(&pull, "Dispatch's observation has a different pull ID from the one this launch must match")
		}
		if err != nil {
			return err
		}
	}
	return core.Errorf(apicode.RunReportPullIdentityUnavailable,
		"Dispatch needs a signed GitHub event for the current head and base of %s#%d. If none arrives, edit the pull request on GitHub and retry after Dispatch receives the event.", pull.Repository, pull.Number)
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
		return preparedTaskLaunchPlacement(ctx, tx, workflow.Issue, a, input, pullHead, boundLegacyOpening, sameBinding)
	}
	if boundLegacyOpening != nil {
		assigned = boundLegacyOpening
	}
	task := workflowstore.PlanTask(a.Definition)
	plannedPull := !production && opening == nil && assigned != nil &&
		(task.Checking() || task.Role == "implementer" || task.Type == "implementation")
	requiresSignedAssignment := plannedPull && mayTakeNewTaskPlace(a, turn)
	if plannedPull && a.BoundPull != nil {
		assigned.RepositoryID, assigned.PullID = a.BoundPull.RepositoryID, a.BoundPull.PullID
	} else if plannedPull || !production && opening == nil && assigned != nil && mayTakeNewTaskPlace(a, turn) {
		identity, err := workflowstore.TaskBoundPullIdentity(ctx, tx, workflow.Issue, a.TaskKey, assigned.Repository, assigned.Number)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		assigned.RepositoryID, assigned.PullID = identity.RepositoryID, identity.PullID
	}
	var resolvingAssignment bool
	if plannedPull && assigned.RepositoryID == 0 && assigned.PullID == 0 {
		if saved != nil && saved.Placement != nil && saved.Placement.PullRequest == assigned.Number &&
			saved.Placement.RepositoryID > 0 && saved.Placement.PullID > 0 {
			assigned.RepositoryID, assigned.PullID = saved.Placement.RepositoryID, saved.Placement.PullID
		} else if requiresSignedAssignment {
			identity, err := assignedTaskPullIdentity(ctx, tx, workflow.Issue, workflow.Project, *assigned)
			if err != nil {
				return nil, err
			}
			assigned.RepositoryID, assigned.PullID = identity.RepositoryID, identity.PullID
			resolvingAssignment = true
		}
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
			if requiresSignedAssignment && !current.SignedLaunchObservation {
				return nil, unconfirmedAssignedTaskPull(ctx, tx, workflow.Issue, *assigned, current)
			}
			if !production {
				currentRepository = current.Repository
			}
			proved := current.InRepository != nil && *current.InRepository
			if resolvingAssignment {
				if current.Ambiguous || !assigned.MatchesIdentity(current.RepositoryID, current.PullRequestID) ||
					!current.AttributionComplete || current.Issue != workflow.Issue || !proved ||
					current.State != "open" && current.State != "merged" {
					return nil, core.ErrReportStale
				}
				currentHead = current.Head
			} else {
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
					return nil, core.Errorf(apicode.RunReportConflict,
						"the task for pull request #%d cannot launch because Dispatch could not confirm the assigned pull and its current head", assigned.Number)
				}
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
		exactAssignment := mayTakeNewTaskPlace(a, turn) && opening == nil && a.Definition.PullRequest > 0 &&
			input.PullRequest == assigned.Number && input.Revision != ""
		if (exactAssignment || keepFormerName) && strings.EqualFold(requested, assigned.Repository) &&
			!strings.EqualFold(requested, currentRepository) {
			if keepFormerName && input.Revision != currentHead || assigned.RepositoryID <= 0 || assigned.PullID <= 0 {
				return nil, core.ErrReportStale
			}
			if err := requireFormerTaskPullName(ctx, tx, *assigned); err != nil {
				return nil, err
			}
			if keepFormerName {
				placementRepository = requested
			}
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
	if err := lockTaskLaunchPullHead(ctx, tx, pull.Repository, pull.Number); err != nil {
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
		return conflictingReportPull(&pull, "the requested repository name now identifies a different repository or pull request")
	}
	return nil
}

func launchRepositoryMatches(requested, assigned, current, saved string) bool {
	return requested == "" || strings.EqualFold(requested, assigned) ||
		strings.EqualFold(requested, current) || strings.EqualFold(requested, saved)
}

func preparedTaskLaunchPlacement(ctx context.Context, tx pgx.Tx, issue string, attempt *workflowstore.TaskAttempt,
	input report.Binding, pullHead taskPullHeadReader, boundOpening *report.ResultPullRequest, replay bool) (*report.Placement, error) {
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
	subject := report.ResultPullRequest{Repository: placement.Repository, Number: placement.PullRequest}
	current, err := pullHead(subject)
	if err != nil {
		return nil, err
	}
	imported := report.ResultPullRequest{RepositoryID: prepared.RepositoryID, PullID: prepared.PullID}
	if latest == nil {
		switch {
		case current.Identified() && !current.Ambiguous && imported.MatchesIdentity(current.RepositoryID, current.PullRequestID):
			subject.RepositoryID, subject.PullID = current.RepositoryID, current.PullRequestID
		case current.Repository == "":
			subject.RepositoryID, subject.PullID = prepared.RepositoryID, prepared.PullID
			switch {
			case boundOpening != nil:
				subject.RepositoryID, subject.PullID = boundOpening.RepositoryID, boundOpening.PullID
			case subject.RepositoryID == 0 && subject.PullID > 0:
				subject.RepositoryID, err = workflowstore.ReadRepositoryIDByPullID(ctx, tx, subject.Number, subject.PullID)
			case subject.RepositoryID > 0 && subject.PullID == 0:
				var identity workflowstore.ReportPullIdentity
				identity, _, err = workflowstore.ReadReportPullIdentityInRepository(ctx, tx, issue, subject.Repository, subject.Number, subject.RepositoryID, true)
				subject.PullID = identity.PullID
			}
			if errors.Is(err, workflowstore.ErrReportPullObservationsDisagree) {
				return nil, preparedPullRefusal(placement.PullRequest, "Dispatch holds conflicting observations of the pull identity")
			}
			if err != nil {
				return nil, err
			}
		}
		if subject.RepositoryID > 0 && subject.PullID > 0 {
			current, err = pullHead(subject)
			if err != nil {
				return nil, err
			}
			if current.Repository != "" && !strings.EqualFold(current.Repository, subject.Repository) {
				if err := requireFormerTaskPullName(ctx, tx, subject); err != nil {
					return nil, err
				}
			}
		}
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
		case !current.AttributionComplete || current.Issue != issue:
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
	if boundOpening != nil && (current.Repository == "" && latest != nil ||
		current.Repository != "" && !boundOpening.MatchesIdentity(current.RepositoryID, current.PullRequestID)) {
		return nil, preparedPullRefusal(placement.PullRequest, "Dispatch cannot confirm the original pull identity")
	}
	if latest == nil {
		if !current.SignedLaunchObservation {
			return nil, unconfirmedAssignedTaskPull(ctx, tx, issue, subject, current)
		}
		if boundOpening != nil {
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
