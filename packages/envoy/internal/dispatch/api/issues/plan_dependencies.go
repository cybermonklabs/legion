package issues

import (
	"context"

	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type removedTaskWaiter struct {
	needs       []workflowstore.TaskNeed
	noticeIssue string
}

type removedTaskWaits map[string]removedTaskWaiter

func planRemovalWaiters(ctx context.Context, tx pgx.Tx, previous *workflowstore.Plan, candidate []workflowstore.PlanTask) (removedTaskWaits, error) {
	if !previous.TaskForm() {
		return nil, nil
	}
	var removed []string
	for _, old := range previous.Tasks {
		if !slices.ContainsFunc(candidate, func(task workflowstore.PlanTask) bool { return task.TaskKey() == old.TaskKey() }) {
			removed = append(removed, old.TaskKey())
		}
	}
	if len(removed) == 0 {
		return nil, nil
	}
	plans, err := workflowstore.DependentTaskPlans(ctx, tx, previous.Issue)
	if err != nil {
		return nil, err
	}
	waiting := make(removedTaskWaits)
	remember := func(issue string, need workflowstore.TaskNeed) {
		waiter := waiting[issue]
		if need.Issue == previous.Issue && slices.Contains(removed, need.TaskKey) &&
			!slices.ContainsFunc(waiter.needs, func(held workflowstore.TaskNeed) bool { return held.TaskKey == need.TaskKey }) {
			waiter.needs = append(waiter.needs, need)
			waiting[issue] = waiter
		}
	}
	for _, task := range candidate {
		prior := previous.TaskByKey(task.TaskKey())
		if prior == nil || task.Needs == nil {
			continue
		}
		for _, need := range prior.QualifiedNeeds {
			if slices.Contains(*task.Needs, need.Reference) {
				remember(previous.Issue, need)
			}
		}
	}
	for _, plan := range plans {
		issue := plan.Issue
		if issue == previous.Issue {
			continue
		}
		for _, task := range plan.Tasks {
			for _, need := range task.QualifiedNeeds {
				remember(issue, need)
			}
		}
	}
	for issue, waiter := range waiting {
		recipient, err := readPlanRemovalNoticeRecipient(ctx, tx, issue)
		if err != nil {
			return nil, err
		}
		waiter.noticeIssue = recipient.noticeIssue
		waiting[issue] = waiter
	}
	return waiting, nil
}

type planRemovalNoticeRecipient struct {
	noticeIssue    string
	architectIssue string
	waiterVisible  bool
}

func readPlanRemovalNoticeRecipient(ctx context.Context, tx pgx.Tx, issue string) (planRemovalNoticeRecipient, error) {
	recipient := planRemovalNoticeRecipient{noticeIssue: issue, architectIssue: issue}
	holder, err := core.ReadTaskPlanHolder(ctx, tx, issue)
	if err != nil || !holder.Current || holder.TeamIssue == "" || holder.TeamIssue == issue {
		return recipient, err
	}
	recipient.architectIssue = holder.TeamIssue
	project, private, err := core.IssueProject(ctx, tx, issue)
	if err != nil {
		return recipient, err
	}
	teamProject, teamPrivate, err := core.IssueProject(ctx, tx, holder.TeamIssue)
	if err != nil {
		return recipient, err
	}
	if project == "" || teamProject == "" {
		return recipient, core.ErrReportStale
	}
	if project != teamProject && (private || teamPrivate) {
		recipient.noticeIssue = holder.TeamIssue
		recipient.waiterVisible = !private
	}
	return recipient, nil
}

func (s *Server) queueRemovedPlanTaskNotices(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger,
	selected *workflowstore.Plan, waiting removedTaskWaits,
) ([]*model.Event, error) {
	actor := model.Actor{Kind: "system", ID: "task-dependencies"}
	var events []*model.Event
	for issue, waiter := range waiting {
		recipient, err := readPlanRemovalNoticeRecipient(ctx, tx, issue)
		if err != nil {
			return nil, err
		}
		if recipient.noticeIssue != waiter.noticeIssue {
			return nil, core.ErrReportStale
		}
		dependencyProject, dependencyPrivate, err := core.IssueProject(ctx, tx, selected.Issue)
		if err != nil {
			return nil, err
		}
		role := core.LegionRoleTokenOf(recipient.architectIssue, "architect")
		subject := "This issue"
		dependencyVisible := dependencyProject != "" && !dependencyPrivate
		if dependencyPrivate {
			noticeProject, _, err := core.IssueProject(ctx, tx, recipient.noticeIssue)
			if err != nil {
				return nil, err
			}
			dependencyVisible = dependencyProject == noticeProject
		}
		if recipient.noticeIssue != issue {
			subject = "Work held by this team"
			if recipient.waiterVisible {
				subject = "dispatch://" + issue
			}
		}
		for _, need := range waiter.needs {
			if selected.TaskByKey(need.TaskKey) != nil {
				continue
			}
			if issue == selected.Issue && !slices.ContainsFunc(selected.Tasks, func(task workflowstore.PlanTask) bool {
				return slices.ContainsFunc(task.QualifiedNeeds, func(current workflowstore.TaskNeed) bool {
					return current.Issue == need.Issue && current.TaskKey == need.TaskKey
				})
			}) {
				continue
			}
			dependency := "a task it depends on"
			if dependencyVisible {
				dependency = need.Reference
			}
			body := fmt.Sprintf("dispatch://role/%s The selected plan removed %s. %s still waits for that task's result.", role, dependency, subject)
			created, err := s.queuePlanTaskNotice(ctx, tx, ledger, recipient.noticeIssue, actor, body, core.MentionForTarget("role:"+role, "steer"))
			if err != nil {
				return nil, err
			}
			events = append(events, created)
		}
	}
	return events, nil
}

func (s *Server) queuePlanTaskNotice(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger,
	issue string, actor model.Actor, body string, mention model.Mention,
) (*model.Event, error) {
	owner := core.IssueOwner(issue)
	comment := model.Comment{
		ID: core.CommentRowID(), IssueKey: owner.IssueKey, Author: actor, Body: body,
		Mentions: []model.Mention{mention}, Deliveries: []model.CommentDelivery{},
	}
	reads, err := core.ReadNewComment(ctx, tx, comment)
	if err != nil {
		return nil, err
	}
	stored, err := core.QueueCommentRow(ctx, tx, ledger, &comment, graphstore.VisibilityProject, "", reads)
	if err != nil {
		return nil, err
	}
	if err := core.QueueExec(ledger, `
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
		values ($1, $2, $3, null)`, comment.ID, mention.Target, mention.Delivery); err != nil {
		return nil, err
	}
	var attempt model.CommentDelivery
	if err := core.QueueMentionAttempt(ledger, comment.ID, mention, &attempt); err != nil {
		return nil, err
	}
	references, err := s.QueueCommentReferences(ctx, tx, ledger, comment, reads)
	if err != nil {
		return nil, err
	}
	created, err := s.QueueCommentCreated(ctx, tx, ledger, owner, &comment, "", core.CommentThreadTarget{}, "", references,
		core.CommentResolution{Mentions: comment.Mentions, DecidesRoutes: true}, stored, reads)
	if err != nil {
		return nil, err
	}
	var intents []string
	if err := core.QueueMentionIntents(ledger, comment, comment.Mentions, &intents); err != nil {
		return nil, err
	}
	return created, nil
}
