package core

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"slices"
	"strings"
	"time"
)

const TaskFixFindingIntentPrefix = "task-ci-finding:"

const taskLaunchNoticeAuthor = "dispatch-task-launch-notice"
const TaskLaunchNoticeReplayExpired = "the earlier send may already have reached the worker and the listener's duplicate window has ended"

func IsTaskLaunchNotice(message model.Message) bool {
	return message.Author.Kind == "system" && message.Author.ID == taskLaunchNoticeAuthor
}

func TaskLaunchNoticeReplayDeadline(ctx context.Context, tx pgx.Tx, id, target string, attempt int) (time.Time, error) {
	var first *time.Time
	err := tx.QueryRow(ctx, `select min(first_tried_at) from delivery_intents
		where post_kind = 'message' and post_id = $1 and target = $2 and attempt < $3`,
		id, target, attempt).Scan(&first)
	if err != nil || first == nil {
		return time.Time{}, err
	}
	return first.Add(model.IntentSendWindow), nil
}

type TaskNoticeMessage struct {
	Session   string `json:"-" dispatch:"private"`
	Body      string `json:"-" dispatch:"private"`
	sourceID  int64
	sourceSeq int64
	DedupeID  string `json:"-" dispatch:"private"`
	launch    *launchNoticeWrite
}

type launchNoticeWrite struct {
	id        string
	requester model.Actor
	intents   []string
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

func AppendTaskLaunchNotice(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue string, notice TaskNoticeMessage,
	id string, requester model.Actor, noticeKey string) ([]model.Event, []string, error) {
	write := launchNoticeWrite{id: id, requester: requester}
	notice.launch, notice.DedupeID = &write, noticeKey
	events, err := AppendTaskNotices(ctx, tx, broker, issue, []TaskNoticeMessage{notice})
	return events, write.intents, err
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
	workflowActor := model.Actor{Kind: "system", ID: "dispatch-task-workflow"}
	var createdAt time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&createdAt); err != nil {
		return nil, err
	}
	messages := make([]model.Message, len(notices))
	nodes := make([]graphstore.Uncaused, len(notices))
	for i, notice := range notices {
		target := "session:" + notice.Session
		id, actor := uuid.NewString(), workflowActor
		if notice.launch != nil {
			id, actor.ID = notice.launch.id, taskLaunchNoticeAuthor
		}
		message := model.Message{
			ID: id, IssueKey: issue, Author: actor, Target: &target,
			Body: notice.Body, CreatedAt: createdAt,
		}
		node, err := PlanMessageNode(ctx, tx, message.ID, message.IssueKey, nil, actor, message.Target, createdAt)
		if err != nil {
			return nil, err
		}
		messages[i], nodes[i] = message, node
	}
	nodeOrder := slices.Clone(nodes)
	slices.SortFunc(nodeOrder, func(a, b graphstore.Uncaused) int {
		return strings.Compare(a.Nodes[0].ID, b.Nodes[0].ID)
	})
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for _, node := range nodeOrder {
			graphstore.QueueNodes(batch, node)
		}
		return nil
	}); err != nil {
		return nil, err
	}

	emitted := make([]model.Event, 0, len(notices))
	for i, notice := range notices {
		message := messages[i]
		target := *message.Target
		author, err := json.Marshal(message.Author)
		if err != nil {
			return nil, err
		}
		index, err := refs.PlanNewItemIndex(refs.ItemMessage, message.Body, text.Origins{}, nil)
		if err != nil {
			return nil, err
		}
		delivery, session := "aside", ""
		if notice.sourceID != 0 {
			delivery, session = "btw", notice.Session
		}
		exact := notice.launch != nil
		requester := author
		var intents []string
		intentIDs := &intents
		if exact {
			session = notice.Session
			requester, err = json.Marshal(notice.launch.requester)
			if err != nil {
				return nil, err
			}
			intentIDs = &notice.launch.intents
		}
		intent := DeliveryIntentInsert{
			PostKind: model.IntentPostMessage, PostID: message.ID, Target: target, Attempt: 1,
			EventOwner: MessageEventOwnerKey(message, target), Addressee: notice.Session,
			Reason: model.IntentReasonDirect, Delivery: delivery, DedupeID: model.MessageIdempotencyKey(message.ID, delivery),
			ConnectedOnly: exact,
		}
		if notice.DedupeID != "" {
			intent.DedupeID = notice.DedupeID
		}
		if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
			batch.Queue("insert task notice message", `
				insert into messages (id, issue_key, author, body, target, created_at)
				values ($1, $2, $3, $4, $5, $6)`, message.ID, issue, author, message.Body, target, createdAt)
			index.For(message.ID, createdAt).Queue(batch)
			payload := (MessageReplyThread{}).Payload(message, model.ReferenceChanges{})
			if err := broker.QueueAppend(batch, MessageEvent(message, model.MessageCreated, message.Author, payload), func(event model.Event) {
				emitted = append(emitted, event)
			}); err != nil {
				return err
			}
			if issue != nil {
				refs.QueueStamp(batch, "message", message.ID)
			}
			graphstore.QueueCaused(batch, nodes[i], cause)
			batch.Queue("claim task notice delivery", `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, requested_by, connected_only)
				values ($1, 1, $2, $3, 'pending', now(), $4, $5)`, message.ID, delivery, session, requester, model.ConnectedOnlyColumn(exact))
			if notice.sourceID == 0 {
				QueueLatestEventDeliveryIntent(batch, intent, intentIDs)
			}
			return nil
		}); err != nil {
			return nil, err
		}
		if notice.sourceID != 0 {
			if _, _, err := InsertDeliveryIntentTx(ctx, tx, intent, &notice.sourceID, notice.sourceSeq, createdAt); err != nil {
				return nil, err
			}
		}
	}
	return emitted, nil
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
