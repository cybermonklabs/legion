package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/streamsink"
)

// A loss is never stored. The store computes it at every reading from three durable facts:
//
//   - events.gaps: the ranges the reconciler found the stream no longer held, each with when it
//     first found them (an observation, never changed);
//   - the coverage: the sequences events.bus's projection and events.bus_accounted hold;
//   - events.gaps_accepted: the ranges an operator has permanently waived.
//
// The loss of one stream incarnation and reason is the union of its ranges found at least the
// window ago, minus the coverage, minus the waivers, counted as intervals. A write that lands late
// fills the coverage and leaves the count at the next reading; a restore that removes a copy
// brings it back. Nothing the reading computes is written, so nothing can be stale, superseded or
// half-written.
//
// One reading runs in this order on one replica, and a failover repeats the whole order on the
// next: sync events.gaps and events.gaps_accepted, read both and fix the decision time, then sync
// events.bus and events.bus_accounted, then read their coverage. A write committed before a range
// became old enough therefore precedes the coverage sync its count rests on. A write the coverage
// read does not see (it committed after the sync) can change the next reading's result; a later
// successful reading reflects it if the facts have not changed again.

const (
	// defaultGapWindow is how long after the reconciler first found a range missing its sequences
	// begin to count as lost: long enough that a write of the store's own, whose call failed or
	// whose caller stopped, has reached ClickHouse. Its environment variable is gapWindowEnv.
	defaultGapWindow = time.Hour
	// defaultLossReadTimeout bounds one whole reading: its four syncs and its reads, every
	// coverage chunk, any failover and the counting. A reading that does not finish within it is
	// unknown, never a partial count. Its environment variable is lossReadTimeoutEnv.
	defaultLossReadTimeout = 5 * time.Minute
	// coverageChunk is the most coverage buckets one read asks for.
	coverageChunk = 1024
)

// lossReading is one complete reading: the sequences missing and not waived, by reason, and when
// the reading completed.
type lossReading struct {
	at   time.Time
	lost map[streamsink.LostReason]uint64
}

// lostReasons are the reasons every reading reports, at 0 where nothing is lost under one.
var lostReasons = []streamsink.LostReason{streamsink.LostBelowFirst, streamsink.LostDeleted, streamsink.LostBeforeFirstRead}

// incarnation names one stream incarnation: its name and its creation time in Unix nanoseconds.
type incarnation struct {
	stream  string
	created int64
}

// absencesQuery is every range of events.gaps with the earliest time it was found.
const absencesQuery = `SELECT stream, toUnixTimestamp64Nano(stream_created) AS created_ns, first_seq, last_seq, reason,
    toUnixTimestamp64Milli(min(found_at)) AS found_ms
FROM events.gaps
GROUP BY stream, stream_created, first_seq, last_seq, reason
FORMAT JSONEachRow`

// waiversQuery is every range an operator has accepted as lost.
const waiversQuery = `SELECT DISTINCT stream, toUnixTimestamp64Nano(stream_created) AS created_ns, first_seq, last_seq
FROM events.gaps_accepted
FORMAT JSONEachRow`

// readLoss makes one complete reading within ctx's deadline, on one replica at a time.
func (c *clickhouse) readLoss(ctx context.Context, window time.Duration) (lossReading, error) {
	var reading lossReading
	timeout := defaultLossReadTimeout
	if deadline, ok := ctx.Deadline(); ok {
		timeout = time.Until(deadline)
	}
	err := c.onOneReplica(ctx, timeout, func(ctx context.Context, base string) error {
		var err error
		reading, err = c.readLossOn(ctx, base, window)
		return err
	})
	return reading, err
}

// readLossOn makes one reading on the replica at base, in the order the comment above gives.
func (c *clickhouse) readLossOn(ctx context.Context, base string, window time.Duration) (lossReading, error) {
	if err := c.syncTables(ctx, base, "events.gaps", "events.gaps_accepted"); err != nil {
		return lossReading{}, err
	}
	type absenceRow struct {
		Stream  string `json:"stream"`
		Created int64  `json:"created_ns"`
		First   uint64 `json:"first_seq"`
		Last    uint64 `json:"last_seq"`
		Reason  string `json:"reason"`
		Found   int64  `json:"found_ms"`
	}
	absences, err := readRows[absenceRow](ctx, c, base, absencesQuery, "events.gaps")
	if err != nil {
		return lossReading{}, err
	}
	type waiverRow struct {
		Stream  string `json:"stream"`
		Created int64  `json:"created_ns"`
		First   uint64 `json:"first_seq"`
		Last    uint64 `json:"last_seq"`
	}
	waiverRows, err := readRows[waiverRow](ctx, c, base, waiversQuery, "events.gaps_accepted")
	if err != nil {
		return lossReading{}, err
	}
	// The decision time: a range found at or before cutoff counts. It is fixed before the
	// coverage sync, so the sync starts after every range it judges became old enough.
	cutoff := time.Now().Add(-window).UnixMilli()
	type key struct {
		incarnation
		reason streamsink.LostReason
	}
	eligible := map[key][]streamsink.Range{}
	for _, a := range absences {
		if a.Found > cutoff || a.First > a.Last {
			continue
		}
		k := key{incarnation{a.Stream, a.Created}, streamsink.LostReason(a.Reason)}
		eligible[k] = append(eligible[k], streamsink.Range{First: a.First, Last: a.Last})
	}
	waivers := map[incarnation][]streamsink.Range{}
	for _, w := range waiverRows {
		if w.First <= w.Last {
			i := incarnation{w.Stream, w.Created}
			waivers[i] = append(waivers[i], streamsink.Range{First: w.First, Last: w.Last})
		}
	}
	// Age before union: each reason's ranges are unioned only once each has passed the cutoff.
	spans := map[incarnation][]streamsink.Range{}
	for k, ranges := range eligible {
		eligible[k] = unionRanges(ranges)
		spans[k.incarnation] = append(spans[k.incarnation], eligible[k]...)
	}
	lost := map[streamsink.LostReason]uint64{}
	for _, reason := range lostReasons {
		lost[reason] = 0
	}
	if len(spans) > 0 {
		if err := c.syncTables(ctx, base, "events.bus", "events.bus_accounted"); err != nil {
			return lossReading{}, err
		}
	}
	// Every step of the local work below is linear in what it reads, and the reading checks its
	// context between steps, so a cancelled reading stops within one step's work.
	for _, inc := range slices.SortedFunc(maps.Keys(spans), compareIncarnations) {
		holes, err := c.coverageHolesOn(ctx, base, inc, unionRanges(spans[inc]))
		if err != nil {
			return lossReading{}, err
		}
		waived := unionRanges(waivers[inc])
		for k, ranges := range eligible {
			if k.incarnation != inc {
				continue
			}
			if err := ctx.Err(); err != nil {
				return lossReading{}, err
			}
			lost[k.reason] += rangesLength(subtractRanges(intersectRanges(ranges, holes), waived))
		}
	}
	if err := ctx.Err(); err != nil {
		return lossReading{}, err
	}
	return lossReading{at: time.Now(), lost: lost}, nil
}

// coverageHolesOn reads, on the replica at base, the sequences of inc within ranges (ascending,
// disjoint) that no row of events.bus and no accounted sequence of events.bus_accounted holds. It
// asks only for the buckets the ranges touch, at most coverageChunk of them per read, never for the
// buckets between two ranges far apart.
func (c *clickhouse) coverageHolesOn(ctx context.Context, base string, inc incarnation, ranges []streamsink.Range) ([]streamsink.Range, error) {
	var holes []streamsink.Range
	spec := bucketSpec(ranges)
	for len(spec) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, buckets := 0, 0
		for n < len(spec) && (buckets < coverageChunk || spec[n].bucket == spec[n-1].bucket) {
			if n == 0 || spec[n].bucket != spec[n-1].bucket {
				buckets++
			}
			n++
		}
		chunk := spec[:n]
		spec = spec[n:]
		var tuples, list strings.Builder
		tuples.WriteByte('[')
		list.WriteByte('[')
		for i, s := range chunk {
			if i > 0 {
				tuples.WriteByte(',')
			}
			fmt.Fprintf(&tuples, "(%d,%d,%d)", s.bucket, s.lo, s.hi)
			if i == 0 || s.bucket != chunk[i-1].bucket {
				if list.Len() > 1 {
					list.WriteByte(',')
				}
				list.WriteString(strconv.FormatUint(s.bucket, 10))
			}
		}
		tuples.WriteByte(']')
		list.WriteByte(']')
		got, err := c.holes(ctx, base, lossCoverageQuery, url.Values{
			"param_s":    {inc.stream},
			"param_c":    {strconv.FormatInt(inc.created, 10)},
			"param_spec": {tuples.String()},
			"param_bl":   {list.String()},
		})
		if err != nil {
			return nil, err
		}
		for _, r := range got {
			holes = appendRange(holes, r)
		}
	}
	return holes, nil
}

// bucketPart is the offsets lo through hi of one coverage bucket.
type bucketPart struct{ bucket, lo, hi uint64 }

// bucketSpec splits ranges (ascending, disjoint) into the parts of each bucket they touch.
func bucketSpec(ranges []streamsink.Range) []bucketPart {
	var spec []bucketPart
	for _, r := range ranges {
		for first := r.First; ; {
			bucket := first / bucketSize
			last := min(r.Last, (bucket+1)*bucketSize-1)
			spec = append(spec, bucketPart{bucket, first % bucketSize, last % bucketSize})
			if last == r.Last {
				break
			}
			first = last + 1
		}
	}
	return spec
}

// readRows reads query's JSONEachRow answer on the replica at base, one T a line; what names the
// table for an error.
func readRows[T any](ctx context.Context, c *clickhouse, base, query, what string) ([]T, error) {
	answer, err := c.sendTo(ctx, base, url.Values{"output_format_json_quote_64bit_integers": {"0"}}, []byte(query))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", what, err)
	}
	var rows []T
	for line := range strings.SplitSeq(strings.TrimSpace(string(answer)), "\n") {
		if line == "" {
			continue
		}
		if len(rows)%1024 == 1023 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		var row T
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, fmt.Errorf("read %s: %q: %w", what, line, err)
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// readLossEvery makes a reading every every, each within timeout, and publishes each complete one
// to metrics, until ctx ends. A reading that fails changes nothing that metrics exports: the last
// complete reading stays, with its own time, so its age shows how stale it is.
func readLossEvery(ctx context.Context, c *clickhouse, every, window, timeout time.Duration, metrics *storeMetrics, log *slog.Logger) {
	for ctx.Err() == nil {
		readCtx, cancel := context.WithTimeout(ctx, timeout)
		reading, err := c.readLoss(readCtx, window)
		cancel()
		switch {
		case err == nil:
			metrics.publishLoss(reading)
		case ctx.Err() == nil:
			log.Error("event store: read the loss", "error", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(every):
		}
	}
}

// unionRanges is ranges sorted and merged where they overlap or touch.
func unionRanges(ranges []streamsink.Range) []streamsink.Range {
	sorted := slices.SortedFunc(slices.Values(ranges), func(a, b streamsink.Range) int { return cmp.Compare(a.First, b.First) })
	var out []streamsink.Range
	for _, r := range sorted {
		if n := len(out); n > 0 && r.First <= out[n-1].Last+1 {
			out[n-1].Last = max(out[n-1].Last, r.Last)
			continue
		}
		out = append(out, r)
	}
	return out
}

// intersectRanges is the sequences in both a and b, each ascending and disjoint.
func intersectRanges(a, b []streamsink.Range) []streamsink.Range {
	var out []streamsink.Range
	for i, j := 0, 0; i < len(a) && j < len(b); {
		first, last := max(a[i].First, b[j].First), min(a[i].Last, b[j].Last)
		if first <= last {
			out = append(out, streamsink.Range{First: first, Last: last})
		}
		if a[i].Last < b[j].Last {
			i++
		} else {
			j++
		}
	}
	return out
}

// rangesLength is the number of sequences in ranges, which are disjoint.
func rangesLength(ranges []streamsink.Range) uint64 {
	var n uint64
	for _, r := range ranges {
		n += r.Last - r.First + 1
	}
	return n
}

// appendRange appends r to ranges (ascending, ending before r starts), merging the two where they
// touch.
func appendRange(ranges []streamsink.Range, r streamsink.Range) []streamsink.Range {
	if n := len(ranges); n > 0 && ranges[n-1].Last+1 == r.First {
		ranges[n-1].Last = r.Last
		return ranges
	}
	return append(ranges, r)
}

func compareIncarnations(a, b incarnation) int {
	return cmp.Or(cmp.Compare(a.stream, b.stream), cmp.Compare(a.created, b.created))
}
