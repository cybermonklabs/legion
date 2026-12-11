package requests

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// Only the context of the direct reuseLiveGrant call carries this recorder.
// Fixture writes, authentication, proof replay and endBesideReusedGrant do not.
// Both Machine and NewChainVerifier are constructed on the traced store, so the
// verifier's FetchRecord, FetchDecisions and Decided callback are inside it too.
type reuseCallKey struct{}
type reuseExecutionKey struct{}
type reuseInternalKey struct{}
type reuseHistoryKey struct{}
type reusePrepareKey struct{}

type reuseStatementHistory struct {
	name       string
	executions int
}

type reuseExecution struct {
	statement explaintest.Statement
	bindings  json.RawMessage
	control   bool
	envelope  explaintest.Envelope
	backend   uint32
	txBefore  byte
	rows      int64
	completed bool
	err       error
}

type reuseCallTrace struct {
	t         testing.TB
	mode      string
	warmups   int
	dropIndex bool
	history   int
	armed     bool
	internal  int
	actual    map[uint32]map[string]*reuseStatementHistory
	sent      []*reuseExecution
	err       error
}

func (c *reuseCallTrace) statementHistory(conn *pgx.Conn, sql string) *reuseStatementHistory {
	if c.actual == nil {
		c.actual = make(map[uint32]map[string]*reuseStatementHistory)
	}
	pid := conn.PgConn().PID()
	if c.actual[pid] == nil {
		c.actual[pid] = make(map[string]*reuseStatementHistory)
	}
	if c.actual[pid][sql] == nil {
		c.actual[pid][sql] = &reuseStatementHistory{}
	}
	return c.actual[pid][sql]
}

func (c *reuseCallTrace) internalTraffic(ctx context.Context, conn *pgx.Conn, kind, sql string) bool {
	if ctx.Value(reuseInternalKey{}) != c {
		return false
	}
	c.internal++
	c.t.Logf("reuse measurement_internal=%d kind=%s backend=%d tx=%c SQL=%q", c.internal, kind, conn.PgConn().PID(), conn.PgConn().TxStatus(), sql)
	return true
}

// Fatal must unwind only the measurement, not pgxpool's acquired connection.
// QueryStart catches this private panic, records it and cancels the SQL context.
type reuseTraceFailure struct{ err error }
type reuseTraceTB struct{ testing.TB }

func (t reuseTraceTB) Fatal(args ...any) {
	panic(reuseTraceFailure{fmt.Errorf("%s", fmt.Sprint(args...))})
}

func (t reuseTraceTB) Fatalf(format string, args ...any) {
	panic(reuseTraceFailure{fmt.Errorf(format, args...)})
}

func (c *reuseCallTrace) refuse(ctx context.Context, err error) context.Context {
	if c.err == nil {
		c.err = err
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	return cancelled
}

func (c *reuseCallTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) (traced context.Context) {
	if c.internalTraffic(ctx, conn, "query", data.SQL) {
		return ctx
	}
	defer func() {
		if p := recover(); p != nil {
			failure, ok := p.(reuseTraceFailure)
			if !ok {
				panic(p)
			}
			traced = c.refuse(ctx, failure.err)
		}
	}()
	if c.armed && c.err != nil {
		return c.refuse(ctx, c.err)
	}
	if c.armed && ctx.Value(reuseCallKey{}) != c {
		return c.refuse(ctx, fmt.Errorf("unmarked SQL while reuse recorder armed: %s", data.SQL))
	}
	ctx = context.WithValue(ctx, reuseHistoryKey{}, c.statementHistory(conn, data.SQL))
	if !c.armed {
		return ctx
	}
	bindings, err := json.Marshal(data.Args)
	if err != nil {
		return c.refuse(ctx, fmt.Errorf("retain reuse bindings: %w", err))
	}
	e := &reuseExecution{
		statement: explaintest.Statement{SQL: data.SQL, Args: slices.Clone(data.Args)},
		bindings:  bindings, backend: conn.PgConn().PID(), txBefore: conn.PgConn().TxStatus(),
	}
	c.sent = append(c.sent, e)
	// Transaction controls are actual executions but have no EXPLAIN Plan.
	// Every other statement must prepare and explain; nothing is deduplicated.
	switch strings.ToLower(strings.TrimSpace(data.SQL)) {
	case "begin", "commit", "rollback":
		e.control = true
	default:
		c.measure(ctx, conn, e)
	}
	return context.WithValue(ctx, reuseExecutionKey{}, e)
}

// pgx calls TraceQueryStart before using the connection or its argument encoder.
// A connection itself does not implement pgx.Tx's Conn method.
type reuseEnvelopeConn struct{ conn *pgx.Conn }

func (c reuseEnvelopeConn) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return c.conn.Exec(ctx, sql, args...)
}
func (c reuseEnvelopeConn) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return c.conn.Query(ctx, sql, args...)
}
func (c reuseEnvelopeConn) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return c.conn.QueryRow(ctx, sql, args...)
}
func (c reuseEnvelopeConn) Conn() *pgx.Conn { return c.conn }

func (c *reuseCallTrace) measure(ctx context.Context, conn *pgx.Conn, e *reuseExecution) {
	t := reuseTraceTB{c.t}
	// Explicitly mark all replay/setup traffic, with neither actual-call nor
	// outer-execution markers inherited by recursive tracing.
	internal := context.WithValue(ctx, reuseCallKey{}, nil)
	internal = context.WithValue(internal, reuseExecutionKey{}, nil)
	internal = context.WithValue(internal, reuseInternalKey{}, c)
	cleanup := context.WithoutCancel(internal)
	switch e.txBefore {
	case 'I':
		tx, err := conn.Begin(internal)
		if err != nil {
			t.Fatalf("begin same-connection reuse measurement: %v", err)
		}
		defer func() {
			if err := tx.Rollback(cleanup); err != nil {
				t.Fatalf("roll back reuse measurement: %v", err)
			}
		}()
	case 'T':
		// Conn.Begin would send BEGIN, not create a nested transaction.
		// Roll back only the measurement, preserving the actual UPDATE that
		// preceded the audit INSERT in this very transaction.
		if _, err := conn.Exec(internal, "savepoint reuse_measurement"); err != nil {
			t.Fatalf("begin reuse measurement savepoint: %v", err)
		}
		defer func() {
			if _, err := conn.Exec(cleanup, "rollback to savepoint reuse_measurement"); err != nil {
				t.Fatalf("restore actual reuse transaction: %v", err)
			}
			if _, err := conn.Exec(cleanup, "release savepoint reuse_measurement"); err != nil {
				t.Fatalf("release reuse measurement savepoint: %v", err)
			}
		}()
	default:
		t.Fatalf("reuse measurement cannot preserve transaction state %c", e.txBefore)
	}
	if c.dropIndex {
		if e.txBefore != 'I' {
			t.Fatal("dropped-index control cannot run inside the actual writing transaction")
		}
		if _, err := conn.Exec(internal, "drop index grants_enrollment_live_expiry"); err != nil {
			t.Fatalf("drop grants index for control: %v", err)
		}
	}
	e.envelope = explaintest.ExplainEnvelopeIn(t, internal, reuseEnvelopeConn{conn}, e.statement, c.mode, "text", c.warmups)
	use := e.envelope.PreparedPlanUse
	if use == nil || use.GenericPlans+use.CustomPlans != int64(c.warmups+1) {
		t.Fatalf("reuse diagnostic prepared execution history=%+v, want %d executions", use, c.warmups+1)
	}
	types := make([]string, len(e.statement.Args))
	for i, arg := range e.statement.Args {
		types[i] = fmt.Sprintf("%T", arg)
	}
	c.t.Logf("reuse statement=%d phase=before_execution actual_backend=%d measurement_backend=%d actual_tx=%c boundary=same_connection_rollback mode=%s diagnostic_warmups=%d diagnostic_generic_plans=%d diagnostic_custom_plans=%d sha256=%x SQL=%s bindings=%s types=%v root=%.0f outside_root=%.0f planning=%.0f serialize=%s envelope=%s",
		len(c.sent), e.backend, conn.PgConn().PID(), e.txBefore, c.mode, c.warmups, use.GenericPlans, use.CustomPlans,
		sha256.Sum256([]byte(e.statement.SQL)), e.statement.SQL, e.bindings, types,
		e.envelope.Root.SharedBlocks(), e.envelope.OutsideRoot.SharedBlocks(), e.envelope.Planning.SharedBlocks(), e.envelope.SerializationFormat, e.envelope.Raw)
}

func (c *reuseCallTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(reuseInternalKey{}) == c {
		return
	}
	history, _ := ctx.Value(reuseHistoryKey{}).(*reuseStatementHistory)
	if history != nil {
		history.executions++
	}
	if e, ok := ctx.Value(reuseExecutionKey{}).(*reuseExecution); ok && e != nil {
		e.err, e.rows = data.Err, data.CommandTag.RowsAffected()
		e.completed = true
		if conn.PgConn().PID() != e.backend || conn.PgConn().TxStatus() != e.txBefore && !e.control {
			c.err = fmt.Errorf("measurement changed actual backend/transaction: backend=%d/%d tx=%c/%c", e.backend, conn.PgConn().PID(), e.txBefore, conn.PgConn().TxStatus())
		}
		c.t.Logf("reuse actual_end statement=%d backend=%d tx_before=%c tx_after=%c tag=%q rows=%d actual_prepared_name=%q actual_observed_executions=%d actual_plan_use=unobserved diagnostic_history=separate err=%v",
			slices.Index(c.sent, e)+1, e.backend, e.txBefore, conn.PgConn().TxStatus(), data.CommandTag.String(), e.rows, history.name, history.executions, e.err)
	}
}

func (c *reuseCallTrace) TracePrepareStart(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	if c.internalTraffic(ctx, conn, "prepare", data.SQL) {
		return ctx
	}
	if c.armed && ctx.Value(reuseCallKey{}) != c {
		return c.refuse(ctx, fmt.Errorf("unmarked preparation while reuse recorder armed: %s", data.SQL))
	}
	return context.WithValue(ctx, reusePrepareKey{}, data)
}

func (c *reuseCallTrace) TracePrepareEnd(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareEndData) {
	if ctx.Value(reuseInternalKey{}) == c {
		return
	}
	start, ok := ctx.Value(reusePrepareKey{}).(pgx.TracePrepareStartData)
	if ok && data.Err == nil && !data.AlreadyPrepared {
		history := c.statementHistory(conn, start.SQL)
		history.name, history.executions = start.Name, 0
	}
}

func (c *reuseCallTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	if c.armed {
		return c.refuse(ctx, fmt.Errorf("batch traffic while reuse recorder armed has no per-statement envelope"))
	}
	return ctx
}
func (*reuseCallTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*reuseCallTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

func (c *reuseCallTrace) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromStartData) context.Context {
	if c.armed {
		return c.refuse(ctx, fmt.Errorf("COPY traffic while reuse recorder armed has no per-statement envelope"))
	}
	return ctx
}
func (*reuseCallTrace) TraceCopyFromEnd(context.Context, *pgx.Conn, pgx.TraceCopyFromEndData) {}

func (c *reuseCallTrace) total(t testing.TB) float64 {
	t.Helper()
	if c.err != nil {
		t.Fatal(c.err)
	}
	var total, planning float64
	var statements, controls int
	for i, e := range c.sent {
		if !e.completed {
			t.Fatalf("reuse statement %d did not complete: SQL=%s bindings=%s", i+1, e.statement.SQL, e.bindings)
		}
		if e.err != nil {
			t.Fatalf("reuse statement %d failed: %v; SQL=%s bindings=%s", i+1, e.err, e.statement.SQL, e.bindings)
		}
		if e.control {
			controls++
			t.Logf("reuse statement=%d phase=transaction_control backend=%d tx=%c SQL=%q bindings=%s", i+1, e.backend, e.txBefore, e.statement.SQL, e.bindings)
			continue
		}
		statements++
		total += e.envelope.SharedBlocks()
		planning += e.envelope.Planning.SharedBlocks()
		// INSERT without RETURNING has a zero-row ModifyTable root, unlike
		// RowsAffected. SELECT and UPDATE RETURNING expose comparable rows.
		if sql := strings.ToLower(strings.TrimSpace(e.statement.SQL)); strings.HasPrefix(sql, "select ") || strings.HasPrefix(sql, "update ") && strings.Contains(sql, " returning ") {
			if rows := explaintest.Nodes(t, e.envelope.Plan)[0].Rows; rows != float64(e.rows) {
				t.Fatalf("reuse statement %d replay rows=%.0f actual rows=%d", i+1, rows, e.rows)
			}
		}
		t.Logf("reuse trace statement=%d sha256=%x bindings=%s root=%.0f outside_root=%.0f total=%.0f rows=%d",
			i+1, sha256.Sum256([]byte(e.statement.SQL)), e.bindings, e.envelope.Root.SharedBlocks(), e.envelope.OutsideRoot.SharedBlocks(), e.envelope.SharedBlocks(), e.rows)
	}
	if statements == 0 {
		t.Fatal("reuse call executed no measured statements")
	}
	t.Logf("reuse call statements=%d transaction_controls=%d mode=%s prepared_warmups=%d total=%.0f planning=%.0f measurement_internal=%d", statements, controls, c.mode, c.warmups, total, planning, c.internal)
	return total
}

func requireReuseCallBelowFifty(t testing.TB, total float64) {
	t.Helper()
	if total >= 50 {
		t.Errorf("reuseLiveGrant read %.0f whole-call shared hit+read blocks, want <50", total)
	}
}

var reusePlanCases = []string{
	"lookup_only", "lookup_only_human_nonmatch", "candidate_recheck", "grant_ending", "human_success",
	"newest_rejected_then_older_success", "judged_approval",
}

type reusePlanMode struct {
	name, mode string
	warmups    int
}

var reusePlanModes = []reusePlanMode{
	{"custom", "force_custom_plan", 0},
	{"generic", "force_generic_plan", 0},
	{"default_fresh", "auto", 0},
	{"default_warmed", "auto", 5},
}

type reusePlanFixture struct {
	machine            *Machine
	enrollment         enrollmentRow
	names              []string
	lifetime           *int
	requestID, grantID string
	rejectedGrant      string
	wantReuse, ending  bool
}

// Candidates are made through Create and ApplyDecision/ApplyJudgeDecision, not
// seedReuseGroup's synthetic policy versions or unsigned historical records.
func newReusePlanFixture(t *testing.T, st *store.Store, name string) reusePlanFixture {
	t.Helper()
	m, holder, key, approver := newAppFixtureOn(t, st)
	f := reusePlanFixture{machine: m, names: []string{"AUTO_TOKEN"}, wantReuse: true}
	createAuto := func(compact string) {
		t.Helper()
		r, err := m.Create(t.Context(), holder, compact, "")
		if err != nil || r.State != "granted" || r.GrantID == nil {
			t.Fatalf("create authentic automatic candidate: %+v %v", r, err)
		}
		f.requestID, f.grantID, f.lifetime = r.ID, *r.GrantID, r.LifetimeSeconds
	}
	switch name {
	case "lookup_only", "candidate_recheck":
		createAuto(signRequest(t, m, key, "reuse measurement", f.names...))
		if name == "lookup_only" {
			f.names, f.wantReuse = []string{"DEEL_API_KEY"}, false
		} else {
			before := m.Policy.Get().Version
			retag(t, m, policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierAgent, "deel-v1"))
			if before == m.Policy.Get().Version {
				t.Fatal("candidate_recheck did not change the policy version")
			}
		}
	case "lookup_only_human_nonmatch":
		r, grant := approvedGrant(t, m, testAudience, holder, key, approver, "DEEL_API_KEY")
		f.requestID, f.grantID, f.lifetime = r.ID, grant, r.LifetimeSeconds
		f.wantReuse = false
	case "grant_ending":
		f.names, f.lifetime = []string{"LISTED_KEY"}, new(anHour)
		retag(t, m, listedSecret("LISTED_KEY", fixtureOperator, policy.TierAgent, fixtureOperator))
		createAuto(signRequestFor(t, m, key, anHour, f.names...))
		retag(t, m, listedSecret("LISTED_KEY", fixtureOperator, policy.TierAgent, otherPerson))
		f.wantReuse, f.ending = false, true
	case "human_success", "newest_rejected_then_older_success":
		f.names = []string{"DEEL_API_KEY"}
		var staleGrant string
		if name == "newest_rejected_then_older_success" {
			earlier, earlierKey := newEnrollment(t, st, "session", "earlier-"+t.Name(), new(fixtureOperator), nil)
			_, staleGrant = approvedGrant(t, m, anotherBroker, earlier, earlierKey, approver, f.names...)
			moveSession(t, m, earlier, holder)
		}
		r, grant := approvedGrant(t, m, testAudience, holder, key, approver, f.names...)
		f.requestID, f.grantID, f.lifetime = r.ID, grant, r.LifetimeSeconds
		if staleGrant != "" {
			// Both candidates were product-created. Only their order is changed,
			// as in the existing newest-grant behavioral regression.
			if _, err := st.Pool.Exec(t.Context(), `update grants set created_at=(select created_at from grants where id=$2)-interval '1 minute' where id=$1`, grant, staleGrant); err != nil {
				t.Fatal(err)
			}
			f.rejectedGrant = staleGrant
		}
	case "judged_approval":
		f.names, f.lifetime = []string{"DEEL_API_KEY"}, new(600)
		policytest.JudgeTags(t, fixtureStore(m), m.Policy, "DEEL_API_KEY", 900, "")
		m.Judge = func(PendingRequest) {}
		f.grantID = judgedGrant(t, m, holder, key, *f.lifetime, f.names...)
		if err := st.Pool.QueryRow(t.Context(), `select request_id from grants where id=$1`, f.grantID).Scan(&f.requestID); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unknown reuse plan case %q", name)
	}
	var err error
	f.enrollment, err = m.enrollment(t.Context(), holder)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func measureReusePlanCall(t *testing.T, base *store.Store, name string, mode reusePlanMode, history int, dropIndex bool) *reuseCallTrace {
	t.Helper()
	trace := &reuseCallTrace{t: t, mode: mode.mode, warmups: mode.warmups, history: history, dropIndex: dropIndex}
	return traceReusePlanCall(t, base, trace, name)
}

func traceReusePlanCall(t *testing.T, base *store.Store, trace *reuseCallTrace, name string) *reuseCallTrace {
	t.Helper()
	config := base.Pool.Config()
	config.ConnConfig.Tracer = trace
	config.ConnConfig.RuntimeParams["plan_cache_mode"] = trace.mode
	config.MaxConns, config.MinConns = 1, 0
	traced, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer traced.Close()
	f := newReusePlanFixture(t, &store.Store{Pool: traced}, name)
	if trace.history > 0 {
		// Keep heavy expired history under the actual candidate enrollment,
		// not only other enrollments. Without it the old partial grants index
		// could hide a missing expiry index from the dropped-index control.
		seedReuseGroup(t, t.Context(), traced, f.enrollment.ID, time.Now(), reuseSeedGroup{
			copies: trace.history, states: []string{"granted"}, lifetimes: []string{"900"},
			nameSets: []string{"HISTORY_KEY"}, grantKinds: []string{"expired"},
		})
	}
	return traceReuseFixture(t, trace, f, base)
}

func traceReuseFixture(t *testing.T, trace *reuseCallTrace, f reusePlanFixture, verification *store.Store) *reuseCallTrace {
	t.Helper()
	m := f.machine
	set := m.Policy.Get()
	facts, err := m.projectFacts(t.Context(), f.enrollment, f.names, set)
	if err != nil {
		t.Fatal(err)
	}
	capture := captureRecords(m)
	ctx := context.WithValue(t.Context(), reuseCallKey{}, trace)
	trace.armed = true
	r, ok, err := func() (Request, bool, error) {
		defer func() { trace.armed = false }()
		return m.reuseLiveGrant(ctx, f.enrollment, sortedCopy(f.names), f.lifetime, set, record.Target{}, facts, nil)
	}()
	if trace.err != nil {
		t.Fatal(trace.err)
	}
	if err != nil || ok != f.wantReuse {
		t.Fatalf("actual reuseLiveGrant = %+v, %v, %v; want reused=%v", r, ok, err, f.wantReuse)
	}
	if ok && (r.ID != f.requestID || r.GrantID == nil || *r.GrantID != f.grantID) {
		t.Fatalf("reused %+v, want request=%s grant=%s", r, f.requestID, f.grantID)
	}
	if !f.wantReuse && !f.ending && (len(trace.sent) != 1 || trace.sent[0].rows == 0) {
		t.Fatalf("non-matching grant lookup must read a live candidate and run no further SQL: %+v", trace.sent)
	}
	if ok {
		verifier := &Machine{Store: verification}
		want, err := verifier.Get(t.Context(), f.requestID)
		if err != nil || !reflect.DeepEqual(r, want) {
			t.Fatalf("preloaded reuse response=%+v Get=%+v err=%v", r, want, err)
		}
	}
	if f.rejectedGrant != "" {
		lines := chainLines(t, capture)
		if len(lines) != 1 || lines[0]["grant"] != f.rejectedGrant {
			t.Fatalf("rejected-newest chain lines=%v, want only %s", lines, f.rejectedGrant)
		}
	}
	if f.ending {
		if by, audits := endedForGood(t, &Machine{Store: verification}, f.grantID); by != GrantEndedActor || audits != 1 {
			t.Fatalf("actual ending revoked_by=%q audits=%d; want %s and exactly one committed audit", by, audits, GrantEndedActor)
		}
		var updates, audits int
		for _, e := range trace.sent {
			sql := strings.ToLower(strings.TrimSpace(e.statement.SQL))
			if strings.HasPrefix(sql, "update grants ") {
				updates++
				if nodes := explaintest.Nodes(t, e.envelope.Plan); nodes[0].Rows != 1 || e.rows != 1 {
					t.Fatalf("ending UPDATE measured rows=%v actual rows=%d, want one each", nodes[0].Rows, e.rows)
				}
			}
			if strings.HasPrefix(sql, "insert into audit ") {
				audits++
			}
		}
		if updates != 1 || audits != 1 {
			t.Fatalf("ending trace updates=%d audit inserts=%d, want one each", updates, audits)
		}
	}
	return trace
}

func runReusePlanCases(t *testing.T, st *store.Store, history int) {
	t.Helper()
	for _, name := range reusePlanCases {
		t.Run(name, func(t *testing.T) {
			for _, mode := range reusePlanModes {
				t.Run(mode.name, func(t *testing.T) {
					trace := measureReusePlanCall(t, st, name, mode, history, false)
					requireReuseCallBelowFifty(t, trace.total(t))
				})
			}
		})
	}
}

// This runs the identical tracer and authentic branch fixtures as the large
// bound test, without its historical population. It proves the measurement
// mechanism and branch coverage, not the million-grant bound or its control.
func TestReuseWholeCallMeasurementSmallFixture(t *testing.T) {
	t.Parallel()
	runReusePlanCases(t, storetest.Open(t), 0)
}

func TestReuseWholeCallDroppedIndexSmallFixture(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	initReuseSeedSequence(t, t.Context(), st.Pool)
	reuseCallControl(t, st)
}

// Cold and later calls use the actual backend, with candidates written through
// another pool. Both mode orders are retained and every cost faces the same
// budget; no inequality between incidental backend-history charges is required.
func TestReuseWholeCallActualBackendHistory(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	for _, name := range reusePlanCases {
		t.Run(name, func(t *testing.T) {
			for _, modes := range [][]string{
				{"force_custom_plan", "force_generic_plan"},
				{"force_generic_plan", "force_custom_plan"},
			} {
				t.Run(modes[0]+"_first", func(t *testing.T) {
					trace := &reuseCallTrace{t: t, mode: modes[0]}
					config := st.Pool.Config()
					config.ConnConfig.Tracer = trace
					config.ConnConfig.RuntimeParams["plan_cache_mode"] = modes[0]
					config.MaxConns, config.MinConns = 1, 0
					pool, err := pgxpool.NewWithConfig(t.Context(), config)
					if err != nil {
						t.Fatal(err)
					}
					defer pool.Close()
					var backend uint32
					for i, mode := range modes {
						t.Run(fmt.Sprintf("prior_calls_%d/%s", i, mode), func(t *testing.T) {
							trace.t, trace.mode, trace.sent, trace.internal = t, mode, nil, 0
							if i > 0 {
								if _, err := pool.Exec(t.Context(), "set plan_cache_mode = "+mode); err != nil {
									t.Fatal(err)
								}
							}
							f := newReusePlanFixture(t, st, name)
							f.machine.Store = &store.Store{Pool: pool}
							f.machine.Chain = NewChainVerifier(f.machine.Store, testAudience, time.Minute, f.machine.Policy)
							traceReuseFixture(t, trace, f, st)
							pid := trace.sent[0].backend
							if i > 0 && pid != backend {
								t.Fatalf("later call changed actual backend: %d/%d", backend, pid)
							}
							backend = pid
							t.Logf("actual backend=%d history=prior_measured_calls_%d fixture_backend=other_pool mode=%s", pid, i, mode)
							requireReuseCallBelowFifty(t, trace.total(t))
						})
					}
				})
			}
		})
	}
}

func TestReuseMeasurementPreservesEndingTransaction(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	// The audit replay must see the real, still-uncommitted UPDATE. A sibling
	// backend or rolling back the actual transaction makes this trigger refuse.
	if _, err := st.Pool.Exec(t.Context(), `
		create function reuse_audit_requires_revocation() returns trigger language plpgsql as $$
		begin
			if new.kind='grant.revoked' and not exists (
				select 1 from grants where id=new.grant_id and revoked_at is not null
			) then
				raise exception 'audit cannot see the actual revocation';
			end if;
			return new;
		end $$;
		create trigger reuse_audit_requires_revocation before insert on audit
			for each row execute function reuse_audit_requires_revocation()`); err != nil {
		t.Fatal(err)
	}
	trace := measureReusePlanCall(t, st, "grant_ending", reusePlanMode{"default_warmed", "auto", 5}, 0, false)
	trace.total(t)
	for _, e := range trace.sent {
		if strings.HasPrefix(e.statement.SQL, "insert into audit ") && e.txBefore != 'T' {
			t.Fatal("audit replay ran outside the real ending transaction")
		}
	}
}

func TestReuseRecorderRejectsUnmarkedBatchAndCopy(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	for _, kind := range []string{"unmarked SQL/Exec", "unmarked SQL/Query", "unmarked SQL/QueryRow", "unmarked SQL/Begin", "unmarked preparation", "batch", "COPY", "measurement failure"} {
		t.Run(kind, func(t *testing.T) {
			trace := &reuseCallTrace{t: t, mode: "auto"}
			config := st.Pool.Config()
			config.ConnConfig.Tracer = trace
			config.MaxConns, config.MinConns = 1, 0
			pool, err := pgxpool.NewWithConfig(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			if _, err := pool.Exec(t.Context(), "create temporary table reuse_copy_probe (n int)"); err != nil {
				t.Fatal(err)
			}
			trace.armed = true
			ctx := t.Context()
			switch kind {
			case "unmarked SQL/Exec":
				_, err = pool.Exec(ctx, "select 1")
			case "unmarked SQL/Query":
				var rows pgx.Rows
				rows, err = pool.Query(ctx, "select 1")
				if rows != nil {
					rows.Close()
				}
			case "unmarked SQL/QueryRow", "measurement failure":
				if kind == "measurement failure" {
					trace.mode = "invalid"
					ctx = context.WithValue(ctx, reuseCallKey{}, trace)
				}
				var n int
				err = pool.QueryRow(ctx, "select 1").Scan(&n)
			case "unmarked SQL/Begin":
				var tx pgx.Tx
				tx, err = pool.Begin(ctx)
				if tx != nil {
					_ = tx.Rollback(ctx)
				}
			case "unmarked preparation":
				conn, acquireErr := pool.Acquire(ctx)
				if acquireErr != nil {
					t.Fatal(acquireErr)
				}
				_, err = conn.Conn().Prepare(ctx, "unmarked_probe", "select 1")
				conn.Release()
			case "batch":
				batch := &pgx.Batch{}
				batch.Queue("select 1")
				err = pool.SendBatch(ctx, batch).Close()
			case "COPY":
				_, err = pool.CopyFrom(ctx, pgx.Identifier{"reuse_copy_probe"}, []string{"n"}, pgx.CopyFromRows([][]any{{1}}))
			}
			trace.armed = false
			want, _, _ := strings.Cut(kind, "/")
			if kind == "measurement failure" {
				want = "unknown prepared plan mode"
			}
			if err == nil || trace.err == nil || !strings.Contains(trace.err.Error(), want) {
				t.Fatalf("unaccounted %s was not refused: call=%v recorder=%v", kind, err, trace.err)
			}
			if _, err := pool.Exec(t.Context(), "select 1"); err != nil {
				t.Fatalf("pool cannot execute after recorder refusal: %v", err)
			}
			// A refused BEGIN can destroy its connection asynchronously.
			// Close must finish before checking that no acquisition remains.
			pool.Close()
			if pool.Stat().AcquiredConns() != 0 {
				t.Fatal("refused call left a pool connection acquired")
			}
			t.Logf("refused %s: %v; pool reuse and Close completed; acquired connections=0", kind, trace.err)
		})
	}
}

func TestReuseRecorderRetainsRepeatedStatements(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	_, holder, _, _ := newAppFixtureOn(t, st)
	trace := &reuseCallTrace{t: t, mode: "auto"}
	config := st.Pool.Config()
	config.ConnConfig.Tracer = trace
	config.MaxConns, config.MinConns = 1, 0
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	trace.armed = true
	ctx := context.WithValue(t.Context(), reuseCallKey{}, trace)
	for range 2 {
		var id string
		if err := pool.QueryRow(ctx, "select id::text from enrollments where id=$1", holder).Scan(&id); err != nil || id != holder {
			t.Fatalf("repeated actual statement id=%s err=%v", id, err)
		}
	}
	trace.armed = false
	if len(trace.sent) != 2 || trace.sent[0].statement.SQL != trace.sent[1].statement.SQL {
		t.Fatal("recorder lost the repeated statement")
	}
	if total := trace.total(t); trace.sent[0].envelope.SharedBlocks() <= 0 || trace.sent[1].envelope.SharedBlocks() <= 0 ||
		total != trace.sent[0].envelope.SharedBlocks()+trace.sent[1].envelope.SharedBlocks() {
		t.Fatalf("repeated envelopes were not both charged: total=%.0f", total)
	}
}

// Preloading must not validate unrelated or unexamined rows, or move kind
// decoding ahead of the restricted-member end. The selected candidate still
// rejects malformed kind data instead of skipping its validation.
func TestReusePreloadedKindsKeepCandidateValidationOrder(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"unrelated", "older_unexamined", "restricted", "selected"} {
		t.Run(name, func(t *testing.T) {
			m, holder, key, approver := newFixture(t)
			current, err := m.Create(t.Context(), holder, signRequest(t, m, key, "reuse kind order", "AUTO_TOKEN"), "")
			if err != nil || current.GrantID == nil {
				t.Fatalf("create current grant: %+v %v", current, err)
			}
			altered := current.ID
			switch name {
			case "unrelated":
				other, _ := approvedGrant(t, m, testAudience, holder, key, approver, "DEEL_API_KEY")
				altered = other.ID
			case "older_unexamined":
				earlier, earlierKey := newEnrollment(t, m.Store, "session", "kind-order-"+t.Name(), new(fixtureOperator), nil)
				other, err := m.Create(t.Context(), earlier, signRequest(t, m, earlierKey, "older kind order", "AUTO_TOKEN"), "")
				if err != nil || other.GrantID == nil {
					t.Fatalf("create older grant: %+v %v", other, err)
				}
				moveSession(t, m, earlier, holder)
				if _, err := m.Store.Pool.Exec(t.Context(), `update grants set created_at=(select created_at from grants where id=$2)-interval '1 minute' where id=$1`, *other.GrantID, *current.GrantID); err != nil {
					t.Fatal(err)
				}
				altered = other.ID
			}
			if _, err := m.Store.Pool.Exec(t.Context(), `update request_secrets set airlock_kind='{"hosts":false}'::jsonb where request_id=$1`, altered); err != nil {
				t.Fatal(err)
			}
			enrollment, err := m.enrollment(t.Context(), holder)
			if err != nil {
				t.Fatal(err)
			}
			enrollment.Restricted = name == "restricted"
			got, ok, err := m.reuseLiveGrant(t.Context(), enrollment, []string{"AUTO_TOKEN"}, current.LifetimeSeconds, m.Policy.Get(), record.Target{}, projectFacts{}, nil)
			switch name {
			case "selected":
				if err == nil || !strings.Contains(err.Error(), "decode request_secrets.airlock_kind") || ok {
					t.Fatalf("selected malformed kind: request=%+v reused=%t err=%v", got, ok, err)
				}
			case "restricted":
				if err != nil || ok {
					t.Fatalf("restricted grant: request=%+v reused=%t err=%v", got, ok, err)
				}
				if by, audits := endedForGood(t, m, *current.GrantID); by != GrantEndedActor || audits != 1 {
					t.Fatalf("restricted grant was not ended exactly once: actor=%q audits=%d", by, audits)
				}
			default:
				if err != nil || !ok || got.GrantID == nil || *got.GrantID != *current.GrantID {
					t.Fatalf("unexamined malformed kind blocked valid grant: request=%+v reused=%t err=%v", got, ok, err)
				}
			}
		})
	}
}

func reuseCallControl(t *testing.T, st *store.Store) {
	t.Helper()
	for _, mode := range reusePlanModes {
		t.Run(fmt.Sprintf("dropped_grants_index/%s", mode.name), func(t *testing.T) {
			trace := measureReusePlanCall(t, st, "lookup_only", mode, 10000, true)
			total := trace.total(t)
			var plans []json.RawMessage
			for _, e := range trace.sent {
				if !e.control {
					plans = append(plans, e.envelope.Raw)
				}
			}
			raw, err := json.Marshal(plans)
			if err != nil {
				t.Fatal(err)
			}
			explaintest.RequireControlFails(t, "whole-call reuse block bound", "dropped grants index", "an indexed read from a history scan", raw,
				func(tb testing.TB) { requireReuseCallBelowFifty(tb, total) })
		})
	}
}
