package api

import (
	"cmp"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/evals"
	"github.com/sjawhar/envoy/internal/dispatch/evals/charts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheM4ReadAnswersTheRolesWorkedOutReadingByReading (dispatch://INFRA-2918, D21): the M4
// statement (bucketedReadingsIn) answers, row by row and in its order, what m4Oracle works out in
// Go from the stored readings: the same readings with every column, the same range and the same
// roles in the same order. The seed holds, in each range and outside both, two series of two cols
// with readings tied in time and in value, readings with no value, NaN, -Infinity, -0 beside 0, a
// band's ci_low and ci_high null on some readings, three row keys, two row groups and readings with
// none, and superseded readings; each grouping (col, row, row_group) is read with no band series
// and with one, and each role is kept at least once.
func TestTheM4ReadAnswersTheRolesWorkedOutReadingByReading(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const id = "EVL/m4"
	base := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	ranges := []evals.Range{
		{From: base, To: base.Add(160 * time.Minute)},
		{From: base.Add(-24 * time.Hour), To: base.Add(-24*time.Hour + 160*time.Minute)},
	}
	// Three readings share each measured_at, 20 seconds apart, from a minute before each range to a
	// minute past its end: nine readings a one-minute bucket at buckets=160.
	if _, err := database.Pool.Exec(ctx, `
		insert into eval_readings (eval_id, series, row_key, row_kind, col, value, value_absent_reason, ci_low, ci_high,
		                           attributes, links, measured_at, recorded_by, superseded_at)
		select $1, s.series, 'r' || n % 3, 'sample', c.col, v.value, case when v.value is null then 'no reading' else '' end,
			case when n % 5 <> 0 then v.value - n % 3 end, case when n % 4 <> 1 then v.value + n % 4 end,
			case when n % 4 = 0 then '{}'::jsonb else jsonb_build_object('row_group', case when n % 2 = 0 then 'red' else 'blue' end) end,
			jsonb_build_array(jsonb_build_object('rel', 'via', 'href', 'https://example.com/readings/' || n, 'label', 'reading ' || n,
				'recorded_at', start.at)),
			start.at + (n / 3) * interval '20 seconds' - interval '1 minute', '{"kind":"user","id":"alice"}',
			case when n % 31 = 0 then start.at end
		from unnest($2::timestamptz[]) as start(at),
		     (values ('value'), ('band')) as s(series),
		     (values ('a'), ('b')) as c(col),
		     generate_series(0, 1460) as n,
		     lateral (select case
				when n % 7 = 0 then null
				when n % 23 = 0 then 'NaN'::float8
				when n % 29 = 0 then '-Infinity'::float8
				when n % 13 = 0 then '-0'::float8
				else ((n * 37 + ascii(c.col) + ascii(s.series)) % 5)::float8 end) as v(value)`,
		id, []time.Time{ranges[0].From, ranges[1].From}); err != nil {
		t.Fatal(err)
	}
	series := []string{"value", "band"}
	rows, err := database.Pool.Query(ctx, `select `+evals.ReadingColumns+` from eval_readings
		where eval_id = $1 and series = any($2) and superseded_at is null`, id, series)
	if err != nil {
		t.Fatal(err)
	}
	standing, err := pgx.CollectRows(rows, pgx.RowToStructByPos[evals.Reading])
	if err != nil {
		t.Fatal(err)
	}
	for i := range standing {
		standing[i].MeasuredAt, standing[i].RecordedAt = standing[i].MeasuredAt.UTC(), standing[i].RecordedAt.UTC()
		for j := range standing[i].Links {
			standing[i].Links[j].RecordedAt = standing[i].Links[j].RecordedAt.UTC()
		}
	}
	for _, group := range []string{charts.GroupCol, charts.GroupRow, charts.GroupRowGroup} {
		for _, bands := range [][]string{nil, {"band"}} {
			t.Run(fmt.Sprintf("group %s, bands %v", group, bands), func(t *testing.T) {
				request := evalItemsRequest{buckets: 160, group: group}
				want := m4Oracle(standing, bands, ranges, request)
				got, err := bucketedReadingsIn(ctx, database.Pool, id, series, bands, nil, ranges, request)
				if err != nil {
					t.Fatal(err)
				}
				roles := map[string]int{}
				for i := range ranges {
					if len(got[i]) != len(want[i]) {
						t.Errorf("range %d: %d readings kept, want %d", i, len(got[i]), len(want[i]))
					}
					for j := range min(len(got[i]), len(want[i])) {
						if !sameBucketedReading(got[i][j], want[i][j]) {
							t.Errorf("range %d, row %d: %s, want %s", i, j, describeBucketed(got[i][j]), describeBucketed(want[i][j]))
						}
					}
					for _, reading := range got[i] {
						for _, role := range reading.Kept {
							roles[role]++
						}
						switch value := reading.Value; {
						case value != nil && math.IsNaN(*value) && slices.Contains(reading.Kept, "max"):
							roles["max NaN"]++
						case value != nil && math.IsInf(*value, -1) && slices.Contains(reading.Kept, "min"):
							roles["min -Infinity"]++
						}
					}
				}
				wantRoles := []string{"first", "last", "min", "max", "no_value", "max NaN", "min -Infinity"}
				if bands != nil {
					wantRoles = append(wantRoles, "min_low", "max_high")
				}
				for _, role := range wantRoles {
					if roles[role] == 0 {
						t.Errorf("no kept reading is %s, so the seed does not exercise it: %v", role, roles)
					}
				}
				t.Logf("%d and %d readings kept, each as worked out reading by reading: %v", len(got[0]), len(got[1]), roles)
			})
		}
	}
}

// m4Oracle is what M4 keeps of standing, the standing readings of the read's series, for each of
// ranges at request's buckets and group (D21), worked out reading by reading. A range's readings
// are those measured in [From, To), split by series, col, bucket (Postgres's width_bucket over the
// range: the offset times buckets over the range's length, floored, plus one, in the microseconds
// Postgres stores) and the request's row key or row group. Of each part, in measured_at then id
// order, it keeps the first and the last; the smallest and the largest value (float8Compare), ties
// to the earliest; the first with no value; and, for a band series, the smallest ci_low and the
// largest ci_high the same way. Each range's kept readings are in the answer's order: measured_at
// descending, then id.
func m4Oracle(standing []evals.Reading, bands []string, ranges []evals.Range, request evalItemsRequest) [][]bucketedReading {
	type part struct {
		series, col string
		bucket      int64
		group       any
	}
	answer := make([][]bucketedReading, len(ranges))
	for i, rng := range ranges {
		length := rng.To.Sub(rng.From).Microseconds()
		parts := map[part][]evals.Reading{}
		for _, reading := range standing {
			if reading.MeasuredAt.Before(rng.From) || !reading.MeasuredAt.Before(rng.To) {
				continue
			}
			key := part{series: reading.Series, col: reading.Col,
				bucket: reading.MeasuredAt.Sub(rng.From).Microseconds()*int64(request.buckets)/length + 1}
			switch request.group {
			case charts.GroupRow:
				key.group = reading.RowKey
			case charts.GroupRowGroup:
				key.group = reading.Attributes["row_group"]
			}
			parts[key] = append(parts[key], reading)
		}
		for key, readings := range parts {
			slices.SortFunc(readings, func(a, b evals.Reading) int {
				return cmp.Or(a.MeasuredAt.Compare(b.MeasuredAt), strings.Compare(a.ID, b.ID))
			})
			roles := make([][]string, len(readings))
			keep := func(at int, role string) {
				if at >= 0 {
					roles[at] = append(roles[at], role)
				}
			}
			keep(0, "first")
			keep(len(readings)-1, "last")
			keep(earliestExtreme(readings, func(r evals.Reading) *float64 { return r.Value }, -1), "min")
			keep(earliestExtreme(readings, func(r evals.Reading) *float64 { return r.Value }, 1), "max")
			keep(slices.IndexFunc(readings, func(r evals.Reading) bool { return r.Value == nil }), "no_value")
			if slices.Contains(bands, key.series) {
				keep(earliestExtreme(readings, func(r evals.Reading) *float64 { return r.CILow }, -1), "min_low")
				keep(earliestExtreme(readings, func(r evals.Reading) *float64 { return r.CIHigh }, 1), "max_high")
			}
			for j, reading := range readings {
				if len(roles[j]) != 0 {
					answer[i] = append(answer[i], bucketedReading{Reading: reading, Nth: int64(i + 1), Kept: roles[j]})
				}
			}
		}
		slices.SortFunc(answer[i], func(a, b bucketedReading) int {
			return cmp.Or(b.MeasuredAt.Compare(a.MeasuredAt), strings.Compare(a.ID, b.ID))
		})
	}
	return answer
}

// earliestExtreme is the position in readings of the first whose field is the smallest (sign -1)
// or the largest (sign 1) of those that hold one, -1 where none does.
func earliestExtreme(readings []evals.Reading, field func(evals.Reading) *float64, sign int) int {
	best := -1
	for i, reading := range readings {
		if value := field(reading); value != nil && (best < 0 || sign*float8Compare(*value, *field(readings[best])) > 0) {
			best = i
		}
	}
	return best
}

// float8Compare orders two float8 values as Postgres does: NaN above every number and equal to
// itself, -0 equal to 0.
func float8Compare(a, b float64) int {
	switch aNaN, bNaN := math.IsNaN(a), math.IsNaN(b); {
	case aNaN && bNaN:
		return 0
	case aNaN:
		return 1
	case bNaN:
		return -1
	}
	return cmp.Compare(a, b)
}

// sameBucketedReading is whether two kept readings are one row of an answer: every column, the
// range and the roles, a NaN equal to a NaN as Postgres compares float8.
func sameBucketedReading(a, b bucketedReading) bool {
	for _, pair := range [][2]**float64{{&a.Value, &b.Value}, {&a.CILow, &b.CILow}, {&a.CIHigh, &b.CIHigh}, {&a.CILevel, &b.CILevel}} {
		if x, y := *pair[0], *pair[1]; x != nil && y != nil && math.IsNaN(*x) && math.IsNaN(*y) {
			*pair[0], *pair[1] = nil, nil
		}
	}
	return reflect.DeepEqual(a, b)
}

// describeBucketed names a kept reading as a failure cites it.
func describeBucketed(reading bucketedReading) string {
	value := "null"
	if reading.Value != nil {
		value = strconv.FormatFloat(*reading.Value, 'g', -1, 64)
	}
	return fmt.Sprintf("%s of %s/%s at %s, value %s, range %d, kept %v",
		reading.ID, reading.Series, reading.Col, reading.MeasuredAt.Format(time.RFC3339), value, reading.Nth, reading.Kept)
}
