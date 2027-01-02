package issues

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return taskLaunchNoticeRow(s, http.MethodPost, "Record approved design news for the exact launch. Send X-Dispatch-Task-Session, X-Dispatch-Task-Team and X-Dispatch-Task-Binding together. The notice key starts with design-news:<binding>:. An exact repeat returns the original receipt even after retirement; only the current binding can retry a failed delivery before the key's retry window ends. After that window, Dispatch checks an earlier send's original listener receipt before allowing catch-up under a distinct key for the current binding. If the listener no longer retains a receipt, Dispatch marks that the earlier send may have reached the worker. No worker reply is requested.")
})

func taskLaunchNoticeRow(s *core.Server, method, description string) core.RouteRow {
	row := core.RouteRow{
		Method: method, Pattern: "/issues/{key}/runs/{run}/launches/{number}/notices", Versions: core.OnlyV2ForAPI,
		Caller: core.CallerRule{Kind: core.CallerReportDaemonForAPI}, Sight: core.SightPathForAPI, FullMembersOnly: true, OutsideTeam: core.OutsideTeamOfRun,
		Description: description, Handler: (&Server{Server: s}).taskLaunchNotice,
		Resource: "launch-notice", Kind: core.KindSingletonForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: report.TaskLaunchNotice{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: report.TaskLaunchNoticeReceipt{}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI, NoRequestKey: true, NoCommand: "program-only:task-launch-notice",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, legionkit.RunReportInputRefusal,
			legionkit.RunReportForbiddenRefusal, core.RunReportNoSessionRefusal, legionkit.RunReportMissingRefusal,
			legionkit.RunReportConflictRefusal, core.ValuePastBoundRefusal, conversationkit.BodyDecisionBlockRefusal,
			{Condition: apicode.TaskLaunchNoticeKeyReused, Code: apicode.TaskLaunchNoticeKeyConflict}},
	}
	if method == http.MethodPost {
		row.Refusals = append(row.Refusals, apicode.Refusal{Condition: apicode.EnvoyUnreachable, Code: apicode.EnvoyUnavailable})
	}
	return row
}

func (s *Server) taskLaunchNotice(w http.ResponseWriter, r *http.Request) {
	s.mutateRunReport(w, r, true, s.acceptTaskLaunchNotice)
}

func (s *Server) acceptTaskLaunchNotice(write *runReportWrite) (any, error) {
	r := write.request
	input := core.V2Body[report.TaskLaunchNotice](r)
	number, err := runReportLaunchNumber(r)
	if err != nil {
		return nil, err
	}
	body, err := conversationkit.MessageBody(input.Text, apicode.RunReportInput)
	if err != nil {
		return nil, err
	}
	ctx := r.Context()
	launch, err := workflowstore.ReadTaskLaunchExecution(ctx, write.tx, write.Issue, write.Run, number)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, legionkit.ErrReportMissing
	}
	if err != nil {
		return nil, err
	}
	if launch.Session == "" || launch.Session != r.Header.Get("X-Dispatch-Task-Session") ||
		launch.TeamRun == "" || launch.TeamRun != r.Header.Get("X-Dispatch-Task-Team") ||
		launch.BindingID == "" || launch.BindingID != r.Header.Get("X-Dispatch-Task-Binding") ||
		!write.writer.ProvesProjectDaemon(launch.TeamProject) {
		return nil, core.ErrReportSession
	}
	if binding, ok := legionkit.DesignNoticeBinding(input.NoticeKey); !ok || binding != launch.BindingID {
		return nil, core.Errorf(apicode.RunReportInput, "the notice key must name the exact launch binding and approved versions")
	}
	if input.Task != launch.TaskKey {
		return nil, legionkit.ErrReportMissing
	}
	id := legionkit.TaskLaunchNoticeID(write.RunReportTarget, number, launch.BindingID, input.NoticeKey)
	receipt := report.TaskLaunchNoticeReceipt{
		MessageID: id, Issue: write.Issue, Run: write.Run, Launch: uint64(number), Task: input.Task,
		Session: launch.Session, TeamRun: launch.TeamRun, BindingID: launch.BindingID, NoticeKey: input.NoticeKey,
	}
	var stored launchNoticeDelivery
	err = write.tx.QueryRow(ctx, `select c.body, i.target, d.session_id, d.state, coalesce(d.envelope_id, ''), coalesce(d.error, ''),
			c.deleted_at is not null, d.delivery, i.state, i.event_id, coalesce(i.event_seq, 0)
		from comments c
		join delivery_intents i on i.post_id = c.id and i.post_kind = 'comment' and i.dedupe_id = $3
		join comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
		where c.id = $1 and c.issue_key = $2
		order by i.attempt desc limit 1`, id, write.Issue, input.NoticeKey).
		Scan(&stored.body, &stored.target, &stored.session, &receipt.DeliveryState, &receipt.EnvelopeID, &receipt.DeliveryError,
			&stored.deleted, &stored.mode, &stored.state, &stored.eventID, &stored.eventSeq)
	switch {
	case err == nil:
		if stored.body != body {
			return nil, core.Errorf(apicode.TaskLaunchNoticeKeyConflict, "the notice key already holds different text")
		}
		if stored.target != "session:"+launch.Session || stored.session != launch.Session {
			return nil, fmt.Errorf("notice %s records a different delivery session", id)
		}
		return s.readOrRetryTaskLaunchNotice(write, number, launch, receipt, stored)
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, err
	case r.Method == http.MethodPut:
		return nil, legionkit.ErrReportMissing
	}
	if err := legionkit.RequireCurrentDesignNoticeLaunch(ctx, write.tx, write.RunReportTarget, number, launch); err != nil {
		return nil, err
	}
	if err := legionkit.RequireTaskLaunchNoticePredecessor(ctx, write.tx, s.Deps.Envoy, write.RunReportTarget, number, launch.BindingID, launch.Session, input.NoticeKey); err != nil {
		return nil, err
	}
	notice := legionkit.TaskNoticeMessage{Session: launch.Session, Body: body}
	events, intents, err := legionkit.AppendTaskLaunchNotice(ctx, write.tx, s.Deps.Events, write.Issue, notice, id, write.writer.Actor, input.NoticeKey)
	if err != nil {
		return nil, err
	}
	if err := s.Hooks.RunBeforeDeliveryCommit(ctx, write.tx, core.DeliveryWrite{PostKind: model.IntentPostComment, PostID: id, IntentIDs: intents}); err != nil {
		return nil, err
	}
	write.events = events
	receipt.DeliveryState = report.TaskNoticePending
	return receipt, nil
}

type launchNoticeDelivery struct {
	body, target, session string
	deleted               bool
	mode, state           string
	eventID               *int64
	eventSeq              int64
}

func (s *Server) readOrRetryTaskLaunchNotice(write *runReportWrite, number int64, launch workflowstore.TaskLaunchExecution,
	receipt report.TaskLaunchNoticeReceipt, stored launchNoticeDelivery) (report.TaskLaunchNoticeReceipt, error) {
	failed := receipt.DeliveryState == report.TaskNoticeFailed && (stored.state == model.IntentFailed || stored.state == model.IntentRefused)
	if stored.deleted || (!failed && receipt.DeliveryState != report.TaskNoticePending) {
		return receipt, nil
	}
	ctx := write.request.Context()
	retryBy, tried, err := legionkit.TaskLaunchNoticeRetryHistory(ctx, write.tx, receipt.MessageID, stored.target, receipt.NoticeKey)
	if err != nil {
		return receipt, err
	}
	var now time.Time
	if err := write.tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		return receipt, err
	}
	if !now.Before(retryBy) {
		if tried {
			return s.recoverTaskLaunchNotice(write, receipt, stored, true), nil
		}
		receipt.RetryWindowEnded = failed
		return receipt, nil
	}
	if !failed || (write.request.Method != http.MethodPost && !tried) {
		return receipt, nil
	}
	if err := legionkit.RequireCurrentDesignNoticeLaunch(ctx, write.tx, write.RunReportTarget, number, launch); err != nil {
		if errors.Is(err, core.ErrReportStale) || errors.Is(err, legionkit.ErrReportMissing) {
			if tried {
				return s.recoverTaskLaunchNotice(write, receipt, stored, false), nil
			}
			return receipt, nil
		}
		return receipt, err
	}
	if write.request.Method != http.MethodPost {
		return receipt, nil
	}
	if err := legionkit.RequireTaskLaunchNoticePredecessor(ctx, write.tx, s.Deps.Envoy, write.RunReportTarget, number, receipt.BindingID, receipt.Session, receipt.NoticeKey); err != nil {
		if errors.Is(err, core.ErrReportStale) {
			return receipt, nil
		}
		return receipt, err
	}
	comment := model.Comment{ID: receipt.MessageID, IssueKey: &receipt.Issue}
	intents, err := legionkit.QueueTaskLaunchNoticeRetry(ctx, write.tx, write.writer.Actor, conversationkit.DeliveryIntentInsert{
		PostKind: model.IntentPostComment, PostID: receipt.MessageID, Target: stored.target, Addressee: receipt.Session,
		EventOwner: conversationkit.CommentEventOwnerKey(comment), Reason: model.IntentReasonMention,
		Delivery: stored.mode, DedupeID: receipt.NoticeKey,
	}, stored.eventID, stored.eventSeq)
	if err != nil {
		return receipt, err
	}
	if err := s.Hooks.RunBeforeDeliveryCommit(ctx, write.tx, core.DeliveryWrite{
		PostKind: model.IntentPostComment, PostID: receipt.MessageID, IntentIDs: intents,
	}); err != nil {
		return receipt, err
	}
	receipt.DeliveryState, receipt.EnvelopeID, receipt.DeliveryError = report.TaskNoticePending, "", ""
	return receipt, nil
}

func (s *Server) recoverTaskLaunchNotice(write *runReportWrite, receipt report.TaskLaunchNoticeReceipt,
	stored launchNoticeDelivery, expired bool) report.TaskLaunchNoticeReceipt {
	envelope, err := legionkit.ReadTaskLaunchNoticeReceipt(write.request.Context(), write.tx, s.Deps.Envoy, stored.eventID,
		receipt.Issue, receipt.Session, receipt.NoticeKey, stored.body, nil)
	switch {
	case err == nil && envelope != "":
		receipt.DeliveryState, receipt.EnvelopeID, receipt.DeliveryError = report.TaskNoticeSent, envelope, ""
	case errors.Is(err, dispatchenvoy.ErrNotFound) && (!expired || receipt.DeliveryState == report.TaskNoticeFailed):
		if expired {
			receipt.RetryWindowEnded, receipt.PreviousDeliveryUncertain = true, true
			receipt.DeliveryError = legionkit.TaskLaunchNoticeReceiptAgedOut
		}
	default:
		receipt.DeliveryState, receipt.EnvelopeID = report.TaskNoticePending, ""
		receipt.DeliveryError = "the listener has not confirmed whether the earlier send reached the worker"
		if expired {
			receipt.DeliveryError = legionkit.TaskLaunchNoticeReplayExpired
		}
	}
	return receipt
}
