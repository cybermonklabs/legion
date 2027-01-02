package issues

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Server) prepareRunLaunch(write *runReportWrite) error {
	if err := s.prepareTaskLaunchHead(write); err != nil {
		return err
	}
	s.prepareTaskReviewBase(write)
	if s.Deps.GitHub == nil {
		return nil
	}
	write.review.comparisonSupported = s.Deps.ConflictWorker != nil
	request := write.request
	input := core.V2Body[report.Binding](request)
	if input.TeamRun == "" {
		return nil
	}
	team, err := core.RunReportUUID("team_run", input.TeamRun)
	if err != nil {
		return err
	}
	if _, err := core.RunReportUUID("binding_id", input.BindingID); err != nil {
		return err
	}
	number, err := runReportLaunchNumber(request)
	if err != nil {
		return err
	}
	ctx := legionkit.TaskDependencyContext(request.Context(), write.writer.CallerProject)
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	var comparison *report.ReviewComparison
	var reviewPlacement *report.Placement
	var identity *workflowstore.ReviewPullIdentity
	var assigned bool
	err = pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		var role, roleType, project string
		err := tx.QueryRow(ctx, `select coalesce(task->>'role', ''), coalesce(task->>'type', ''), team_project
			from workflow_task_attempts where issue_key = $1 and id = $2 and team_run = $3`, write.Issue, write.Run, team).
			Scan(&role, &roleType, &project)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !report.IsReviewTaskRole(role, roleType) || !write.writer.ProvesProjectDaemon(project) {
			return nil
		}
		if err := core.TaskSourceScope(ctx, tx, write.writer, write.Issue); err != nil {
			return err
		}
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, write.Issue)
		if err != nil {
			return err
		}
		a := workflow.Attempt(write.Run)
		if a == nil || a.TeamRun != team || !workflow.LaunchAllowed(a) {
			return nil
		}
		if latest := a.LatestLaunch(); latest != nil && (!latest.Retired || number <= latest.Number) {
			return nil
		}
		slot := workflow.Slot(a.TaskKey)
		if slot == nil || slot.ReadinessRevision != input.ReadinessRevision {
			return nil
		}
		if err := legionkit.RequireCurrentTaskLaunchTeam(ctx, tx, workflow, a); err != nil {
			return err
		}
		if err := legionkit.RequireTaskLaunchSourceApproval(ctx, tx, workflow, slot, a); err != nil {
			return err
		}
		turn, err := workflow.LaunchTurn(ctx, tx, a, number)
		if err != nil {
			return err
		}
		opening, err := taskLaunchOpeningPull(workflow, a)
		if err != nil {
			return err
		}
		placement, err := taskLaunchPlacement(ctx, tx, workflow, a, input, turn, opening, write.defaultHead,
			func(pull report.ResultPullRequest) (workflowstore.TaskPullHead, error) {
				return workflowstore.ReadTaskPullHeadForPull(ctx, tx, pull)
			})
		if err != nil {
			return err
		}
		task, _ := workflowstore.TaskForLaunch(a, input.RoleType)
		if !workflow.CheckInputRevisionMatches(a, placement, task) {
			return nil
		}
		comparison = workflow.ReviewComparisonSubject(a, placement)
		if comparison != nil {
			reviewPlacement = placement
			assigned = assignedReviewPull(a, opening)
			if assigned {
				if mayTakeNewTaskPlace(a, turn) && placement.RepositoryID > 0 && placement.PullID > 0 {
					identity = &workflowstore.ReviewPullIdentity{Observed: workflowstore.ReportPullIdentity{
						RepositoryID: placement.RepositoryID, PullID: placement.PullID}}
				}
				return nil
			}
			identity, err = workflow.ReviewLaunchPullIdentity(ctx, tx, a, placement, opening)
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	if comparison == nil {
		return nil
	}
	write.review.comparison = comparison
	if identity == nil {
		return nil
	}
	asked := reviewLaunchQuestion{comparison: *comparison, placement: *reviewPlacement, identity: *identity, assigned: assigned}
	write.review, err = core.FirstAnswer(ctx, asked, func() (reviewLaunchProof, error) {
		return s.proveReviewLaunch(ctx, asked, write.review.comparisonSupported), nil
	})
	if assigned {
		write.review.assignedPlacement = reviewPlacement
	}
	write.readGitHub = write.readGitHub || write.review.readGitHub
	return err
}

type reviewLaunchQuestion struct {
	comparison report.ReviewComparison
	placement  report.Placement
	identity   workflowstore.ReviewPullIdentity
	assigned   bool
}

type reviewLaunchProof struct {
	pull                *report.Placement
	assignedPlacement   *report.Placement
	comparison          *report.ReviewComparison
	comparisonPullID    int64
	comparisonSupported bool
	readGitHub          bool
}

// The provider and comparison must leave time for the daemon's confirmation and the binding transaction.
func (s *Server) proveReviewLaunch(ctx context.Context, asked reviewLaunchQuestion, supported bool) reviewLaunchProof {
	comparison, identity := &asked.comparison, asked.identity
	proof := reviewLaunchProof{comparison: comparison, comparisonSupported: supported}
	compare := supported && comparison.Base != ""
	if !compare && (asked.assigned || !identity.CanPost) {
		return proof
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	owner, repo, err := refs.SplitGitHubRepo(comparison.Repository)
	if err != nil {
		return proof
	}
	client := s.Deps.GitHub
	repositoryID := identity.Observed.RepositoryID
	var token string
	if compare {
		proof.readGitHub = true
		fetchToken, contentsID, err := client.RepositoryContentsAccess(ctx, owner, repo)
		if err == nil {
			if repositoryID > 0 && contentsID != repositoryID {
				return proof
			}
			token, repositoryID = fetchToken, contentsID
		}
	}
	if repositoryID <= 0 || (asked.assigned && token == "") {
		return proof
	}
	proof.readGitHub = true
	currentBase, err := client.ReadReviewPullBase(ctx, owner, repo, repositoryID, identity.Observed.PullID,
		comparison.PullRequest, comparison.Head)
	if err != nil {
		return proof
	}
	if !asked.assigned && identity.CanPost {
		proved := asked.placement
		proved.RepositoryID, proved.PullID = identity.Observed.RepositoryID, identity.Observed.PullID
		proof.pull = &proved
	}
	if token == "" || currentBase != comparison.Base {
		return proof
	}
	comparison.RepositoryID = repositoryID
	proof.comparisonPullID = identity.Observed.PullID
	answer, err := s.Deps.ConflictWorker.ReviewComparison(ctx, conflicts.ReviewRequest{
		ReviewSubject: conflicts.ReviewSubject{Repo: comparison.Repository, RepositoryID: repositoryID,
			Base: comparison.Base, Head: comparison.Head, Previous: comparison.Previous},
		FetchToken: token,
	})
	if err != nil {
		proof.comparisonSupported = !errors.Is(err, conflicts.ErrReviewComparisonUnsupported)
		if errors.Is(err, conflicts.ErrUnanswered) {
			store.AttemptFrom(ctx).RecordDurable("the conflict worker may still run the comparison of the review")
		}
		return proof
	}
	if answer.Ambiguous {
		comparison.State = report.ReviewComparisonAmbiguous
	} else if answer.MergeBase != "" {
		comparison.State = report.ReviewComparisonProved
		comparison.MergeBase, comparison.PreviousAncestor = answer.MergeBase, answer.PreviousAncestor
	}
	return proof
}

func assignedReviewPull(attempt *workflowstore.TaskAttempt, opening *report.ResultPullRequest) bool {
	return opening == nil && attempt.PreparedPlacement == nil && attempt.Definition.PullRequest > 0
}

func (write *runReportWrite) confirmReviewPullPlacement(ctx context.Context, workflow *workflowstore.TaskWorkflow,
	attempt *workflowstore.TaskAttempt, turn workflowstore.LaunchTurn, placement *report.Placement, opening *report.ResultPullRequest) (*report.Placement, error) {
	if latest := attempt.LatestLaunch(); latest != nil && turn.Number <= latest.Number {
		return placement, nil
	}
	if !report.IsReviewTaskRole(attempt.Definition.Role, attempt.Definition.Type) {
		return placement, nil
	}
	if _, production := workflow.ProductionSource(attempt); production {
		return placement, nil
	}
	if assignedReviewPull(attempt, opening) && placement.RepositoryID > 0 && placement.PullID > 0 {
		return placement, nil
	}
	next := *placement
	next.RepositoryID, next.PullID = 0, 0
	if proof := write.review.pull; proof != nil {
		identity, err := workflow.ReviewLaunchPullIdentity(ctx, write.tx, attempt, placement, opening)
		if err != nil {
			return nil, err
		}
		if identity == nil || !identity.CanPost {
			return nil, core.ErrReportStale
		}
		next.RepositoryID, next.PullID = identity.Observed.RepositoryID, identity.Observed.PullID
		if *proof != next {
			return nil, core.ErrReportStale
		}
	}
	comparison := write.review.comparison
	repositoryID, pullID := next.RepositoryID, next.PullID
	if repositoryID == 0 && comparison != nil && comparison.State != report.ReviewComparisonUnavailable {
		repositoryID, pullID = comparison.RepositoryID, write.review.comparisonPullID
	}
	if repositoryID > 0 {
		current, err := readLockedTaskPullHead(ctx, write.tx, next.Repository, next.PullRequest)
		if err != nil {
			return nil, err
		}
		if current.Ambiguous || !strings.EqualFold(current.Repository, next.Repository) ||
			current.Issue != "" && current.Issue != workflow.Issue || current.InRepository == nil || !*current.InRepository ||
			current.Head != next.Revision || current.State != "open" && current.State != "merged" ||
			current.RepositoryID > 0 && current.RepositoryID != repositoryID ||
			pullID > 0 && current.PullRequestID != pullID ||
			next.PullID > 0 && current.RepositoryID != repositoryID {
			return nil, core.ErrReportStale
		}
	}
	if opening != nil && !opening.MatchesIdentity(next.RepositoryID, next.PullID) {
		return nil, core.ErrReportStale
	}
	if attempt.PreparedPlacement != nil && turn.First {
		if (placement.RepositoryID != 0 || placement.PullID != 0) && next != *placement {
			return nil, core.ErrReportStale
		}
		return placement, nil
	}
	return &next, nil
}
