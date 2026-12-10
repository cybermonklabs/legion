//go:build multiprocess

package main

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

var exportProperties = []string{
	"once-across-histories", "sealed-drain", "held-xid-not-skipped", "replay-reconciles",
	"adopt-validates-identity", "coverage-validation", "skipped-rotation-diagnostic",
	"lag-includes-held", "rc-rotation-race", "source-xact-within-premise", "source-xact-no-xid",
	"batch-bounds", "backlog-drain", "actual-winner-fresh-snapshot", "rotation-fence",
	"no-source-during-output", "work-pool-release", "release-availability", "metrics-enabled",
	"two-minute-delivery", "drain-operations", "open-fill-horizon", "archive-only-rows",
	"run-bytes-identical", "page-bound-holds", "page-bound-refusal", "page-bound-before-connection",
}

func TestAuditRuntimeExport(t *testing.T) {
	// Not parallel: real scheduling and source-transaction durations are proof subjects.
	if !auditChild() {
		runAuditScenario(t, "export")
		return
	}
	in := childInputs(t)
	e := openAuditEvidence(t, in)
	x := &exportRun{in: in, e: e, selected: runtimeProperties(t, append(append([]string(nil), exportProperties...), "seed-fault-observed")...), seed: strings.TrimSpace(exportSeedEnv())}
	if x.wants("held-xid-not-skipped") {
		x.subcase(t, "lower-xid-commit-and-abort", func(t *testing.T) { exportHeldXID(t, x) })
	}
	if x.wants("batch-bounds") {
		x.subcase(t, "encoded-byte-boundary-split-xid", func(t *testing.T) { exportByteBoundary(t, x) })
	}
	if x.wants("backlog-drain", "source-xact-within-premise", "source-xact-no-xid", "two-minute-delivery", "drain-operations", "page-bound-holds", "page-bound-refusal") {
		x.subcase(t, "normal-scheduling-25000-and-new-ordinary", func(t *testing.T) { exportBacklogDelivery(t, x) })
	}
	if x.wants("source-xact-within-premise", "source-xact-no-xid") {
		x.subcase(t, "slowed-runs-end-within-the-premise", func(t *testing.T) { exportLongRuns(t, x) })
	}
	if x.wants("run-bytes-identical") {
		x.subcase(t, "ordinary-rows-through-runs-and-per-row", func(t *testing.T) { exportRunBytes(t, x) })
	}
	if x.wants("replay-reconciles", "no-source-during-output", "release-availability", "work-pool-release", "page-bound-before-connection") {
		x.subcase(t, "storage-failure-crash-replay-and-capacity", func(t *testing.T) { exportNetwork(t, x) })
	}
	if x.wants("actual-winner-fresh-snapshot", "coverage-validation", "adopt-validates-identity") {
		x.subcase(t, "different-candidates-actual-winner", func(t *testing.T) { exportWinner(t, x) })
	}
	if x.wants("metrics-enabled", "lag-includes-held") {
		x.subcase(t, "scraped-independent-lag", func(t *testing.T) { exportLag(t, x) })
	}
	if x.wants("rotation-fence", "rc-rotation-race") {
		x.subcase(t, "real-rotation-command", func(t *testing.T) { exportRotation(t, x) })
	}
	if x.wants("open-fill-horizon") {
		x.subcase(t, "read-only-fill-does-not-fence-new-commit", func(t *testing.T) { exportOpenFill(t, x) })
	}
	if x.wants("once-across-histories", "sealed-drain", "archive-only-rows", "skipped-rotation-diagnostic") {
		x.subcase(t, "two-postgresql-histories", func(t *testing.T) { exportHistories(t, x) })
	}
	x.complete("every requested export operation finished")
}

func exportTxRow(t *testing.T, ctx context.Context, tx pgx.Tx, label string) audit.Cursor {
	t.Helper()
	var g, xid string
	var id int64
	if err := tx.QueryRow(ctx, `insert into audit(kind,actor,detail,facts) values('request.created','audit-runtime',jsonb_build_object('note',$1::text),'{}') returning source_generation::text,xact_id::text,id`, label).Scan(&g, &xid, &id); err != nil {
		t.Fatal(err)
	}
	generation, _ := audit.ParseSourceGeneration(g)
	x, _ := strconv.ParseUint(xid, 10, 64)
	return audit.Cursor{Generation: generation, Phase: audit.CursorXact, XactID: x, AuditID: id}
}
func exportHeldXID(t *testing.T, x *exportRun) {
	r := newExportRig(t, x, "")
	lower := connectToBroker(t, r.dsn)
	tx, err := lower.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	lo := exportTxRow(t, r.ctx, tx, "held-lower")
	hi := r.append(1, 0, "higher-commit")[0]
	abortedConn := connectToBroker(t, r.dsn)
	aborted, err := abortedConn.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	gone := exportTxRow(t, r.ctx, aborted, "abort")
	if err := aborted.Rollback(r.ctx); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	r.start(0, true, false)
	// The archive is read once the round of the discovery that began after began has settled:
	// the exporter publishes and confirms a batch only after that discovery's transaction ends.
	round := r.awaitRoundSettled(0, began)
	before := r.cursor(lo.Generation)
	beforeRows := exportRecords(t, r.storage)
	fenced := round.ended && before.Compare(lo) < 0 && exportOccurrences(beforeRows, hi) == 0 && exportOccurrences(beforeRows, lo) == 0
	if err := tx.Commit(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.restart(0)
	drained := r.await(hi)
	rows := exportRecords(t, r.storage)
	x.judgeSettled(round, "held-xid-not-skipped", "held-lower-commit", fenced && drained && exportAllOnce(rows, []audit.Cursor{lo, hi}) && exportOccurrences(rows, gone) == 0, "no cursor or object passes xmin; committed lower and higher rows appear once; aborted row never appears", map[string]any{"discovery_finished": round.ended, "offered": round.offered, "settle": round.settle, "fenced": fenced, "lower_occurrences": exportOccurrences(rows, lo), "higher_occurrences": exportOccurrences(rows, hi), "aborted_occurrences": exportOccurrences(rows, gone), "drained": drained, "failed_round_classes": r.failedRoundClasses()})
	// The abort arm releases xmin without ever making its row visible.
	r.stop(0, false)
	tx2, err := lower.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	lo2 := exportTxRow(t, r.ctx, tx2, "held-then-abort")
	hi2 := r.append(1, 0, "after-aborted-lower")[0]
	began = time.Now()
	r.start(0, true, false)
	round = r.awaitRoundSettled(0, began)
	blocked := exportOccurrences(exportRecords(t, r.storage), hi2) == 0
	if err := tx2.Rollback(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.restart(0)
	drained = r.await(hi2)
	rows = exportRecords(t, r.storage)
	x.judgeSettled(round, "held-xid-not-skipped", "held-lower-abort", round.ended && blocked && drained && exportOccurrences(rows, lo2) == 0 && exportOccurrences(rows, hi2) == 1, "aborting the lower transaction releases the committed higher row without archiving the aborted row", map[string]any{"offered": round.offered, "settle": round.settle, "fenced": blocked, "drained": drained, "failed_round_classes": r.failedRoundClasses(), "aborted_occurrences": exportOccurrences(rows, lo2), "committed_occurrences": exportOccurrences(rows, hi2)})
}

func exportByteBoundary(t *testing.T, x *exportRun) {
	r := newExportRig(t, x, "")
	// Each repetition holds an actual newline, a quote, one backslash and the HTML bytes
	// < and &: the PostgreSQL escape string E'\n"\\<&' (the Go raw string passes it unchanged).
	// Their JSON escapes exercise encoded accounting.
	rows, err := r.db.Query(r.ctx, `insert into audit(kind,actor,detail,facts) select 'request.created','audit-runtime',jsonb_build_object('note',repeat(E'\n"\\<&',220000)||i::text),'{}'::jsonb from generate_series(1,5)i returning source_generation::text,xact_id::text,id`)
	if err != nil {
		t.Fatal(err)
	}
	var expected []audit.Cursor
	for rows.Next() {
		var g, xx string
		var id int64
		if err := rows.Scan(&g, &xx, &id); err != nil {
			t.Fatal(err)
		}
		gen, _ := audit.ParseSourceGeneration(g)
		xid, _ := strconv.ParseUint(xx, 10, 64)
		expected = append(expected, audit.Cursor{Generation: gen, Phase: audit.CursorXact, XactID: xid, AuditID: id})
	}
	rows.Close()
	if rows.Err() != nil {
		t.Fatal(rows.Err())
	}
	var newlines bool
	if err := r.db.QueryRow(r.ctx, `select bool_and(strpos(detail->>'note', chr(10)) > 0 and strpos(detail->>'note', E'\\\\') = 0)
		from audit where id = any($1::bigint[])`, []int64{expected[0].AuditID, expected[len(expected)-1].AuditID}).Scan(&newlines); err != nil {
		t.Fatal(err)
	}
	r.start(0, true, false)
	drained := r.await(expected[len(expected)-1])
	records := exportRecords(t, r.storage)
	bounded, counts := exportObjectBounds(r.storage)
	indices := map[string]bool{}
	allInline := true
	maximal := true
	for _, row := range records {
		indices[row.Index] = true
		allInline = allInline && row.Record.Form == "inline"
	}
	keys := make([]string, 0, len(indices))
	for key := range indices {
		keys = append(keys, key)
	}
	for _, key := range keys {
		object, _ := r.storage.gcs.Inspect(key)
		end, _ := audit.ParseCursor(expected[0].Generation, object.Metadata["end_cursor"])
		for _, row := range records {
			if row.Cursor.Compare(end) > 0 {
				// The next record's stored line, not a re-encoding, is what the batch declined.
				if len(object.Body)+row.Line+1 <= 8<<20 {
					maximal = false
				}
				break
			}
		}
	}
	x.judge("batch-bounds", "encoded-byte-split-xid", newlines && drained && bounded && len(indices) > 1 && allInline && maximal && exportAllOnce(records, expected), "each complete ordinary record stays inline, a byte-cut batch resumes inside one xid, and encoded objects include envelopes/newlines within 8 MiB", map[string]any{"source_newlines_single_backslashes": newlines, "drained": drained, "failed_round_classes": r.failedRoundClasses(), "objects": counts, "indexes": len(indices), "inline": allInline, "maximal_batches": maximal, "once": exportAllOnce(records, expected)})
}

func exportBacklogDelivery(t *testing.T, x *exportRun) {
	if ok, why := containerAvailable(); !ok {
		for _, p := range []string{"backlog-drain", "source-xact-within-premise", "source-xact-no-xid", "two-minute-delivery", "drain-operations", "page-bound-holds", "page-bound-refusal"} {
			x.unknown(p, "docker-process-limits", why)
		}
		return
	}
	r := newExportRig(t, x, "")
	r.start(0, true, true)
	r.start(1, true, true)
	r.cliSession()
	if !r.release() {
		t.Fatal("warm the real CLI release before timed observations")
	}
	for slot := range 2 {
		r.brokers[slot].p.Await(t, "audit export on")
		if !r.awaitRound(slot, time.Now().Add(-time.Minute)) {
			t.Fatal("the real startup drain did not finish before timed commits")
		}
	}
	// Each broker's real account-bucket refusal, which page-bound-refusal holds the bound's to,
	// before any page; then the page load under the bound for the whole case: its in-flight probe
	// first, then every reader account at the admitted rate on the period that holds the burst's
	// 8-MiB row, the places full before the timed commit.
	refs := r.accountRefusals()
	pages := r.newPageLoad()
	pages.probe()
	// Commit only after both startup drains. This uses normal 60-second ticks,
	// not a restart, a sleep masquerading as a tick, or a head-only clock hook.
	token := r.readerToken()
	burst := startFrozenAuditBurst(t, r.ctx, r.db, r.x.in.broker, r.dsn, []*pgrelay.Relay{r.relays[0], r.relays[1]}, r.pageBound, func(ctx context.Context, slot int, since, until time.Time) pageAnswer {
		return r.readPage(ctx, slot, token, since, until)
	})
	pages.run(burst.Since, burst.Until)
	full := pages.awaitFull(30 * time.Second)
	burstDone := r.observeBurst(burst)
	r.cpu = r.startCPU()
	start := time.Now()
	expected := r.append(25_000, 0, "backlog-")
	committed := time.Now()
	planOK, plan := exportLagPlan(t, r, expected[0].Generation)
	x.judge("backlog-drain", "actual-lag-index-only-plan", planOK, "the real 25000-row backlog lag query uses INCLUDE index-only ranges without a Sort or heap scan", plan)
	burstResult := awaitBurst(t, "admitted export burst under the page bound", burstDone)
	activeBurst, burstRelease, burstAnswers := burstResult.active, burstResult.release, burstResult.answers
	pagesOK := burstAnswered(burstAnswers, 2, refs)
	last := expected[len(expected)-1]
	delivered := r.await(last)
	elapsed := time.Since(committed)
	releaseOK := r.release()
	end := time.Now()
	r.cpu.stop()
	pages.stop()
	good, bad := pages.outcome(refs)
	x.judge("two-minute-delivery", "admitted-concurrent-page-burst", activeBurst && burstRelease && pagesOK, "both exporters' fills and the bound's actual grant-log pages occupy their active work backends in each broker while a real CLI release completes; each of the three offered burst pages answers 200 or, past the bound, the account-bucket refusal", map[string]any{"bound": r.pageBound, "active": burst.Active, "armed": burst.Armed(), "active_wanted": burst.ActiveWanted, "page_statuses": burstStatuses(burstAnswers), "release": burstRelease, "burst_fixture": burst.Fixture.Cursor.AuditID})
	rows := exportRecords(t, r.storage)
	bounded, counts := exportObjectBounds(r.storage)
	batchRows := []int{}
	for _, o := range r.storage.inventory() {
		if o.ContentType == "application/x-ndjson" {
			batchRows = append(batchRows, bytes.Count(o.Body, []byte{'\n'}))
		}
	}
	x.judge("backlog-drain", "25000-small-rows", delivered && exportAllOnce(rows, expected) && bounded && len(batchRows) >= 3, "all 25000 rows drain through unchanged 10000-row/8-MiB batches, including an xid split", map[string]any{"expected": len(expected), "once": exportAllOnce(rows, expected), "delivered": delivered, "failed_round_classes": r.failedRoundClasses(), "batch_rows": batchRows, "objects": counts, "seconds": elapsed.Seconds()})
	x.judge("two-minute-delivery", "ordinary-normal-round", delivered && elapsed <= 2*time.Minute && releaseOK && good > 0 && bad == 0, "new ordinary rows deliver within two minutes at 500m/1GiB with two racing exporters, real pages under the page bound and successful CLI releases", map[string]any{"seconds": elapsed.Seconds(), "rows": len(expected), "failed_round_classes": r.failedRoundClasses(), "release": releaseOK, "page_successes": good, "page_failures": bad, "places_full_before_commit": full})
	for slot := range 2 {
		isolation := r.brokers[slot].container.Isolation(t)
		x.judge("two-minute-delivery", "timed-container-isolation-"+strconv.Itoa(slot), isolation.Valid, "effective500m CPU,1GiB memory, read-only non-root process", isolation)
	}
	// The 25,000 rows go through runs; the admitted burst's 8-MiB fixture row, above the run bound,
	// leaves its run for the per-row fill.
	exportBatchOperations(t, x, r, "25000-and-ordinary", len(expected), burst.Fixture.Identity.AuditID)
	exportRunTiming(x, r, "25000-and-ordinary", start, committed)
	// No held/steered source transaction is excluded from this timed run.
	r.assertPremise("25000-and-ordinary", start, nil, "fill", "run", "discovery", "sampler")
	for slot := range 2 {
		seen, observed := burstResult.judgedIn(slot, burst.ActiveWanted)
		x.judge("two-minute-delivery", "observed-work-burst-"+strconv.Itoa(slot), seen, "100-ms samples show the bound's pages and the export fill active together in each broker, capped at the work pool's four", observed)
	}
	r.judgePageBound("25000-and-ordinary", pages, refs, burstResult, start, end)
}

// exportActivity is what exportActive found of one broker: the window it read from, how many work
// backends it wanted active at once, whether one probe showed them, and that probe or, when none
// did, the earliest probe that showed the most, with each backend it counted. It holds no query's
// text.
type exportActivity struct {
	Since    time.Time           `json:"window_start"`
	Want     int                 `json:"want"`
	Seen     bool                `json:"seen"`
	Probe    int                 `json:"probe"`
	Sent     time.Time           `json:"sent"`
	Done     time.Time           `json:"done"`
	Backends []exportWorkBackend `json:"backends"`
}

// exportWorkBackend is a backend a probe counted as export work: its PID and the class of the query
// the probe sampled (backendWorkClass).
type exportWorkBackend struct {
	PID   uint32 `json:"pid"`
	Class string `json:"class"`
}

// exportActive reports whether one answered probe of the 100-ms monitor, sent at or after since,
// shows want backends of one broker active at once doing export projection work (a per-row fill's
// or a run's FETCH) or a grant-log page's read. Samples count by the probe that took them
// (backendSample.Probe), never by when: two probes sent within one tenth of a second are two. A
// sample counts only when its state is active, its own sampled query is work (backendWorkClass),
// whatever its backend ran before, and one of conns, the broker's relay connections, named its PID
// and was open during the probe, so a PID another backend took after that connection closed does
// not count.
func exportActive(conns []pgrelay.Connection, probes []backendProbe, samples []backendSample, since time.Time, want int) exportActivity {
	a := exportActivity{Since: since, Want: want}
	window := make(map[int]backendProbe, len(probes))
	for _, p := range probes {
		if !p.Sent.Before(since) {
			window[p.Seq] = p
		}
	}
	counted := map[int][]exportWorkBackend{}
	for _, s := range samples {
		p, in := window[s.Probe]
		if !in || s.State != "active" {
			continue
		}
		class := backendWorkClass(s.Query)
		if class != "other" && relayBackendDuring(conns, s.PID, p) {
			counted[s.Probe] = append(counted[s.Probe], exportWorkBackend{PID: s.PID, Class: class})
		}
	}
	for _, p := range probes {
		backends := counted[p.Seq]
		if len(backends) <= len(a.Backends) {
			continue
		}
		a.Probe, a.Sent, a.Done, a.Backends = p.Seq, p.Sent, p.Done, backends
		if len(backends) >= want {
			a.Seen = true
			return a
		}
	}
	return a
}

// relayBackendDuring reports whether one of conns that carried a session, not a cancel request,
// named pid and was open at some moment of probe p: opened by its Done and not closed before its
// Sent.
func relayBackendDuring(conns []pgrelay.Connection, pid uint32, p backendProbe) bool {
	for _, c := range conns {
		if c.PID == pid && !c.Cancel && !c.Opened.After(p.Done) && (c.Closed.IsZero() || !c.Closed.Before(p.Sent)) {
			return true
		}
	}
	return false
}

func exportNetwork(t *testing.T, x *exportRun) {
	r := newExportRig(t, x, "")
	r.binary, r.pageBound = x.in.capacity(t), capacityPageBound
	began := time.Now()
	// The warm release and the bucket-failure arm feed release-availability, and the warm
	// session work-pool-release's held work too; replay-reconciles and no-source-during-output
	// read neither.
	availability := x.wants("release-availability", "work-pool-release")
	if availability {
		r.start(0, false, false)
		r.cliSession()
		if !r.release() {
			t.Fatal("warm the actual release")
		}
		r.stop(0, false)
	}
	expected := r.append(3, 0, "network-")
	start := r.cursor(expected[0].Generation)
	if availability {
		failure := r.storage.arm(exportIndexUpload, exportStorageAction{Fail: true})
		since, from := time.Now(), r.storage.callCount()
		r.start(0, true, false)
		if _, ok := exportAwaitAction(r, failure.entered); !ok {
			r.actionStalled("failed real index create", exportNetworkProperties, since, from, expected)
			return
		}
		if r.awaitSettled(expected[len(expected)-1]) {
			unchanged := r.cursor(start.Generation) == start
			available := r.release()
			x.judge("release-availability", "bucket-failure", unchanged && available, "a failed bucket write advances nothing and stops no actual CLI release", map[string]any{"cursor_unchanged": unchanged, "failed_round_classes": r.failedRoundClasses(), "release": available})
		} else {
			x.unknown("release-availability", "bucket-failure", "the exporter neither refused the failed index create nor advanced within the bounded wait")
		}
		r.stop(0, false)
	}
	hold := r.storage.arm(exportIndexUpload, exportStorageAction{Hold: true})
	since, from := time.Now(), r.storage.callCount()
	r.start(0, true, false)
	if _, ok := exportAwaitAction(r, hold.entered); !ok {
		r.actionStalled("held index upload", exportNetworkProperties, since, from, expected)
		hold.Release()
		return
	}
	noTx := exportNoSourceTransaction(r, 0)
	x.judge("no-source-during-output", "held-index-create", noTx, "no source query/portal/transaction remains during the actual held network request", map[string]any{"no_open_source": noTx})
	if x.wants("work-pool-release", "release-availability", "page-bound-before-connection") {
		exportHeldWork(t, x, r, hold)
	}
	r.stop(0, true)
	hold.Release()
	// The held work's releases have committed their rows by now.
	newest := r.newest(start.Generation)
	// The steer holds each CAS of the drain while the test reads storage beside it. It makes every
	// run reach the interleaving where a stop leaves the drain's last index, the one ending at the
	// newest row, confirmed with no CAS: the crash lands while that batch's CAS is held. The
	// newest-row wait after the restart must then take the exporter past that index before newRows.
	casHolds := make(chan chan struct{}, 1)
	unsteer := r.relays[0].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		if !exportSQLIsCAS(s.SQL) {
			return pgrelay.Steering{}
		}
		gate := make(chan struct{})
		select {
		case casHolds <- gate:
			return pgrelay.Steering{Hold: gate}
		default:
			return pgrelay.Steering{}
		}
	})
	since, from = time.Now(), r.storage.callCount()
	r.start(0, true, false)
	residual, residualHold, found := exportAwaitResidual(r, casHolds, start.Generation, newest, from)
	if !found {
		unsteer()
		select {
		case gate := <-casHolds:
			close(gate)
		default:
		}
		r.actionStalled("the drain's CAS of the batch ending at the newest row", []string{"replay-reconciles"}, since, from, expected)
		return
	}
	r.stop(0, true)
	close(residualHold)
	unsteer()
	restarted := r.storage.callCount()
	r.start(0, true, false)
	drained := r.await(expected[len(expected)-1])
	settled := r.await(r.newest(start.Generation))
	r.stop(0, false)
	residualRecreated := exportCreated(r.storage, restarted, residual.Key)
	// Crash after confirmed index and before CAS: hold the actual update Execute.
	newRows := r.append(3, 0, "before-cas-")
	old := r.cursor(start.Generation)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var once sync.Once
	stop := r.relays[0].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		if exportSQLIsCAS(s.SQL) {
			once.Do(func() { entered <- struct{}{} })
			return pgrelay.Steering{Hold: release}
		}
		return pgrelay.Steering{}
	})
	since, from = time.Now(), r.storage.callCount()
	r.start(0, true, false)
	if _, ok := exportAwaitAction(r, entered); !ok {
		r.actionStalled("CAS held after actual object creation", []string{"replay-reconciles"}, since, from, newRows)
		close(release)
		stop()
		return
	}
	beforeCAS := r.cursor(old.Generation) == old
	createdBefore := exportCreatedCount(r.storage)
	// The held CAS is the one of the batch holding newRows when the one index object that starts at
	// the saved cursor ends at newRows' last row, holds newRows alone and was created by this run;
	// an earlier object the run only adopted would make it an adoption's CAS.
	batch := exportBatchFrom(t, r.storage, from, old, newRows)
	heldBatch := batch.Held(newRows)
	r.stop(0, true)
	close(release)
	stop()
	r.start(0, true, false)
	replayed := r.await(newRows[len(newRows)-1])
	createdAfter := exportCreatedCount(r.storage)
	rows := exportRecords(t, r.storage)
	observed := map[string]any{
		"cursor_old_before_crash": beforeCAS, "drained": replayed, "failed_round_classes": r.failedRoundClasses(),
		"creates_before": createdBefore, "creates_after": createdAfter, "once": exportAllOnce(rows, append(expected, newRows...)),
		"saved_cursor": old.Position(),
		"held_batch": map[string]any{
			"objects": batch.Objects, "key": batch.Key, "start": batch.Start, "end": batch.End, "rows": batch.Rows,
			"created_in_run": batch.CreatedInRun, "records_are_new_rows": batch.RecordsAreRows,
		},
		"residual": map[string]any{
			"key": residual.Key, "start": residual.Start, "end": residual.End,
			"created_in_run": residual.CreatedInRun, "recreated_after_restart": residualRecreated,
		},
		"settled_to_newest": settled,
	}
	if drained && !(settled && heldBatch) {
		observed["held_batch_is_new_rows"] = heldBatch
		x.unknownWith("replay-reconciles", "index-confirmed-before-cas", "restart reconciles the recorded deterministic index, uploads no new object and archives each identity once", "the premise that the held CAS is the CAS of the batch holding newRows was not established: the drain did not settle on the generation's newest row, or, when the CAS was held, the one index object starting at the saved cursor did not end at newRows' last row holding newRows alone, created by this run", observed)
	} else {
		x.judge("replay-reconciles", "index-confirmed-before-cas", drained && beforeCAS && replayed && createdAfter == createdBefore && exportAllOnce(rows, append(expected, newRows...)), "restart reconciles the recorded deterministic index, uploads no new object and archives each identity once", observed)
	}
	if x.seed == "export-restored-cursor" {
		exportRewoundCursor(t, x, r, start, append(expected, newRows...))
	}
	// An uncertain successful create must be read back rather than duplicated.
	r.stop(0, false)
	uncertainRows := r.append(1, 0, "uncertain-")
	lost := r.storage.arm(exportIndexUpload, exportStorageAction{Lose: true})
	since, from = time.Now(), r.storage.callCount()
	r.start(0, true, false)
	if _, ok := exportAwaitAction(r, lost.entered); !ok {
		r.actionStalled("lost real storage response", []string{"replay-reconciles"}, since, from, uncertainRows)
		return
	}
	recovered := r.await(uncertainRows[0])
	occurrences := exportOccurrences(exportRecords(t, r.storage), uncertainRows[0])
	x.judge("replay-reconciles", "uncertain-index-response", recovered && occurrences == 1, "create then lost answer reconciles the existing object", map[string]any{"recovered": recovered, "failed_round_classes": r.failedRoundClasses(), "occurrences": occurrences})
	r.stop(0, false)
	r.assertPremise("tagged-export-network", began, nil, "run", "discovery", "sampler")
}

// exportRewoundCursor is the export-restored-cursor seed: it rewinds the committed cursor
// from the last confirmed row to the generation's start, behind every existing index. The
// exporter must reconcile each recorded index and compare-and-set its recorded end, with no
// new object and every existing object unchanged.
func exportRewoundCursor(t *testing.T, x *exportRun, r *exportRig, start audit.Cursor, rows []audit.Cursor) {
	r.stop(0, false)
	last := rows[len(rows)-1]
	committed := r.cursor(start.Generation)
	existing := r.storage.inventory()
	createdBefore := exportCreatedCount(r.storage)
	indexes := map[string]bool{}
	for key, object := range existing {
		if object.ContentType == "application/x-ndjson" {
			indexes[key] = true
		}
	}
	r.restoreCursor(start)
	rewound := r.cursor(start.Generation)
	injected := committed == last && rewound == start && len(indexes) >= 2
	if injected {
		x.e.record("seed-fault-observed", "rewound-committed-cursor", auditPass, x.seed, map[string]any{"before": committed.Position(), "after": rewound.Position(), "existing_indexes": len(indexes)})
	}
	r.start(0, true, false)
	reconciled := r.await(last)
	// Each confirmed batch must be a recorded index, and the confirmed chain must run
	// contiguously from the rewound position to the recorded end.
	confirmed := recordsWith(r.brokers[0].p.Log(), "audit export batch confirmed", nil)
	recorded, foreign := 0, 0
	contiguous := true
	position := start.Position()
	for _, line := range confirmed {
		key, _ := line["index"].(string)
		from, _ := line["start"].(string)
		to, _ := line["end"].(string)
		if !indexes[key] {
			foreign++
		}
		recorded++
		contiguous = contiguous && from == position
		position = to
	}
	lastEnd := position
	reused := true
	for key, object := range existing {
		now, ok := r.storage.gcs.Inspect(key)
		reused = reused && ok && now.Generation == object.Generation && bytes.Equal(now.Body, object.Body)
	}
	createdAfter := exportCreatedCount(r.storage)
	archived := exportRecords(t, r.storage)
	x.judge("replay-reconciles", "rewound-committed-cursor", injected && reconciled && recorded >= 2 && foreign == 0 && contiguous && lastEnd == last.Position() && reused && createdAfter == createdBefore && exportAllOnce(archived, rows), "a cursor rewound behind existing indexes reconciles each recorded index and sets its recorded end, with no new object", map[string]any{"before": committed.Position(), "after": rewound.Position(), "reconciled": reconciled, "failed_round_classes": r.failedRoundClasses(), "batches_confirmed": recorded, "existing_indexes": len(indexes), "other_indexes_confirmed": foreign, "contiguous_from_rewound": contiguous, "last_end": lastEnd, "objects_unchanged": reused, "creates_before": createdBefore, "creates_after": createdAfter, "once": exportAllOnce(archived, rows)})
}

// exportNoSourceTransaction reports whether slot's relay shows no export source transaction open,
// a per-row fill, a run or a discovery, and no backend of its connections sits in a transaction
// whose last statement was one of theirs.
func exportNoSourceTransaction(r *exportRig, slot int) bool {
	for _, tx := range r.relays[slot].Transactions() {
		kind := sourceKindOf(tx)
		if (kind == "fill" || kind == "run" || kind == "discovery") && tx.End.IsZero() {
			return false
		}
	}
	// The independent lag sampler and request transactions may legitimately
	// run during an upload. No transaction that supplied that upload may remain.
	pids := []int32{}
	for _, c := range r.relays[slot].Connections() {
		if !c.Cancel {
			pids = append(pids, int32(c.PID))
		}
	}
	var n int
	if err := r.db.QueryRow(r.ctx, `select count(*) from pg_stat_activity
		where pid=any($1::int4[]) and xact_start is not null
		and (query like '%audit_projection_v1%' or query like '%audit_projection_run_v1%' or query like '%from audit_generations g join audit_export_cursor%')`, pids).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n == 0
}

// exportHeldWork holds broker 0's work connections while its exporter's index upload is held
// (upload), in two arms sized from the bound. exportPagesBeforeConnection holds the bound's page
// reads at their wire Execute while pages past the bound wait; exportSaturatedWork holds every
// work connection and releases the upload.
func exportHeldWork(t *testing.T, x *exportRun, r *exportRig, upload *exportStorageBarrier) {
	exportPagesBeforeConnection(t, x, r)
	if x.wants("work-pool-release", "release-availability") {
		exportSaturatedWork(t, x, r, upload)
	}
}

// exportPagesBeforeConnection holds the bound's page reads at their wire Execute, without a
// database lock, from pagesLead before the broker's next lag sample is due, and sends page after
// page beside them, every reader account at the admitted rate, so pages wait for a place and are
// refused while the places stay full. The lag sample due then, a real non-page work-pool
// acquisition, must acquire a work connection and complete while those pages wait: in a build
// whose waiting pages take their work connection before their place, more pages wait than the
// work pool has connections the held pages left free, and the sample finds none
// (page-bound-before-connection). With the upload held, the same sample is the further work
// acquisition of work-pool-release's release arm, which needs every work connection but one held
// beside the upload: the bound's pages alone, since the lag sampler is the probe; a bound below
// that leaves the arm UNKNOWN.
func exportPagesBeforeConnection(t *testing.T, x *exportRun, r *exportRig) {
	const name, releaseName = "bound-pages-held-pages-waiting", "bound-pages-and-held-upload"
	releaseNeeded := store.WorkPoolSize - 1
	// The held pages and the load read closed periods, so the case's timing starts no wait for one.
	r.awaitLogClosed()
	tick, known := nextLagSample(r.relays[0], r.startedAt[0], pagesLead+time.Second)
	if !known {
		x.unknown("page-bound-before-connection", name, "the relay saw no lag sample of this broker to time the held pages by")
		x.unknown("work-pool-release", releaseName, "the relay saw no lag sample of this broker to time the held pages by")
		return
	}
	timer := time.NewTimer(time.Until(tick.Add(-pagesLead)))
	<-timer.C
	pages := r.newPageLoad()
	token := r.readerToken()
	held := holdPages(r.relays[0], r.pageBound)
	held.send(func() int { return r.readLog(r.ctx, 0, token) })
	heldAll := held.await(30 * time.Second)
	waitingFrom := time.Now()
	pages.run(time.Now().Add(-3*time.Hour), time.Now().Add(-2*time.Hour))
	from := waitingFrom.Add(pageOverloadSettle)
	var sample pgrelay.Transaction
	sampled := auditWait(time.Until(tick.Add(5*time.Second)), func() bool {
		var ok bool
		sample, ok = lagSampleBetween(r.relays[0], from, time.Now())
		return ok
	})
	checked := time.Now()
	available := true
	if x.wants("work-pool-release") {
		available = r.release()
	}
	pages.stop()
	statuses := held.letGo(30 * time.Second)
	answers := pages.answersOf(0)
	waits := judgePageWaits(answers)
	end := checked
	if sampled {
		end = sample.End
	}
	gauge := judgeGaugeSpan(pages.gauge, 0, r.pageBound, from, end)
	around := sampled && waitedAround(answers, sample.Begin, sample.End)
	sampleSeen := map[string]any{"due_after_waiting_seconds": tick.Sub(waitingFrom).Seconds(), "completed": sampled}
	if sampled {
		sampleSeen["began_after_waiting_seconds"] = sample.Begin.Sub(waitingFrom).Seconds()
		sampleSeen["seconds"] = sample.End.Sub(sample.Begin).Seconds()
	}
	observed := map[string]any{"bound": r.pageBound, "wait_seconds": pageWait.Seconds(), "held_pages": held.reached, "held_statuses": statuses, "offered": judgePageOffer(answers, len(pages.tokens), waitingFrom, checked), "waiting": waits, "gauge": gauge, "lag_sample": sampleSeen, "pages_waited_around_sample": around}
	if !heldAll {
		x.unknownWith("page-bound-before-connection", name, "the bound's held pages, pages waiting beside them and a lag sample that acquires a work connection and completes meanwhile", "the bound's page reads never all reached their hold", observed)
	} else {
		ok := sampled && around && gauge.Samples > 0 && gauge.Below == 0 && gauge.Above == 0 && waits.Refused > 0 && waits.OK == 0 && waits.Early == 0 && waits.Other == 0
		x.judge("page-bound-before-connection", name, ok, "with the bound's page reads held at Execute and pages past the bound waiting for a place, the lag sample due meanwhile acquires a work connection and completes while those pages wait and the places stay full; every waiting page is refused after at least the wait", observed)
	}
	releaseObserved := map[string]any{"bound": r.pageBound, "holders_needed": releaseNeeded, "holders_reached": held.reached, "lag_sample": sampleSeen, "release": available}
	const releaseExpected = "every work connection but one held at Execute beside the held upload leaves the connection the upload released to a real lag sample, which completes; a real CLI release completes"
	if r.pageBound < releaseNeeded {
		x.unknownWith("work-pool-release", releaseName, releaseExpected, "the bound's pages are fewer than the holders the arm needs, and the lag sampler is its probe", releaseObserved)
	} else {
		x.judge("work-pool-release", releaseName, heldAll && sampled && available, releaseExpected, releaseObserved)
	}
}

// exportSaturatedWork holds every work connection at its wire Execute, without a database lock:
// the bound's page reads and the real lag sampler's next sample, at most bound + 1 holders, and
// UNKNOWN where that is fewer than the work pool's connections. Then it lets the held upload
// finish: the confirmed upload must wait for a work connection rather than issue its
// compare-and-set on request capacity, and a real CLI release completes on request capacity. The
// held sample is never let go before its own context ends, so it reads nothing and no premise
// takes it for a sample.
func exportSaturatedWork(t *testing.T, x *exportRun, r *exportRig, upload *exportStorageBarrier) {
	const availabilityName, releaseName = "work-pool-saturated", "saturated-export-never-borrows-request-pool"
	const availabilityExpected = "a real agent-secrets release retains request capacity while every work acquisition is held"
	const releaseExpected = "a confirmed upload waits for work capacity rather than issuing its CAS on request capacity"
	observed := map[string]any{"bound": r.pageBound, "holders_needed": store.WorkPoolSize, "holders_reached": r.pageBound + 1}
	if r.pageBound+1 < store.WorkPoolSize {
		why := "the bound's pages and the lag sampler are fewer than the work pool's connections"
		x.unknownWith("release-availability", availabilityName, availabilityExpected, why, observed)
		x.unknownWith("work-pool-release", releaseName, releaseExpected, why, observed)
		return
	}
	r.awaitLogClosed()
	sampler := holdLagSampler(r.relays[0])
	defer sampler.stop()
	if !sampler.await(auditexport.LagSampleInterval + 5*time.Second) {
		why := "no lag sample reached its hold"
		x.unknownWith("release-availability", availabilityName, availabilityExpected, why, observed)
		x.unknownWith("work-pool-release", releaseName, releaseExpected, why, observed)
		return
	}
	token := r.readerToken()
	held := holdPages(r.relays[0], r.pageBound)
	held.send(func() int { return r.readLog(r.ctx, 0, token) })
	heldAll := held.await(20 * time.Second)
	upload.Release()
	// The actual confirmed object lets the exporter reach its next work-pool
	// acquisition while every work connection remains held at Execute.
	stored := auditWait(10*time.Second, func() bool {
		for _, call := range r.storage.callsSince(0) {
			if call.Created && call.End.After(time.Now().Add(-10*time.Second)) {
				return true
			}
		}
		return false
	})
	beforeRelease := len(r.relays[0].Statements())
	available := r.release()
	fallback := false
	for _, statement := range r.relays[0].Statements()[beforeRelease:] {
		fallback = fallback || exportSQLIsCAS(statement.SQL)
	}
	intact := sampler.intact(time.Now())
	statuses := held.letGo(30 * time.Second)
	observed["held_pages"], observed["held_statuses"], observed["lag_sample_held_seconds"], observed["lag_sample_still_held"] = held.reached, statuses, time.Since(sampler.At).Seconds(), intact
	if !heldAll || !intact {
		why := "a holder was not in place for the whole check"
		x.unknownWith("release-availability", availabilityName, availabilityExpected, why, observed)
		x.unknownWith("work-pool-release", releaseName, releaseExpected, why, observed)
		return
	}
	observed["release"] = available
	x.judge("release-availability", availabilityName, available, availabilityExpected, observed)
	x.judge("work-pool-release", releaseName, stored && available && !fallback, releaseExpected, map[string]any{"holders": observed, "upload_confirmed": stored, "request_release": available, "fallback_CAS": fallback})
}

func exportWinner(t *testing.T, x *exportRun) {
	r := newExportRig(t, x, "")
	first := r.append(3, 0, "older-candidate-")
	start := r.cursor(first[0].Generation)
	hold := r.storage.arm(exportIndexUpload, exportStorageAction{Hold: true})
	r.start(0, true, false)
	candidate := testwait.Receive(t, "older candidate held before conditional create", hold.entered)
	later := r.append(2, 0, "newer-winner-")
	r.start(1, true, false)
	won := r.await(later[len(later)-1])
	winner, held := r.storage.gcs.Inspect(candidate.Key)
	releasedAt := time.Now()
	hold.Release()
	rows := exportRecords(t, r.storage)
	var winnerReadAt time.Time
	freshCoverage := auditWait(20*time.Second, func() bool {
		for _, call := range r.storage.callsSince(0) {
			if call.Key == candidate.Key && call.Method == "GET" && call.Media && call.At.After(releasedAt) && !call.End.IsZero() {
				winnerReadAt = call.End
			}
		}
		if winnerReadAt.IsZero() {
			return false
		}
		for _, tx := range r.relays[0].Transactions() {
			if tx.Begin.After(winnerReadAt) && !tx.End.IsZero() && sourceKindOf(tx) == "discovery" {
				for _, stmt := range tx.Statements {
					if strings.Contains(sourceSQL(stmt.SQL), " <= ") {
						return true
					}
				}
			}
		}
		return false
	})
	x.judge("actual-winner-fresh-snapshot", "two-different-candidates", won && held && !bytes.Equal(candidate.Body, winner.Body) && freshCoverage && exportAllOnce(rows, append(first, later...)), "the loser validates the actual larger winner under a new coverage snapshot and reloads its CAS state", map[string]any{"winner_committed": won, "failed_round_classes": r.failedRoundClasses(), "candidate_bytes": len(candidate.Body), "winner_bytes": len(winner.Body), "different_candidates": !bytes.Equal(candidate.Body, winner.Body), "fresh_range_read": freshCoverage, "once": exportAllOnce(rows, append(first, later...))})
	r.stop(0, false)
	r.stop(1, false)
	// Each injected archive fault is judged by successful refusal, not by
	// deliberately reversing the meaning of the positive safety assertion.
	cases := []string{"valid", "export-wrong-generation", "export-wrong-start", "export-missing-local-row", "export-malformed-record", "export-bad-digest", "export-bad-count", "export-unsupported-version", "export-conflicting-projection"}
	for _, seed := range cases {
		if x.seed != "" && x.seed != seed {
			continue
		}
		r.restoreCursor(start)
		other := newExportStorage(t)
		exportSeedIndex(other, candidate.Key, winner, seed)
		r.storage = other
		began := time.Now()
		r.start(0, true, false)
		round := r.awaitRound(0, began)
		observed := auditWait(20*time.Second, func() bool {
			return r.cursor(start.Generation) != start || len(recordsWith(r.brokers[0].p.Log(), "audit export: a round left work unexported", nil)) > 0
		})
		advanced := r.cursor(start.Generation).Compare(later[len(later)-1]) >= 0
		refused := round && observed && r.cursor(start.Generation) == start && len(recordsWith(r.brokers[0].p.Log(), "audit export: a round left work unexported", nil)) > 0
		ok := refused
		if seed == "valid" {
			ok = advanced
		}
		property := "adopt-validates-identity"
		if seed == "export-missing-local-row" || seed == "export-conflicting-projection" {
			property = "coverage-validation"
		}
		x.judge(property, seed, ok, "valid matching archive ranges reconcile; malformed, foreign, unsupported or locally incomplete/conflicting ranges stop without progress", map[string]any{"fault": seed, "advanced": advanced, "refused": refused, "failed_round_classes": r.failedRoundClasses(), "discovery_finished": round})
		if x.seed != "" {
			stored, _ := other.gcs.Inspect(candidate.Key)
			different := !bytes.Equal(stored.Body, winner.Body)
			for key, value := range winner.Metadata {
				different = different || stored.Metadata[key] != value
			}
			reached := false
			for _, call := range other.callsSince(0) {
				reached = reached || call.Key == candidate.Key && (call.Method == "GET" || call.Status == 412)
			}
			if different && reached {
				x.e.record("seed-fault-observed", seed, auditPass, x.seed, map[string]any{"stored_object_differs": different, "reached_actual_storage": reached, "cursor_unchanged": r.cursor(start.Generation) == start})
			}
		}
		r.stop(0, false)
	}
}

func exportLag(t *testing.T, x *exportRun) {
	r := newExportRig(t, x, "")
	b := r.start(0, false, false)
	before := r.storage.callCount()
	enabled := scrapeMetric(t, b.p.MetricsAddr(t), "cipher_audit_export_enabled")
	lag := scrapeMetric(t, b.p.MetricsAddr(t), "cipher_audit_export_lag_seconds")
	requests := r.storage.callCount() - before
	x.judge("metrics-enabled", "bucket-unset", enabled[""] == 0 && len(lag) == 0 && requests == 0, "disabled scrape has enabled=0, absent lag and no storage request", map[string]any{"enabled": enabled, "lag_series": len(lag), "storage_requests": requests})
	r.stop(0, false)
	lower := connectToBroker(t, r.dsn)
	tx, err := lower.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	exportTxRow(t, r.ctx, tx, "held-lag")
	var g, xx string
	var id int64
	if err := r.db.QueryRow(r.ctx, `insert into audit(at,kind,actor,detail,facts) values(clock_timestamp()-interval '10 minutes','request.created','audit-runtime','{"note":"lag-committed"}','{}') returning source_generation::text,xact_id::text,id`).Scan(&g, &xx, &id); err != nil {
		t.Fatal(err)
	}
	gen, _ := audit.ParseSourceGeneration(g)
	xid, _ := strconv.ParseUint(xx, 10, 64)
	committed := audit.Cursor{Generation: gen, Phase: audit.CursorXact, XactID: xid, AuditID: id}
	// Hold the first sample before its source query so absence is observable.
	gate := make(chan struct{})
	entered := make(chan struct{}, 1)
	var once sync.Once
	stop := r.relays[0].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		if lagSampleSetupSQL(s.SQL) {
			once.Do(func() { entered <- struct{}{} })
			return pgrelay.Steering{Hold: gate}
		}
		return pgrelay.Steering{}
	})
	b = r.start(0, true, false)
	testwait.Receive(t, "first lag sampler held", entered)
	absent := len(scrapeMetric(t, b.p.MetricsAddr(t), "cipher_audit_export_lag_seconds")) == 0
	close(gate)
	stop()
	var first float64
	sampled := auditWait(10*time.Second, func() bool {
		v := scrapeMetric(t, b.p.MetricsAddr(t), "cipher_audit_export_lag_seconds")
		var ok bool
		first, ok = v[""]
		return ok
	})
	var age float64
	if err := r.db.QueryRow(r.ctx, "select extract(epoch from clock_timestamp()-min(at))::float8 from audit where source_generation=$1", committed.Generation.String()).Scan(&age); err != nil {
		t.Fatal(err)
	}
	unexported := exportOccurrences(exportRecords(t, r.storage), committed) == 0
	x.judge("lag-includes-held", "committed-row-behind-xmin", sampled && first >= 590 && age-first >= -2 && age-first < 5 && unexported, "independent real gauge includes the committed row held behind xmin", map[string]any{"sampled": sampled, "lag_seconds": first, "database_age_seconds": age, "not_yet_exported": unexported})
	x.judge("metrics-enabled", "enabled-before-first-sample", absent && scrapeMetric(t, b.p.MetricsAddr(t), "cipher_audit_export_enabled")[""] == 1, "enabled=1 with lag absent before the first successful sample", map[string]any{"lag_absent": absent})
	// Storage failure cannot block the independent sampler's next observation.
	r.storage.gcs.Grant("storage.objects.get")
	if err := tx.Commit(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.restart(0)
	b = r.brokers[0]
	growing := auditWait(40*time.Second, func() bool {
		return scrapeMetric(t, b.p.MetricsAddr(t), "cipher_audit_export_lag_seconds")[""] > first+1
	})
	unadvanced := r.cursor(committed.Generation).Compare(committed) < 0
	x.judge("lag-includes-held", "bucket-failure-independent-growth", growing && unadvanced, "lag grows independently while the real bucket refuses creates", map[string]any{"growing": growing, "cursor_unadvanced": unadvanced})
	// A real lock on the cursor relation causes the existing five-second
	// sampler statement timeout without conflicting with the held writer.
	holder := connectToBroker(t, r.dsn)
	lock, err := holder.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lock.Exec(r.ctx, "lock table audit_export_cursor in access exclusive mode"); err != nil {
		t.Fatal(err)
	}
	// The held lock makes the sampler's five-second statement timeout fire. The next sample can
	// start a whole sample interval after the lock, and fails five seconds later, so the wait is
	// that interval, that timeout and a margin; a sample that never reports failing in it is a
	// missing observation, not a 60-minute wait.
	sampleFailed := auditWait(auditexport.LagSampleInterval+15*time.Second, func() bool {
		return len(recordsWith(b.p.Log(), "audit export: the lag sample failed", nil)) > 0
	})
	failed := scrapeMetric(t, b.p.MetricsAddr(t), "cipher_audit_export_lag_seconds")[""]
	if err := lock.Rollback(r.ctx); err != nil {
		t.Fatal(err)
	}
	if sampleFailed {
		x.judge("lag-includes-held", "sample-timeout-keeps-growing", failed > first, "a failed independent sample publishes the last value plus elapsed time, never false zero", map[string]any{"before": first, "after_timeout": failed})
	} else {
		x.unknown("lag-includes-held", "sample-timeout-keeps-growing", "no failed lag sample was logged within a sample interval and its statement timeout of the held cursor lock")
	}
	r.storage.gcs.Grant("storage.objects.get", "storage.objects.create")
	r.restart(0)
	drained := r.await(committed)
	empty := auditWait(40*time.Second, func() bool {
		return scrapeMetric(t, r.brokers[0].p.MetricsAddr(t), "cipher_audit_export_lag_seconds")[""] == 0
	})
	x.judge("lag-includes-held", "verified-empty-backlog", drained && empty, "zero is published only after the verified backlog is empty", map[string]any{"drained": drained, "failed_round_classes": r.failedRoundClasses(), "empty_lag": empty})
}

func exportRotation(t *testing.T, x *exportRun) {
	r := newExportRig(t, x, "")
	r.start(0, false, false)
	r.cliSession()
	if !r.release() {
		t.Fatal("prime writer before rotating")
	}
	old := r.generation()
	fresh := exportFresh()
	holder := connectToBroker(t, r.dsn)
	started := time.Now()
	// The five-second fence and the retry/predecessor rotations feed rotation-fence alone;
	// rc-rotation-race's sealed-row count reads from started either way.
	if x.selected["rotation-fence"] {
		tx, err := holder.Begin(r.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(r.ctx, "lock table audit in share row exclusive mode"); err != nil {
			t.Fatal(err)
		}
		started = time.Now()
		code, _ := r.rotate(fresh)
		elapsed := time.Since(started)
		unchanged := r.generation() == old
		if err := tx.Rollback(r.ctx); err != nil {
			t.Fatal(err)
		}
		x.judge("rotation-fence", "five-second-timeout", code == 3 && unchanged && elapsed >= 5*time.Second && elapsed < 10*time.Second, "the real rotation command times out at its five-second fence and changes no generation", map[string]any{"exit": code, "seconds": elapsed.Seconds(), "unchanged": unchanged})
	}
	// Queue rotation ahead of a real CLI writer behind the relation fence.
	tx, err := holder.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(r.ctx, "lock table audit in share row exclusive mode"); err != nil {
		t.Fatal(err)
	}
	// The rotation and the release below run on goroutines of their own, so neither may fail t:
	// each answers the error that kept its command from starting, and the test goroutine fails on it.
	type commandAnswer struct {
		exit int
		ok   bool
		err  error
	}
	rotation := make(chan commandAnswer, 1)
	go func() {
		exit, _, _, err := exportRunCommand(r.ctx, x.in.broker, []string{"BROKER_DATABASE_URL=" + r.dsn}, "audit-generation", "rotate", fresh)
		rotation <- commandAnswer{exit: exit, err: err}
	}()
	waiting := auditWait(3*time.Second, func() bool {
		var n int
		_ = r.db.QueryRow(r.ctx, "select count(*) from pg_stat_activity where datname=current_database() and $1=any(pg_blocking_pids(pid))", holder.PgConn().PID()).Scan(&n)
		return n > 0
	})
	if !waiting {
		_ = tx.Rollback(r.ctx)
		t.Fatal("rotation did not queue behind its real relation fence")
	}
	s := r.cliSession()
	releaseDone := make(chan commandAnswer, 1)
	go func() {
		code, out, _, err := exportRunCommand(r.ctx, x.in.agentSecrets, agentSecretsEnv(r.front.URL, s.keyDir), exportReleaseSecret, "--reason", "queued rotation writer", "--", "sh", "-c", "printf rotation-release")
		releaseDone <- commandAnswer{ok: err == nil && code == 0 && string(out) == "rotation-release", err: err}
	}()
	if err := tx.Rollback(r.ctx); err != nil {
		t.Fatal(err)
	}
	rotationAnswer := testwait.Receive(t, "real rotation answer", rotation)
	releaseAnswer := testwait.Receive(t, "queued real writer release", releaseDone)
	if err := errors.Join(rotationAnswer.err, releaseAnswer.err); err != nil {
		t.Fatalf("start supplied command: %v", err)
	}
	rotated, released := rotationAnswer.exit, releaseAnswer.ok
	current := r.generation()
	var sealedRows int
	if err := r.db.QueryRow(r.ctx, "select count(*) from audit where source_generation=$1 and kind='grant.used' and at>$2", old.String(), started).Scan(&sealedRows); err != nil {
		t.Fatal(err)
	}
	freshActive := current.String() == fresh
	x.judge("rc-rotation-race", "queued-current-writer", rotated == 0 && released && freshActive && sealedRows == 0, "a writer queued after rotation obtains the fresh default, never its cached predecessor", map[string]any{"rotation_exit": rotated, "release": released, "fresh": freshActive, "late_sealed_rows": sealedRows})
	if x.selected["rotation-fence"] {
		retry, _ := r.rotate(fresh)
		predecessor, _ := r.rotate(old.String())
		x.judge("rotation-fence", "retry-and-predecessor", retry == 0 && predecessor == 4, "identical retry is idempotent and predecessor reuse is refused", map[string]any{"retry_exit": retry, "predecessor_exit": predecessor})
	}
}

func exportOpenFill(t *testing.T, x *exportRun) {
	r := newExportRig(t, x, "")
	r.append(1, 0, "fill-first")
	gate := make(chan struct{})
	entered := make(chan struct{}, 1)
	var once sync.Once
	stop := r.relays[0].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		if strings.HasPrefix(sourceSQL(s.SQL), "fetch forward ") {
			once.Do(func() { entered <- struct{}{} })
			return pgrelay.Steering{Hold: gate}
		}
		return pgrelay.Steering{}
	})
	r.start(0, true, false)
	testwait.Receive(t, "broker A holds its live source fill", entered)
	began := time.Now()
	next := r.append(1, 0, "committed-during-readonly-fill")[0]
	r.start(1, true, false)
	selected := r.await(next)
	ended := time.Now()
	close(gate)
	stop()
	bStarted := false
	for _, tx := range r.relays[1].Transactions() {
		if sourceKindOf(tx) == "discovery" && tx.Begin.After(began) && tx.Begin.Before(ended) {
			bStarted = true
		}
	}
	x.judge("open-fill-horizon", "second-broker-starts-before-fill-end", selected && bStarted && time.Since(began) < 10*time.Second, "broker B starts a real round before A's fill ends and selects a row committed while A was open", map[string]any{"selected": selected, "failed_round_classes": r.failedRoundClasses(), "B_round_before_A_end": bStarted, "held_seconds": time.Since(began).Seconds()})
}
