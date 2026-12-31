package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/runs/{run}/launches/{number}/notices", Versions: core.OnlyV2ForAPI,
		Caller: core.CallerRule{Kind: core.CallerReportDaemonForAPI}, Sight: core.SightPathForAPI, OutsideTeam: core.OutsideTeamOfRun,
		Description: "Durably accept design news for the exact current task launch. Use the launch's stable task key and begin the notice key with 'design-news:<binding>:'. The same key and text recover the receipt after completion. Send the launch's session, team run and binding in X-Dispatch-Task-Session, X-Dispatch-Task-Team and X-Dispatch-Task-Binding. The delivery state records the listener's answer separately.",
		Handler:     (&server{Server: s}).postTaskLaunchNotice, Resource: "launch-notice", Kind: core.KindSingletonForAPI,
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: report.TaskLaunchNotice{}}, Shape: core.RouteShape{Status: http.StatusOK, Response: report.TaskLaunchNoticeReceipt{}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI, NoRequestKey: true, NoCommand: "program-only:task-launch-notice",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.IssueMissingRefusal, runReportInputRefusal, runReportForbiddenRefusal, runReportMissingRefusal, runReportConflictRefusal,
			core.ValuePastBoundRefusal, core.BodyDecisionBlockRefusal,
			{Condition: apicode.TaskLaunchNoticeKeyReused, Code: apicode.TaskLaunchNoticeKeyConflict}},
	}
})

const taskLaunchNoticeAuthor = "dispatch-task-launch-notice"

func isTaskLaunchNotice(message model.Message) bool {
	return message.Author.Kind == "system" && message.Author.ID == taskLaunchNoticeAuthor
}

func (s *server) postTaskLaunchNotice(w http.ResponseWriter, r *http.Request) {
	s.mutateRunReport(w, r, true, s.acceptTaskLaunchNotice)
}

func (s *server) acceptTaskLaunchNotice(write *runReportWrite) (any, error) {
	r := write.request
	input := core.V2Body[report.TaskLaunchNotice](r)
	number, err := runReportLaunchNumber(r)
	if err != nil {
		return nil, err
	}
	text, err := core.MessageBody(input.Text, apicode.RunReportInput)
	if err != nil {
		return nil, err
	}
	ctx := r.Context()
	launch, err := workflowstore.ReadTaskLaunchExecution(ctx, write.tx, write.Issue, write.Run, number)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errReportMissing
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
	prefix := "design-news:" + launch.BindingID + ":"
	if suffix, ok := strings.CutPrefix(input.NoticeKey, prefix); !ok || strings.TrimSpace(suffix) == "" {
		return nil, core.Errorf(apicode.RunReportInput, "the notice key must name the exact launch binding and design versions")
	}
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, write.tx, write.Issue)
	if err != nil {
		return nil, err
	}
	attempt := workflow.Attempt(write.Run)
	if attempt == nil || input.Task != attempt.TaskKey {
		return nil, errReportMissing
	}
	id := uuid.NewSHA1(uuid.NameSpaceURL, fmt.Appendf(nil, "dispatch:task-launch-notice:%s:%s:%d:%s:%s",
		write.Issue, write.Run, number, launch.BindingID, input.NoticeKey)).String()
	receipt := report.TaskLaunchNoticeReceipt{
		MessageID: id, Issue: write.Issue, Run: write.Run, Launch: uint64(number), Task: input.Task,
		Session: launch.Session, TeamRun: launch.TeamRun, BindingID: launch.BindingID, NoticeKey: input.NoticeKey,
	}
	var body, session, target string
	err = write.tx.QueryRow(ctx, `select m.body, d.state, coalesce(d.error, ''), d.session_id, m.target
		from messages m join message_deliveries d on d.message_id = m.id and d.attempt = 1
		where m.id = $1 and m.issue_key = $2`, id, write.Issue).
		Scan(&body, &receipt.DeliveryState, &receipt.DeliveryError, &session, &target)
	if err == nil {
		if body != text || target != "session:"+launch.Session {
			return nil, core.Errorf(apicode.TaskLaunchNoticeKeyConflict, "this notice key already holds a different notice")
		}
		if session != launch.Session {
			return nil, fmt.Errorf("task launch notice %s has delivery evidence for another session", id)
		}
		return receipt, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if _, err := authorizeCurrentTaskLaunch(ctx, write.tx, workflow, write.RunReportTarget, number, input.Task, write.writer, r.Header); err != nil {
		return nil, err
	}
	exact := launchNoticeWrite{id: id, requester: write.writer.Actor}
	notice := taskNoticeMessage{session: launch.Session, body: text, dedupeID: input.NoticeKey, launch: &exact}
	events, err := appendTaskNoticeMessages(ctx, write.tx, s.Deps.Events, &write.Issue, graphstore.LatestEvent, []taskNoticeMessage{notice})
	if err != nil {
		return nil, err
	}
	if s.BeforeDeliveryCommit != nil {
		if err := s.BeforeDeliveryCommit(ctx, write.tx, core.DeliveryWrite{PostKind: model.IntentPostMessage, PostID: id, IntentIDs: exact.intents}); err != nil {
			return nil, err
		}
	}
	write.events = events
	receipt.DeliveryState = report.TaskNoticePending
	return receipt, nil
}
