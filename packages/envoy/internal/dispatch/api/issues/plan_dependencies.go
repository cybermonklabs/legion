package issues

import (
	"context"

	"fmt"

	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Server) queueRemovedPlanTaskNotices(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, writer model.Actor,
	selected *workflowstore.Plan, waiting issuekit.RemovedTaskWaits,
) ([]*model.Event, error) {
	actor := model.Actor{Kind: "system", ID: "task-dependencies"}.After(writer)
	var events []*model.Event
	for issue, waiter := range waiting {
		recipient, err := issuekit.ReadPlanRemovalNoticeRecipient(ctx, tx, issue)
		if err != nil {
			return nil, err
		}
		if recipient.NoticeIssue != waiter.NoticeIssue {
			return nil, core.ErrReportStale
		}
		dependencyProject, dependencyPrivate, err := core.IssueProject(ctx, tx, selected.Issue)
		if err != nil {
			return nil, err
		}
		role := legionkit.LegionRoleTokenOf(recipient.ArchitectIssue, "architect")
		subject := "This issue"
		dependencyVisible := dependencyProject != "" && !dependencyPrivate
		if dependencyPrivate {
			noticeProject, _, err := core.IssueProject(ctx, tx, recipient.NoticeIssue)
			if err != nil {
				return nil, err
			}
			dependencyVisible = dependencyProject == noticeProject
		}
		if recipient.NoticeIssue != issue {
			subject = "Work held by this team"
			if recipient.WaiterVisible {
				subject = "dispatch://" + issue
			}
		}
		for _, need := range waiter.Needs {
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
			created, err := s.queuePlanTaskNotice(ctx, tx, ledger, recipient.NoticeIssue, actor, body, conversationkit.MentionForTarget("role:"+role, "steer"))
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
		ID: conversationkit.CommentRowID(), IssueKey: owner.IssueKey, Author: actor, Body: body,
		Mentions: []model.Mention{mention}, Deliveries: []model.CommentDelivery{},
	}
	reads, err := conversationkit.ReadNewComment(ctx, tx, comment)
	if err != nil {
		return nil, err
	}
	stored, err := conversationkit.QueueCommentRow(ctx, tx, ledger, &comment, graphstore.VisibilityProject, "", reads)
	if err != nil {
		return nil, err
	}
	if err := core.QueueExec(ledger, `
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
		values ($1, $2, $3, null)`, comment.ID, mention.Target, mention.Delivery); err != nil {
		return nil, err
	}
	var attempt model.CommentDelivery
	if err := conversationkit.QueueMentionAttempt(ledger, comment.ID, mention, core.AttemptDelivery{}, &attempt); err != nil {
		return nil, err
	}
	references, err := conversationkit.Of(s.Server).QueueCommentReferences(ctx, tx, ledger, comment, reads)
	if err != nil {
		return nil, err
	}
	created, err := conversationkit.Of(s.Server).QueueCommentCreated(ctx, tx, ledger, owner, &comment, "", conversationkit.CommentThreadTarget{}, "", references,
		conversationkit.CommentResolution{Mentions: comment.Mentions, DecidesRoutes: true}, stored, reads)
	if err != nil {
		return nil, err
	}
	var intents []string
<<<<<<< HEAD
	bound := conversationkit.ControllerBound(ctx, s.Deps.ControllerHolders, actor, model.IntentPostComment, model.IntentReasonMention,
		comment.ID, 1, conversationkit.MentionTargets(comment.Mentions)...)
	if err := conversationkit.QueueMentionIntents(ledger, comment, comment.Mentions, bound, &intents); err != nil {
=======
	if err := conversationkit.QueueMentionIntents(ledger, comment, comment.Mentions, core.AttemptDelivery{}, &intents); err != nil {
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
		return nil, err
	}
	return created, nil
}
