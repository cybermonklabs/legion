//go:build hotreadsprocess

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Immutable launcher records get their final expiry at insertion. The manifest
// keeps actual source/anchor reads separate from the old launchers' recipe intent.
// Exactly five source rows differ from that recipe, before checkpoint or scales.
type pageAccountingHorizonRow struct {
	ID                                 string
	State                              string
	CreatedAt                          time.Time
	Deadline, Judge, Decided, Launcher *time.Time
	Anchors                            json.RawMessage
}

func (s *pageAccountingSuite) widenCorpusHorizons(t *testing.T) {
	t.Helper()
	membershipSQL(t, s.db, `insert into credential_requests(id,body,kind,approver,created_at,expires_at)select encode(sha256(('page-unverifiable-'||i)::bytea),'hex'),'unverifiable','launcher_credential','alice@example.com',now()+interval '1 second',now()+case when i<4 then interval '12 hours'else interval '-1 hour'end from generate_series(1,5)i`)
	ids := append([]string{}, s.visible[7:9]...)
	for i := 1; i <= 3; i++ {
		var id string
		if err := s.db.QueryRow(t.Context(), `select encode(sha256(('page-unverifiable-'||$1::text)::bytea),'hex')`, fmt.Sprint(i)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	read := func() []pageAccountingHorizonRow {
		rows, err := s.db.Query(t.Context(), `select cr.id,coalesce(r.state,''),cr.created_at,r.pending_expires_at,r.judge_until,r.decided_at,case when cr.kind='launcher_credential' then cr.expires_at end,
 jsonb_build_object('stored',to_jsonb(a),'derived',to_jsonb(d)) from unnest($1::text[])with ordinality k(id,n) join credential_requests cr using(id) left join requests r on r.record_id=cr.id left join pending_memberships a on a.record_id=cr.id cross join lateral pending_membership_derive(array[cr.id]) d order by k.n`, ids)
		if err != nil {
			t.Fatal(err)
		}
		result, err := pgx.CollectRows(rows, pgx.RowToStructByPos[pageAccountingHorizonRow])
		if err != nil || len(result) != 5 {
			t.Fatal("horizon manifest must contain exactly five source rows: ", err)
		}
		return result
	}
	before := read()
	membershipSQL(t, s.db, `update requests set pending_expires_at=pending_expires_at+interval '11 hours' where record_id=$1;
update requests set judge_until=judge_until+interval '10 hours' where record_id=$2`, pgx.QueryExecModeSimpleProtocol, s.visible[7], s.visible[8])
	after := read()
	var at time.Time
	if err := s.db.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	var earliest time.Time
	launcherIntent := make([]map[string]any, 0, 3)
	for i, row := range after {
		if row.ID != before[i].ID || row.State != before[i].State || !row.CreatedAt.Equal(before[i].CreatedAt) {
			t.Fatal("horizon manifest changed source identities, states or creation timestamps")
		}
		for _, boundary := range []*time.Time{row.Deadline, row.Judge, row.Launcher} {
			if boundary != nil && boundary.After(at) && (earliest.IsZero() || boundary.Before(earliest)) {
				earliest = *boundary
			}
		}
		if i == 0 && (row.Deadline == nil || row.Decided == nil || !row.Decided.Before(*row.Deadline) || row.Deadline.Sub(*before[i].Deadline) != 11*time.Hour) {
			t.Fatal("cancelled horizon lost decided_at < pending_expires_at or its twelve-hour creation horizon")
		}
		if i == 1 && (row.Judge == nil || row.Deadline == nil || !row.Judge.Before(*row.Deadline) || !row.Deadline.Equal(*before[i].Deadline) || row.Judge.Sub(*before[i].Judge) != 10*time.Hour) {
			t.Fatal("judge horizon lost judge_until < pending_expires_at or its eleven-hour creation horizon")
		}
		if i >= 2 {
			// Both expressions used the same insertion-time now(). This is
			// recipe intent, not an observed former immutable source value.
			insertNow := row.CreatedAt.Add(-time.Second)
			oldExpiry := insertNow.Add(time.Hour)
			if row.Launcher == nil || before[i].Launcher == nil || !row.Launcher.Equal(*before[i].Launcher) || row.Launcher.Sub(oldExpiry) != 11*time.Hour || !row.Launcher.Equal(insertNow.Add(12*time.Hour)) {
				t.Fatal("launcher initial expiry is not twelve hours or changed after insertion")
			}
			launcherIntent = append(launcherIntent, map[string]any{"id": row.ID, "insert_now_from_created_at": insertNow, "old_intended_expires_at": oldExpiry})
		}
	}
	var pendingInterval bool
	if err := s.db.QueryRow(t.Context(), `select pending is not null and not isempty(pending) and lower(pending)=$2 and upper(pending)=$3 from pending_membership_derive(array[$1::text])`, after[1].ID, after[1].Judge, after[1].Deadline).Scan(&pendingInterval); err != nil || !pendingInterval {
		t.Fatal("held-then-pending derived interval was lost")
	}
	manifest := map[string]any{"kind": "corpus-horizon-manifest", "rows": 5, "before": before, "after": after, "observed_at": at, "earliest_future_window": earliest, "judge_before_deadline": true, "decision_before_deadline": true, "held_then_pending": pendingInterval, "bulk_fixture_delta": false, "selection_credit": false, "paired_comparison": "apply this same creation recipe to both sides or prove these five rows outside every credited range"}
	manifest["before_provenance"] = "actual source and anchor reads after launcher insertion, before the two mutable request horizon updates; launcher expiry is already final"
	manifest["launcher_old_recipe_intent"] = map[string]any{"expression": "now() + interval '1 hour'", "creation_context": "initial INSERT uses created_at = now() + interval '1 second'; recover that same now() from the observed created_at", "observed_former_source_values": false, "rows": launcherIntent}
	pendingJSON(t, filepath.Join(s.out, "corpus-horizons.json"), manifest)
	s.e.write(t, manifest)
}

// Every thread, not just the thread-group leader, must have acknowledged the
// signal. An empty task directory or an exited thread is not a positive proof.
func pageAccountingThreads(pid int, stopped bool) (map[string]string, bool, error) {
	tasks, err := os.ReadDir(fmt.Sprintf("/proc/%d/task", pid))
	if err != nil {
		return nil, false, err
	}
	states := make(map[string]string, len(tasks))
	ok := len(tasks) > 0
	for _, task := range tasks {
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%s/stat", pid, task.Name()))
		if err != nil {
			return states, false, err
		}
		end := strings.LastIndexByte(string(raw), ')')
		if end < 0 {
			return states, false, fmt.Errorf("invalid owned thread stat")
		}
		fields := strings.Fields(string(raw[end+1:]))
		if len(fields) < 1 {
			return states, false, fmt.Errorf("empty owned thread stat")
		}
		state := fields[0]
		states[task.Name()] = state
		isStopped := state == "T" || state == "t"
		ok = ok && isStopped == stopped && state != "Z" && state != "X"
	}
	return states, ok, nil
}

type pageAccountingPause struct {
	peer           *os.Process
	started        time.Time
	stoppedChecks  []map[string]string
	resumedThreads map[string]string
}

// Register this before SIGSTOP. The peer's SIGTERM cleanup was registered at
// start; testing runs this later registration first even after cancellation.
func (s *pageAccountingSuite) preparePause(t *testing.T) *pageAccountingPause {
	t.Helper()
	p := &pageAccountingPause{peer: s.broker.Cmd.Process}
	t.Cleanup(func() { p.resume(t) })
	return p
}

func (p *pageAccountingPause) resume(t *testing.T) {
	t.Helper()
	if err := p.peer.Signal(syscall.SIGCONT); err != nil {
		if err != os.ErrProcessDone {
			t.Error("resume owned setup peer: ", err)
		}
		return
	}
	p.resumedThreads = testwait.Until(t, "every owned peer thread resumed", func() (map[string]string, bool) {
		states, ok, err := pageAccountingThreads(p.peer.Pid, false)
		if err != nil {
			t.Fatal("inspect resumed owned peer: ", err)
		}
		return states, ok
	})
}

func (p *pageAccountingPause) stop(t *testing.T, ctx context.Context) func() bool {
	t.Helper()
	resumeOnCancel := context.AfterFunc(ctx, func() { _ = p.peer.Signal(syscall.SIGCONT) })
	t.Cleanup(func() { resumeOnCancel() })
	p.started = time.Now()
	if err := p.peer.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal("stop owned setup peer: ", err)
	}
	for range 2 {
		states := testwait.Until(t, "every owned peer thread stopped", func() (map[string]string, bool) {
			if ctx.Err() != nil {
				t.Fatal("setup stop exceeded its real pause window")
			}
			states, ok, err := pageAccountingThreads(p.peer.Pid, true)
			if err != nil {
				t.Fatal("inspect stopped owned peer: ", err)
			}
			return states, ok
		})
		p.stoppedChecks = append(p.stoppedChecks, states)
	}
	return resumeOnCancel
}

// This predicate never sends a query on a peer connection. In particular,
// SIGSTOP cannot stand in for ReadyForQuery or for committed idle SQL state.
func pageAccountingQuiescent(ctx context.Context, db *pgx.Conn, c pgrelay.Capture, noncePID uint32) (map[string]any, error) {
	if c.Version != 1 || c.Through == 0 || len(c.Issues) != 0 {
		return nil, pageAccountingRefuse("setup_quiescence_ledger", "missing ledger or capture issues")
	}
	closed := map[uint64]bool{}
	for _, end := range c.ClosedConnections {
		closed[end.Connection] = true
	}
	last := map[uint64]pgrelay.Execution{}
	connections := map[uint64]uint32{}
	for _, f := range c.Frames {
		if !closed[f.Connection] {
			connections[f.Connection] = f.PID
		}
	}
	for connection, pid := range connections {
		if pid == noncePID {
			delete(connections, connection)
		}
	}
	for _, x := range c.Executions {
		if closed[x.Connection] || x.PID == noncePID {
			continue
		}
		if x.Ready == 0 {
			return map[string]any{"unanswered_execution": x}, pageAccountingRefuse("setup_quiescence_execution", "peer backend %d has unanswered execution %d", x.PID, x.ID)
		}
		if x.Ready > last[x.Connection].Ready {
			last[x.Connection] = x
		}
	}
	pids := []uint32{}
	for connection, pid := range connections {
		x, ok := last[connection]
		if !ok || pid == 0 || x.PID != pid || x.Status != 'I' || x.Ready > c.Through {
			return nil, pageAccountingRefuse("setup_quiescence_status", "connection %d has no completed idle execution", connection)
		}
		pids = append(pids, pid)
	}
	if len(pids) == 0 {
		return nil, pageAccountingRefuse("setup_quiescence_backends", "no accounted peer backend")
	}
	type backend struct {
		PID              uint32
		App, State, Kind string
		Xact             *time.Time
	}
	rows, err := db.Query(ctx, `select pid,application_name,coalesce(state,''),backend_type,xact_start from pg_stat_activity where datname=current_database() and pid<>pg_backend_pid() and pid<>$1 order by pid`, noncePID)
	if err != nil {
		return nil, err
	}
	backends, err := pgx.CollectRows(rows, pgx.RowToStructByPos[backend])
	if err != nil {
		return nil, err
	}
	if len(backends) != len(pids) {
		return nil, pageAccountingRefuse("setup_quiescence_backends", "backend/ledger population differs: %d/%d", len(backends), len(pids))
	}
	for _, b := range backends {
		if b.Kind != "client backend" || b.App != "page-accounting-reader" || b.State != "idle" || b.Xact != nil || !slices.Contains(pids, b.PID) {
			return nil, pageAccountingRefuse("setup_quiescence_backends", "unaccounted or nonidle backend %d (%s, %s, %s)", b.PID, b.App, b.State, b.Kind)
		}
	}
	return map[string]any{"through": c.Through, "peer_connections": connections, "backends": backends, "issues": c.Issues}, nil
}

func (s *pageAccountingSuite) stageEpoch(t *testing.T) { s.handoffEpoch(t, 0) }

// hold is used only by the real-PG forced-tick control. Product time continues
// to pass; neither the database clock nor a lease timestamp is shifted here.
func (s *pageAccountingSuite) handoffEpoch(t *testing.T, hold time.Duration) {
	t.Helper()
	p := s.preparePause(t)
	defer p.resume(t) // Installed before the stop, also for Fatal/Goexit.
	reason, complete := "setup_stop", false
	var pauseContext context.Context
	defer func() {
		if !complete {
			if pauseContext != nil && pauseContext.Err() == context.DeadlineExceeded && reason == "setup_staging" {
				reason = "setup_duration"
			}
			_ = p.peer.Signal(syscall.SIGCONT)
			s.releaseGuard(t)
			s.epoch = nil
			s.e.fail(t, reason, "setup handoff refused before any measured call")
		}
	}()
	var beat, dbNow time.Time
	var threshold float64
	var servingProcess string
	if err := s.db.QueryRow(t.Context(), `select process,last_serving_at,extract(epoch from not_serving_after)::float8,clock_timestamp() from broker_serving order by last_serving_at desc limit 1`).Scan(&servingProcess, &beat, &threshold, &dbNow); err != nil {
		t.Fatal(err)
	}
	interval := 60 * time.Second // The peer's unchanged BROKER_SWEEP_SECONDS.
	pauseBudget := time.Duration(threshold*float64(time.Second)) - interval - dbNow.Sub(beat)
	if pauseBudget <= 0 {
		reason = "setup_duration"
		t.Fatal("no real serving-clock pause margin")
	}
	ctx, cancel := context.WithTimeout(testwait.Context(t), pauseBudget)
	pauseContext = ctx
	defer cancel()
	// Cancellation or a staging deadline resumes the process even if SQL is
	// still returning its cancellation. No measured work may follow that path.
	resumeOnCancel := p.stop(t, ctx)
	defer resumeOnCancel()
	reason = "setup_quiescence"
	first := s.relay.Snapshot()
	quiet, err := pageAccountingQuiescent(ctx, s.db, first, s.nonce.PgConn().PID())
	if err != nil {
		s.e.check(t, err)
		t.Fatal(err)
	}
	second := s.relay.Snapshot()
	if second.Through != first.Through {
		t.Fatal("relay Through did not settle while peer was stopped")
	}
	quietAgain, err := pageAccountingQuiescent(ctx, s.db, second, s.nonce.PgConn().PID())
	if err != nil {
		s.e.check(t, err)
		t.Fatal(err)
	}
	// The cumulative log may already hold a boot give-back for the copied
	// serving row; staging then restores the intended leases. The stopped,
	// positively quiescent peer bounds the setup window from here. A line it
	// had not yet written or the copier had not yet drained counts as new: the
	// window fails closed. It claims no lifetime absence of give-backs.
	const giveBack = "gave back the time"
	baselineLog := s.broker.Log()
	baselineGiveBacks := strings.Count(baselineLog, giveBack)
	reason = "setup_nonce_isolation"
	m1, m2 := "select 'setup-M1-"+rand.Text()+"'", "select 'setup-M2-"+rand.Text()+"'"
	if _, err := s.nonce.Exec(ctx, m1); err != nil {
		t.Fatal(err)
	}
	reason = "setup_staging"
	epoch, staged := s.stagePopulation(t, ctx)
	reason = "setup_guard_coverage"
	guard := s.acquireGuard(t, ctx, epoch)
	if hold > 0 {
		remaining := hold - time.Since(p.started)
		if remaining > 0 {
			testwait.Span(t, remaining, "the stopped peer must miss an actual sixty-second sweep tick; no state read can advance its real timer")
		}
	}
	reason = "setup_duration"
	if ctx.Err() != nil || time.Since(p.started)+interval >= time.Duration(threshold*float64(time.Second)) {
		t.Fatal("staging exceeded the real serving-clock pause bound")
	}
	reason = "setup_nonce_isolation"
	if _, err := s.nonce.Exec(ctx, m2); err != nil {
		t.Fatal(err)
	}
	capture := s.relay.Snapshot()
	window, err := capture.Window(m1, m2)
	if err != nil {
		t.Fatal(err)
	}
	s.setupM2 = 0
	for _, x := range capture.Executions {
		if x.SQL == m2 {
			s.setupM2 = x.Ready
		}
	}
	if s.setupM2 == 0 {
		t.Fatal("setup M2 has no completed ReadyForQuery")
	}
	for _, frame := range window.Frames {
		if frame.Direction == "client" && frame.PID != s.nonce.PgConn().PID() {
			t.Fatal("peer sent a client frame across setup M1/M2")
		}
	}
	reason = "setup_resume"
	// Quiescence excludes previously sent beats. This observer timestamp,
	// taken before SIGCONT, brackets every beat the resumed peer can issue.
	var resumedAt time.Time
	if err := s.db.QueryRow(ctx, `select clock_timestamp()`).Scan(&resumedAt); err != nil {
		t.Fatal(err)
	}
	p.resume(t)
	paused := time.Since(p.started)
	reason = "setup_post_resume_beat"
	var next time.Time
	testwait.Until(t, "committed serving beat after setup resume", func() (time.Time, bool) {
		if ctx.Err() != nil {
			t.Fatal("post-resume beat exceeded setup serving window")
		}
		err := s.db.QueryRow(ctx, `select last_serving_at from broker_serving where process=$1`, servingProcess).Scan(&next)
		return next, err == nil && next.After(resumedAt)
	})
	reason = "setup_duration"
	if paused+interval >= time.Duration(threshold*float64(time.Second)) {
		t.Fatal("pause plus one sweep interval reached not_serving_after")
	}
	reason = "setup_give_back"
	finalLog := s.broker.Log()
	finalGiveBacks := strings.Count(finalLog, giveBack)
	appendOnly := strings.HasPrefix(finalLog, baselineLog)
	s.e.write(t, map[string]any{"kind": "setup-give-back-window", "configuration": s.configuration, "scale": s.scale, "window": "stopped quiescent peer through first committed post-resume beat", "baseline": baselineGiveBacks, "final": finalGiveBacks, "new": finalGiveBacks - baselineGiveBacks, "baseline_log_bytes": len(baselineLog), "final_log_bytes": len(finalLog), "append_only": appendOnly})
	if !appendOnly {
		t.Fatal("peer log shrank or changed across the setup window")
	}
	if finalGiveBacks != baselineGiveBacks {
		t.Fatal("setup caused new serving-clock outage compensation")
	}
	reason = "setup_lease_drift"
	got, err := pageAccountingReadWitness(ctx, s.db)
	if err != nil {
		t.Fatal(err)
	}
	if got["enrollments"] != epoch.Intended["enrollments"] {
		t.Fatal("lease/cohort changed across setup resume")
	}
	s.epoch = epoch
	reason = "setup_intended_state_drift"
	if _, ok := s.observeEpoch(t, "after-setup-handoff"); !ok {
		t.Fatal("setup handoff did not preserve intended state")
	}
	// Durable evidence and physical reads follow locks and resumption, never
	// widening the previously unguarded commit-to-lock interval.
	staged["state"] = s.physicalState(t)
	s.e.write(t, staged)
	guard["physical_after"] = s.physicalState(t)
	s.e.write(t, guard)
	pendingJSON(t, filepath.Join(s.out, "setup-"+s.scale+"-"+s.configuration+"-wire.json"), capture)
	s.e.write(t, map[string]any{"kind": "setup-handoff", "configuration": s.configuration, "scale": s.scale, "quiescence": quiet, "quiescence_recheck": quietAgain, "stopped_thread_checks": p.stoppedChecks, "resumed_threads": p.resumedThreads, "m1": m1, "m2": m2, "m2_start": window.WindowEnd, "m2_ready": s.setupM2, "peer_client_frames": 0, "pause_seconds": paused.Seconds(), "sweep_seconds": interval.Seconds(), "not_serving_after_seconds": threshold, "previous_beat": beat, "beat_age_at_setup_seconds": dbNow.Sub(beat).Seconds(), "resume_at": resumedAt, "post_resume_beat": next, "give_back_baseline": baselineGiveBacks, "give_back_final": finalGiveBacks, "give_back_new": 0, "lease_equal": true, "forced_hold_seconds": hold.Seconds()})
	complete = true
}
