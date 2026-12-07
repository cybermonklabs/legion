//go:build multiprocess

package main

import (
	"bytes"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
)

// exportErrorSites are the matrix's source error sites: five of the per-row fill, each after a
// confirmed fragment of its row, and the run site, a run's FETCH FORWARD after an earlier row of
// that run was projected (exportRunErrorCell).
var exportErrorSites = []string{"first-fetch", "mid-scalar-fetch", "rewind-move-absolute", "post-rewind-fetch", "header-fetch", exportRunErrorSite}

// exportRunErrorSite is the matrix's run site.
const exportRunErrorSite = "run-fetch-forward"

// exportCandidateRow is a native row holding a state element's payload piece that lies wholly
// inside the element's candidate.
type exportCandidateRow struct {
	element int
	piece   int64
}

// exportCandidateRows reads the published row's native coordinates (descriptor rows, declared
// lengths and piece widths, never payload) and answers each native row whose payload piece lies
// wholly inside a state element's candidate. Each string descriptor must declare its recipe
// element's exact length and the native piece width, or the fixture setup is incomplete.
func exportCandidateRows(t *testing.T, r *exportRig, p auditPublished, l exportErrorLayout) (map[int64]exportCandidateRow, [][3]int64, map[string]any) {
	t.Helper()
	rows, err := r.db.Query(r.ctx, `with spans as (
		select p.* from audit a cross join lateral audit_projection_spans_v1(a.xact_id,a.kind,a.enrollment_id,a.request_id,a.grant_id,a.actor,a.detail,a.facts) p
		where a.source_generation=$1 and a.at=$2 and a.id=$3
	), numbered as (select row_number() over(order by record_kind,segment,ordinal) as native_row,* from spans)
	select native_row,scalar_length,piece_bytes from numbered where record_kind=1 and segment=6 and span_kind=5 and piece=-1 order by native_row`, audit.SourceGeneration(p.Identity.SourceGeneration).String(), p.Identity.At, p.Identity.AuditID)
	if err != nil {
		t.Fatal("observe real native fixture coordinates: ", err)
	}
	defer rows.Close()
	var descriptors [][3]int64
	for rows.Next() {
		var d [3]int64
		if err := rows.Scan(&d[0], &d[1], &d[2]); err != nil {
			t.Fatal(err)
		}
		descriptors = append(descriptors, d)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(descriptors) != len(l.elements) {
		t.Fatalf("matrix fixture has %d string descriptors, want its %d recipe elements", len(descriptors), len(l.elements))
	}
	out := map[int64]exportCandidateRow{}
	counts := make([]int64, len(l.elements))
	for i, e := range l.elements {
		d := descriptors[i]
		if d[1] != exportPartsBytes(e.parts) || d[2] != exportPieceBytes {
			t.Fatalf("matrix fixture element %d declares %d bytes in %d-byte pieces, want %d in %d", i, d[1], d[2], exportPartsBytes(e.parts), exportPieceBytes)
		}
		first, last, ok := e.pieces()
		if !ok {
			continue
		}
		for piece := first; piece <= last; piece++ {
			out[d[0]+1+piece] = exportCandidateRow{element: i, piece: piece}
			counts[i]++
		}
	}
	return out, descriptors, map[string]any{"string_descriptors": len(descriptors), "candidate_rows_by_element": counts}
}

func exportAbsolute(sql, prefix, suffix string) (int64, bool) {
	sql = sourceSQL(sql)
	if !strings.HasPrefix(sql, prefix) || !strings.HasSuffix(sql, suffix) {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(sql, prefix), suffix), 10, 64)
	return n, err == nil
}

// exportSiteTarget follows one relay's cursor statements, fill by fill, and decides where a
// matrix cell's error lands: only at its site, and only where the statement targets native rows
// wholly inside a candidate. The header FETCH targets the header row, so its site is the header
// FETCH of the fill whose first source rows the layout places inside a candidate. It records each
// fill's statements and first FETCH row, which a replay compares.
//
// A cached target instead fails reads of the plain prefix before a confirmed match, and only after
// the match's confirming scan: one run of reads, with no MOVE between them, from scanFrom, the
// string's piece 0 row, through scanTo, its last piece row. Only the match reader reads a match's
// bytes, so such a run is findKnown's scan from offset 0 through the match's end.
type exportSiteTarget struct {
	site             string
	candidates       map[int64]exportCandidateRow
	headerFill       int
	confirmed        bool
	fills            int
	conns            map[int]*exportCursorState
	statements       map[[2]int]string
	firstRows        map[int]int64
	fired            bool
	fill, at         int
	sql              string
	first, last      int64
	cached           bool
	prefix           map[int64]bool
	scanFrom, scanTo int64
	scans            int
	scanFill, scanAt int
}

type exportCursorState struct {
	fill, ordinal        int
	position, runStart   int64
	fetched, moved, back bool
}

func newExportSiteTarget(site string, candidates map[int64]exportCandidateRow, headerFill int) *exportSiteTarget {
	return &exportSiteTarget{site: site, candidates: candidates, headerFill: headerFill,
		conns: map[int]*exportCursorState{}, statements: map[[2]int]string{}, firstRows: map[int]int64{}}
}

// cache makes the target fail reads of prefix rows after one confirming scan.
func (s *exportSiteTarget) cache(prefix map[int64]bool, scanFrom, scanTo int64) {
	s.cached, s.prefix, s.scanFrom, s.scanTo = true, prefix, scanFrom, scanTo
}

func (s *exportSiteTarget) inside(row int64) bool { _, ok := s.candidates[row]; return ok }

// step observes one normalized cursor statement on conn and answers whether to fail it, and
// after how many rows. Only a target that has seen a confirmed fragment and has not fired fails
// a statement.
func (s *exportSiteTarget) step(conn int, sql string) (bool, int) {
	if strings.HasPrefix(sql, "declare audit_projection_v1 ") {
		s.fills++
		s.conns[conn] = &exportCursorState{fill: s.fills}
	}
	c := s.conns[conn]
	if c == nil {
		return false, 0
	}
	c.ordinal++
	s.statements[[2]int{c.fill, c.ordinal}] = sql
	inject, rows := false, 0
	var first, last int64
	if strings.HasPrefix(sql, "fetch absolute 1 ") {
		inject, first, last = s.site == "header-fetch" && c.fill == s.headerFill, 1, 1
		c.position, c.runStart, c.moved, c.back = 1, 2, false, false
	} else if to, ok := exportAbsolute(sql, "move absolute ", " in audit_projection_v1"); ok {
		back := to < c.position
		target := s.inside(to + 1)
		if s.cached {
			target = s.prefix[to+1] && s.scans == 1
		}
		inject, first, last = s.site == "rewind-move-absolute" && back && target, to+1, to+1
		c.position, c.runStart, c.moved, c.back = to, to+1, true, back
	} else if n, ok := exportAbsolute(sql, "fetch forward ", " from audit_projection_v1"); ok {
		first, last = c.position+1, c.position+n
		if _, seen := s.firstRows[c.fill]; !seen {
			s.firstRows[c.fill] = first
		}
		scanned := s.scans == 1
		if s.cached && c.runStart <= s.scanFrom && c.position < s.scanTo && last >= s.scanTo {
			s.scans++
			if s.scans == 1 {
				s.scanFill, s.scanAt = c.fill, c.ordinal
			}
		}
		switch {
		case s.cached && s.site == "first-fetch":
			// An earlier fill confirmed the block, and this fill's first read is still prefix.
			inject = !c.fetched && s.prefix[first] && scanned && s.scanFill < c.fill
		case s.cached && s.site == "post-rewind-fetch":
			inject = c.back && s.prefix[first] && scanned
		case s.cached:
		case s.site == "first-fetch":
			inject = !c.fetched && s.inside(first)
		case s.site == "mid-scalar-fetch":
			// One candidate row arrives, then the error, before the next candidate row.
			inject, rows = c.fetched && !c.moved && n >= 2 && s.inside(first) && s.inside(first+1), 1
		case s.site == "post-rewind-fetch":
			inject = c.back && s.inside(first)
		}
		c.position += n
		c.fetched, c.moved, c.back = true, false, false
	}
	if !inject || !s.confirmed || s.fired {
		return false, 0
	}
	s.fired, s.fill, s.at, s.sql, s.first, s.last = true, c.fill, c.ordinal, sql, first, last
	return true, rows
}

// placement is the fired statement's safe placement evidence.
func (s *exportSiteTarget) placement() map[string]any {
	out := map[string]any{"fired": s.fired, "fill": s.fill, "statement": s.at, "first_row": s.first, "last_row": s.last}
	if row, ok := s.candidates[s.first]; ok {
		out["element"], out["piece"] = row.element, row.piece
	}
	if s.cached {
		out["prefix_row"], out["confirming_scans"] = s.prefix[s.first], s.scans
		out["confirming_scan_fill"], out["confirming_scan_statement"] = s.scanFill, s.scanAt
		out["confirming_scan_rows"] = [2]int64{s.scanFrom, s.scanTo}
	}
	return out
}

// fillStatements is the normalized statements the target recorded for fill, ordinals 1 through
// at, in order: SQL alone, never a row's body.
func (s *exportSiteTarget) fillStatements(fill, at int) []string {
	out := make([]string, 0, at)
	for i := 1; i <= at; i++ {
		out = append(out, s.statements[[2]int{fill, i}])
	}
	return out
}

// exportCachedBounds is the source by which a confirmed match's bounds stay cached from its
// confirming scan until its mark is complete.
const exportCachedBounds = "audit/streamredact.go:findKnown confirms a match in one FindReaderIndex scan that reads " +
	"through the match's end and sets the bounds ready; nextRedaction returns at once while matches.ready; " +
	"audit/projection.go:Projection.Window clears the readers and lookahead, never p.state.scalar.matches, " +
	"which carry to later windows and fills; writeScalar clears matches.ready only after the match's mark; " +
	"scalarByte reads plain bytes before matches.start from the lookahead and then the outputReader; " +
	"store/audit_projection.go:projectionFill.readSpans sends MOVE ABSOLUTE only outside its last FETCH window"

// exportRunBuffer is the source by which a run's native error meets its current row before any of
// that row's output exists.
const exportRunBuffer = "store/audit_projection_run.go: AuditProjectionRun.take reads each native row of the run's current row " +
	"into that row's buffer (runRow.keep), and AuditProjectionRunRow.Window makes none of the row's output before prepare has " +
	"read it whole; abort fails the run for good with the source's error and drops every row it had not read whole"

// exportObservedState names the state a cell's error meets, with its source: a live scan that has
// consumed candidate bytes, the candidate's cached confirmed match bounds, fixture coordinates
// and continuation alone, or, at the run site, the run's buffer of the candidate row.
func exportObservedState(state, site string, cached bool) (string, string) {
	switch {
	case site == exportRunErrorSite:
		return "run-row-buffer", exportRunBuffer
	case site == "mid-scalar-fetch":
		return "live-scan", ""
	case cached:
		return "cached-confirmed-bounds", exportCachedBounds
	case state == "unterminated-pem-block":
		return "fixture-coordinates", "cached confirmed bounds at this site: source-error/" + state + "/" + site + "/" + exportCachedSuffix[state]
	}
	return "fixture-coordinates", ""
}

// exportPrefixTrace is the cached target's coordinates for the layout's prefixed string, from its
// observed descriptor: the rows of pieces wholly inside the plain prefix, the string's piece 0
// row and its last piece row.
func exportPrefixTrace(l exportErrorLayout, descriptors [][3]int64) (map[int64]bool, int64, int64) {
	d, e := descriptors[l.prefixed], l.elements[l.prefixed]
	prefix := map[int64]bool{}
	for piece := int64(0); (piece+1)*exportPieceBytes <= e.start; piece++ {
		prefix[d[0]+1+piece] = true
	}
	return prefix, d[0] + 1, d[0] + (d[1]+d[2]-1)/d[2]
}

// exportCachedSuffix names, by state, the last part of the case name of a cell whose candidate's
// confirmed match bounds are cached at its site: the unterminated block's four cells and the
// AWS-shaped token's two.
var exportCachedSuffix = map[string]string{"unterminated-pem-block": "confirmed-block", "aws-token-candidate": "confirmed-token"}

// exportNativeErrorCell runs one matrix cell; the run site's is exportRunErrorCell. cached selects
// a candidate whose confirmed match bounds are cached at the site: at an unterminated block's
// header FETCH, the block's own mark crosses that fill; at the block's other sites and at an
// AWS-shaped token's rewind MOVE ABSOLUTE and post-rewind FETCH, the error meets a read of the
// plain prefix before the match (exportPrefixedLayout).
func exportNativeErrorCell(t *testing.T, x *exportRun, state, site string, cached bool) {
	if site == exportRunErrorSite {
		exportRunErrorCell(t, x, state)
		return
	}
	caseName := state + "/" + site
	if cached {
		caseName += "/" + exportCachedSuffix[state]
	}
	r := newExportRig(t, x, "")
	generation := r.generation()
	// One transaction reads the row's counters, stages the layout and publishes the row through
	// the expanded defaults: its xact_id is this transaction's id, read first, and its audit_id is
	// the next value of a sequence no other session of this database writes. Only the timestamp's
	// length is unknown here; the published row's actual header then decides, through the
	// reference, whether the placement holds.
	tx, err := r.db.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(r.ctx)
	var xid string
	var nextID int64
	if err := tx.QueryRow(r.ctx, "select pg_current_xact_id()::text, (select case when is_called then last_value+1 else last_value end from audit_id_seq)").Scan(&xid, &nextID); err != nil {
		t.Fatal(err)
	}
	xact, err := strconv.ParseUint(xid, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	nominal := auditPublished{Identity: audit.ProjectionIdentity{SourceGeneration: [16]byte(generation), AuditID: nextID, At: exportNominalAt},
		Cursor: audit.Cursor{Generation: generation, Phase: audit.CursorXact, XactID: xact, AuditID: nextID}, Kind: "audit.resource.fixture"}
	name := "native-error-" + strings.ReplaceAll(caseName, "/", "-")
	var layout exportErrorLayout
	switch header := exportHeaderBytes(nominal); {
	case !cached:
		layout = exportErrorLayoutFor(state, name, header)
	case state == "unterminated-pem-block" && site == "header-fetch":
		layout = exportConfirmedBlockLayout(name, header)
	case state == "unterminated-pem-block":
		layout = exportPrefixedLayout(name, exportUnterminatedBlock())
	case state == "aws-token-candidate" && (site == "rewind-move-absolute" || site == "post-rewind-fetch"):
		layout = exportPrefixedLayout(name, exportTrailingToken())
	default:
		panic("no cached-bounds recipe for " + caseName)
	}
	fixture := layout.fixture
	stageAuditFixtures(t, r.ctx, tx.Conn(), fixture)
	p := publishAuditFixture(t, r.ctx, tx.Conn(), fixture.Name)
	if err := tx.Commit(r.ctx); err != nil {
		t.Fatal(err)
	}
	countersExact := p.Cursor.XactID == xact && p.Identity.AuditID == nextID
	var others int
	if err := r.db.QueryRow(r.ctx, "select count(*) from audit where source_generation=$1 and id<>$2", generation.String(), p.Identity.AuditID).Scan(&others); err != nil || others != 0 {
		t.Fatalf("the matrix fixture must be its generation's only row, so fills count from it: %d others (%v)", others, err)
	}
	initial := r.cursor(p.Cursor.Generation)
	candidates, descriptors, probe := exportCandidateRows(t, r, p, layout)
	// The independent reference is built once: the header plan, the confirmed prefix and the
	// retry's complete comparison all read it. A fixture that cannot write one panics here, as
	// auditFixture.reference would.
	var reference bytes.Buffer
	if err := fixture.writeReference(&reference, p); err != nil {
		panic(err)
	}
	headerFill, plan, planned := layout.exportHeaderPlanFor(p, int64(reference.Len()))
	target := newExportSiteTarget(site, candidates, headerFill)
	if layout.prefixed >= 0 {
		target.cache(exportPrefixTrace(layout, descriptors))
	}
	marker := "audit-relay-injected-" + state + "-" + site
	var mu sync.Mutex
	fired := make(chan struct{}, 1)
	stop := r.relays[0].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		sql := sourceSQL(s.SQL)
		if !strings.Contains(sql, "audit_projection_v1") {
			return pgrelay.Steering{}
		}
		_, confirmed := r.storage.gcs.Inspect(exportPartKey(p.Cursor, 0))
		mu.Lock()
		defer mu.Unlock()
		target.confirmed = target.confirmed || confirmed
		inject, rows := target.step(s.Conn, sql)
		if !inject {
			return pgrelay.Steering{}
		}
		fired <- struct{}{}
		return pgrelay.Steering{Fail: &pgrelay.Fault{Rows: rows, Code: pgrelay.FaultCode, Message: marker}}
	})
	r.start(0, true, false)
	attempted := auditWait(120*time.Second, func() bool {
		select {
		case <-fired:
			return true
		default:
		}
		return r.cursor(p.Cursor.Generation) != initial || len(recordsWith(r.brokers[0].p.Log(), "audit export: a round left work unexported", nil)) > 0
	})
	mu.Lock()
	hit, confirmed, fills := target.fired, target.confirmed, target.fills
	placement := target.placement()
	// The fired fill's actual native statements, through the failed one: evidence of the prefix
	// replay, which no judgment reads.
	var fillStatements []string
	if layout.prefixed >= 0 {
		fillStatements = target.fillStatements(target.fill, target.at)
		placement["fill_statements"] = fillStatements
	}
	mu.Unlock()
	// After the fault fired, the round that met it reports it or moves the cursor within 20
	// seconds; the evidence keeps whether it did, and native and old below judge what it did.
	settled := false
	if hit {
		settled = auditWait(20*time.Second, func() bool {
			return r.cursor(p.Cursor.Generation) != initial || len(recordsWith(r.brokers[0].p.Log(), "audit export: a round left work unexported", nil)) > 0
		})
	}
	log := r.brokers[0].p.Log()
	native := strings.Contains(log, marker) && strings.Contains(log, pgrelay.FaultCode)
	wireError := false
	for _, statement := range r.relays[0].Steered() {
		if statement.Steered == pgrelay.ActionFail && statement.Code == pgrelay.FaultCode && !statement.End.IsZero() {
			wireError = true
		}
	}
	// A later parser/continuity/failed-transaction exception cannot stand in for
	// the injected error even if the exporter eventually refuses the row.
	substitute := false
	for _, bad := range []string{"25P02", "header counts", "native row for segment", "native row is missing", "coverage conflict", "sha256 in", "json in"} {
		substitute = substitute || strings.Contains(log, bad)
	}
	_, manifest := r.storage.gcs.Inspect(exportManifestKey(p.Cursor))
	old := r.cursor(p.Cursor.Generation) == initial
	clean := exportNoSourceTransaction(r, 0)
	prefixEqual := exportConfirmedPrefix(r.storage, reference.Bytes(), p)
	// The candidate's own mark began in the fragment that ends at the header site's boundary: that
	// stored, confirmed prefix shows its bounds were confirmed and still cached when the next
	// fill's header FETCH ran.
	cachedBounds := false
	if layout.ownMark {
		mark, _ := plan["mark_offset"].(int64)
		_, part, ok := r.storage.gcs.Object(exportPartKey(p.Cursor, int(layout.boundary/audit.ProjectionFragmentBytes)-1))
		cachedBounds = ok && exportMarkPrefixStored(part, layout.boundary-mark)
	}
	if x.seed != "" && wireError && confirmed {
		x.e.record("seed-fault-observed", caseName, auditPass, x.seed, map[string]any{"site": site, "state": state, "sqlstate": pgrelay.FaultCode, "confirmed_fragment": confirmed})
	}
	r.stop(0, false)
	stop()
	// The retry replays the same immutable source through the same fills: the statement that
	// failed must recur at the same place. A header site before an unread candidate must read
	// candidate rows first; production skips a confirmed candidate's bytes, so the cached header
	// case rests on the stored mark prefix, and the cached prefix cases on the confirming scan.
	replay := newExportSiteTarget("", candidates, headerFill)
	if layout.prefixed >= 0 {
		replay.cache(exportPrefixTrace(layout, descriptors))
	}
	stopReplay := r.relays[0].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		if sql := sourceSQL(s.SQL); strings.Contains(sql, "audit_projection_v1") {
			mu.Lock()
			replay.step(s.Conn, sql)
			mu.Unlock()
		}
		return pgrelay.Steering{}
	})
	before := r.storage.inventory()
	r.start(0, true, false)
	done := r.await(p.Cursor)
	stopReplay()
	mu.Lock()
	replayed := hit && replay.statements[[2]int{target.fill, target.at}] == target.sql
	replayFirst, replaySeen := replay.firstRows[headerFill]
	replayScans := replay.scans
	scanBefore := replay.scanFill < target.fill || replay.scanFill == target.fill && replay.scanAt < target.at
	if layout.prefixed >= 0 {
		placement["replay_fill_statements_equal"] = hit && slices.Equal(replay.fillStatements(target.fill, target.at), fillStatements)
	}
	mu.Unlock()
	observed, reason := exportObservedState(state, site, layout.ownMark || layout.prefixed >= 0)
	placement["observed_state"], placement["state_source"] = observed, reason
	placement["replay_first_row_inside_candidate"] = replaySeen && replay.inside(replayFirst)
	switch {
	case layout.prefixed >= 0:
		// The failed read followed exactly one confirming scan; the retry repeats that scan before
		// the same statement, and a later fill's first FETCH is the one the reference places in
		// the plain prefix.
		placement["replay_confirming_scans"], placement["replay_scan_before_statement"] = replayScans, scanBefore
		replayed = replayed && target.scans == 1 && replayScans == 1 && scanBefore
		if site == "first-fetch" {
			replayed = replayed && planned && target.fill == headerFill && target.scanFill < target.fill
		}
	case site == "header-fetch" && layout.ownMark:
		placement["stored_mark_prefix_confirmed"] = cachedBounds
		replayed = replayed && planned && cachedBounds
	case site == "header-fetch":
		replayed = replayed && planned && replaySeen && replay.inside(replayFirst)
	}
	placement["replayed_same_statement"] = replayed
	placement["header_fill"], placement["header_plan"], placement["header_planned"] = headerFill, plan, planned
	placement["replay_header_fill_first_row"], placement["probe"] = replayFirst, probe
	placement["counters_read_in_publishing_transaction"] = countersExact
	x.judge("source-error-not-eof", caseName, attempted && hit && replayed && confirmed && wireError && native && !substitute && !manifest && old && clean && prefixEqual, "after a confirmed fragment, the exact injected native error is reported at this site, in the observed candidate state, with no manifest/progress/unsafe or end-redacted object bytes", map[string]any{"site": site, "state": state, "injection_fired": hit, "round_settled": settled, "failed_round_classes": auditFailedRoundClasses(log, 0), "placement": placement, "wire_error_observed": wireError, "fragment_preconfirmed": confirmed, "exact_native_error": native, "substitute_error": substitute, "manifest": manifest, "cursor_unchanged": old, "source_closed": clean, "confirmed_prefix_reference_equal": prefixEqual, "fills": fills})
	row, found := exportFind(exportRecords(t, r.storage), p.Cursor)
	equal := false
	if found {
		equal = exportCompareBytes(r.storage, row, reference.Bytes())
	}
	reused := true
	for key, o := range before {
		now, ok := r.storage.gcs.Inspect(key)
		reused = reused && ok && now.Generation == o.Generation && bytes.Equal(now.Body, o.Body)
	}
	occurrences := exportOccurrences(exportRecords(t, r.storage), p.Cursor)
	x.judge("source-error-not-eof", caseName+"/byte-identical-retry", done && equal && reused && occurrences == 1, "retry starts from the same immutable source, reuses byte-identical parts and completes once without a spool", map[string]any{"delivered": done, "failed_round_classes": r.failedRoundClasses(), "full_reference_equal": equal, "preconfirmed_objects_reused": reused, "occurrences": occurrences})
}

// exportRunPad is how many booleans come before the run cell's candidate string in its row: that
// many native rows, at least a run's FETCH FORWARD of them, so the FETCH that reaches the
// candidate begins after every native row of the run's earlier row, and the row stays far below
// the run bound.
const exportRunPad = 1024

// exportRunCandidate is state's candidate string for a row a run serves: one native payload piece,
// far below the run bound.
func exportRunCandidate(state string) []auditFixturePart {
	switch state {
	case "unfinished-pem-header":
		return []auditFixturePart{{"-----BEGIN ", 1}, {"A ", 8 << 10}, {"x", 1}}
	case "aws-token-candidate":
		return []auditFixturePart{{"AKIA", 1}, {"A", 16 << 10}, {" stop", 1}}
	case "unterminated-pem-block":
		return []auditFixturePart{{exportPEMHeader, 1}, {"A ", 8 << 10}}
	}
	panic("unknown matrix state " + state)
}

// exportRunSiteTarget follows one relay's run statements, run by run, and decides where the run
// site's error lands: the first FETCH FORWARD of a run whose answer reaches the candidate's payload
// piece and begins after every native row of the run's earlier row, which the run therefore read
// whole and projected before that FETCH. The error replaces the candidate's piece: the native rows
// before it arrive, the candidate's bytes never. It records each run's statements, which a retry
// compares.
type exportRunSiteTarget struct {
	// earlier counts the native rows of the run's rows before the candidate row, candidate the
	// native row of the candidate's piece, both from the run's first, 1.
	earlier, candidate int64
	runs               int
	conns              map[int]*exportRunCursor
	statements         map[[2]int]string
	fired              bool
	run, at            int
	sql                string
	first, last        int64
}

// exportRunCursor is where one connection's run stands: its run, its statement ordinal and the
// native row its cursor stands on.
type exportRunCursor struct {
	run, ordinal int
	position     int64
}

func newExportRunSiteTarget(earlier, candidate int64) *exportRunSiteTarget {
	return &exportRunSiteTarget{earlier: earlier, candidate: candidate, conns: map[int]*exportRunCursor{}, statements: map[[2]int]string{}}
}

// step observes one normalized run statement on conn and answers whether to fail it, and after
// how many native rows. Only a target that has not fired fails a statement.
func (s *exportRunSiteTarget) step(conn int, sql string) (bool, int) {
	if strings.HasPrefix(sql, "declare "+auditRunCursor+" ") {
		s.runs++
		s.conns[conn] = &exportRunCursor{run: s.runs}
	}
	c := s.conns[conn]
	if c == nil {
		return false, 0
	}
	c.ordinal++
	s.statements[[2]int{c.run, c.ordinal}] = sql
	n, ok := exportAbsolute(sql, "fetch forward ", " from "+auditRunCursor)
	if !ok {
		return false, 0
	}
	first, last := c.position+1, c.position+n
	c.position = last
	if s.fired || first <= s.earlier || s.candidate < first || s.candidate > last {
		return false, 0
	}
	s.fired, s.run, s.at, s.sql, s.first, s.last = true, c.run, c.ordinal, sql, first, last
	return true, int(s.candidate - first)
}

// exportRunNatives reads, through the native helper, the run cell's two rows as a run's cursor
// orders them: how many native rows the earlier row has, and the native row of the candidate
// row's one string payload piece, both from the run's first, 1.
func exportRunNatives(t *testing.T, r *exportRig, earlier, candidate auditPublished) (int64, int64) {
	t.Helper()
	var count, piece int64
	if err := r.db.QueryRow(r.ctx, `with natives as (
		select row_number() over (order by a.id, p.record_kind, p.segment, p.ordinal) as native_row, a.id, p.segment, p.span_kind, p.piece
		from audit a cross join lateral audit_projection_spans_v1(a.xact_id,a.kind,a.enrollment_id,a.request_id,a.grant_id,a.actor,a.detail,a.facts) p
		where a.source_generation=$1::uuid and a.id = any($2::bigint[]))
	select (select count(*) from natives where id=$3), (select native_row from natives where id=$4 and segment=6 and span_kind=5 and piece=0)`,
		earlier.Cursor.Generation.String(), []int64{earlier.Identity.AuditID, candidate.Identity.AuditID}, earlier.Identity.AuditID, candidate.Identity.AuditID).Scan(&count, &piece); err != nil {
		t.Fatal("observe the run cell's native coordinates: ", err)
	}
	return count, piece
}

// exportRunErrorCell is the run site of state: an earlier ordinary row and a candidate row below
// the run bound, committed together, so one run serves both; the relay fails the run's FETCH
// FORWARD whose answer reaches the candidate string's payload piece, after the earlier row was
// projected. The run path, not the per-row fill, must report the injected error, with no object,
// manifest or cursor advance, and its retry archives both rows byte for byte.
func exportRunErrorCell(t *testing.T, x *exportRun, state string) {
	caseName := state + "/" + exportRunErrorSite
	r := newExportRig(t, x, "")
	generation := r.generation()
	earlierFixture := auditFixture{Name: "run-error-earlier-" + state, Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("note", fixtureText("an earlier row of the run")))}
	fixture := auditFixture{Name: "run-error-" + state, Kind: "audit.resource.fixture", Detail: fixtureObject(
		fixtureMember("a", fixtureArray(exportRunPad, fixtureBool(true))), fixtureMember("b", fixtureString(exportRunCandidate(state)...)))}
	tx, err := r.db.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(r.ctx)
	stageAuditFixtures(t, r.ctx, tx.Conn(), earlierFixture, fixture)
	earlier := publishAuditFixture(t, r.ctx, tx.Conn(), earlierFixture.Name)
	p := publishAuditFixture(t, r.ctx, tx.Conn(), fixture.Name)
	if err := tx.Commit(r.ctx); err != nil {
		t.Fatal(err)
	}
	var others int
	if err := r.db.QueryRow(r.ctx, "select count(*) from audit where source_generation=$1 and id<>all($2::bigint[])", generation.String(), []int64{earlier.Identity.AuditID, p.Identity.AuditID}).Scan(&others); err != nil || others != 0 {
		t.Fatalf("the run cell's two rows must be their generation's only rows, so its runs count from them: %d others (%v)", others, err)
	}
	initial := r.cursor(p.Cursor.Generation)
	earlierRows, candidateRow := exportRunNatives(t, r, earlier, p)
	decoded, err := exportDecodedRunBytes(r.ctx, r.db, p.Cursor.Generation.String(), p.Identity.AuditID)
	if err != nil {
		t.Fatal(err)
	}
	var reference, earlierReference bytes.Buffer
	if err := fixture.writeReference(&reference, p); err != nil {
		panic(err)
	}
	if err := earlierFixture.writeReference(&earlierReference, earlier); err != nil {
		panic(err)
	}
	target := newExportRunSiteTarget(earlierRows, candidateRow)
	marker := "audit-relay-injected-" + state + "-" + exportRunErrorSite
	var mu sync.Mutex
	fired := make(chan struct{}, 1)
	stop := r.relays[0].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		sql := sourceSQL(s.SQL)
		if !strings.Contains(sql, auditRunCursor) {
			return pgrelay.Steering{}
		}
		mu.Lock()
		defer mu.Unlock()
		inject, rows := target.step(s.Conn, sql)
		if !inject {
			return pgrelay.Steering{}
		}
		fired <- struct{}{}
		return pgrelay.Steering{Fail: &pgrelay.Fault{Rows: rows, Code: pgrelay.FaultCode, Message: marker}}
	})
	r.start(0, true, false)
	attempted := auditWait(120*time.Second, func() bool {
		select {
		case <-fired:
			return true
		default:
		}
		return r.cursor(p.Cursor.Generation) != initial || len(recordsWith(r.brokers[0].p.Log(), auditRoundFailed, nil)) > 0
	})
	mu.Lock()
	hit := target.fired
	placement := map[string]any{"fired": hit, "run": target.run, "statement": target.at, "first_row": target.first, "last_row": target.last,
		"earlier_rows": earlierRows, "candidate_row": candidateRow, "candidate_decoded_run_bytes": decoded, "run_bound_bytes": exportRunRowBytes}
	mu.Unlock()
	settled := false
	if hit {
		settled = auditWait(20*time.Second, func() bool {
			return r.cursor(p.Cursor.Generation) != initial || len(recordsWith(r.brokers[0].p.Log(), auditRoundFailed, nil)) > 0
		})
	}
	log := r.brokers[0].p.Log()
	native := strings.Contains(log, marker) && strings.Contains(log, pgrelay.FaultCode)
	wireError := false
	for _, statement := range r.relays[0].Steered() {
		if statement.Steered == pgrelay.ActionFail && statement.Code == pgrelay.FaultCode && !statement.End.IsZero() {
			wireError = true
		}
	}
	substitute := false
	for _, bad := range []string{"25P02", "header counts", "native row for segment", "native row is missing", "coverage conflict", "sha256 in", "json in", "the run's cursor", "a run's native row"} {
		substitute = substitute || strings.Contains(log, bad)
	}
	// The failed run had projected the earlier row: its line counts that row served, from it.
	projected := false
	for _, line := range recordsWith(log, "audit projection run", map[string]any{"first_audit_id": int(earlier.Identity.AuditID), "success": false}) {
		n, _ := line["rows"].(float64)
		projected = projected || n >= 1
	}
	perRow, _ := resourceRowPerRowServed(log, p.Identity.AuditID)
	below := decoded <= exportRunRowBytes
	empty := len(r.storage.inventory()) == 0
	old := r.cursor(p.Cursor.Generation) == initial
	clean := exportNoSourceTransaction(r, 0)
	if x.seed != "" && wireError && projected {
		x.e.record("seed-fault-observed", caseName, auditPass, x.seed, map[string]any{"site": exportRunErrorSite, "state": state, "sqlstate": pgrelay.FaultCode, "earlier_row_projected": projected})
	}
	r.stop(0, false)
	stop()
	// The retry reads the same immutable rows through the same run: the statement that failed
	// recurs at its place, and the run serves both rows.
	replay := newExportRunSiteTarget(earlierRows, candidateRow)
	stopReplay := r.relays[0].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		if sql := sourceSQL(s.SQL); strings.Contains(sql, auditRunCursor) {
			mu.Lock()
			replay.step(s.Conn, sql)
			mu.Unlock()
		}
		return pgrelay.Steering{}
	})
	r.start(0, true, false)
	done := r.await(p.Cursor)
	stopReplay()
	mu.Lock()
	replayed := hit && replay.statements[[2]int{target.run, target.at}] == target.sql
	mu.Unlock()
	placement["replayed_same_statement"] = replayed
	observed, reason := exportObservedState(state, exportRunErrorSite, false)
	placement["observed_state"], placement["state_source"] = observed, reason
	x.judge("source-error-not-eof", caseName, attempted && hit && replayed && projected && below && perRow == 0 && wireError && native && !substitute && empty && old && clean,
		"after a run projected an earlier row, the exact injected native error at its FETCH FORWARD inside the candidate row is reported by the run path, with no object, manifest or progress",
		map[string]any{"site": exportRunErrorSite, "state": state, "injection_fired": hit, "round_settled": settled, "failed_round_classes": auditFailedRoundClasses(log, 0), "placement": placement,
			"wire_error_observed": wireError, "earlier_row_projected": projected, "candidate_below_run_bound": below, "candidate_per_row_fills": perRow, "exact_native_error": native,
			"substitute_error": substitute, "no_object": empty, "cursor_unchanged": old, "source_closed": clean})
	records := exportRecords(t, r.storage)
	equal, earlierEqual := false, false
	if row, found := exportFind(records, p.Cursor); found {
		equal = exportCompareBytes(r.storage, row, reference.Bytes())
	}
	if row, found := exportFind(records, earlier.Cursor); found {
		earlierEqual = exportCompareBytes(r.storage, row, earlierReference.Bytes())
	}
	retryLog := r.brokers[0].p.Log()
	retryPerRow, left := resourceRowPerRowServed(retryLog, p.Identity.AuditID)
	once := exportOccurrences(records, p.Cursor) == 1 && exportOccurrences(records, earlier.Cursor) == 1
	x.judge("source-error-not-eof", caseName+"/byte-identical-retry", done && equal && earlierEqual && once && retryPerRow == 0 && !left,
		"the retry reads the same immutable rows through a run and archives both once, byte for byte their independent references",
		map[string]any{"delivered": done, "failed_round_classes": r.failedRoundClasses(), "full_reference_equal": equal, "earlier_reference_equal": earlierEqual, "once": once, "candidate_per_row_fills": retryPerRow, "candidate_left_a_run": left})
}

// exportConfirmedPrefix reports whether p's stored parts, in order, are a prefix of its
// independent reference.
func exportConfirmedPrefix(s *exportStorage, reference []byte, p auditPublished) bool {
	at, parts := 0, 0
	equal := true
	for {
		_, part, ok := s.gcs.Object(exportPartKey(p.Cursor, parts))
		if !ok {
			break
		}
		equal = equal && at+len(part) <= len(reference) && bytes.Equal(part, reference[at:at+len(part)])
		at += len(part)
		parts++
	}
	return parts > 0 && equal
}

// exportCompareBytes reports whether the archived row reconstructs to exactly reference.
func exportCompareBytes(s *exportStorage, row exportArchived, reference []byte) bool {
	compare := &exportEqualWriter{reference: bytes.NewReader(reference)}
	err := exportReadRecord(s, row, compare)
	return err == nil && compare.equal && compare.bytes == int64(len(reference))
}

func exportVerifierError(t *testing.T, x *exportRun, state string) {
	r := newExportRig(t, x, "")
	// Keys are deliberately not redacted by projection v1. These known-valid
	// JSON keys put the verifier's byte scanner in each candidate-shaped string
	// without storing unsafe caller-text values or inventing an archive object.
	var candidate []auditFixturePart
	switch state {
	case "unfinished-pem-header":
		candidate = []auditFixturePart{{Text: "-----BEGIN ", Count: 1}, {Text: "A ", Count: 6 << 20}, {Text: "x", Count: 1}}
	case "aws-token-candidate":
		candidate = []auditFixturePart{{Text: "AKIA", Count: 1}, {Text: "A", Count: 12 << 20}, {Text: " ", Count: 1}}
	case "unterminated-pem-block":
		candidate = []auditFixturePart{{Text: exportPEMHeader, Count: 1}, {Text: "A ", Count: 6 << 20}}
	}
	f := auditFixture{Name: "verifier-error-" + state, Kind: "audit.resource.fixture", Detail: fixtureObject(auditFixtureMember{Key: candidate, Value: fixtureNull()})}
	stageAuditFixtures(t, r.ctx, r.db, f)
	p := publishAuditFixture(t, r.ctx, r.db, f.Name)
	r.start(0, true, false)
	done := r.await(p.Cursor)
	row, found := exportFind(exportRecords(t, r.storage), p.Cursor)
	if !done || !found {
		x.judge("verifier-error-not-eof", state, false, "real broker exports the complete valid source before a read fault", map[string]any{"delivered": done, "failed_round_classes": r.failedRoundClasses(), "found": found})
		return
	}
	r.stop(0, false)
	// Cut inside reconstructed bytes, not in a manifest or metadata read.
	part := exportPartKey(p.Cursor, 1)
	cut := r.storage.arm(func(req exportStorageRequest) bool {
		return req.Method == http.MethodGet && req.Media && req.Key == part
	}, exportStorageAction{Cut: 1 << 20})
	code, out := r.verify(row, false)
	observed := false
	select {
	case <-cut.entered:
		observed = true
	default:
	}
	errorItself := bytes.Contains(out, []byte("read")) && (bytes.Contains(out, []byte("unexpected EOF")) || bytes.Contains(out, []byte("connection"))) && !bytes.Contains(out, []byte("short read")) && !bytes.Contains(out, []byte("sha256")) && !bytes.Contains(out, []byte("json in"))
	x.judge("verifier-error-not-eof", state, observed && code == 1 && errorItself && exportNoWitness(out), "the real CLI returns the storage-body read error itself, not a length/digest/parse substitute, and prints no witness", map[string]any{"cut_inside_fragment": observed, "exit": code, "operational_read_error": errorItself, "no_witness": exportNoWitness(out)})
	if x.seed != "" && observed {
		x.e.record("seed-fault-observed", "verifier-"+state, auditPass, x.seed, map[string]any{"fragment_body_cut": true})
	}
}

func TestAuditExportErrorSiteMatching(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		sql, prefix, suffix string
		n                   int64
		ok                  bool
	}{
		{"MOVE ABSOLUTE 42 IN audit_projection_v1", "move absolute ", " in audit_projection_v1", 42, true},
		{"fetch forward 16 from audit_projection_v1", "fetch forward ", " from audit_projection_v1", 16, true},
		{"fetch absolute 1 from audit_projection_v1", "fetch forward ", " from audit_projection_v1", 0, false},
	} {
		n, ok := exportAbsolute(row.sql, row.prefix, row.suffix)
		if n != row.n || ok != row.ok {
			t.Errorf("native site classification=%d/%t, want %d/%t", n, ok, row.n, row.ok)
		}
	}
	// Each site fires once, at its own statement, only on candidate rows and only once armed.
	const declare = "declare audit_projection_v1 scroll cursor without hold for select 1"
	// These are native statements only: a replay within the last FETCH's rows sends none.
	// The backward MOVE targets row 10 outside the last window, rows 18-33.
	sequence := []string{
		declare, "fetch absolute 1 from audit_projection_v1", "fetch forward 16 from audit_projection_v1", // rows 2-17
		"fetch forward 16 from audit_projection_v1",                                           // rows 18-33, mid-scalar
		"move absolute 9 in audit_projection_v1", "fetch forward 16 from audit_projection_v1", // back to row 10, rows 10-25
		declare, "fetch absolute 1 from audit_projection_v1", "move absolute 19 in audit_projection_v1", "fetch forward 16 from audit_projection_v1", // rows 20-35
		declare, "fetch absolute 1 from audit_projection_v1",
	}
	candidates := map[int64]exportCandidateRow{}
	for row := int64(10); row <= 40; row++ {
		candidates[row] = exportCandidateRow{element: 1, piece: row - 10}
	}
	for _, want := range []struct {
		site           string
		fill, at, rows int
		first          int64
	}{
		{"first-fetch", 2, 4, 0, 20},
		{"mid-scalar-fetch", 1, 4, 1, 18},
		{"rewind-move-absolute", 1, 5, 0, 10},
		{"post-rewind-fetch", 1, 6, 0, 10},
		{"header-fetch", 3, 2, 0, 1},
	} {
		for _, armed := range []bool{false, true} {
			target := newExportSiteTarget(want.site, candidates, 3)
			target.confirmed = armed
			fires, rows := 0, -1
			for _, sql := range sequence {
				if inject, n := target.step(7, sql); inject {
					fires, rows = fires+1, n
				}
			}
			if !armed && fires != 0 {
				t.Errorf("%s fired %d times before a confirmed fragment", want.site, fires)
			}
			if armed && (fires != 1 || rows != want.rows || target.fill != want.fill || target.at != want.at || target.first != want.first) {
				t.Errorf("%s fired %d times with %d rows at fill %d statement %d row %d, want once with %d rows at fill %d statement %d row %d", want.site, fires, rows, target.fill, target.at, target.first, want.rows, want.fill, want.at, want.first)
			}
			if armed && target.statements[[2]int{target.fill, target.at}] != sequence[map[string]int{"first-fetch": 9, "mid-scalar-fetch": 3, "rewind-move-absolute": 4, "post-rewind-fetch": 5, "header-fetch": 11}[want.site]] {
				t.Errorf("%s recorded a different statement than it failed", want.site)
			}
		}
	}
	// Scanning a matched candidate forward does not establish either backward site.
	// Last-FETCH reuse must not be represented by a synthetic MOVE and FETCH.
	for _, site := range []string{"rewind-move-absolute", "post-rewind-fetch"} {
		target := newExportSiteTarget(site, candidates, 0)
		target.confirmed = true
		for _, sql := range []string{declare, "fetch absolute 1 from audit_projection_v1",
			"move absolute 9 in audit_projection_v1", "fetch forward 16 from audit_projection_v1",
			"fetch forward 16 from audit_projection_v1"} {
			if inject, _ := target.step(7, sql); inject {
				t.Errorf("%s fired without a native backward MOVE", site)
			}
		}
	}
	// Each layout's candidates are exactly the pieces wholly inside its credential bytes, and the
	// whole-string redactor sees the marks the placement relies on.
	for _, want := range []struct {
		state       string
		element     int
		first, last int64
		redacted    string
	}{
		{"unfinished-pem-header", 1, 0, 23, ""},
		{"aws-token-candidate", 1, 0, 19, `[redacted] stop`},
		{"aws-token-candidate", 2, 1, 4, `[redacted] [redacted] stop`},
		{"unterminated-pem-block", 1, 0, 24, `[redacted]`},
		{"unterminated-pem-block", 2, 1, 5, `[redacted] [redacted]`},
	} {
		l := exportErrorLayoutFor(want.state, "unit", 300)
		e := l.elements[want.element]
		first, last, ok := e.pieces()
		if !ok || first != want.first || last != want.last {
			t.Errorf("%s element %d candidate pieces %d-%d (%t), want %d-%d", want.state, want.element, first, last, ok, want.first, want.last)
		}
		text := fixtureParts(e.parts)
		if want.redacted == "" {
			want.redacted = text
		}
		if got := (audit.Redactor{}).Text(text).String(); got != want.redacted {
			t.Errorf("%s element %d redacts to %d bytes, want %d", want.state, want.element, len(got), len(want.redacted))
		}
	}
	// The marked layout places its first mark across fill 4's boundary for every legal timestamp
	// length, no fraction through six digits, 2 to 9 bytes before the boundary, and the arithmetic
	// reproduces the reference's length. A header outside that range is still refused: two more
	// counter digits put the mark at the boundary, and three fewer with no fraction put it 12
	// bytes before.
	generation := audit.SourceGeneration{1, 2, 3}
	nominal := auditPublished{Identity: audit.ProjectionIdentity{SourceGeneration: [16]byte(generation), AuditID: 1234, At: exportNominalAt},
		Cursor: audit.Cursor{Generation: generation, Phase: audit.CursorXact, XactID: 98765, AuditID: 1234}, Kind: "audit.resource.fixture"}
	for _, state := range []string{"aws-token-candidate", "unterminated-pem-block"} {
		l := exportErrorLayoutFor(state, "unit", exportHeaderBytes(nominal))
		fractions := []int{0, 123456000}
		if state == "aws-token-candidate" {
			fractions = []int{0, 100000000, 120000000, 123000000, 123400000, 123450000, 123456000}
		}
		for _, nanos := range fractions {
			published := nominal
			published.Identity.At = time.Date(2026, 1, 2, 3, 4, 5, nanos, time.UTC)
			fill, evidence, ok := l.exportHeaderPlan(published)
			mark, _ := evidence["mark_offset"].(int64)
			if !ok || fill != 4 || mark < exportMarkedBoundary-9 || mark > exportMarkedBoundary-2 {
				t.Errorf("%s with %d ns plans fill %d (%t), want fill 4 with its mark 2 to 9 bytes before the boundary: %v", state, nanos, fill, ok, evidence)
			}
		}
		if state != "aws-token-candidate" {
			continue
		}
		wider := nominal
		wider.Cursor.XactID = 9876500
		shorter := nominal
		shorter.Identity.AuditID, shorter.Cursor.AuditID = 1, 1
		shorter.Identity.At = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		for _, outside := range []auditPublished{wider, shorter} {
			if fill, evidence, ok := l.exportHeaderPlan(outside); ok {
				t.Errorf("%s plans fill %d for a header outside the mark's range: %v", state, fill, evidence)
			}
		}
	}
	l := exportErrorLayoutFor("unfinished-pem-header", "unit", exportHeaderBytes(nominal))
	if fill, evidence, ok := l.exportHeaderPlan(nominal); !ok || fill < 3 {
		t.Errorf("the verbatim layout plans fill %d (%t), want a fill from 3 inside a candidate: %v", fill, ok, evidence)
	}
	// The confirmed-block layout puts the block's own mark across fill 4's boundary, unfinished
	// there for every legal timestamp: 2 to 9 of its 10 bytes come before the boundary. A header
	// that would finish the mark exactly at the boundary is refused, since the next fill would then
	// start with no cached bounds.
	confirmedLayout := exportConfirmedBlockLayout("unit", exportHeaderBytes(nominal))
	if first, last, ok := confirmedLayout.elements[1].pieces(); !ok || first != 0 || last != 24 {
		t.Errorf("confirmed block candidate pieces %d-%d (%t), want 0-24", first, last, ok)
	}
	if got := (audit.Redactor{}).Text(fixtureParts(confirmedLayout.elements[1].parts)).String(); got != "[redacted]" {
		t.Errorf("the confirmed block redacts to %d bytes, want one mark", len(got))
	}
	for _, nanos := range []int{0, 123456000} {
		published := nominal
		published.Identity.At = time.Date(2026, 1, 2, 3, 4, 5, nanos, time.UTC)
		fill, evidence, ok := confirmedLayout.exportHeaderPlan(published)
		mark, _ := evidence["mark_offset"].(int64)
		if !ok || fill != 4 || evidence["own_candidate_mark"] != true || mark < exportMarkedBoundary-9 || mark > exportMarkedBoundary-2 {
			t.Errorf("confirmed block with %d ns plans fill %d (%t), want fill 4 with its own mark unfinished: %v", nanos, fill, ok, evidence)
		}
	}
	finished := nominal
	finished.Identity.AuditID, finished.Cursor.AuditID = 123, 123
	finished.Identity.At = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if fill, evidence, ok := confirmedLayout.exportHeaderPlan(finished); ok {
		t.Errorf("confirmed block plans fill %d although its mark finishes at the boundary: %v", fill, evidence)
	}
	// Only an unfinished mark after its string's opening quote, in a whole fragment, is stored
	// evidence of cached bounds.
	part := bytes.Repeat([]byte{'f'}, audit.ProjectionFragmentBytes)
	copy(part[len(part)-7:], `"[redac`)
	for _, want := range []struct {
		part    []byte
		emitted int64
		ok      bool
	}{{part, 6, true}, {part, 5, false}, {part, 10, false}, {part[1:], 6, false}} {
		if got := exportMarkPrefixStored(want.part, want.emitted); got != want.ok {
			t.Errorf("stored mark prefix of %d emitted bytes in %d bytes = %t, want %t", want.emitted, len(want.part), got, want.ok)
		}
	}
	// Every cell names the state its error meets: the fifteen coordinate cells point the
	// confirmed block's non-scan sites at their cached cells, the cached cells cite the source
	// that keeps the bounds, and the run site cites the run's buffer of its row.
	for _, state := range exportErrorStates {
		for _, site := range exportErrorSites {
			observed, reason := exportObservedState(state, site, false)
			want, cited := "fixture-coordinates", state == "unterminated-pem-block" && site != "mid-scalar-fetch"
			switch site {
			case "mid-scalar-fetch":
				want = "live-scan"
			case exportRunErrorSite:
				want, cited = "run-row-buffer", true
			}
			if observed != want || (reason != "") != cited {
				t.Errorf("%s/%s observes %q with reason %q, want %q with a reason %t", state, site, observed, reason, want, cited)
			}
		}
	}
	// The run site fires once, at the first run FETCH FORWARD whose answer reaches the candidate's
	// piece and begins after the earlier row's native rows, forwarding the rows before the piece.
	// A FETCH that still carries an earlier row's native rows, or one before the piece, does not.
	const runDeclare = "declare audit_projection_run_v1 no scroll cursor without hold for select 1"
	for _, want := range []struct {
		name               string
		earlier, candidate int64
		sequence           []string
		fires              bool
		run, at, rows      int
	}{
		{"the piece in a later FETCH", 25, 1074, []string{runDeclare, "fetch forward 256 from audit_projection_run_v1", "fetch forward 256 from audit_projection_run_v1",
			"fetch forward 256 from audit_projection_run_v1", "fetch forward 256 from audit_projection_run_v1", "fetch forward 256 from audit_projection_run_v1"}, true, 1, 6, 49},
		{"the piece in the FETCH that ends the earlier row", 300, 310, []string{runDeclare, "fetch forward 256 from audit_projection_run_v1", "fetch forward 256 from audit_projection_run_v1"}, false, 0, 0, 0},
		{"a second run reaching the piece", 25, 300, []string{runDeclare, "fetch forward 256 from audit_projection_run_v1", runDeclare, "fetch forward 256 from audit_projection_run_v1", "fetch forward 256 from audit_projection_run_v1"}, true, 2, 3, 43},
	} {
		target := newExportRunSiteTarget(want.earlier, want.candidate)
		fires, rows := 0, -1
		for _, sql := range want.sequence {
			if inject, n := target.step(4, sql); inject {
				fires, rows = fires+1, n
			}
		}
		if want.fires && (fires != 1 || target.run != want.run || target.at != want.at || rows != want.rows || target.statements[[2]int{target.run, target.at}] != target.sql) {
			t.Errorf("%s: fired %d times at run %d statement %d forwarding %d rows, want once at run %d statement %d forwarding %d", want.name, fires, target.run, target.at, rows, want.run, want.at, want.rows)
		}
		if !want.fires && fires != 0 {
			t.Errorf("%s: fired %d times, want none", want.name, fires)
		}
	}
	for _, site := range []string{"first-fetch", "rewind-move-absolute", "post-rewind-fetch", "header-fetch"} {
		if observed, reason := exportObservedState("unterminated-pem-block", site, true); observed != "cached-confirmed-bounds" || reason != exportCachedBounds {
			t.Errorf("the confirmed-block %s cell observes %q with reason %q", site, observed, reason)
		}
	}
	// A cached target fails a prefix read only after one run of reads from the string's piece 0
	// row through its last piece row: the rewind and post-rewind that follow the scan, and the
	// first FETCH of a later fill. Without that scan nothing fires.
	cachedSequence := []string{
		declare, "fetch absolute 1 from audit_projection_v1", "move absolute 9 in audit_projection_v1",
		"fetch forward 16 from audit_projection_v1",                                            // structure rows 10-25
		"fetch forward 16 from audit_projection_v1",                                            // scan rows 26-41, through the last piece row 30
		"move absolute 10 in audit_projection_v1", "fetch forward 16 from audit_projection_v1", // output back to row 11, outside rows 26-41
		declare, "fetch absolute 1 from audit_projection_v1", "move absolute 13 in audit_projection_v1", "fetch forward 16 from audit_projection_v1", // rows 14-29
	}
	prefix := map[int64]bool{}
	for row := int64(11); row <= 18; row++ {
		prefix[row] = true
	}
	for _, want := range []struct {
		site     string
		fill, at int
		first    int64
		index    int
	}{
		{"rewind-move-absolute", 1, 6, 11, 5},
		{"post-rewind-fetch", 1, 7, 11, 6},
		{"first-fetch", 2, 4, 14, 10},
	} {
		for _, sequence := range [][]string{cachedSequence, append(slices.Clone(cachedSequence[:4]), cachedSequence[5:]...)} {
			target := newExportSiteTarget(want.site, nil, 0)
			target.cache(prefix, 11, 30)
			target.confirmed = true
			fires := 0
			// Each fill runs on a connection of its own, the next one at each DECLARE, so the
			// shorter no-scan sequence's second fill reaches the target too.
			conn := 6
			for _, sql := range sequence {
				if sql == declare {
					conn++
				}
				if inject, _ := target.step(conn, sql); inject {
					fires++
				}
			}
			scanned := len(sequence) == len(cachedSequence)
			if !scanned && (fires != 0 || target.scans != 0) {
				t.Errorf("cached %s fired %d times with %d scans and no confirming scan", want.site, fires, target.scans)
			}
			if scanned && (fires != 1 || target.fill != want.fill || target.at != want.at || target.first != want.first ||
				target.scans != 1 || target.scanFill != 1 || target.scanAt != 5 || target.statements[[2]int{target.fill, target.at}] != sequence[want.index]) {
				t.Errorf("cached %s fired %d times at fill %d statement %d row %d after %d scans at fill %d statement %d, want once at fill %d statement %d row %d after one scan at fill 1 statement 5",
					want.site, fires, target.fill, target.at, target.first, target.scans, target.scanFill, target.scanAt, want.fill, want.at, want.first)
			}
		}
	}
	// Each prefixed layout's candidate follows 8 MiB of plain text in one string, the whole-string
	// redactor marks only the candidate, and the reference places fill 4's start in the plain
	// prefix. The cached trace's 32 prefix rows are the same for both; its scan ends at the
	// string's last piece row, the block's end or the piece where the space after the token is.
	for _, want := range []struct {
		name        string
		candidate   exportStateElement
		first, last int64
		redacted    string
		scanTo      int64
	}{
		{"block", exportUnterminatedBlock(), 32, 56, strings.Repeat("q", 8<<20) + "[redacted]", 2057},
		{"token", exportTrailingToken(), 32, 35, strings.Repeat("q", 8<<20) + "[redacted] stop", 2037},
	} {
		prefixed := exportPrefixedLayout("unit", want.candidate)
		if first, last, ok := prefixed.elements[1].pieces(); !ok || first != want.first || last != want.last {
			t.Errorf("prefixed %s candidate pieces %d-%d (%t), want %d-%d", want.name, first, last, ok, want.first, want.last)
		}
		if got := (audit.Redactor{}).Text(fixtureParts(prefixed.elements[1].parts)).String(); got != want.redacted {
			t.Errorf("the prefixed %s redacts to %d bytes, want %d: the plain prefix, one mark and the text after it", want.name, len(got), len(want.redacted))
		}
		if fill, evidence, ok := prefixed.exportHeaderPlan(nominal); !ok || fill != 4 || evidence["prefix_piece"].(int64) > 31 {
			t.Errorf("the prefixed %s layout plans fill %d (%t), want fill 4 inside the plain prefix: %v", want.name, fill, ok, evidence)
		}
		rows, scanFrom, scanTo := exportPrefixTrace(prefixed, [][3]int64{{1000, 0, exportPieceBytes}, {2000, exportPartsBytes(prefixed.elements[1].parts), exportPieceBytes}})
		if len(rows) != 32 || !rows[2001] || !rows[2032] || rows[2033] || scanFrom != 2001 || scanTo != want.scanTo {
			t.Errorf("prefixed %s trace has %d prefix rows, scan rows %d-%d, want 2001-2032 and 2001-%d", want.name, len(rows), scanFrom, scanTo, want.scanTo)
		}
	}
}
