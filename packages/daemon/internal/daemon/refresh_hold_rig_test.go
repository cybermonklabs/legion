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
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// tellerStart is the moment the held launch of these tests first has its refresh deferred, and
// tellerStartText that moment as a telling writes it. tellerLimit is the limit the tests' daemon
// reads (config.Config.WorkerBackground, `worker_background_hours`), and tellerLimitText as a telling
// writes it.
var tellerStart = time.Date(2026, 12, 15, 2, 0, 0, 0, time.UTC)

const (
	tellerStartText = "2026-12-15T02:00:00Z"
	tellerLimit     = 4 * time.Hour
	tellerLimitText = "4h0m0s"
	tellerRoot      = "LEGION-208"
	tellerChild     = "LEGION-209"
	tellerTask      = "outbox:7"
)

// The actions a telling names, each in its words. A test writes the list each kind of role is
// owed from these by hand, never from the daemon's own list.
const (
	endInTheSession = "let the work end in the session of the role"
	askToStop       = "ask the controller to stop the role (in a turn, the stop ends the turn)"
	askToSuspend    = "ask the controller to suspend the role and then resume it (in a turn, the suspend occurs at the end of the turn or at the stop timeout)"
	askFresh        = "ask the controller to start a fresh session of the role (only when the role is not in a turn)"
	moveToBacklog   = "move the issue to backlog or icebox, or ask the controller to do it (in a turn, the move occurs at the end of the turn)"
)

// heldSentenceNames names each sentence of a telling's reason, in its order, for a failure.
var heldSentenceNames = []string{"the held role, its issue and the hold's start", "the limit", "the hold's class",
	"the last report", "the waiting task", "the hold that goes on", "the actions that end the hold", "the read before an act"}

// heldLastSentence is the telling's last sentence, the same in every telling.
const heldLastSentence = "Read the state of the role before you do an action, because the hold can end before you get this notice."

// heldActions is the sentence that names actions, in their order.
func heldActions(actions ...string) string {
	return "To end the hold, do one of these: " + strings.Join(actions, "; ") + "."
}

// heldRig is the teller of a held stale-plugin refresh over a store of its own: the record its
// tests seed, the daemon's clock, which only the test moves, and a supervision whose teller
// (supervision.refreshHeld) is built as daemon builds it.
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
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	r := &heldRig{t: t, ctx: ctx, pool: pool, st: st, records: record.NewStore(), clock: &heldClock{at: tellerStart}, logs: &syncBuffer{}}
	r.engine = r.engineChecking(claim.RoleTester)
	r.s = r.daemon()
	return r
}

// engineChecking is the workflow's engine over the rig's records, on its clock, with check the
// role that works a production check, none where it is "" (`production_check` off).
func (r *heldRig) engineChecking(check claim.Role) *workflow.Engine {
	return workflow.New(r.records, workflow.Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Clock: r.clock.Now,
		Linger: time.Hour, ProductionCheckRole: check, ProductionCheckBound: 48 * time.Hour}, quietLogger())
}

// daemon is a supervision over the rig's store and clock with the teller's three answers of the
// workflow (enqueueOnceWith, processed and leaveKeeps), as a daemon started over that store builds
// it: a second call is a restarted daemon, which keeps nothing of the first one's memory.
func (r *heldRig) daemon() *supervision {
	r.t.Helper()
	return r.daemonWith(r.records, r.engine)
}

// daemonWith is daemon whose workflow writes through records and answers whether a backlog move
// keeps a claim through engine.
func (r *heldRig) daemonWith(records record.Store, engine *workflow.Engine) *supervision {
	w := &workflowRuntime{pool: r.pool, records: records, dispatchProject: "LEGION", log: quietLogger(), engine: engine}
	return &supervision{cfg: config.Config{Project: "LEGION", WorkerBackground: tellerLimit, WorkerSilence: 30 * time.Minute},
		log: jsonLogger(r.logs), plan: plan{clock: r.clock, project: "legion",
			enqueueOnceWith: w.enqueueOutboxOnceWith, processed: w.processed, leaveKeeps: engine.LeaveKeeps}}
}

// noWorkflow is a supervision over the rig's store and clock as a daemon with no workflow builds
// it: no once-only queue of the workflow, and the daemon's own store for the hold's start, its told
// mark and the telling's once-only marks (supervision.heldStore). A second call is a restarted
// daemon.
func (r *heldRig) noWorkflow() *supervision {
	return &supervision{cfg: config.Config{Project: "LEGION", WorkerBackground: tellerLimit, WorkerSilence: 30 * time.Minute},
		log: jsonLogger(r.logs), plan: plan{clock: r.clock, project: "legion"}, heldStore: r.pool}
}

// heldOperatorLine is the line, at Warn, that tells the operator of a held refresh in a daemon
// with no workflow.
const heldOperatorLine = "supervise: a held stale-plugin refresh has passed its limit; the daemon has no workflow, so this line is the telling to the operator"

// operatorLines is every line that told the operator of a held refresh in a daemon with no
// workflow.
func operatorLines(t *testing.T, logs *syncBuffer) []map[string]any {
	t.Helper()
	return loggedMessages(t, logs.String(), heldOperatorLine)
}

// operatorActions is the sentence of a telling to the operator that names the commands that end
// the hold of held, as the tests write it: the suspend and then the resume, and the stop except for
// a tree's root architect (root).
func operatorActions(held claim.Token, root bool) string {
	actions := []string{"run `legion claims suspend --claim " + string(held) + "`, then run `legion claims resume --claim " + string(held) + "`"}
	if !root {
		actions = append(actions, "run `legion claims stop --claim "+string(held)+"`")
	}
	return heldActions(actions...)
}

// heldAlert is one refresh-held-alert row the outbox holds: its row id, the issue it is keyed by
// and the notice.
type heldAlert struct {
	id     int64
	issue  string
	notice record.ControllerNotice
}

// heldAlerts is every refresh-held-alert row the outbox holds, oldest first.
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

// outboxRowCount is how many outbox rows the rig's store holds, of any kind.
func (r *heldRig) outboxRowCount() int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox`).Scan(&n); err != nil {
		r.t.Fatalf("count the outbox rows: %v", err)
	}
	return n
}

// tellerIssue is the issue key in the tree of tellerRoot, standing in at with status, whose parent
// is parent ("" for the root).
func tellerIssue(key, parent string, at phase.Phase, status string) record.Issue {
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: tellerRoot, Title: "The held refresh " + key, Phase: at, Generation: 1, Status: status, HandedOver: true, Rank: "U"}
	if parent != "" {
		issue.Parent = &parent
	}
	return issue
}

// seedRoot records root as the admitted tree of tellerRoot, with claims, as admission leaves a tree
// it promoted (seedWorkflowTreeIn).
func (r *heldRig) seedRoot(root record.Issue, claims ...supervise.Claim) {
	r.t.Helper()
	seedWorkflowTreeIn(r.t, r.st, "legion", root, claims...)
}

// seedIssue records issue, a member of the rig's tree, and claims of it.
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

// inTx runs write in one transaction of the rig's store, failing the test on its error.
func (r *heldRig) inTx(write func(tx pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(_ context.Context, tx pgx.Tx) error { return write(tx) }); err != nil {
		r.t.Fatalf("write the record: %v", err)
	}
}

// tellerClaim is role's claim on issue in the rig's tree at launch 1, live and idle on plugin
// contract 0, which this daemon does not speak.
func tellerClaim(t *testing.T, issue string, role claim.Role) supervise.Claim {
	t.Helper()
	return supervise.Claim{Token: mustClaimToken(t, issue, role), Project: "legion", Tree: tellerRoot, Issue: issue, Role: role,
		Generation: 1, State: supervise.StateIdle, Session: "ses_" + string(role) + "_" + issue, PluginContract: 0}
}

// withWaitingTask is c holding task id of ph, queued at queued and not sent: the task that waits for the
// held refresh.
func withWaitingTask(c supervise.Claim, id string, ph phase.Phase, queued time.Time) supervise.Claim {
	c.Pending = &supervise.Delivery{ID: id, Task: "work " + string(ph), Generation: 1, Phase: ph, QueuedAt: queued}
	return c
}

// reports writes activity as the report of c's process onto its launch, through the store's own
// write (store.Store.PutClaimActivity, the activity route's).
func (r *heldRig) reports(c supervise.Claim, activity claim.SessionActivity) {
	r.t.Helper()
	if known, err := r.st.PutClaimActivity(r.ctx, c.Token, c.Generation, activity); err != nil || !known {
		r.t.Fatalf("report the activity of %s: known %v, %v", c.Token, known, err)
	}
}

// tell is one hold decision of c's machine, handed to the daemon's teller as the machine hands it.
func (r *heldRig) tell(c supervise.Claim, held supervise.RefreshHeld) {
	r.t.Helper()
	r.s.refreshHeld(r.ctx, c, held)
}

// tellerTold is one refresh-held telling the outbox holds: its row id, the issue it is queued on and
// the notice.
type tellerTold struct {
	id     int64
	issue  string
	notice record.Notice
}

// tellings is every refresh-held telling the outbox holds, oldest first.
func (r *heldRig) tellings() []tellerTold {
	r.t.Helper()
	return tellingsIn(r.t, r.pool)
}

// tellingsIn is every refresh-held telling the outbox over pool holds, oldest first.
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

// soleTelling is the one refresh-held telling the outbox holds.
func (r *heldRig) soleTelling(when string) tellerTold {
	r.t.Helper()
	told := r.tellings()
	if len(told) != 1 {
		r.t.Fatalf("%s the outbox holds %d refresh-held tellings, want one: %+v", when, len(told), told)
	}
	return told[0]
}

// wantNoTelling fails the test where the outbox holds a refresh-held telling.
func (r *heldRig) wantNoTelling(when string) {
	r.t.Helper()
	if told := r.tellings(); len(told) != 0 {
		r.t.Fatalf("%s the outbox holds the tellings %+v, want none", when, told)
	}
}

// holdOf is the hold the store keeps for token's launch generation, and whether it keeps one.
func (r *heldRig) holdOf(token claim.Token, generation uint64) (store.StaleRefreshHold, bool) {
	r.t.Helper()
	return holdIn(r.t, r.pool, token, generation)
}

// holdIn is the hold the store over pool keeps for token's launch generation, and whether it keeps
// one.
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

// heldSince is the start the store keeps for the hold of token's launch generation, which the
// telling's once-only marks carry (refreshHoldEventID, refreshHoldTaskEventID).
func (r *heldRig) heldSince(token claim.Token, generation uint64) time.Time {
	r.t.Helper()
	hold, kept := r.holdOf(token, generation)
	if !kept {
		r.t.Fatalf("the store keeps no hold of %s at generation %d", token, generation)
	}
	return hold.HeldSince
}

// wantHold fails the test unless the store keeps token's launch generation held since since and
// told at told, the zero time for a hold not told.
func (r *heldRig) wantHold(token claim.Token, generation uint64, since, told time.Time) {
	r.t.Helper()
	hold, kept := r.holdOf(token, generation)
	if !kept || !hold.HeldSince.Equal(since) || !hold.ToldAt.Equal(told) {
		r.t.Fatalf("the hold of %s at generation %d = %+v (kept %t), want held since %s and told at %s", token, generation, hold, kept, since, told)
	}
}

// marked says whether processed_events holds the supervise mark of event.
func (r *heldRig) marked(event string) bool {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from processed_events where source = 'supervise' and event_id = $1`, event).Scan(&n); err != nil {
		r.t.Fatalf("read the mark %s: %v", event, err)
	}
	return n == 1
}

// warnings is every Warn line the teller wrote of a telling it could not write.
func (r *heldRig) warnings() []map[string]any {
	r.t.Helper()
	return tellerWarnings(r.t, r.logs)
}

// tellerWarnings is every Warn line logs holds of a telling the teller could not write.
func tellerWarnings(t *testing.T, logs *syncBuffer) []map[string]any {
	t.Helper()
	return loggedMessages(t, logs.String(), heldWarnLine)
}

// heldWarnLine is the line the teller writes, at Warn, of a telling it could not write.
const heldWarnLine = "supervise: the telling of a held stale-plugin refresh could not be written"

// wantSentences fails the test unless reason is want, sentence by sentence in its order, each
// named by heldSentenceNames: it names the first sentence that differs, and anything after the
// last.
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

// errHeldFault is the fault stand-in's refusal of a read or a write.
var errHeldFault = errors.New("the store refused the statement")

// heldFaults is which read or write of a telling's transaction the fault stand-in refuses: the
// read of the hold's start, the write of the start, the told mark (store's stale_refresh_holds
// statements), the read of the launch's report (the claim's row), the once-only marks, every one
// (onceMark) or only the mark of tellerTask the launch's telling covers (coverMark), the read of
// a once-only mark (processedRead), and the outbox row (the record store's statements of a
// refresh-held telling), and the read of whether a backlog move keeps the claim (the workflow's
// answer). readErr is what a refused read of the hold's start or of the launch's report answers,
// errHeldFault where it is nil.
type heldFaults struct {
	holdRead, holdWrite, toldMark, claimRead, onceMark, coverMark, processedRead, outboxRow, keptRead bool
	readErr                                                                                           error
}

// faultyDaemon is daemon with faults refused: in the statements of the telling's transaction
// (heldFaultTx), in the record store's statements (heldFaultRecords), and in the workflow's answer.
func (r *heldRig) faultyDaemon(faults heldFaults) *supervision {
	r.t.Helper()
	s := r.daemonWith(heldFaultRecords{Store: r.records, faults: faults}, r.engine)
	queue := s.plan.enqueueOnceWith
	s.plan.enqueueOnceWith = func(ctx context.Context, issue string, decide func(context.Context, pgx.Tx) (*onceNotice, error)) (bool, error) {
		return queue(ctx, issue, func(ctx context.Context, tx pgx.Tx) (*onceNotice, error) {
			once, err := decide(ctx, heldFaultTx{Tx: tx, faults: faults})
			if once != nil && once.written != nil {
				written := once.written
				once.written = func(ctx context.Context, tx pgx.Tx) error { return written(ctx, heldFaultTx{Tx: tx, faults: faults}) }
			}
			return once, err
		})
	}
	if faults.keptRead {
		s.plan.leaveKeeps = func(context.Context, pgx.Tx, claim.Token) (bool, error) { return false, errHeldFault }
	}
	return s
}

// heldFaultTx is a transaction whose statements of the faults it names are refused, by their text.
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
		f.faults.claimRead && strings.Contains(sql, "select activity_at, activity_background, activity_kinds from claims") {
		if f.faults.readErr != nil {
			return heldFaultRow{err: f.faults.readErr}
		}
		return heldFaultRow{err: errHeldFault}
	}
	return f.Tx.QueryRow(ctx, sql, args...)
}

// heldFaultRow is a row whose read the fault stand-in refused with err.
type heldFaultRow struct{ err error }

func (r heldFaultRow) Scan(...any) error { return r.err }

// heldFaultRecords is the record store with the once-only mark, its read and the outbox row of a
// refresh-held telling refused, as faults names.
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
