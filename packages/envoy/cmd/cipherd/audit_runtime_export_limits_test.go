//go:build multiprocess

package main

import (
	"encoding/binary"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
)

var exportLargeStopProperties = []string{"stop-control", "source-xact-within-premise", "source-xact-no-xid"}

const (
	exportStopFetchDelay    = 2600 * time.Millisecond
	exportSmallFetchDelay   = time.Millisecond
	exportOverrunFetchDelay = 11 * time.Second
	exportOverrunSeries     = "cipher_audit_export_source_overruns_total"
	exportOverrunLine       = "audit export source transaction overran"
	exportOverrunCompleted  = "audit projection row completed after overruns"
	// The internal timer includes client send/receive time outside the relay's span. This is
	// the maximum admitted difference, not a tolerance on the ten-second premise itself.
	exportTimerAllowance = 250 * time.Millisecond
)

// exportFetchDelay follows actual portal statements, not pure Window calls. Every per-row FETCH
// is held. The stop control raises the delay only for later fills' FETCHes wholly inside the
// large plain scalar. Its classification fill must first scan that whole scalar for credential
// anchors; its small structural tail has thousands of spans below one output fragment. Neither
// can stop at a fragment boundary in the middle of those operations.
type exportFetchDelay struct {
	mu          sync.Mutex
	first, last int64
	overrun     bool
	conns       map[int]*exportDelayPortal
	counts      map[resourceFillKey]*exportDelayCount
}

type exportDelayPortal struct {
	key     resourceFillKey
	at      int64
	fetches int
}

type exportDelayCount struct {
	resourceFillKey
	Fetches           int `json:"fetches"`
	SmallHolds        int `json:"small_holds"`
	LongHolds         int `json:"long_holds"`
	ObservedHolds     int `json:"observed_holds"`
	ObservedLongHolds int `json:"observed_long_holds"`
}

func (d *exportFetchDelay) delay(s pgrelay.StatementStart) time.Duration {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.conns == nil {
		d.conns = map[int]*exportDelayPortal{}
	}
	q := sourceSQL(s.SQL)
	if strings.HasPrefix(q, "declare "+auditFillCursor+" ") {
		key, ok := resourceProjectionLabel(s.SQL)
		if ok {
			d.conns[s.Conn] = &exportDelayPortal{key: key}
		} else {
			delete(d.conns, s.Conn)
		}
		return 0
	}
	p := d.conns[s.Conn]
	if p == nil {
		return 0
	}
	if q == "commit" || q == "rollback" || strings.HasPrefix(q, "begin") {
		delete(d.conns, s.Conn)
		return 0
	}
	if at, ok := exportAbsolute(q, "move absolute ", " in "+auditFillCursor); ok {
		p.at = at
		return 0
	}
	first, last := int64(1), int64(1)
	if q == "fetch absolute 1 from "+auditFillCursor {
		p.at = 1
	} else if n, ok := exportAbsolute(q, "fetch forward ", " from "+auditFillCursor); ok && n > 0 {
		first, last = p.at+1, p.at+n
		p.at = last
	} else {
		return 0
	}
	p.fetches++
	if d.counts == nil {
		d.counts = map[resourceFillKey]*exportDelayCount{}
	}
	if d.counts[p.key] == nil {
		d.counts[p.key] = &exportDelayCount{resourceFillKey: p.key}
	}
	count := d.counts[p.key]
	count.Fetches++
	if d.overrun {
		if p.fetches == 1 {
			count.LongHolds++
			return exportOverrunFetchDelay
		}
		return 0
	}
	if p.key.Fill >= 2 && first >= d.first && last <= d.last {
		count.LongHolds++
		return exportStopFetchDelay
	}
	count.SmallHolds++
	return exportSmallFetchDelay
}

func (d *exportFetchDelay) snapshot() []exportDelayCount {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []exportDelayCount
	for _, count := range d.counts {
		out = append(out, *count)
	}
	slices.SortFunc(out, func(a, b exportDelayCount) int {
		if a.Read < b.Read {
			return -1
		}
		if a.Read > b.Read {
			return 1
		}
		return a.Fill - b.Fill
	})
	return out
}

func exportStopDelayEvidence(txs []pgrelay.Transaction, counts []exportDelayCount) bool {
	complete := len(counts) > 0
	for i := range counts {
		c := &counts[i]
		for _, tx := range txs {
			matches := false
			for _, s := range tx.Statements {
				if strings.HasPrefix(sourceSQL(s.SQL), "declare "+auditFillCursor+" ") {
					key, ok := resourceProjectionLabel(s.SQL)
					matches = ok && key == c.resourceFillKey
					break
				}
			}
			if !matches {
				continue
			}
			for _, s := range tx.Statements {
				if strings.HasPrefix(sourceSQL(s.SQL), "fetch ") && strings.HasSuffix(sourceSQL(s.SQL), " from "+auditFillCursor) && s.Steered == pgrelay.ActionHold && !s.End.IsZero() {
					c.ObservedHolds++
					if s.End.Sub(s.Start) >= exportStopFetchDelay {
						c.ObservedLongHolds++
					}
				}
			}
		}
		complete = complete && c.Fetches == c.SmallHolds+c.LongHolds && c.ObservedHolds == c.Fetches && c.ObservedLongHolds >= c.LongHolds
	}
	return complete
}

func (d *exportFetchDelay) install(relay *pgrelay.Relay) func() {
	return relay.Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		delay := d.delay(s)
		if delay == 0 {
			return pgrelay.Steering{}
		}
		hold := make(chan struct{})
		time.AfterFunc(delay, func() { close(hold) })
		return pgrelay.Steering{Hold: hold}
	})
}

// exportLimitWarm leaves a running, contained broker idle after one complete real export. The
// fixture is staged but unpublished, so the reset and idle RSS precede every measured fill.
func exportLimitWarm(t *testing.T, r *exportRig) *exportBroker {
	warm := r.append(1, 0, "limits-warm-")[0]
	b := r.start(0, true, true)
	if !r.await(warm) {
		t.Fatal("the limit control's warm export did not finish")
	}
	awaitLogCaughtUp(t, b.p)
	return b
}

func exportLimitAwait(r *exportRig, c audit.Cursor) bool {
	// These are deliberate relay delays, not two-minute delivery cases. The guard also leaves
	// the stop-removed control time to finish the unchanged row before its premise is judged.
	return auditWait(10*time.Minute, func() bool { return r.cursor(c.Generation).Compare(c) >= 0 })
}

func exportLargeStop(t *testing.T, x *exportRun) {
	if ok, why := containerAvailable(); !ok {
		for _, p := range exportLargeStopProperties {
			x.unknown(p, "stop-control-container", why)
		}
		return
	}
	r := newExportRig(t, x, "")
	f := auditFixtureLegacy128()
	stageAuditFixtures(t, r.ctx, r.db, f)
	b := exportLimitWarm(t, r)
	reset, _ := b.container.ClearRefs(t)
	baseline, _ := b.container.Status(t)
	// Publish in an uncommitted transaction while the independent scalar-range query runs.
	// The exporter can see the row only once both its range and relay hook are ready.
	if _, err := r.db.Exec(r.ctx, "begin"); err != nil {
		t.Fatal(err)
	}
	p := publishAuditFixture(t, r.ctx, r.db, f.Name)
	delay := &exportFetchDelay{}
	if err := r.db.QueryRow(r.ctx, `with spans as materialized (
		select p.*, row_number() over (order by p.record_kind,p.segment,p.ordinal) as native
		from audit a cross join lateral audit_projection_spans_v1(a.xact_id,a.kind,a.enrollment_id,a.request_id,a.grant_id,a.actor,a.detail,a.facts) p where a.id=$1
	) select min(native),max(native) from spans where record_kind=1 and piece>=0
		and (segment,sequence) in (select segment,sequence from spans where record_kind=1 and scalar_length=$2)`, p.Identity.AuditID, 128<<20).Scan(&delay.first, &delay.last); err != nil {
		t.Fatal("count the stop fixture's native scalar range: ", err)
	}
	stop := delay.install(r.relays[0])
	defer stop()
	began := time.Now()
	if _, err := r.db.Exec(r.ctx, "commit"); err != nil {
		t.Fatal(err)
	}
	delivered := exportLimitAwait(r, p.Cursor)
	peak, _ := b.container.Status(t)
	isolation := b.container.Isolation(t)
	awaitLogCaughtUp(t, b.p)
	row, found := exportFind(exportRecords(t, r.storage), p.Cursor)
	equal, n := false, int64(0)
	if found {
		equal, n = exportCompareFixture(t, r.storage, row, f, p)
	}
	fills := exportLogFills(b.p.Log())[p.Identity.AuditID]
	exportJoinFills(fills, r.relays[0].Transactions(), began)
	stopped, readable, _ := exportStopFills(fills)
	counts := delay.snapshot()
	delayObserved := exportStopDelayEvidence(r.relays[0].Transactions(), counts)
	causalOverrun := false
	for _, f := range fills {
		for _, c := range counts {
			if f.Read == c.Read && f.Fill == c.Fill && f.Fill >= 2 && f.Seconds > 10 &&
				time.Duration(c.LongHolds)*exportStopFetchDelay > 10*time.Second && c.ObservedLongHolds >= c.LongHolds {
				causalOverrun = true
			}
		}
	}
	// 16 native rows x 256 KiB = at most 4 MiB per payload FETCH. A full later
	// 16-MiB fill wholly inside the scalar needs >=4 delayed FETCHes: 4 x 2.6 = 10.4 s.
	minimumFetches := (exportFillCapBytes + 16*audit.MaxProjectionPayloadBytes - 1) / (16 * audit.MaxProjectionPayloadBytes)
	observed := map[string]any{"fixture": f.Name, "delivered": delivered, "content_equal": equal, "reconstructed_bytes": n,
		"isolation": isolation, "fills": fills, "delayed_fetch_counts": counts, "delay_observed": delayObserved, "time_stops": stopped, "causal_overlong_fill": causalOverrun, "scalar_first_native_row": delay.first, "scalar_last_native_row": delay.last,
		"small_fetch_delay_ms": exportSmallFetchDelay.Milliseconds(), "later_scalar_fetch_delay_ms": exportStopFetchDelay.Milliseconds(),
		"maximum_payload_bytes_per_fetch": 16 * audit.MaxProjectionPayloadBytes, "cap_bytes": exportFillCapBytes,
		"minimum_full_scalar_fill_fetches": minimumFetches, "minimum_nonstopping_delay_seconds": (time.Duration(minimumFetches) * exportStopFetchDelay).Seconds(),
		"rss_reset": reset, "idle_vmrss_kib": baseline.VmRSS, "peak_vmhwm_kib": peak.VmHWM, "rss_delta_kib": peak.VmHWM - baseline.VmRSS,
		"cap_staging_required": false}
	x.e.record("", "stop-control-fills", auditPass, "information: every logged fill's BEGIN-to-end seconds, fragments and ended; every FETCH held, with the long delay limited to later fills' plain-scalar payload FETCHes; no cap-staged RSS precondition in this intentionally early-stopping case", observed)
	status, why := exportStopRSS(reset, baseline, peak, isolation.OOMKilled, delivered && equal)
	resourceRecord(x.e, x.selected, "stop-control", "stop-control-rss", status, why, "clear_refs reset, idle VmRSS and peak VmHWM through the complete export give a delta <=65536 KiB, without requiring a cap-sized fill", observed)
	x.judge("stop-control", "stop-control-content", delivered && found && equal && n == f.reference(p).Bytes && isolation.Valid, "the same >=128-MiB legacy fixture reconstructs byte-exactly on one 500m/1-GiB contained broker", observed)
	if !readable || !delayObserved || stopped == 0 {
		x.unknownWith("stop-control", "stop-control-exercised", "at least one complete, joined actual fill ended=time", "no time stop was observed, or a fill record or its transaction end is missing", observed)
		if !(delivered && equal && readable && delayObserved && causalOverrun) {
			x.unknownWith("source-xact-within-premise", "stop-control-exercised", "the deliberate delay exercised the time stop", "no usable time-stop observation", observed)
		}
	} else {
		x.judge("stop-control", "stop-control-exercised", true, "at least one actual fill ended=time", observed)
	}
	// No delayed transaction is excluded here. A missing time stop cannot turn a real overrun
	// into UNKNOWN: the stop-removed control must fail this existing premise assertion.
	r.assertPremise("legacy-128m-time-stop", began, nil, "fill", "discovery", "sampler")
}

func exportStopFills(fills []exportFill) (stopped int, readable, overlong bool) {
	readable = len(fills) > 0
	for _, f := range fills {
		readable = readable && f.Complete && f.Success && f.Joined && f.Seconds > 0
		overlong = overlong || f.Seconds > 10
		if f.Fill >= 2 && f.Complete && f.Success && f.Joined && f.Seconds > 0 && f.Ended == "time" {
			stopped++
		}
	}
	return
}

// exportStopRSS uses the reader-resources measurement, not its different cap-staged premise.
func exportStopRSS(reset bool, baseline, peak procStatus, oom, complete bool) (auditStatus, string) {
	switch {
	case oom:
		return auditFail, "the broker was OOM-killed"
	case !reset || baseline.needs("VmRSS") != nil || peak.needs("VmHWM") != nil:
		return auditUnknown, "no owned clear_refs reset, idle VmRSS or peak VmHWM"
	case peak.VmHWM < baseline.VmRSS:
		return auditUnknown, "peak VmHWM is below post-reset idle VmRSS"
	case peak.VmHWM-baseline.VmRSS > resourceRSSBoundKiB:
		return auditFail, "peak VmHWM minus idle VmRSS exceeds 65536 KiB"
	case !complete:
		return auditUnknown, "the byte-identical export did not complete"
	default:
		return auditPass, ""
	}
}

// exportOverrunFill contains only counts, identities and times, never native heads or payloads.
type exportOverrunFill struct {
	exportFill
	Conn              int       `json:"conn"`
	Begin             time.Time `json:"begin"`
	End               time.Time `json:"end"`
	Logged            time.Time `json:"logged"`
	Spans             int64     `json:"spans"`
	SourceBytes       int64     `json:"source_bytes_so_far"`
	FirstFetchSeconds float64   `json:"first_fetch_seconds"`
	FirstFetchHeld    bool      `json:"first_fetch_held"`
}

func exportLargeOverrun(t *testing.T, x *exportRun) {
	if ok, why := containerAvailable(); !ok {
		x.unknown("premise-exceeded-reported", "overrun-container", why)
		return
	}
	r := newExportRig(t, x, "")
	// One simple 12-MiB scalar is above the inline bound but keeps this deliberately
	// over-premise case small. No credential-like text or model call is involved.
	f := auditFixture{Name: "overrun-12m", Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("wide", fixtureString(auditFixturePart{"q", 12 << 20})))}
	stageAuditFixtures(t, r.ctx, r.db, f)
	b := exportLimitWarm(t, r)
	before := scrapeMetric(t, b.p.MetricsAddr(t), exportOverrunSeries)
	r.relays[0].KeepRowHeads(256)
	delay := &exportFetchDelay{overrun: true}
	stop := delay.install(r.relays[0])
	defer stop()
	began := time.Now()
	p := publishAuditFixture(t, r.ctx, r.db, f.Name)
	var exact, spans int64
	if err := r.db.QueryRow(r.ctx, `select count(*) filter (where p.record_kind=1)*88 + coalesce(sum(octet_length(p.data)) filter (where p.record_kind=1),0), count(*) filter (where p.record_kind=1) from audit a cross join lateral audit_projection_spans_v1(a.xact_id, a.kind, a.enrollment_id, a.request_id, a.grant_id, a.actor, a.detail, a.facts) p where a.id=$1`, p.Identity.AuditID).Scan(&exact, &spans); err != nil {
		t.Fatal("independently count decoded source spans: ", err)
	}
	delivered := exportLimitAwait(r, p.Cursor)
	awaitLogCaughtUp(t, b.p)
	log := b.p.Log()
	through := time.Now()
	txs := premiseSpan(r.relays[0].Transactions(), began, through, nil)
	fills, problems := exportOverrunFills(log, txs, p.Identity, spans)
	row, found := exportFind(exportRecords(t, r.storage), p.Cursor)
	equal, n := false, int64(0)
	if found {
		equal, n = exportCompareFixture(t, r.storage, row, f, p)
	}
	after := scrapeMetric(t, b.p.MetricsAddr(t), exportOverrunSeries)
	status, why := exportOverrunVerdict(log, fills, problems, p.Identity, exact, spans, before, after,
		delivered && found && equal && n == f.reference(p).Bytes && exportOccurrences(exportRecords(t, r.storage), p.Cursor) == 1,
		len(recordsWith(log, auditRoundFailed, nil)))
	observed := map[string]any{"fixture": f.Name, "plain_scalar_bytes": 12 << 20, "first_fetch_delay_seconds": exportOverrunFetchDelay.Seconds(),
		"source_xact_within_premise": "explicitly outside this property: every transaction of this separate over-premise reporting rig is excluded; assertPremise is not called on this rig",
		"delivered":                  delivered, "content_equal": equal, "reconstructed_bytes": n, "independent_source_bytes": exact, "independent_span_count": spans,
		"span_record_bytes": 88, "counter_before": before, "counter_before_absent_means_zero": true, "counter_after": after, "fills": fills, "attribution_problems": problems,
		"delayed_fetch_counts": delay.snapshot(), "transaction_lines": exportOverrunLogEvidence(log, exportOverrunLine), "completing_lines": exportOverrunLogEvidence(log, exportOverrunCompleted),
		"duration_client_allowance_seconds": exportTimerAllowance.Seconds(), "failed_round_classes": r.failedRoundClasses()}
	resourceRecord(x.e, x.selected, "premise-exceeded-reported", "over-premise-fill-reporting", status, why,
		"complete byte-identical export and cursor progress without failed rounds or refills; exactly one incomplete per-transaction WARN for every observed >10-s source fill, the exact /metrics delta, and one complete row WARN with independent source bytes, overrun count and exact longest logged duration", observed)
}

// exportOverrunFills joins every fill line to exactly one relay transaction using its canonical
// read/fill label and native row identity. It independently deduplicates span rows across fills
// by native row number, including lookahead and rewind FETCHes, to count source bytes so far.
func exportOverrunFills(log string, txs []pgrelay.Transaction, identity audit.ProjectionIdentity, spans int64) ([]exportOverrunFill, []string) {
	var out []exportOverrunFill
	var problems []string
	problem := func(why string) { problems = append(problems, why) }
	carried := map[resourceFillKey][]pgrelay.Transaction{}
	for _, tx := range txs {
		kind := sourceKindOf(tx)
		if kind != "fill" {
			if resourceIsSource(tx) && (tx.End.IsZero() || tx.End.Sub(tx.Begin) > 10*time.Second) {
				problem("an unplanned source transaction is open or overlong")
			}
			continue
		}
		declares := 0
		for _, s := range tx.Statements {
			if strings.HasPrefix(sourceSQL(s.SQL), "declare "+auditFillCursor+" ") {
				declares++
				key, ok := resourceProjectionLabel(s.SQL)
				if !ok || key.Fill < 1 {
					problem("a native fill lacks a canonical read/fill label")
				} else {
					carried[key] = append(carried[key], tx)
				}
			}
		}
		if declares != 1 {
			problem("a native fill did not declare exactly one source selection")
		}
	}
	seen := map[resourceFillKey]bool{}
	for _, line := range recordsWith(log, "audit projection fill", nil) {
		read, r := resourceLogInt(line, "read")
		fill, f := resourceLogInt(line, "fill")
		row, idOK := resourceLogIdentity(line)
		key := resourceFillKey{Read: uint64(read), Fill: int(fill)}
		logged, err := time.Parse(time.RFC3339Nano, stringField(line, "time"))
		matches := carried[key]
		if !r || !f || read == 0 || fill == 0 || !idOK || row != resourceIdentity(identity) || err != nil || seen[key] || len(matches) != 1 {
			problem("a fill line has missing, foreign, repeated or unmatched join fields")
			continue
		}
		seen[key] = true
		tx := matches[0]
		if len(tx.Statements) == 0 {
			problem("a fill has no native COMMIT")
		} else if end := tx.Statements[len(tx.Statements)-1]; sourceSQL(end.SQL) != "commit" || end.Tag != "COMMIT" || end.Status != 'I' || end.Ready != tx.End {
			problem("a fill did not successfully COMMIT its source transaction")
		}
		pid, pidOK := resourceLogInt(line, "backend_pid")
		bytes, byteOK := resourceLogInt(line, "bytes")
		fragments, fragOK := resourceLogInt(line, "fragments")
		success, successOK := line["success"].(bool)
		done, doneOK := line["done"].(bool)
		ended := stringField(line, "ended")
		if !pidOK || pid != int64(tx.PID) || !byteOK || !fragOK || !successOK || !success || !doneOK || done != (ended == "row") ||
			(ended != "row" && ended != "time" && ended != "buffer") || tx.End.IsZero() || logged.Before(tx.End) {
			problem("a fill lacks a successful complete log/native end")
		}
		out = append(out, exportOverrunFill{exportFill: exportFill{Read: uint64(read), Fill: int(fill), Bytes: bytes, Fragments: fragments, Success: success, Ended: ended, Complete: true, Joined: true, Seconds: tx.End.Sub(tx.Begin).Seconds()}, Conn: tx.Conn, Begin: tx.Begin, End: tx.End, Logged: logged})
	}
	if len(seen) != len(carried) {
		problem("a native fill has no unique matching fill line")
	}
	slices.SortFunc(out, func(a, b exportOverrunFill) int { return a.Begin.Compare(b.Begin) })
	counted := map[int64]int64{}
	var total int64
	for i := range out {
		f := &out[i]
		if f.Fill != i+1 || i > 0 && (f.Read != out[0].Read || out[i-1].Ended == "row" || f.Begin.Before(out[i-1].End)) {
			problem("the row was retried, refilled, overlapped, or has a fill gap")
		}
		if i > 0 {
			f.Start = out[i-1].Start + out[i-1].Bytes
		}
		tx := carried[resourceFillKey{Read: f.Read, Fill: f.Fill}][0]
		var portal resourcePortal
		firstFetch := true
		for _, s := range tx.Statements {
			from, _, fetched := portal.step(sourceSQL(s.SQL), s.Rows)
			if !fetched {
				continue
			}
			if firstFetch {
				f.FirstFetchSeconds = s.End.Sub(s.Start).Seconds()
				f.FirstFetchHeld = s.Steered == pgrelay.ActionHold
				firstFetch = false
			}
			if s.Rows != len(s.Heads) || s.End.IsZero() || s.Code != "" {
				problem("a native FETCH lacks complete successful row heads")
			}
			for j, raw := range s.Heads {
				h, ok := resourceNativeHeadOf(raw)
				if !ok || h.row != resourceIdentity(identity) {
					problem("a native FETCH has a missing or foreign source identity")
					continue
				}
				if h.kind == resourceHeaderRecord {
					cols, _ := projectionPrefixColumns(raw)
					var count int64
					for k := resourceColumnCounts; k < resourceColumns; k++ {
						if k >= len(cols) || len(cols[k]) != 8 {
							problem("a native header lacks its segment counts")
							continue
						}
						count += int64(binary.BigEndian.Uint64(cols[k]))
					}
					f.Spans = count
					continue
				}
				position := from + int64(j) + 1
				if h.kind != resourceSpanRecord || !h.span || h.payloadWidth < -1 || position < 2 || position > spans+1 {
					problem("a native span head has invalid metadata or position")
					continue
				}
				bytes := 88 + int64(max(h.payloadWidth, 0))
				if previous, ok := counted[position]; ok {
					if previous != bytes {
						problem("a repeated native span changed its decoded width")
					}
				} else {
					counted[position] = bytes
					total += bytes
				}
			}
		}
		f.SourceBytes = total
		if f.Spans != spans {
			problem("a fill's native header disagrees with the independent span count")
		}
	}
	if int64(len(counted)) != spans {
		problem("the completed read did not independently observe every original source span")
	}
	return out, problems
}

func exportOverrunLogEvidence(log, message string) []map[string]any {
	var out []map[string]any
	for _, line := range recordsWith(log, message, nil) {
		safe := map[string]any{}
		for _, key := range []string{"time", "severity", "kind", "generation", "audit_id", "spans", "source_bytes", "source_bytes_complete", "duration_seconds", "overruns", "longest_seconds"} {
			if value, ok := line[key]; ok {
				safe[key] = value
			}
		}
		out = append(out, safe)
	}
	return out
}

func stringField(line map[string]any, key string) string {
	value, _ := line[key].(string)
	return value
}

// exportOverrunVerdict never filters foreign records away. A record has to join one specific
// transaction between its relay end and its fill log, and every such transaction must join once.
// A malformed/partial relevant JSON line is missing evidence, not an absent optional record.
func exportOverrunVerdict(log string, fills []exportOverrunFill, problems []string, identity audit.ProjectionIdentity, exact, spans int64, before, after map[string]float64, complete bool, failedRounds int) (auditStatus, string) {
	if len(problems) != 0 {
		return auditFail, strings.Join(problems, "; ")
	}
	if !complete || failedRounds != 0 {
		return auditFail, "the export did not complete byte-identically without failed rounds"
	}
	if len(fills) == 0 || exact <= 0 || spans <= 0 {
		return auditUnknown, "no complete independently counted source fill"
	}
	for raw := range strings.Lines(log) {
		if strings.Contains(raw, exportOverrunLine) || strings.Contains(raw, exportOverrunCompleted) || strings.Contains(raw, "audit projection fill") {
			if _, ok := logRecord(raw); !ok {
				return auditUnknown, "a relevant broker log record is partial or malformed"
			}
		}
	}
	lines := recordsWith(log, exportOverrunLine, nil)
	completed := recordsWith(log, exportOverrunCompleted, nil)
	used := make([]bool, len(lines))
	overruns := 0
	longest := float64(0)
	for _, f := range fills {
		if !f.Complete || !f.Joined || !f.Success || f.End.IsZero() || !f.FirstFetchHeld || f.FirstFetchSeconds < exportOverrunFetchDelay.Seconds() {
			return auditUnknown, "the first actual FETCH of every fill was not observed held for eleven seconds"
		}
		if f.Seconds <= 10 {
			return auditUnknown, "the delayed source transaction did not independently exceed the premise"
		}
		overruns++
		match := -1
		for j, line := range lines {
			at, err := time.Parse(time.RFC3339Nano, stringField(line, "time"))
			if err == nil && !at.Before(f.End) && !at.After(f.Logged) {
				if match != -1 || used[j] {
					return auditFail, "an overrunning transaction has duplicate or ambiguous lines"
				}
				match = j
			}
		}
		if match < 0 {
			return auditFail, "an independently observed overrunning transaction has no matching line"
		}
		used[match] = true
		line := lines[match]
		id, idOK := resourceLogInt(line, "audit_id")
		count, countOK := resourceLogInt(line, "spans")
		bytes, bytesOK := resourceLogInt(line, "source_bytes")
		sizeComplete, sizeOK := line["source_bytes_complete"].(bool)
		duration, durationOK := line["duration_seconds"].(float64)
		if !idOK || id != identity.AuditID || stringField(line, "generation") != audit.SourceGeneration(identity.SourceGeneration).String() || stringField(line, "kind") != "fill" || stringField(line, "severity") != "WARNING" ||
			!countOK || count != spans || count != f.Spans || !bytesOK || bytes != f.SourceBytes || bytes > exact || !sizeOK || sizeComplete ||
			!durationOK || math.IsNaN(duration) || math.IsInf(duration, 0) || duration <= 10 || math.Abs(duration-f.Seconds) > exportTimerAllowance.Seconds() {
			return auditFail, "a transaction's overrun line has wrong identity, counts, completeness or duration"
		}
		longest = max(longest, duration)
	}
	if overruns != len(lines) {
		return auditFail, "foreign or unmatched per-transaction overrun lines remain"
	}
	validCounter := func(values map[string]float64, cold bool) (float64, bool) {
		// The production counter registers no sample until its first overrun. An observed
		// cold scrape is zero; a missing sample after an observed overrun is a failure.
		if cold && len(values) == 0 {
			return 0, true
		}
		value, ok := values[""]
		return value, ok && len(values) == 1 && !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0 && math.Trunc(value) == value
	}
	start, startOK := validCounter(before, true)
	end, endOK := validCounter(after, false)
	if !startOK || !endOK {
		return auditFail, "the overrun counter has a missing or foreign series, or an invalid count"
	}
	if end-start != float64(overruns) {
		return auditFail, "the overrun counter delta differs from the independently observed transaction count"
	}
	if len(completed) != 1 {
		return auditFail, "the row does not have exactly one completing overrun line"
	}
	line := completed[0]
	id, idOK := resourceLogInt(line, "audit_id")
	count, countOK := resourceLogInt(line, "spans")
	bytes, bytesOK := resourceLogInt(line, "source_bytes")
	n, nOK := resourceLogInt(line, "overruns")
	sizeComplete, sizeOK := line["source_bytes_complete"].(bool)
	maximum, maximumOK := line["longest_seconds"].(float64)
	at, err := time.Parse(time.RFC3339Nano, stringField(line, "time"))
	last := fills[len(fills)-1]
	if !idOK || id != identity.AuditID || stringField(line, "generation") != audit.SourceGeneration(identity.SourceGeneration).String() || stringField(line, "severity") != "WARNING" ||
		!countOK || count != spans || !bytesOK || bytes != exact || bytes != last.SourceBytes || !nOK || n != int64(overruns) || !sizeOK || !sizeComplete ||
		!maximumOK || maximum != longest || err != nil || at.Before(last.End) || at.After(last.Logged) || last.Ended != "row" {
		return auditFail, "the completing line does not give the row's exact counted bytes, overruns and longest duration"
	}
	return auditPass, ""
}
