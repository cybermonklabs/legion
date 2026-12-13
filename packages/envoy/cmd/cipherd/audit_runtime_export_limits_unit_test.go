//go:build multiprocess

package main

import (
	"encoding/binary"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
)

func TestAuditExportFetchDelaysFollowNativeFillAndScalarRange(t *testing.T) {
	t.Parallel()
	d := &exportFetchDelay{first: 100, last: 195}
	declare := func(read, fill int) string {
		return fmt.Sprintf("declare %s scroll cursor without hold for select 1 /* audit_projection_read %d %d */", auditFillCursor, read, fill)
	}
	for _, step := range []struct {
		conn int
		sql  string
		want time.Duration
	}{
		{1, "fetch forward 16 from audit_projection_v1", 0},
		{1, declare(8, 1), 0},
		{1, "fetch absolute 1 from audit_projection_v1", time.Millisecond},
		{1, "move absolute 99 in audit_projection_v1", 0},
		{1, "fetch forward 16 from audit_projection_v1", time.Millisecond},
		{2, declare(9, 2), 0},
		{2, "fetch absolute 1 from audit_projection_v1", time.Millisecond},
		{2, "move absolute 99 in audit_projection_v1", 0},
		{2, "fetch forward 16 from audit_projection_v1", 2600 * time.Millisecond},
		// Interleaving another connection must not move this fill's portal or change its delay.
		{1, "fetch forward 16 from audit_projection_v1", time.Millisecond},
		{2, "move absolute 179 in audit_projection_v1", 0},
		{2, "fetch forward 16 from audit_projection_v1", 2600 * time.Millisecond},
		{2, "fetch forward 16 from audit_projection_v1", time.Millisecond},
		// A rewind is not a FETCH. Its next real FETCH still receives the long hold.
		{2, "move absolute 99 in audit_projection_v1", 0},
		{2, "fetch forward 16 from audit_projection_v1", 2600 * time.Millisecond},
		{2, "fetch forward 16 from audit_projection_run_v1", 0},
		{2, "commit", 0},
		{2, "fetch forward 16 from audit_projection_v1", 0},
		{1, "declare audit_projection_v1 scroll cursor without hold for select 1", 0},
		{1, "fetch absolute 1 from audit_projection_v1", 0},
	} {
		if got := d.delay(pgrelay.StatementStart{Conn: step.conn, SQL: step.sql}); got != step.want {
			t.Fatalf("connection %d statement %q: delay %s, want %s", step.conn, step.sql, got, step.want)
		}
	}
	counts := d.snapshot()
	if len(counts) != 2 || counts[0].Read != 8 || counts[0].Fetches != 3 || counts[0].SmallHolds != 3 || counts[0].LongHolds != 0 ||
		counts[1].Read != 9 || counts[1].Fill != 2 || counts[1].Fetches != 5 || counts[1].SmallHolds != 2 || counts[1].LongHolds != 3 {
		t.Fatalf("delayed native FETCH counts: %+v", counts)
	}
	// The over-premise schedule resets on every labelled fill, not just on a connection's
	// first use, and never delays a pure continuation or run FETCH in its place.
	o := &exportFetchDelay{overrun: true}
	for _, step := range []struct {
		sql  string
		want time.Duration
	}{
		{declare(8, 1), 0}, {"fetch absolute 1 from audit_projection_v1", 11 * time.Second},
		{"fetch forward 16 from audit_projection_v1", 0}, {"commit", 0},
		{declare(8, 2), 0}, {"fetch absolute 1 from audit_projection_v1", 11 * time.Second},
		{"fetch forward 16 from audit_projection_run_v1", 0},
	} {
		if got := o.delay(pgrelay.StatementStart{Conn: 1, SQL: step.sql}); got != step.want {
			t.Fatalf("over-premise statement %q: delay %s, want %s", step.sql, got, step.want)
		}
	}
}

func TestAuditExportStopDelayEvidenceRequiresActualHolds(t *testing.T) {
	t.Parallel()
	at := time.Unix(1800000000, 0)
	tx := attributionTx(8, 2, 1, 0, "fill",
		pgrelay.Statement{SQL: "fetch absolute 1 from audit_projection_v1", Start: at, End: at.Add(time.Millisecond), Steered: pgrelay.ActionHold},
		pgrelay.Statement{SQL: "fetch forward 16 from audit_projection_v1", Start: at, End: at.Add(2600 * time.Millisecond), Steered: pgrelay.ActionHold})
	// attributionTx supplies normal timestamps; place the measured spans after construction.
	tx.sent[0].Start, tx.sent[0].End = at, at.Add(time.Millisecond)
	tx.sent[1].Start, tx.sent[1].End = at, at.Add(2600*time.Millisecond)
	count := exportDelayCount{resourceFillKey: resourceFillKey{Read: 8, Fill: 2}, Fetches: 2, SmallHolds: 1, LongHolds: 1}
	for _, c := range []struct {
		name string
		edit func(*attributionSource, *exportDelayCount)
		want bool
	}{
		{"recorded holds", func(*attributionSource, *exportDelayCount) {}, true},
		{"wrong fill", func(_ *attributionSource, c *exportDelayCount) { c.Fill = 3 }, false},
		{"one unheld FETCH", func(s *attributionSource, _ *exportDelayCount) { s.sent[1].Steered = "" }, false},
		{"long hold not elapsed", func(s *attributionSource, _ *exportDelayCount) { s.sent[1].End = at.Add(time.Second) }, false},
		{"missing FETCH", func(_ *attributionSource, c *exportDelayCount) { c.Fetches++ }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			copy := tx
			copy.Statements = slices.Clone(tx.Statements)
			copy.sent = []*pgrelay.Statement{&copy.Statements[3], &copy.Statements[4]}
			want := count
			c.edit(&copy, &want)
			counts := []exportDelayCount{want}
			if got := exportStopDelayEvidence([]pgrelay.Transaction{copy.Transaction}, counts); got != c.want {
				t.Fatalf("observed %t, want %t: %+v", got, c.want, counts)
			}
		})
	}
}

func TestAuditExportStopObservationRequiresALaterTimeStop(t *testing.T) {
	t.Parallel()
	fill := exportFill{Read: 8, Fill: 2, Complete: true, Joined: true, Success: true, Seconds: 5, Ended: "time"}
	for _, c := range []struct {
		name     string
		fills    []exportFill
		stopped  int
		readable bool
	}{
		{"later stopped", []exportFill{fill}, 1, true},
		{"nothing observed", nil, 0, false},
		{"classification only", []exportFill{func() exportFill { f := fill; f.Fill = 1; return f }()}, 0, true},
		{"cap ended", []exportFill{func() exportFill { f := fill; f.Ended = "buffer"; return f }()}, 0, true},
		{"unjoined", []exportFill{func() exportFill { f := fill; f.Joined = false; return f }()}, 0, false},
		{"missing end", []exportFill{func() exportFill { f := fill; f.Seconds = 0; return f }()}, 0, false},
		{"failed", []exportFill{func() exportFill { f := fill; f.Success = false; return f }()}, 0, false},
	} {
		if stopped, readable := exportStopFills(c.fills); stopped != c.stopped || readable != c.readable {
			t.Errorf("%s: stopped=%d readable=%t, want %d %t", c.name, stopped, readable, c.stopped, c.readable)
		}
	}
}

func TestAuditExportStopRSSUsesResetIdleAndPeakWithoutCapStaging(t *testing.T) {
	t.Parallel()
	baseline := procStatus{VmRSS: 10000, Has: map[string]bool{"VmRSS": true}}
	peak := procStatus{VmHWM: 10000 + 65536, Has: map[string]bool{"VmHWM": true}}
	for _, c := range []struct {
		name     string
		reset    bool
		baseline procStatus
		peak     procStatus
		oom      bool
		complete bool
		want     auditStatus
	}{
		{"at bound without a cap-sized fill", true, baseline, peak, false, true, auditPass},
		{"over bound", true, baseline, procStatus{VmHWM: peak.VmHWM + 1, Has: peak.Has}, false, true, auditFail},
		{"OOM before status", false, procStatus{}, procStatus{}, true, false, auditFail},
		{"no reset", false, baseline, peak, false, true, auditUnknown},
		{"no idle RSS", true, procStatus{}, peak, false, true, auditUnknown},
		{"no peak", true, baseline, procStatus{}, false, true, auditUnknown},
		{"reset did not hold", true, baseline, procStatus{VmHWM: 9999, Has: peak.Has}, false, true, auditUnknown},
		{"incomplete export", true, baseline, peak, false, false, auditUnknown},
	} {
		if got, why := resourceRSSDelta(resourceRSS{ResetOK: c.reset, Baseline: c.baseline, Peak: c.peak, OOM: c.oom, Viable: c.complete}); got != c.want {
			t.Errorf("%s: %s (%s), want %s", c.name, got, why, c.want)
		}
	}
}

// exportOverrunProof is a deterministic two-fill capture. The first fill reads a descriptor and
// piece 0; the second reads piece 0 again, then pieces 1 and 2. Counting the replay twice gives
// the wrong per-transaction cumulative size and completing total, even though all joins match.
type exportOverrunProof struct {
	identity      audit.ProjectionIdentity
	txs           []pgrelay.Transaction
	lines         []map[string]any
	before, after map[string]float64
	exact, spans  int64
	complete      bool
	failedRounds  int
	partial       string
}

func newExportOverrunProof() exportOverrunProof {
	id := attributionIdentity(7, 1)
	const width = int64(600000)
	header := func() []byte {
		cols := attributionColumns(id, resourceHeaderRecord)
		for i := resourceColumnCounts; i < resourceColumns; i++ {
			count := uint64(0)
			if i == resourceColumnCounts+6 {
				count = 4
			}
			cols[i] = binary.BigEndian.AppendUint64(nil, count)
		}
		return pgrelay.EncodeDataRow(cols)
	}
	first := attributionTx(8, 1, 3, 0, "fill",
		attributionFetch("fetch absolute 1 from "+auditFillCursor, header()),
		attributionFetch("fetch forward 2 from "+auditFillCursor, attributionDescriptor(id, 6, 0, width), attributionPayload(id, 6, 0, width, 0)))
	second := attributionTx(8, 2, 3, 20, "fill",
		attributionFetch("fetch absolute 1 from "+auditFillCursor, header()),
		pgrelay.Statement{SQL: "move absolute 2 in " + auditFillCursor},
		attributionFetch("fetch forward 3 from "+auditFillCursor, attributionPayload(id, 6, 0, width, 0), attributionPayload(id, 6, 0, width, 1), attributionPayload(id, 6, 0, width, 2)))
	p := exportOverrunProof{identity: id, spans: 4, exact: 4*88 + width, before: map[string]float64{}, after: map[string]float64{"": 2}, complete: true}
	for i, source := range []attributionSource{first, second} {
		at := time.Unix(1800000000, 0).Add(time.Duration(i) * 13 * time.Second)
		duration := 12 * time.Second
		if i == 1 {
			duration = 11500 * time.Millisecond
		}
		source.Begin, source.End = at, at.Add(duration)
		for j := range source.Statements {
			s := &source.Statements[j]
			s.Start = at.Add(time.Duration(j) * time.Millisecond)
			if j > 3 {
				s.Start = s.Start.Add(11 * time.Second)
			}
			s.End, s.Ready = s.Start.Add(time.Millisecond), s.Start.Add(2*time.Millisecond)
		}
		source.sent[0].End = source.sent[0].Start.Add(11 * time.Second)
		source.sent[0].Steered = pgrelay.ActionHold
		source.commit.End, source.commit.Ready, source.commit.Tag = source.End.Add(-time.Millisecond), source.End, "COMMIT"
		fill := attributionFill(id, 8, i+1, source, 0, 1, i == 1, true)
		fill["time"] = source.End.Add(3 * time.Millisecond).Format(time.RFC3339Nano)
		fill["ended"], fill["fragments"] = "time", 1
		if i == 1 {
			fill["ended"] = "row"
		}
		bytes := int64(2*88 + audit.MaxProjectionPayloadBytes)
		if i == 1 {
			bytes = p.exact
		}
		overrun := map[string]any{"message": exportOverrunLine, "severity": "WARNING", "time": source.End.Add(time.Millisecond).Format(time.RFC3339Nano),
			"kind": "fill", "generation": resourceIdentity(id).Generation, "audit_id": id.AuditID, "spans": p.spans,
			"source_bytes": bytes, "source_bytes_complete": false, "duration_seconds": duration.Seconds() + 0.01}
		p.lines = append(p.lines, overrun)
		if i == 1 {
			p.lines = append(p.lines, map[string]any{"message": exportOverrunCompleted, "severity": "WARNING", "time": source.End.Add(2 * time.Millisecond).Format(time.RFC3339Nano),
				"generation": resourceIdentity(id).Generation, "audit_id": id.AuditID, "spans": p.spans, "source_bytes": p.exact,
				"source_bytes_complete": true, "overruns": 2, "longest_seconds": 12.01})
		}
		p.lines = append(p.lines, fill)
		p.txs = append(p.txs, source.Transaction)
	}
	return p
}

func (p exportOverrunProof) verdict() (auditStatus, string) {
	log := attributionLog(p.lines...) + p.partial
	fills, problems := exportOverrunFills(log, p.txs, p.identity, p.spans)
	return exportOverrunVerdict(log, fills, problems, p.identity, p.exact, p.spans, p.before, p.after, p.complete, p.failedRounds)
}

func TestAuditExportOverrunEvidenceCountsOriginalSpansAcrossFills(t *testing.T) {
	t.Parallel()
	p := newExportOverrunProof()
	// Captured log order need not be the transaction order: joins must use labels and times.
	p.lines[1], p.lines[4] = p.lines[4], p.lines[1]
	p.txs[0], p.txs[1] = p.txs[1], p.txs[0]
	fills, problems := exportOverrunFills(attributionLog(p.lines...), p.txs, p.identity, p.spans)
	if len(problems) != 0 || len(fills) != 2 || fills[0].Fill != 1 || fills[1].Fill != 2 || fills[0].SourceBytes != 262320 || fills[1].SourceBytes != 600352 || fills[1].Start != fills[0].Bytes {
		t.Fatalf("two joined fills with original spans counted once: %+v; problems: %v", fills, problems)
	}
	if got, why := p.verdict(); got != auditPass {
		t.Fatalf("valid reordered capture: %s (%s)", got, why)
	}
}

func TestAuditExportOverrunEvidenceRejectsMissingForeignAndUnmatchedRecords(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		edit func(*exportOverrunProof)
		want auditStatus
	}{
		{"complete capture and cold counter", func(*exportOverrunProof) {}, auditPass},
		{"nonzero baseline", func(p *exportOverrunProof) { p.before[""] = 3; p.after[""] = 5 }, auditPass},
		{"missing first transaction line", func(p *exportOverrunProof) { p.lines = slices.Delete(p.lines, 0, 1) }, auditFail},
		{"missing second transaction line", func(p *exportOverrunProof) { p.lines = slices.Delete(p.lines, 2, 3) }, auditFail},
		{"duplicate transaction line", func(p *exportOverrunProof) { p.lines = append(p.lines, maps.Clone(p.lines[0])) }, auditFail},
		{"foreign transaction kind", func(p *exportOverrunProof) { p.lines[0]["kind"] = "run" }, auditFail},
		{"foreign transaction generation", func(p *exportOverrunProof) {
			p.lines[0]["generation"] = resourceIdentity(attributionIdentity(7, 2)).Generation
		}, auditFail},
		{"foreign transaction audit id", func(p *exportOverrunProof) { p.lines[0]["audit_id"] = 8 }, auditFail},
		{"wrong transaction span count", func(p *exportOverrunProof) { p.lines[0]["spans"] = 5 }, auditFail},
		{"wrong cumulative source count", func(p *exportOverrunProof) { p.lines[0]["source_bytes"] = 262320 + 88 }, auditFail},
		{"transaction claims complete", func(p *exportOverrunProof) { p.lines[0]["source_bytes_complete"] = true }, auditFail},
		{"missing incomplete marker", func(p *exportOverrunProof) { delete(p.lines[0], "source_bytes_complete") }, auditFail},
		{"duration at premise", func(p *exportOverrunProof) { p.lines[0]["duration_seconds"] = 10 }, auditFail},
		{"wrong transaction duration", func(p *exportOverrunProof) { p.lines[0]["duration_seconds"] = 13 }, auditFail},
		{"wrong severity", func(p *exportOverrunProof) { p.lines[0]["severity"] = "INFO" }, auditFail},
		{"unmatched transaction timestamp", func(p *exportOverrunProof) { p.lines[0]["time"] = p.txs[0].Begin.Format(time.RFC3339Nano) }, auditFail},
		{"foreign extra transaction line", func(p *exportOverrunProof) {
			line := maps.Clone(p.lines[0])
			line["time"] = p.txs[1].End.Add(time.Hour).Format(time.RFC3339Nano)
			p.lines = append(p.lines, line)
		}, auditFail},
		{"missing counter step", func(p *exportOverrunProof) { p.after = nil }, auditFail},
		{"wrong counter delta", func(p *exportOverrunProof) { p.after[""] = 1 }, auditFail},
		{"foreign counter label", func(p *exportOverrunProof) { p.after = map[string]float64{"kind=\"fill\"": 2} }, auditFail},
		{"foreign extra counter series", func(p *exportOverrunProof) { p.after["kind=\"run\""] = 1 }, auditFail},
		{"negative counter", func(p *exportOverrunProof) { p.after[""] = -1 }, auditFail},
		{"missing completing line", func(p *exportOverrunProof) { p.lines = slices.Delete(p.lines, 3, 4) }, auditFail},
		{"duplicate completing line", func(p *exportOverrunProof) { p.lines = append(p.lines, maps.Clone(p.lines[3])) }, auditFail},
		{"wrong completing source count", func(p *exportOverrunProof) { p.lines[3]["source_bytes"] = p.exact + 88 }, auditFail},
		{"incomplete completing count", func(p *exportOverrunProof) { p.lines[3]["source_bytes_complete"] = false }, auditFail},
		{"foreign completing id", func(p *exportOverrunProof) { p.lines[3]["audit_id"] = 8 }, auditFail},
		{"wrong completing overrun count", func(p *exportOverrunProof) { p.lines[3]["overruns"] = 1 }, auditFail},
		{"wrong completing longest", func(p *exportOverrunProof) { p.lines[3]["longest_seconds"] = 11.51 }, auditFail},
		{"partial relevant record", func(p *exportOverrunProof) { p.partial = `{"message":"audit export source transaction overran"` }, auditUnknown},
		{"unobserved delay", func(p *exportOverrunProof) { p.txs[0].Statements[3].Steered = "" }, auditUnknown},
		{"failed export round", func(p *exportOverrunProof) { p.failedRounds = 1 }, auditFail},
		{"incomplete archive", func(p *exportOverrunProof) { p.complete = false }, auditFail},
		{"missing native heads", func(p *exportOverrunProof) { p.txs[0].Statements[4].Heads = nil }, auditFail},
		{"foreign native identity", func(p *exportOverrunProof) {
			p.txs[0].Statements[4].Heads[1] = attributionPayload(attributionIdentity(8, 1), 6, 0, 600000, 0)
		}, auditFail},
		{"fill gap", func(p *exportOverrunProof) {
			p.lines[4]["fill"] = 3
			p.txs[1].Statements[2].SQL = strings.ReplaceAll(p.txs[1].Statements[2].SQL, "read 8 2", "read 8 3")
		}, auditFail},
		{"retry read", func(p *exportOverrunProof) {
			p.lines[4]["read"] = 9
			p.txs[1].Statements[2].SQL = strings.ReplaceAll(p.txs[1].Statements[2].SQL, "read 8 2", "read 9 2")
		}, auditFail},
		{"wrong native backend", func(p *exportOverrunProof) { p.lines[1]["backend_pid"] = 999 }, auditFail},
		{"duplicate source transaction", func(p *exportOverrunProof) { p.txs = append(p.txs, p.txs[0]) }, auditFail},
		{"missing native end", func(p *exportOverrunProof) { p.txs[0].End = time.Time{} }, auditFail},
		{"rollback instead of commit", func(p *exportOverrunProof) { p.txs[0].Statements[len(p.txs[0].Statements)-1].Tag = "ROLLBACK" }, auditFail},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newExportOverrunProof()
			c.edit(&p)
			if got, why := p.verdict(); got != c.want {
				t.Fatalf("%s (%s), want %s", got, why, c.want)
			}
		})
	}
}
