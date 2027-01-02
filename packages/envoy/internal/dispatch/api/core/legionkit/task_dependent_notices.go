package legionkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const TaskFixFindingIntentPrefix = "task-ci-finding:"

type TaskNoticeMessage struct {
	Session   string `json:"-" dispatch:"private"`
	Body      string `json:"-" dispatch:"private"`
	sourceID  int64
	sourceSeq int64
	DedupeID  string `json:"-" dispatch:"private"`
	launch    *launchNoticeWrite
}

type TaskFixNoticeSource struct {
	Receipt report.Receipt `json:"-" dispatch:"private"`
	Event   model.Event    `json:"-" dispatch:"private"`
}

func TaskFixFindingIntentKey(run, receipt string, fix *workflowstore.TaskAttempt) string {
	return fmt.Sprintf("%s%s:%s:%s:%d", TaskFixFindingIntentPrefix, run, receipt, fix.ID, fix.LatestLaunch().Number)
}

// TaskWorkflowActor is the author of a task's notices. One of a write that somebody made is TaskWorkflowActor.After of its author.
var TaskWorkflowActor = model.Actor{Kind: "system", ID: "dispatch-task-workflow"}

func AppendTaskDependentNotices(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue string, actor model.Actor, before workflowstore.TaskNoticeBasis, findings ...TaskFixNoticeSource) ([]model.Event, error) {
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
	untraced, err := TaskUntracedTestNotices(ctx, tx, issue, workflow)
	if err != nil {
		return nil, err
	}
	messages = append(messages, untraced...)
	if len(findings) == 0 {
		for _, receipt := range workflow.NewCIFixFindings(before) {
			finding := TaskFixNoticeSource{Receipt: receipt}
			err := tx.QueryRow(ctx, `select id, seq from events
				where issue_key = $1 and type = $2 and payload @> jsonb_build_object('run', $3::text, 'receipt', $4::text)
				order by seq limit 1`, issue, report.Event, receipt.Run, receipt.ID).Scan(&finding.Event.ID, &finding.Event.Seq)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
			findings = append(findings, finding)
		}
	}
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
		architect, err := core.CurrentTaskArchitect(ctx, tx, issue)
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
	return AppendTaskNotices(ctx, tx, broker, issue, actor, messages)
}

func TaskDefectNotices(ctx context.Context, tx pgx.Tx, issue string, workflow *workflowstore.TaskWorkflow, before workflowstore.TaskNoticeBasis) ([]TaskNoticeMessage, error) {
	defects := workflow.NewDefects(before)
	if len(defects) == 0 {
		return nil, nil
	}
	architect, err := core.CurrentTaskArchitect(ctx, tx, issue)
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

// TaskUntracedTestNotices tells the issue's architect once per report about each current tester
// report whose failure returns no task (workflowstore.UntracedTestFailures): its checks failed
// where no attested input owns the failure, and it names no failed task.
func TaskUntracedTestNotices(ctx context.Context, tx pgx.Tx, issue string, workflow *workflowstore.TaskWorkflow) ([]TaskNoticeMessage, error) {
	failures := workflow.UntracedTestFailures()
	if len(failures) == 0 {
		return nil, nil
	}
	keys := make([]string, len(failures))
	for i, failure := range failures {
		keys[i] = core.TaskTesterUntracedPrefix + failure.Attempt.Report.ID
	}
	var sent []string
	if err := tx.QueryRow(ctx, `select coalesce(array_agg(distinct dedupe_id), '{}') from delivery_intents where dedupe_id = any($1)`, keys).Scan(&sent); err != nil {
		return nil, err
	}
	if len(sent) == len(keys) {
		return nil, nil
	}
	architect, err := core.CurrentTaskArchitect(ctx, tx, issue)
	if err != nil || architect == "" {
		return nil, err
	}
	messages := make([]TaskNoticeMessage, 0, len(failures))
	for i, failure := range failures {
		if slices.Contains(sent, keys[i]) {
			continue
		}
		a := failure.Attempt
		body := fmt.Sprintf("Tester report `%s` for task `%s` (attempt `%s`) failed at revision `%s`, and no attested task's pull request holds the failure.",
			a.Report.ID, a.Task, a.ID, failure.Head)
		if len(failure.Checks) > 0 {
			body += fmt.Sprintf(" Checks that did not pass: `%s`.", strings.Join(failure.Checks, "`, `"))
		}
		body += " The report names no failed task, so no task returns. The task stays in testing until its checks change or a new report names the tasks it failed."
		messages = append(messages, TaskNoticeMessage{Session: architect, Body: body, DedupeID: keys[i]})
	}
	return messages, nil
}

func AppendTaskNotices(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue string, actor model.Actor, notices []TaskNoticeMessage) ([]model.Event, error) {
	return AppendTaskNoticeMessages(ctx, tx, broker, &issue, actor, graphstore.LatestEvent, notices)
}

func AppendTaskNoticeMessages(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue *string, actor model.Actor, cause int64, notices []TaskNoticeMessage) ([]model.Event, error) {
	if len(notices) == 0 {
		return nil, nil
	}
	if issue != nil {
		if err := store.LockOwner(ctx, tx, store.IssueOwner(*issue)); err != nil {
			return nil, err
		}
	}
	author, err := json.Marshal(actor)
	if err != nil {
		return nil, err
	}
	var createdAt time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&createdAt); err != nil {
		return nil, err
	}
	messages := make([]model.Message, len(notices))
	nodes := make([]graphstore.Uncaused, len(notices))
	for i, notice := range notices {
		target := "session:" + notice.Session
		id := ""
		if notice.launch != nil {
			id = notice.launch.id
		} else {
			id = uuid.NewString()
		}
		message := model.Message{
			ID: id, IssueKey: issue, Author: actor, Target: &target,
			Body: notice.Body, CreatedAt: createdAt,
		}
		node, err := conversationkit.PlanMessageNode(ctx, tx, message.ID, message.IssueKey, nil, actor, message.Target, createdAt)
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
		index, err := refs.PlanNewItemIndex(refs.ItemMessage, message.Body, text.Origins{}, nil)
		if err != nil {
			return nil, err
		}
		delivery, session := "aside", ""
		if notice.sourceID != 0 {
			delivery, session = "btw", notice.Session
		}
		requester := author
		var intents []string
		saved := &intents
		if notice.launch != nil {
			session = notice.Session
			requester, err = json.Marshal(notice.launch.requester)
			if err != nil {
				return nil, err
			}
			saved = &notice.launch.intents
		}
		intent := conversationkit.DeliveryIntentInsert{
			PostKind: model.IntentPostMessage, PostID: message.ID, Target: target, Attempt: 1,
			EventOwner: conversationkit.MessageEventOwnerKey(message, target), Addressee: notice.Session,
			Reason: model.IntentReasonDirect, Delivery: delivery, DedupeID: model.MessageIdempotencyKey(message.ID, delivery),
		}
		if notice.DedupeID != "" {
			intent.DedupeID = notice.DedupeID
		}
		if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
			batch.Queue("insert task notice message", `
				insert into messages (id, issue_key, author, body, target, created_at)
				values ($1, $2, $3, $4, $5, $6)`, message.ID, issue, author, message.Body, target, createdAt)
			index.For(message.ID, createdAt).Queue(batch)
			payload := (conversationkit.MessageReplyThread{}).Payload(message, model.ReferenceChanges{})
			if err := broker.QueueAppend(batch, conversationkit.MessageEvent(message, model.MessageCreated, actor, payload), func(event model.Event) {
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
				values ($1, 1, $2, $3, 'pending', now(), $4, $5)`,
				message.ID, delivery, session, requester, model.ConnectedOnlyColumn(intent.ConnectedOnly))
			if notice.sourceID == 0 {
				conversationkit.QueueLatestEventDeliveryIntent(batch, intent, saved)
			}
			return nil
		}); err != nil {
			return nil, err
		}
		if notice.sourceID != 0 {
			if _, _, err := conversationkit.InsertDeliveryIntentTx(ctx, tx, intent, &notice.sourceID, notice.sourceSeq, createdAt); err != nil {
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
