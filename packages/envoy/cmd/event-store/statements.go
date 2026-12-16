package main

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Every statement the writer sends to ClickHouse, over HTTP with the SQL in the POST body. A read
// names its values as query parameters ({name:Type}), sent as param_<name> URL arguments, so each
// text here is exactly what reaches the server and can be run as it stands against the store.
const (
	// identifyStatement is rule 1's macro read; the answer's X-ClickHouse-Server-Display-Name
	// names the server.
	identifyStatement = "SELECT getMacro('replica')"
	// replicaReadStatement is rule 1's replica read. It reads Keeper's view, so one address's
	// answer names every replica of each table.
	replicaReadStatement = "SELECT table, total_replicas, active_replicas, is_session_expired, queue_size, replica_is_active FROM system.replicas WHERE database = 'events' AND table IN ('bus', 'gaps', 'writer_marks', 'bus_items') FORMAT JSONEachRow"
	// marksAtStatement reads every mark of a key at the through values of one page of the walk.
	marksAtStatement = "SELECT " + markColumns + " FROM events.writer_marks WHERE stream = {key:String} AND through IN ({throughs:Array(UInt64)}) ORDER BY through DESC, at DESC FORMAT JSONEachRow"
	// newestMarkStatement reads a key's newest mark, which the refresh of a key the stream no
	// longer carries copies.
	newestMarkStatement = "SELECT " + markColumns + " FROM events.writer_marks WHERE stream = {key:String} ORDER BY at DESC LIMIT 1 FORMAT JSONEachRow"
	// newerSeenStatement reads, of a key's marks newer than the chosen one, the one of the highest
	// seen, for setup's test of a stream restored over what was seen.
	newerSeenStatement = "SELECT " + markColumns + " FROM events.writer_marks WHERE stream = {key:String} AND at > {at:DateTime64(3, 'UTC')} ORDER BY seen DESC LIMIT 1 FORMAT JSONEachRow"
	// keysStatement reads every key of a stream name that a mark names, with its highest seen.
	// Its columns carry the table's alias: unqualified, the alias seen shadows the column inside
	// argMax and ClickHouse 26.8 refuses the query (Code 184).
	keysStatement = "SELECT m.stream AS stream, max(m.seen) AS seen, argMax(m.seen_key, m.seen) AS seen_key FROM events.writer_marks AS m WHERE startsWith(m.stream, {prefix:String}) GROUP BY m.stream FORMAT JSONEachRow"
	// busLookupStatement is rule 4's bus canary lookup, by the table's sorting key.
	busLookupStatement = "SELECT message_key FROM events.bus WHERE stream = {name:String} AND message_key IN ({keys:Array(String)}) FORMAT JSONEachRow"
	// gapLookupStatement is rule 4's gap canary lookup, by the table's sorting key.
	gapLookupStatement = "SELECT stream, first_seq, last_seq, reason FROM events.gaps WHERE (stream, first_seq, last_seq, reason) IN ({rows:Array(Tuple(String, UInt64, UInt64, String))}) FORMAT JSONEachRow"
)

// markColumns are the columns of the mark row (rule 3), in the table's order.
const markColumns = "stream, filters, through, through_key, created, seen, seen_key, canaries, prev_canaries, writer, at"

const (
	// walkPage is the most through values one page of the walk reads: its statements' LIMIT.
	walkPage = 512
	// lookupLimit is the most keys one canary lookup, or one read of a page's marks, names.
	lookupLimit = 512
)

var (
	// throughsStatement is the first page of rule 5's walk: the distinct through values of a key,
	// from the highest down. It names no format, so the answer is TabSeparated, one value a line.
	throughsStatement = "SELECT DISTINCT through FROM events.writer_marks WHERE stream = {key:String} ORDER BY through DESC LIMIT " + strconv.Itoa(walkPage)
	// throughsBelowStatement is each later page of the walk, below the lowest through of the page
	// before.
	throughsBelowStatement = "SELECT DISTINCT through FROM events.writer_marks WHERE stream = {key:String} AND through < {below:UInt64} ORDER BY through DESC LIMIT " + strconv.Itoa(walkPage)
)

// insertParams are the settings every insert carries (rule 1): one synchronous part, no
// deduplication, and no view error ignored. Each table's key collapses a repeated row, and after
// a store rollback Keeper can still hold the block of an insert the writer must make again, which
// deduplication would drop. On ClickHouse 26.8 deduplicate_insert supersedes insert_deduplicate.
// A quorum insert adds its quorum settings (insertQuorum); rule 7's fallback sends these alone.
func insertParams(table string) url.Values {
	return url.Values{
		"query":                            {"INSERT INTO events." + table + " FORMAT JSONEachRow"},
		"wait_end_of_query":                {"1"},
		"async_insert":                     {"0"},
		"deduplicate_insert":               {"disable"},
		"materialized_views_ignore_errors": {"0"},
	}
}

// paramText is a String query parameter: ClickHouse reads a parameter's value in its escaped
// text form, so a backslash, a tab and a newline are escaped.
func paramText(value string) string {
	return strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\n", `\n`).Replace(value)
}

// paramTexts is an Array(String) query parameter.
func paramTexts(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = quote(value)
	}
	return "[" + strings.Join(quoted, ",") + "]"
}

// paramUints is an Array(UInt64) query parameter.
func paramUints(values []uint64) string {
	text := make([]string, len(values))
	for i, value := range values {
		text[i] = strconv.FormatUint(value, 10)
	}
	return "[" + strings.Join(text, ",") + "]"
}

// paramGapRows is the Array(Tuple(String, UInt64, UInt64, String)) of the gap canary lookup.
func paramGapRows(rows []gapRow) string {
	text := make([]string, len(rows))
	for i, g := range rows {
		text[i] = fmt.Sprintf("(%s,%d,%d,%s)", quote(g.stream), g.first, g.last, quote(g.reason))
	}
	return "[" + strings.Join(text, ",") + "]"
}

// paramMillis is a DateTime64(3, 'UTC') query parameter.
func paramMillis(at time.Time) string {
	return at.UTC().Format(millisLayout)
}

// chUint is a UInt64 of a JSONEachRow answer. ClickHouse 26.8 quotes 64-bit integers there by
// default (output_format_json_quote_64bit_integers), and a profile can turn that off, so either
// form is read.
type chUint uint64

func (n *chUint) UnmarshalJSON(data []byte) error {
	text := string(data)
	if len(text) >= 2 && text[0] == '"' && text[len(text)-1] == '"' {
		text = text[1 : len(text)-1]
	}
	value, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		return fmt.Errorf("read UInt64 %s: %w", data, err)
	}
	*n = chUint(value)
	return nil
}

// chTimeLayout reads a DateTime64 as ClickHouse writes it, with any fraction.
const chTimeLayout = "2006-01-02 15:04:05.999999999"
