//go:build multiprocess

package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/gcstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var resourceProperties = []string{"container-isolation", "native-piece-bound", "rss-delta", "replay-reference-bytes", "rewind-same-portal", "one-selection-per-row", "continuity-check", "no-source-during-output", "deep-malformed-refused", "source-error-no-progress", "uncertain-connection-discarded", "idle-orphan-bounded", "orphan-cleanup", "orphan-no-eligibility-delay", "backend-resource-observations", "source-xact-within-premise", "source-xact-no-xid", "work-connection-release", "work-pool-no-fallback", "admitted-burst", "archive-v1-immutable", "verifier-process-bound", "ordinary-releases-continue", "judged-large-reference", "native-source-contract", "native-cancellation-observed", "seed-fault-observed"}

func TestAuditRuntimeReaderResources(t *testing.T) {
	// Not parallel: RSS, 500m CPU and source-transaction timing limits are this test's subject.
	if !auditChild() {
		runAuditScenario(t, "reader-resources")
		return
	}
	in := childInputs(t)
	e := openAuditEvidence(t, in)
	selected := runtimeProperties(t, resourceProperties...)
	seed := os.Getenv("AUDIT_SEED")
	switch seed {
	case "", "resources-header-count", "resources-replay-bytes", "resources-deep-malformed":
	default:
		t.Fatal("unknown reader-resource seed")
	}
	// seed-fault-observed belongs to seed controls alone: a run with no seed has no fault to observe.
	if seed == "" {
		resourceUnknown(e, selected, "seed-fault-observed", "no-seed", "this run injects no seeded fault")
	}
	if ok, why := containerAvailable(); !ok {
		for p := range selected {
			e.unknown(auditProperty(p), "container-prerequisite", "Docker-capable Linux CI runner", why)
		}
		t.Fatal("resource execution reached an unavailable Docker prerequisite")
	}
	suite := &resourceSuite{t: t, e: e, selected: selected}
	// Each family runs once per selection: a head group's cross-cutting properties are judged on
	// the rigs of the family it names, and never start another family.
	run := resourceFamilies(selected)
	if run["fixtures"] {
		runResourceFixtures(t, in, e, selected, seed, suite)
	}
	if run["source-failures"] {
		runResourceSourceFailures(t, in, e, selected, suite)
	}
	if run["orphans"] {
		runResourceOrphans(t, in, e, selected, suite)
	}
	if run["connections"] {
		runResourceConnections(t, in, e, selected, suite)
	}
	if run["judged"] {
		runResourceJudgedProof(t, in, e, selected)
	}
	suite.finish()
	// Complete causal failures still reach this receipt. Fatal incomplete setup does not, and
	// neither does a drain or shutdown that failed for a reason no judged property explains.
	if len(suite.unfinished) > 0 {
		e.unknown("", "scenario-complete", "every requested operation finished with a judged outcome", strings.Join(suite.unfinished, "; "))
		return
	}
	e.record("", "scenario-complete", auditPass, "every requested operation finished", "complete")
}
func resourceJudge(e *auditEvidence, selected map[string]bool, p, caseName string, ok bool, want, got any) {
	if selected[p] {
		e.judge(auditProperty(p), caseName, ok, want, got)
	}
}
func resourceUnknown(e *auditEvidence, selected map[string]bool, p, caseName, why string) {
	if selected[p] {
		e.unknown(auditProperty(p), caseName, "complete actual runtime observations", why)
	}
}

// resourceRecord records a verdict of p when the run selected it. An UNKNOWN keeps its reason and
// what was observed.
func resourceRecord(e *auditEvidence, selected map[string]bool, p, caseName string, status auditStatus, why string, want, got any) {
	if !selected[p] {
		return
	}
	if status == auditUnknown {
		raw, _ := json.Marshal(got)
		e.unknown(auditProperty(p), caseName, want, why+"; observed "+string(raw))
		return
	}
	e.judge(auditProperty(p), caseName, status == auditPass, want, got)
}

// resourceSourceError is the first error a failed export round logged after the broker's first
// `after` such rounds, or "" when none has.
func resourceSourceError(b *containedBroker, after int) string {
	rows := recordsWith(b.Log(), "audit export: a round left work unexported", nil)
	if len(rows) <= after {
		return ""
	}
	s, _ := rows[after]["error"].(string)
	return s
}
func resourceHasRow(s *gcstest.GCS, p auditPublished, tail string) bool {
	_, ok := s.Inspect(exportRowPrefix(p.Cursor) + tail)
	return ok
}

func runResourceFixtures(t *testing.T, in auditInputs, e *auditEvidence, selected map[string]bool, seed string, suite *resourceSuite) {
	r := newResourceRig(t, in, e, suite)
	fs := []auditFixture{auditFixtureRewind(), auditFixtureDeep(10001)}
	heavy := selected["rss-delta"] || selected["native-piece-bound"]
	compressible := -1
	if heavy {
		fs = append(fs, auditFixtureLegacy128())
		if in.label == "head" {
			fs = append(fs, auditFixtureLegacyLarger())
		}
		// An 8-MiB row, the admitted record budget, exported with the large rows.
		fs = append(fs, auditFixture{Name: "admitted-page", Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("wide", fixtureString(auditFixturePart{"w", 8 << 20})))})
		// A row small when stored and far above the run bound decoded: a run deciding by stored
		// size would buffer it whole.
		compressible = len(fs)
		fs = append(fs, auditFixtureCompressible())
	}
	if selected["archive-v1-immutable"] {
		fs = append(fs, auditFixture{Name: "backfill-independent", Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("payload", fixtureText("immutable inline source")))})
	}
	// Rows a run serves, one of them replaying, for the run half of one-selection-per-row.
	candidate := -1
	if selected["one-selection-per-row"] {
		candidate = len(fs)
		fs = append(fs, resourceRunReplayFixtures()...)
	}
	// The compressible row is staged under lz4 TOAST compression; publishing copies its stored
	// value as it is.
	staged := fs
	if compressible >= 0 {
		staged = slices.Delete(slices.Clone(fs), compressible, compressible+1)
	}
	stageAuditFixtures(t, r.ctx, r.admin, staged...)
	if compressible >= 0 {
		stageCompressedAuditFixture(t, r.ctx, r.admin, fs[compressible])
	}
	r.start()
	r.warm()
	if in.label == "head" || heavy {
		r.warmAnother()
	}
	var holds []*gcstest.Hold
	for _, s := range r.stands {
		holds = append(holds, s.HoldNextUpload())
	}
	defer func() {
		for _, h := range holds {
			h.Release()
		}
	}()
	// The relay-0 hook and its sampler feed backend-resource-observations alone.
	var backend *backendResources
	if selected["backend-resource-observations"] {
		backend = startBackendResources(t, r.ctx, r.dsn, r.relays[0])
	}
	baseline := make([]procStatus, len(r.brokers))
	resetOK := make([]bool, len(r.brokers))
	for i, b := range r.brokers {
		isolation := b.Isolation(t)
		resourceJudge(e, selected, "container-isolation", "effective-launch", isolation.Valid, "host network, 1GiB memory/no swap, 500m CPU, non-root, read-only root and image volumes, no IPC or writable staging", isolation)
		resetOK[i], _ = b.ClearRefs(t)
		baseline[i], _ = b.Status(t)
	}
	// Keep the first broker's CAS at its client Execute, not a database lock, so the second broker
	// reads the same immutable batch into a separate bucket. Its deliberately held writer is not a
	// live source transaction and does not enter the source premise.
	var armed atomic.Bool
	casRelease := make(chan struct{})
	var casOnce sync.Once
	defer casOnce.Do(func() { close(casRelease) })
	stopCAS := r.relays[0].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		if armed.Load() && strings.HasPrefix(sourceSQL(s.SQL), "update audit_export_cursor ") {
			return pgrelay.Steering{Hold: casRelease}
		}
		return pgrelay.Steering{}
	})
	defer stopCAS()
	seeded := &resourceSeedRewrite{}
	if seed == "resources-header-count" {
		var steered atomic.Bool
		r.relays[0].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
			if sourceSQL(s.SQL) == "fetch absolute 1 from audit_projection_v1" && !steered.Swap(true) {
				return pgrelay.Steering{Rewrite: func(k byte, b []byte) (byte, []byte, bool) {
					if k == 'D' {
						cols, err := pgrelay.DataRowColumns(b)
						if err == nil && len(cols) == resourceColumns && len(cols[resourceColumnCounts+6]) == 8 {
							count := cols[resourceColumnCounts+6]
							binary.BigEndian.PutUint64(count, binary.BigEndian.Uint64(count)+1)
							seeded.mark(s.Conn, s.Ordinal)
							return k, pgrelay.EncodeDataRow(cols), false
						}
					}
					return k, b, false
				}}
			}
			return pgrelay.Steering{}
		})
	}
	if seed == "resources-replay-bytes" {
		installResourceReplayRewrite(r.relays[0], seeded)
	}
	// Each reader's own failed export rounds so far: a later wait on a reader counts only its own.
	beforeErrors := make([]int, len(r.brokers))
	for i := range r.brokers {
		beforeErrors[i] = r.failedRounds(i)
	}
	published := make([]auditPublished, 0, len(fs))
	r.snapshotIndexKeys()
	if _, err := r.admin.Exec(r.ctx, "begin"); err != nil {
		t.Fatal(err)
	}
	// The measured window holds the export and the ordinary releases c-reader-resources names, and
	// no other load: a grant-log reader of an 8-MiB row would add its own copies of that row to the
	// reader's VmHWM and its CPU to the fills' duration. Admitted grant-log pages saturating the
	// work pool are the connections group's admitted-burst proof, on readers of their own.
	for _, f := range fs {
		p := publishAuditFixture(t, r.ctx, r.admin, f.Name)
		published = append(published, p)
		if f.Name == "backfill-independent" {
			if _, err := r.admin.Exec(r.ctx, `insert into audit_facts_backfill(source_generation,audit_id,at,facts,frozen_at) values($1,$2,$3,'{"reason":"later frozen value"}',clock_timestamp())`, p.Cursor.Generation.String(), p.Identity.AuditID, p.Identity.At); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := r.admin.Exec(r.ctx, "commit"); err != nil {
		t.Fatal(err)
	}
	armed.Store(len(r.brokers) > 1)
	// The drain's ordinary releases are those from here on: the warm releases came before it.
	releasesBefore, _ := r.releaseCounts()
	releaseCtx, stopReleases := context.WithCancel(r.ctx)
	releaseDone := make(chan struct{})
	go func() {
		defer close(releaseDone)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-releaseCtx.Done():
				return
			case <-ticker.C:
				r.releaseWithContext(releaseCtx)
			}
		}
	}()
	defer func() { stopReleases(); <-releaseDone }()
	// Observe both source lifetime and serving availability while storage itself is held.
	_ = testwait.Holds(testwait.Bounded(t, 3*time.Minute, time.Second), 100*time.Millisecond, func() bool {
		select {
		case <-holds[0].Entered():
			return true
		default:
			return r.failedRounds(0) > beforeErrors[0] || r.brokers[0].state(t) != readerRunning
		}
	})
	// Only an actually entered upload is a held output. A source error that ended the wait is not.
	held := false
	select {
	case <-holds[0].Entered():
		held = true
	default:
	}
	openSources := resourceOpenSources(r.relays[0].Transactions())
	releaseOK := r.release()
	for _, h := range holds {
		h.Release()
	}
	heldStatus, heldWhy := resourceGate(held, "no upload reached its hold, so no output was held", openSources == 0)
	resourceRecord(e, selected, "no-source-during-output", "held-upload", heldStatus, heldWhy, "no source transaction or portal while an upload is held", map[string]any{"upload_reached": held, "open_sources": openSources})
	resourceJudge(e, selected, "ordinary-releases-continue", "held-upload", releaseOK, "real CLI release succeeds while upload is held", map[string]any{"release_ok": releaseOK})
	// keys[i][j] is fixture j's index key as reader i's wait found it, and stands[i][j] the stand
	// that holds it: reader i's own, or another reader's when that one's advance outran reader i.
	keys := make([][]string, len(r.brokers))
	stands := make([][]*gcstest.GCS, len(r.brokers))
	waits := make([][]auditStatus, len(r.brokers))
	for i := range keys {
		keys[i] = make([]string, len(fs))
		stands[i] = make([]*gcstest.GCS, len(fs))
		waits[i] = make([]auditStatus, len(fs))
	}
	complete := true
	for i := range r.brokers {
		for j, p := range published {
			var holder int
			keys[i][j], holder, waits[i][j] = r.awaitRow(i, p, beforeErrors[i])
			stands[i][j] = r.stands[holder]
			complete = complete && waits[i][j] == auditPass
		}
		if i == 1 {
			casOnce.Do(func() { close(casRelease) })
		}
	}
	casOnce.Do(func() { close(casRelease) })
	stopReleases()
	<-releaseDone
	released, failedReleases := r.releaseCounts()
	// The held-upload release is one of them, so a ticker release that ran is a second.
	resourceJudge(e, selected, "ordinary-releases-continue", "through-complete-source-read", released-releasesBefore > 1 && failedReleases == 0, "ordinary real CLI releases continue through the complete source read", map[string]any{"releases": released, "drain_releases": released - releasesBefore, "failed": failedReleases})
	// Whether the drain completed and served is read whatever this run selected, so a control that
	// judges a few properties never counts a drain that broke for another reason as its catch. An
	// OOM-killed reader answers nothing more: its state is read before any request is sent to it.
	drain := resourceDrain{Complete: complete, Served: releaseOK && failedReleases == 0}
	isolations := make([]containerIsolation, len(r.brokers))
	for i, b := range r.brokers {
		isolations[i] = b.Isolation(t)
		drain.OOM = drain.OOM || isolations[i].OOMKilled
		drain.FailedRounds = append(drain.FailedRounds, auditFailedRoundClasses(b.Log(), beforeErrors[i]))
	}
	defer func() {
		if !drain.explained(selected) {
			raw, _ := json.Marshal(drain)
			suite.incomplete("the measured drain did not complete and serve, and no judged cause explains it: " + string(raw))
		}
	}()
	for i, b := range r.brokers {
		// A stopped reader answers no request; its log is already complete.
		if !isolations[i].OOMKilled && b.state(t) == readerRunning {
			awaitLogCaughtUp(t, b.brokerProcess)
		}
	}
	// Each observed result row is the complete native DataRow, not just its bytea field, of a
	// per-row fill's FETCH or a run's.
	maxRow := int64(0)
	pieces := 0
	for _, relay := range r.relays {
		for _, s := range relay.Statements() {
			if q := sourceSQL(s.SQL); strings.HasPrefix(q, "fetch ") && auditProjectionSQL(q) {
				maxRow = max(maxRow, s.MaxRow)
				pieces += s.Rows
			}
		}
		safeRelayCapture(t, relay)
	}
	pieceStatus, pieceWhy := resourcePieceVerdict(pieces, maxRow, complete)
	resourceRecord(e, selected, "native-piece-bound", "complete-encoded-datarows", pieceStatus, pieceWhy, "every complete encoded native DataRow of a complete export <=524288 bytes", map[string]any{"rows": pieces, "max_bytes": maxRow, "complete": complete})
	for i, b := range r.brokers {
		peak, _ := b.Status(t)
		// Each fill of the measured legacy rows this reader logged, with its fragments: the delta
		// counts only with the fill cap's fragments staged.
		legacyFills, capStaged := resourceLegacyFills(b.Log(), fs, published)
		status, why := resourceRSSVerdict(resourceRSS{ResetOK: resetOK[i], Baseline: baseline[i], Peak: peak, OOM: isolations[i].OOMKilled, Viable: drain.Complete && drain.Served, CapStaged: capStaged})
		resourceRecord(e, selected, "rss-delta", "reader-"+strconv.Itoa(i), status, why, "peak VmHWM minus warmed post-reset idle VmRSS <=65536 KiB through a complete export with every ordinary request served, with at least one fill of the measured legacy reads staging auditexport.FillFragments fragments", map[string]any{"reset": resetOK[i], "baseline_kib": baseline[i].VmRSS, "peak_kib": peak.VmHWM, "delta_kib": peak.VmHWM - baseline[i].VmRSS, "oom": isolations[i].OOMKilled, "drain": drain, "fill_fragments": auditexport.FillFragments, "legacy_fills": legacyFills, "cap_staged": capStaged})
	}
	// The compressible row tests a run's bound only when it is small when stored and far above the
	// bound decoded, as read once the measured window is over.
	if compressible >= 0 {
		status, why, observed := resourceCompressibleRow(t, r, published[compressible])
		resourceRecord(e, selected, "rss-delta", "compressible-row-small-when-stored", status, why, "the seeded compressible row is stored below the run bound and decodes to at least 60 MiB, which a run deciding by stored size would buffer whole", observed)
	}
	// Assertion-fail seed: only a rewritten header count that reached the broker's fill and that
	// the head refuses for continuity fails the property. No injection, or a substitute error, is
	// UNKNOWN.
	if seed == "resources-header-count" {
		reached, reach := seeded.reached(r.relays[0])
		resourceSeedObserved(e, selected, "header-count-rewrite", reached, reach)
		err := resourceSourceError(r.brokers[0], beforeErrors[0])
		causal := resourceContinuityRefusal(err)
		obs := map[string]any{"injection_reached_fill": reached, "continuity_refused": causal, "source_error": err != "", "source_error_class": auditRoundErrorClass(err), "complete": complete}
		switch {
		case !reached:
			resourceUnknown(e, selected, "continuity-check", "seeded-header", "no rewritten native header count reached the broker's fill")
		case causal:
			drain.Causes = append(drain.Causes, "continuity-check")
			resourceJudge(e, selected, "continuity-check", "seeded-header", false, "valid source coordinates and header continuity", obs)
		case err == "" && complete:
			resourceJudge(e, selected, "continuity-check", "seeded-header", true, "valid source coordinates and header continuity", obs)
		default:
			resourceUnknown(e, selected, "continuity-check", "seeded-header", "the corrupted header count produced a substitute outcome, not its continuity refusal")
		}
		return
	}
	// Assertion-fail seed: the rewritten replay must reach the seeded broker's archive, where the
	// independent reference differs. No injection, or a refusal instead, is UNKNOWN.
	if seed == "resources-replay-bytes" {
		reached, reach := seeded.reached(r.relays[0])
		resourceSeedObserved(e, selected, "replay-bytes-rewrite", reached, reach)
		switch {
		case !reached:
			resourceUnknown(e, selected, "replay-reference-bytes", "seeded-replay", "no rewritten replayed native DataRow reached the broker's fill")
		case !complete:
			resourceUnknown(e, selected, "replay-reference-bytes", "seeded-replay", "the head refused the rewritten replay instead of archiving it; not this control's causal path")
		default:
			for j, p := range published {
				equal, obs := compareResourceReference(t, fs[j], p, stands[0][j], keys[0][j])
				resourceJudge(e, selected, "replay-reference-bytes", fs[j].Name+"-seeded-read-0", equal, "all reconstructed bytes equal independent reference", obs)
			}
		}
		return
	}
	if !complete {
		// Only the refusal a property names is its causal failure: the native NO SCROLL error for
		// rewind-same-portal, a header, segment or ordinal refusal for continuity-check. Any other
		// end leaves both unjudged, and each fixture row a reader never archived fails its
		// complete reference read.
		err := resourceSourceError(r.brokers[0], beforeErrors[0])
		noScroll := strings.Contains(err, "55000")
		continuity := resourceContinuityRefusal(err)
		if noScroll {
			drain.Causes = append(drain.Causes, "rewind-same-portal")
		}
		if continuity {
			drain.Causes = append(drain.Causes, "continuity-check")
		}
		obs := map[string]any{"native_no_scroll_error": noScroll, "continuity_refusal": continuity, "source_error": err != "", "source_error_class": auditRoundErrorClass(err), "failed_round_classes": drain.FailedRounds, "complete": false}
		status, why := resourceGate(noScroll, "the drain ended without the native NO SCROLL refusal, SQLSTATE 55000", false)
		resourceRecord(e, selected, "rewind-same-portal", "native-rewind", status, why, "complete rewind with one SCROLL portal", obs)
		status, why = resourceGate(continuity, "the drain ended without a header, segment or ordinal refusal", false)
		resourceRecord(e, selected, "continuity-check", "native-positioning", status, why, "complete native row with checked header/absolute mapping", obs)
		for j := range published {
			for i := range r.brokers {
				switch waits[i][j] {
				case auditFail:
					resourceJudge(e, selected, "replay-reference-bytes", fs[j].Name+"-read-"+strconv.Itoa(i), false, "the complete archived row equals its independent reference", obs)
				case auditUnknown:
					resourceRecord(e, selected, "replay-reference-bytes", fs[j].Name+"-read-"+strconv.Itoa(i), auditUnknown, "the reader's log stream ended and docker could not say whether its container stopped", "the complete archived row equals its independent reference", obs)
				}
			}
		}
		return
	}
	for j, p := range published {
		for i := range r.brokers {
			equal, obs := compareResourceReference(t, fs[j], p, stands[i][j], keys[i][j])
			resourceJudge(e, selected, "replay-reference-bytes", fs[j].Name+"-read-"+strconv.Itoa(i), equal, "all reconstructed bytes equal independent reference", obs)
			if fs[j].Name == "backfill-independent" {
				resourceJudge(e, selected, "archive-v1-immutable", "backfilled-null-facts", equal, "archive v1 keeps own SQL NULL facts despite later side-table facts", obs)
			}
		}
	}
	// Close backend source admission before taking the common source/log snapshot. Measured
	// sources, their completion callbacks and the sampler drain first; Report keeps its connection.
	deadline := time.Now().Add(testwait.Bounded(t, 3*time.Minute, time.Second))
	if backend != nil {
		backend.Cut(deadline)
	}
	txs, sourceLog, quiet := resourceQuietSnapshot(r.relays[0], r.brokers[0].Log, deadline)
	if backend != nil {
		backend.boundary.finish(txs)
	}
	attribution := resourceSnapshotAttribution(sourceLog, txs, quiet)
	status, why := attribution.selectionStatus()
	resourceRecord(e, selected, "one-selection-per-row", "caller-fill-boundary", status, why, "each row/read/fill joins its actual native transaction, one selection and portal across every pure Window", attribution)
	if selected["one-selection-per-row"] {
		// Each reader's exporter keeps running rounds on its own ticker after the releases stop,
		// so each reader's snapshot waits for its own quiet source set under the same deadline.
		for i := 1; i < len(r.brokers); i++ {
			otherTxs, otherLog, otherQuiet := resourceQuietSnapshot(r.relays[i], r.brokers[i].Log, deadline)
			other := resourceSnapshotAttribution(otherLog, otherTxs, otherQuiet)
			status, why := other.selectionStatus()
			resourceRecord(e, selected, "one-selection-per-row", "caller-fill-boundary-reader-"+strconv.Itoa(i), status, why, "each row/read/fill joins its actual native transaction", other)
		}
	}
	// A run selects each of its rows once: one DECLARE, FETCH FORWARD alone and each native row
	// once. It is judged only once a run was seen serving a row whose projection replays, its
	// transaction still open while that projection ran, so that a replay could have reselected.
	if candidate >= 0 {
		reads := resourceRunReads(txs)
		served, open := resourceRunServedOpen(txs, published[candidate].Identity)
		replays, replay := resourceRowReplays(t, r, published[candidate])
		perRow, left := resourceRowPerRowServed(sourceLog, published[candidate].Identity)
		observed := map[string]any{"runs": reads, "candidate_served_by_a_run": served, "run_open_through_its_projection": open, "candidate_replays": replay, "candidate_per_row_fills": perRow, "candidate_left_a_run": left}
		status, why := resourceGate(served && open && replays && perRow == 0 && !left, "no run was seen serving the replaying candidate row with its transaction open while the row's projection ran", reads.ok())
		resourceRecord(e, selected, "one-selection-per-row", "run-rows", status, why, "each run transaction declares its NO SCROLL portal once, sends FETCH FORWARD alone and no other selection, and its FETCHes answer each row's header and spans once, through the replays of a run-served row", observed)
	}
	rewind, rewindJoined := resourceObservedRewind(resourceIdentity(published[0].Identity), attribution)
	rewindStatus, rewindWhy := resourceGate(rewindJoined, "the measured row lacks an unambiguous native read/fill join", rewind.MaxBackward > 8192)
	resourceRecord(e, selected, "rewind-same-portal", "measured-8388641-byte-scalar", rewindStatus, rewindWhy, "backward native reposition of this published row's exact 8388641-byte scalar inside one fill exceeds 8192 bytes; redacted interval [11,31)", rewind)
	resourceJudge(e, selected, "continuity-check", "native-header-and-absolute", complete, "all header/count and coordinate checks passed through full EOF", map[string]any{"rows": pieces, "complete": complete})
	// The source premise of every relay of this rig is judged once, in resourceSuite.finish; the
	// rig's 100-ms samples so far are kept here as a parser fixture.
	samples := r.monitor.Samples()
	safeSamples := make([]map[string]any, 0, len(samples))
	for _, s := range samples {
		safeSamples = append(safeSamples, map[string]any{"at": s.At, "pid": s.PID, "state": s.State, "xact_start": s.XactStart, "backend_xid": s.BackendXID, "backend_xmin": s.BackendXmin})
	}
	raw, _ := json.Marshal(safeSamples)
	auditFixtureCapture(t, "pg-stat-activity-sample.json", []string{"SQL", "select pid,state,xact_start,backend_xid,backend_xmin from pg_stat_activity where pid=any($1)", "interval=100ms"}, string(raw), 0)
	if selected["backend-resource-observations"] {
		report, err := backend.Report(r.ctx, attribution)
		if err != nil {
			resourceRecord(e, selected, "backend-resource-observations", "isolated-inputs-for-staging", auditUnknown, err.Error(), "per-operation peaks, temp costs, settings, row costs and headroom", report)
		} else {
			e.judge("backend-resource-observations", "isolated-inputs-for-staging", true, "measurements only; the staging headroom check decides the aggregate production verdict", report)
		}
	}
	for j, p := range published {
		deep := fs[j].Name == "deep-10001" && selected["deep-malformed-refused"]
		// The verifier run feeds verifier-process-bound and, on a run with no seed, the deep
		// fixture's valid-native-depth.
		var result containedRun
		if selected["verifier-process-bound"] || deep && seed == "" {
			result = runContained(t, containedOptions{Binary: in.broker, Env: []string{"BROKER_SECRETS_STORE=memory", "BROKER_AUDIT_TEST_GCS_URL=" + stands[0][j].URL()}, Args: []string{"audit-export", "verify", "--bucket", "audit-resource-fixture", "--index", keys[0][j], "--row-id", strconv.FormatInt(p.Identity.AuditID, 10)}, Name: "verifier"})
			resourceJudge(e, selected, "verifier-process-bound", fs[j].Name, result.Exit == 0 && result.Isolation.Valid && !result.OOMKilled && strings.Contains(result.Output, "PASS:"), "complete independent verifier process stays within 1GiB", map[string]any{"exit": result.Exit, "oom": result.OOMKilled, "isolation_valid": result.Isolation.Valid})
		}
		if deep {
			runResourceDeepVariants(t, e, selected, in, stands[0][j], keys[0][j], p, seed, result)
		}
	}
	if selected["native-source-contract"] {
		resourceNativeSourceContract(t, r, e, published[0])
	}
}

// resourceOpenSources counts the export source transactions of txs still open: per-row fills,
// runs and discoveries. The lag sampler runs beside an upload by design.
func resourceOpenSources(txs []pgrelay.Transaction) int {
	n := 0
	for _, tx := range txs {
		if resourceIsSource(tx) && tx.End.IsZero() {
			n++
		}
	}
	return n
}

// resourceRowPerRowServed counts successful per-row fills of this exact row and observes
// whether its own run fill left the run. An id range cannot establish that membership.
func resourceRowPerRowServed(log string, identity audit.ProjectionIdentity) (fills int, left bool) {
	row := resourceIdentity(identity)
	for _, line := range recordsWith(log, "audit projection fill", nil) {
		if observed, ok := resourceLogIdentity(line); ok && observed == row && line["success"] == true {
			fills++
		}
	}
	for _, line := range recordsWith(log, "audit projection run fill", nil) {
		if observed, ok := resourceLogIdentity(line); ok && observed == row && line["left"] == true {
			left = true
		}
	}
	return fills, left
}

// resourceLegacyFills is each fill a reader logged of the measured legacy rows of fs, published as
// published (auditFixtureLegacy128 and auditFixtureLegacyLarger), by fixture name, with its
// fragments (exportFill), and whether at least one of them staged auditexport.FillFragments
// fragments: rss-delta's precondition that the 64-MiB delta was measured with the cap's fragments
// staged.
func resourceLegacyFills(log string, fs []auditFixture, published []auditPublished) (map[string][]exportFill, bool) {
	measured := map[string]bool{auditFixtureLegacy128().Name: true, auditFixtureLegacyLarger().Name: true}
	byRow := exportLogFills(log)
	fills := map[string][]exportFill{}
	staged := false
	for j, f := range fs {
		if !measured[f.Name] || j >= len(published) {
			continue
		}
		fills[f.Name] = byRow[published[j].Identity.AuditID]
		for _, fill := range fills[f.Name] {
			staged = staged || fill.Success && fill.Complete && fill.Fragments == auditexport.FillFragments
		}
	}
	return fills, staged
}

func TestAuditResourceLegacyFillsRequireTheMeasuredCap(t *testing.T) {
	t.Parallel()
	legacy, other := auditFixtureLegacy128(), auditFixtureRewind()
	published := []auditPublished{
		{Identity: audit.ProjectionIdentity{AuditID: 11}},
		{Identity: audit.ProjectionIdentity{AuditID: 12}},
	}
	line := func(id int64, fragments int, success bool) map[string]any {
		return map[string]any{
			"message": "audit projection fill", "audit_id": id, "read": 1, "fill": 2,
			"bytes": exportFillCapBytes, "fragments": fragments, "ended": "buffer", "success": success,
		}
	}
	for _, c := range []struct {
		name    string
		lines   []map[string]any
		staged  bool
		records int
	}{
		{"legacy stages cap", []map[string]any{line(11, auditexport.FillFragments, true)}, true, 1},
		{"legacy stops below cap", []map[string]any{line(11, auditexport.FillFragments-1, true)}, false, 1},
		{"another row stages cap", []map[string]any{line(12, auditexport.FillFragments, true)}, false, 0},
		{"failed legacy fill", []map[string]any{line(11, auditexport.FillFragments, false)}, false, 1},
		{"cap not observed", nil, false, 0},
	} {
		fills, staged := resourceLegacyFills(attributionLog(c.lines...), []auditFixture{legacy, other}, published)
		if staged != c.staged || len(fills[legacy.Name]) != c.records || len(fills) != 1 {
			t.Errorf("%s: staged=%t, fills=%+v; want staged=%t and %d legacy fills only", c.name, staged, fills, c.staged, c.records)
		}
	}
}

// resourceCompressibleRow reads the seeded compressible row as stored and decoded, once the
// measured window is over. It is PASS when the row is stored below the run bound and decodes to at
// least auditCompressibleBytes, so that a run deciding by stored size would buffer it whole, and
// UNKNOWN when the server stored it larger, as without lz4 TOAST compression. It keeps sizes and
// the compression method's name.
func resourceCompressibleRow(t *testing.T, r *resourceRig, p auditPublished) (auditStatus, string, map[string]any) {
	t.Helper()
	var stored int64
	var method *string
	if err := r.admin.QueryRow(r.ctx, `select pg_column_size(detail), pg_column_compression(detail) from audit where source_generation=$1::uuid and id=$2`, p.Cursor.Generation.String(), p.Identity.AuditID).Scan(&stored, &method); err != nil {
		t.Fatal("read the compressible row's stored size: ", err)
	}
	decoded, err := exportDecodedRunBytes(r.ctx, r.admin, p.Cursor.Generation.String(), p.Identity.AuditID)
	if err != nil {
		t.Fatal("read the compressible row's decoded size: ", err)
	}
	observed := map[string]any{"stored_bytes": stored, "compression": method, "decoded_run_bytes": decoded, "run_bound_bytes": exportRunRowBytes}
	status, why := resourceGate(stored < exportRunRowBytes, "the compressible row is not stored below the run bound, so a run deciding by stored size would not keep it", decoded >= auditCompressibleBytes)
	return status, why, observed
}

// installResourceReplayRewrite seeds resources-replay-bytes: it changes one native row's bytes at
// the same position on every replay, and nothing else. Its target is the first DataRow with data
// that a replayed per-row-fill FETCH answers. From then on, each DataRow that a replayed
// per-row-fill FETCH answers with the target's identity and span coordinates (columns 0-8) has the
// low bit of its last data byte (column 13) flipped, in the same fill's later replays and in later
// fills' replays alike. It changes every replay, not only the first, because the first replay can
// be a lookahead or rewind read whose bytes are not the ones the fill writes. A fill's first read of
// the row is never changed, and no other column is, so the row's continuity metadata stays valid.
func installResourceReplayRewrite(relay *pgrelay.Relay, changed *resourceSeedRewrite) {
	// Each portal is tracked alone. A replay is a FETCH after a MOVE back below the highest native
	// row that same portal already fetched; a new fill's DECLARE resets that record. Only a per-row
	// fill replays on the wire: a run answers its replays from its buffer, and its FETCH FORWARD
	// statements are no fill's.
	var mu sync.Mutex
	pos := map[int]int64{}
	seen := map[int]int64{}
	replay := map[int]bool{}
	relay.Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		q := sourceSQL(s.SQL)
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasPrefix(q, "declare audit_projection_v1 "):
			pos[s.Conn], seen[s.Conn], replay[s.Conn] = 0, 0, false
		case q == "fetch absolute 1 from audit_projection_v1":
			pos[s.Conn] = 1
			seen[s.Conn] = max(seen[s.Conn], 1)
		case strings.HasPrefix(q, "move absolute ") && strings.HasSuffix(q, " in "+auditFillCursor):
			v, _ := strconv.ParseInt(strings.Fields(q)[2], 10, 64)
			replay[s.Conn] = v < seen[s.Conn]
			pos[s.Conn] = v
		case strings.HasPrefix(q, "fetch forward ") && strings.HasSuffix(q, " from "+auditFillCursor):
			k, _ := strconv.ParseInt(strings.Fields(q)[2], 10, 64)
			isReplay := replay[s.Conn]
			replay[s.Conn] = false
			pos[s.Conn] += k
			seen[s.Conn] = max(seen[s.Conn], pos[s.Conn])
			if isReplay {
				return pgrelay.Steering{Rewrite: func(k byte, b []byte) (byte, []byte, bool) {
					if k == 'D' {
						cols, err := pgrelay.DataRowColumns(b)
						if err == nil && len(cols) == resourceColumns && len(cols[resourceColumnData]) > 0 {
							// place is the payload through resourceColumnOffset: the column count,
							// then the row's identity and span coordinates, each with its length.
							place := 2
							for _, col := range cols[:resourceColumnOffset+1] {
								place += 4 + len(col)
							}
							if changed.targets(b[:place]) {
								data := cols[resourceColumnData]
								data[len(data)-1] ^= 1
								changed.mark(s.Conn, s.Ordinal)
								return k, pgrelay.EncodeDataRow(cols), false
							}
						}
					}
					return k, b, false
				}}
			}
		}
		return pgrelay.Steering{}
	})
}

// resourceSeedRewrite records where a seeded relay rewrite changed native DataRows: the newest
// statement whose answer it actually changed and, for the replay rewrite, its target row's identity
// and span coordinates as the wire holds them. It keeps no row data.
type resourceSeedRewrite struct {
	mu            sync.Mutex
	target        string
	changed       bool
	conn, ordinal int
}

// mark records conn's statement ordinal as the newest one whose answer the rewrite changed.
func (w *resourceSeedRewrite) mark(conn, ordinal int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.changed, w.conn, w.ordinal = true, conn, ordinal
}

// targets reports whether place, a DataRow's column count and columns 0-8 as the wire holds them,
// is the target row's, and makes it the target when there is none yet.
func (w *resourceSeedRewrite) targets(place []byte) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.target == "" {
		w.target = string(place)
	}
	return string(place) == w.target
}

// reached reports whether the changed answer reached the code under test: the broker's connection
// sent a later statement after the rewritten one, so the fill read that answer and acted on it.
func (w *resourceSeedRewrite) reached(relay *pgrelay.Relay) (bool, map[string]any) {
	w.mu.Lock()
	changed, conn, ordinal := w.changed, w.conn, w.ordinal
	w.mu.Unlock()
	obs := map[string]any{"rewritten": changed}
	if !changed {
		return false, obs
	}
	for _, s := range relay.Statements() {
		if s.Conn == conn && s.Ordinal == ordinal {
			obs["rewritten_sql"], obs["pid"], obs["rewrite_action"] = sourceSQL(s.SQL), s.PID, string(s.Steered)
		}
		if s.Conn == conn && s.Ordinal > ordinal {
			obs["next_sql"] = sourceSQL(s.SQL)
			return obs["rewrite_action"] == string(pgrelay.ActionRewrite), obs
		}
	}
	return false, obs
}

// resourceSeedObserved judges seed-fault-observed: the seeded fault was injected and reached the
// code under test. A missing observation is UNKNOWN, never a pass.
func resourceSeedObserved(e *auditEvidence, selected map[string]bool, caseName string, reached bool, observed map[string]any) {
	if !reached {
		resourceUnknown(e, selected, "seed-fault-observed", caseName, "the seeded fault was not observed reaching the code under test")
		return
	}
	resourceJudge(e, selected, "seed-fault-observed", caseName, true, "the seeded fault was injected and reached the code under test", observed)
}

// runResourceDeepVariants judges deep-malformed-refused. With no seed, valid is the deep fixture's
// own verifier run, which must verify to EOF.
func runResourceDeepVariants(t *testing.T, e *auditEvidence, selected map[string]bool, in auditInputs, stand *gcstest.GCS, key string, p auditPublished, seed string, valid containedRun) {
	obj, ok := stand.Inspect(key)
	if !ok {
		t.Fatal("deep fixture index absent")
	}
	if seed == "" {
		if !valid.Isolation.Valid || valid.OOMKilled {
			resourceUnknown(e, selected, "deep-malformed-refused", "valid-native-depth", "the verifier container did not run under its declared isolation")
			return
		}
		verified := valid.Exit == exitArchiveVerified && strings.Contains(valid.Output, "PASS:")
		resourceJudge(e, selected, "deep-malformed-refused", "valid-native-depth", verified, "actual native source above depth 10000 verifies to EOF", map[string]any{"depth": 10001, "audit_id": p.Identity.AuditID, "exit": valid.Exit, "verified": verified})
		return
	}
	if seed != "resources-deep-malformed" {
		return
	}
	// Handled-fault seed: the unchanged head must refuse each malformed copy with its native JSON
	// syntax refusal. A missing injection or a harness failure is UNKNOWN; any other outcome FAILs.
	for _, variant := range []string{"mismatched-bracket", "missing-value-comma"} {
		copyStand := gcstest.ServeGCS(t, "audit-resource-fixture")
		body := append([]byte(nil), obj.Body...)
		needle := []byte(strings.Repeat("[", 10001) + "0" + strings.Repeat("]", 10001))
		at := strings.Index(string(body), string(needle))
		if at < 0 {
			t.Fatal("deep source did not reconstruct the independently specified nested arrays")
		}
		if variant == "mismatched-bracket" {
			body[at+10002] = '}'
		} else {
			body[at+10001] = ','
		}
		body, metadata, err := resourceRehashInline(body, obj.Metadata, p.Cursor.Position())
		if err != nil {
			t.Fatal(err)
		}
		reference, seeded := sha256.Sum256(obj.Body), sha256.Sum256(body)
		injected := reference != seeded
		copyStand.SeedObject(key, gcstest.Seed{ContentType: obj.ContentType, Body: body, Metadata: metadata})
		result := runContained(t, containedOptions{Binary: in.broker, Env: []string{"BROKER_SECRETS_STORE=memory", "BROKER_AUDIT_TEST_GCS_URL=" + copyStand.URL()}, Args: []string{"audit-export", "verify", "--bucket", "audit-resource-fixture", "--index", key, "--row-id", strconv.FormatInt(p.Identity.AuditID, 10)}, Name: "deep-control"})
		// The fault reached the verifier only if it read the seeded object from the stand.
		read := false
		for _, request := range copyStand.Requests() {
			read = read || strings.HasPrefix(request, "GET ") && strings.HasSuffix(request, "/o/"+key)
		}
		refused := result.Exit == 4 && strings.Contains(result.Output, "row json")
		obs := map[string]any{"injected": injected, "seeded_object_read": read, "reference_sha256": hex.EncodeToString(reference[:]), "seeded_sha256": hex.EncodeToString(seeded[:]), "exit": result.Exit, "syntax_refusal": refused, "witness": strings.Contains(result.Output, `"source_generation"`)}
		resourceSeedObserved(e, selected, "deep-"+variant, injected && read, obs)
		switch {
		case !injected || !read:
			resourceUnknown(e, selected, "deep-malformed-refused", variant, "the seeded object did not differ from its reference digest or the verifier never read it")
		case !result.Isolation.Valid || result.OOMKilled:
			resourceUnknown(e, selected, "deep-malformed-refused", variant, "the verifier container did not run under its declared isolation")
		default:
			resourceJudge(e, selected, "deep-malformed-refused", variant, refused, "the native verifier refuses the malformed deep copy as corrupt row json (exit 4) with no substitute error", obs)
		}
	}
}
