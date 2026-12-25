package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/roleholder"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestALoadedNoticeCoreWithADuplicateIDIsRefused(t *testing.T) {
	t.Parallel()
	checkNoticeStateRefusal(t, true, "duplicate notice ID")
}

func TestARaiseOfAnIDTheNoticeCoreHoldsIsRefused(t *testing.T) {
	t.Parallel()
	checkNoticeStateRefusal(t, false, "a raise of a held id is refused")
}

func checkNoticeStateRefusal(t *testing.T, duplicate bool, want string) {
	t.Helper()
	runner, listener, row, _, arch := noticeRuntimeFixture(t, false)
	row.LeaseToken = leaseOutboxRow(t, runner.pool, row.ID)
	at := core.Time(runner.now().UnixMilli())
	id := record.NoticeID(row.ID)
	item := notice.Notice{ID: id, To: notice.RoleTarget(string(arch)), Kind: notice.Plain, Created: at, Sent: at, Attempts: 1}
	state := notice.State{Now: at, Notices: []notice.Notice{item}}
	if duplicate {
		state.Notices = append(state.Notices, item)
	}
	body, err := json.Marshal(noticeRun{State: state})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.pool.Exec(t.Context(), `insert into core_obligation_tables (core, project, state) values ('notice', 'LEGION', $1)`, body); err != nil {
		t.Fatal(err)
	}
	if err := runner.execute(t.Context(), row); err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), id) {
		t.Fatalf("execute row %s: %v; want refusal naming the ID and %q", id, err, want)
	}
	if attempts, _ := listener.snapshot(); attempts != 0 {
		t.Fatalf("a refused notice made %d Envoy attempts", attempts)
	}
}

func TestTheRowOfAPublishedNoticeRunsAgainByTheCoresBound(t *testing.T) {
	t.Parallel()
	runner, listener, row, clock, arch := noticeRuntimeFixture(t, true)
	sent := *clock
	runNoticeRuntime(t, runner)
	held := listener.keptCopies()
	if len(held) != 1 {
		t.Fatalf("Envoy kept %d copies: want one 202 before checking the deadline", len(held))
	}
	applyNoticeRuntimeReport(t, runner, intake.NoticeReportTaken, legionController, held[0].key)
	if got := outboxRows(t, runner.pool); got != 1 {
		t.Fatalf("the other recipient's take left %d rows; the architect's notice must stay held", got)
	}
	bound := sent.Add(2 * time.Hour)
	*clock = bound.Add(-time.Millisecond)
	runNoticeRuntime(t, runner)
	var due time.Time
	if err := runner.pool.QueryRow(t.Context(), `select next_at from outbox where id = $1`, row.ID).Scan(&due); err != nil {
		t.Fatalf("the 202 must leave row %d owed until a take or the bound: %v", row.ID, err)
	}
	if !due.Equal(bound) {
		t.Fatalf("notice due %s, want %s (initial send plus keep and expiry lag)", due, bound)
	}
	applyNoticeRuntimeReport(t, runner, intake.NoticeReportTaken, string(arch), held[0].key)
	runNoticeRuntime(t, runner)
	if got := outboxRows(t, runner.pool); got != 0 {
		t.Fatalf("the take receipt left %d outbox rows; want none", got)
	}
}

func TestTheNoticeCoresLimitsAreEnvoysWindowAndLag(t *testing.T) {
	t.Parallel()
	want := notice.Limits{Keep: 3_600_000, Lag: 3_600_000, Grain: 60_000}
	if got := (&outbox{}).noticeLimits(); got != want || time.Duration(got.Keep)*time.Millisecond != roleholder.KeptRoleWindow ||
		time.Duration(got.Lag)*time.Millisecond != roleholder.KeptCopyExpiryLag {
		t.Fatalf("runtime notice limits = %+v; want the deployed model's %+v and Envoy's keep and expiry lag", got, want)
	}
}

func TestTheNoticeCoreIsNeverToldTheControllerIsStartable(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{false, true} {
		pool := isolatedOutboxPool(t)
		runner := &outbox{pool: pool, records: record.NewStore(), dispatchProject: "LEGION"}
		if registered {
			registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
		}
		for _, paused := range []bool{false, true} {
			var h notice.Holder
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				h, err = runner.controllerHolder(ctx, tx, paused)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			state := notice.HolderNone
			if registered {
				state = notice.Running
			}
			if h.State != state || h.Eligible == paused {
				t.Errorf("controller (registered=%t paused=%t): %+v; want %s and eligible=%t", registered, paused, h, state, !paused)
			}
		}
	}
}

func TestOnePauseReadGivesTheControllerAndTheRoleTheirEligibility(t *testing.T) {
	t.Parallel()
	runner, _, row, _, arch := noticeRuntimeFixture(t, false)
	registerProjectControllerAs(t, runner.pool.Config().ConnString(), "legion", "ses_controller")
	writer := &pauseWhileReadingController{Store: runner.records, pool: runner.pool}
	runner.records = writer
	runNoticeRuntime(t, runner)
	var raw []byte
	if err := runner.pool.QueryRow(t.Context(), `select state from core_obligation_tables where core = 'notice' and project = 'LEGION'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var run noticeRun
	if err := json.Unmarshal(raw, &run); err != nil {
		t.Fatal(err)
	}
	if !writer.paused {
		t.Fatal("the controller read never committed the pause in the second transaction")
	}
	if len(run.State.Notices) != 1 || run.State.Notices[0].ID != record.NoticeID(row.ID) ||
		!run.State.Controller.Eligible || !holderOf(run.State, notice.RoleTarget(string(arch))).Eligible {
		t.Fatalf("the two holders must see the same pre-pause snapshot: %+v", run.State)
	}
}

type pauseWhileReadingController struct {
	record.Store
	pool   *store.Pool
	paused bool
}

func (s *pauseWhileReadingController) ControllerSession(ctx context.Context, tx pgx.Tx, project string) (string, error) {
	session, err := s.Store.ControllerSession(ctx, tx, project)
	if err != nil || s.paused {
		return session, err
	}
	_, err = s.pool.Exec(context.Background(), `insert into project_pauses (project, began_at, by_kind, reason)
		values ($1, now(), 'operator', 'commit a pause between the holder reads')`, project)
	s.paused = err == nil
	return session, err
}

func noticeRuntimeFixture(t *testing.T, keep bool) (*outbox, *holderPublisher, record.OutboxRow, *time.Time, claim.Token) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	arch := architectClaim(t, sup, issue.Key, supervise.StateWorking)
	listener := &holderPublisher{keeps: keep}
	listener.holdBy(func() string { return "ses_arch" })
	if keep {
		listener.setAbsent(architectTopic(t, issue.Key))
	}
	clock := time.Now().UTC().Truncate(time.Millisecond)
	now := func() time.Time { return clock }
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: listener,
		supervisor: sup, project: "legion", now: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
	row := mustOutboxRow(t, issue.Key, record.Notice{Kind: "phase-finished", Role: claim.RoleTester, Reason: "Testing passed."}, clock)
	enqueueOutbox(t, pool, records, row)
	row.ID = noticeRowID(t, pool)
	return runner, listener, row, &clock, arch
}

func runNoticeRuntime(t *testing.T, runner *outbox) {
	t.Helper()
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("run the notice outbox: %v", err)
	}
}

func applyNoticeRuntimeReport(t *testing.T, runner *outbox, kind, role, key string) {
	t.Helper()
	fact := intake.NoticeReport{Kind: kind, Role: role, Key: key, At: runner.now()}
	if _, err := intake.ApplyFact(t.Context(), runner.pool, "envoy", kind+"/"+role+"/"+fact.Key, fact, noticeReports{r: runner}); err != nil {
		t.Fatalf("apply the notice report: %v", err)
	}
}

func capturedNoticeKeyForRow(t *testing.T, publishes []outboxPublish, row record.OutboxRow, topic string) string {
	t.Helper()
	base := record.OutboxPublishKey(row.ID, row.CreatedAt)
	for _, publish := range publishes {
		id, ok := record.NoticeRowOfKey(publish.key)
		if ok && id == row.ID && (publish.key == base || strings.HasPrefix(publish.key, base+":")) && publish.topic == topic {
			return publish.key
		}
	}
	t.Fatalf("no stored publish for row %d created at %s on %s in %+v", row.ID, row.CreatedAt, topic, publishes)
	return ""
}

func takeHeldNotice(t *testing.T, runner *outbox, row record.OutboxRow, held heldMessage) {
	t.Helper()
	role := string(held.token)
	key := capturedNoticeKeyForRow(t, deliveredBy(runner.notices), row, notify.RoleTopicPrefix+role)
	applyNoticeRuntimeReport(t, runner, intake.NoticeReportTaken, role, key)
	if err := runner.deliverHeld(t.Context(), row, held); err != nil {
		t.Fatalf("settle the held row after its Envoy receipt: %v", err)
	}
	if err := runner.finish(t.Context(), row); err != nil {
		t.Fatalf("finish the held row that Envoy took: %v", err)
	}
}
