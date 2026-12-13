//go:build multiprocess

package main

import (
	"bytes"
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/gcstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var exportLargeProperties = []string{
	"no-partial-progress", "manifest-last", "complete-content", "one-logical-row", "witness-refused",
	"sentinel-across-cuts", "positional-conflict", "source-error-not-eof", "confirmed-match-no-rewind", "verifier-error-not-eof",
	"judged-over-8m", "legacy-over-128m", "large-object-bounds", "large-two-minute-delivery",
	"projection-version", "no-source-during-output", "concurrent-large-row", "drain-operations",
	"source-xact-within-premise", "source-xact-no-xid", "page-bound-holds", "page-bound-refusal",
	"fill-cap", "ordinary-delivery-during-legacy", "stop-control", "premise-exceeded-reported",
}

// exportLargeJudgedProperties are the properties the writer-produced judged case judges.
var exportLargeJudgedProperties = []string{"judged-over-8m", "large-two-minute-delivery", "drain-operations", "source-xact-within-premise", "source-xact-no-xid", "page-bound-holds", "page-bound-refusal", "fill-cap"}

// exportLargeContentProperties are the properties the legacy delivery subcase judges.
var exportLargeContentProperties = []string{"legacy-over-128m", "complete-content", "one-logical-row", "large-object-bounds", "sentinel-across-cuts", "fill-cap", "ordinary-delivery-during-legacy", "source-xact-within-premise", "source-xact-no-xid"}

func TestAuditRuntimeExportLarge(t *testing.T) {
	// Not parallel: normal scheduling, resource limits and source durations are measured.
	if !auditChild() {
		runAuditScenario(t, "export-large")
		return
	}
	in := childInputs(t)
	e := openAuditEvidence(t, in)
	x := &exportRun{in: in, e: e, selected: runtimeProperties(t, append(append([]string(nil), exportLargeProperties...), "seed-fault-observed")...), seed: exportSeedEnv()}
	if x.wants(exportLargeJudgedProperties...) {
		x.subcase(t, "writer-produced-2000-entry-judged-row-normal-scheduling", func(t *testing.T) { exportLargeJudged(t, x) })
	}
	if x.wants(exportLargeContentProperties...) {
		x.subcase(t, "independent-legacy-128m-and-exact-cuts", func(t *testing.T) { exportLargeContent(t, x) })
	}
	if x.wants(exportLargeStopProperties...) {
		x.subcase(t, "legacy-128m-time-stop", func(t *testing.T) { exportLargeStop(t, x) })
	}
	if x.wants("premise-exceeded-reported") {
		x.subcase(t, "over-premise-fill-reporting", func(t *testing.T) { exportLargeOverrun(t, x) })
	}
	if x.wants("no-partial-progress", "manifest-last", "no-source-during-output") {
		for _, stage := range []string{"start-source", "crash-partial-parts", "crash-before-manifest", "crash-after-manifest", "crash-before-cursor", "restart-after-cursor"} {
			// restart-after-cursor judges no-partial-progress alone.
			if stage == "restart-after-cursor" && !x.selected["no-partial-progress"] {
				continue
			}
			x.subcase(t, stage, func(t *testing.T) { exportLargeCrash(t, x, stage) })
		}
	}
	// Each integrity case runs only for the properties it judges. projection-version also judges
	// witness-refused when its exported row is missing. invalid-row-reference's
	// seed-fault-observed belongs to the export-large-referenced-fragment seed, whose run always
	// selects witness-refused.
	for _, c := range []struct {
		name  string
		reads []string
	}{
		{"uncertain-part-create", []string{"positional-conflict"}},
		{"conflicting-part", []string{"positional-conflict"}},
		{"invalid-row-reference", []string{"witness-refused"}},
		{"concurrent-large-row", []string{"concurrent-large-row"}},
		{"projection-version", []string{"projection-version", "witness-refused"}},
	} {
		if x.wants(c.reads...) {
			x.subcase(t, c.name, func(t *testing.T) { exportLargeIntegrity(t, x, c.name) })
		}
	}
	// Both properties read the native-error corpus: confirmed-match-no-rewind judges every backward
	// MOVE ABSOLUTE its cells send, so either one alone runs it.
	if x.wants("source-error-not-eof", "confirmed-match-no-rewind") {
		// The export-large-source-error seed is the source error inside a scalar: its run drives
		// the mid-scalar cells alone. Every other run, the replay-matrix seed's included, drives
		// all twenty: the five per-row sites in each of the three states, the confirmed block's two
		// below and the run site's three.
		insideScalar := x.seed == "export-large-source-error"
		for _, state := range exportErrorStates {
			for _, site := range exportErrorSites {
				if insideScalar && site != "mid-scalar-fetch" {
					continue
				}
				// A matched candidate's rewind MOVE ABSOLUTE and post-rewind FETCH replay the long
				// plain prefix before it while its confirmed bounds stay cached; every other cell
				// keeps its coordinates.
				cached := exportPrefixReplay(state, site)
				name := "source-error/" + state + "/" + site
				if cached {
					name += "/" + exportCachedSuffix[state]
				}
				x.subcase(t, name, func(t *testing.T) { exportNativeErrorCell(t, x, state, site, cached) })
			}
		}
		// The confirmed block's two more cells: at the header FETCH its own mark crosses the fill,
		// and at the first FETCH a later fill begins in the plain prefix after the block's
		// confirming scan.
		if !insideScalar {
			for _, site := range []string{"first-fetch", "header-fetch"} {
				x.subcase(t, "source-error/unterminated-pem-block/"+site+"/"+exportCachedSuffix["unterminated-pem-block"], func(t *testing.T) {
					exportNativeErrorCell(t, x, "unterminated-pem-block", site, true)
				})
			}
		}
	}
	if x.wants("verifier-error-not-eof") {
		for _, state := range exportErrorStates {
			x.subcase(t, "verifier-error/"+state, func(t *testing.T) { exportVerifierError(t, x, state) })
		}
	}
	x.complete("every requested large-export operation finished")
}
func exportLargeJudged(t *testing.T, x *exportRun) {
	if ok, why := containerAvailable(); !ok {
		for _, p := range exportLargeJudgedProperties {
			x.unknown(p, "docker-process-limits", why)
		}
		return
	}
	r := newExportRig(t, x, "")
	fixture := newExportJudgedFixture(t)
	fixture.configure(r)
	r.start(0, true, true)
	r.start(1, true, true)
	r.cliSession()
	if !r.release() {
		t.Fatal("warm ordinary release before measured judged flow")
	}
	// The row's source request is setup, made before anything is timed.
	fixture.prepare(t, r)
	for slot := range 2 {
		r.brokers[slot].p.Await(t, "audit export on")
		if !r.awaitRound(slot, time.Now().Add(-time.Minute)) {
			t.Fatal("the real startup drain did not finish before judged timing")
		}
	}
	// Each broker's cgroup cpu.stat at each source transaction's BEGIN and end, for the fill timing
	// recorded after the premise; installed before the burst's and the page load's hooks.
	fillCPU := r.observeFillCPU()
	// The page load under the bound for the whole case, as the 25,000-row case runs it
	// (exportBacklogDelivery), after each broker's real account-bucket refusal.
	refs := r.accountRefusals()
	pages := r.newPageLoad()
	pages.probe()
	token := r.readerToken()
	burst := startFrozenAuditBurst(t, r.ctx, r.db, r.x.in.broker, r.dsn, []*pgrelay.Relay{r.relays[0], r.relays[1]}, r.pageBound, func(ctx context.Context, slot int, since, until time.Time) pageAnswer {
		return r.readPage(ctx, slot, token, since, until)
	})
	pages.run(burst.Since, burst.Until)
	full := pages.awaitFull(30 * time.Second)
	burstDone := r.observeBurst(burst)
	began := time.Now()
	published, reference, committed, observed := fixture.commit(t, r)
	burstResult := awaitBurst(t, "admitted judged export burst under the page bound", burstDone)
	activeBurst, burstRelease, burstAnswers := burstResult.active, burstResult.release, burstResult.answers
	pagesOK := burstAnswered(burstAnswers, 2, refs)
	x.judge("large-two-minute-delivery", "admitted-page-burst", activeBurst && burstRelease && pagesOK, "the bound's pages and the export fill observed active in each broker, three offered real pages answered 200 or, past the bound, the account-bucket refusal, and an ordinary release during the export fill", map[string]any{"bound": r.pageBound, "active": burst.Active, "armed": burst.Armed(), "active_wanted": burst.ActiveWanted, "page_statuses": burstStatuses(burstAnswers), "release": burstRelease})
	if !observed.Complete {
		x.unknownWith("judged-over-8m", "writer-produced-row", "one committed store.AppendAudit row: 2000 prepared failed-call entries, each with a distinct key, an error and 2000 raw-answer runes, persisted in order, writer-stored facts equal to the source request's state, and an independent reference above 8 MiB", "a writer-produced row precondition is missing", map[string]any{"preconditions": observed})
	} else {
		x.judge("judged-over-8m", "writer-produced-row", true, "every writer-produced judged row precondition is observed", observed)
	}
	delivered := r.await(published.Cursor)
	elapsed := time.Since(committed)
	released := r.release()
	end := time.Now()
	pages.stop()
	good, bad := pages.outcome(refs)
	row, found := exportFind(exportRecords(t, r.storage), published.Cursor)
	var actual bytes.Buffer
	content := found && exportReadRecord(r.storage, row, &actual) == nil && bytes.Equal(actual.Bytes(), reference.body)
	deliveryExpected := "the writer-produced judged row's content confirms within two minutes of its own acknowledged COMMIT, normal scheduling, two 500m/1GiB brokers, real pages under the page bound and ordinary releases"
	deliveryObserved := map[string]any{"bytes": reference.Bytes, "seconds": elapsed.Seconds(), "delivered": delivered, "content_equal": content, "release": released, "page_successes": good, "page_failures": bad, "own_commit": observed.OwnCommit, "places_full_before_commit": full}
	if !observed.Complete {
		x.unknownWith("large-two-minute-delivery", "newly-committed-writer-judged", deliveryExpected, "a writer-produced row precondition is missing", deliveryObserved)
	} else {
		x.judge("large-two-minute-delivery", "newly-committed-writer-judged", delivered && content && elapsed <= 2*time.Minute && released && good > 0 && bad == 0, deliveryExpected, deliveryObserved)
	}
	// The contained verifier feeds judged-over-8m alone.
	if found && x.selected["judged-over-8m"] {
		code, out := r.verify(row, true)
		witnessed := exportWitnessMatches(out, row, auditReference{Bytes: reference.Bytes, SHA256: reference.SHA256})
		x.judge("judged-over-8m", "limited-real-verifier", code == 0 && witnessed, "the real read-only CLI witnesses reconstructed judged content under the 1GiB process limit", map[string]any{"exit": code, "witness_matches": witnessed})
	}
	// The judged row and the admitted burst's fixture row, both above the run bound, leave their
	// runs for the per-row fill; no ordinary row is claimed here.
	exportBatchOperations(t, x, r, "new-writer-produced-judged", 0, published.Identity.AuditID, burst.Fixture.Identity.AuditID)
	// Each fill of the judged row, and of every other row these brokers filled, with its source
	// transaction's span, fragments and end, held to the fill cap.
	r.judgeFillCap("new-writer-produced-judged", published.Identity.AuditID)
	for slot := range 2 {
		seen, burstObserved := burstResult.judgedIn(slot, burst.ActiveWanted)
		x.judge("large-two-minute-delivery", "admitted-work-burst-"+strconv.Itoa(slot), seen, "each broker shows the bound's pages and the export fill active together in its 100-ms samples, capped at the work pool's four", burstObserved)
	}
	for slot := range 2 {
		isolation := r.brokers[slot].container.Isolation(t)
		x.judge("large-two-minute-delivery", "effective-container-isolation-"+strconv.Itoa(slot), isolation.Valid, "both timed brokers retain 500m/1GiB limits and readonly non-root mounts", isolation)
	}
	r.assertPremise("new-writer-produced-judged", began, nil, "fill", "run", "discovery", "sampler")
	r.recordFillTimings(fillCPU, began)
	r.judgePageBound("new-writer-produced-judged", pages, refs, burstResult, began, end)
	// This synthetic direct insert is explicitly outside the delivery claim.
	// Its encoded body is at least twice the writer-produced fixture's actual size.
	f := auditFixture{Name: "twice-judged-fixture-informational", Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("note", fixtureString(auditFixturePart{Text: "i", Count: int(reference.Bytes * 2)})))}
	stageAuditFixtures(t, r.ctx, r.db, f)
	infoCommit := time.Now()
	p := publishAuditFixture(t, r.ctx, r.db, f.Name)
	infoDone := r.await(p.Cursor)
	x.e.record("", "synthetic-twice-judged-fixture-delivery", auditPass, "information only, outside the conditional two-minute claim", map[string]any{"reference_bytes": f.reference(p).Bytes, "fixture_bytes": reference.Bytes, "delivered": infoDone, "seconds": time.Since(infoCommit).Seconds()})
}

// exportLargeContent is the legacy delivery subcase: a separately prepared legacy row of at least
// 128 MiB and the exact-cuts row, exported by one broker held to 0.5 CPU and 1 GiB as the judged
// case's brokers are (r.start(0, true, true): the contained broker and the prepared relay route),
// within the rig's existing 120-second wait. While the legacy row is being exported, once its
// first per-row fill has begun and before its manifest, one ordinary row commits through a
// connection of its own, and its delivery is timed from its own acknowledged COMMIT
// (commitDuringLegacy). Each fill of both rows is recorded with its source transaction's span,
// fragments and end, and held to the fill cap (judgeFillCap).
func exportLargeContent(t *testing.T, x *exportRun) {
	if ok, why := containerAvailable(); !ok {
		for _, p := range exportLargeContentProperties {
			x.unknown(p, "docker-process-limits", why)
		}
		return
	}
	r := newExportRig(t, x, "")
	// The legacy row feeds legacy-over-128m, complete-content, one-logical-row,
	// large-object-bounds, fill-cap, ordinary-delivery-during-legacy, source-xact-within-premise
	// and source-xact-no-xid. Its reference and comparison feed only legacy-over-128m and
	// complete-content, and the CLI verifier only complete-content. The cut row's comparison
	// feeds sentinel-across-cuts alone.
	withLegacy := x.wants("legacy-over-128m", "complete-content", "one-logical-row", "large-object-bounds", "fill-cap", "ordinary-delivery-during-legacy", "source-xact-within-premise", "source-xact-no-xid")
	compareLegacy := x.wants("legacy-over-128m", "complete-content")
	legacy := auditFixtureLegacy128()
	cuts := exportCutFixture("export-exact-cuts")
	staged := []auditFixture{cuts}
	if withLegacy {
		staged = []auditFixture{legacy, cuts}
	}
	stageAuditFixtures(t, r.ctx, r.db, staged...)
	// Preparation and reference generation occur outside the broker. Publish
	// legacy-shape NULL facts with the real expanded generation/xid defaults.
	var p auditPublished
	if withLegacy {
		p = publishAuditFixture(t, r.ctx, r.db, legacy.Name)
	}
	q := publishAuditFixture(t, r.ctx, r.db, cuts.Name)
	var reference auditReference
	if compareLegacy {
		reference = legacy.reference(p)
	}
	// The ordinary row commits on a goroutine and a connection of its own, so the legacy row's
	// 120-second wait below starts as it did.
	var during <-chan exportDuring
	if withLegacy && x.selected["ordinary-delivery-during-legacy"] {
		during = r.commitDuringLegacy(p)
	}
	started := time.Now()
	r.start(0, true, true)
	delivered := r.await(q.Cursor)
	exported := time.Since(started)
	// The ordinary row follows both rows in export order, so its wait starts here, before any
	// comparison, and its seconds end when its cursor passed it.
	if during != nil {
		r.judgeDuringLegacy(<-during, p)
	}
	records := exportRecords(t, r.storage)
	var legacyRow exportArchived
	found := false
	if withLegacy {
		legacyRow, found = exportFind(records, p.Cursor)
	}
	cutsRow, cutsFound := exportFind(records, q.Cursor)
	complete, n := false, int64(0)
	if found && compareLegacy {
		complete, n = exportCompareFixture(t, r.storage, legacyRow, legacy, p)
	}
	x.judge("legacy-over-128m", "separate-valid-legacy-fixture", delivered && reference.Bytes >= 128<<20 && complete && n == reference.Bytes, "a separately prepared valid >=128-MiB legacy projection equals independent complete reference bytes", map[string]any{"bytes": reference.Bytes, "reconstructed_bytes": n, "content_equal": complete, "delivered": delivered, "seconds": exported.Seconds(), "broker_isolation": r.brokers[0].container.Isolation(t)})
	x.judge("complete-content", "legacy-byte-exact-reference", found && complete && n == reference.Bytes, "all reconstructed bytes, lengths and whole-row SHA-256 match an independent fixture, not the archive's own digest", map[string]any{"found": found, "equal": complete, "bytes": n})
	if x.selected["sentinel-across-cuts"] {
		cutEqual := false
		sentinel := &exportSentinelWriter{}
		if cutsFound {
			cutEqual, _ = exportCompareFixture(t, r.storage, cutsRow, cuts, q)
			if err := exportReadRecord(r.storage, cutsRow, sentinel); err != nil {
				cutEqual = false
			}
		}
		x.judge("sentinel-across-cuts", "utf8-escape-and-credential-boundaries", cutsFound && cutEqual && !sentinel.found, "field redaction precedes fragmentation; UTF-8/escape cuts, >2^53 numbers, long unmatched headers and EOF PEM retain exact expected content", map[string]any{"found": cutsFound, "full_reference_equal": cutEqual, "known_shape_found": sentinel.found, "bytes": cuts.reference(q).Bytes})
	}
	bounded, objects := exportObjectBounds(r.storage)
	x.judge("large-object-bounds", "all-physical-forms", bounded, "indexes <=10000 rows/8 MiB, parts <=4 MiB, manifests <=512 bytes", objects)
	legacyOccurrences, cutOccurrences := exportOccurrences(records, p.Cursor), exportOccurrences(records, q.Cursor)
	x.judge("one-logical-row", "fragments-are-not-rows", legacyOccurrences == 1 && cutOccurrences == 1 && bounded, "each source generation/id occurs once regardless of fragment count", map[string]any{"legacy_occurrences": legacyOccurrences, "cut_occurrences": cutOccurrences, "physical": objects})
	if found && x.selected["complete-content"] {
		code, out := r.verify(legacyRow, false)
		witnessed := exportWitnessMatches(out, legacyRow, reference)
		x.judge("complete-content", "actual-archive-verifier", code == 0 && witnessed, "the supplied CLI reconstructs content and prints only its verified identity/length/digest witness", map[string]any{"exit": code, "witness_matches": witnessed})
	}
	// Each fill of the legacy and cut rows, with its source transaction's span, fragments and
	// end, held to the fill cap; the reconstructions above stay the equality proof whatever the
	// counts are.
	if withLegacy {
		r.judgeFillCap("legacy-128m-and-exact-cuts", p.Identity.AuditID, q.Identity.AuditID)
	}
	r.assertPremise("legacy-128m-and-exact-cuts", started, nil, "fill", "run", "discovery", "sampler")
}

// exportDuring is what commitDuringLegacy observed: the first per-row fill's read and fill, from
// its DECLARE's label, and whether one began within the wait; whether the legacy row's manifest
// existed once the ordinary row's COMMIT was acknowledged; and that commit.
type exportDuring struct {
	FirstFill      resourceFillKey `json:"first_fill"`
	FillBegan      bool            `json:"fill_began"`
	ManifestBefore bool            `json:"manifest_at_commit"`
	commit         exportOrdinaryCommit
}

// commitDuringLegacy starts, before the broker that exports legacy does, a hook on slot 0's relay
// that notes the first per-row fill's DECLARE, and a goroutine that, once that fill has begun,
// commits one ordinary row through a connection of its own (exportCommitOrdinary) and then reads
// whether legacy's manifest exists. It waits for the fill at most the rig's 120-second wait, and
// removes the hook as it answers, on the channel it returns.
func (r *exportRig) commitDuringLegacy(legacy auditPublished) <-chan exportDuring {
	conn := connectToBroker(r.t, r.dsn)
	began := make(chan resourceFillKey, 1)
	var once sync.Once
	stop := r.relays[0].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		if strings.HasPrefix(sourceSQL(s.SQL), "declare "+auditFillCursor+" ") {
			if key, ok := resourceProjectionLabel(s.SQL); ok {
				once.Do(func() { began <- key })
			}
		}
		return pgrelay.Steering{}
	})
	out := make(chan exportDuring, 1)
	go func() {
		defer stop()
		var d exportDuring
		select {
		case d.FirstFill = <-began:
			d.FillBegan = true
		case <-time.After(120 * time.Second):
		case <-r.ctx.Done():
		}
		if d.FillBegan {
			d.commit = exportCommitOrdinary(r.ctx, conn, "ordinary-during-legacy-export")
			_, d.ManifestBefore = r.storage.gcs.Inspect(exportManifestKey(legacy.Cursor))
		}
		out <- d
	}()
	return out
}

// judgeDuringLegacy judges ordinary-delivery-during-legacy from d: the ordinary row reaches the
// bucket within two minutes of its own acknowledged COMMIT, on the broker held to 0.5 CPU and
// 1 GiB. Its wait starts at once, since the row follows the legacy and cut rows in export order.
// The row must have been committed while legacy was being exported: after legacy's first per-row
// fill began, the first fill's label naming legacy's own fill line, and before legacy's manifest
// existed. A precondition not observed, or a commit not proved, is UNKNOWN.
func (r *exportRig) judgeDuringLegacy(d exportDuring, legacy auditPublished) {
	const expected = "an ordinary row committed while the 128-MiB legacy row is being exported, after its first per-row fill began and before its manifest, reaches the bucket within two minutes of its own acknowledged COMMIT, identified by its transaction, on a broker held to 0.5 CPU and 1 GiB"
	legacyFill := false
	for _, f := range exportLogFills(r.brokers[0].p.Log())[legacy.Identity.AuditID] {
		legacyFill = legacyFill || f.Read == d.FirstFill.Read && f.Fill == d.FirstFill.Fill
	}
	observed := map[string]any{
		"during": d, "first_fill_is_legacy": legacyFill, "commit_unproved": d.commit.Unproved,
		"generation": d.commit.Cursor.Generation.String(), "audit_id": d.commit.Cursor.AuditID,
		"xact_id": strconv.FormatUint(d.commit.Cursor.XactID, 10), "commit_sent": d.commit.Sent,
		"own_commit": d.FillBegan && d.commit.Unproved == "",
	}
	why := ""
	switch {
	case !d.FillBegan || !legacyFill:
		why = "the legacy row's first per-row fill was not seen beginning"
	case d.commit.Unproved != "":
		why = "the ordinary row's write, COMMIT or read-back was not proved at " + d.commit.Unproved
	case d.ManifestBefore:
		why = "the legacy row's manifest existed when the ordinary row's COMMIT was acknowledged, so the row was not committed during its export"
	}
	if why != "" {
		r.x.unknownWith("ordinary-delivery-during-legacy", "ordinary-row-committed-during-legacy-export", expected, why, observed)
		return
	}
	delivered := r.await(d.commit.Cursor)
	elapsed := time.Since(d.commit.Sent)
	occurrences := exportOccurrences(exportRecords(r.t, r.storage), d.commit.Cursor)
	isolation := r.brokers[0].container.Isolation(r.t)
	observed["delivered"], observed["seconds"], observed["occurrences"], observed["isolation"] = delivered, elapsed.Seconds(), occurrences, isolation
	observed["failed_round_classes"] = r.failedRoundClasses()
	r.x.judge("ordinary-delivery-during-legacy", "ordinary-row-committed-during-legacy-export", delivered && elapsed <= 2*time.Minute && occurrences == 1 && isolation.Valid, expected, observed)
}

func exportLargeCrash(t *testing.T, x *exportRun, stage string) {
	r := newExportRig(t, x, "")
	f := exportCutFixture("crash-" + stage)
	stageAuditFixtures(t, r.ctx, r.db, f)
	p := publishAuditFixture(t, r.ctx, r.db, f.Name)
	initial := r.cursor(p.Cursor.Generation)
	if stage == "restart-after-cursor" {
		r.start(0, true, false)
		done := r.await(p.Cursor)
		failed := r.failedRoundClasses()
		before := exportCreatedCount(r.storage)
		r.stop(0, false)
		began := time.Now()
		r.start(0, true, false)
		round := r.awaitRound(0, began)
		rows := exportRecords(t, r.storage)
		created, occurrences := exportCreatedCount(r.storage)-before, exportOccurrences(rows, p.Cursor)
		x.judge("no-partial-progress", stage, done && round && created == 0 && occurrences == 1, "the restarted exporter finishes a round and its committed cursor restarts strictly after the logical row", map[string]any{"drained": done, "failed_round_classes": failed, "restarted_round": round, "new_creates": created, "occurrences": occurrences})
		return
	}
	var hold *exportStorageBarrier
	var stop func()
	var gate chan struct{}
	entered := make(chan struct{}, 1)
	switch stage {
	case "start-source":
		hold = r.storage.arm(exportUpload("/part-0"), exportStorageAction{Hold: true})
	case "crash-partial-parts":
		hold = r.storage.arm(exportUpload("/part-1"), exportStorageAction{Hold: true})
	case "crash-before-manifest":
		hold = r.storage.arm(exportUpload("/manifest.json"), exportStorageAction{Hold: true})
	case "crash-after-manifest":
		hold = r.storage.arm(exportIndexUpload, exportStorageAction{Hold: true})
	case "crash-before-cursor":
		gate = make(chan struct{})
		var once sync.Once
		stop = r.relays[0].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
			if exportSQLIsCAS(s.SQL) {
				once.Do(func() { entered <- struct{}{} })
				return pgrelay.Steering{Hold: gate}
			}
			return pgrelay.Steering{}
		})
	}
	r.start(0, true, false)
	// A causal mutant may advance before reaching the expected later barrier.
	// Record that advance as the failure, not a missing-process/setup timeout.
	reached := auditWait(90*time.Second, func() bool {
		if r.cursor(p.Cursor.Generation) != initial {
			return true
		}
		if hold != nil {
			select {
			case <-hold.entered:
				return true
			default:
			}
		} else {
			select {
			case <-entered:
				return true
			default:
			}
		}
		return len(recordsWith(r.brokers[0].p.Log(), "audit export: a round left work unexported", nil)) > 0
	})
	cursorOld := r.cursor(p.Cursor.Generation) == initial
	_, manifestExists := r.storage.gcs.Inspect(exportManifestKey(p.Cursor))
	parts := 0
	for key := range r.storage.inventory() {
		if strings.HasPrefix(key, exportRowPrefix(p.Cursor)) && strings.Contains(key, "/part-") {
			parts++
		}
	}
	needManifest := stage == "crash-after-manifest" || stage == "crash-before-cursor"
	failed := r.failedRoundClasses()
	x.judge("manifest-last", stage, reached && manifestExists == needManifest, "a manifest exists only after EOF and every part is confirmed", map[string]any{"stage_reached": reached, "manifest": manifestExists, "expected_manifest": needManifest, "confirmed_parts": parts, "failed_round_classes": failed})
	x.judge("no-partial-progress", stage, reached && cursorOld, "no partial row or confirmed object before CAS advances the durable cursor", map[string]any{"stage_reached": reached, "cursor_unchanged": cursorOld, "confirmed_parts": parts, "failed_round_classes": failed})
	if hold != nil {
		quiet := exportNoSourceTransaction(r, 0)
		x.judge("no-source-during-output", stage, reached && quiet, "every database query/portal/transaction ends before the actual held object create", map[string]any{"no_open_source": quiet})
	}
	r.stop(0, true)
	if hold != nil {
		hold.Release()
	}
	if gate != nil {
		close(gate)
	}
	if stop != nil {
		stop()
	}
	// The causal early-progress fault is already recorded, and the retry judges no-partial-progress alone.
	if !cursorOld || !x.selected["no-partial-progress"] {
		return
	}
	before := r.storage.inventory()
	r.start(0, true, false)
	done := r.await(p.Cursor)
	row, found := exportFind(exportRecords(t, r.storage), p.Cursor)
	equal := false
	if found {
		equal, _ = exportCompareFixture(t, r.storage, row, f, p)
	}
	reused := true
	for key, object := range before {
		now, ok := r.storage.gcs.Inspect(key)
		reused = reused && ok && bytes.Equal(object.Body, now.Body) && object.Generation == now.Generation
	}
	occurrences := exportOccurrences(exportRecords(t, r.storage), p.Cursor)
	x.judge("no-partial-progress", stage+"-retry", done && equal && reused && occurrences == 1, "retry rereads immutable source and reuses confirmed parts/manifest/index without a second logical occurrence", map[string]any{"drained": done, "failed_round_classes": r.failedRoundClasses(), "content_equal": equal, "objects_reused": reused, "occurrences": occurrences})
}

func exportLargeIntegrity(t *testing.T, x *exportRun, name string) {
	r := newExportRig(t, x, "")
	f := exportCutFixture("integrity-" + name)
	stageAuditFixtures(t, r.ctx, r.db, f)
	p := publishAuditFixture(t, r.ctx, r.db, f.Name)
	initial := r.cursor(p.Cursor.Generation)
	if name == "conflicting-part" {
		r.storage.seed(exportPartKey(p.Cursor, 0), gcstest.Seed{ContentType: "application/octet-stream", Body: bytes.Repeat([]byte{'!'}, 4<<20), Metadata: map[string]string{"source_generation": p.Cursor.Generation.String(), "audit_id": strconv.FormatInt(p.Cursor.AuditID, 10), "projection_version": "1", "part": "0"}})
		r.start(0, true, false)
		if !r.awaitSettled(p.Cursor) {
			x.unknown("positional-conflict", name, "the exporter neither refused the conflicting part nor advanced within the bounded wait")
			return
		}
		_, manifest := r.storage.gcs.Inspect(exportManifestKey(p.Cursor))
		_, second := r.storage.gcs.Inspect(exportPartKey(p.Cursor, 1))
		conflict := strings.Contains(r.brokers[0].p.Log(), "conflict")
		unchanged := r.cursor(p.Cursor.Generation) == initial
		x.judge("positional-conflict", name, conflict && !manifest && !second && unchanged, "the positional key's conflicting bytes cause an immediate content-conflict refusal, no subsequent part/manifest/progress, no overwrite", map[string]any{"conflict_error": conflict, "failed_round_classes": r.failedRoundClasses(), "manifest": manifest, "second_part": second, "cursor_unchanged": unchanged})
		return
	}
	if name == "uncertain-part-create" {
		r.storage.arm(exportUpload("/part-0"), exportStorageAction{Lose: true})
	}
	if name == "concurrent-large-row" {
		hold := r.storage.arm(exportUpload("/part-1"), exportStorageAction{Hold: true})
		r.start(0, true, false)
		testwait.Receive(t, "large row first exporter held", hold.entered)
		later := r.append(2, 0, "different-large-candidate-")
		r.start(1, true, false)
		done := r.await(later[len(later)-1])
		hold.Release()
		heldDone := r.await(p.Cursor)
		rows := exportRecords(t, r.storage)
		allOnce := exportAllOnce(rows, append([]audit.Cursor{p.Cursor}, later...))
		x.judge("concurrent-large-row", name, done && heldDone && allOnce, "two real exporters with different candidates confirm one authoritative start-index chain", map[string]any{"drained": done, "held_row_drained": heldDone, "failed_round_classes": r.failedRoundClasses(), "all_once": allOnce})
		return
	}
	r.start(0, true, false)
	done := r.await(p.Cursor)
	row, found := exportFind(exportRecords(t, r.storage), p.Cursor)
	if name == "uncertain-part-create" {
		equal := false
		if found {
			equal, _ = exportCompareFixture(t, r.storage, row, f, p)
		}
		readback := false
		for _, call := range r.storage.callsSince(0) {
			if call.Method == http.MethodGet && call.Key == exportPartKey(p.Cursor, 0) && call.Media {
				readback = true
			}
		}
		x.judge("positional-conflict", name, done && equal && readback, "an uncertain positional create reads actual bytes and verifies/reuses the immutable key", map[string]any{"drained": done, "failed_round_classes": r.failedRoundClasses(), "read_back": readback, "equal": equal})
		return
	}
	if !found {
		x.judge("witness-refused", name, false, "real export prepares a referenced row before corruption", map[string]any{"drained": done, "failed_round_classes": r.failedRoundClasses()})
		return
	}
	r.stop(0, false)
	if name == "projection-version" {
		object, _ := r.storage.gcs.Inspect(row.Index)
		r.restoreCursor(initial)
		exportSeedIndex(r.storage, row.Index, object, "export-unsupported-version")
		r.start(0, true, false)
		if !r.awaitSettled(p.Cursor) {
			x.unknown("projection-version", name, "the exporter neither refused the unsupported codec nor advanced within the bounded wait")
			return
		}
		code, out := r.verify(row, false)
		unchanged := r.cursor(p.Cursor.Generation) == initial
		x.judge("projection-version", name, code == 1 && exportNoWitness(out) && unchanged, "an unsupported recorded codec is refused rather than reinterpreted under current rules", map[string]any{"verifier_exit": code, "no_witness": exportNoWitness(out), "failed_round_classes": r.failedRoundClasses(), "cursor_unchanged": unchanged})
		return
	}
	// Each fault runs against an actual exported row. Restoring the cursor makes
	// exporter reconciliation, not only the read-only verifier, judge it too.
	original, _ := r.storage.gcs.Inspect(exportPartKey(p.Cursor, 1))
	third, _ := r.storage.gcs.Inspect(exportPartKey(p.Cursor, 2))
	for _, fault := range []string{"missing", "corrupt", "repeated", "reordered", "foreign-manifest"} {
		r.restoreCursor(initial)
		part := original
		expectedExit := 4
		switch fault {
		case "missing":
			r.storage.hide(exportPartKey(p.Cursor, 1), true)
			expectedExit = 3
		case "corrupt":
			part.Body = append([]byte(nil), original.Body...)
			part.Body[len(part.Body)/2] ^= 1
		case "repeated":
			other, _ := r.storage.gcs.Inspect(exportPartKey(p.Cursor, 0))
			part.Body = other.Body
		case "reordered":
			part.Body = third.Body
			r.storage.seed(exportPartKey(p.Cursor, 2), gcstest.Seed{ContentType: third.ContentType, Body: original.Body, Metadata: third.Metadata})
		case "foreign-manifest":
			expectedExit = 5
		}
		manifest, _ := r.storage.gcs.Inspect(exportManifestKey(p.Cursor))
		faultKey, intact := exportPartKey(p.Cursor, 1), original.Body
		if fault == "foreign-manifest" {
			data := bytes.Replace(manifest.Body, []byte(p.Cursor.Generation.String()), []byte(exportFresh()), 1)
			r.storage.seed(exportManifestKey(p.Cursor), gcstest.Seed{ContentType: manifest.ContentType, Body: data, Metadata: manifest.Metadata})
			faultKey, intact = exportManifestKey(p.Cursor), manifest.Body
		} else {
			r.storage.seed(exportPartKey(p.Cursor, 1), gcstest.Seed{ContentType: part.ContentType, Body: part.Body, Metadata: part.Metadata})
		}
		stored, _ := r.storage.gcs.Inspect(faultKey)
		differs := !bytes.Equal(stored.Body, intact)
		mark := r.storage.callCount()
		code, out := r.verify(row, false)
		r.start(0, true, false)
		settled := r.awaitSettled(p.Cursor)
		unchanged := r.cursor(p.Cursor.Generation) == initial
		if settled {
			x.judge("witness-refused", name+"-"+fault, code == expectedExit && exportNoWitness(out) && unchanged, "missing/corrupt/repeated/reordered/foreign referenced content yields the exact refusal, no witness or progress", map[string]any{"fault": fault, "exit": code, "expected_exit": expectedExit, "no_witness": exportNoWitness(out), "failed_round_classes": r.failedRoundClasses(), "cursor_unchanged": unchanged})
		} else {
			x.unknown("witness-refused", name+"-"+fault, "the exporter neither refused the faulted row nor advanced within the bounded wait")
		}
		// The seed's evidence is this run's own: the faulted object differs in storage, or a
		// hidden part answered 404, and the verifier or the exporter read that object.
		if x.seed == "export-large-referenced-fragment" {
			read, hidden := false, false
			for _, call := range r.storage.callsSince(mark) {
				if call.Method == http.MethodGet && call.Key == faultKey {
					read = true
					hidden = hidden || call.Status == http.StatusNotFound
				}
			}
			injected := differs || fault == "missing" && hidden
			x.judge("seed-fault-observed", name+"-"+fault, injected && read, "the seeded referenced-content fault is in storage and the verifier or exporter read the faulted object", map[string]any{"fault": fault, "stored_object_differs": differs, "hidden_part_refused": hidden, "faulted_object_read": read, "verifier_exit": code})
		}
		r.stop(0, false)
		r.storage.hide(exportPartKey(p.Cursor, 1), false)
		r.storage.seed(exportPartKey(p.Cursor, 1), gcstest.Seed{ContentType: original.ContentType, Body: original.Body, Metadata: original.Metadata})
		r.storage.seed(exportPartKey(p.Cursor, 2), gcstest.Seed{ContentType: third.ContentType, Body: third.Body, Metadata: third.Metadata})
		r.storage.seed(exportManifestKey(p.Cursor), gcstest.Seed{ContentType: manifest.ContentType, Body: manifest.Body, Metadata: manifest.Metadata})
	}
}
