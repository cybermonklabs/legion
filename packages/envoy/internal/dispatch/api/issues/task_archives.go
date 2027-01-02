package issues

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type verifiedTaskArchive struct {
	workflowstore.TaskArchive
	repositoryID int64
	boundHeads   map[taskArchivePull]archivedPullHead
}

func (archive verifiedTaskArchive) matchesRepository(name string, id int64) bool {
	if id > 0 {
		return archive.repositoryID == id
	}
	return strings.EqualFold(archive.Repository, name)
}

type taskArchivePull struct {
	repository       string
	number           int
	repositoryID, id int64
}

type archivedPullHead struct {
	recorded, current string
	missing           string
}

func removedPlanTasks(previous *workflowstore.Plan, tasks []workflowstore.PlanTask) map[string]workflowstore.PlanTask {
	if !previous.TaskForm() {
		return nil
	}
	kept := make(map[string]bool, len(tasks))
	for _, task := range tasks {
		kept[task.TaskKey()] = true
	}
	removed := make(map[string]workflowstore.PlanTask)
	for _, task := range previous.Tasks {
		if !kept[task.TaskKey()] {
			removed[task.TaskKey()] = task
		}
	}
	return removed
}

func readRemovedTaskPulls(ctx context.Context, q core.Queryer, issue string, previous *workflowstore.Plan, tasks []workflowstore.PlanTask) (map[taskArchivePull]bool, error) {
	pulls := make(map[taskArchivePull]bool)
	for _, task := range removedPlanTasks(previous, tasks) {
		bound, err := readTaskArchivePulls(ctx, q, issue, task)
		if err != nil {
			return nil, err
		}
		for _, pull := range bound {
			pulls[pull] = true
		}
	}
	return pulls, nil
}

func readTaskArchivePulls(ctx context.Context, q core.Queryer, issue string, task workflowstore.PlanTask) ([]taskArchivePull, error) {
	rows, err := q.Query(ctx, `
		select repo, number, coalesce(original_repository_id, 0), coalesce(original_pull_request_id, 0)
		from workflow_task_pull_requests where issue_key = $1 and task_key = $2 order by repo, number`,
		issue, task.TaskKey())
	if err != nil {
		return nil, err
	}
	pulls, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (taskArchivePull, error) {
		var pull taskArchivePull
		err := row.Scan(&pull.repository, &pull.number, &pull.repositoryID, &pull.id)
		return pull, err
	})
	if err != nil || len(pulls) == 0 || task.ProducesWork() {
		return pulls, err
	}

	// Plan edits may change the role without releasing a pull the same slot owned as a producer.
	history, err := workflowstore.IssuesPlans(ctx, q, []string{issue})
	if err != nil {
		return nil, err
	}
	versions := history[issue].Versions
	pulls = slices.DeleteFunc(pulls, func(pull taskArchivePull) bool {
		return !slices.ContainsFunc(versions, func(version workflowstore.MadePlan) bool {
			prior := version.Plan.TaskByKey(task.TaskKey())
			return prior != nil && prior.ProducesWork() && prior.PullRequest == pull.number &&
				strings.EqualFold(prior.Repository, pull.repository)
		})
	})
	return pulls, nil
}

func (s *Server) verifyTaskArchives(ctx context.Context, issue string, selected *workflowstore.Plan, submitted []workflowstore.TaskArchive) (map[string]verifiedTaskArchive, error) {
	verified := make(map[string]verifiedTaskArchive, len(submitted))
	for _, archive := range submitted {
		_, duplicate := verified[archive.Task]
		owner, repo, validRepo := strings.Cut(archive.Repository, "/")
		if duplicate || archive.Task == "" || archive.Tag == "" || strings.HasPrefix(archive.Tag, "refs/") ||
			!validRepo || owner == "" || repo == "" || strings.Contains(repo, "/") || !commitid.Valid(archive.Commit) {
			return nil, core.Errorf(apicode.PlanInput, "task %s needs one archive with an exact repository, tag and revision", archive.Task)
		}
		client := s.Deps.GitHub
		token, repositoryID, err := client.RepositoryContentsAccess(ctx, owner, repo)
		if err != nil {
			return nil, core.Errorf(apicode.PlanInput, "cannot read the remote archive for task %s", archive.Task)
		}
		root := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
		ref := "refs/tags/" + archive.Tag
		body, status, _, err := client.Read(ctx, token, root+"/git/ref/tags/"+url.PathEscape(archive.Tag))
		var named struct {
			Ref    string `json:"ref"`
			Object struct {
				SHA  string `json:"sha"`
				Type string `json:"type"`
			} `json:"object"`
		}
		if err != nil || status != http.StatusOK || json.Unmarshal(body, &named) != nil || named.Ref != ref || !commitid.Valid(named.Object.SHA) {
			return nil, core.Errorf(apicode.PlanInput, "the remote tag %s for task %s could not be verified", archive.Tag, archive.Task)
		}
		tip := named.Object.SHA
		if named.Object.Type != "commit" {
			tip, err = client.Ref(ctx, token, owner, repo, ref)
			if err != nil {
				return nil, core.Errorf(apicode.PlanInput, "the remote tag %s for task %s has no confirmed commit", archive.Tag, archive.Task)
			}
		}
		reaches := func(revision string) bool {
			if revision == tip {
				return true
			}
			body, status, _, err := client.Read(ctx, token, root+"/compare/"+revision+"..."+tip+"?per_page=1")
			var comparison struct {
				MergeBase struct {
					SHA string `json:"sha"`
				} `json:"merge_base_commit"`
			}
			return err == nil && status == http.StatusOK && json.Unmarshal(body, &comparison) == nil && comparison.MergeBase.SHA == revision
		}
		if !reaches(archive.Commit) {
			return nil, core.Errorf(apicode.PlanInput, "the remote tag %s does not reach task %s's retained revision %s", archive.Tag, archive.Task, archive.Commit)
		}
		verifiedArchive := verifiedTaskArchive{TaskArchive: archive, repositoryID: repositoryID}
		if task := selected.TaskByKey(archive.Task); task != nil {
			pulls, err := readTaskArchivePulls(ctx, s.Deps.Store.Pool, issue, *task)
			if err != nil {
				return nil, err
			}
			for _, pull := range pulls {
				if !verifiedArchive.matchesRepository(pull.repository, pull.repositoryID) {
					continue
				}
				head, err := pull.readHead(ctx, s.Deps.Store.Pool)
				if err != nil {
					return nil, err
				}
				if !pull.canVerifyArchiveHead(head, issue) {
					continue
				}
				repository := head.Repository
				if repository == "" {
					repository = pull.repository
				}
				current, err := s.Deps.Attributor.ReadBoundPullHead(ctx, client, repository, pull.number, pull.repositoryID, pull.id)
				if err != nil {
					return nil, unverifiedArchivePull(task.ID, pull, head.Head)
				}
				if verifiedArchive.boundHeads == nil {
					verifiedArchive.boundHeads = make(map[taskArchivePull]archivedPullHead, len(pulls))
				}
				proof := archivedPullHead{recorded: head.Head, current: current}
				switch {
				case head.Head != "" && head.Head != archive.Commit && !reaches(head.Head):
					proof.missing = head.Head
				case current != head.Head && current != archive.Commit && !reaches(current):
					proof.missing = current
				}
				verifiedArchive.boundHeads[pull] = proof
			}
		}
		verified[archive.Task] = verifiedArchive
	}
	return verified, nil
}

func guardRemovedTasks(ctx context.Context, tx pgx.Tx, issue string, previous, selected *workflowstore.Plan,
	reasons map[string]string, verified map[string]verifiedTaskArchive, locked map[taskArchivePull]bool,
) error {
	if !previous.TaskForm() {
		if len(verified) != 0 {
			return core.Errorf(apicode.PlanInput, "task archives require an existing plan of tasks")
		}
		return nil
	}
	removed := removedPlanTasks(previous, selected.Tasks)
	for key := range verified {
		if _, dropping := removed[key]; !dropping {
			return core.Errorf(apicode.PlanInput, "archive for %s does not name a task this plan removes", key)
		}
	}
	if len(removed) == 0 {
		return nil
	}
	return guardTaskArchives(ctx, tx, issue, removed, reasons, verified, locked)
}

func guardTaskArchives(ctx context.Context, tx pgx.Tx, issue string, removed map[string]workflowstore.PlanTask,
	reasons map[string]string, verified map[string]verifiedTaskArchive, locked map[taskArchivePull]bool,
) error {
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, slot := range workflow.Tasks {
		task, dropping := removed[slot.Key]
		if !dropping || slot.Cancelled {
			continue
		}
		id := task.ID
		if reasons[id] == "" {
			attempt := workflow.Attempt(slot.Attempt)
			if attempt != nil && attempt.Current && attempt.Report == nil &&
				(task.FixesDefect != "" || attempt.Definition.FixesDefect != "") {
				if launch := attempt.LatestLaunch(); launch != nil && !launch.Retired && launch.EndedAt == nil && launch.ScopeEndedAt == nil {
					return core.Errorf(apicode.PlanInput, "running defect repair task %s needs an explicit cancellation reason to remove it", id)
				}
			}
		}
		reported := reportedTaskWork(workflow, slot.Key)
		archive, ok := verified[slot.Key]
		keepsReport := reported != nil && !reported.Delivered
		if keepsReport {
			if reasons[id] == "" {
				return core.Errorf(apicode.PlanInput, "task %s still holds unmerged work at %s and needs an explicit disposition: transfer it or cancel it with its verified remote archive", id, reported.Report.Commit)
			}
			placement := taskArchiveReportPlacement(reported)
			if !ok || placement == nil || !archive.matchesRepository(placement.Repository, placement.RepositoryID) || archive.Commit != reported.Report.Commit {
				return core.Errorf(apicode.PlanInput, "task %s still holds unmerged work at %s and needs its verified remote archive", id, reported.Report.Commit)
			}
		}
		var boundHead string
		keepsBoundHead := false
		pulls, err := readTaskArchivePulls(ctx, tx, issue, task)
		if err != nil {
			return err
		}
		for _, pull := range pulls {
			if !locked[pull] {
				return core.ErrReportStale
			}
			head, err := verifyBoundTaskPullArchive(ctx, tx, issue, id, pull, archive, reasons[id])
			if err != nil {
				return err
			}
			if head != "" {
				boundHead = head
				keepsBoundHead = keepsBoundHead || archive.Commit == head
			}
		}
		if boundHead != "" && !keepsReport && !keepsBoundHead {
			return core.Errorf(apicode.PlanInput, "task %s's archive must name an exact bound revision, including its unmerged work at %s", id, boundHead)
		}
		if !ok {
			continue
		}
		// A prior report does not account for work a newer attempt has pushed.
		var launch *workflowstore.AttemptLaunch
		if producer := workflow.Attempt(slot.Attempt); producer != nil && producer.TaskKey == slot.Key &&
			workflowstore.PlanTask(producer.Definition).ProducesWork() && producer.Report == nil {
			launch = producer.LatestLaunch()
		}
		switch {
		case launch != nil && launch.Session != "" && launch.Placement != nil:
			if reasons[id] == "" {
				return core.Errorf(apicode.PlanInput, "task %s needs a cancellation disposition to record its verified remote archive", id)
			}
			if !archive.matchesRepository(launch.Placement.Repository, launch.Placement.RepositoryID) {
				return core.Errorf(apicode.PlanInput, "task %s's archive does not match the confirmed launch repository", id)
			}
		case reported == nil && boundHead == "":
			return core.Errorf(apicode.PlanInput, "task %s has no confirmed producing launch for its archive", id)
		case reported != nil && reported.Delivered && boundHead == "":
			continue
		}
		if _, err := tx.Exec(ctx, `update workflow_task_slots set archive = $3 where issue_key = $1 and task_key = $2`, issue, slot.Key, archive.TaskArchive); err != nil {
			return err
		}
	}
	return nil
}

func reportedTaskWork(workflow *workflowstore.TaskWorkflow, task string) *workflowstore.TaskAttempt {
	for i := len(workflow.Attempts) - 1; i >= 0; i-- {
		attempt := &workflow.Attempts[i]
		if attempt.TaskKey == task && workflowstore.PlanTask(attempt.Definition).ProducesWork() &&
			attempt.Report != nil && attempt.Report.Commit != "" {
			return attempt
		}
	}
	return nil
}

func archivePullHeadKnown(head workflowstore.TaskPullHead, issue string) bool {
	return head.Identified() && !head.Ambiguous && head.Issue == issue && head.InRepository != nil && *head.InRepository &&
		commitid.Valid(head.Head) && !commitid.Zero(head.Head)
}

func (pull taskArchivePull) canVerifyArchiveHead(head workflowstore.TaskPullHead, issue string) bool {
	if archivePullHeadKnown(head, issue) {
		return true
	}
	return pull.repositoryID > 0 && pull.id > 0 && !head.Ambiguous &&
		(head.Repository == "" || !head.Identified() && head.Issue == issue && commitid.Valid(head.Head) && !commitid.Zero(head.Head))
}

func (pull taskArchivePull) readHead(ctx context.Context, q store.Queryer) (workflowstore.TaskPullHead, error) {
	head, err := workflowstore.ReadTaskPullHeadByID(ctx, q, pull.repository, pull.number, pull.repositoryID, pull.id)
	if err != nil || head.Repository != "" || pull.repositoryID <= 0 || pull.id <= 0 {
		return head, err
	}
	// An older observation can hold a newer revision at the original name without its IDs.
	// It can require more archive history, while only the provider can identify the pull.
	named, err := workflowstore.ReadTaskPullHead(ctx, q, pull.repository, pull.number)
	if err != nil || !named.Identified() {
		return named, err
	}
	return head, nil
}

func taskArchiveReportPlacement(reported *workflowstore.TaskAttempt) *report.Placement {
	if reported == nil {
		return nil
	}
	for _, launch := range reported.Launches {
		if uint64(launch.Number) == reported.Report.Launch {
			return launch.Placement
		}
	}
	return nil
}

func unverifiedArchivePull(task string, bound taskArchivePull, head string) error {
	if head != "" {
		return core.Errorf(apicode.PlanInput, "task %s needs the head %s of its bound pull request %s#%d verified before cancellation",
			task, head, bound.repository, bound.number)
	}
	return core.Errorf(apicode.PlanInput, "task %s needs a verified head of its bound pull request %s#%d before cancellation",
		task, bound.repository, bound.number)
}

func verifyBoundTaskPullArchive(ctx context.Context, tx pgx.Tx, issue, task string, bound taskArchivePull,
	archive verifiedTaskArchive, reason string,
) (string, error) {
	head, err := bound.readHead(ctx, tx)
	if err != nil {
		return "", err
	}
	if !bound.canVerifyArchiveHead(head, issue) {
		var known string
		if head.Issue == issue {
			known = head.Head
		}
		return "", unverifiedArchivePull(task, bound, known)
	}
	if head.State == "merged" && archivePullHeadKnown(head, issue) {
		delivered, err := boundPullDelivered(ctx, tx, issue, bound.number, head)
		if err != nil || delivered {
			return "", err
		}
	}
	proof, read := archive.boundHeads[bound]
	revision := head.Head
	if revision == "" {
		revision = proof.current
	}
	if !read && revision == "" {
		return "", unverifiedArchivePull(task, bound, "")
	}
	if reason == "" {
		return "", core.Errorf(apicode.PlanInput, "task %s still holds unmerged work at %s and needs an explicit disposition: transfer it or cancel it with its verified remote archive", task, revision)
	}
	if !archive.matchesRepository(bound.repository, bound.repositoryID) || !read ||
		head.Head != proof.recorded && head.Head != proof.current {
		return "", core.Errorf(apicode.PlanInput, "task %s still holds unmerged work at %s and needs its verified remote archive", task, revision)
	}
	if proof.missing != "" {
		return "", core.Errorf(apicode.PlanInput, "task %s still holds unmerged work at %s and needs its verified remote archive", task, proof.missing)
	}
	return proof.current, nil
}

func boundPullDelivered(ctx context.Context, q store.Queryer, issue string, number int, head workflowstore.TaskPullHead) (bool, error) {
	var delivered bool
	err := q.QueryRow(ctx, `
		select exists (
			select from pull_request_heads h
			`+store.PullRequestDefaultBranchJoins+`
			where h.issue_key = $1 and h.repo = $2 and h.number = $3 and h.head_sha = $4
			  and h.pull_repository_id = $5 and h.pull_request_id = $6
			  and coalesce(`+store.RepositoryDefaultBranch+` = h.base_ref, false)
			  and h.state = 'merged' and h.merge_commit_sha <> '' and not `+store.PullRequestMergedThroughByIdentity+`
			) or exists (
			select from pull_request_heads h
			`+store.AttributedPullRequestMergeTargetJoinByIdentity+`
			where h.issue_key = $1 and h.repo = $2 and h.number = $3 and h.head_sha = $4
			  and h.pull_repository_id = $5 and h.pull_request_id = $6
			  and landed.issue_key <> h.issue_key
			  and (select event.payload @> jsonb_build_object('head', landed.head_sha, 'merge', landed.merge_commit_sha,
			           'base', landed.base_ref, 'protected', true)
			       from events event where event.issue_key = landed.issue_key and event.type = 'pull_request.finalized'
			         and lower(event.payload->>'repository') = lower(landed.repo)
			         and event.payload @> jsonb_build_object('number', landed.number, 'state', 'merged')
			       order by event.seq desc limit 1))`,
		issue, head.Repository, number, head.Head, head.RepositoryID, head.PullRequestID).Scan(&delivered)
	return delivered, err
}
