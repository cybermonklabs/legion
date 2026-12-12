package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// testOverrunsSeries is the counter a test's timer counts on, on a registry of the test's own.
const testOverrunsSeries = "cipher_audit_export_source_overruns_total"

// overrunCount is the value of the test's overrun counter on registry, 0 while it has no sample.
func overrunCount(t *testing.T, registry *metrics.Registry) int64 {
	t.Helper()
	for _, line := range strings.Split(string(registry.Text(testOverrunsSeries)), "\n") {
		if value, ok := strings.CutPrefix(line, testOverrunsSeries+" "); ok {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("the counter's sample %q: %v", line, err)
			}
			return count
		}
	}
	return 0
}

// overrunLines is each record of message, in order, its attributes by key; each must be at WARN.
func overrunLines(t *testing.T, records *logtest.Recorder, message string) []map[string]slog.Value {
	t.Helper()
	var lines []map[string]slog.Value
	for _, record := range records.Records() {
		if record.Message != message {
			continue
		}
		if record.Level != slog.LevelWarn {
			t.Errorf("%q is logged at %s; want WARN", message, record.Level)
		}
		line := map[string]slog.Value{}
		record.Attrs(func(attr slog.Attr) bool {
			line[attr.Key] = attr.Value
			return true
		})
		lines = append(lines, line)
	}
	return lines
}

// lineKeys is a line's keys, sorted.
func lineKeys(line map[string]slog.Value) []string {
	keys := make([]string, 0, len(line))
	for key := range line {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// sortedKeys is keys, sorted.
func sortedKeys(keys ...string) []string {
	slices.Sort(keys)
	return keys
}

// TestAuditSourceTimerCountsOnlyPastThePremise times one source transaction of each kind on a fake
// clock, with the audit-id fields its caller hands the timer: one that lasts exactly ten seconds
// counts and logs nothing, and one just past ten seconds adds one to the counter and logs one WARN
// line of kind, generation, those fields and its duration, and nothing else. A nil timer reads no
// clock and reports nothing.
func TestAuditSourceTimerCountsOnlyPastThePremise(t *testing.T) {
	generation := audit.SourceGeneration(uuid.MustParse("6f1c2b0a-2d4e-4f7a-9b1c-3e5d7f9a1b2c"))
	for _, test := range []struct {
		name string
		kind string
		held []slog.Attr
		keys []string
	}{
		{
			name: "a fill names its row and its decoded source bytes so far, never complete",
			kind: sourceFill,
			held: []slog.Attr{slog.Int64("audit_id", 7), slog.Int64("spans", 40), slog.Int64("source_bytes", 4096), slog.Bool("source_bytes_complete", false)},
			keys: []string{"audit_id", "spans", "source_bytes", "source_bytes_complete"},
		},
		{
			name: "a run names its first row and the last its cursor reached",
			kind: sourceRun,
			held: []slog.Attr{slog.Int64("first_audit_id", 7), slog.Int64("last_audit_id", 9)},
			keys: []string{"first_audit_id", "last_audit_id"},
		},
		{
			name: "a discovery names the first and last candidates it returned",
			kind: sourceDiscovery,
			held: []slog.Attr{slog.Int64("first_audit_id", 3), slog.Int64("last_audit_id", 5)},
			keys: []string{"first_audit_id", "last_audit_id"},
		},
		{
			name: "a discovery that returned no candidate names no audit id",
			kind: sourceDiscovery,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			registry := metrics.New()
			timer := NewAuditSourceTimer(registry.NewCounter(testOverrunsSeries, "test"))
			at := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
			timer.now = func() time.Time { return at }
			ctx := context.Background()

			begun := timer.begin()
			at = at.Add(auditSourcePremise)
			timer.end(ctx, test.kind, generation, begun, test.held...)
			if lines := overrunLines(t, records, sourceOverranLine); len(lines) != 0 || overrunCount(t, registry) != 0 {
				t.Fatalf("a transaction of exactly ten seconds logged %d lines and counted %d; want none", len(lines), overrunCount(t, registry))
			}

			begun = timer.begin()
			at = at.Add(auditSourcePremise + 250*time.Millisecond)
			timer.end(ctx, test.kind, generation, begun, test.held...)
			lines := overrunLines(t, records, sourceOverranLine)
			if len(lines) != 1 || overrunCount(t, registry) != 1 {
				t.Fatalf("a transaction past ten seconds logged %d lines and counted %d; want one of each", len(lines), overrunCount(t, registry))
			}
			line := lines[0]
			if want := sortedKeys(append([]string{"kind", "generation", "duration_seconds"}, test.keys...)...); !slices.Equal(lineKeys(line), want) {
				t.Fatalf("the line's fields are %v; want %v", lineKeys(line), want)
			}
			if line["kind"].String() != test.kind || line["generation"].String() != generation.String() || line["duration_seconds"].Float64() != 10.25 {
				t.Fatalf("the line reads kind %s, generation %s, duration_seconds %v; want %s, %s, 10.25",
					line["kind"], line["generation"], line["duration_seconds"], test.kind, generation)
			}
			for _, held := range test.held {
				if !line[held.Key].Equal(held.Value) {
					t.Errorf("the line's %s is %v; want %v", held.Key, line[held.Key], held.Value)
				}
			}
			if records := len(records.Records()); records != 1 {
				t.Fatalf("the timer wrote %d records; want its one line", records)
			}
		})
	}

	t.Run("a nil timer reads no clock and reports nothing", func(t *testing.T) {
		records := &logtest.Recorder{}
		logtest.SetDefault(t, records)
		var timer *AuditSourceTimer
		if begun := timer.begin(); !begun.IsZero() {
			t.Fatalf("a nil timer's begin read %v", begun)
		}
		timer.end(context.Background(), sourceRun, generation, time.Time{})
		if timer.overran(context.Background(), sourceFill, generation, time.Hour) || len(records.Records()) != 0 {
			t.Fatal("a nil timer reported an overrun")
		}
	})
}

// TestAuditSourceSizeCountsEachSpanRowOnce counts a row's span rows in the order a per-row
// projection's fills can reach them: forward, a lookahead ahead of the reads, a rewind over rows
// already read, and the header and rows its header does not count. Each span row the header
// counts adds auditProjectionRunSpanBytes and its payload once; the count is complete only once
// every one of them was counted, and a later fill's header changes nothing.
func TestAuditSourceSizeCountsEachSpanRowOnce(t *testing.T) {
	counts := [auditProjectionSegments]int64{2, 2, 2, 2, 2, 2, 70, 3}
	var spans int64
	for _, count := range counts {
		spans += count
	}
	payload := func(native int64) int { return int(native%7) * 100 }
	var want int64
	for native := int64(2); native < spans+2; native++ {
		want += auditProjectionRunSpanBytes + int64(payload(native))
	}

	var size sourceSize
	size.header(counts)
	var order []int64
	for native := int64(2); native < 40; native++ {
		order = append(order, native)
	}
	// A lookahead past the reads, then the reads again from before it, and a rewind.
	order = append(order, 70, 71, 72, 40, 41, 42, 12, 13, 14)
	for native := int64(43); native < spans+2; native++ {
		order = append(order, native)
	}
	order = append(order, 1, spans+2, 0)
	missing := int64(50)
	for _, native := range order {
		if native != missing {
			size.count(native, payload(native))
		}
	}
	if size.complete() || size.counted != spans-1 {
		t.Fatalf("with one span row uncounted the size counted %d of %d rows, complete %t; want %d and incomplete", size.counted, spans, size.complete(), spans-1)
	}
	size.header([auditProjectionSegments]int64{2, 2, 2, 2, 2, 2, 2, 2})
	size.count(missing, payload(missing))
	size.count(missing, payload(missing))
	if !size.complete() || size.spans != spans || size.bytes != want {
		t.Fatalf("the size counted %d bytes over %d of %d rows, complete %t; want %d bytes, complete", size.bytes, size.counted, size.spans, size.complete(), want)
	}
}

// TestAuditProjectionRowOverranLineClaimsATotalOnlyWhenComplete logs the line a per-row projection
// writes when it completes after overruns: with every span row counted it holds the row's exact
// decoded source bytes, and with one uncounted it says the count is incomplete and holds no total.
func TestAuditProjectionRowOverranLineClaimsATotalOnlyWhenComplete(t *testing.T) {
	identity := audit.ProjectionIdentity{SourceGeneration: uuid.MustParse("6f1c2b0a-2d4e-4f7a-9b1c-3e5d7f9a1b2c"), AuditID: 42, At: time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)}
	counts := [auditProjectionSegments]int64{2, 2, 2, 2, 2, 2, 4, 2}
	for _, complete := range []bool{true, false} {
		t.Run("complete "+strconv.FormatBool(complete), func(t *testing.T) {
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			var size sourceSize
			size.header(counts)
			for native := int64(2); native < 20; native++ {
				if complete || native != 9 {
					size.count(native, 10)
				}
			}
			logRowOverran(context.Background(), identity, 3, 12500*time.Millisecond, &size)
			lines := overrunLines(t, records, rowOverranLine)
			if len(lines) != 1 {
				t.Fatalf("%d lines; want one", len(lines))
			}
			line := lines[0]
			keys := []string{"generation", "audit_id", "overruns", "longest_seconds", "spans", "source_bytes_complete"}
			if complete {
				keys = append(keys, "source_bytes")
			}
			if !slices.Equal(lineKeys(line), sortedKeys(keys...)) {
				t.Fatalf("the line's fields are %v; want %v", lineKeys(line), sortedKeys(keys...))
			}
			if line["generation"].String() != audit.SourceGeneration(identity.SourceGeneration).String() || line["audit_id"].Int64() != 42 ||
				line["overruns"].Int64() != 3 || line["longest_seconds"].Float64() != 12.5 || line["spans"].Int64() != 18 ||
				line["source_bytes_complete"].Bool() != complete {
				t.Fatalf("the line reads %v", line)
			}
			if complete && line["source_bytes"].Int64() != 18*(auditProjectionRunSpanBytes+10) {
				t.Fatalf("the line claims %d source bytes; want %d", line["source_bytes"].Int64(), 18*(auditProjectionRunSpanBytes+10))
			}
		})
	}
}

// readFillsOn reads p's whole projection on ctx in caller fills of size bytes, and answers the
// bytes and the number of fills.
func readFillsOn(t *testing.T, ctx context.Context, p *AuditProjection, size int) ([]byte, int) {
	t.Helper()
	buf := make([]byte, size)
	var out bytes.Buffer
	for fills := 1; ; fills++ {
		n, done, err := p.Window(ctx, buf)
		if err != nil {
			t.Fatalf("fill %d: %v", fills, err)
		}
		if n == 0 && !done {
			t.Fatal("a fill made no progress")
		}
		out.Write(buf[:n])
		if done {
			return out.Bytes(), fills
		}
		if fills > 1000 {
			t.Fatal("the projection did not finish")
		}
	}
}

// TestProjectionFillOverrunsAreCountedAndLogged reads a row of two 4-MiB fragments and a quarter
// of one more through the store, on a context that carries a timer, its fills timed by the fills'
// fake clock. While that clock is slow every fill runs past ten seconds: each adds one to the
// counter and logs one line naming its row, the header's span count and the row's decoded source
// bytes counted so far, marked incomplete; the fill that completes the row also logs the row's
// line, whose exact decoded source bytes equal an independent SQL count over the same row. While
// the clock is fast, the fills write neither line and count nothing.
func TestProjectionFillOverrunsAreCountedAndLogged(t *testing.T) {
	h := newProjectionHarness(t)
	const fragment = audit.ProjectionFragmentBytes
	scalar := strings.Repeat("A ", 9*fragment/8)
	identity := h.insert(sourceRow{kind: "legacy.kind", actor: "broker:test", detail: `"` + scalar + `"`})
	want := expectedRow(t, identity, h.storedColumns(identity.AuditID), []byte(`"`+scalar+`"`), nil)
	if len(want) <= 2*fragment || len(want) >= 3*fragment {
		t.Fatalf("the row is %d bytes; want two fragments and part of a third", len(want))
	}
	counts, _ := h.header(identity.AuditID)
	var spans int64
	for _, count := range counts {
		spans += count
	}
	var exact int64
	if err := h.admin.Pool.QueryRow(context.Background(), `select count(*) filter (where p.record_kind=1)*88 + coalesce(sum(octet_length(p.data)) filter (where p.record_kind=1),0) from audit a cross join lateral audit_projection_spans_v1(a.xact_id, a.kind, a.enrollment_id, a.request_id, a.grant_id, a.actor, a.detail, a.facts) p where a.id=$1`,
		identity.AuditID).Scan(&exact); err != nil {
		t.Fatal(err)
	}
	generation := audit.SourceGeneration(identity.SourceGeneration).String()

	for _, test := range []struct {
		name    string
		clock   fillClock
		size    int
		overrun bool
	}{
		{
			// Each fill reads its clock 9 s apart: it stops at its first fragment boundary, 18 s
			// after its BEGIN, and ends past 10 s.
			name:  "every fill past ten seconds is counted and logged, and the completed row's exact size",
			clock: fillClock{step: 9 * time.Second}, size: 4 * fragment, overrun: true,
		},
		{
			name:  "fills within ten seconds write neither line",
			clock: fillClock{step: time.Millisecond}, size: fragment,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := h.in(t)
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			registry := metrics.New()
			ctx := WithAuditSourceTimer(context.Background(), NewAuditSourceTimer(registry.NewCounter(testOverrunsSeries, "test")))
			p, err := NewAuditProjection(h.st, audit.ProjectionVersion1, identity)
			if err != nil {
				t.Fatal(err)
			}
			clock := test.clock
			clock.at = time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
			p.now = clock.now
			got, fills := readFillsOn(t, ctx, p, test.size)
			if !bytes.Equal(got, want) {
				t.Fatalf("the projection is %d bytes, sha256 %x; want %d bytes, sha256 %x", len(got), sha256.Sum256(got), len(want), sha256.Sum256(want))
			}
			if fills != 3 {
				t.Fatalf("the row took %d fills; want 3", fills)
			}
			lines, rows := overrunLines(t, records, sourceOverranLine), overrunLines(t, records, rowOverranLine)
			if !test.overrun {
				if len(lines) != 0 || len(rows) != 0 || overrunCount(t, registry) != 0 {
					t.Fatalf("fills within ten seconds logged %d overrun lines and %d row lines and counted %d; want none", len(lines), len(rows), overrunCount(t, registry))
				}
				return
			}
			if len(lines) != fills || overrunCount(t, registry) != int64(fills) {
				t.Fatalf("%d fills past ten seconds logged %d lines and counted %d; want one line and one count each", fills, len(lines), overrunCount(t, registry))
			}
			fillKeys := sortedKeys("kind", "generation", "audit_id", "spans", "source_bytes", "source_bytes_complete", "duration_seconds")
			// The counted bytes never fall, and a later fill may add none: the first fill can read
			// ahead through the rest of a scalar.
			previous := int64(1)
			var longest float64
			for i, line := range lines {
				if !slices.Equal(lineKeys(line), fillKeys) {
					t.Fatalf("fill %d's line holds %v; want %v", i+1, lineKeys(line), fillKeys)
				}
				counted, duration := line["source_bytes"].Int64(), line["duration_seconds"].Float64()
				if line["kind"].String() != sourceFill || line["generation"].String() != generation || line["audit_id"].Int64() != identity.AuditID ||
					line["spans"].Int64() != spans || line["source_bytes_complete"].Bool() || duration <= auditSourcePremise.Seconds() ||
					counted < previous || counted > exact {
					t.Fatalf("fill %d's line reads %v; want kind fill, the row's generation and audit id, its header's %d spans, at least %d and at most %d source bytes, incomplete, and over 10 s",
						i+1, line, spans, previous, exact)
				}
				previous, longest = counted, max(longest, duration)
			}
			if len(rows) != 1 {
				t.Fatalf("the completed row logged %d row lines; want one", len(rows))
			}
			row := rows[0]
			if want := sortedKeys("generation", "audit_id", "overruns", "longest_seconds", "spans", "source_bytes_complete", "source_bytes"); !slices.Equal(lineKeys(row), want) {
				t.Fatalf("the row's line holds %v; want %v", lineKeys(row), want)
			}
			if row["generation"].String() != generation || row["audit_id"].Int64() != identity.AuditID || row["overruns"].Int64() != int64(fills) ||
				row["longest_seconds"].Float64() != longest || row["spans"].Int64() != spans || !row["source_bytes_complete"].Bool() {
				t.Fatalf("the row's line reads %v; want its %d overruns, the longest %v s, its %d spans and a complete count", row, fills, longest, spans)
			}
			if counted := row["source_bytes"].Int64(); counted != exact {
				t.Fatalf("the row's line counts %d decoded source bytes; the SQL count over the row is %d", counted, exact)
			}
		})
	}
}

// TestAuditSourceTimerTimesRunsAndDiscoveries runs a discovery and a run over three rows, and a
// discovery of a generation with no row, on a context that carries a timer whose clock moves
// 11 s at each reading: each transaction runs past ten seconds, counts once and logs one line of
// its kind, its generation and the audit ids it held, the discovery's first and last candidates,
// the run's first row and the last row its cursor reached, and the empty discovery's none.
func TestAuditSourceTimerTimesRunsAndDiscoveries(t *testing.T) {
	h := newProjectionHarness(t)
	ctx := context.Background()
	var identities []audit.ProjectionIdentity
	for i := range 3 {
		identities = append(identities, h.insert(sourceRow{kind: "legacy.kind", actor: "broker:test", detail: `{"n":` + strconv.Itoa(i) + `}`}))
	}
	generation := audit.SourceGeneration(identities[0].SourceGeneration)
	work, err := h.st.WorkPool(ctx)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the three rows below the snapshot's xmin", func() (AuditExportDiscovery, bool) {
		found, err := DiscoverAuditExport(ctx, work, generation, 10, nil)
		return found, err == nil && len(found.Candidates) == 3
	})

	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	registry := metrics.New()
	timer := NewAuditSourceTimer(registry.NewCounter(testOverrunsSeries, "test"))
	at := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	timer.now = func() time.Time {
		at = at.Add(11 * time.Second)
		return at
	}
	timed := WithAuditSourceTimer(ctx, timer)

	found, err := DiscoverAuditExport(timed, work, generation, 10, nil)
	if err != nil || len(found.Candidates) != 3 {
		t.Fatalf("the timed discovery: %d candidates, %v; want the three rows", len(found.Candidates), err)
	}
	run, err := NewAuditProjectionRun(h.st, audit.ProjectionVersion1, identities)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64<<10)
	for _, identity := range identities {
		row, err := run.Row(identity)
		if err != nil {
			t.Fatal(err)
		}
		for done := false; !done; {
			if _, done, err = row.Window(timed, buf); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := run.Close(timed); err != nil {
		t.Fatal(err)
	}
	fresh := uuid.New()
	if _, err := RotateAuditGeneration(ctx, h.admin, fresh); err != nil {
		t.Fatal(err)
	}
	empty, err := DiscoverAuditExport(timed, work, audit.SourceGeneration(fresh), 10, nil)
	if err != nil || len(empty.Candidates) != 0 {
		t.Fatalf("the fresh generation's discovery: %d candidates, %v; want none", len(empty.Candidates), err)
	}

	lines := overrunLines(t, records, sourceOverranLine)
	held := func(first, last int64) map[string]int64 {
		return map[string]int64{"first_audit_id": first, "last_audit_id": last}
	}
	wants := []struct {
		kind       string
		generation audit.SourceGeneration
		held       map[string]int64
	}{
		{sourceDiscovery, generation, held(found.Candidates[0].Cursor.AuditID, found.Candidates[2].Cursor.AuditID)},
		{sourceRun, generation, held(identities[0].AuditID, identities[2].AuditID)},
		{sourceDiscovery, audit.SourceGeneration(fresh), nil},
	}
	if len(lines) != len(wants) || overrunCount(t, registry) != int64(len(wants)) {
		t.Fatalf("%d lines and a count of %d; want %d of each", len(lines), overrunCount(t, registry), len(wants))
	}
	for i, want := range wants {
		line := lines[i]
		keys := []string{"kind", "generation", "duration_seconds"}
		for key := range want.held {
			keys = append(keys, key)
		}
		if !slices.Equal(lineKeys(line), sortedKeys(keys...)) {
			t.Fatalf("line %d holds %v; want %v", i+1, lineKeys(line), sortedKeys(keys...))
		}
		if line["kind"].String() != want.kind || line["generation"].String() != want.generation.String() || line["duration_seconds"].Float64() != 11 {
			t.Fatalf("line %d reads %v; want kind %s, generation %s and 11 s", i+1, line, want.kind, want.generation)
		}
		for key, id := range want.held {
			if line[key].Int64() != id {
				t.Fatalf("line %d's %s is %v; want %d", i+1, key, line[key], id)
			}
		}
	}
}
