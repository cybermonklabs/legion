package core

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"slices"
)

const TaskFixFindingIntentPrefix = "task-ci-finding:"

type TaskNoticeMessage struct {
	Session   string `json:"-" dispatch:"private"`
	Body      string `json:"-" dispatch:"private"`
	sourceID  int64
	sourceSeq int64
	DedupeID  string `json:"-" dispatch:"private"`
}

type TaskFixNoticeSource struct {
	Receipt report.Receipt `json:"-" dispatch:"private"`
	Event   model.Event    `json:"-" dispatch:"private"`
}

func TaskFixFindingIntentKey(run, receipt string, fix *workflowstore.TaskAttempt) string {
	return fmt.Sprintf("%s%s:%s:%s:%d", TaskFixFindingIntentPrefix, run, receipt, fix.ID, fix.LatestLaunch().Number)
}

func AppendTaskDependentNotices(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue string, before workflowstore.TaskNoticeBasis, findings ...TaskFixNoticeSource) ([]model.Event, error) {
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	notices := workflow.DependentNotices(before)
	messages := make([]TaskNoticeMessage, 0, len(notices))
	for _, notice := range notices {
		messages = append(messages, TaskNoticeMessage{Session: notice.Session, Body: taskDependentNoticeBody(notice)})
	}
	defects, err := TaskDefectNotices(ctx, tx, issue, workflow, before)
	if err != nil {
		return nil, err
	}
	messages = append(messages, defects...)
	for _, finding := range findings {
		receipt := finding.Receipt
		for _, fix := range workflow.ActiveCIFixTargets(receipt.Run, receipt.ID) {
			body := fmt.Sprintf("A new finding for your CI fix of `%s` (attempt `%s`). Report `%s` at revision `%s`. %s",
				fix.Task, fix.ID, receipt.ID, receipt.Commit, receipt.Summary)
			if receipt.Body != "" {
				body += "\n\n" + receipt.Body
			}
			messages = append(messages, TaskNoticeMessage{
				Session: fix.LatestLaunch().Session, Body: body, sourceID: finding.Event.ID, sourceSeq: int64(finding.Event.Seq),
				DedupeID: TaskFixFindingIntentKey(receipt.Run, receipt.ID, fix),
			})
		}
		failures := workflow.UnresolvedCIFixFailures(receipt.Run, receipt.ID)
		if len(failures) == 0 {
			continue
		}
		architect, err := CurrentTaskArchitect(ctx, tx, issue)
		if err != nil {
			return nil, err
		}
		if architect == "" {
			continue
		}
		for _, failure := range failures {
			body := fmt.Sprintf("The CI fix reported no change. Check `%s` still fails at revision `%s`. Fix report `%s`.",
				failure.Check, failure.Head, receipt.ID)
			if failure.JobName != nil {
				body += " Job: " + *failure.JobName + "."
			}
			if failure.LogURL != nil {
				body += " " + *failure.LogURL
			}
			messages = append(messages, TaskNoticeMessage{
				Session: architect, Body: body, sourceID: finding.Event.ID, sourceSeq: int64(finding.Event.Seq),
			})
		}
	}
	return AppendTaskNotices(ctx, tx, broker, issue, messages)
}

func TaskDefectNotices(ctx context.Context, tx pgx.Tx, issue string, workflow *workflowstore.TaskWorkflow, before workflowstore.TaskNoticeBasis) ([]TaskNoticeMessage, error) {
	defects := workflow.NewDefects(before)
	if len(defects) == 0 {
		return nil, nil
	}
	architect, err := CurrentTaskArchitect(ctx, tx, issue)
	if err != nil || architect == "" {
		return nil, err
	}
	messages := make([]TaskNoticeMessage, 0, len(defects))
	for _, defect := range defects {
		task, merge := defect.Attempt, ""
		if attempt := workflow.Attempt(defect.Attempt); attempt != nil {
			task, merge = attempt.Task, workflow.AttemptDeliveryMerge(attempt)
		}
		body := fmt.Sprintf("Dispatch recorded a defect in delivered task `%s` (attempt `%s`", task, defect.Attempt)
		if merge != "" {
			body += fmt.Sprintf(", merged at `%s`", merge)
		}
		body += fmt.Sprintf(") from report `%s`. Its fix is the next change of this issue: a task whose fixes_defect is `%s`, which starts once every current task is done.",
			defect.Receipt, defect.Receipt)
		messages = append(messages, TaskNoticeMessage{Session: architect, Body: body})
	}
	return messages, nil
}

func AppendTaskNotices(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue string, notices []TaskNoticeMessage) ([]model.Event, error) {
	return AppendTaskNoticeMessages(ctx, tx, broker, &issue, graphstore.LatestEvent, notices)
}

func AppendTaskNoticeMessages(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue *string, cause int64, notices []TaskNoticeMessage) ([]model.Event, error) {
	if len(notices) == 0 {
		return nil, nil
	}
	if issue != nil {
		if err := store.LockOwner(ctx, tx, store.IssueOwner(*issue)); err != nil {
			return nil, err
		}
	}
	createdAt, err := writequeue.ReadNow(ctx, tx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(notices))
	for index := range ids {
		ids[index] = CommentRowID()
	}
	slices.Sort(ids)
	actor := model.Actor{Kind: "system", ID: "dispatch-task-workflow"}
	writer := &Server{Deps: Deps{Events: broker}}
	queue := writequeue.New(tx, writequeue.Hooks{})
	defer queue.Discard()
	planned := make([]struct {
		comment model.Comment
		reads   CommentReads
		stored  CommentStoreWrite
	}, len(notices))
	for index, notice := range notices {
		mode := "aside"
		if notice.sourceID != 0 {
			mode = "btw"
		}
		mention := MentionForTarget("session:"+notice.Session, mode)
		comment := model.Comment{
			ID: ids[index], IssueKey: issue, Author: actor, Body: notice.Body,
			Mentions: []model.Mention{mention}, Deliveries: []model.CommentDelivery{},
		}
		if issue == nil {
			comment.DirectSessionID = &notice.Session
		}
		reads, err := ReadNewComment(ctx, tx, comment)
		if err != nil {
			return nil, err
		}
		reads.CreatedAt = createdAt
		if issue == nil {
			reads.Project, reads.Parties = graphstore.CommentScope("", "", notice.Session, actor)
		}
		stored, err := QueueCommentRow(ctx, tx, queue, &comment, graphstore.VisibilityProject, "", reads)
		if err != nil {
			return nil, err
		}
		stored.Cause = cause
		planned[index].comment, planned[index].reads, planned[index].stored = comment, reads, stored
	}
	emitted := make([]*model.Event, 0, len(notices))
	for index, notice := range notices {
		comment, reads, stored := planned[index].comment, planned[index].reads, planned[index].stored
		mention := comment.Mentions[0]
		if err := QueueExec(queue, `
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
			values ($1, $2, $3, $4)`, comment.ID, mention.Target, mention.Delivery, mention.SessionID); err != nil {
			return nil, err
		}
		attemptOf := AttemptDelivery{QueuesUnknownSession: true, RequestedBy: &actor, CreatedAt: &createdAt}
		var attempt model.CommentDelivery
		if err := QueueMentionAttempt(queue, comment.ID, mention, attemptOf, &attempt); err != nil {
			return nil, err
		}
		indexing, err := refs.PlanItemIndex(reads.Item.Index, refs.ItemComment, comment.ID, comment.Body, text.Origins{}, createdAt, nil, nil)
		if err != nil {
			return nil, err
		}
		if err := queue.Queue(func(batch *store.WriteBatch) error {
			indexing.Queue(batch)
			return nil
		}); err != nil {
			return nil, err
		}
		event, err := writer.QueueCommentCreated(ctx, tx, queue, CommentOwner(comment), &comment, "", CommentThreadTarget{}, "",
			model.ReferenceChanges{}, CommentResolution{Mentions: comment.Mentions}, stored, reads)
		if err != nil {
			return nil, err
		}
		emitted = append(emitted, event)
		if notice.sourceID == 0 {
			if err := queue.Queue(func(batch *store.WriteBatch) error {
				var intents []string
				queueLatestEventDeliveryIntent(batch, taskNoticeIntent(comment, notice), &intents)
				return nil
			}); err != nil {
				return nil, err
			}
		}
	}
	if err := queue.Send(ctx); err != nil {
		return nil, err
	}
	for index, notice := range notices {
		if notice.sourceID == 0 {
			continue
		}
		comment := planned[index].comment
		if _, _, err := InsertDeliveryIntentTx(ctx, tx, taskNoticeIntent(comment, notice), &notice.sourceID, notice.sourceSeq, createdAt); err != nil {
			return nil, err
		}
	}
	return AppendedEvents(emitted...), nil
}

func taskNoticeIntent(comment model.Comment, notice TaskNoticeMessage) DeliveryIntentInsert {
	mode := "aside"
	if notice.sourceID != 0 {
		mode = "btw"
	}
	target := "session:" + notice.Session
	key := notice.DedupeID
	if key == "" {
		key = model.CommentMentionIdempotencyKey(comment.ID, target, mode, 1)
	}
	return DeliveryIntentInsert{
		PostKind: model.IntentPostComment, PostID: comment.ID, Target: target, Attempt: 1,
		EventOwner: CommentEventOwnerKey(comment), Addressee: notice.Session,
		Reason: model.IntentReasonMention, Delivery: mode, DedupeID: key,
	}
}

func taskDependentNoticeBody(notice workflowstore.TaskDependentNotice) string {
	input := fmt.Sprintf("Input task `%s` (attempt `%s`) %s", notice.InputTask, notice.InputAttempt, notice.Change)
	if notice.Revision != "" {
		input += fmt.Sprintf(" at revision `%s`", notice.Revision)
	}
	if notice.Check != "" {
		input += fmt.Sprintf(" on check `%s`", notice.Check)
	}
	input += fmt.Sprintf(". Report `%s`.", notice.Receipt)
	if notice.Fix != "" {
		input += fmt.Sprintf(" Its CI fix, attempt `%s`, is active: Dispatch sends the findings of your report to it, and only its agent pushes to the input's branch until it reports.", notice.Fix)
	}
	return fmt.Sprintf("%s Your task `%s` (attempt `%s`) continues with its original inputs.",
		input, notice.DependentTask, notice.DependentAttempt)
}
