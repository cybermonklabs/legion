package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/streamsink"
)

// bucketSize is the number of stream sequences one coverage bitmap holds: bucket b holds the
// sequences b*bucketSize through (b+1)*bucketSize-1, as their offsets in a groupBitmap, whose
// offsets are UInt32.
const bucketSize = 1 << 16

// Per-request bounds. A replica that accepts a connection and never answers holds a request for
// its bound, then the request moves to the next replica; every request starts at the replica that
// answered last.
const (
	// insertTimeout bounds one insert on one replica.
	insertTimeout = 20 * time.Second
	// syncTimeout bounds one SYSTEM SYNC REPLICA, the time the reading replica may take to fetch
	// the parts other replicas wrote (ClickHouse's receive_timeout).
	syncTimeout = 20 * time.Second
	// coverageTimeout bounds Uncovered's whole sequence on one replica: its three syncs and its
	// two reads.
	coverageTimeout = 30 * time.Second
)

// syncedTables are the tables Uncovered reads, each of which the reading replica syncs first.
var syncedTables = []string{"events.bus", "events.bus_accounted", "events.gaps"}

// clickhouse is the store's streamsink.Sink. events.bus holds the captured messages, and its
// projection seq_coverage the sequences they are stored at; events.gaps holds the lost ranges;
// events.bus_accounted every other sequence accounted for, which holds no row. An insert returns
// once the one replica it reached holds it, so the store goes on writing while another replica is
// down, and the replicas copy each part between them afterwards. Uncovered reads one replica after
// that replica has fetched every part the others wrote, so it never answers a hole the store does
// not have.
type clickhouse struct {
	urls           []string
	user, password string
	captured       []string
	client         *http.Client
	// preferred is the index in urls of the replica that answered last.
	preferred atomic.Int32
}

func newClickhouse(urls []string, user, password string, captured []string) *clickhouse {
	return &clickhouse{urls: urls, user: user, password: password, captured: captured, client: &http.Client{}}
}

// Apply inserts b's captured messages into events.bus, whose projection accounts for their
// sequences in the same parts, then its lost ranges into events.gaps, then the rest of what b
// accounts for into events.bus_accounted. An error after an earlier insert leaves rows the
// redelivery stores again under the same message_key, which events.bus keeps as one row.
func (c *clickhouse) Apply(ctx context.Context, b streamsink.Batch) error {
	written := time.Now()
	var rows []byte
	var stored []uint64
	for _, m := range b.Messages {
		if !c.keeps(m.Subject) {
			continue
		}
		stored = append(stored, m.Sequence)
		rows = appendString(rows, b.Stream.Name)
		rows = binary.LittleEndian.AppendUint64(rows, uint64(b.Stream.Created.UnixNano()))
		rows = binary.LittleEndian.AppendUint64(rows, m.Sequence)
		rows = appendString(rows, m.Subject)
		rows = binary.LittleEndian.AppendUint64(rows, uint64(m.Published.UnixNano()))
		rows = binary.LittleEndian.AppendUint64(rows, uint64(written.UnixMilli()))
		rows = appendString(rows, string(m.Data))
	}
	if len(rows) > 0 {
		if err := c.insert(ctx, "INSERT INTO events.bus (stream, stream_created, stream_seq, subject, published_at, written_at, raw) FORMAT RowBinary", rows); err != nil {
			return fmt.Errorf("insert events.bus: %w", err)
		}
	}
	if len(b.Lost) > 0 {
		// An observation, written once and never changed: at written, the stream no longer held
		// these sequences and the store did not hold them. Whether they are a loss is the loss
		// reading's to compute (lossReading), from this row, the coverage and the waivers.
		var gaps []byte
		for _, l := range b.Lost {
			gaps = appendString(gaps, b.Stream.Name)
			gaps = binary.LittleEndian.AppendUint64(gaps, uint64(b.Stream.Created.UnixNano()))
			gaps = binary.LittleEndian.AppendUint64(gaps, l.First)
			gaps = binary.LittleEndian.AppendUint64(gaps, l.Last)
			gaps = appendString(gaps, string(l.Reason))
			gaps = binary.LittleEndian.AppendUint64(gaps, uint64(written.UnixMilli()))
		}
		if err := c.insert(ctx, "INSERT INTO events.gaps (stream, stream_created, first_seq, last_seq, reason, found_at) FORMAT RowBinary", gaps); err != nil {
			return fmt.Errorf("insert events.gaps: %w", err)
		}
	}
	// A lost range is accounted for by its row of events.gaps alone, so a restore that brings back
	// an older events.gaps brings back the hole too, and the reconciler records it again.
	accounted := without(b.Covered, stored)
	if len(accounted) == 0 {
		return nil
	}
	if err := c.insert(ctx, accountedInsert, accountedRows(b.Stream, accounted)); err != nil {
		return fmt.Errorf("insert events.bus_accounted: %w", err)
	}
	return nil
}

// without is ranges, ascending and disjoint, without the ascending sequences seqs.
func without(ranges []streamsink.Range, seqs []uint64) []streamsink.Range {
	var out []streamsink.Range
	for _, r := range ranges {
		next := r.First
		for len(seqs) > 0 && seqs[0] <= r.Last {
			if s := seqs[0]; s >= next {
				if s > next {
					out = append(out, streamsink.Range{First: next, Last: s - 1})
				}
				next = s + 1
			}
			seqs = seqs[1:]
		}
		if next <= r.Last {
			out = append(out, streamsink.Range{First: next, Last: r.Last})
		}
	}
	return out
}

// accountedInsert reads one input row per bucket a range touches: the offsets lo through hi of
// the bucket, or the whole bucket, which it stores as full rather than as 65,536 offsets.
const accountedInsert = `INSERT INTO events.bus_accounted (stream, created, bucket, seqs, full, at)
SELECT stream, fromUnixTimestamp64Nano(created_ns, 'UTC'), bucket, groupBitmapStateIf(toUInt32(offset), whole = 0), max(whole), now64(3)
FROM (SELECT stream, created_ns, bucket, whole, arrayJoin(if(whole = 1, [toUInt64(0)], range(lo, hi + 1))) AS offset
      FROM input('stream String, created_ns Int64, bucket UInt64, lo UInt64, hi UInt64, whole UInt8'))
GROUP BY stream, created_ns, bucket
FORMAT TabSeparated`

// accountedRows is accountedInsert's input for the ranges accounted.
func accountedRows(s streamsink.Stream, accounted []streamsink.Range) []byte {
	var body []byte
	created := strconv.FormatInt(s.Created.UnixNano(), 10)
	for _, r := range accounted {
		for first := r.First; first <= r.Last; {
			bucket := first / bucketSize
			last := min(r.Last, (bucket+1)*bucketSize-1)
			lo, hi := first%bucketSize, last%bucketSize
			whole := "0"
			if lo == 0 && hi == bucketSize-1 {
				whole = "1"
			}
			body = fmt.Appendf(body, "%s\t%s\t%d\t%d\t%d\t%s\n", s.Name, created, bucket, lo, hi, whole)
			if last == r.Last {
				break
			}
			first = last + 1
		}
	}
	return body
}

// holesQuery answers, for each part (bucket, lo, hi) the SELECT spec gives, the offsets lo
// through hi of that bucket the store does not account for, as ranges: the union of events.bus's
// projection seq_coverage, which the read must use (force_optimize_projection_name refuses a read
// of the rows), and events.bus_accounted, read for the buckets the condition inBuckets admits. A
// bucket accounted for in full answers no row, and a bucket with no record answers its whole part
// without building a mask, so the answer's size is that of the holes. It reads one projection and
// one events.bus_accounted row per bucket and part, never a row of events.bus.
func holesQuery(spec, inBuckets string) string {
	return `SELECT bucket, lo,
    if(held = 0, [lo], arrayFilter((x, i) -> i = 1 OR lacking[i - 1] + 1 != x, lacking, arrayEnumerate(lacking))) AS starts,
    if(held = 0, [hi], arrayFilter((x, i) -> i = length(lacking) OR lacking[i + 1] != x + 1, lacking, arrayEnumerate(lacking))) AS ends
FROM (
    SELECT bucket, lo, hi, held,
        if(held = 0, [], arrayMap(x -> toUInt64(x), bitmapToArray(bitmapXor(bitmapSubsetInRange(m, toUInt32(lo), toUInt32(hi + 1)), bitmapBuild(range(toUInt32(lo), toUInt32(hi + 1))))))) AS lacking
    FROM (
        SELECT bucket, lo, hi, m, bitmapCardinality(bitmapSubsetInRange(m, toUInt32(lo), toUInt32(hi + 1))) AS held
        FROM (
            SELECT spec.bucket AS bucket, spec.lo AS lo, spec.hi AS hi, cov.f AS f, cov.m AS m
            FROM (` + spec + `) AS spec
            LEFT JOIN (
                SELECT bucket, max(f) AS f, groupBitmapMergeState(s) AS m
                FROM (
                    SELECT intDiv(stream_seq, 65536) AS bucket, toUInt8(0) AS f, groupBitmapState(toUInt32(stream_seq % 65536)) AS s
                    FROM events.bus
                    WHERE stream = {s:String} AND stream_created = fromUnixTimestamp64Nano({c:Int64}, 'UTC') AND intDiv(stream_seq, 65536) ` + inBuckets + `
                    GROUP BY stream, stream_created, bucket
                    SETTINGS force_optimize_projection_name = 'seq_coverage'
                    UNION ALL
                    SELECT bucket, max(full) AS f, groupBitmapMergeState(seqs) AS s
                    FROM events.bus_accounted
                    WHERE stream = {s:String} AND created = fromUnixTimestamp64Nano({c:Int64}, 'UTC') AND bucket ` + inBuckets + `
                    GROUP BY bucket)
                GROUP BY bucket) AS cov ON spec.bucket = cov.bucket
            WHERE f = 0)
        WHERE held != hi - lo + 1))
ORDER BY bucket, lo
FORMAT JSONEachRow`
}

// uncoveredQuery is holesQuery over every bucket of the range lo of bucket b1 through hi of
// bucket b2, which the reconciler's Uncovered asks for.
var uncoveredQuery = holesQuery(`SELECT bucket,
                if(bucket = {b1:UInt64}, {lo:UInt64}, toUInt64(0)) AS lo,
                if(bucket = {b2:UInt64}, {hi:UInt64}, toUInt64(65535)) AS hi
            FROM (SELECT arrayJoin(range({b1:UInt64}, {b2:UInt64} + 1)) AS bucket)`,
	"BETWEEN {b1:UInt64} AND {b2:UInt64}")

// lossCoverageQuery is holesQuery over the listed parts only ({spec}, with their buckets in {bl}),
// which a loss reading asks for: the buckets its ranges touch, never those between them.
var lossCoverageQuery = holesQuery(`SELECT tupleElement(t, 1) AS bucket, tupleElement(t, 2) AS lo, tupleElement(t, 3) AS hi
            FROM (SELECT arrayJoin({spec:Array(Tuple(UInt64, UInt64, UInt64))}) AS t)`,
	"IN {bl:Array(UInt64)}")

// gapsQuery answers the ranges events.gaps holds for one stream incarnation that touch a range of
// sequences. Each accounts for its sequences in the reconciler's walk, which needs no re-read of
// a range the stream no longer holds; whether they are lost is the loss reading's question.
const gapsQuery = `SELECT DISTINCT first_seq, last_seq
FROM events.gaps
WHERE stream = {s:String} AND stream_created = fromUnixTimestamp64Nano({c:Int64}, 'UTC') AND last_seq >= {first:UInt64} AND first_seq <= {last:UInt64}
ORDER BY first_seq
FORMAT JSONEachRow`

// Uncovered answers from one replica, after that replica has fetched every part the other
// replicas wrote to the tables it reads (SYSTEM SYNC REPLICA ... LIGHTWEIGHT, each table in
// syncedTables): the projection seq_coverage of events.bus, events.bus_accounted and events.gaps.
// The syncs and the reads go to the same replica; a replica that cannot finish them within
// coverageTimeout passes the whole sequence to the next, and when none can, Uncovered fails and
// nothing is judged lost.
func (c *clickhouse) Uncovered(ctx context.Context, s streamsink.Stream, want streamsink.Range) ([]streamsink.Range, error) {
	var holes []streamsink.Range
	err := c.onOneReplica(ctx, coverageTimeout, func(ctx context.Context, base string) error {
		if err := c.syncTables(ctx, base, syncedTables...); err != nil {
			return err
		}
		var err error
		holes, err = c.uncoveredOn(ctx, base, s, want)
		return err
	})
	return holes, err
}

// syncTables makes the replica at base fetch every part the other replicas wrote to each of
// tables before it was called.
func (c *clickhouse) syncTables(ctx context.Context, base string, tables ...string) error {
	params := url.Values{"receive_timeout": {strconv.Itoa(int(syncTimeout / time.Second))}}
	for _, table := range tables {
		if _, err := c.sendTo(ctx, base, params, []byte("SYSTEM SYNC REPLICA "+table+" LIGHTWEIGHT")); err != nil {
			return fmt.Errorf("sync %s: %w", table, err)
		}
	}
	return nil
}

// uncoveredOn reads, on the replica at base, the sequences of s within want that the store does
// not account for: the sequences no row of events.bus or events.bus_accounted holds and no
// range of events.gaps accounts for.
func (c *clickhouse) uncoveredOn(ctx context.Context, base string, s streamsink.Stream, want streamsink.Range) ([]streamsink.Range, error) {
	holes, err := c.holes(ctx, base, uncoveredQuery, url.Values{
		"param_s":  {s.Name},
		"param_c":  {strconv.FormatInt(s.Created.UnixNano(), 10)},
		"param_b1": {strconv.FormatUint(want.First/bucketSize, 10)},
		"param_b2": {strconv.FormatUint(want.Last/bucketSize, 10)},
		"param_lo": {strconv.FormatUint(want.First%bucketSize, 10)},
		"param_hi": {strconv.FormatUint(want.Last%bucketSize, 10)},
	})
	if err != nil || len(holes) == 0 {
		return nil, err
	}
	params := url.Values{
		"param_s":     {s.Name},
		"param_c":     {strconv.FormatInt(s.Created.UnixNano(), 10)},
		"param_first": {strconv.FormatUint(holes[0].First, 10)},
		"param_last":  {strconv.FormatUint(holes[len(holes)-1].Last, 10)},
		"output_format_json_quote_64bit_integers": {"0"},
	}
	answer, err := c.sendTo(ctx, base, params, []byte(gapsQuery))
	if err != nil {
		return nil, fmt.Errorf("read events.gaps: %w", err)
	}
	var gaps []streamsink.Range
	for line := range strings.SplitSeq(strings.TrimSpace(string(answer)), "\n") {
		if line == "" {
			continue
		}
		var row struct {
			First uint64 `json:"first_seq"`
			Last  uint64 `json:"last_seq"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, fmt.Errorf("read events.gaps: %q: %w", line, err)
		}
		gaps = append(gaps, streamsink.Range{First: row.First, Last: row.Last})
	}
	return subtractRanges(holes, gaps), nil
}

// holes sends query, a holesQuery, with params on the replica at base, and answers its holes as
// ascending ranges, merged where they touch.
func (c *clickhouse) holes(ctx context.Context, base, query string, params url.Values) ([]streamsink.Range, error) {
	params.Set("output_format_json_quote_64bit_integers", "0")
	params.Set("short_circuit_function_evaluation", "force_enable")
	answer, err := c.sendTo(ctx, base, params, []byte(query))
	if err != nil {
		return nil, fmt.Errorf("read the coverage of events.bus and events.bus_accounted: %w", err)
	}
	var holes []streamsink.Range
	lines := 0
	for line := range strings.SplitSeq(strings.TrimSpace(string(answer)), "\n") {
		if line == "" {
			continue
		}
		if lines++; lines%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		var row struct {
			Bucket uint64   `json:"bucket"`
			Starts []uint64 `json:"starts"`
			Ends   []uint64 `json:"ends"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil || len(row.Starts) != len(row.Ends) {
			return nil, fmt.Errorf("read the coverage of events.bus and events.bus_accounted: %q: %v", line, err)
		}
		for i := range row.Starts {
			holes = appendRange(holes, streamsink.Range{First: row.Bucket*bucketSize + row.Starts[i], Last: row.Bucket*bucketSize + row.Ends[i]})
		}
	}
	return holes, nil
}

// subtractRanges is holes, ascending and disjoint, without every range of gaps, which may overlap
// and come in any order. It merges gaps first and then walks both lists once, so its cost is the
// two lengths added, never multiplied: a reading with many holes and many waivers stays as cheap
// to cancel as one with few.
func subtractRanges(holes, gaps []streamsink.Range) []streamsink.Range {
	gaps = unionRanges(gaps)
	var out []streamsink.Range
	j := 0
	for _, h := range holes {
		for j < len(gaps) && gaps[j].Last < h.First {
			j++
		}
		next, covered := h.First, false
		for k := j; k < len(gaps) && gaps[k].First <= h.Last; k++ {
			if gaps[k].First > next {
				out = append(out, streamsink.Range{First: next, Last: gaps[k].First - 1})
			}
			if gaps[k].Last >= h.Last {
				covered = true
				break
			}
			next = gaps[k].Last + 1
		}
		if !covered {
			out = append(out, streamsink.Range{First: next, Last: h.Last})
		}
	}
	return out
}

// keeps reports whether the store keeps a message of subject: whether one of c.captured, each a
// literal subject or one ending in ".>", matches it.
func (c *clickhouse) keeps(subject string) bool {
	for _, filter := range c.captured {
		if prefix, ok := strings.CutSuffix(filter, ">"); ok {
			if strings.HasPrefix(subject, prefix) && len(subject) > len(prefix) {
				return true
			}
		} else if subject == filter {
			return true
		}
	}
	return false
}

// insert sends query with body as an insert, which returns once the one replica it reached holds
// it; a replica that does not answer within insertTimeout passes it to the next. A repeat of an
// insert one replica took after its client gave up is a repeat of rows each table keeps once.
func (c *clickhouse) insert(ctx context.Context, query string, body []byte) error {
	params := url.Values{
		"query":        {query},
		"async_insert": {"0"},
		// Each table's key collapses a repeat; Keeper's record of a block's hash can outlive a
		// restore of the table and silently drop an insert the reconciler must make again.
		"deduplicate_insert": {"disable"},
	}
	return c.onOneReplica(ctx, insertTimeout, func(ctx context.Context, base string) error {
		_, err := c.sendTo(ctx, base, params, body)
		return err
	})
}

// onOneReplica runs do against one replica at a time, starting at the one that answered last,
// each attempt bounded by timeout, until one returns nil, and keeps that replica as the one to
// start at; a replica that fails passes do to the next. The error names every replica's failure.
func (c *clickhouse) onOneReplica(ctx context.Context, timeout time.Duration, do func(ctx context.Context, base string) error) error {
	var errs []error
	start := int(c.preferred.Load())
	for i := range c.urls {
		index := (start + i) % len(c.urls)
		attempt, cancel := context.WithTimeout(ctx, timeout)
		err := do(attempt, c.urls[index])
		cancel()
		if err == nil {
			c.preferred.Store(int32(index))
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		errs = append(errs, fmt.Errorf("%s: %w", c.urls[index], err))
	}
	return errors.Join(errs...)
}

func (c *clickhouse) sendTo(ctx context.Context, base string, params url.Values, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(base, "/")+"/?"+params.Encode(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(c.user, c.password)
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s, code %s: %s", resp.Status, resp.Header.Get("X-ClickHouse-Exception-Code"), bytes.TrimSpace(answer))
	}
	return answer, nil
}

func appendString(b []byte, s string) []byte {
	b = binary.AppendUvarint(b, uint64(len(s)))
	return append(b, s...)
}
