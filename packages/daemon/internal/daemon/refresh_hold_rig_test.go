package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

var tellerStart = time.Date(2026, 12, 15, 2, 0, 0, 0, time.UTC)

const (
	tellerStartText = "2026-12-15T02:00:00Z"
	tellerLimit     = 4 * time.Hour
	tellerLimitText = "4h0m0s"
	tellerRoot      = "LEGION-208"
	tellerChild     = "LEGION-209"
	tellerTask      = "outbox:7"
)

const (
	endInTheSession    = "let the work end in the session of the role"
	askToStop          = "ask the controller to stop the role (in a turn, the stop ends the turn)"
	askFresh           = "ask the controller to start a fresh session of the role (only when the role is not in a turn)"
	moveToBacklog      = "move the issue to backlog or icebox, or ask the controller to do it (in a turn, the move ends the turn)"
	askToMoveToBacklog = "ask the controller to move the issue to backlog or icebox (in a turn, the move ends the turn)"
)

var heldSentenceNames = []string{"the held role, its issue and the hold's start", "the limit", "the hold's class",
	"the last report", "the waiting task", "the hold that goes on", "the actions that end the hold", "the read before an act"}

const heldLastSentence = "Read the state of the role before you do an action, because the hold can end before you get this notice."

func heldActions(actions ...string) string {
	return "To end the hold, do one of these: " + strings.Join(actions, "; ") + "."
}

type heldRig struct {
	t       *testing.T
	ctx     context.Context
	pool    *store.Pool
	st      *store.Store
	records record.Store
	clock   *heldClock
	logs    *syncBuffer
	engine  *workflow.Engine
	s       *supervision
}

func newHeldRig(t *testing.T) *heldRig {
	t.Helper()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	r := &heldRig{t: t, ctx: ctx, pool: pool, st: st, records: record.NewStore(), clock: &heldClock{at: tellerStart}, logs: &syncBuffer{}}
	r.engine = r.engineChecking(claim.RoleTester)
	r.s = r.daemon()
	return r
}

func (r *heldRig) engineChecking(check claim.Role) *workflow.Engine {
	return workflow.New(r.records, workflow.Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Clock: r.clock.Now,
		Linger: time.Hour, ProductionCheckRole: check, ProductionCheckBound: 48 * time.Hour}, quietLogger(), workflowtest.Core)
}

func (r *heldRig) daemon() *supervision {
	r.t.Helper()
	return r.daemonWith(r.records, r.engine)
}

func (r *heldRig) daemonWith(records record.Store, engine *workflow.Engine) *supervision {
	w := &workflowRuntime{pool: r.pool, records: records, dispatchProject: "LEGION", log: quietLogger(), engine: engine}
	return &supervision{cfg: config.Config{Project: "LEGION", WorkerBackground: tellerLimit, WorkerSilence: 30 * time.Minute},
		log: jsonLogger(r.logs), plan: plan{clock: r.clock, project: "legion", enqueueDecided: w.enqueueOutboxDecided, leaveKeeps: engine.LeaveKeeps}}
}

func (r *heldRig) noWorkflow() *supervision {
	return &supervision{cfg: config.Config{Project: "LEGION", WorkerBackground: tellerLimit, WorkerSilence: 30 * time.Minute},
		log: jsonLogger(r.logs), plan: plan{clock: r.clock, project: "legion"}, supervisor: &supervisor{store: r.st}}
}

const heldOperatorLine = "supervise: a held stale-plugin refresh has passed its limit; the daemon has no workflow, so this line is the telling to the operator"

func operatorLines(t *testing.T, logs *syncBuffer) []map[string]any {
	t.Helper()
	return loggedMessages(t, logs.String(), heldOperatorLine)
}

func operatorActions(held claim.Token, root bool) string {
	actions := []string{"run `legion claims retry --fresh-session --claim " + string(held) + "` (only when the role is not in a turn)"}
	if !root {
		actions = append(actions, "run `legion claims stop --claim "+string(held)+"`, then run `legion claims retry --claim "+string(held)+"`")
	}
	return heldActions(actions...)
}

type heldAlert struct {
	id     int64
	issue  string
	notice record.ControllerNotice
}

func (r *heldRig) heldAlerts() []heldAlert {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, kind, issue, payload from outbox where kind = $1 and payload->>'kind' = $2 order by id`,
		string(record.OutboxKindControllerNotice), string(record.RefreshHeldAlertNotice))
	if err != nil {
		r.t.Fatalf("read the refresh-held-alert rows: %v", err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var out record.OutboxRow
		return out, row.Scan(&out.ID, &out.Kind, &out.Issue, &out.Payload)
	})
	if err != nil {
		r.t.Fatalf("scan the refresh-held-alert rows: %v", err)
	}
	alerts := make([]heldAlert, 0, len(queued))
	for _, row := range queued {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			r.t.Fatalf("decode refresh-held-alert row %d: %v", row.ID, err)
		}
		notice, ok := payload.(record.ControllerNotice)
		if !ok {
			r.t.Fatalf("refresh-held-alert row %d carries %T, want a record.ControllerNotice", row.ID, payload)
		}
		alerts = append(alerts, heldAlert{id: row.ID, issue: row.Issue, notice: notice})
	}
	return alerts
}

func (r *heldRig) outboxRowCount() int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox`).Scan(&n); err != nil {
		r.t.Fatalf("count the outbox rows: %v", err)
	}
	return n
}

func tellerIssue(key, parent string, at phase.Phase, status string) record.Issue {
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: tellerRoot, Title: "The held refresh " + key, Phase: at, Generation: 1, Status: status, HandedOver: true, Rank: "U"}
	if parent != "" {
		issue.Parent = &parent
	}
	return issue
}

func (r *heldRig) seedRoot(root record.Issue, claims ...supervise.Claim) {
	r.t.Helper()
	seedWorkflowTreeIn(r.t, r.st, "legion", root, claims...)
}

func (r *heldRig) seedIssue(issue record.Issue, claims ...supervise.Claim) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		_, err := seedIssueAt(r.ctx, tx, r.records, issue, issue.Phase)
		return err
	})
	for _, c := range claims {
		if _, err := r.st.AdmitClaim(r.ctx, c); err != nil {
			r.t.Fatalf("put %s: %v", c.Token, err)
		}
	}
}

func (r *heldRig) inTx(write func(tx pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(_ context.Context, tx pgx.Tx) error { return write(tx) }); err != nil {
		r.t.Fatalf("write the record: %v", err)
	}
}

func tellerClaim(t *testing.T, issue string, role claim.Role) supervise.Claim {
	t.Helper()
	return supervise.Claim{Token: mustClaimToken(t, issue, role), Project: "legion", Tree: tellerRoot, Issue: issue, Role: role,
		Generation: 1, State: supervise.StateIdle, Session: "ses_" + string(role) + "_" + issue, PluginContract: 0}
}

func withWaitingTask(c supervise.Claim, id string, ph phase.Phase, queued time.Time) supervise.Claim {
	c.Pending = &supervise.Delivery{ID: id, Task: "work " + string(ph), Generation: 1, Phase: ph, QueuedAt: queued}
	return c
}

func (r *heldRig) reports(c supervise.Claim, activity claim.SessionActivity) {
	r.t.Helper()
	if known, err := r.st.PutClaimActivity(r.ctx, c.Token, c.Generation, activity); err != nil || !known {
		r.t.Fatalf("report the activity of %s: known %v, %v", c.Token, known, err)
	}
}

func (r *heldRig) tell(c supervise.Claim, held supervise.RefreshHeld) {
	r.t.Helper()
	r.s.refreshHeld(r.ctx, c, held)
}

type tellerTold struct {
	id     int64
	issue  string
	notice record.Notice
}

func (r *heldRig) tellings() []tellerTold {
	r.t.Helper()
	return tellingsIn(r.t, r.pool)
}

func tellingsIn(t *testing.T, pool *store.Pool) []tellerTold {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, kind, issue, payload from outbox
		where kind = $1 and payload->>'kind' = $2 order by id`, string(record.OutboxKindNotice), string(record.RefreshHeldNotice))
	if err != nil {
		t.Fatalf("read the refresh-held rows: %v", err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var out record.OutboxRow
		return out, row.Scan(&out.ID, &out.Kind, &out.Issue, &out.Payload)
	})
	if err != nil {
		t.Fatalf("scan the refresh-held rows: %v", err)
	}
	told := make([]tellerTold, 0, len(queued))
	for _, row := range queued {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode refresh-held row %d: %v", row.ID, err)
		}
		notice, ok := payload.(record.Notice)
		if !ok {
			t.Fatalf("refresh-held row %d carries %T, want a record.Notice", row.ID, payload)
		}
		told = append(told, tellerTold{id: row.ID, issue: row.Issue, notice: notice})
	}
	return told
}

func (r *heldRig) soleTelling(when string) tellerTold {
	r.t.Helper()
	told := r.tellings()
	if len(told) != 1 {
		r.t.Fatalf("%s the outbox holds %d refresh-held tellings, want one: %+v", when, len(told), told)
	}
	return told[0]
}

func (r *heldRig) wantNoTelling(when string) {
	r.t.Helper()
	if told := r.tellings(); len(told) != 0 {
		r.t.Fatalf("%s the outbox holds the tellings %+v, want none", when, told)
	}
}

func (r *heldRig) holdOf(token claim.Token, generation uint64) (store.StaleRefreshHold, bool) {
	r.t.Helper()
	return holdIn(r.t, r.pool, token, generation)
}

func holdIn(t *testing.T, pool *store.Pool, token claim.Token, generation uint64) (store.StaleRefreshHold, bool) {
	t.Helper()
	var hold store.StaleRefreshHold
	var kept bool
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		hold, kept, err = store.StaleRefreshHoldOf(ctx, tx, token, generation)
		return err
	}); err != nil {
		t.Fatalf("read the hold of %s at generation %d: %v", token, generation, err)
	}
	return hold, kept
}

func (r *heldRig) heldSince(token claim.Token, generation uint64) time.Time {
	r.t.Helper()
	hold, kept := r.holdOf(token, generation)
	if !kept {
		r.t.Fatalf("the store keeps no hold of %s at generation %d", token, generation)
	}
	return hold.HeldSince
}

func (r *heldRig) wantHold(token claim.Token, generation uint64, since, told time.Time) {
	r.t.Helper()
	hold, kept := r.holdOf(token, generation)
	if !kept || !hold.HeldSince.Equal(since) || !hold.ToldAt.Equal(told) {
		r.t.Fatalf("the hold of %s at generation %d = %+v (kept %t), want held since %s and told at %s", token, generation, hold, kept, since, told)
	}
}

func (r *heldRig) marked(event string) bool {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from processed_events where source = 'supervise' and event_id = $1`, event).Scan(&n); err != nil {
		r.t.Fatalf("read the mark %s: %v", event, err)
	}
	return n == 1
}

func (r *heldRig) warnings() []map[string]any {
	r.t.Helper()
	return tellerWarnings(r.t, r.logs)
}

func tellerWarnings(t *testing.T, logs *syncBuffer) []map[string]any {
	t.Helper()
	return loggedMessages(t, logs.String(), heldWarnLine)
}

const heldWarnLine = "supervise: the telling of a held stale-plugin refresh could not be written"

func wantSentences(t *testing.T, reason string, want []string) {
	t.Helper()
	rest := reason
	for i, sentence := range want {
		name := "sentence " + string(rune('1'+i))
		if i < len(heldSentenceNames) {
			name = heldSentenceNames[i]
		}
		if !strings.HasPrefix(rest, sentence) {
			t.Fatalf("the telling's %s is not %q; the reason from there reads %q (the whole reason: %q)", name, sentence, rest, reason)
		}
		rest = strings.TrimPrefix(strings.TrimPrefix(rest, sentence), " ")
	}
	if rest != "" {
		t.Fatalf("the telling's reason goes on past its last sentence with %q (the whole reason: %q)", rest, reason)
	}
}

var errHeldFault = errors.New("the store refused the statement")

type heldFaults struct {
	holdRead, holdWrite, toldMark, claimRead, onceMark, coverMark, processedRead, outboxRow, keptRead bool
	readErr                                                                                           error
}

func (r *heldRig) faultyDaemon(faults heldFaults) *supervision {
	r.t.Helper()
	s := r.daemonWith(heldFaultRecords{Store: r.records, faults: faults}, r.engine)
	queue := s.plan.enqueueDecided
	s.plan.enqueueDecided = func(ctx context.Context, issue string, decide func(context.Context, pgx.Tx, record.Store) (record.OutboxPayload, error)) (bool, error) {
		return queue(ctx, issue, func(ctx context.Context, tx pgx.Tx, records record.Store) (record.OutboxPayload, error) {
			return decide(ctx, heldFaultTx{Tx: tx, faults: faults}, records)
		})
	}
	if faults.keptRead {
		s.plan.leaveKeeps = func(context.Context, pgx.Tx, claim.Token, bool) (bool, error) { return false, errHeldFault }
	}
	return s
}

type heldFaultTx struct {
	pgx.Tx
	faults heldFaults
}

func (f heldFaultTx) Begin(ctx context.Context) (pgx.Tx, error) {
	nested, err := f.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return heldFaultTx{Tx: nested, faults: f.faults}, nil
}

func (f heldFaultTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if f.faults.holdWrite && strings.Contains(sql, "insert into stale_refresh_holds") ||
		f.faults.toldMark && strings.Contains(sql, "update stale_refresh_holds set told_at") {
		return pgconn.CommandTag{}, errHeldFault
	}
	return f.Tx.Exec(ctx, sql, args...)
}

func (f heldFaultTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if f.faults.holdRead && strings.Contains(sql, "select held_since, told_at from stale_refresh_holds") ||
		f.faults.claimRead && strings.Contains(sql, "select activity_at, activity_background, activity_background_since, activity_kinds from claims") {
		if f.faults.readErr != nil {
			return heldFaultRow{err: f.faults.readErr}
		}
		return heldFaultRow{err: errHeldFault}
	}
	return f.Tx.QueryRow(ctx, sql, args...)
}

type heldFaultRow struct{ err error }

func (r heldFaultRow) Scan(...any) error { return r.err }

type heldFaultRecords struct {
	record.Store
	faults heldFaults
}

func (f heldFaultRecords) MarkProcessed(ctx context.Context, tx pgx.Tx, source, eventID string) (bool, error) {
	if f.faults.onceMark && strings.HasPrefix(eventID, "refresh-hold:") ||
		f.faults.coverMark && strings.HasPrefix(eventID, "refresh-hold:") && strings.HasSuffix(eventID, ":"+tellerTask) {
		return false, errHeldFault
	}
	return f.Store.MarkProcessed(ctx, tx, source, eventID)
}

func (f heldFaultRecords) Processed(ctx context.Context, tx pgx.Tx, source, eventID string) (bool, error) {
	if f.faults.processedRead && strings.HasPrefix(eventID, "refresh-hold:") {
		return false, errHeldFault
	}
	return f.Store.Processed(ctx, tx, source, eventID)
}

func (f heldFaultRecords) Enqueue(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if payload, err := record.DecodeOutboxPayload(row); err == nil && f.faults.outboxRow {
		if notice, ok := payload.(record.Notice); ok && notice.Kind == record.RefreshHeldNotice {
			return errHeldFault
		}
	}
	return f.Store.Enqueue(ctx, tx, row)
}
