package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type refusingNoticeBoard struct {
	postingDispatch
	refusing bool
	joins    []dispatch.OutageJoin
	ends     []int64
}

func (d *refusingNoticeBoard) PostMessage(ctx context.Context, issue, body, key string) error {
	if d.refusing {
		return errors.New("Dispatch is unavailable")
	}
	return d.postingDispatch.PostMessage(ctx, issue, body, key)
}

func (d *refusingNoticeBoard) OutageJoin(_ context.Context, write dispatch.OutageJoin) (string, error) {
	d.joins = append(d.joins, write)
	return "LEGION-4", nil
}

func (d *refusingNoticeBoard) OutageEnd(_ context.Context, _ string, item, _ int64) error {
	d.ends = append(d.ends, item)
	return nil
}

type issueOnlyNoticeBoard struct {
	refusingNoticeBoard
	projectCalls int
}

func (d *issueOnlyNoticeBoard) MessageBodiesSince(ctx context.Context, issue string, since time.Time) ([]string, error) {
	if !claim.IsIssueKey(issue) {
		d.projectCalls++
		return nil, &dispatch.Error{Status: http.StatusNotFound, Code: dispatch.IssueNotFound}
	}
	return d.postingDispatch.MessageBodiesSince(ctx, issue, since)
}

func (d *issueOnlyNoticeBoard) PostMessage(ctx context.Context, issue, body, key string) error {
	if !claim.IsIssueKey(issue) {
		d.projectCalls++
		return &dispatch.Error{Status: http.StatusNotFound, Code: dispatch.IssueNotFound}
	}
	return d.postingDispatch.PostMessage(ctx, issue, body, key)
}

func TestAProjectControllerNoticeEndsOnItsAlertWithoutAnIssuePost(t *testing.T) {
	t.Parallel()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	clock := time.Now().UTC()
	now := func() time.Time { return clock }
	board := &issueOnlyNoticeBoard{}
	topic := &pubsubStandin{}
	runner := &outbox{pool: pool, records: records, project: "legion", dispatchProject: "LEGION",
		log: quietLogger(), notices: &holderPublisher{}, dispatch: board, alerts: alertRouteTo(t, &bytes.Buffer{}, topic),
		now: now, coreNow: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint}
	const issue = "LEGION-1"
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION", record.ControllerNotice{
		Kind: record.ProjectPausedNotice, Pause: &record.ProjectPause{ID: 1,
			By: record.PauseActor{Kind: record.PauseByOperator}, At: clock, Reason: "Maintenance pause."},
	}, clock))
	projectRow := noticeRowID(t, pool)
	projectAlertKey := fmt.Sprintf("legion/LEGION/outbox/%d/%d", projectRow, rowCreatedAt(t, pool, projectRow).UnixMicro())
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.ControllerNotice{
		Kind: record.ArchitectEscalationNotice, Role: claim.RoleArchitect, Reason: "An issue needs attention.",
	}, clock))
	for range 3 {
		runNoticeRuntime(t, runner)
		clock = clock.Add(time.Minute)
	}
	if board.postsTo(issue) != 1 {
		t.Fatalf("posts to %s = %d, want one for the issue-level notice", issue, board.postsTo(issue))
	}
	if board.projectCalls != 0 || len(board.joins) != 0 || len(board.ends) != 0 || outboxRows(t, pool) != 0 {
		t.Fatalf("project-key Dispatch calls %d, outage joins %+v, ends %v, rows left %d; want none",
			board.projectCalls, board.joins, board.ends, outboxRows(t, pool))
	}
	_, alerts := topic.state()
	projectAlerts := 0
	for _, alert := range alerts {
		if alert["once_id"] == projectAlertKey && strings.Contains(alert["instructions"], "Maintenance pause.") {
			projectAlerts++
		}
	}
	if projectAlerts != 1 || len(alerts) != 2 {
		t.Fatalf("alerts %+v, want one for the project row %d and one for the issue notice", alerts, projectRow)
	}
}

func TestTheNoticeCoreCarriesEachEffectUntilItIsAnswered(t *testing.T) {
	t.Parallel()
	t.Run("issue_and_alert_share_an_outage", testNoticeCarriersRetry)
	t.Run("direct_controller_publish_retries", testNoticeControllerPublishRetries)
	t.Run("pending_start_retries", testNoticeStartRetries)
}

func testNoticeCarriersRetry(t *testing.T) {
	t.Helper()
	runner, listener, row, clock, architect := noticeRuntimeFixture(t, true)
	alertKey := fmt.Sprintf("legion/LEGION/outbox/%d/%d", row.ID, rowCreatedAt(t, runner.pool, row.ID).UnixMicro())
	board := &refusingNoticeBoard{refusing: true}
	var logged bytes.Buffer
	topic := &pubsubStandin{refusing: true, refuseStatus: http.StatusInternalServerError}
	runner.dispatch, runner.alerts = board, alertRouteTo(t, &logged, topic)
	runNoticeRuntime(t, runner)
	kept := listener.keptCopies()
	if len(kept) != 1 {
		t.Fatal("Envoy did not keep one copy before the dead letter")
	}
	applyNoticeRuntimeReport(t, runner, intake.NoticeReportExpired, string(architect), kept[0].key)
	runNoticeRuntime(t, runner)
	runNoticeRuntime(t, runner)
	if attempts, _ := topic.state(); attempts != 1 || board.postsTo(row.Issue) != 0 {
		t.Fatalf("first attempt: %d alert publishes, %d issue posts; want one refused alert and no post", attempts, board.postsTo(row.Issue))
	}
	if len(board.joins) != 2 || board.joins[0].Item != board.joins[1].Item || board.joins[0].Effect == board.joins[1].Effect || len(board.ends) != 0 {
		t.Fatalf("one shared outage must hold both failed carriers: joins %+v, ends %v", board.joins, board.ends)
	}
	if board.joins[0].Kind != "notice-issue" || board.joins[1].Kind != "notice-alert" {
		t.Fatalf("outage got %+v; want the issue and alert carrier contributions", board.joins)
	}
	board.refusing = false
	*clock = clock.Add(time.Minute)
	runNoticeRuntime(t, runner)
	if board.postsTo(row.Issue) != 1 || len(board.ends) != 0 || len(board.joins) != 2 {
		t.Fatalf("Dispatch recovery must post once without ending or reopening the outage: posts %d, joins %+v, ends %v",
			board.postsTo(row.Issue), board.joins, board.ends)
	}
	topic.mu.Lock()
	topic.refusing = false
	topic.mu.Unlock()
	*clock = clock.Add(time.Minute)
	runNoticeRuntime(t, runner)
	runNoticeRuntime(t, runner)
	if _, alerts := topic.state(); len(alerts) != 1 || !strings.Contains(alerts[0]["instructions"], "Testing passed.") ||
		alerts[0]["once_id"] != alertKey {
		t.Fatalf("the alert route took %+v; want one alert with the notice under %s", alerts, alertKey)
	}
	if len(board.ends) != 1 || board.ends[0] != board.joins[0].Item || board.postsTo(row.Issue) != 1 {
		t.Fatalf("after both recoveries: posts %d, joins %+v, ends %v; want one post and the joint outage ended once",
			board.postsTo(row.Issue), board.joins, board.ends)
	}
	if _, accepted := listener.snapshot(); len(accepted) != 0 || len(listener.keptCopies()) != 1 {
		t.Fatalf("a carrier failure rerouted or republished the notice: accepted %+v, kept %+v", accepted, listener.keptCopies())
	}
}

type retryControllerNotice struct {
	holderPublisher
	failed int
}

func (p *retryControllerNotice) PublishKeptNotice(ctx context.Context, topic, message string, payload any, key string, keep time.Duration) (notify.Delivery, error) {
	if p.failed == 0 {
		p.failed++
		return notify.Delivery{}, errors.New("Envoy refused the publish before storing it")
	}
	return p.holderPublisher.PublishKeptNotice(ctx, topic, message, payload, key, keep)
}

func testNoticeControllerPublishRetries(t *testing.T) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	listener := &retryControllerNotice{}
	listener.holds(legionController, "ses_controller")
	listener.holdBy(func() string { return "ses_controller" })
	clock := time.Now().UTC().Truncate(time.Millisecond)
	now := func() time.Time { return clock }
	board := &refusingNoticeBoard{postingDispatch: postingDispatch{t: t}}
	runner := &outbox{pool: pool, records: records, notices: listener, project: "legion", dispatchProject: "LEGION", log: quietLogger(),
		now: now, coreNow: now, dispatch: board, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.ControllerNotice{
		Kind: record.ArchitectEscalationNotice, Role: claim.RoleArchitect, Reason: "A direct controller report."}, clock))
	id := noticeRowID(t, pool)
	runNoticeRuntime(t, runner)
	if _, delivered := listener.snapshot(); listener.failed != 1 || len(delivered) != 0 {
		t.Fatalf("the controller refused the first publish: delivered %+v; want an owed retry", delivered)
	}
	if _, owed := outboxRowOf(t, pool, id); !owed {
		t.Fatalf("notice %d disappeared after the publish refusal", id)
	}
	clock = clock.Add(time.Minute)
	runNoticeRuntime(t, runner)
	runNoticeRuntime(t, runner) // Carry the outage end without taking the stored notice.
	if len(board.joins) != 1 || board.joins[0].Kind != "notice-publish" || len(board.ends) != 1 || board.ends[0] != board.joins[0].Item {
		t.Fatalf("outage joins %+v, ends %v; want one publication contribution ended on recovery", board.joins, board.ends)
	}
	_, delivered := listener.snapshot()
	if len(delivered) != 1 || delivered[0].topic != controllerRoleTopic || outboxRows(t, pool) != 1 {
		t.Fatalf("the retry published %+v and left %d rows; want one stored on the controller's role and still awaiting take", delivered, outboxRows(t, pool))
	}
	applyNoticeRuntimeReport(t, runner, intake.NoticeReportTaken, legionController, delivered[0].key)
	runNoticeRuntime(t, runner)
	if got := outboxRows(t, pool); got != 0 {
		t.Fatalf("the controller's take left %d rows; want none", got)
	}
}

func testNoticeStartRetries(t *testing.T) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := noticeTree(t, pool, records, false)
	supervisor, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token := exitedRootArchitect(t, supervisor)
	listener := &holderPublisher{keeps: true}
	listener.setAbsent(architectTopic(t, issue.Key))
	clock := time.Now().UTC().Truncate(time.Millisecond)
	now := func() time.Time { return clock }
	runner := &outbox{pool: pool, records: records, notices: listener, supervisor: supervisor, project: "legion", dispatchProject: "LEGION",
		log: quietLogger(), now: now, coreNow: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.Notice{Kind: "phase-finished", Reason: "The phase ended."}, clock))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, workflow.SessionWakeRow(issue, pods.WakeRoleMessage, string(token)), clock.Add(time.Hour)))
	runNoticeRuntime(t, runner)
	if held := runner.supervisedClaim(token); held.State != supervise.StateQueued || len(architectStartsOf(t, pool, issue.Key)) != 1 || len(listener.keptCopies()) != 1 {
		t.Fatalf("while another start is queued: claim %+v, starts %d, kept %d; want no second start and one kept notice",
			held, len(architectStartsOf(t, pool, issue.Key)), len(listener.keptCopies()))
	}
	if _, err := pool.Exec(t.Context(), `delete from outbox where issue = $1 and kind = 'supervise'`, issue.Key); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Minute)
	runNoticeRuntime(t, runner)
	if held := runner.supervisedClaim(token); (held.State == supervise.StateQueued && len(architectStartsOf(t, pool, issue.Key)) == 0) || len(listener.keptCopies()) != 1 {
		t.Fatalf("the owed start did not start the architect without publishing again: claim %+v, starts %d, kept %d",
			held, len(architectStartsOf(t, pool, issue.Key)), len(listener.keptCopies()))
	}
}

func TestAnActiveWorkflowAndNoticeFailureShareOneProjectOutage(t *testing.T) {
	t.Parallel()
	runner, _, row, _, _ := noticeRuntimeFixture(t, false)
	board := &refusingNoticeBoard{}
	runner.dispatch = board
	// This case runs the outage lane only, not the seeded notice's Envoy route.
	if _, err := runner.pool.Exec(t.Context(), `delete from outbox where id = $1`, row.ID); err != nil {
		t.Fatal(err)
	}
	write := func(f func(context.Context, pgx.Tx) error) {
		t.Helper()
		if err := store.Transact(t.Context(), runner.pool, f); err != nil {
			t.Fatal(err)
		}
	}
	workflow := func(action string, effect int64, ref *record.ObligationRef) {
		write(func(ctx context.Context, tx pgx.Tx) error {
			return corerun.CarryWorkflowOutage(ctx, tx, row.Issue, record.CoreOutage{
				Project: "LEGION", Item: 7, Effect: effect, Action: action, Obligation: ref,
			}, func(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload) error {
				pending, err := record.NewOutboxRow(issue, payload, runner.now())
				if err != nil {
					return err
				}
				return runner.records.Enqueue(ctx, tx, pending)
			})
		})
	}
	carrier := func(failed bool) {
		write(func(ctx context.Context, tx pgx.Tx) error {
			return runner.carryNoticeOutage(ctx, tx, row.Issue, row.ID, string(notice.IssueCarrier), "Dispatch could not take the post", failed)
		})
	}
	workflow("join", 11, &record.ObligationRef{Kind: "step", Subject: "LEGION-1/default/reviewer", Episode: 3})
	carrier(true)
	workflow("end", 12, nil)
	runNoticeRuntime(t, runner)
	if len(board.joins) != 2 || board.joins[0].Item != 7 || board.joins[1].Item != 7 || len(board.ends) != 0 {
		t.Fatalf("two sources must join item 7 and the workflow alone cannot end it: joins %+v, ends %v", board.joins, board.ends)
	}
	carrier(false)
	runNoticeRuntime(t, runner)
	if len(board.ends) != 1 || board.ends[0] != 7 {
		t.Fatalf("the last carrier's recovery ended %v, want item 7 once", board.ends)
	}
}
