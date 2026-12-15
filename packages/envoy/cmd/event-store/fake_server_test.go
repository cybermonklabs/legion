//go:build unix

package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// fakeException answers as ClickHouse refuses a request: with its exception code in a header and
// in the body.
func fakeException(w http.ResponseWriter, code int, name, message string) {
	status := http.StatusInternalServerError
	switch code {
	case 497:
		status = http.StatusForbidden
	case 62, 117:
		status = http.StatusBadRequest
	}
	w.Header().Set("X-ClickHouse-Exception-Code", strconv.Itoa(code))
	http.Error(w, fmt.Sprintf("Code: %d. DB::Exception: %s. (%s)", code, message, name), status)
}

// fakeHangUp closes the request's connection with no answer, as a replica that is down does.
func fakeHangUp(w http.ResponseWriter) {
	if hijacker, ok := w.(http.Hijacker); ok {
		if conn, _, err := hijacker.Hijack(); err == nil {
			_ = conn.Close()
			return
		}
	}
	http.Error(w, "replica down", http.StatusServiceUnavailable)
}

func (r *fakeReplica) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	c := r.cluster
	defer c.lock()()
	if r.isDown {
		fakeHangUp(w)
		return
	}
	c.settle()
	w.Header().Set(fakeDisplayHeader, r.display)
	query, statement := req.URL.Query().Get("query"), string(body)
	if query != "" {
		if match := fakeInsertQuery.FindStringSubmatch(query); match != nil {
			r.insert(w, req, match[1], body)
			return
		}
		r.outsideContract(w, req, query, statement)
		return
	}
	if r.answerRead(w, req, statement) {
		return
	}
	if match := fakeOptimizeQuery.FindStringSubmatch(statement); match != nil && slices.Contains(fakeTableNames, match[1]) {
		r.answered[fakeOptimize]++
		r.optimize(w, match[1])
		return
	}
	r.outsideContract(w, req, query, statement)
}

// outsideContract answers a request the writer's contract does not name, and fails the test. It
// names the request's method, URI, client address and headers, so a request that no part of the
// test sent shows where it came from.
func (r *fakeReplica) outsideContract(w http.ResponseWriter, req *http.Request, query, statement string) {
	r.cluster.t.Errorf("fake replica %s: request outside the contract: query %q, body %q (method %s, URI %q, from %s, headers %v)", r.name, query, statement, req.Method, req.RequestURI, req.RemoteAddr, req.Header)
	fakeException(w, 62, "SYNTAX_ERROR", "the fake replicas answer only the writer's contract")
}

// answerRead answers a read of the contract, and reports whether statement and its parameters
// are one. The caller holds the cluster's lock.
func (r *fakeReplica) answerRead(w http.ResponseWriter, req *http.Request, statement string) bool {
	switch statement {
	case fakeIdentifyStatement:
		if _, ok := fakeParams(req); ok {
			r.answered[fakeIdentify]++
			fmt.Fprintln(w, r.name)
			return true
		}
	case fakeReplicaReadStatement:
		if _, ok := fakeParams(req); ok {
			r.answered[fakeReplicaRead]++
			r.answerReplicas(w)
			return true
		}
	case fakeThroughsStatement, fakeThroughsBelowStatement:
		names := []string{"key"}
		if statement == fakeThroughsBelowStatement {
			names = append(names, "below")
		}
		params, ok := fakeParams(req, names...)
		key, keyOK := fakeParamText(params["key"])
		below := uint64(math.MaxUint64)
		if statement == fakeThroughsBelowStatement {
			var belowOK bool
			below, belowOK = fakeParamUint(params["below"])
			keyOK = keyOK && belowOK
		}
		if ok && keyOK {
			r.answered[fakeMarksRead]++
			r.answered[fakeThroughsRead]++
			r.answerThroughs(w, key, below)
			return true
		}
	case fakeMarksAtStatement:
		params, ok := fakeParams(req, "key", "throughs")
		key, keyOK := fakeParamText(params["key"])
		throughs, throughsOK := fakeParamUints(params["throughs"])
		if ok && keyOK && throughsOK && len(throughs) <= fakeLookupLimit {
			r.answered[fakeMarksRead]++
			r.answered[fakeMarksAtRead]++
			r.answerMarks(w, key, func(row fakeRow) bool { return slices.Contains(throughs, row.uintOf("through")) }, fakeByThroughThenAt)
			return true
		}
	case fakeNewestMarkStatement:
		params, ok := fakeParams(req, "key")
		if key, keyOK := fakeParamText(params["key"]); ok && keyOK {
			r.answered[fakeMarksRead]++
			r.answered[fakeNewestMarkRead]++
			r.answerMarks(w, key, func(fakeRow) bool { return true }, fakeNewestFirst)
			return true
		}
	case fakeNewerSeenStatement:
		params, ok := fakeParams(req, "key", "at")
		key, keyOK := fakeParamText(params["key"])
		at, atOK := fakeParamMillis(params["at"])
		if ok && keyOK && atOK {
			r.answered[fakeMarksRead]++
			r.answered[fakeNewerSeenRead]++
			r.answerMarks(w, key, func(row fakeRow) bool { return row.timeOf("at").After(at) }, fakeHighestSeen)
			return true
		}
	case fakeKeysStatement:
		params, ok := fakeParams(req, "prefix")
		prefix, prefixOK := fakeParamText(params["prefix"])
		if ok && prefixOK && len(prefix) >= 2 && strings.HasSuffix(prefix, "@") {
			r.answered[fakeMarksRead]++
			r.answered[fakeKeysRead]++
			r.answerKeys(w, prefix)
			return true
		}
	case fakeBusLookupStatement:
		params, ok := fakeParams(req, "name", "keys")
		stream, streamOK := fakeParamText(params["name"])
		keys, keysOK := fakeParamTexts(params["keys"])
		if ok && streamOK && keysOK && len(keys) <= fakeLookupLimit {
			r.answered[fakeBusLookup]++
			for _, part := range r.orderedParts(fakeBus) {
				for _, row := range part.rows {
					if row.textOf("stream") == stream && slices.Contains(keys, row.textOf("message_key")) {
						fmt.Fprintf(w, "{\"message_key\":%s}\n", fakeJSON(row.textOf("message_key")))
					}
				}
			}
			return true
		}
	case fakeGapLookupStatement:
		params, ok := fakeParams(req, "rows")
		if gaps, gapsOK := fakeParamGapRows(params["rows"]); ok && gapsOK && len(gaps) <= fakeLookupLimit {
			r.answered[fakeGapLookup]++
			for _, part := range r.orderedParts(fakeGaps) {
				for _, row := range part.rows {
					gap := fakeGap{Stream: row.textOf("stream"), First: row.uintOf("first_seq"), Last: row.uintOf("last_seq"), Reason: row.textOf("reason")}
					if slices.Contains(gaps, gap) {
						fmt.Fprintf(w, "{\"stream\":%s,\"first_seq\":\"%d\",\"last_seq\":\"%d\",\"reason\":%s}\n", fakeJSON(gap.Stream), gap.First, gap.Last, fakeJSON(gap.Reason))
					}
				}
			}
			return true
		}
	}
	return false
}

// marksOf is every row of events.writer_marks the replica holds under key, unmerged, oldest part
// first. The caller holds the cluster's lock.
func (r *fakeReplica) marksOf(key string) []fakeRow {
	var rows []fakeRow
	for _, part := range r.orderedParts(fakeMarks) {
		for _, row := range part.rows {
			if row.textOf("stream") == key {
				rows = append(rows, row)
			}
		}
	}
	return rows
}

// answerThroughs answers a page of the walk: the distinct through values of key's marks below
// below, from the highest down, at most fakeLookupLimit of them, one a TabSeparated line, since
// the statement names no format.
func (r *fakeReplica) answerThroughs(w http.ResponseWriter, key string, below uint64) {
	held := map[uint64]bool{}
	var throughs []uint64
	for _, row := range r.marksOf(key) {
		if through := row.uintOf("through"); through < below && !held[through] {
			held[through] = true
			throughs = append(throughs, through)
		}
	}
	slices.SortFunc(throughs, func(a, b uint64) int { return cmp.Compare(b, a) })
	for _, through := range throughs[:min(len(throughs), fakeLookupLimit)] {
		fmt.Fprintf(w, "%d\n", through)
	}
}

// fakeMarkOrder is the order a marks read answers in, and whether it answers only the first.
type fakeMarkOrder int

const (
	// fakeByThroughThenAt is ORDER BY through DESC, at DESC.
	fakeByThroughThenAt fakeMarkOrder = iota
	// fakeNewestFirst is ORDER BY at DESC LIMIT 1.
	fakeNewestFirst
	// fakeHighestSeen is ORDER BY seen DESC LIMIT 1.
	fakeHighestSeen
)

// answerMarks answers a read of key's marks that keep holds, in order. Rows that tie keep their
// insert order, the later first.
func (r *fakeReplica) answerMarks(w http.ResponseWriter, key string, keep func(fakeRow) bool, order fakeMarkOrder) {
	var rows []fakeRow
	for _, row := range slices.Backward(r.marksOf(key)) {
		if keep(row) {
			rows = append(rows, row)
		}
	}
	slices.SortStableFunc(rows, func(a, b fakeRow) int {
		switch order {
		case fakeHighestSeen:
			return cmp.Compare(b.uintOf("seen"), a.uintOf("seen"))
		case fakeNewestFirst:
			return b.timeOf("at").Compare(a.timeOf("at"))
		}
		return cmp.Or(cmp.Compare(b.uintOf("through"), a.uintOf("through")), b.timeOf("at").Compare(a.timeOf("at")))
	})
	if order != fakeByThroughThenAt {
		rows = rows[:min(len(rows), 1)]
	}
	for _, row := range rows {
		_, _ = w.Write(fakeSchema[fakeMarks].line(row, fakeAnswerForm))
	}
}

// answerKeys answers the keys read: per key under prefix, the highest seen of its marks and that
// row's seen_key, sorted by key.
func (r *fakeReplica) answerKeys(w http.ResponseWriter, prefix string) {
	type highest struct {
		seen    uint64
		seenKey string
	}
	keys := map[string]highest{}
	for _, part := range r.orderedParts(fakeMarks) {
		for _, row := range part.rows {
			stream := row.textOf("stream")
			if !strings.HasPrefix(stream, prefix) {
				continue
			}
			if held, ok := keys[stream]; !ok || row.uintOf("seen") > held.seen {
				keys[stream] = highest{row.uintOf("seen"), row.textOf("seen_key")}
			}
		}
	}
	for _, stream := range slices.Sorted(maps.Keys(keys)) {
		fmt.Fprintf(w, "{\"stream\":%s,\"seen\":\"%d\",\"seen_key\":%s}\n", fakeJSON(stream), keys[stream].seen, fakeJSON(keys[stream].seenKey))
	}
}

// answerReplicas answers the replica read. From Keeper, it names every replica of the cluster for
// each table and whether it is active; a replica with no session reads none. queue_size counts
// the parts the replica still lacks of those other replicas hold. The caller holds the cluster's
// lock.
func (r *fakeReplica) answerReplicas(w http.ResponseWriter) {
	if r.readRefused {
		fakeException(w, 497, "ACCESS_DENIED", "events_writer: Not enough privileges. To execute this query, it's necessary to have the grant SELECT(table, total_replicas, active_replicas, is_session_expired, queue_size, replica_is_active) ON system.replicas")
		return
	}
	expired, active, live := uint8(1), map[string]uint8{}, 0
	if r.live() {
		expired = 0
		for _, x := range r.cluster.replicas {
			if x.live() {
				active[x.name] = 1
			} else if _, named := active[x.name]; !named {
				active[x.name] = 0
			}
		}
	}
	for _, state := range active {
		live += int(state)
	}
	for _, table := range fakeTableNames {
		queued := map[*fakePart]bool{}
		for _, x := range r.cluster.replicas {
			for _, part := range x.parts[table] {
				if x != r && r.lacks(table, part) {
					queued[part] = true
				}
			}
		}
		line := fakeJSON(struct {
			Table   string           `json:"table"`
			Total   int              `json:"total_replicas"`
			Active  int              `json:"active_replicas"`
			Expired uint8            `json:"is_session_expired"`
			Queue   int              `json:"queue_size"`
			Live    map[string]uint8 `json:"replica_is_active"`
		}{table, len(active), live, expired, len(queued), active})
		_, _ = w.Write(append(line, '\n'))
	}
}

// insert applies an insert into a replicated table as ClickHouse 26.8 does. A quorum insert
// first counts the live replicas and, with too few, answers Code 285 having written nothing: the
// sink's onStart calls checkQuorumPrecondition, which throws TOO_FEW_LIVE_REPLICAS, before
// consume writes a part (ClickHouse src/Storages/MergeTree/ReplicatedMergeTreeSink.cpp). Then it
// writes its part on this replica and waits until n replicas hold it; past insert_quorum_timeout
// it answers Code 319 and the part stays. A bus insert's bus_items rows, which
// events.bus_items_mv writes, follow only once bus's own quorum holds, and wait for a quorum of
// their own, whose failure materialized_views_ignore_errors=1 hides. The caller holds the
// cluster's lock, which the wait releases.
func (r *fakeReplica) insert(w http.ResponseWriter, req *http.Request, table string, body []byte) {
	c := r.cluster
	params := req.URL.Query()
	settings := maps.Clone(params)
	settings.Del("query")
	c.log = append(c.log, fakeInsert{Replica: r.name, Table: table, Settings: settings})
	i := len(c.log) - 1
	refuse := func(code int, name, message string) {
		c.log[i].Code = code
		fakeException(w, code, name, message)
	}
	rows, err := fakeSchema[table].parseRows(body)
	if err != nil {
		c.t.Errorf("fake replica %s: insert into events.%s outside the contract: %v", r.name, table, err)
		refuse(117, "INCORRECT_DATA", err.Error())
		return
	}
	quorum, err := strconv.Atoi(c.setting(params, "insert_quorum"))
	if err != nil || quorum < 0 {
		c.t.Errorf("fake replica %s: insert_quorum %q outside the contract", r.name, c.setting(params, "insert_quorum"))
		refuse(117, "INCORRECT_DATA", "insert_quorum is no count")
		return
	}
	c.log[i].Rows, c.log[i].Quorum = len(rows), quorum
	ignoreViewErrors := c.setting(params, "materialized_views_ignore_errors") == "1"
	switch {
	case !r.live():
		refuse(242, "TABLE_IS_READ_ONLY", "Table is in readonly mode: the replica has no Keeper session")
		return
	case r.refused[table], table == fakeBus && r.refused[fakeItems] && !ignoreViewErrors:
		refuse(252, "TOO_MANY_PARTS", "Too many parts in events."+table)
		return
	case quorum > 0 && c.liveReplicas() < quorum:
		refuse(285, "TOO_FEW_LIVE_REPLICAS", fmt.Sprintf("Number of alive replicas (%d) is less than requested quorum (%d/%d)", c.liveReplicas(), quorum, len(c.replicas)))
		return
	case len(rows) == 0:
		return
	}
	if c.setting(params, "deduplicate_insert") != "disable" {
		block := "token:" + params.Get("insert_deduplication_token")
		if !params.Has("insert_deduplication_token") {
			sum := sha256.Sum256(body)
			block = "content:" + hex.EncodeToString(sum[:])
		}
		if c.history[table][block] {
			c.log[i].Deduplicated = true
			return
		}
		c.history[table][block] = true
	}
	part := r.write(table, rows)
	c.log[i].Stored = true
	if quorum == 0 {
		if table == fakeBus && !r.refused[fakeItems] {
			r.write(fakeItems, fakeItemsOf(rows))
		}
		return
	}
	wait := time.Duration(0)
	if ms, err := strconv.Atoi(c.setting(params, "insert_quorum_timeout")); err == nil {
		wait = time.Duration(ms) * time.Millisecond
	}
	if c.quorumWait > 0 {
		wait = c.quorumWait
	}
	answer := func(verdict fakeVerdict, view fakeViewErrors) bool {
		switch {
		case verdict == fakeTakerDown:
			c.log[i].Code = fakeHungUp
			fakeHangUp(w)
		case verdict == fakeClientGone:
			c.log[i].Code = 394
		case verdict == fakeQuorumTimedOut && view == fakeRaiseViewErrors:
			refuse(319, "UNKNOWN_STATUS_OF_INSERT", "Unknown quorum status. Reason: Timeout while waiting for quorum")
		default:
			return true
		}
		return false
	}
	if !answer(r.awaitQuorum(req, table, part, quorum, wait), fakeRaiseViewErrors) || table != fakeBus || r.refused[fakeItems] {
		return
	}
	view := fakeRaiseViewErrors
	if ignoreViewErrors {
		view = fakeIgnoreViewErrors
	}
	answer(r.awaitQuorum(req, fakeItems, r.write(fakeItems, fakeItemsOf(rows)), quorum, wait), view)
}

// fakeViewErrors says whether a quorum failure of a materialized view's insert fails the insert.
type fakeViewErrors int

const (
	fakeRaiseViewErrors fakeViewErrors = iota
	fakeIgnoreViewErrors
)

type fakeVerdict int

const (
	fakeQuorumReached fakeVerdict = iota
	fakeQuorumTimedOut
	fakeTakerDown
	fakeClientGone
)

// awaitQuorum waits until quorum replicas hold part, for at most wait. The caller holds the
// cluster's lock; the wait releases it.
func (r *fakeReplica) awaitQuorum(req *http.Request, table string, part *fakePart, quorum int, wait time.Duration) fakeVerdict {
	c := r.cluster
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		c.settle()
		switch {
		case r.isDown:
			return fakeTakerDown
		case c.holders(table, part) >= quorum:
			return fakeQuorumReached
		}
		changed := c.changed
		c.mu.Unlock()
		var verdict fakeVerdict
		select {
		case <-changed:
			c.mu.Lock()
			continue
		case <-deadline.C:
			verdict = fakeQuorumTimedOut
		case <-c.done:
			verdict = fakeQuorumTimedOut
		case <-req.Context().Done():
			verdict = fakeClientGone
		}
		c.mu.Lock()
		return verdict
	}
}

// optimize runs OPTIMIZE TABLE … FINAL as a replicated merge: every replica's parts of table
// become one part, collapsed by the sorting key, with the rows the table's TTL has expired
// removed. The fakes merge only a table every replica holds alike, which a test arranges by
// letting every replica fetch first. The caller holds the cluster's lock.
func (r *fakeReplica) optimize(w http.ResponseWriter, table string) {
	c := r.cluster
	if !r.live() {
		fakeException(w, 242, "TABLE_IS_READ_ONLY", "Table is in readonly mode: the replica has no Keeper session")
		return
	}
	held := r.blocks[table]
	for _, x := range c.replicas {
		if !maps.Equal(x.blocks[table], held) {
			c.t.Errorf("fake OPTIMIZE TABLE events.%s FINAL: %s holds blocks %v and %s holds %v; the fakes merge only a table every replica holds alike", table, r.name, slices.Sorted(maps.Keys(held)), x.name, slices.Sorted(maps.Keys(x.blocks[table])))
			fakeException(w, 999, "KEEPER_EXCEPTION", "replicas differ")
			return
		}
	}
	if len(held) == 0 {
		return
	}
	tb := fakeSchema[table]
	rows := tb.final(r.orderedParts(table))
	if ttl := c.ttl(table); ttl > 0 {
		now := time.Now()
		rows = slices.DeleteFunc(rows, func(row fakeRow) bool {
			return !row.timeOf(tb.ttlColumn).Truncate(time.Second).Add(ttl).After(now)
		})
	}
	merged := &fakePart{id: c.next[table], covered: slices.Sorted(maps.Keys(held)), rows: rows}
	c.next[table]++
	for _, x := range c.replicas {
		x.parts[table] = map[uint64]*fakePart{merged.id: merged}
	}
	c.touch()
}

// fakeEscapes are the backslash escapes of ClickHouse's literals and escaped values.
var fakeEscapes = map[byte]byte{'n': '\n', 't': '\t', 'r': '\r', '0': 0, 'b': '\b', 'f': '\f'}

// fakeScanLiteral reads a ClickHouse string literal at the start of s.
func fakeScanLiteral(s string) (value, rest string, ok bool) {
	if !strings.HasPrefix(s, "'") {
		return "", s, false
	}
	var out strings.Builder
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			if i++; i == len(s) {
				return "", s, false
			}
			if escaped, named := fakeEscapes[s[i]]; named {
				out.WriteByte(escaped)
			} else {
				out.WriteByte(s[i])
			}
		case '\'':
			return out.String(), s[i+1:], true
		default:
			out.WriteByte(s[i])
		}
	}
	return "", s, false
}

// fakeParams is a read's query parameters by name, when the request sends exactly names as
// param_<name> URL arguments, each once, and no other argument.
func fakeParams(req *http.Request, names ...string) (map[string]string, bool) {
	sent := req.URL.Query()
	if len(sent) != len(names) {
		return nil, false
	}
	params := map[string]string{}
	for _, name := range names {
		values := sent["param_"+name]
		if len(values) != 1 {
			return nil, false
		}
		params[name] = values[0]
	}
	return params, true
}

// fakeParamText reads a String parameter, whose value ClickHouse takes in its escaped form.
func fakeParamText(value string) (string, bool) {
	var out strings.Builder
	for i := 0; i < len(value); i++ {
		if value[i] != '\\' {
			out.WriteByte(value[i])
			continue
		}
		if i++; i == len(value) {
			return "", false
		}
		if escaped, named := fakeEscapes[value[i]]; named {
			out.WriteByte(escaped)
		} else {
			out.WriteByte(value[i])
		}
	}
	return out.String(), true
}

// fakeParamUint reads a UInt64 parameter.
func fakeParamUint(value string) (uint64, bool) {
	n, err := strconv.ParseUint(value, 10, 64)
	return n, err == nil
}

// fakeParamMillis reads a DateTime64(3, 'UTC') parameter.
func fakeParamMillis(value string) (time.Time, bool) {
	t, err := time.ParseInLocation("2006-01-02 15:04:05.999999999", value, time.UTC)
	return fakeTruncate(t, 3), err == nil
}

// fakeParamList reads a non-empty array parameter, [item,item,…], each item read by item.
func fakeParamList(value string, item func(string) (rest string, ok bool)) bool {
	rest, ok := strings.CutPrefix(value, "[")
	if !ok {
		return false
	}
	for {
		if rest, ok = item(rest); !ok {
			return false
		}
		var more bool
		if rest, more = strings.CutPrefix(rest, ","); !more {
			return rest == "]"
		}
	}
}

// fakeParamTexts reads an Array(String) parameter.
func fakeParamTexts(value string) ([]string, bool) {
	var texts []string
	ok := fakeParamList(value, func(s string) (string, bool) {
		text, rest, ok := fakeScanLiteral(s)
		texts = append(texts, text)
		return rest, ok
	})
	return texts, ok
}

// fakeParamUints reads an Array(UInt64) parameter.
func fakeParamUints(value string) ([]uint64, bool) {
	var values []uint64
	ok := fakeParamList(value, func(s string) (string, bool) {
		end := strings.IndexAny(s, ",]")
		if end < 0 {
			return s, false
		}
		n, ok := fakeParamUint(s[:end])
		values = append(values, n)
		return s[end:], ok
	})
	return values, ok
}

// fakeParamGapRows reads the gap canary lookup's Array(Tuple(String, UInt64, UInt64, String)).
func fakeParamGapRows(value string) ([]fakeGap, bool) {
	var gaps []fakeGap
	ok := fakeParamList(value, func(s string) (string, bool) {
		match := fakeGapTuple.FindStringSubmatch(s)
		if match == nil {
			return s, false
		}
		stream, _, _ := fakeScanLiteral(match[1])
		reason, _, _ := fakeScanLiteral(match[4])
		first, _ := strconv.ParseUint(match[2], 10, 64)
		last, _ := strconv.ParseUint(match[3], 10, 64)
		gaps = append(gaps, fakeGap{Stream: stream, First: first, Last: last, Reason: reason})
		return s[len(match[0]):], true
	})
	return gaps, ok
}
