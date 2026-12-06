package api

import (
	"bytes"
	"cmp"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/evals"
	"github.com/sjawhar/envoy/internal/dispatch/evals/charts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestTheM4ReadKeepsWhatTheStatementBeforeItKeptOfTheK28Seed (dispatch://INFRA-2918, k28): the
// M4 statement bucketedReadingsIn sends answers, row by row and byte for byte, what the statement
// before it (m4StatementBefore) answers, over the admission eval as k28 seeds it
// (e2e/evals-admission.bus.e2e.ts, k28Seed): one reading of each series and col before both
// ranges, then the median day's value entries over 168 days, then the worst day's, each of the
// eight series read over 84 days with the compare range before them and over 28 days alone.
func TestTheM4ReadKeepsWhatTheStatementBeforeItKeptOfTheK28Seed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const id = "ADMITS/admission"
	end := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	views := []struct {
		name    string
		ranges  []evals.Range
		buckets int
	}{
		{"84 days with a compare range", []evals.Range{{From: end.Add(-84 * day), To: end}, {From: end.Add(-168 * day), To: end.Add(-84 * day)}}, 480},
		{"28 days", []evals.Range{{From: end.Add(-28 * day), To: end}}, 160},
	}
	series := []string{"admission-cap", "admission-idle", "admission-queue", "admission-headroom", "admission-kills",
		"admission-approvals", "admission-holds", "admission-switch"}
	seed := newK28Seed(end)
	for _, stage := range []struct {
		name     string
		readings func() []k28Reading
	}{
		{"one reading", seed.oneReading},
		{"the median rate", seed.median},
		{"the worst rate", seed.raise},
	} {
		insertK28Readings(t, database, id, stage.readings())
		for _, view := range views {
			for _, name := range series {
				kept := sameM4Answer(t, database, fmt.Sprintf("%s, %s, %s", stage.name, view.name, name),
					id, []string{name}, nil, nil, view.ranges, evalItemsRequest{buckets: view.buckets, group: charts.GroupCol})
				// admission-cap holds its one reading before both ranges at every stage.
				if stage.name != "one reading" && name != "admission-cap" && kept == 0 {
					t.Errorf("%s, %s, %s: neither statement keeps a reading, so the row compares nothing", stage.name, view.name, name)
				}
			}
		}
	}
}

// TestTheM4ReadKeepsWhatTheStatementBeforeItKeptOfRandomReadings: the same comparison as the k28
// seed's over a seeded random set of evals, each with one to three series of one to three cols:
// readings tied in time and in value, readings with no value, NaN, infinities, -0 beside 0, a
// band's ci_low and ci_high null on some readings, row keys, row groups, repositories and
// superseded readings, and for each col a reading before each range, one at its start, one with no
// value inside it and one at its end, which no range holds. Each eval is read over a window of a
// random length, half of them with the compare range before it, at a random number of buckets, by
// each grouping, with and without a band series, and some by a row kind, a row or a repository.
func TestTheM4ReadKeepsWhatTheStatementBeforeItKeptOfRandomReadings(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	random := rand.New(rand.NewPCG(2918, 28))
	base := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	values := []float64{0, math.Copysign(0, -1), 1, 1, 2, 2.5, -3, 7, math.NaN(), math.Inf(1), math.Inf(-1)}
	groups := []string{charts.GroupCol, charts.GroupRow, charts.GroupRowGroup}
	var rows []k28Reading
	type read struct {
		evalID        string
		series, bands []string
		repos         []string
		ranges        []evals.Range
		request       evalItemsRequest
	}
	var reads []read
	for c := range 30 {
		evalID := fmt.Sprintf("EVL/m4-random-%d", c)
		length := time.Duration(10+random.IntN(3*24*60)) * time.Minute
		window := evals.Range{From: base.Add(time.Duration(random.IntN(30*24*60)) * time.Minute)}
		window.To = window.From.Add(length)
		ranges := []evals.Range{window}
		if random.IntN(2) == 0 {
			ranges = append(ranges, evals.Range{From: window.From.Add(-length), To: window.From})
		}
		var series []string
		for s := range 1 + random.IntN(3) {
			name := "s" + strconv.Itoa(s)
			series = append(series, name)
			for col := range 1 + random.IntN(3) {
				colName := []string{"", "a", "b"}[col]
				for _, rng := range ranges {
					span := rng.To.Sub(rng.From)
					// A few instants a col shares, so readings tie in time.
					instants := make([]time.Time, 1+random.IntN(40))
					for i := range instants {
						instants[i] = rng.From.Add(time.Duration(random.Int64N(int64(span))) / time.Second * time.Second)
					}
					reading := func(at time.Time, noValue bool) {
						row := k28Reading{series: name, col: colName, rowKind: "sample", rowKey: "r" + strconv.Itoa(random.IntN(3)), at: at}
						if !noValue && random.IntN(8) != 0 {
							value := values[random.IntN(len(values))]
							row.value = &value
							if random.IntN(5) != 0 {
								low := value - float64(random.IntN(3))
								row.ciLow = &low
							}
							if random.IntN(5) != 0 {
								high := value + float64(random.IntN(3))
								row.ciHigh = &high
							}
						} else {
							row.reason = "no reading"
						}
						switch random.IntN(4) {
						case 0:
							row.attributes = `{"row_group": "red", "repo": "acme/a"}`
						case 1:
							row.attributes = `{"row_group": "blue", "repo": "acme/b"}`
						case 2:
							row.attributes = `{"repo": "acme/a"}`
						}
						row.superseded = random.IntN(25) == 0
						rows = append(rows, row)
					}
					reading(rng.From.Add(-time.Second), false)
					reading(rng.From, false)
					reading(rng.From.Add(span/2), true)
					reading(rng.To, false)
					for range random.IntN(200) {
						if random.IntN(3) == 0 {
							reading(instants[random.IntN(len(instants))], false)
						} else {
							reading(rng.From.Add(time.Duration(random.Int64N(int64(span)))), false)
						}
					}
				}
			}
		}
		for _, group := range groups {
			for _, banded := range []bool{false, true} {
				r := read{evalID: evalID, series: series, ranges: ranges,
					request: evalItemsRequest{buckets: 160 + random.IntN(200), group: group}}
				if banded {
					r.bands = []string{series[random.IntN(len(series))]}
				}
				switch random.IntN(6) {
				case 0:
					r.request.rowKind = "sample"
				case 1:
					r.request.row = "r1"
				case 2:
					r.repos = []string{"acme/a"}
				}
				reads = append(reads, r)
			}
		}
		insertK28Readings(t, database, evalID, rows)
		rows = rows[:0]
	}
	kept := 0
	for i, r := range reads {
		kept += sameM4Answer(t, database, fmt.Sprintf("read %d (%s, %d ranges, buckets %d, group %s, bands %v, row kind %q, row %q, repos %v)",
			i, r.evalID, len(r.ranges), r.request.buckets, r.request.group, r.bands, r.request.rowKind, r.request.row, r.repos),
			r.evalID, r.series, r.bands, r.repos, r.ranges, r.request)
	}
	t.Logf("%d reads, %d readings kept, each the same row by row", len(reads), kept)
}

// sameM4Answer runs the M4 statement bucketedReadingsIn sends and the statement before it
// (m4StatementBefore) with the same reads' arguments, in one transaction, and fails t, naming the
// read, unless both answer the same rows in the same order, each value the same bytes as Postgres
// sent it. It answers the number of rows.
func sameM4Answer(t *testing.T, database *store.Store, name, evalID string, series, bands, repos []string, ranges []evals.Range, request evalItemsRequest) int {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	q := &explaintest.RecordedTx{Tx: tx}
	if _, err := bucketedReadingsIn(ctx, q, evalID, series, bands, repos, ranges, request); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if len(q.Sent) != 1 {
		t.Fatalf("%s: bucketedReadingsIn sent %d statements, want one", name, len(q.Sent))
	}
	beforeSQL, beforeArgs := m4StatementBefore(evalID, series, bands, repos, ranges, request)
	got, want := rawRows(t, tx, q.Sent[0].SQL, q.Sent[0].Args), rawRows(t, tx, beforeSQL, beforeArgs)
	if len(got) != len(want) {
		t.Errorf("%s: %d rows, the statement before %d", name, len(got), len(want))
	}
	for i := range min(len(got), len(want)) {
		if !sameRawRow(got[i].values, want[i].values) {
			t.Errorf("%s: row %d is %s, the statement before's %s", name, i, got[i].text, want[i].text)
			break
		}
	}
	return len(got)
}

// rawRow is one row of an answer: each value's bytes as Postgres sent them, and the row in words.
type rawRow struct {
	values [][]byte
	text   string
}

func rawRows(t *testing.T, tx pgx.Tx, sql string, args []any) []rawRow {
	t.Helper()
	rows, err := tx.Query(t.Context(), sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var answer []rawRow
	for rows.Next() {
		var row rawRow
		for _, value := range rows.RawValues() {
			if value == nil {
				row.values = append(row.values, nil)
			} else {
				row.values = append(row.values, bytes.Clone(value))
			}
		}
		decoded, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		row.text = fmt.Sprint(decoded)
		answer = append(answer, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return answer
}

// sameRawRow is whether two rows hold the same values, a null only where the other holds one.
func sameRawRow(a, b [][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if (a[i] == nil) != (b[i] == nil) || !bytes.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}

// m4StatementBefore is the M4 statement as bucketedReadingsIn sent it before the statement was
// cut for k28's margin (dispatch://INFRA-2918, at 50d37ba4), kept here alone so that the
// statement it sends now is held to the same answers: the bucket is width_bucket's numeric form,
// the scan has no order, and both windows run over every reading.
func m4StatementBefore(evalID string, series, bands []string, repos []string, ranges []evals.Range, request evalItemsRequest) (string, []any) {
	starts, ends := make([]time.Time, len(ranges)), make([]time.Time, len(ranges))
	for i, rng := range ranges {
		starts[i], ends[i] = rng.From.UTC(), rng.To.UTC()
	}
	args := []any{evalID, series, starts, ends, request.buckets}
	filter := ""
	for _, named := range []struct{ column, value string }{{"row_kind", request.rowKind}, {"row_key", request.row}} {
		if named.value != "" {
			args = append(args, named.value)
			filter += ` and r.` + named.column + ` = $` + strconv.Itoa(len(args))
		}
	}
	if len(repos) != 0 {
		args = append(args, repos)
		filter += ` and r.attributes ->> 'repo' = any($` + strconv.Itoa(len(args)) + `)`
	}
	columns, partition := "r.id, r.measured_at, r.value", "nth, line, bucket"
	switch request.group {
	case charts.GroupRow:
		columns, partition = columns+", r.row_key as group_key", partition+", group_key"
	case charts.GroupRowGroup:
		columns, partition = columns+", r.attributes ->> 'row_group' as group_key", partition+", group_key"
	}
	var bandEdges, bandRoles string
	if len(bands) != 0 {
		args = append(args, bands)
		bandSeries := "$" + strconv.Itoa(len(args)) + "::text[]"
		columns += ", r.series, r.ci_low, r.ci_high"
		bandEdges = `,
				min(ci_low) over span as lowest_low,
				max(ci_high) over span as highest_high,
				min(ci_low) over earlier as lowest_low_before,
				max(ci_high) over earlier as highest_high_before`
		bandRoles = `,
				case when series = any(` + bandSeries + `) and ci_low = lowest_low and lowest_low_before is distinct from lowest_low then 'min_low' end,
				case when series = any(` + bandSeries + `) and ci_high = highest_high and highest_high_before is distinct from highest_high then 'max_high' end`
	}
	query := `
		with recursive ` + readingCols + `,
		bucketed as (
			select r.*, c.line, b.nth,
				width_bucket(extract(epoch from r.measured_at - b.start_at), 0,
					extract(epoch from b.end_at - b.start_at), $5::int) as bucket
			from (select series, col, dense_rank() over (order by series, col) as line from cols where col is not null) c
			cross join unnest($3::timestamptz[], $4::timestamptz[]) with ordinality as b(start_at, end_at, nth)
			cross join lateral (
				select ` + columns + ` from eval_readings r
				where r.eval_id = $1 and r.series = c.series and r.col = c.col and r.superseded_at is null
				  and r.measured_at >= b.start_at and r.measured_at < b.end_at` + filter + `
				offset 0
			) r
		), ranked as (
			select r.*,
				count(*) over span as span_size,
				min(value) over span as lowest,
				max(value) over span as highest,
				row_number() over earlier as place,
				count(*) filter (where value is null) over earlier as gaps_before,
				min(value) over earlier as lowest_before,
				max(value) over earlier as highest_before` + bandEdges + `
			from bucketed r
			window span as (partition by ` + partition + ` order by measured_at, id rows between unbounded preceding and unbounded following),
				earlier as (partition by ` + partition + ` order by measured_at, id rows between unbounded preceding and 1 preceding)
		), marked as (
			select id as kept_id, nth, array_remove(array[
				case when place = 1 then 'first' end,
				case when place = span_size then 'last' end,
				case when value = lowest and lowest_before is distinct from lowest then 'min' end,
				case when value = highest and highest_before is distinct from highest then 'max' end,
				case when value is null and gaps_before = 0 then 'no_value' end` + bandRoles + `
			], null) as kept
			from ranked
		)
		select ` + evals.ReadingColumns + `, nth, kept from marked
		cross join lateral (select * from eval_readings r where r.id = kept_id offset 0) r
		where cardinality(kept) > 0
		order by nth, measured_at desc, id`
	return query, args
}

// k28Reading is one reading a seed gives an eval.
type k28Reading struct {
	series, col, rowKind, rowKey string
	at                           time.Time
	value, ciLow, ciHigh         *float64
	reason                       string
	attributes                   string
	superseded                   bool
}

// insertK28Readings writes readings as evalID's in one statement, each with no value carrying
// its reason.
func insertK28Readings(t *testing.T, database *store.Store, evalID string, readings []k28Reading) {
	t.Helper()
	n := len(readings)
	series, cols, kinds, keys, reasons, attributes := make([]string, n), make([]string, n), make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	values, lows, highs := make([]*float64, n), make([]*float64, n), make([]*float64, n)
	at, superseded := make([]time.Time, n), make([]bool, n)
	for i, r := range readings {
		series[i], cols[i], kinds[i], keys[i], reasons[i] = r.series, r.col, r.rowKind, r.rowKey, r.reason
		values[i], lows[i], highs[i], at[i], superseded[i] = r.value, r.ciLow, r.ciHigh, r.at, r.superseded
		attributes[i] = r.attributes
		if attributes[i] == "" {
			attributes[i] = "{}"
		}
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into eval_readings (eval_id, series, col, row_kind, row_key, value, value_absent_reason, ci_low, ci_high,
		                           attributes, measured_at, recorded_by, superseded_at)
		select $1, u.series, u.col, u.kind, u.key, u.value, u.reason, u.low, u.high, u.attributes::jsonb, u.at,
			'{"kind":"system","id":"legion-intake"}', case when u.superseded then u.at end
		from unnest($2::text[], $3::text[], $4::text[], $5::text[], $6::float8[], $7::text[], $8::float8[], $9::float8[],
			$10::text[], $11::timestamptz[], $12::bool[])
			as u(series, col, kind, key, value, reason, low, high, attributes, at, superseded)`,
		evalID, series, cols, kinds, keys, values, reasons, lows, highs, attributes, at, superseded); err != nil {
		t.Fatal(err)
	}
}

// k28Signal is one value series of the admission eval as e2e/evals-admission.bus.e2e.ts's
// VALUE_SIGNALS seeds it: its series, the col of its hold in admission-holds, its share of the
// value entries (median) and how its values and limits move.
type k28Signal struct {
	series, hold string
	median       float64
	value, limit func(*rand.Rand) float64
}

func hundredths(value float64) float64 { return math.Round(value*100) / 100 }

var k28Signals = []k28Signal{
	{"admission-idle", "idle", 36.5,
		func(r *rand.Rand) float64 { return hundredths(r.Float64()) },
		func(r *rand.Rand) float64 { return hundredths(0.3 + 0.5*r.Float64()) }},
	{"admission-queue", "queue", 87.5,
		func(r *rand.Rand) float64 { return hundredths(12 * r.Float64()) },
		func(r *rand.Rand) float64 { return hundredths(2 + 6*r.Float64()) }},
	{"admission-headroom", "provider.headroom", 98,
		func(r *rand.Rand) float64 { return hundredths(1.5 * r.Float64()) },
		func(r *rand.Rand) float64 { return hundredths(0.6 + 0.35*r.Float64()) }},
	{"admission-kills", "kills", 11.5,
		func(r *rand.Rand) float64 { return math.Floor(13 * r.Float64()) },
		func(r *rand.Rand) float64 { return 2 + math.Floor(6*r.Float64()) }},
	{"admission-approvals", "approvals", 27.5,
		func(r *rand.Rand) float64 { return math.Floor(31 * r.Float64()) },
		func(r *rand.Rand) float64 { return 5 + math.Floor(20*r.Float64()) }},
}

// k28ValueCounts is total value entries shared among the value series by their medians, the
// largest remainders taking the units left (the e2e's valueCounts).
func k28ValueCounts(total int) []int {
	sum := 0.0
	for _, signal := range k28Signals {
		sum += signal.median
	}
	counts, rests, left := make([]int, len(k28Signals)), make([]float64, len(k28Signals)), total
	for i, signal := range k28Signals {
		share := float64(total) * signal.median / sum
		counts[i], rests[i] = int(math.Floor(share)), share-math.Floor(share)
		left -= counts[i]
	}
	order := make([]int, len(k28Signals))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(rests[b], rests[a]) })
	for at := 0; left > 0; left, at = left-1, at+1 {
		counts[order[at%len(order)]]++
	}
	return counts
}

// The days k28 seeds, the window of 84 days and its compare range, and its median and worst
// days' value entries.
const (
	k28SeededDays = 168
	k28MedianDay  = 321
	k28WorstDay   = 381
)

// k28Seed is e2e/evals-admission.bus.e2e.ts's SignalSeed: the readings the daemon's record of k28
// gives the admission eval, a stage at a time, each value at a whole second and a half that no
// other value of its series holds.
type k28Seed struct {
	end    time.Time
	random *rand.Rand
	taken  map[string]map[int64]bool
	next   int
}

func newK28Seed(end time.Time) *k28Seed {
	return &k28Seed{end: end, random: rand.New(rand.NewPCG(28, 28)), taken: map[string]map[int64]bool{}}
}

func (s *k28Seed) reading(series, col string, at time.Time, value *float64, reason string) k28Reading {
	s.next++
	return k28Reading{series: series, col: col, rowKind: "signal_change", rowKey: "k28:" + strconv.Itoa(s.next), at: at, value: value, reason: reason}
}

func (s *k28Seed) freeMoment(series string) time.Time {
	first := s.end.Add(-k28SeededDays * 24 * time.Hour)
	taken := s.taken[series]
	if taken == nil {
		taken = map[int64]bool{}
		s.taken[series] = taken
	}
	for {
		second := s.random.Int64N(k28SeededDays * 24 * 3600)
		if !taken[second] {
			taken[second] = true
			return first.Add(time.Duration(second)*time.Second + 500*time.Millisecond)
		}
	}
}

func (s *k28Seed) value(signal k28Signal) k28Reading {
	value := signal.value(s.random)
	return s.reading(signal.series, "value", s.freeMoment(signal.series), &value, "")
}

// oneReading is one reading of each series and col, two days before both ranges.
func (s *k28Seed) oneReading() []k28Reading {
	at := s.end.Add(-(k28SeededDays + 2) * 24 * time.Hour)
	minute := func(i int) time.Time { return at.Add(time.Duration(i)*time.Minute + 500*time.Millisecond) }
	four, zero, one := 4.0, 0.0, 1.0
	readings := []k28Reading{s.reading("admission-cap", "", minute(0), &four, "")}
	readings[0].rowKind = "cap_change"
	for i, signal := range k28Signals {
		value, limit := signal.value(s.random), signal.limit(s.random)
		readings = append(readings,
			s.reading(signal.series, "value", minute(3*i+1), &value, ""),
			s.reading(signal.series, "limit", minute(3*i+2), &limit, ""),
			s.reading("admission-holds", signal.hold, minute(3*i+3), &zero, ""))
	}
	return append(readings, s.reading("admission-switch", "", minute(20), &one, ""))
}

// median is the median day's value entries over the seeded days, each signal's limit set and
// cleared, its hold taken and released, the switch turned off and on, and one value of the queue
// in the window with no value.
func (s *k28Seed) median() []k28Reading {
	first := s.end.Add(-k28SeededDays * 24 * time.Hour)
	day := 24 * time.Hour
	var readings []k28Reading
	for i, signal := range k28Signals {
		for range k28ValueCounts(k28MedianDay * k28SeededDays)[i] {
			readings = append(readings, s.value(signal))
		}
		for change := range 12 {
			at := first.Add(time.Duration((float64(change)+0.5)*14*float64(day)) + time.Duration(i)*time.Minute + 500*time.Millisecond)
			if change%2 == 1 {
				readings = append(readings, s.reading(signal.series, "limit", at, nil, "limit cleared"))
			} else {
				limit := signal.limit(s.random)
				readings = append(readings, s.reading(signal.series, "limit", at, &limit, ""))
			}
		}
		for change := range 24 {
			held := float64(1 - change%2)
			at := first.Add(time.Duration((float64(change)+0.25)*7*float64(day)) + time.Duration(i)*time.Minute + 500*time.Millisecond)
			readings = append(readings, s.reading("admission-holds", signal.hold, at, &held, ""))
		}
	}
	for change := range 6 {
		on := float64(change % 2)
		at := first.Add(time.Duration((float64(change)+0.6)*28*float64(day)) + 500*time.Millisecond)
		readings = append(readings, s.reading("admission-switch", "", at, &on, ""))
	}
	at := s.end.Add(-41*day - 3037*time.Second + 250*time.Millisecond)
	return append(readings, s.reading("admission-queue", "value", at, nil, "the daemon has not begun keeping the merge queue's events"))
}

// raise is the value entries that raise the median day's to the worst day's.
func (s *k28Seed) raise() []k28Reading {
	median, worst := k28ValueCounts(k28MedianDay*k28SeededDays), k28ValueCounts(k28WorstDay*k28SeededDays)
	var readings []k28Reading
	for i, signal := range k28Signals {
		for range worst[i] - median[i] {
			readings = append(readings, s.value(signal))
		}
	}
	return readings
}
