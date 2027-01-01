package core

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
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

// taskTesterUntracedPrefix begins the dedupe id of the one message that tells the architect a
// tester report's failure returns no task. The delivery intent under that id is also the record
// that the message was sent.
const taskTesterUntracedPrefix = "task-tester-untraced:"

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
	untraced, err := TaskUntracedTestNotices(ctx, tx, issue, workflow)
	if err != nil {
		return nil, err
	}
	messages = append(messages, untraced...)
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
		keys[i] = taskTesterUntracedPrefix + failure.Attempt.Report.ID
	}
	var sent []string
	if err := tx.QueryRow(ctx, `select coalesce(array_agg(distinct dedupe_id), '{}') from delivery_intents where dedupe_id = any($1)`, keys).Scan(&sent); err != nil {
		return nil, err
	}
	if len(sent) == len(keys) {
		return nil, nil
	}
	architect, err := CurrentTaskArchitect(ctx, tx, issue)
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

// SettleCheckDefectsOf reads the issue's checks as its verified close compares them and settles the
// notices of their defects (settleCheckDefects). A failed read or write leaves the notices owed: the
// next settlement, at the issue's next after_merge failure or verified close request, sends them.
func (s *Server) SettleCheckDefectsOf(ctx context.Context, issue string) {
	checks, err := s.CheckDefectChecks(ctx, issue)
	if err != nil {
		s.Log().Warn("dispatch: read the checks of an issue to settle its check defect notices", "issue", issue, "error", err)
		return
	}
	s.settleCheckDefectsOf(ctx, issue, checks)
}

func (s *Server) settleCheckDefectsOf(ctx context.Context, issue string, checks []displaymodel.CheckBlock) {
	if err := s.settleCheckDefects(ctx, issue, checks); err != nil {
		s.Log().Warn("dispatch: settle the check defect notices of an issue", "issue", issue, "error", err)
	}
}

// checkDefectSettleBound bounds the locked part of a check defect settlement, so a close or a result
// write does not wait long for the issue's owner lock to send a notice. A settlement that runs out
// leaves the notice owed, and the next settlement sends it.
const checkDefectSettleBound = 2 * time.Second

// settleCheckDefects tells the issue architect once of each defect that OpenCheckDefects judges
// from checks. The comparison behind checks reads the pool and GitHub, so it cannot run in the
// transaction that records a result. This transaction reads under the issue's owner lock which
// defects are still owed a notice, so a repeated or concurrent settlement sends each notice once.
// Reads without the lock come first, so a settlement that owes nothing or has no architect to
// tell, as before most closes, does not wait for the issue. With no architect, it sends nothing
// and the notices stay owed. A notice is stored once for every reader of the issue, so it names the
// commit of a result only where the issue itself holds that result.
func (s *Server) settleCheckDefects(ctx context.Context, issue string, checks []displaymodel.CheckBlock) error {
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	if owed, err := owedCheckDefectNotices(ctx, pool, issue, checks); err != nil || len(owed) == 0 {
		return err
	}
	if architect, err := CurrentTaskArchitect(ctx, pool, issue); err != nil || architect == "" {
		return err
	}
	type failure struct{ check, at string }
	failures := map[string]failure{}
	for _, check := range checks {
		for _, result := range check.Results {
			failed := failure{check: check.BlockID}
			if result.IssueKey == issue {
				failed.at = fmt.Sprintf(" at commit `%s`", result.CommitSHA)
			}
			failures[result.ID] = failed
		}
	}
	bounded, cancel := context.WithTimeout(ctx, checkDefectSettleBound)
	defer cancel()
	var owed []string
	tx, err := s.BeginInTurn(bounded, func(ctx context.Context, tx pgx.Tx) error {
		owed = nil
		var open bool
		if err := store.LockOwnerAndRead(ctx, tx, store.IssueOwner(issue),
			`select closed_at is null from issues where key = $1`, []any{issue}, &open); err != nil || !open {
			return err
		}
		var read error
		owed, read = owedCheckDefectNotices(ctx, tx, issue, checks)
		return read
	})
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if len(owed) == 0 {
		return nil
	}
	architect, err := CurrentTaskArchitect(bounded, tx, issue)
	if err != nil || architect == "" {
		return err
	}
	notices := make([]TaskNoticeMessage, 0, len(owed))
	for _, result := range owed {
		failed := failures[result]
		notices = append(notices, TaskNoticeMessage{Session: architect, DedupeID: CheckDefectNoticeKeyPrefix + result, Body: fmt.Sprintf(
			"Dispatch recorded a defect: check `%s` failed after the merge, in result `%s`%s. "+
				"Its fix is the next change of this issue: a task whose fixes_defect is `%s`, which starts once every current task is done.",
			failed.check, result, failed.at, result)})
	}
	events, err := AppendTaskNotices(bounded, tx, s.Deps.Events, issue, notices)
	if err != nil {
		return err
	}
	if err := tx.Commit(bounded); err != nil {
		return err
	}
	s.Publish(ctx, events...)
	return nil
}

func owedCheckDefectNotices(ctx context.Context, q Queryer, issue string, checks []displaymodel.CheckBlock) ([]string, error) {
	defects, err := OpenCheckDefects(ctx, q, issue, checks, nil, false)
	if err != nil || len(defects) == 0 {
		return nil, err
	}
	results := make([]string, 0, len(defects))
	for _, defect := range defects {
		results = append(results, defect.Key)
	}
	var owed []string
	if err := q.QueryRow(ctx, `select coalesce(array_agg(defect order by position), '{}')
		from unnest($1::text[]) with ordinality as owed(defect, position)
		where not exists (select 1 from delivery_intents notice where notice.dedupe_id = $2 || defect)`,
		results, CheckDefectNoticeKeyPrefix).Scan(&owed); err != nil {
		return nil, fmt.Errorf("read the check defects of %s owed a notice: %w", issue, err)
	}
	return owed, nil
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
	actor := model.Actor{Kind: "system", ID: "dispatch-task-workflow"}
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
		message := model.Message{
			ID: uuid.NewString(), IssueKey: issue, Author: actor, Target: &target,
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
		index, err := refs.PlanNewItemIndex(refs.ItemMessage, message.Body, text.Origins{}, nil)
		if err != nil {
			return nil, err
		}
		delivery, session := "aside", ""
		if notice.sourceID != 0 {
			delivery, session = "btw", notice.Session
		}
		intent := DeliveryIntentInsert{
			PostKind: model.IntentPostMessage, PostID: message.ID, Target: target, Attempt: 1,
			EventOwner: MessageEventOwnerKey(message, target), Addressee: notice.Session,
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
			payload := (MessageReplyThread{}).Payload(message, model.ReferenceChanges{})
			if err := broker.QueueAppend(batch, MessageEvent(message, model.MessageCreated, actor, payload), func(event model.Event) {
				emitted = append(emitted, event)
			}); err != nil {
				return err
			}
			if issue != nil {
				refs.QueueStamp(batch, "message", message.ID)
			}
			graphstore.QueueCaused(batch, nodes[i], cause)
			batch.Queue("claim task notice delivery", `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, requested_by)
				values ($1, 1, $2, $3, 'pending', now(), $4)`, message.ID, delivery, session, author)
			if notice.sourceID == 0 {
				var intents []string
				QueueLatestEventDeliveryIntent(batch, intent, &intents)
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
