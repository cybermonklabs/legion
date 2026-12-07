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
)

var exportLargeProperties = []string{
	"no-partial-progress", "manifest-last", "complete-content", "one-logical-row", "witness-refused",
	"sentinel-across-cuts", "positional-conflict", "source-error-not-eof", "verifier-error-not-eof",
	"judged-over-8m", "legacy-over-128m", "large-object-bounds", "large-two-minute-delivery",
	"projection-version", "no-source-during-output", "concurrent-large-row", "drain-operations",
	"source-xact-within-premise", "source-xact-no-xid",
}

func TestAuditRuntimeExportLarge(t *testing.T) {
	// Not parallel: normal scheduling, resource limits and source durations are measured.
	if !auditChild() {
		runAuditScenario(t, "export-large")
		return
	}
	in := childInputs(t)
	e := openAuditEvidence(t, in)
	x := &exportRun{in: in, e: e, selected: runtimeProperties(t, append(append([]string(nil), exportLargeProperties...), "seed-fault-observed")...), seed: exportSeedEnv()}
	if x.wants("judged-over-8m", "large-two-minute-delivery", "drain-operations", "source-xact-within-premise", "source-xact-no-xid") {
		x.subcase(t, "real-2000-key-judged-row-normal-scheduling", func(t *testing.T) { exportLargeJudged(t, x) })
	}
	if x.wants("legacy-over-128m", "complete-content", "one-logical-row", "large-object-bounds", "sentinel-across-cuts") {
		x.subcase(t, "independent-legacy-128m-and-exact-cuts", func(t *testing.T) { exportLargeContent(t, x) })
	}
	if x.wants("no-partial-progress", "manifest-last", "no-source-during-output") {
		for _, stage := range []string{"start-source", "crash-partial-parts", "crash-before-manifest", "crash-after-manifest", "crash-before-cursor", "restart-after-cursor"} {
			x.subcase(t, stage, func(t *testing.T) { exportLargeCrash(t, x, stage) })
		}
	}
	if x.wants("positional-conflict", "witness-refused", "projection-version", "concurrent-large-row") {
		for _, name := range []string{"uncertain-part-create", "conflicting-part", "invalid-row-reference", "concurrent-large-row", "projection-version"} {
			x.subcase(t, name, func(t *testing.T) { exportLargeIntegrity(t, x, name) })
		}
	}
	if x.wants("source-error-not-eof") {
		// The export-large-source-error seed is the source error inside a scalar: its run drives
		// the mid-scalar cells alone. Every other run, the replay-matrix seed's included, drives
		// all nineteen.
		insideScalar := x.seed == "export-large-source-error"
		for _, state := range exportErrorStates {
			for _, site := range exportErrorSites {
				if insideScalar && site != "mid-scalar-fetch" {
					continue
				}
				x.subcase(t, "source-error/"+state+"/"+site, func(t *testing.T) { exportNativeErrorCell(t, x, state, site, false) })
			}
		}
		// The fifteen cells keep their coordinates. These four add an unterminated block's cached
		// confirmed bounds: at the header FETCH its own mark crosses the fill; at the other sites
		// the error meets a read of the plain prefix after the block's confirming scan.
		if !insideScalar {
			for _, site := range []string{"first-fetch", "rewind-move-absolute", "post-rewind-fetch", "header-fetch"} {
				x.subcase(t, "source-error/unterminated-pem-block/"+site+"/confirmed-block", func(t *testing.T) {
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
		for _, p := range []string{"judged-over-8m", "large-two-minute-delivery", "drain-operations", "source-xact-within-premise", "source-xact-no-xid"} {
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
	for slot := range 2 {
		r.brokers[slot].p.Await(t, "audit export on")
		if !r.awaitRound(slot, time.Now().Add(-time.Minute)) {
			t.Fatal("the real startup drain did not finish before judged timing")
		}
	}
	token := r.readerToken()
	burst := startAuditBurst(t, r.ctx, r.db, []*pgrelay.Relay{r.relays[0], r.relays[1]}, func(ctx context.Context, slot int, since, until time.Time) int {
		return r.readLogPeriod(ctx, slot, token, since, until)
	})
	burstDone := r.observeBurst(burst)
	began := time.Now()
	published, reference, committed, observed := fixture.commit(t, r)
	burstResult := exportWaitChannel(t, "admitted eight-backend judged export burst", burstDone)
	activeBurst, burstRelease, burstStatuses := burstResult.active, burstResult.release, burstResult.statuses
	pagesOK := len(burstStatuses) == 6
	for _, status := range burstStatuses {
		pagesOK = pagesOK && status == 200
	}
	load := r.startLoad(burst.Since, burst.Until)
	x.judge("large-two-minute-delivery", "admitted-page-burst", activeBurst && burstRelease && pagesOK, "four observed active work backends per broker, actual successful pages and an ordinary release during the export fill", map[string]any{"four_active": burst.Active, "page_statuses": burstStatuses, "release": burstRelease})
	if !observed.Complete {
		x.judge("judged-over-8m", "actual-signed-model-flow", false, "actual <=1-MiB signed body, 2000 keys, 2000 failed calls retaining 2000 raw-answer runes, >8-MiB projection and observed COMMIT", observed)
	} else {
		x.judge("judged-over-8m", "actual-signed-model-flow", true, "every maximum-key judged precondition is observed", observed)
	}
	delivered := r.await(published.Cursor)
	elapsed := time.Since(committed)
	released := r.release()
	good, bad := load.stop()
	row, found := exportFind(exportRecords(t, r.storage), published.Cursor)
	var actual bytes.Buffer
	content := found && exportReadRecord(r.storage, row, &actual) == nil && bytes.Equal(actual.Bytes(), reference.body)
	x.judge("large-two-minute-delivery", "newly-committed-max-key-judged", observed.Complete && delivered && content && elapsed <= 2*time.Minute && released && good > 0 && bad == 0, "maximum-key judged content confirms within two minutes of real COMMIT, normal scheduling, two 500m/1GiB brokers and ordinary releases", map[string]any{"bytes": reference.Bytes, "seconds": elapsed.Seconds(), "delivered": delivered, "content_equal": content, "release": released, "page_successes": good, "page_failures": bad, "commit_observed": observed.CommitObserved})
	if found {
		code, out := r.verify(row, true)
		x.judge("judged-over-8m", "limited-real-verifier", code == 0 && exportWitnessMatches(out, row, auditReference{Bytes: reference.Bytes, SHA256: reference.SHA256}), "the real read-only CLI witnesses reconstructed judged content under the 1GiB process limit", map[string]any{"exit": code, "witness_matches": exportWitnessMatches(out, row, auditReference{Bytes: reference.Bytes, SHA256: reference.SHA256})})
	}
	exportBatchOperations(t, x, r, "new-max-key-judged")
	for slot := range 2 {
		active := exportFourActive(r.relays[slot], r.monitor.Samples(), began)
		x.judge("large-two-minute-delivery", "admitted-work-burst-"+strconv.Itoa(slot), active, "each broker has four observed active work backends during the admitted page burst", map[string]any{"broker": slot, "four_active_seen": active})
	}
	for slot := range 2 {
		isolation := r.brokers[slot].container.Isolation(t)
		x.judge("large-two-minute-delivery", "effective-container-isolation-"+strconv.Itoa(slot), isolation.Valid, "both timed brokers retain500m/1GiB limits and readonly non-root mounts", isolation)
	}
	auditWait(10*time.Second, func() bool {
		for _, relay := range r.relays {
			for _, tx := range relay.Transactions() {
				if !tx.Begin.Before(began) && sourceKindOf(tx) != "" && tx.End.IsZero() {
					return false
				}
			}
		}
		return true
	})
	r.assertPremise("new-max-key-judged", began, nil)
	// This synthetic direct insert is explicitly outside the delivery claim.
	// Its encoded body is at least twice the supported writer's actual size.
	f := auditFixture{Name: "twice-supported-informational", Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("note", fixtureString(auditFixturePart{Text: "i", Count: int(reference.Bytes * 2)})))}
	stageAuditFixtures(t, r.ctx, r.db, f)
	infoCommit := time.Now()
	p := publishAuditFixture(t, r.ctx, r.db, f.Name)
	infoDone := r.await(p.Cursor)
	x.e.record("", "synthetic-twice-supported-delivery", auditPass, "information only, outside the current-writer two-minute claim", map[string]any{"reference_bytes": f.reference(p).Bytes, "supported_bytes": reference.Bytes, "delivered": infoDone, "seconds": time.Since(infoCommit).Seconds()})
}

func exportLargeContent(t *testing.T, x *exportRun) {
	r := newExportRig(t, x, "")
	legacy := auditFixtureLegacy128()
	cuts := exportCutFixture("export-exact-cuts")
	stageAuditFixtures(t, r.ctx, r.db, legacy, cuts)
	// Preparation and reference generation occur outside the broker. Publish
	// legacy-shape NULL facts with the real expanded generation/xid defaults.
	p := publishAuditFixture(t, r.ctx, r.db, legacy.Name)
	q := publishAuditFixture(t, r.ctx, r.db, cuts.Name)
	reference := legacy.reference(p)
	r.start(0, true, false)
	delivered := r.await(q.Cursor)
	records := exportRecords(t, r.storage)
	legacyRow, found := exportFind(records, p.Cursor)
	cutsRow, cutsFound := exportFind(records, q.Cursor)
	complete, n := false, int64(0)
	if found {
		complete, n = exportCompareFixture(t, r.storage, legacyRow, legacy, p)
	}
	x.judge("legacy-over-128m", "separate-valid-legacy-fixture", delivered && reference.Bytes >= 128<<20 && complete && n == reference.Bytes, "a separately prepared valid >=128-MiB legacy projection equals independent complete reference bytes", map[string]any{"bytes": reference.Bytes, "reconstructed_bytes": n, "content_equal": complete, "delivered": delivered})
	x.judge("complete-content", "legacy-byte-exact-reference", found && complete && n == reference.Bytes, "all reconstructed bytes, lengths and whole-row SHA-256 match an independent fixture, not the archive's own digest", map[string]any{"found": found, "equal": complete, "bytes": n})
	cutEqual := false
	sentinel := &exportSentinelWriter{}
	if cutsFound {
		cutEqual, _ = exportCompareFixture(t, r.storage, cutsRow, cuts, q)
		if err := exportReadRecord(r.storage, cutsRow, sentinel); err != nil {
			cutEqual = false
		}
	}
	x.judge("sentinel-across-cuts", "utf8-escape-and-credential-boundaries", cutsFound && cutEqual && !sentinel.found, "field redaction precedes fragmentation; UTF-8/escape cuts, >2^53 numbers, long unmatched headers and EOF PEM retain exact expected content", map[string]any{"found": cutsFound, "full_reference_equal": cutEqual, "known_shape_found": sentinel.found, "bytes": cuts.reference(q).Bytes})
	bounded, objects := exportObjectBounds(r.storage)
	x.judge("large-object-bounds", "all-physical-forms", bounded, "indexes <=10000 rows/8 MiB, parts <=4 MiB, manifests <=512 bytes", objects)
	x.judge("one-logical-row", "fragments-are-not-rows", exportOccurrences(records, p.Cursor) == 1 && exportOccurrences(records, q.Cursor) == 1 && bounded, "each source generation/id occurs once regardless of fragment count", map[string]any{"legacy_occurrences": exportOccurrences(records, p.Cursor), "cut_occurrences": exportOccurrences(records, q.Cursor), "physical": objects})
	if found {
		code, out := r.verify(legacyRow, false)
		x.judge("complete-content", "actual-archive-verifier", code == 0 && exportWitnessMatches(out, legacyRow, reference), "the supplied CLI reconstructs content and prints only its verified identity/length/digest witness", map[string]any{"exit": code, "witness_matches": exportWitnessMatches(out, legacyRow, reference)})
	}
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
		before := exportCreatedCount(r.storage)
		r.restart(0)
		r.awaitRound(0, time.Now().Add(-time.Second))
		rows := exportRecords(t, r.storage)
		x.judge("no-partial-progress", stage, done && before == exportCreatedCount(r.storage) && exportOccurrences(rows, p.Cursor) == 1, "committed cursor restarts strictly after the logical row", map[string]any{"drained": done, "new_creates": exportCreatedCount(r.storage) - before, "occurrences": exportOccurrences(rows, p.Cursor)})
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
	x.judge("manifest-last", stage, reached && manifestExists == needManifest, "a manifest exists only after EOF and every part is confirmed", map[string]any{"stage_reached": reached, "manifest": manifestExists, "expected_manifest": needManifest, "confirmed_parts": parts})
	x.judge("no-partial-progress", stage, reached && cursorOld, "no partial row or confirmed object before CAS advances the durable cursor", map[string]any{"stage_reached": reached, "cursor_unchanged": cursorOld, "confirmed_parts": parts})
	if hold != nil {
		x.judge("no-source-during-output", stage, reached && exportNoSourceTransaction(r, 0), "every database query/portal/transaction ends before the actual held object create", map[string]any{"no_open_source": exportNoSourceTransaction(r, 0)})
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
	if !cursorOld {
		return
	} // The causal early-progress fault is already recorded.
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
	x.judge("no-partial-progress", stage+"-retry", done && equal && reused && exportOccurrences(exportRecords(t, r.storage), p.Cursor) == 1, "retry rereads immutable source and reuses confirmed parts/manifest/index without a second logical occurrence", map[string]any{"drained": done, "content_equal": equal, "objects_reused": reused, "occurrences": exportOccurrences(exportRecords(t, r.storage), p.Cursor)})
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
		r.brokers[0].p.Await(t, "audit export: a round left work unexported")
		_, manifest := r.storage.gcs.Inspect(exportManifestKey(p.Cursor))
		_, second := r.storage.gcs.Inspect(exportPartKey(p.Cursor, 1))
		conflict := strings.Contains(r.brokers[0].p.Log(), "conflict")
		x.judge("positional-conflict", name, conflict && !manifest && !second && r.cursor(p.Cursor.Generation) == initial, "the positional key's conflicting bytes cause an immediate content-conflict refusal, no subsequent part/manifest/progress, no overwrite", map[string]any{"conflict_error": conflict, "manifest": manifest, "second_part": second, "cursor_unchanged": r.cursor(p.Cursor.Generation) == initial})
		if x.seed != "" {
			x.e.record("seed-fault-observed", name, auditPass, x.seed, map[string]any{"positional_conflict": true})
		}
		return
	}
	if name == "uncertain-part-create" {
		r.storage.arm(exportUpload("/part-0"), exportStorageAction{Lose: true})
	}
	if name == "concurrent-large-row" {
		hold := r.storage.arm(exportUpload("/part-1"), exportStorageAction{Hold: true})
		r.start(0, true, false)
		exportWaitChannel(t, "large row first exporter held", hold.entered)
		later := r.append(2, 0, "different-large-candidate-")
		r.start(1, true, false)
		done := r.await(later[len(later)-1])
		hold.Release()
		r.await(p.Cursor)
		rows := exportRecords(t, r.storage)
		x.judge("concurrent-large-row", name, done && exportAllOnce(rows, append([]audit.Cursor{p.Cursor}, later...)), "two real exporters with different candidates confirm one authoritative start-index chain", map[string]any{"drained": done, "all_once": exportAllOnce(rows, append([]audit.Cursor{p.Cursor}, later...))})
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
		x.judge("positional-conflict", name, done && equal && readback, "an uncertain positional create reads actual bytes and verifies/reuses the immutable key", map[string]any{"drained": done, "read_back": readback, "equal": equal})
		return
	}
	if !found {
		x.judge("witness-refused", name, false, "real export prepares a referenced row before corruption", map[string]any{"drained": done})
		return
	}
	r.stop(0, false)
	if name == "projection-version" {
		object, _ := r.storage.gcs.Inspect(row.Index)
		r.restoreCursor(initial)
		exportSeedIndex(r.storage, row.Index, object, "export-unsupported-version")
		r.start(0, true, false)
		r.brokers[0].p.Await(t, "audit export: a round left work unexported")
		code, out := r.verify(row, false)
		x.judge("projection-version", name, code == 1 && exportNoWitness(out) && r.cursor(p.Cursor.Generation) == initial, "an unsupported recorded codec is refused rather than reinterpreted under current rules", map[string]any{"verifier_exit": code, "no_witness": exportNoWitness(out), "cursor_unchanged": r.cursor(p.Cursor.Generation) == initial})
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
		if fault == "foreign-manifest" {
			data := bytes.Replace(manifest.Body, []byte(p.Cursor.Generation.String()), []byte(exportFresh()), 1)
			r.storage.seed(exportManifestKey(p.Cursor), gcstest.Seed{ContentType: manifest.ContentType, Body: data, Metadata: manifest.Metadata})
		} else {
			r.storage.seed(exportPartKey(p.Cursor, 1), gcstest.Seed{ContentType: part.ContentType, Body: part.Body, Metadata: part.Metadata})
		}
		code, out := r.verify(row, false)
		r.start(0, true, false)
		r.brokers[0].p.Await(t, "audit export: a round left work unexported")
		unchanged := r.cursor(p.Cursor.Generation) == initial
		x.judge("witness-refused", name+"-"+fault, code == expectedExit && exportNoWitness(out) && unchanged, "missing/corrupt/repeated/reordered/foreign referenced content yields the exact refusal, no witness or progress", map[string]any{"fault": fault, "exit": code, "expected_exit": expectedExit, "no_witness": exportNoWitness(out), "cursor_unchanged": unchanged})
		if x.seed != "" {
			x.e.record("seed-fault-observed", name+"-"+fault, auditPass, x.seed, map[string]any{"fault": fault, "verifier_exit": code})
		}
		r.stop(0, false)
		r.storage.hide(exportPartKey(p.Cursor, 1), false)
		r.storage.seed(exportPartKey(p.Cursor, 1), gcstest.Seed{ContentType: original.ContentType, Body: original.Body, Metadata: original.Metadata})
		r.storage.seed(exportPartKey(p.Cursor, 2), gcstest.Seed{ContentType: third.ContentType, Body: third.Body, Metadata: third.Metadata})
		r.storage.seed(exportManifestKey(p.Cursor), gcstest.Seed{ContentType: manifest.ContentType, Body: manifest.Body, Metadata: manifest.Metadata})
	}
}
