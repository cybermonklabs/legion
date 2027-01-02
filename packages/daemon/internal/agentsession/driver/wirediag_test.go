//go:build linux

package driver

// This file is a probe, never merged. It checks what TestToolStartWireBudget's window holds:
// 1325 bytes plus the digits of the transaction IDs that the window's three executor write
// transactions (reserve, consume, tool_started) return from their opening batch. It shows that an
// extra executor query moves that count by exactly its own bytes; that widening the driver's own
// Range by one existing row, dropped before the driver sees it, keeps the same queries and adds
// exactly one DataRow and its bytes; that a clean run matches it; and that it holds across a digit
// rollover of the transaction IDs. The shipping assertion is reported beside it, unchanged.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const diagBaseBytes = 1325

func (w *startWindow) current() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.call
}

// diagInjected is what the injected faults read, by the window they fell in, measured with the
// proxy's own counter around each injected call. It also keeps each driver Range inside a window,
// and the Go call stack of the first one.
type diagInjected struct {
	mu     sync.Mutex
	bytes  map[string]int64
	what   map[string][]string
	ranges map[string][]diagRange
	stacks map[string][]string
}

// diagRange is one driver Range inside a window: the from the driver asked for, its response bytes
// by the proxy's own counter around the call, the sequence numbers the widened Range dropped
// before the result returned to the driver, and the sequence numbers it returned.
type diagRange struct {
	from    int64
	bytes   int64
	dropped []int64
	seqs    []int64
}

func (d *diagInjected) stacked(call string, stack []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.stacks[call]; !ok {
		d.stacks[call] = stack
	}
}

func (d *diagInjected) stackOf(call string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.stacks[call])
}

// diagStack is the caller's Go call stack, skip frames up, as function and file:line.
func diagStack(skip int) []string {
	pcs := make([]uintptr, 24)
	n := runtime.Callers(skip+1, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	var out []string
	for {
		f, more := frames.Next()
		file := f.File
		if i := strings.Index(file, "internal/"); i >= 0 {
			file = file[i:]
		}
		out = append(out, fmt.Sprintf("%s %s:%d", f.Function, file, f.Line))
		if !more {
			return out
		}
	}
}

func (d *diagInjected) ranged(call string, r diagRange) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ranges[call] = append(d.ranges[call], r)
}

func (d *diagInjected) rangesOf(call string) []diagRange {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.ranges[call])
}

func (d *diagInjected) add(call, what string, n int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.bytes[call] += n
	d.what[call] = append(d.what[call], fmt.Sprintf("%s: %d bytes", what, n))
}

func (d *diagInjected) of(call string) (int64, []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.bytes[call], slices.Clone(d.what[call])
}

// diagDriverLog widens the driver's own Range inside a window when widen is set: the same single
// statement reads from the row before the one the driver asks for, and that one existing row is
// dropped before the result returns, so the driver gets exactly the events it asked for and the log
// gets no extra query. Each Range inside a window is noted, in every mode.
type diagDriverLog struct {
	driverWindowLog
	widen    bool
	received *atomic.Int64
	injected *diagInjected
}

func (l diagDriverLog) Range(ctx context.Context, sid uuid.UUID, from, to int64) ([]event.Event, error) {
	call := l.w.current()
	if call == "" {
		return l.driverWindowLog.Range(ctx, sid, from, to)
	}
	lo := from
	if l.widen && from > 1 {
		lo = from - 1
	}
	before := l.received.Load()
	evs, err := l.driverWindowLog.Range(ctx, sid, lo, to)
	seen := diagRange{from: from, bytes: l.received.Load() - before}
	if err == nil && lo < from {
		var kept []event.Event
		for _, ev := range evs {
			if ev.Seq < from {
				seen.dropped = append(seen.dropped, ev.Seq)
				continue
			}
			kept = append(kept, ev)
		}
		evs = kept
	}
	for _, ev := range evs {
		seen.seqs = append(seen.seqs, ev.Seq)
	}
	l.injected.ranged(call, seen)
	l.injected.stacked(call, diagStack(1))
	return evs, err
}

// diagExecutorLog makes one more query inside a window when extra is set: a Head read just before
// tool_started, through the same connection and not noted as a log call. When burn is set, it
// burns transaction IDs on a direct connection, outside the proxy, just before the second
// window's call reserve, so the window's own transactions cross a power of ten.
type diagExecutorLog struct {
	executorWindowLog
	extra    bool
	received *atomic.Int64
	injected *diagInjected
	burn     func(context.Context) error
	burned   *sync.Once
}

func (l diagExecutorLog) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	if call := l.w.current(); l.extra && call != "" && len(evs) == 1 && evs[0].Kind == event.KindToolStarted {
		before := l.received.Load()
		if _, err := l.log.Head(ctx, sid); err != nil {
			return nil, err
		}
		l.injected.add(call, "executor Head (not noted)", l.received.Load()-before)
	}
	return l.executorWindowLog.Write(ctx, sid, epoch, evs...)
}

func (l diagExecutorLog) ReserveToolAttempt(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, epoch int64, req sessionlog.LaunchRequest) (sessionlog.LaunchTicket, error) {
	if l.burn != nil && req.LaunchKind == "call" && l.w.current() != "" && len(l.w.windows()) == 1 {
		var err error
		l.burned.Do(func() { err = l.burn(ctx) })
		if err != nil {
			return sessionlog.LaunchTicket{}, err
		}
	}
	return l.executorWindowLog.ReserveToolAttempt(ctx, sid, reporter, epoch, req)
}

// diagXids are the transaction IDs the window's write transactions return from their opening
// batch: a one-column DataRow right after the BindComplete that follows CommandComplete BEGIN.
func (w *wireTape) diagXids(from, to int64) []string {
	type xid struct {
		at int64
		v  string
	}
	var xs []xid
	for _, conn := range w.conns() {
		msgs, _ := w.stream(conn, true)
		for i := 2; i < len(msgs); i++ {
			m := msgs[i]
			if m.at < from || m.at >= to || m.typ != 'D' || msgs[i-1].typ != '2' ||
				msgs[i-2].typ != 'C' || !strings.HasPrefix(string(msgs[i-2].body), "BEGIN") {
				continue
			}
			b := m.body
			if len(b) < 6 || binary.BigEndian.Uint16(b) != 1 || int(int32(binary.BigEndian.Uint32(b[2:]))) != len(b)-6 {
				continue
			}
			v := string(b[6:])
			if _, err := strconv.ParseUint(v, 10, 64); err != nil {
				continue
			}
			xs = append(xs, xid{m.at, v})
		}
	}
	slices.SortFunc(xs, func(a, b xid) int { return cmp.Compare(a.at, b.at) })
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		out = append(out, x.v)
	}
	return out
}

// diagXid is a transaction ID the server sent inside the window: the last column of a DataRow that
// answers a statement naming pg_current_xact_id, with the request and the row it came in.
type diagXid struct {
	at      int64
	conn    int
	request int
	owner   string
	row     int64
	columns int
	value   string
}

// diagXidRows finds, in [from, to), each DataRow that answers a statement naming
// pg_current_xact_id and reads the transaction ID from its last column. It pairs the server's
// BindCompletes with the request's Binds in order, as the server answers them, so it finds the ID
// whether a statement of its own returns it or it is the last column of another statement's row.
// It splits requests as diagBreakdown does, so its request numbers are diagBreakdown's.
func (w *wireTape) diagXidRows(from, to int64) []diagXid {
	var out []diagXid
	for _, conn := range w.conns() {
		clientMsgs, _ := w.stream(conn, false)
		serverMsgs, _ := w.stream(conn, true)
		stmts := map[string]string{}
		var requests [][]string
		var cur []string
		for _, m := range clientMsgs {
			if m.typ == 'p' {
				continue
			}
			switch m.typ {
			case 'P':
				name, rest := wireCString(m.body)
				q, _ := wireCString(rest)
				stmts[name] = q
			case 'B':
				_, rest := wireCString(m.body)
				stmt, _ := wireCString(rest)
				cur = append(cur, stmts[stmt])
			case 'Q':
				q, _ := wireCString(m.body)
				cur = append(cur, q)
			}
			if m.typ == 'S' || m.typ == 'Q' || (m.typ == 0 && len(m.body) >= 4 && binary.BigEndian.Uint32(m.body)>>16 == 3) {
				requests = append(requests, cur)
				cur = nil
			}
		}
		k, bound := 0, 0
		for _, m := range serverMsgs {
			switch m.typ {
			case '2':
				bound++
			case 'Z':
				k++
				bound = 0
			case 'D':
				if m.at < from || m.at >= to || k >= len(requests) || bound == 0 || bound > len(requests[k]) ||
					!strings.Contains(requests[k][bound-1], "pg_current_xact_id") {
					continue
				}
				cols := diagRowColumns(m.body)
				if len(cols) == 0 || cols[len(cols)-1] == nil {
					continue
				}
				v := string(cols[len(cols)-1])
				if _, err := strconv.ParseUint(v, 10, 64); err != nil {
					continue
				}
				out = append(out, diagXid{at: m.at, conn: conn, request: k + 1, owner: diagOwner(requests[k]),
					row: wireSize(m), columns: len(cols), value: v})
			}
		}
	}
	slices.SortFunc(out, func(a, b diagXid) int { return cmp.Compare(a.at, b.at) })
	return out
}

// diagRowColumns splits a DataRow's body into its column values, nil for a NULL.
func diagRowColumns(b []byte) [][]byte {
	if len(b) < 2 {
		return nil
	}
	n := int(binary.BigEndian.Uint16(b))
	rest := b[2:]
	cols := make([][]byte, 0, n)
	for range n {
		if len(rest) < 4 {
			return nil
		}
		l := int(int32(binary.BigEndian.Uint32(rest)))
		rest = rest[4:]
		if l < 0 {
			cols = append(cols, nil)
			continue
		}
		if l > len(rest) {
			return nil
		}
		cols = append(cols, rest[:l:l])
		rest = rest[l:]
	}
	return cols
}

// diagCounts is what the server sent in [from, to) on all connections: the requests (each answered
// by one ReadyForQuery) with a message in it, the statements completed (CommandComplete), the
// DataRows, the asynchronous messages, and the bytes of all of them.
type diagCounts struct {
	requests, statements, dataRows, async int
	bytes                                 int64
}

func (w *wireTape) diagCount(from, to int64) diagCounts {
	var c diagCounts
	for _, conn := range w.conns() {
		msgs, _ := w.stream(conn, true)
		touched := false
		for _, m := range msgs {
			if m.at >= from && m.at < to {
				c.bytes += wireSize(m)
				switch m.typ {
				case 'A':
					c.async++
				case 'C':
					c.statements++
				case 'D':
					c.dataRows++
				}
				touched = touched || m.typ != 'A'
			}
			if m.typ == 'Z' {
				if touched {
					c.requests++
				}
				touched = false
			}
		}
		if touched {
			c.requests++
		}
	}
	return c
}

// diagEventRows are the wire sizes of the events rows of sequence number seq that the server sent in
// [from, to): a ten-column DataRow whose first column is seq as an eight-byte integer.
func (w *wireTape) diagEventRows(from, to, seq int64) []int64 {
	var out []int64
	for _, conn := range w.conns() {
		msgs, _ := w.stream(conn, true)
		for _, m := range msgs {
			b := m.body
			if m.at < from || m.at >= to || m.typ != 'D' || len(b) < 14 || binary.BigEndian.Uint16(b) != 10 ||
				binary.BigEndian.Uint32(b[2:]) != 8 || int64(binary.BigEndian.Uint64(b[6:])) != seq {
				continue
			}
			out = append(out, wireSize(m))
		}
	}
	return out
}

// diagResult is one case's second window, kept for the comparison after all cases ran.
type diagResult struct {
	bytes, want int64
	// fixed is the window less the digits of every transaction ID inside it.
	fixed  int64
	calls  []string
	counts diagCounts
	ranges []diagRange
	// rows are the wire sizes of the DataRows, inside the window, of the row before the one the
	// window's driver Range asks for.
	rows []int64
}

// diagMsgName names a protocol message by its type byte, as the server or the client sends it.
func diagMsgName(typ byte, fromServer bool) string {
	if fromServer {
		switch typ {
		case '1':
			return "ParseComplete"
		case '2':
			return "BindComplete"
		case '3':
			return "CloseComplete"
		case 'A':
			return "NotificationResponse"
		case 'C':
			return "CommandComplete"
		case 'D':
			return "DataRow"
		case 'E':
			return "ErrorResponse"
		case 'I':
			return "EmptyQueryResponse"
		case 'N':
			return "NoticeResponse"
		case 'T':
			return "RowDescription"
		case 'Z':
			return "ReadyForQuery"
		case 'n':
			return "NoData"
		case 's':
			return "PortalSuspended"
		case 't':
			return "ParameterDescription"
		}
	} else {
		switch typ {
		case 'B':
			return "Bind"
		case 'C':
			return "Close"
		case 'D':
			return "Describe"
		case 'E':
			return "Execute"
		case 'H':
			return "Flush"
		case 'P':
			return "Parse"
		case 'Q':
			return "Query"
		case 'S':
			return "Sync"
		}
	}
	return fmt.Sprintf("message %q", typ)
}

// diagOwner names what a request does, from the statements its Parse, Bind and Query messages name,
// in order: one name per statement, and "with its xid" on a statement whose row also carries the
// transaction ID.
func diagOwner(sqls []string) string {
	var parts []string
	for _, q := range sqls {
		var part string
		switch {
		case strings.Contains(q, "from events where session_id"):
			part = "driver Range"
		case strings.Contains(q, "agentsession_reserve_tool_attempt"):
			part = "executor reserve call"
		case strings.Contains(q, "agentsession_consume_launch_ticket"):
			part = "executor consume call"
		case strings.Contains(q, "with locked as materialized"):
			part = "executor Write (tool_started)"
		case strings.HasPrefix(q, "select pg_current_xact_id()"):
			part = "xid"
		case strings.HasPrefix(strings.ToLower(q), "begin"):
			part = "BEGIN"
		case q == "commit":
			part = "COMMIT"
		default:
			part = "other: " + wireClip([]byte(q), 60)
		}
		if part != "xid" && strings.Contains(q, "pg_current_xact_id") {
			part += " with its xid"
		}
		if len(parts) == 0 || parts[len(parts)-1] != part {
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return "other: no statement"
	}
	return strings.Join(parts, " + ")
}

// diagBreakdown lists each request with a server message in [from, to): its owner, the bytes of
// each server message inside the window, and the client messages that sent it, which the proxy
// does not count. It ends with the window's bytes by owner and by message type.
func (w *wireTape) diagBreakdown(from, to int64) []string {
	type request struct {
		sqls   []string
		client []string
		bytes  int64
	}
	var out, owners []string
	byOwner := map[string]int64{}
	byType := map[string]int64{}
	trips := map[int]int{}
	add := func(owner string, n int64) {
		if _, seen := byOwner[owner]; !seen {
			owners = append(owners, owner)
		}
		byOwner[owner] += n
	}
	for _, conn := range w.conns() {
		clientMsgs, _ := w.stream(conn, false)
		serverMsgs, _ := w.stream(conn, true)
		stmts := map[string]string{}
		var requests []request
		var cur request
		for _, m := range clientMsgs {
			if m.typ == 'p' {
				continue
			}
			switch m.typ {
			case 'P':
				name, rest := wireCString(m.body)
				q, _ := wireCString(rest)
				stmts[name] = q
				cur.sqls = append(cur.sqls, q)
			case 'B':
				_, rest := wireCString(m.body)
				stmt, _ := wireCString(rest)
				cur.sqls = append(cur.sqls, stmts[stmt])
			case 'Q':
				q, _ := wireCString(m.body)
				cur.sqls = append(cur.sqls, q)
			}
			cur.client = append(cur.client, fmt.Sprintf("%s %d", diagMsgName(m.typ, false), wireSize(m)))
			cur.bytes += wireSize(m)
			if m.typ == 'S' || m.typ == 'Q' || (m.typ == 0 && len(m.body) >= 4 && binary.BigEndian.Uint32(m.body)>>16 == 3) {
				requests = append(requests, cur)
				cur = request{}
			}
		}
		k := 0
		var cycle []wireMsg
		for _, m := range serverMsgs {
			if m.typ == 'A' {
				if m.at >= from && m.at < to {
					out = append(out, fmt.Sprintf("conn %d: asynchronous %s, %d bytes in the window", conn, diagMsgName(m.typ, true), wireSize(m)))
					byType[diagMsgName(m.typ, true)] += wireSize(m)
					add("asynchronous", wireSize(m))
				}
				continue
			}
			cycle = append(cycle, m)
			if m.typ != 'Z' {
				continue
			}
			var req request
			if k < len(requests) {
				req = requests[k]
			}
			k++
			var parts []string
			var n int64
			for _, c := range cycle {
				if c.at >= from && c.at < to {
					parts = append(parts, fmt.Sprintf("%s %d", diagMsgName(c.typ, true), wireSize(c)))
					n += wireSize(c)
					byType[diagMsgName(c.typ, true)] += wireSize(c)
				}
			}
			cycle = nil
			if n == 0 {
				continue
			}
			owner := diagOwner(req.sqls)
			add(owner, n)
			trips[conn]++
			out = append(out, fmt.Sprintf("conn %d request %d (%s): %d bytes in the window: %s; client messages, not counted: %s (%d bytes)",
				conn, k, owner, n, strings.Join(parts, ", "), strings.Join(req.client, ", "), req.bytes))
		}
		out = append(out, fmt.Sprintf("round trips: conn %d: %d requests answered inside the window", conn, trips[conn]))
	}
	var total int64
	for _, owner := range owners {
		out = append(out, fmt.Sprintf("by owner: %s: %d bytes", owner, byOwner[owner]))
		total += byOwner[owner]
	}
	var types []string
	for typ := range byType {
		types = append(types, typ)
	}
	slices.Sort(types)
	for _, typ := range types {
		out = append(out, fmt.Sprintf("by message type: %s: %d bytes", typ, byType[typ]))
	}
	return append(out, fmt.Sprintf("total: %d bytes", total))
}

// diagField is one field of a RowDescription.
type diagField struct {
	name     string
	table    uint32
	column   uint16
	typ      uint32
	size     int16
	modifier int32
	format   int16
}

func diagRowDescription(b []byte) []diagField {
	if len(b) < 2 {
		return nil
	}
	n := int(binary.BigEndian.Uint16(b))
	rest := b[2:]
	var out []diagField
	for range n {
		name, r := wireCString(rest)
		if len(r) < 18 {
			return nil
		}
		out = append(out, diagField{
			name:     name,
			table:    binary.BigEndian.Uint32(r),
			column:   binary.BigEndian.Uint16(r[4:]),
			typ:      binary.BigEndian.Uint32(r[6:]),
			size:     int16(binary.BigEndian.Uint16(r[10:])),
			modifier: int32(binary.BigEndian.Uint32(r[12:])),
			format:   int16(binary.BigEndian.Uint16(r[16:])),
		})
		rest = r[18:]
	}
	return out
}

// diagRangeColumns describes the events rows in [from, to), per connection: the RowDescription of
// the events columns the connection got when it prepared the statement (sent once per prepared
// statement, so before the window), the count of RowDescriptions inside the window, and each
// events DataRow inside the window with the bytes of each column.
func (w *wireTape) diagRangeColumns(from, to int64) []string {
	var out []string
	for _, conn := range w.conns() {
		msgs, _ := w.stream(conn, true)
		var fields []diagField
		var described string
		var rowLines []string
		inside := 0
		for _, m := range msgs {
			in := m.at >= from && m.at < to
			if m.typ == 'T' {
				if in {
					inside++
				}
				f := diagRowDescription(m.body)
				if len(f) != 10 || f[0].name != "seq" || f[5].name != "body" {
					continue
				}
				fields = f
				parts := make([]string, 0, len(f))
				for _, x := range f {
					parts = append(parts, fmt.Sprintf("%s (table %d column %d type %d size %d modifier %d format %d) %d bytes",
						x.name, x.table, x.column, x.typ, x.size, x.modifier, x.format, len(x.name)+1+18))
				}
				described = fmt.Sprintf("conn %d RowDescription of the events columns, %d bytes at server byte %d (window [%d, %d)): header 7 (type 1, length 4, field count 2); %s",
					conn, wireSize(m), m.at, from, to, strings.Join(parts, "; "))
				continue
			}
			if !in || m.typ != 'D' || fields == nil {
				continue
			}
			b := m.body
			if len(b) < 2 || int(binary.BigEndian.Uint16(b)) != len(fields) {
				continue
			}
			rest := b[2:]
			cols := make([]string, 0, len(fields))
			for _, f := range fields {
				if len(rest) < 4 {
					break
				}
				l := int(int32(binary.BigEndian.Uint32(rest)))
				rest = rest[4:]
				if l < 0 {
					cols = append(cols, fmt.Sprintf("%s NULL 4", f.name))
					continue
				}
				if l > len(rest) {
					break
				}
				shown := ""
				if f.typ == 25 && l <= 32 {
					shown = fmt.Sprintf(" %q", rest[:l])
				}
				cols = append(cols, fmt.Sprintf("%s 4+%d=%d%s", f.name, l, 4+l, shown))
				rest = rest[l:]
			}
			rowLines = append(rowLines, fmt.Sprintf("conn %d DataRow %d bytes = header 7 (type 1, length 4, column count 2) + %s",
				conn, wireSize(m), strings.Join(cols, ", ")))
		}
		if described != "" {
			out = append(out, described)
		}
		out = append(out, rowLines...)
		out = append(out, fmt.Sprintf("conn %d: %d RowDescriptions inside the window", conn, inside))
	}
	return out
}

// diagProjection is a select list for the driver's Range, read again on the same rows.
type diagProjection struct {
	name, list, semantics string
	binaryJSONB           bool
}

// diagProjections reads the rows the window's driver Range returned again with each select list,
// through a second counting proxy on one connection. Each list runs twice and the second run is
// measured, so its statement is prepared already, as the driver's was. The shipped list is the
// control: it must read the bytes the driver's Range read inside the window. window is the clean
// window's bytes and budget the shipping test's want.
func diagProjections(t *testing.T, ctx context.Context, dsn string, sid uuid.UUID, r diagRange, window, budget int64) []string {
	t.Helper()
	if len(r.seqs) == 0 {
		t.Errorf("projections: the window's driver Range returned no rows")
		return nil
	}
	lo, hi := r.seqs[0], r.seqs[len(r.seqs)-1]
	proxy, received := testdb.Counted(t, dsn)
	// The URL holds pool settings such as pool_max_conns, which only pgxpool reads. One connection is
	// acquired once and held, so no pool health check runs between a measured run's counter reads.
	pool, err := pgxpool.New(ctx, proxy)
	if err != nil {
		t.Errorf("projections: pool: %v", err)
		return nil
	}
	defer pool.Close()
	held, err := pool.Acquire(ctx)
	if err != nil {
		t.Errorf("projections: acquire: %v", err)
		return nil
	}
	defer held.Release()
	conn := held.Conn()
	kinds := []event.Kind{event.KindInput, event.KindTurnStarted, event.KindModelReply, event.KindModelCharge, event.KindToolPlanned,
		event.KindLaunchReserved, event.KindToolStarted, event.KindToolResult, event.KindCancelRequested, event.KindCompactRequested,
		event.KindWorkspaceSet, event.KindCancelApplied, event.KindCompactionFailed, event.KindTurnEnded, event.KindCheckpoint,
		event.KindDocRevision, event.KindStopRequested, event.KindStopChildren, event.KindStopComplete, event.KindChildStopped,
		event.KindHoldSet, event.KindHoldReleased, event.KindProcessesEnded, event.KindProcessesLost, event.KindCgroupRetired,
		event.KindEvidenceAsked, event.KindCallsFenced, event.KindEvidenceSettled, event.KindUseBegun, event.KindMigrated}
	quoted := make([]string, len(kinds))
	for i, k := range kinds {
		quoted[i] = "'" + string(k) + "'"
	}
	kindCode := "array_position(array[" + strings.Join(quoted, ", ") + "]::text[], kind)::int2"
	shipped := "seq, kind, at, author, epoch, body, coalesce(octet_length(raw), 0), coalesce(actor, ''), coalesce(actor_via, ''), body_version"
	projections := []diagProjection{
		{name: "shipped", list: shipped, semantics: "as shipped: sessionlog/read.go:354 eventColumns, scanned at read.go:383"},
		{name: "nulls for zero defaults", list: "seq, kind, at, author, epoch, body, nullif(octet_length(raw), 0), actor, actor_via, nullif(body_version, 0)",
			semantics: "full, if the scan reads NULL as 0 or the empty string; every Range caller gets the same Event"},
		{name: "driver columns only", list: "seq, kind, author, epoch, body, body_version",
			semantics: "full for the driver's catchUp and feed, which read no At, RawSize or Actor; other Range callers need the shipped list, so a second read method"},
		{name: "driver columns, coded", list: "seq, " + kindCode + ", left(author, 1)::\"char\", epoch, body, nullif(body_version, 0)",
			semantics: "as driver columns only, plus a kind code table and an author letter the reader maps back; a new kind needs a new code"},
		{name: "seq and body", list: "seq, body", semantics: "not enough for the driver, which reads kind, author, epoch and version; the floor of any list that keeps seq and body"},
		{name: "body only", list: "body", semantics: "the floor of any list that keeps the bodies"},
		{name: "shipped, jsonb in binary", list: shipped, binaryJSONB: true, semantics: "full; binary jsonb adds a version byte per body"},
		{name: "shipped without body", list: "seq, kind, at, author, epoch, coalesce(octet_length(raw), 0), coalesce(actor, ''), coalesce(actor_via, ''), body_version",
			semantics: "not full: the driver feeds each body (replay.go:99 window.Append, :106 index, :107 decoded)"},
		{name: "driver-written bodies as md5", list: "seq, kind, at, author, epoch, case when author = 'driver' then decode(md5(body::text), 'hex') else convert_to(body::text, 'UTF8') end, coalesce(octet_length(raw), 0), coalesce(actor, ''), coalesce(actor_via, ''), body_version",
			semantics: "not full: the driver would feed its own copy of each body it wrote, a catchUp change"},
	}
	type measured struct {
		bytes  int64
		lens   [][]int
		values [][][]byte
		names  []string
	}
	run := func(p diagProjection) (measured, error) {
		var m measured
		sql := "select " + p.list + " from events where session_id = $1 and seq >= $2 and seq <= $3 order by seq"
		var args []any
		if p.binaryJSONB {
			// A type the map does not name is read as text, so name each type of the shipped list: int8,
			// int4 and timestamptz in binary, as pgx reads them by default, and jsonb in binary too.
			args = append(args, pgx.QueryResultFormatsByOID{20: 1, 23: 1, 25: 0, 1184: 1, 3802: 1})
		}
		args = append(args, sid, lo, hi)
		before := received.Load()
		rows, err := conn.Query(ctx, sql, args...)
		if err != nil {
			return m, err
		}
		for rows.Next() {
			var lens []int
			var values [][]byte
			for _, v := range rows.RawValues() {
				if v == nil {
					lens = append(lens, -1)
				} else {
					lens = append(lens, len(v))
				}
				values = append(values, bytes.Clone(v))
			}
			m.lens = append(m.lens, lens)
			m.values = append(m.values, values)
		}
		for _, f := range rows.FieldDescriptions() {
			m.names = append(m.names, f.Name)
		}
		rows.Close()
		m.bytes = received.Load() - before
		return m, rows.Err()
	}
	var out []string
	var shippedBytes int64 = -1
	var shippedValues [][][]byte
	for _, p := range projections {
		if _, err := run(p); err != nil {
			t.Errorf("projections: %s: prepare run: %v", p.name, err)
			continue
		}
		m, err := run(p)
		if err != nil {
			t.Errorf("projections: %s: measured run: %v", p.name, err)
			continue
		}
		computed := int64(5 + 6 + 5 + len(fmt.Sprintf("SELECT %d", len(m.lens))) + 1)
		var rowBytes []int64
		for _, lens := range m.lens {
			row := int64(7)
			for _, l := range lens {
				row += 4 + int64(max(l, 0))
			}
			rowBytes = append(rowBytes, row)
			computed += row
		}
		describe := int64(7)
		for _, name := range m.names {
			describe += int64(len(name) + 1 + 18)
		}
		if p.name == "shipped" {
			shippedBytes, shippedValues = m.bytes, m.values
			if m.bytes != r.bytes {
				t.Errorf("projections: control: the shipped list read %d bytes on rows %d to %d; the driver's Range read %d inside the window", m.bytes, lo, hi, r.bytes)
			}
		}
		if shippedBytes < 0 {
			t.Errorf("projections: the shipped list must run first")
			return out
		}
		projected := window - shippedBytes + m.bytes
		out = append(out, fmt.Sprintf("%q: Range answer %d bytes by the proxy (%d computed: BindComplete 5, DataRows %v, CommandComplete, ReadyForQuery 6); saves %d against shipped; clean window %d against the budget %d (at or under: %v); columns %v with value lengths %v (-1 is NULL); RowDescription %d bytes if sent; semantics: %s",
			p.name, m.bytes, computed, rowBytes, shippedBytes-m.bytes, projected, budget, projected <= budget, m.names, m.lens, describe, p.semantics))
	}
	for i, values := range shippedValues {
		if len(values) < 6 {
			continue
		}
		body := values[5]
		var buf bytes.Buffer
		compact := -1
		if err := json.Compact(&buf, body); err == nil {
			compact = buf.Len()
		}
		out = append(out, fmt.Sprintf("shipped row %d (seq %d): body %d bytes; %d as compact JSON, %d fewer (PostgreSQL prints jsonb with a space after each colon and comma and has no compact form): %s",
			i, r.seqs[min(i, len(r.seqs)-1)], len(body), compact, len(body)-compact, body))
	}
	return out
}

// TestToolStartWireDiagnostic runs the clean case first, and takes its fixed part (the window less
// the digits of every transaction ID inside it) as the base of the other cases: the injected
// faults, the rollover and the widened Range. After all cases it compares the widened Range with
// the clean run: the same requests and statements, exactly one more DataRow, and a window that
// moved by that DataRow's bytes over the base.
func TestToolStartWireDiagnostic(t *testing.T) {
	results := map[string]diagResult{}
	for _, mode := range []string{"clean", "extra_query", "rollover", "widened_range"} {
		var base int64
		if mode != "clean" {
			c, ok := results["clean"]
			if !ok {
				t.Fatalf("the clean case did not finish, so %s has no base", mode)
			}
			base = c.fixed
		}
		t.Run(mode, func(t *testing.T) { results[mode] = wireDiag(t, mode, base) })
	}
	wide, wideDone := results["widened_range"]
	clean, cleanDone := results["clean"]
	if !wideDone || !cleanDone {
		t.Fatalf("widened_range finished: %v; clean finished: %v; both must finish to be compared", wideDone, cleanDone)
	}
	extra := int64(-1)
	if len(wide.rows) == 1 {
		extra = wide.rows[0]
	}
	t.Logf("widened_range against clean: requests %d and %d; statements %d and %d; DataRows %d and %d; window %d and %d bytes (raw difference %d); over the %d-plus-digits base %d and %d; driver Ranges %+v and %+v; extra DataRow %d bytes; log calls [%s] and [%s]",
		wide.counts.requests, clean.counts.requests, wide.counts.statements, clean.counts.statements, wide.counts.dataRows, clean.counts.dataRows,
		wide.bytes, clean.bytes, wide.bytes-clean.bytes, clean.fixed, wide.bytes-wide.want, clean.bytes-clean.want, wide.ranges, clean.ranges, extra,
		strings.Join(wide.calls, ", "), strings.Join(clean.calls, ", "))
	if wide.counts.requests != clean.counts.requests || wide.counts.statements != clean.counts.statements {
		t.Errorf("widened_range made %d requests and %d statements in the window; the clean run made %d and %d", wide.counts.requests, wide.counts.statements, clean.counts.requests, clean.counts.statements)
	}
	if !slices.Equal(wide.calls, clean.calls) {
		t.Errorf("widened_range made log calls [%s]; the clean run made [%s]", strings.Join(wide.calls, ", "), strings.Join(clean.calls, ", "))
	}
	if wide.counts.dataRows != clean.counts.dataRows+1 || len(wide.rows) != 1 || len(clean.rows) != 0 {
		t.Errorf("widened_range read %d DataRows, %d of them the row before the Range's from; the clean run read %d and %d; want exactly one more, that row", wide.counts.dataRows, len(wide.rows), clean.counts.dataRows, len(clean.rows))
	}
	if moved := (wide.bytes - wide.want) - (clean.bytes - clean.want); moved != extra {
		t.Errorf("the proxy counted %d bytes more over the base with the widened Range; the extra DataRow is %d", moved, extra)
	}
	if wide.counts.bytes != wide.bytes || clean.counts.bytes != clean.bytes {
		t.Errorf("the tape holds %d and %d bytes in the windows; the proxy counted %d and %d", wide.counts.bytes, clean.counts.bytes, wide.bytes, clean.bytes)
	}
}

func wireDiag(t *testing.T, mode string, base int64) diagResult {
	r := newRig(t, rigOptions{})
	ctx := testwait.Context(t)
	tape := &wireTape{}
	testdb.WireTap = tape.tap
	proxy, received := testdb.Counted(t, r.dsn)
	testdb.WireTap = nil
	oneConnection := func() *sessionlog.PG {
		u, err := url.Parse(proxy)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("pool_max_conns", "1")
		u.RawQuery = q.Encode()
		l, err := sessionlog.Open(ctx, u.String(), sessionlog.Config{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(l.Close)
		return l
	}
	driverLog, executorLog := oneConnection(), oneConnection()
	direct, err := pgxpool.New(ctx, r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(direct.Close)
	w := &startWindow{received: received}
	injected := &diagInjected{bytes: map[string]int64{}, what: map[string][]string{}, ranges: map[string][]diagRange{}, stacks: map[string][]string{}}
	var burnedFrom, burnedTo string
	var burn func(context.Context) error
	if mode == "rollover" {
		burn = func(ctx context.Context) error {
			next := func() (uint64, string, error) {
				var v string
				if err := direct.QueryRow(ctx, "select pg_current_xact_id()::text").Scan(&v); err != nil {
					return 0, "", err
				}
				n, err := strconv.ParseUint(v, 10, 64)
				return n, v, err
			}
			n, v, err := next()
			if err != nil {
				return err
			}
			burnedFrom = v
			p := uint64(10)
			for p <= n+2 {
				p *= 10
			}
			for n < p-2 {
				if n, v, err = next(); err != nil {
					return err
				}
			}
			burnedTo = v
			return nil
		}
	}
	if err := r.exec.Close(); err != nil {
		t.Fatal(err)
	}
	r.execCfg.Log = diagExecutorLog{
		executorWindowLog: executorWindowLog{Log: executorLog, log: executorLog, w: w},
		extra:             mode == "extra_query",
		received:          received,
		injected:          injected,
		burn:              burn,
		burned:            &sync.Once{},
	}
	r.openExecutor()
	r.registerExecutor("http://127.0.0.1:1", "token")
	r.agent("coder", "You code.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if n := len(req.results()); n < 2 {
			return calls(toolCall{fmt.Sprintf("call_%d", n), "bash", `{"command":"true"}`}), nil
		}
		return say("done"), nil
	}
	r.start("wire-driver", func(c *Config) {
		c.Log = diagDriverLog{
			driverWindowLog: driverWindowLog{Log: driverLog, direct: r.log, w: w},
			widen:           mode == "widened_range",
			received:        received,
			injected:        injected,
		}
		c.Renew, c.Stop = 10*time.Second, 20*time.Second
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "run true twice")
	if end := decode[event.TurnEnded](t, r.await(sid, "turn 1 to end", turnEnded(1))); end.Code != event.CodeDone {
		t.Fatalf("turn 1 ended %s, want done", end.Code)
	}
	windows := w.windows()
	if len(windows) != 2 {
		t.Fatalf("windows: %+v; want one for each of the two steps; log: %v", windows, kinds(r.events(sid)))
	}
	got := windows[1]
	for _, line := range tape.report(got.from, got.from+got.bytes) {
		t.Log(line)
	}
	xidRows := tape.diagXidRows(got.from, got.from+got.bytes)
	var xids []string
	digits := 0
	for _, x := range xidRows {
		xids = append(xids, x.value)
		digits += len(x.value)
	}
	if adjacent := tape.diagXids(got.from, got.from+got.bytes); len(adjacent) > 0 && !slices.Equal(adjacent, xids) {
		t.Errorf("%s: the transaction IDs right after CommandComplete BEGIN are %v; the statement-paired finder read %v", mode, adjacent, xids)
	}
	fixed := got.bytes - int64(digits)
	want := base + int64(digits)
	if mode == "clean" {
		want = got.bytes
	}
	t.Logf("%s: xid digits: window %d bytes = fixed part %d + the %d digits of %v; the fixed part before any option was %d (%+d)",
		mode, got.bytes, fixed, digits, xids, diagBaseBytes, fixed-diagBaseBytes)
	for _, x := range xidRows {
		t.Logf("%s: xid digits: %q (%d digits) in conn %d request %d (%s): the last of %d columns of a %d-byte DataRow",
			mode, x.value, len(x.value), x.conn, x.request, x.owner, x.columns, x.row)
	}
	inj, what := injected.of(got.call)
	var rowXid string
	if err := direct.QueryRow(ctx, `select (div(pg_snapshot_xmax(pg_current_snapshot())::text::numeric, 4294967296) * 4294967296 + xmin::text::numeric)::text
  from events where session_id = $1 and seq = $2`, sid, got.seq).Scan(&rowXid); err != nil {
		t.Fatal(err)
	}
	shipping := int64(startWindowBytes + len(rowXid))
	t.Logf("%s: shipping assertion, unchanged: %d bytes in log calls [%s]; it wants %d (%d and the %d digits of transaction %s) in [driver Range, executor Write]; equal=%v",
		mode, got.bytes, strings.Join(got.calls, ", "), shipping, startWindowBytes, len(rowXid), rowXid, got.bytes == shipping)
	t.Logf("%s: diagnostic: window %d bytes; %d + digits of transactions %v (%d) = %d; difference %d; injected %d bytes %v; burned transaction IDs from %q to %q; first window %d bytes",
		mode, got.bytes, want-int64(digits), xids, digits, want, got.bytes-want, inj, what, burnedFrom, burnedTo, windows[0].bytes)
	counts := tape.diagCount(got.from, got.from+got.bytes)
	ranges := injected.rangesOf(got.call)
	var rows []int64
	if len(ranges) > 0 {
		rows = tape.diagEventRows(got.from, got.from+got.bytes, ranges[0].from-1)
	}
	t.Logf("%s: counts: window %d bytes by the proxy, %d by the tape; %d requests, %d statements, %d DataRows, %d async; driver Ranges %+v; DataRows of the row before the first Range's from: %v bytes",
		mode, got.bytes, counts.bytes, counts.requests, counts.statements, counts.dataRows, counts.async, ranges, rows)
	if len(xids) != 3 || xids[2] != rowXid {
		t.Fatalf("%s: the window's write transactions returned %v; want three, the last the tool_started row's %s", mode, xids, rowXid)
	}
	switch mode {
	case "extra_query":
		if inj == 0 {
			t.Errorf("%s: the injected fault read no bytes inside the window", mode)
		}
		if got.bytes == want {
			t.Errorf("%s: the diagnostic comparison did not fire: %d bytes", mode, got.bytes)
		}
		if got.bytes-want != inj {
			t.Errorf("%s: the count moved by %d bytes, but the injected fault read %d", mode, got.bytes-want, inj)
		}
	case "widened_range":
		if len(ranges) != 1 || len(ranges[0].dropped) != 1 || ranges[0].dropped[0] != ranges[0].from-1 {
			t.Errorf("widened_range: driver Ranges in the window %+v; want one, widened by the one row before its from, that row dropped", ranges)
		}
		if len(rows) != 1 {
			t.Errorf("widened_range: the window holds %d DataRows of the dropped row (%v bytes); want exactly one", len(rows), rows)
		} else if got.bytes-want != rows[0] {
			t.Errorf("widened_range: the count moved by %d bytes, but the extra DataRow is %d", got.bytes-want, rows[0])
		}
		if got.bytes == want {
			t.Errorf("widened_range: the diagnostic comparison did not fire: %d bytes", got.bytes)
		}
		if inj != 0 {
			t.Errorf("widened_range: an injected call read %d bytes %v; want none beside the widened Range", inj, what)
		}
	case "clean", "rollover":
		if inj != 0 || got.bytes != want {
			t.Errorf("%s: window %d bytes, want %d (injected %d)", mode, got.bytes, want, inj)
		}
		if mode == "rollover" && len(xids[0]) == len(xids[1]) && len(xids[1]) == len(xids[2]) {
			t.Errorf("rollover: the window's transaction IDs %v did not cross a power of ten (burned from %q to %q)", xids, burnedFrom, burnedTo)
		}
	}
	if mode == "clean" {
		for _, line := range tape.diagBreakdown(got.from, got.from+got.bytes) {
			t.Logf("clean: breakdown: %s", line)
		}
		for _, line := range tape.diagRangeColumns(got.from, got.from+got.bytes) {
			t.Logf("clean: columns: %s", line)
		}
		for _, line := range injected.stackOf(got.call) {
			t.Logf("clean: driver Range stack: %s", line)
		}
		if len(ranges) == 1 {
			for _, line := range diagProjections(t, ctx, r.dsn, sid, ranges[0], got.bytes, shipping) {
				t.Logf("clean: projection: %s", line)
			}
		} else {
			t.Errorf("clean: want one driver Range in the window for the projections, got %+v", ranges)
		}
	}
	return diagResult{bytes: got.bytes, want: want, fixed: fixed, calls: got.calls, counts: counts, ranges: ranges, rows: rows}
}
