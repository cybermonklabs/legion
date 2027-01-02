package legionkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const taskLaunchNoticeAuthor = "dispatch-task-launch-notice"

const TaskLaunchNoticeReplayExpired = "the earlier send may already have reached the worker and the listener's duplicate window has ended"

const TaskLaunchNoticeReceiptAgedOut = TaskLaunchNoticeReplayExpired + ". The listener no longer retains its receipt."

// DesignNoticeBinding extracts the binding that an approval notice is pinned to.
func DesignNoticeBinding(key string) (string, bool) {
	rest, ok := strings.CutPrefix(key, "design-news:")
	if !ok {
		return "", false
	}
	binding, version, ok := strings.Cut(rest, ":")
	id, err := uuid.Parse(binding)
	return binding, ok && err == nil && id.String() == binding && strings.TrimSpace(version) != ""
}

// TaskLaunchNoticeID identifies the notice for one exact launch and key.
func TaskLaunchNoticeID(target core.RunReportTarget, launch int64, binding, key string) string {
	return uuid.NewSHA1(uuid.NameSpaceURL, fmt.Appendf(nil, "dispatch:task-launch-notice:%s:%s:%d:%s:%s",
		target.Issue, target.Run, launch, binding, key)).String()
}

// IsTaskLaunchNotice identifies a comment that can only go to its original launch.
func IsTaskLaunchNotice(comment model.Comment) bool {
	return comment.Author.Kind == "system" && comment.Author.ID == taskLaunchNoticeAuthor
}

// TaskLaunchNoticeRetryHistory bounds every retry of the key by its original publication window.
func TaskLaunchNoticeRetryHistory(ctx context.Context, tx pgx.Tx, id, target, key string) (time.Time, bool, error) {
	var first, created *time.Time
	err := tx.QueryRow(ctx, `select min(first_tried_at), min(created_at) from delivery_intents
		where post_kind = 'comment' and post_id = $1 and target = $2 and dedupe_id = $3`,
		id, target, key).Scan(&first, &created)
	if err != nil || created == nil {
		return time.Time{}, false, err
	}
	if first == nil {
		return created.Add(model.IntentSendWindow), false, nil
	}
	return first.Add(model.IntentSendWindow), true, nil
}

// ReadTaskLaunchNoticeReceipt asks the listener only for the original stored publication.
func ReadTaskLaunchNoticeReceipt(ctx context.Context, q core.Queryer, listener dispatchenvoy.Directory, eventID *int64,
	issue, session, key, text string, limitPassed func() bool) (string, error) {
	reader, ok := listener.(interface {
		ReadTaskNoticeReceipt(context.Context, dispatchenvoy.SendInput) (string, error)
	})
	if !ok {
		return "", dispatchenvoy.ErrUnavailable
	}
	var project string
	if err := q.QueryRow(ctx, `select coalesce(
		(select project_key from events where id = $1),
		(select project_key from issues where key = $2), '')`, eventID, issue).Scan(&project); err != nil {
		return "", err
	}
	body, _ := model.EventBody(text)
	return reader.ReadTaskNoticeReceipt(ctx, dispatchenvoy.SendInput{
		TargetSession: session, Project: project, Message: body, IdempotencyKey: key, LimitPassed: limitPassed,
	})
}

// RequireTaskLaunchNoticePredecessor checks that an expired original can be followed by catch-up.
func RequireTaskLaunchNoticePredecessor(ctx context.Context, tx pgx.Tx, listener dispatchenvoy.Directory,
	target core.RunReportTarget, launch int64, binding, session, key string) error {
	prefix := "design-news:" + binding + ":"
	after, isCatchUp := strings.CutPrefix(key, prefix+"after:")
	if !isCatchUp {
		return nil
	}
	previous, version, ok := strings.Cut(after, ":")
	id, err := uuid.Parse(previous)
	if !ok || err != nil || id.String() != previous || strings.TrimSpace(version) == "" {
		return core.ErrReportStale
	}
	var priorKey, body, delivery, intent string
	var eventID *int64
	err = tx.QueryRow(ctx, `select i.dedupe_id, c.body, d.state, i.state, i.event_id from comments c
		join delivery_intents i on i.post_kind = 'comment' and i.post_id = c.id
		join comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
		where c.id = $1 and c.issue_key = $2 and c.deleted_at is null
		  and c.author->>'kind' = 'system' and c.author->>'id' = $3
		  and i.target = 'session:' || $4 and d.session_id = $4 and starts_with(i.dedupe_id, $5)
		order by i.attempt desc limit 1`, previous, target.Issue, taskLaunchNoticeAuthor, session, prefix).Scan(&priorKey, &body, &delivery, &intent, &eventID)
	if errors.Is(err, pgx.ErrNoRows) {
		return core.ErrReportStale
	}
	if err != nil {
		return err
	}
	if previous != TaskLaunchNoticeID(target, launch, binding, priorKey) ||
		delivery != model.DeliveryStateFailed || (intent != model.IntentFailed && intent != model.IntentRefused) {
		return core.ErrReportStale
	}
	deadline, tried, err := TaskLaunchNoticeRetryHistory(ctx, tx, previous, "session:"+session, priorKey)
	if err != nil {
		return err
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		return err
	}
	if deadline.IsZero() || now.Before(deadline) {
		return core.ErrReportStale
	}
	if !tried {
		return nil
	}
	_, err = ReadTaskLaunchNoticeReceipt(ctx, tx, listener, eventID, target.Issue, session, priorKey, body, nil)
	switch {
	case errors.Is(err, dispatchenvoy.ErrNotFound):
		return nil
	case err != nil:
		return core.Errorf(apicode.EnvoyUnavailable, "the listener has not confirmed whether the preceding approval notice was stored")
	default:
		return core.ErrReportStale
	}
}

type launchNoticeWrite struct {
	id        string
	requester model.Actor
	intents   []string
}

// AppendTaskLaunchNotice records an approval notice and the first delivery intent together.
func AppendTaskLaunchNotice(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue string, notice TaskNoticeMessage,
	id string, requester model.Actor, key string) ([]model.Event, []string, error) {
	write := launchNoticeWrite{id: id, requester: requester}
	notice.launch, notice.DedupeID = &write, key
	actor := model.Actor{Kind: "system", ID: taskLaunchNoticeAuthor}.After(requester)
	events, err := AppendTaskNotices(ctx, tx, broker, issue, actor, []TaskNoticeMessage{notice})
	return events, write.intents, err
}

// QueueTaskLaunchNoticeRetry reuses the original target, event and key after an approval delivery fails.
func QueueTaskLaunchNoticeRetry(ctx context.Context, tx pgx.Tx, actor model.Actor, intent conversationkit.DeliveryIntentInsert,
	eventID *int64, eventSeq int64) ([]string, error) {
	requester, err := json.Marshal(actor)
	if err != nil {
		return nil, err
	}
	if err := store.ExecLockWait(ctx, tx, `select 1 from comment_mentions where comment_id = $1 and target = $2 for update`,
		intent.PostID, intent.Target); err != nil {
		return nil, err
	}
	var claimedAt time.Time
	err = tx.QueryRow(ctx, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at,
		                                requested_by, queues_unknown_session, connected_only)
		select $1::uuid, $2::text, coalesce(max(attempt), 0) + 1, $3::text, $4::text, 'pending', now(), $5::jsonb, false,
		       (select earliest.connected_only from comment_deliveries earliest
		        where earliest.comment_id = $1::uuid and earliest.target = $2::text order by earliest.attempt limit 1)
		from comment_deliveries where comment_id = $1::uuid and target = $2::text
		returning attempt, claimed_at`,
		intent.PostID, intent.Target, intent.Delivery, intent.Addressee, requester).Scan(&intent.Attempt, &claimedAt)
	if err != nil {
		return nil, err
	}
	id, inserted, err := conversationkit.InsertDeliveryIntentTx(ctx, tx, intent, eventID, eventSeq, claimedAt)
	if err != nil || !inserted {
		return nil, err
	}
	return []string{id}, nil
}

// MatchTaskLaunchAttempt finds the attempt and task that the launch request names.
func MatchTaskLaunchAttempt(workflow *workflowstore.TaskWorkflow, run, task string) (*workflowstore.TaskAttempt, *workflowstore.TaskSlot, error) {
	attempt := workflow.Attempt(run)
	slot, _ := workflow.MatchTask(task)
	if attempt == nil || slot == nil || attempt.TaskKey != slot.Key {
		return nil, nil, ErrReportMissing
	}
	return attempt, slot, nil
}

// CurrentTaskLaunch reads the matched attempt's current launch and whether its inputs are ready.
func CurrentTaskLaunch(workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, slot *workflowstore.TaskSlot, number int64) (*workflowstore.AttemptLaunch, bool, error) {
	latest := attempt.LatestLaunch()
	retainedOutside := workflow.RetainsOutsideLaunch(attempt, number)
	if slot.Attempt != attempt.ID || slot.Cancelled || slot.ClosedAt != nil || !attempt.Current || workflow.RevokedByFold(attempt) || attempt.Report != nil ||
		latest == nil || latest.Number != number || latest.Retired || latest.ScopeEndedAt != nil ||
		!workflow.Open && !workflow.HeldRetro(attempt) && !retainedOutside {
		return nil, false, core.ErrReportStale
	}
	return latest, slot.LaunchReady || workflow.RetainedOutsideLaunchReady(attempt, number), nil
}

// RequireCurrentDesignNoticeLaunch checks the original launch both at admission and before relay.
func RequireCurrentDesignNoticeLaunch(ctx context.Context, tx pgx.Tx, target core.RunReportTarget, number int64, launch workflowstore.TaskLaunchExecution) error {
	if launch.Retired || launch.EndedAt != nil || launch.ScopeEnd != nil || launch.Session == "" {
		return core.ErrReportStale
	}
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, target.Issue)
	if err != nil {
		return err
	}
	attempt, slot, err := MatchTaskLaunchAttempt(workflow, target.Run, launch.TaskKey)
	if err != nil {
		return err
	}
	latest, _, err := CurrentTaskLaunch(workflow, attempt, slot, number)
	if err != nil {
		return err
	}
	if latest.Session != launch.Session || attempt.TeamRun != launch.TeamRun || attempt.TeamProject != launch.TeamProject {
		return core.ErrReportStale
	}
	if err := RequireCurrentTaskLaunchTeam(ctx, tx, workflow, attempt); err != nil {
		return err
	}
	teamIssue := attempt.TeamIssue
	if teamIssue == "" {
		teamIssue = target.Issue
	}
	return RequireUnstoppedTaskLaunch(ctx, tx, target, number, teamIssue)
}

// RequireCurrentDesignNoticeBinding confirms that a pending relay is still for the same live launch.
func RequireCurrentDesignNoticeBinding(ctx context.Context, tx pgx.Tx, listener dispatchenvoy.Directory, issue, key, session string) error {
	binding, ok := DesignNoticeBinding(key)
	if !ok || session == "" {
		return core.ErrReportStale
	}
	target := core.RunReportTarget{Issue: issue}
	var number int64
	err := tx.QueryRow(ctx, `select run_id::text, launch from workflow_run_launches
		where issue_key = $1 and binding_id = $2::uuid and kind = 'task' and session = $3`, issue, binding, session).Scan(&target.Run, &number)
	if errors.Is(err, pgx.ErrNoRows) {
		return core.ErrReportStale
	}
	if err != nil {
		return err
	}
	_, teamIssue, err := core.TaskRunAuthority(ctx, tx, issue, target.Run)
	if err != nil {
		return err
	}
	if err := store.LockOwnersShared(ctx, tx, TaskTakeOwners(issue, teamIssue)...); err != nil {
		return err
	}
	launch, err := workflowstore.ReadTaskLaunchExecution(ctx, tx, issue, target.Run, number)
	if err != nil {
		return err
	}
	if launch.BindingID != binding || launch.Session != session {
		return core.ErrReportStale
	}
	if err := RequireCurrentDesignNoticeLaunch(ctx, tx, target, number, launch); err != nil {
		return err
	}
	return RequireTaskLaunchNoticePredecessor(ctx, tx, listener, target, number, binding, session, key)
}
