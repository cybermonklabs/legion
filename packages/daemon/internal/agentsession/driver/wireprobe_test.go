//go:build linux

package driver

// This file is a probe, never merged: it lists the PostgreSQL messages TestToolStartWireBudget
// counts in its window, so the count can be attributed message by message and field by field.

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"sync"
)

type wireChunk struct {
	conn     int
	toClient bool
	at       int64
	b        []byte
}

// wireTape keeps every chunk the counting proxy passes, in the order each connection passed it.
type wireTape struct {
	mu     sync.Mutex
	chunks []wireChunk
}

func (w *wireTape) tap(conn int, toClient bool, at int64, b []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.chunks = append(w.chunks, wireChunk{conn: conn, toClient: toClient, at: at, b: bytes.Clone(b)})
}

type wireMsg struct {
	at   int64
	typ  byte
	body []byte
}

// wireSize is the bytes a message takes on the wire: its type byte, its length and its body.
func wireSize(m wireMsg) int64 {
	if m.typ == '!' {
		return 1
	}
	return int64(5 + len(m.body))
}

func (w *wireTape) conns() []int {
	w.mu.Lock()
	defer w.mu.Unlock()
	var ids []int
	for _, c := range w.chunks {
		if !slices.Contains(ids, c.conn) {
			ids = append(ids, c.conn)
		}
	}
	slices.Sort(ids)
	return ids
}

// stream splits one direction of one connection into protocol messages. A server message's at is
// the server byte count at its first byte; a client message's is the count when its chunk passed.
func (w *wireTape) stream(conn int, toClient bool) ([]wireMsg, string) {
	w.mu.Lock()
	var buf []byte
	var ats []int64
	for _, c := range w.chunks {
		if c.conn != conn || c.toClient != toClient {
			continue
		}
		for i := range c.b {
			if toClient {
				ats = append(ats, c.at+int64(i))
			} else {
				ats = append(ats, c.at)
			}
		}
		buf = append(buf, c.b...)
	}
	w.mu.Unlock()
	var msgs []wireMsg
	i := 0
	if toClient {
		// A refused SSL or GSS request is answered with the one byte N, before authentication.
		for i < len(buf) && i < 2 && buf[i] == 'N' {
			msgs = append(msgs, wireMsg{at: ats[i], typ: '!', body: buf[i : i+1]})
			i++
		}
		if i < len(buf) && buf[i] == 'S' {
			return msgs, "the server accepted TLS, so the rest cannot be read"
		}
	} else {
		for i+8 <= len(buf) {
			l := int(binary.BigEndian.Uint32(buf[i:]))
			code := binary.BigEndian.Uint32(buf[i+4:])
			if l < 8 || i+l > len(buf) || (code != 80877103 && code != 80877104 && code>>16 != 3) {
				break
			}
			msgs = append(msgs, wireMsg{at: ats[i], typ: 0, body: buf[i+4 : i+l]})
			i += l
			if code>>16 == 3 {
				break
			}
		}
	}
	for i+5 <= len(buf) {
		l := int(binary.BigEndian.Uint32(buf[i+1:]))
		if l < 4 || i+1+l > len(buf) {
			return msgs, fmt.Sprintf("a message of type %q at byte %d runs past the %d bytes read", buf[i], i, len(buf))
		}
		msgs = append(msgs, wireMsg{at: ats[i], typ: buf[i], body: buf[i+5 : i+1+l]})
		i += 1 + l
	}
	if i != len(buf) {
		return msgs, fmt.Sprintf("%d trailing bytes", len(buf)-i)
	}
	return msgs, ""
}

func wireCString(b []byte) (string, []byte) {
	n := bytes.IndexByte(b, 0)
	if n < 0 {
		return string(b), nil
	}
	return string(b[:n]), b[n+1:]
}

func wireClip(b []byte, n int) string {
	if len(b) > n {
		return fmt.Sprintf("%q...(%d bytes)", b[:n], len(b))
	}
	return fmt.Sprintf("%q", b)
}

func describeServerMsg(m wireMsg) string {
	b := m.body
	switch m.typ {
	case '!':
		return "SSL or GSS refusal"
	case 'R':
		if len(b) >= 4 {
			return fmt.Sprintf("Authentication %d", binary.BigEndian.Uint32(b))
		}
	case 'S':
		name, rest := wireCString(b)
		value, _ := wireCString(rest)
		return "ParameterStatus " + name + "=" + value
	case 'K':
		return "BackendKeyData"
	case 'T':
		if len(b) < 2 {
			break
		}
		n := int(binary.BigEndian.Uint16(b))
		rest := b[2:]
		names := make([]string, 0, n)
		for range n {
			var name string
			name, rest = wireCString(rest)
			names = append(names, name)
			if len(rest) < 18 {
				break
			}
			rest = rest[18:]
		}
		return "RowDescription [" + strings.Join(names, ", ") + "]"
	case 'D':
		if len(b) < 2 {
			break
		}
		n := int(binary.BigEndian.Uint16(b))
		rest := b[2:]
		vals := make([]string, 0, n)
		for k := 0; k < n && len(rest) >= 4; k++ {
			l := int(int32(binary.BigEndian.Uint32(rest)))
			rest = rest[4:]
			if l < 0 {
				vals = append(vals, "NULL")
				continue
			}
			if l > len(rest) {
				break
			}
			vals = append(vals, fmt.Sprintf("(%d) %s", l, wireClip(rest[:l], 400)))
			rest = rest[l:]
		}
		return fmt.Sprintf("DataRow %d columns: %s", n, strings.Join(vals, " | "))
	case 'C':
		tag, _ := wireCString(b)
		return "CommandComplete " + tag
	case 'Z':
		return "ReadyForQuery " + string(b)
	case '1':
		return "ParseComplete"
	case '2':
		return "BindComplete"
	case '3':
		return "CloseComplete"
	case 'n':
		return "NoData"
	case 's':
		return "PortalSuspended"
	case 'I':
		return "EmptyQueryResponse"
	case 't':
		if len(b) >= 2 {
			return fmt.Sprintf("ParameterDescription %d parameters", binary.BigEndian.Uint16(b))
		}
	case 'A':
		if len(b) >= 4 {
			channel, rest := wireCString(b[4:])
			payload, _ := wireCString(rest)
			return fmt.Sprintf("NotificationResponse channel %q payload %s", channel, wireClip([]byte(payload), 400))
		}
	case 'E', 'N':
		var fields []string
		rest := b
		for len(rest) > 0 && rest[0] != 0 {
			code := rest[0]
			var value string
			value, rest = wireCString(rest[1:])
			fields = append(fields, fmt.Sprintf("%c=%s", code, wireClip([]byte(value), 200)))
		}
		if m.typ == 'E' {
			return "ErrorResponse " + strings.Join(fields, " ")
		}
		return "NoticeResponse " + strings.Join(fields, " ")
	}
	return fmt.Sprintf("message %q of %d bytes", m.typ, len(b))
}

func describeClientMsg(m wireMsg, stmts map[string]string) string {
	b := m.body
	switch m.typ {
	case 0:
		if len(b) >= 4 && binary.BigEndian.Uint32(b)>>16 == 3 {
			var params []string
			rest := b[4:]
			for len(rest) > 0 && rest[0] != 0 {
				var k, v string
				k, rest = wireCString(rest)
				v, rest = wireCString(rest)
				params = append(params, k+"="+v)
			}
			return "Startup " + strings.Join(params, " ")
		}
		return "SSL or GSS request"
	case 'p':
		return "Password"
	case 'Q':
		q, _ := wireCString(b)
		return "Query " + wireClip([]byte(q), 300)
	case 'P':
		name, rest := wireCString(b)
		q, _ := wireCString(rest)
		stmts[name] = q
		return fmt.Sprintf("Parse %q %s", name, wireClip([]byte(q), 300))
	case 'B':
		portal, rest := wireCString(b)
		stmt, rest := wireCString(rest)
		desc := fmt.Sprintf("Bind portal %q statement %q (%s)", portal, stmt, wireClip([]byte(stmts[stmt]), 160))
		if len(rest) < 2 {
			return desc
		}
		nf := int(binary.BigEndian.Uint16(rest))
		rest = rest[2:]
		if len(rest) < 2*nf+2 {
			return desc
		}
		rest = rest[2*nf:]
		np := int(binary.BigEndian.Uint16(rest))
		rest = rest[2:]
		var vals []string
		for k := 0; k < np && len(rest) >= 4; k++ {
			l := int(int32(binary.BigEndian.Uint32(rest)))
			rest = rest[4:]
			if l < 0 {
				vals = append(vals, "NULL")
				continue
			}
			if l > len(rest) {
				break
			}
			vals = append(vals, wireClip(rest[:l], 48))
			rest = rest[l:]
		}
		return desc + " params " + strings.Join(vals, ", ")
	case 'E':
		portal, _ := wireCString(b)
		return fmt.Sprintf("Execute %q", portal)
	case 'D':
		if len(b) > 0 {
			name, _ := wireCString(b[1:])
			return fmt.Sprintf("Describe %c %q", b[0], name)
		}
	case 'C':
		if len(b) > 0 {
			name, _ := wireCString(b[1:])
			return fmt.Sprintf("Close %c %q", b[0], name)
		}
	case 'S':
		return "Sync"
	case 'H':
		return "Flush"
	case 'X':
		return "Terminate"
	}
	return fmt.Sprintf("message %q of %d bytes", m.typ, len(b))
}

type wireRequest struct {
	lines []string
}

// report lists, per connection, each request and the server messages that answer it, for every
// answer with a message that starts in [from, to): the bytes TestToolStartWireBudget counts.
// Messages marked * are inside the window.
func (w *wireTape) report(from, to int64) []string {
	var out []string
	var total int64
	in := func(m wireMsg) bool { return m.at >= from && m.at < to }
	for _, conn := range w.conns() {
		clientMsgs, clientNote := w.stream(conn, false)
		serverMsgs, serverNote := w.stream(conn, true)
		stmts := map[string]string{}
		// Each Startup, Sync or simple Query is answered by one ReadyForQuery, in order.
		var requests []wireRequest
		var pending []string
		var first []string
		for _, m := range clientMsgs {
			d := describeClientMsg(m, stmts)
			if m.typ == 'p' {
				if len(requests) > 0 {
					requests[len(requests)-1].lines = append(requests[len(requests)-1].lines, d)
				}
				continue
			}
			if len(first) < 6 && (m.typ == 'Q' || m.typ == 'P') {
				first = append(first, d)
			}
			pending = append(pending, d)
			if m.typ == 'S' || m.typ == 'Q' || (m.typ == 0 && len(m.body) >= 4 && binary.BigEndian.Uint32(m.body)>>16 == 3) {
				requests = append(requests, wireRequest{lines: pending})
				pending = nil
			}
		}
		k := 0
		var cycle []wireMsg
		var connTotal int64
		for _, m := range serverMsgs {
			if m.typ == 'A' {
				if in(m) {
					out = append(out, fmt.Sprintf("conn %d async, %d bytes: %s", conn, wireSize(m), describeServerMsg(m)))
					connTotal += wireSize(m)
				}
				continue
			}
			cycle = append(cycle, m)
			if m.typ != 'Z' {
				continue
			}
			var req wireRequest
			if k < len(requests) {
				req = requests[k]
			}
			k++
			var bytesIn int64
			for _, c := range cycle {
				if in(c) {
					bytesIn += wireSize(c)
				}
			}
			if bytesIn > 0 {
				connTotal += bytesIn
				out = append(out, fmt.Sprintf("conn %d request %d: %d bytes in the window", conn, k, bytesIn))
				for _, l := range req.lines {
					out = append(out, "      -> "+l)
				}
				for _, c := range cycle {
					mark := " "
					if in(c) {
						mark = "*"
					}
					out = append(out, fmt.Sprintf("    %s <- %4d %s", mark, wireSize(c), describeServerMsg(c)))
				}
			}
			cycle = nil
		}
		for _, c := range cycle {
			if in(c) {
				connTotal += wireSize(c)
				out = append(out, fmt.Sprintf("conn %d unanswered, %d bytes: %s", conn, wireSize(c), describeServerMsg(c)))
			}
		}
		total += connTotal
		out = append(out, fmt.Sprintf("conn %d: %d bytes in the window; %d requests, %d answered; first statements: %s; client note %q; server note %q",
			conn, connTotal, len(requests), k, strings.Join(first, " / "), clientNote, serverNote))
	}
	out = append(out, fmt.Sprintf("all connections: %d bytes in messages that start in [%d, %d)", total, from, to))
	return out
}
