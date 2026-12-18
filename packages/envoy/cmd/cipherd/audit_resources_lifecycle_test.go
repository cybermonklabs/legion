//go:build multiprocess

package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/testwait"
)

type resourceBackendState struct {
	Present            bool
	State, Wait, Query string
	XID                *string
	TempFiles          int
}

func resourceBackend(t *testing.T, ctx context.Context, r *resourceRig, pid uint32) resourceBackendState {
	t.Helper()
	var s resourceBackendState
	err := r.admin.QueryRow(ctx, `select state,coalesce(wait_event,''),query,backend_xid::text from pg_stat_activity where pid=$1`, int32(pid)).Scan(&s.State, &s.Wait, &s.Query, &s.XID)
	if err == nil {
		s.Present = true
	} else if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	// Match only this backend's file names, not unrelated fixture backends sharing the service.
	if err := r.admin.QueryRow(ctx, `select count(*) from pg_ls_tmpdir() where name like $1`, "pgsql_tmp"+strconv.FormatUint(uint64(pid), 10)+".%").Scan(&s.TempFiles); err != nil {
		t.Fatal(err)
	}
	return s
}
func resourceCursorID(t *testing.T, r *resourceRig, pid auditPublished) int64 {
	t.Helper()
	var id int64
	if err := r.admin.QueryRow(r.ctx, `select last_id from audit_export_cursor where source_generation=$1`, pid.Cursor.Generation.String()).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
func resourceWaitClean(t *testing.T, r *resourceRig, pid uint32, bound time.Duration) (bool, time.Duration, resourceBackendState) {
	t.Helper()
	start := time.Now()
	var state resourceBackendState
	ok := testwait.Holds(bound, 100*time.Millisecond, func() bool {
		state = resourceBackend(t, r.ctx, r, pid)
		return (!state.Present || state.State == "idle") && state.TempFiles == 0
	})
	return ok, time.Since(start), state
}

func runResourceSourceFailures(t *testing.T, in auditInputs, e *auditEvidence, selected map[string]bool, suite *resourceSuite) {
	r := newResourceRig(t, in, e, suite)
	// The serving reader and its warm round feed source-error-no-progress and
	// native-cancellation-observed. uncertain-connection-discarded is judged by the tested
	// source's own store test against r.dsn, which needs neither.
	if selected["source-error-no-progress"] || selected["native-cancellation-observed"] {
		r.start()
		r.warm()
	}
	if selected["source-error-no-progress"] {
		// More than the classification buffer remains after the first confirmed fragments. The native
		// error lands in a subsequent fill of the per-row portal, while the logical row is
		// unfinished: the huge row left its run before any of its fragments.
		f := auditFixture{Name: "source-failure", Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("huge", fixtureString(auditFixturePart{"z", 20 << 20})), fixtureMember("candidate", auditRewindValue()))}
		stageAuditFixtures(t, r.ctx, r.admin, f)
		p := publishAuditFixture(t, r.ctx, r.admin, f.Name)
		before := resourceCursorID(t, r, p)
		errorsBefore := r.failedRounds(0)
		var injected atomic.Bool
		var badPID atomic.Uint32
		stop := r.relays[0].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
			if q := sourceSQL(s.SQL); strings.HasPrefix(q, "fetch ") && strings.HasSuffix(q, " from "+auditFillCursor) && resourceHasRow(r.stands[0], p, "part-0") && !injected.Swap(true) {
				badPID.Store(s.PID)
				return pgrelay.Steering{Fail: &pgrelay.Fault{Code: pgrelay.FaultCode, Message: "audit resource source fault"}}
			}
			return pgrelay.Steering{}
		})
		// The first failed round after the steering is the one the fault must have caused; a
		// different first error is a substitute outcome, not this fault's.
		_ = testwait.Holds(testwait.Bounded(t, 3*time.Minute, time.Second), 100*time.Millisecond, func() bool { return resourceSourceError(r.brokers[0], errorsBefore) != "" })
		stop()
		sourceErr := resourceSourceError(r.brokers[0], errorsBefore)
		after := resourceCursorID(t, r, p)
		manifest := resourceHasRow(r.stands[0], p, "manifest.json")
		clean, lifetime, state := false, time.Duration(0), resourceBackendState{}
		if badPID.Load() != 0 {
			clean, lifetime, state = resourceWaitClean(t, r, badPID.Load(), 5100*time.Millisecond)
		}
		status, why := resourceSourceFaultVerdict(injected.Load(), sourceErr, after == before, manifest, clean)
		resourceRecord(e, selected, "source-error-no-progress", "injected-error-after-confirmed-part", status, why, "the injected operational error leaves no manifest, progress or open source transaction", map[string]any{"injected": injected.Load(), "injected_error_observed": strings.Contains(sourceErr, pgrelay.FaultCode), "source_error": sourceErr != "", "source_error_class": auditRoundErrorClass(sourceErr), "cursor_unchanged": after == before, "manifest": manifest, "clean": clean, "cleanup_ms": lifetime.Milliseconds(), "backend_present": state.Present})
		// Retry under the same serving process and immutable source, using the already confirmed parts.
		// The normal 60-second round is not replaced by a test interval. The retry's own baseline
		// starts after the fault's failed round, which must not end the retry's wait.
		key, holder, waited := r.awaitRow(0, p, r.failedRounds(0))
		same := false
		if waited == auditPass {
			same, _ = compareResourceReference(t, f, p, r.stands[holder], key)
		}
		// A retry is this fault's recovery only after the fault itself was observed, and only a
		// reader whose state is known decides it.
		switch {
		case status == auditUnknown:
		case waited == auditUnknown:
			status, why = auditUnknown, "the reader's log stream ended and docker could not say whether its container stopped"
		default:
			status, why = resourceGate(true, "", waited == auditPass && same)
		}
		resourceRecord(e, selected, "source-error-no-progress", "immutable-source-retry", status, why, "normal retry completes the identical reference from the database without files", map[string]any{"complete": waited == auditPass, "reference_equal": same, "failed_round_classes": auditFailedRoundClasses(r.brokers[0].Log(), errorsBefore)})
	}
	if selected["native-cancellation-observed"] {
		runResourceCancellation(t, r, e, selected)
	}
	if selected["uncertain-connection-discarded"] {
		address, err := auditDirectPGAddress(t)
		if err != nil {
			resourceUnknown(e, selected, "uncertain-connection-discarded", "contained-store-prerequisite", "actual direct PostgreSQL service IP: "+err.Error())
			return
		}
		name := "TestAuditProjectionResumedFetchCleanupBeforeStoreClose"
		status, observed := runtimeTargetTests(t, filepath.Join(in.source, "packages", "envoy"), "./internal/cipher/store", []string{name}, map[string][]string{name: {"uncertain-connection-discarded:"}}, nil, containedOptions{Env: []string{"BROKER_TEST_DATABASE_URL=" + r.dsn, "AUDIT_RESOURCE_PG_ADDR=" + address}, Name: "resource-cleanup"})
		if observed["resource_scenario_complete"] != true || status == auditUnknown {
			resourceUnknown(e, selected, "uncertain-connection-discarded", "before-outer-store-close", "contained target lacked complete actual cancellation/disposition evidence")
		} else {
			resourceJudge(e, selected, "uncertain-connection-discarded", "before-outer-store-close", status == auditPass, "confirmed-rollback reuse and uncertain-ack discard observed before Store.Close in the tested source", observed)
		}
	}
}

func runResourceCancellation(t *testing.T, r *resourceRig, e *auditEvidence, selected map[string]bool) {
	f := auditFixture{Name: "native-cancel", Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("huge", fixtureString(auditFixturePart{"n", 16 << 20})))}
	stageAuditFixtures(t, r.ctx, r.admin, f)
	p := publishAuditFixture(t, r.ctx, r.admin, f.Name)
	var target atomic.Uint32
	var fillMu sync.Mutex
	afterHeader := map[int]bool{}
	var chosen bool
	release := make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	stop := r.relays[0].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		q := sourceSQL(s.SQL)
		fillMu.Lock()
		defer fillMu.Unlock()
		if strings.HasPrefix(q, "declare audit_projection_v1 ") {
			afterHeader[s.Conn] = false
		}
		if q == "fetch absolute 1 from audit_projection_v1" {
			afterHeader[s.Conn] = true
		}
		if afterHeader[s.Conn] && strings.HasPrefix(q, "fetch forward ") {
			afterHeader[s.Conn] = false
			// Only a resumed fill's first span FETCH inside the huge scalar carries 16 full pieces.
			if !chosen && q == "fetch forward 16 from audit_projection_v1" && resourceHasRow(r.stands[0], p, "part-0") {
				chosen = true
				target.Store(s.PID)
				return pgrelay.Steering{HoldAnswer: release}
			}
		}
		return pgrelay.Steering{}
	})
	defer stop()
	// The export round is normal scheduling. The two-second barrier window starts only once the
	// relay holds a streamed full DataRow, which keeps the held source inside the 10s premise.
	var held pgrelay.AnswerHold
	entered := testwait.Holds(testwait.Bounded(t, 3*time.Minute, time.Second), 20*time.Millisecond, func() bool {
		pid := target.Load()
		if pid == 0 {
			return false
		}
		for _, h := range r.relays[0].HeldAnswers() {
			if h.PID == pid {
				held = h
				return true
			}
		}
		return false
	})
	var queryStart time.Time
	stable := 0
	reached := entered && testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool {
		var state, wait, query string
		var started time.Time
		if err := r.admin.QueryRow(r.ctx, `select state,coalesce(wait_event,''),query,query_start from pg_stat_activity where pid=$1`, int32(target.Load())).Scan(&state, &wait, &query, &started); err != nil {
			return false
		}
		if state != "active" || wait != "ClientWrite" || query != "fetch forward 16 from audit_projection_v1" {
			stable = 0
			return false
		}
		if started.Equal(queryStart) {
			stable++
		} else {
			queryStart = started
			stable = 1
		}
		return stable >= 2
	})
	barrier := reached && held.RowBytes == 262322 && held.RowsBefore < 15 && !held.SocketError && held.Socket.ReceiveBuffer <= 64<<10 && held.Socket.MSS <= 1400
	if !barrier {
		once.Do(func() { close(release) })
		// The barrier is this case's precondition: without it no cancellation during an active
		// first span FETCH was observed, so nothing about the broker's cancellation is judged.
		resourceRecord(e, selected, "native-cancellation-observed", "real-resumed-fetch-barrier", auditUnknown, "no stable ClientWrite within 2s of a held non-final full span DataRow on a bounded pre-connect socket was observed", "stable actual ClientWrite within 2s of a held non-final full span DataRow on a bounded pre-connect socket", map[string]any{"entered": entered, "reached": reached, "held": held})
		return
	}
	cancelled := time.Now()
	// Only the broker's own shutdown context sends the native cancellation. A relay-injected
	// 57014, pg_cancel_backend, or a separately forged cancel packet is not this proof.
	signalCode := r.brokers[0].SignalTerm(t)
	delivered := testwait.Holds(time.Second, 10*time.Millisecond, func() bool {
		for _, c := range r.relays[0].Cancels() {
			if c.PID == target.Load() && !c.Forwarded.Before(cancelled) && !c.Closed.IsZero() {
				return true
			}
		}
		return false
	})
	var state, wait string
	var stillStart time.Time
	deferred := r.admin.QueryRow(r.ctx, `select state,coalesce(wait_event,''),query_start from pg_stat_activity where pid=$1`, int32(target.Load())).Scan(&state, &wait, &stillStart) == nil && state == "active" && wait == "ClientWrite" && stillStart.Equal(queryStart)
	once.Do(func() { close(release) })
	// PostgreSQL's cancel is best effort (protocol 54.2.8): the held first span FETCH may complete,
	// or end in 57014. Either is valid; the actual outcome is recorded, never assumed.
	fetchOutcome := ""
	fetchEnded := testwait.Holds(max(time.Duration(0), 5100*time.Millisecond-time.Since(cancelled)), 100*time.Millisecond, func() bool {
		fetchOutcome = ""
		for _, s := range r.relays[0].Statements() {
			if s.PID == target.Load() && sourceSQL(s.SQL) == "fetch forward 16 from audit_projection_v1" && s.Start.Before(cancelled) && !s.End.IsZero() {
				fetchOutcome = "sqlstate " + s.Code
				if s.Code == "" && strings.HasPrefix(s.Tag, "FETCH") {
					fetchOutcome = "completed"
				}
			}
		}
		return fetchOutcome != ""
	})
	fetchOK := fetchEnded && (fetchOutcome == "completed" || fetchOutcome == "sqlstate 57014")
	clean, _, last := resourceWaitClean(t, r, target.Load(), max(time.Duration(0), 5100*time.Millisecond-time.Since(cancelled)))
	rollback := false
	for _, s := range r.relays[0].Statements() {
		if s.PID == target.Load() && s.SQL == "rollback" && s.Code == "" && s.Tag == "ROLLBACK" && s.Status == 'I' && s.Ready.After(cancelled) && s.Ready.Sub(cancelled) <= 5*time.Second {
			rollback = true
		}
	}
	manifest := resourceHasRow(r.stands[0], p, "manifest.json")
	resourceJudge(e, selected, "native-cancellation-observed", "real-broker-shutdown", signalCode == 0 && delivered && deferred && fetchOK && !manifest && clean && (rollback || !last.Present), "the broker's own cancel reaches the server during the active first span FETCH; that FETCH completes or ends in 57014; no output; confirmed ROLLBACK <=5s or a discarded backend; no temporary files", map[string]any{"signal_exit": signalCode, "cancel_delivered": delivered, "deferred_client_write": deferred, "fetch_outcome": fetchOutcome, "rollback_confirmed": rollback, "backend_gone": !last.Present, "clean": clean, "cleanup_ms": time.Since(cancelled).Milliseconds(), "held": held, "manifest": manifest})
}

// resourceOrphanLossPoint keeps silent loss on a simple-protocol MOVE. A FETCH goes over the
// extended protocol and the relay steers it at its Execute, after it has forwarded the FETCH's
// Parse, Bind and Describe: with no Sync after them the backend is active, not idle in its
// transaction. MOVE's argument-free Exec sends one Query, which the relay can withhold while the
// backend is still idle after the preceding batch.
func resourceOrphanLossPoint(loss pgrelay.Loss, sql string, batches int) bool {
	move := strings.HasPrefix(sql, "move absolute ") && strings.HasSuffix(sql, " in "+auditFillCursor)
	switch loss {
	case pgrelay.LoseAfterSend:
		return sql == "fetch forward 16 from "+auditFillCursor
	case pgrelay.LoseBeforeSend:
		fetch := strings.HasPrefix(sql, "fetch forward ") && strings.HasSuffix(sql, " from "+auditFillCursor)
		return batches > 0 && (fetch || move)
	case pgrelay.LoseSilently:
		return batches > 0 && move
	}
	return false
}

func TestAuditResourceOrphanLossPoints(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		loss    pgrelay.Loss
		sql     string
		batches int
		want    bool
	}{
		{"live full FETCH", pgrelay.LoseAfterSend, "fetch forward 16 from audit_projection_v1", 0, true},
		{"live short FETCH", pgrelay.LoseAfterSend, "fetch forward 2 from audit_projection_v1", 0, false},
		{"closed between FETCHes", pgrelay.LoseBeforeSend, "fetch forward 16 from audit_projection_v1", 1, true},
		{"closed before a MOVE", pgrelay.LoseBeforeSend, "move absolute 20 in audit_projection_v1", 1, true},
		{"closed before any batch", pgrelay.LoseBeforeSend, "move absolute 20 in audit_projection_v1", 0, false},
		{"silent before a MOVE", pgrelay.LoseSilently, "move absolute 20 in audit_projection_v1", 1, true},
		{"silent before any batch", pgrelay.LoseSilently, "move absolute 20 in audit_projection_v1", 0, false},
		{"silent extended FETCH", pgrelay.LoseSilently, "fetch forward 16 from audit_projection_v1", 1, false},
		{"silent header FETCH", pgrelay.LoseSilently, "fetch absolute 1 from audit_projection_v1", 1, false},
		{"silent run MOVE", pgrelay.LoseSilently, "move absolute 20 in audit_projection_run_v1", 1, false},
		{"silent run FETCH", pgrelay.LoseSilently, "fetch forward 16 from audit_projection_run_v1", 1, false},
	} {
		if got := resourceOrphanLossPoint(row.loss, row.sql, row.batches); got != row.want {
			t.Errorf("%s: loss point = %t, want %t", row.name, got, row.want)
		}
	}
}

func runResourceOrphans(t *testing.T, in auditInputs, e *auditEvidence, selected map[string]bool, suite *resourceSuite) {
	cases := []struct {
		name  string
		loss  pgrelay.Loss
		bound time.Duration
	}{{"closed-during-fetch", pgrelay.LoseAfterSend, 10 * time.Second}, {"closed-between-fetches", pgrelay.LoseBeforeSend, 10 * time.Second}, {"idle-client-lost", pgrelay.LoseSilently, 30 * time.Second}}
	for _, row := range cases {
		if row.loss != pgrelay.LoseSilently && !selected["orphan-cleanup"] {
			continue
		}
		r := newResourceRig(t, in, e, suite)
		r.start()
		r.warm()
		var huge auditFixtureValue
		if row.loss == pgrelay.LoseSilently {
			// The measured unfinished-header fixture scans beyond a FETCH window, then
			// replays on the same portal through a real backward MOVE. Plain filler's
			// same-window replays send no MOVE.
			huge = auditRewindValue()
		} else {
			huge = fixtureString(auditFixturePart{"o", 16 << 20})
		}
		f := auditFixture{Name: "orphan-" + row.name, Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("huge", huge))}
		stageAuditFixtures(t, r.ctx, r.admin, f)
		p := publishAuditFixture(t, r.ctx, r.admin, f.Name)
		var target atomic.Uint32
		var lostAt time.Time
		var memory resourceOrphanMemory
		var mu sync.Mutex
		fired := false
		spans := map[int]int{}
		stop := r.relays[0].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
			q := sourceSQL(s.SQL)
			mu.Lock()
			if strings.HasPrefix(q, "declare audit_projection_v1 ") {
				spans[s.Conn] = 0
				mu.Unlock()
				return pgrelay.Steering{}
			}
			large := q == "fetch forward 16 from audit_projection_v1"
			// Only this per-row portal counts, after a full batch for a between-statement
			// loss. Silent loss must withhold a MOVE, not an extended-protocol FETCH.
			fire := !fired && resourceOrphanLossPoint(row.loss, q, spans[s.Conn])
			if large {
				spans[s.Conn]++
			}
			fired = fired || fire
			mu.Unlock()
			if !fire {
				return pgrelay.Steering{}
			}
			// Read the backend's resident memory before its client goes: a backend whose client
			// closed can end before any later read, and its cost is still the orphan's.
			status, err := resourceOrphanCost(s.PID)
			mu.Lock()
			memory.add(status, err)
			lostAt = time.Now()
			mu.Unlock()
			target.Store(s.PID)
			return pgrelay.Steering{Lose: row.loss}
		})
		if !testwait.Holds(testwait.Bounded(t, 3*time.Minute, time.Second), 20*time.Millisecond, func() bool { return target.Load() != 0 }) {
			stop()
			// No loss reached the code under test: nothing about an orphan was observed.
			const why = "no real source backend reached the declared orphan point"
			unreached := map[string]any{"reached": false}
			resourceRecord(e, selected, "orphan-cleanup", row.name, auditUnknown, why, "real source backend reaches the declared orphan point", unreached)
			if row.loss == pgrelay.LoseSilently {
				resourceRecord(e, selected, "idle-orphan-bounded", row.name, auditUnknown, why, "real source backend reaches the idle orphan point", unreached)
				resourceRecord(e, selected, "orphan-no-eligibility-delay", row.name, auditUnknown, why, "a real idle orphan exists", unreached)
			}
			resourceRecord(e, selected, "orphan-no-eligibility-delay", row.name+"-snapshot-horizon", auditUnknown, why, "a real orphan exists", unreached)
			resourceRecord(e, selected, "backend-resource-observations", "orphan-"+row.name, auditUnknown, why, "the orphan backend's RssAnon and RssShmem while it lived", unreached)
			continue
		}
		mu.Lock()
		started := lostAt
		mu.Unlock()
		pid := target.Load()
		initial := resourceBackend(t, r.ctx, r, pid)
		// A second read while the orphan lives, when it still does; a gone backend adds only why.
		status, err := resourceOrphanCost(pid)
		mu.Lock()
		memory.add(status, err)
		cost := memory
		mu.Unlock()
		// The relay's own record shows where the client was lost: a live loss leaves its FETCH with no
		// end; a loss between FETCHes follows a completed large span batch on the same portal.
		point := false
		for _, s := range r.relays[0].Steered() {
			if s.PID != pid {
				continue
			}
			switch row.loss {
			case pgrelay.LoseAfterSend:
				point = s.Steered == pgrelay.ActionLoseAfter && s.End.IsZero()
			case pgrelay.LoseBeforeSend:
				point = s.Steered == pgrelay.ActionLoseBefore
			default:
				point = s.Steered == pgrelay.ActionLoseSilently && strings.HasPrefix(sourceSQL(s.SQL), "move absolute ")
			}
		}
		if row.loss == pgrelay.LoseSilently {
			point = point && initial.Present && initial.State == "idle in transaction"
		}
		// Every orphan: a row committed after the loss must pass the snapshot horizon that export
		// discovery and period closure read while the orphan still exists, and the orphan must hold
		// no transaction ID in any sample.
		markerFixture := auditFixture{Name: "after-orphan-" + row.name, Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("text", fixtureText("committed after lost client")))}
		stageAuditFixtures(t, r.ctx, r.admin, markerFixture)
		marker := publishAuditFixture(t, r.ctx, r.admin, markerFixture.Name)
		horizon := startResourceHorizon(t, r.ctx, r.dsn, pid, marker.Cursor.XactID, started)
		var drainBegin time.Time
		eligible := false
		if row.loss == pgrelay.LoseSilently {
			r.start()
			// B's actual startup discovery BEGIN must follow A's loss and its keyset read must answer the
			// row committed after A began, while A's orphan backend is still present.
			eligible = testwait.Holds(max(time.Duration(0), row.bound-time.Since(started)), 100*time.Millisecond, func() bool {
				still := resourceBackend(t, r.ctx, r, pid)
				if !still.Present {
					return false
				}
				for _, tx := range r.relays[1].Transactions() {
					if sourceKindOf(tx) == "discovery" && !tx.Begin.Before(started) {
						drainBegin = tx.Begin
						break
					}
				}
				return !drainBegin.IsZero() && relayDiscoveredAuditID(r.relays[1], marker.Identity.AuditID)
			})
		}
		remain := max(time.Duration(0), row.bound+100*time.Millisecond-time.Since(started))
		clean, _, last := resourceWaitClean(t, r, pid, remain)
		lifetime := time.Since(started)
		stop()
		horizonObserved := horizon.Stop()
		noProgress := !resourceHasRow(r.stands[0], p, "manifest.json")
		overlap := int64(0)
		if !drainBegin.IsZero() {
			overlap = lifetime.Milliseconds() - drainBegin.Sub(started).Milliseconds()
		}
		observed := map[string]any{"pid": pid, "loss_point_observed": point, "initial_state": initial.State, "lifetime_ms": lifetime.Milliseconds(), "case_bound_ms": row.bound.Milliseconds(), "clean": clean, "backend_present": last.Present, "residual_temp_files": last.TempFiles, "source_manifest_absent": noProgress, "initial_backend_xid_absent": initial.XID == nil, "orphan_backend_cost": cost, "startup_drain_begin": drainBegin, "marker_selected_while_orphan_live": eligible, "retry_overlap_ms": overlap, "snapshot_horizon": horizonObserved}
		// Each assertion is judged only once the relay record, and for an idle loss the backend's
		// state, show the declared orphan point.
		const unseen = "the relay record or the backend state does not show the declared orphan point"
		verdict, why := resourceGate(point, unseen, clean && noProgress && initial.XID == nil)
		resourceRecord(e, selected, "orphan-cleanup", row.name, verdict, why, "backend idle outside a transaction or gone, and its temp files removed by the case bound+100ms", observed)
		// An idle orphan lives for its bound, so its horizon must be shown passed while it lives. A
		// lost-socket orphan may end before the first sample; then every sample still shows the
		// marker eligible, and no sample may show it holding a transaction ID.
		verdict, why = auditUnknown, unseen
		if point {
			verdict, why = horizonObserved.verdict(row.loss == pgrelay.LoseSilently)
		}
		resourceRecord(e, selected, "orphan-no-eligibility-delay", row.name+"-snapshot-horizon", verdict, why, "the orphan holds no transaction ID and the snapshot horizon passes a row committed after the loss", observed)
		if row.loss == pgrelay.LoseSilently {
			verdict, why = resourceGate(point, unseen, clean && !last.Present && lifetime <= 30100*time.Millisecond && initial.XID == nil)
			resourceRecord(e, selected, "idle-orphan-bounded", row.name, verdict, why, "transaction-local 30s ends the real idle orphan despite URL idle timeout=0", observed)
			verdict, why = resourceGate(point, unseen, eligible)
			resourceRecord(e, selected, "orphan-no-eligibility-delay", row.name, verdict, why, "B's startup-drain BEGIN and its selection of the new row precede A's orphan disappearance", observed)
		}
		// The headroom report needs each orphan's memory, lifetime and retry overlap; a missing read
		// of its memory is UNKNOWN, never a pass.
		verdict, why = resourceOrphanCostVerdict(point, cost)
		resourceRecord(e, selected, "backend-resource-observations", "orphan-"+row.name, verdict, why, "the orphan backend's RssAnon and RssShmem while it lived, its lifetime and its retry overlap, for the staging headroom check's inequality", observed)
		// A deliberately unbounded omission-mutant backend is fixture-owned. Terminate it only after
		// its failed lifetime assertion is recorded, so teardown cannot manufacture a pass.
		if last.Present {
			_, _ = r.admin.Exec(r.ctx, "select pg_terminate_backend($1)", int32(pid))
		}
		raw, _ := json.Marshal(observed)
		auditFixtureCapture(t, "orphan-"+row.name+".json", []string{"pgrelay.Lose", "pg_stat_activity", "pg_ls_tmpdir", "container exec <PostgreSQL service> --user postgres cat /proc/<pid>/status", "sample-interval=100ms"}, string(raw), 0)
	}
}

// resourceOrphanCost reads one source backend's /proc status, for the anonymous and shared
// resident memory that the staging headroom check's inequality counts for an orphan's whole
// lifetime. It runs in a relay hook too, so an exec the daemon refuses is its error, never a
// failed t.
func resourceOrphanCost(pid uint32) (procStatus, error) {
	service, err := auditPGService()
	if err != nil {
		return procStatus{}, err
	}
	raw, code, err := containerExec(context.Background(), service, "postgres", "cat", "/proc/"+strconv.FormatUint(uint64(pid), 10)+"/status")
	if err != nil {
		return procStatus{}, err
	}
	if code != 0 {
		return procStatus{}, errors.New("the backend's status was not readable")
	}
	return parseAuditProcStatus(raw)
}

// resourceHorizon samples, every 100 ms on its own connection, whether an orphan backend exists,
// whether it holds a transaction ID, and whether pg_current_snapshot's xmin, the horizon export
// discovery and period closure read, has passed a marker row committed after the loss.
type resourceHorizon struct {
	mu     sync.Mutex
	counts resourceHorizonCounts
	cancel context.CancelFunc
	done   chan struct{}
}

// startResourceHorizon takes the first sample before it returns, so a sampler stopped at once,
// as it is when the orphan's backend was gone by the time its cleanup was checked, still judges
// that sample rather than none; the later samples follow every 100 ms until Stop.
func startResourceHorizon(t *testing.T, ctx context.Context, dsn string, pid uint32, markerXID uint64, since time.Time) *resourceHorizon {
	t.Helper()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	h := &resourceHorizon{cancel: cancel, done: make(chan struct{}), counts: resourceHorizonCounts{FirstEligibleMS: -1}}
	if !h.sample(ctx, conn, pid, markerXID, since) {
		_ = conn.Close(context.Background())
		close(h.done)
		return h
	}
	go func() {
		defer close(h.done)
		defer conn.Close(context.Background())
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			if !h.sample(ctx, conn, pid, markerXID, since) {
				return
			}
		}
	}()
	return h
}

// sample takes one sample on conn and counts it, answering whether the sampler goes on: a query
// that fails ends it, and marks it failed unless Stop ended it.
func (h *resourceHorizon) sample(ctx context.Context, conn *pgx.Conn, pid uint32, markerXID uint64, since time.Time) bool {
	var present, xid, eligible bool
	err := conn.QueryRow(ctx, `select exists(select from pg_stat_activity where pid = $1),
		exists(select from pg_stat_activity where pid = $1 and backend_xid is not null),
		pg_snapshot_xmin(pg_current_snapshot()) > $2::text::xid8`, int32(pid), strconv.FormatUint(markerXID, 10)).Scan(&present, &xid, &eligible)
	h.mu.Lock()
	defer h.mu.Unlock()
	c := &h.counts
	if err != nil {
		if ctx.Err() == nil {
			c.Failed = true
		}
		return false
	}
	c.Samples++
	if present {
		c.Present++
		if xid {
			c.PresentXID++
		}
		if eligible {
			c.EligibleLive++
		}
	}
	if eligible {
		if c.Eligible == 0 {
			c.FirstEligibleMS = time.Since(since).Milliseconds()
		}
		c.Eligible++
	}
	return true
}

// Stop ends the sampler and answers its counts, which carry no row or statement value.
func (h *resourceHorizon) Stop() resourceHorizonCounts {
	h.cancel()
	<-h.done
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.counts
}
