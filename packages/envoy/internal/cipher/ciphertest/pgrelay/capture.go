package pgrelay

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
)

const maxCaptureFrameLength = 64 << 20

var forbiddenCaptureParams = map[string]bool{
	"host":                 true,
	"hostaddr":             true,
	"port":                 true,
	"dbname":               true,
	"database":             true,
	"service":              true,
	"sslrootcert":          true,
	"sslcert":              true,
	"sslkey":               true,
	"sslpassword":          true,
	"sslsni":               true,
	"sslnegotiation":       true,
	"target_session_attrs": true,
	"gssencmode":           true,
	"krbsrvname":           true,
	"channel_binding":      true,
}

// CaptureConfig validates both the literal URL and pgx's effective connection
// config. owned is the disposable database created by the caller, not an
// arbitrary opt-out. Errors deliberately never include the URL or pgx's
// credential-bearing error.
func CaptureConfig(raw, owned string) (*pgx.ConnConfig, error) {
	refuse := func() (*pgx.ConnConfig, error) {
		return nil, errors.New("pgrelay: capture requires the owned literal loopback database and explicit sslmode=disable")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || owned == "" || u.Path != "/"+owned || strings.Contains(u.Host, ",") {
		return refuse()
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return refuse()
	}
	sslModeSeen := 0
	for k, vals := range q {
		lower := strings.ToLower(k)
		if forbiddenCaptureParams[lower] {
			return refuse()
		}
		if lower == "sslmode" {
			if k != "sslmode" || len(vals) != 1 || vals[0] != "disable" {
				return refuse()
			}
			sslModeSeen++
		}
	}
	if sslModeSeen != 1 {
		return refuse()
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || !ip.IsLoopback() {
		return refuse()
	}
	expectedPort := uint16(5432)
	if p := u.Port(); p != "" {
		parsed, err := strconv.ParseUint(p, 10, 16)
		if err != nil || parsed == 0 {
			return refuse()
		}
		expectedPort = uint16(parsed)
	}
	cfg, err := pgx.ParseConfig(raw)
	if err != nil || cfg.Database != owned || cfg.TLSConfig != nil || len(cfg.Fallbacks) != 0 || cfg.Host != u.Hostname() || cfg.Port != expectedPort {
		return refuse()
	}
	if effective := net.ParseIP(cfg.Host); effective == nil || !effective.IsLoopback() {
		return refuse()
	}
	return cfg, nil
}

// StartCapture uses the ordinary relay and fault machinery, adding SQL capture
// only on this explicitly opted-in path. Start retains its io.Copy client path.
func StartCapture(t testing.TB, raw, owned string) (*Relay, error) {
	t.Helper()
	cfg, err := CaptureConfig(raw, owned)
	if err != nil {
		return nil, err
	}
	return start(t, net.JoinHostPort(cfg.Host, portString(cfg.Port)), &captureLedger{database: owned}), nil
}

func portString(p uint16) string {
	return strconv.FormatUint(uint64(p), 10)
}

// Frame contains framing and association only. Authentication, password, and
// backend secret messages are never retained. Seq orders both directions on all
// connections under the relay mutex.
type Frame struct {
	Seq        uint64
	Connection uint64
	PID        uint32
	Direction  string
	Kind       byte
}

type CaptureIssue struct {
	Seq        uint64
	Connection uint64
	Reason     string
}

type Cancellation struct {
	Seq        uint64
	Connection uint64
	PID        uint32
}

type Field struct {
	Name   string
	OID    uint32
	Format int16
}

type Result struct {
	Fields    []Field
	Rows      [][][]byte
	Tag       string
	Empty     bool
	Suspended bool
}

type Execution struct {
	ID               uint64
	Connection       uint64
	PID              uint32
	Transaction      uint64
	Cycle            uint64
	Start            uint64
	End              uint64
	Ready            uint64
	Status           byte
	SQL              string
	Statement        string
	Portal           string
	Simple           bool
	OIDs             []uint32
	ParameterFormats []int16
	Parameters       [][]byte
	ResultFormats    []int16
	Results          []Result
	ErrorCode        string
	Skipped          bool
	Seal             string
}

// ConnectionEnd dates a closed socket in the same relay sequence as executions.
// An unfinished operation on a socket closed before a window cannot overlap it.
type ConnectionEnd struct {
	Connection uint64
	Seq        uint64
}

type Capture struct {
	Version           int
	Through           uint64
	At                time.Time
	Frames            []Frame
	Executions        []Execution
	Issues            []CaptureIssue
	Cancellations     []Cancellation
	ClosedConnections []ConnectionEnd
	WindowStart       uint64
	WindowEnd         uint64
}

type captureLedger struct {
	database       string
	seq            uint64
	nextConnection uint64
	frames         []Frame
	executions     []*Execution
	issues         []CaptureIssue
	cancellations  []Cancellation
	closed         []ConnectionEnd
}

type descriptor struct {
	sql    string
	oids   []uint32
	fields []Field
}

type portalDescriptor struct {
	statement *descriptor
	name      string
	formats   []int16
	params    [][]byte
	results   []int16
	fields    []Field
}

type protocolRequest struct {
	kind      byte
	cycle     uint64
	name      string
	target    byte
	statement *descriptor
	portal    *portalDescriptor
	execution *Execution
}

type connectionLedger struct {
	id              uint64
	cycle           uint64
	tx              uint64
	nextTx          uint64
	statements      map[string]*descriptor
	portals         map[string]*portalDescriptor
	queue           []*protocolRequest
	cycleExecutions []*Execution
	closed          bool
}

func newConnectionLedger(id uint64) *connectionLedger {
	return &connectionLedger{
		id:         id,
		cycle:      1,
		statements: map[string]*descriptor{},
		portals:    map[string]*portalDescriptor{},
	}
}

// EvidenceSeal computes an integrity checksum over a completed execution,
// including every parameter and result byte. It detects accidental or external
// tampering with captured records.
func (e Execution) EvidenceSeal() string {
	e.Seal = ""
	raw, _ := json.Marshal(e)
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

// Snapshot returns a deep, immutable copy of the capture ledger, including
// nested byte slices. On an ordinary Start relay (no capture opted in), it
// returns the zero Capture.
func (r *Relay) Snapshot() Capture {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.capture == nil {
		return Capture{}
	}
	l := r.capture
	result := Capture{
		Version:           1,
		Through:           l.seq,
		At:                time.Now().UTC(),
		Frames:            l.frames,
		Issues:            l.issues,
		Cancellations:     l.cancellations,
		ClosedConnections: l.closed,
	}
	for _, e := range l.executions {
		result.Executions = append(result.Executions, *e)
	}
	raw, _ := json.Marshal(result)
	var out Capture
	_ = json.Unmarshal(raw, &out)
	return out
}

func (l *captureLedger) frame(c *relayConn, dir string, kind byte) uint64 {
	l.seq++
	l.frames = append(l.frames, Frame{
		Seq:        l.seq,
		Connection: c.ledger.id,
		PID:        c.pid,
		Direction:  dir,
		Kind:       kind,
	})
	return l.seq
}

func (r *Relay) recordCaptureIssue(c *relayConn, reason string) {
	if r.capture == nil {
		return
	}
	r.mu.Lock()
	r.capture.invalid(c, reason)
	r.mu.Unlock()
}

func (l *captureLedger) invalid(c *relayConn, reason string) {
	l.seq++
	l.issues = append(l.issues, CaptureIssue{
		Seq:        l.seq,
		Connection: c.ledger.id,
		Reason:     reason,
	})
}

func (l *captureLedger) cancel(c *relayConn, pid uint32) {
	l.seq++
	l.cancellations = append(l.cancellations, Cancellation{
		Seq:        l.seq,
		Connection: c.ledger.id,
		PID:        pid,
	})
}

func (l *captureLedger) disconnected(c *relayConn) {
	if c.ledger.closed {
		return
	}
	c.ledger.closed = true
	l.seq++
	l.closed = append(l.closed, ConnectionEnd{Connection: c.ledger.id, Seq: l.seq})
	if len(c.ledger.queue) != 0 || len(c.ledger.cycleExecutions) != 0 {
		l.invalid(c, "connection ended with incomplete protocol operations")
	}
}

func cloneBytes(in [][]byte) [][]byte {
	out := make([][]byte, len(in))
	for i, b := range in {
		out[i] = bytes.Clone(b)
	}
	return out
}

func cloneFields(in []pgproto3.FieldDescription) []Field {
	out := make([]Field, len(in))
	for i, f := range in {
		out[i] = Field{Name: string(f.Name), OID: f.DataTypeOID, Format: f.Format}
	}
	return out
}

func (r *Relay) forwardCapturedClient(c *relayConn, in *bufio.Reader) {
	for {
		var header [5]byte
		if _, err := io.ReadFull(in, header[:]); err != nil {
			return
		}
		n := binary.BigEndian.Uint32(header[1:])
		if n < 4 || n > maxCaptureFrameLength {
			r.recordCaptureIssue(c, "invalid client frame length")
			return
		}
		body := make([]byte, n-4)
		if _, err := io.ReadFull(in, body); err != nil {
			r.recordCaptureIssue(c, "truncated client frame")
			return
		}
		r.mu.Lock()
		r.capture.client(c, header[0], body)
		r.mu.Unlock()
		if _, err := c.server.Write(header[:]); err != nil {
			return
		}
		if _, err := c.server.Write(body); err != nil {
			return
		}
	}
}

func (l *captureLedger) client(c *relayConn, kind byte, body []byte) {
	// PasswordMessage includes SASL/GSS exchanges; never retain even framing.
	if kind == 'p' {
		return
	}
	seq := l.frame(c, "client", kind)
	s := c.ledger
	bad := func() { l.invalid(c, "undecodable client protocol message") }
	switch kind {
	case 'P':
		var m pgproto3.Parse
		if m.Decode(body) != nil {
			bad()
			return
		}
		d := &descriptor{sql: m.Query, oids: append([]uint32(nil), m.ParameterOIDs...)}
		if c.matchStatement != nil && c.cutStatement == nil && c.cutExecution == nil && c.matchStatement(m.Query) {
			c.cutStatement = d
		}
		// Replacement takes effect only on ParseComplete; queued Bind can refer to it.
		s.queue = append(s.queue, &protocolRequest{kind: kind, name: m.Name, statement: d})
	case 'B':
		var m pgproto3.Bind
		if m.Decode(body) != nil {
			bad()
			return
		}
		d := s.statements[m.PreparedStatement]
		for i := len(s.queue) - 1; i >= 0; i-- {
			q := s.queue[i]
			if q.kind == 'C' && q.target == 'S' && q.name == m.PreparedStatement {
				d = nil
				break
			}
			if q.kind == 'P' && q.name == m.PreparedStatement {
				d = q.statement
				break
			}
		}
		if d == nil {
			l.invalid(c, "Bind refers to an unknown statement")
		}
		p := &portalDescriptor{
			statement: d,
			name:      m.PreparedStatement,
			formats:   append([]int16(nil), m.ParameterFormatCodes...),
			params:    cloneBytes(m.Parameters),
			results:   append([]int16(nil), m.ResultFormatCodes...),
		}
		s.queue = append(s.queue, &protocolRequest{kind: kind, name: m.DestinationPortal, portal: p})
	case 'D':
		var m pgproto3.Describe
		if m.Decode(body) != nil {
			bad()
			return
		}
		s.queue = append(s.queue, &protocolRequest{kind: kind, name: m.Name, target: m.ObjectType})
	case 'C':
		var m pgproto3.Close
		if m.Decode(body) != nil {
			bad()
			return
		}
		s.queue = append(s.queue, &protocolRequest{kind: kind, name: m.Name, target: m.ObjectType})
	case 'E':
		var m pgproto3.Execute
		if m.Decode(body) != nil {
			bad()
			return
		}
		p := s.portals[m.Portal]
		for i := len(s.queue) - 1; i >= 0; i-- {
			q := s.queue[i]
			if q.kind == 'C' && q.target == 'P' && q.name == m.Portal {
				p = nil
				break
			}
			if q.kind == 'B' && q.name == m.Portal {
				p = q.portal
				break
			}
		}
		e := &Execution{
			ID:         seq,
			Connection: s.id,
			PID:        c.pid,
			Cycle:      s.cycle,
			Start:      seq,
			Portal:     m.Portal,
		}
		if p == nil || p.statement == nil {
			l.invalid(c, "Execute refers to an unknown portal")
		} else {
			e.SQL = p.statement.sql
			e.Statement = p.name
			e.OIDs = append([]uint32(nil), p.statement.oids...)
			e.Parameters = cloneBytes(p.params)
			e.ParameterFormats = append([]int16(nil), p.formats...)
			e.ResultFormats = append([]int16(nil), p.results...)
			if c.matchStatement != nil && c.cutExecution == nil &&
				(c.cutStatement == p.statement || c.cutStatement == nil && c.matchStatement(p.statement.sql)) {
				c.cutExecution = e
			}
		}
		l.executions = append(l.executions, e)
		s.cycleExecutions = append(s.cycleExecutions, e)
		s.queue = append(s.queue, &protocolRequest{kind: kind, portal: p, execution: e})
	case 'Q':
		var m pgproto3.Query
		if m.Decode(body) != nil {
			bad()
			return
		}
		e := &Execution{
			ID:         seq,
			Connection: s.id,
			PID:        c.pid,
			Cycle:      s.cycle,
			Start:      seq,
			SQL:        m.String,
			Simple:     true,
		}
		if c.matchStatement != nil && c.cutStatement == nil && c.cutExecution == nil && c.matchStatement(m.String) {
			c.cutExecution = e
		}
		l.executions = append(l.executions, e)
		s.cycleExecutions = append(s.cycleExecutions, e)
		s.queue = append(s.queue, &protocolRequest{kind: kind, cycle: s.cycle, execution: e})
		s.cycle++
	case 'S':
		s.queue = append(s.queue, &protocolRequest{kind: kind, cycle: s.cycle})
		s.cycle++
	case 'H', 'X':
		// Flush and Terminate have no server response.
	default:
		l.invalid(c, "unsupported client protocol message")
	}
}

func (l *captureLedger) server(c *relayConn, kind byte, body []byte) {
	// Never retain auth frames or BackendKeyData secret; ordinary core tracks PID.
	if kind == 'R' || kind == 'K' {
		return
	}
	seq := l.frame(c, "server", kind)
	s := c.ledger
	// Asynchronous status/notice/notification messages do not consume queue entries.
	if kind == 'S' || kind == 'N' || kind == 'A' {
		return
	}
	if kind == 'Z' {
		var m pgproto3.ReadyForQuery
		if m.Decode(body) != nil {
			l.invalid(c, "undecodable ReadyForQuery")
			return
		}
		var cycle uint64
		if len(s.queue) > 0 {
			found := false
			for len(s.queue) > 0 {
				q := s.queue[0]
				s.queue = s.queue[1:]
				if q.kind == 'S' || q.kind == 'Q' {
					cycle = q.cycle
					found = true
					break
				}
				if q.execution != nil {
					q.execution.Skipped = true
				}
				l.invalid(c, "operation skipped at ReadyForQuery")
			}
			if !found {
				l.invalid(c, "ReadyForQuery has no matching Sync or Query")
			}
		} else if len(s.cycleExecutions) > 0 {
			l.invalid(c, "ReadyForQuery lost its protocol cycle")
		}
		remaining := s.cycleExecutions[:0]
		for _, e := range s.cycleExecutions {
			if e.Cycle == cycle {
				e.Ready = seq
				e.Status = m.TxStatus
				if e.PID == 0 && c.pid != 0 {
					e.PID = c.pid
				}
				if e.Transaction == 0 {
					l.transaction(s, e)
				}
				e.Seal = e.EvidenceSeal()
			} else {
				remaining = append(remaining, e)
			}
		}
		s.cycleExecutions = remaining
		if m.TxStatus == 'I' {
			s.tx = 0
			s.portals = map[string]*portalDescriptor{}
		} else if m.TxStatus != 'T' && m.TxStatus != 'E' {
			l.invalid(c, "unknown ReadyForQuery transaction status")
		}
		return
	}
	if len(s.queue) == 0 {
		l.invalid(c, "server response has no queued operation")
		return
	}
	q := s.queue[0]
	pop := func() { s.queue = s.queue[1:] }
	bad := func() { l.invalid(c, "server response does not match queued operation") }
	switch kind {
	case '1':
		if q.kind != 'P' {
			bad()
			return
		}
		s.statements[q.name] = q.statement
		pop()
	case '2':
		if q.kind != 'B' {
			bad()
			return
		}
		s.portals[q.name] = q.portal
		pop()
	case '3':
		if q.kind != 'C' {
			bad()
			return
		}
		if q.target == 'S' {
			delete(s.statements, q.name)
		} else {
			delete(s.portals, q.name)
		}
		pop()
	case 't':
		var m pgproto3.ParameterDescription
		if q.kind != 'D' || q.target != 'S' || m.Decode(body) != nil {
			bad()
			return
		}
		d := s.statements[q.name]
		if d == nil {
			bad()
			return
		}
		d.oids = append([]uint32(nil), m.ParameterOIDs...)
	case 'T', 'n':
		var fields []Field
		if kind == 'T' {
			var m pgproto3.RowDescription
			if m.Decode(body) != nil {
				bad()
				return
			}
			fields = cloneFields(m.Fields)
		}
		if q.kind == 'D' {
			if q.target == 'S' {
				d := s.statements[q.name]
				if d == nil {
					bad()
					return
				}
				d.fields = fields
			} else {
				p := s.portals[q.name]
				if p == nil {
					bad()
					return
				}
				p.fields = fields
			}
			pop()
			return
		}
		if q.execution == nil {
			bad()
			return
		}
		q.execution.Results = append(q.execution.Results, Result{Fields: fields})
	case 'D':
		if q.execution == nil {
			bad()
			return
		}
		var m pgproto3.DataRow
		if m.Decode(body) != nil {
			bad()
			return
		}
		result := l.result(c, q)
		if result == nil {
			return
		}
		result.Rows = append(result.Rows, cloneBytes(m.Values))
	case 'C', 'I', 's':
		if q.execution == nil {
			bad()
			return
		}
		e := q.execution
		l.transaction(s, e)
		result := l.result(c, q)
		if result == nil {
			return
		}
		switch kind {
		case 'C':
			var m pgproto3.CommandComplete
			if m.Decode(body) != nil {
				bad()
				return
			}
			result.Tag = string(m.CommandTag)
		case 'I':
			result.Empty = true
		case 's':
			result.Suspended = true
		}
		e.End = seq
		if q.kind != 'Q' {
			pop()
		}
	case 'E':
		var m pgproto3.ErrorResponse
		if m.Decode(body) != nil {
			bad()
			return
		}
		// SQLSTATE is sufficient evidence; error message text can hold credentials.
		if q.execution != nil {
			if q.portal != nil && q.portal.statement != nil {
				q.execution.OIDs = append([]uint32(nil), q.portal.statement.oids...)
			}
			q.execution.ErrorCode = m.Code
			q.execution.End = seq
			l.transaction(s, q.execution)
		} else {
			l.invalid(c, "Parse Bind or Describe failed")
		}
		if q.kind != 'Q' {
			pop()
		}
	default:
		l.invalid(c, "unsupported server protocol message")
	}
}

func (l *captureLedger) transaction(s *connectionLedger, e *Execution) {
	if s.tx == 0 {
		s.nextTx++
		s.tx = s.nextTx
	}
	e.Transaction = s.tx
}

func (l *captureLedger) result(c *relayConn, q *protocolRequest) *Result {
	e := q.execution
	if q.portal != nil && q.portal.statement != nil {
		e.OIDs = append([]uint32(nil), q.portal.statement.oids...)
	}
	if len(e.Results) == 0 || e.Results[len(e.Results)-1].Tag != "" || e.Results[len(e.Results)-1].Empty {
		var fields []Field
		if q.portal != nil {
			fields = q.portal.fields
			if fields == nil && q.portal.statement != nil {
				fields = append([]Field(nil), q.portal.statement.fields...)
				for i := range fields {
					f, ok := Format(q.portal.results, i, len(fields))
					if !ok {
						l.invalid(c, "invalid result format vector")
						return nil
					}
					fields[i].Format = f
				}
			}
		}
		e.Results = append(e.Results, Result{Fields: fields})
	}
	return &e.Results[len(e.Results)-1]
}

// Format expands PostgreSQL's zero, one, or N element format-code vector.
func Format(formats []int16, index, count int) (int16, bool) {
	var f int16
	switch len(formats) {
	case 0:
	case 1:
		f = formats[0]
	default:
		if len(formats) != count || index >= count {
			return 0, false
		}
		f = formats[index]
	}
	return f, f == 0 || f == 1
}

// Window requires two sealed, completed in-band nonce SELECTs. It keeps every
// execution intersecting either boundary, with only frames inside the window.
// The consumer can then distinguish incomplete page evidence from background
// operations without losing the latter's SQL or associating it with another call.
func (c Capture) Window(begin, end string) (Capture, error) {
	frames := make(map[uint64]Frame, len(c.Frames))
	for _, f := range c.Frames {
		if _, duplicate := frames[f.Seq]; duplicate {
			return Capture{}, errors.New("duplicate capture frame sequence")
		}
		frames[f.Seq] = f
	}
	delimiterValid := func(x Execution) bool {
		start, startOK := frames[x.Start]
		finish, finishOK := frames[x.End]
		ready, readyOK := frames[x.Ready]
		clientKind := byte('E')
		if x.Simple {
			clientKind = 'Q'
		}
		return x.ID == x.Start && x.Start > 0 && x.End > x.Start &&
			x.Ready > x.End && x.Ready <= c.Through && x.Status == 'I' &&
			x.PID != 0 && x.Connection != 0 && x.Transaction != 0 &&
			!x.Skipped && x.ErrorCode == "" && x.Seal != "" && x.Seal == x.EvidenceSeal() &&
			startOK && finishOK && readyOK &&
			start.Direction == "client" && start.Kind == clientKind &&
			finish.Direction == "server" && finish.Kind == 'C' &&
			ready.Direction == "server" && ready.Kind == 'Z' &&
			start.Connection == x.Connection && finish.Connection == x.Connection && ready.Connection == x.Connection &&
			start.PID == x.PID && finish.PID == x.PID && ready.PID == x.PID &&
			len(x.Results) == 1 && x.Results[0].Tag == "SELECT 1"
	}
	var lo, hi uint64
	var b, e int
	for _, x := range c.Executions {
		if x.SQL == begin {
			b++
			if !delimiterValid(x) {
				return Capture{}, errors.New("invalid begin nonce evidence")
			}
			lo = x.Ready
		}
		if x.SQL == end {
			e++
			if !delimiterValid(x) {
				return Capture{}, errors.New("invalid end nonce evidence")
			}
			hi = x.Start
		}
	}
	if c.Version != 1 || b != 1 || e != 1 || lo == 0 || hi <= lo {
		return Capture{}, errors.New("missing or mismatched completed nonce window")
	}
	closed := make(map[uint64]uint64, len(c.ClosedConnections))
	for _, connection := range c.ClosedConnections {
		closed[connection.Connection] = connection.Seq
	}
	out := Capture{
		Version: c.Version, Through: c.Through, At: c.At,
		WindowStart: lo, WindowEnd: hi, ClosedConnections: c.ClosedConnections,
	}
	for _, f := range c.Frames {
		if f.Seq > lo && f.Seq < hi {
			out.Frames = append(out.Frames, f)
		}
	}
	for _, x := range c.Executions {
		if x.Start >= hi {
			continue
		}
		if x.Ready > lo {
			out.Executions = append(out.Executions, x)
		} else if x.Ready == 0 && (closed[x.Connection] == 0 || closed[x.Connection] > lo) {
			out.Executions = append(out.Executions, x)
		}
	}
	for _, issue := range c.Issues {
		keep := issue.Seq > lo && issue.Seq < hi
		if !keep {
			for _, execution := range out.Executions {
				if execution.Connection == issue.Connection && execution.Start <= issue.Seq &&
					(execution.Ready == 0 || issue.Seq <= execution.Ready) {
					keep = true
					break
				}
			}
		}
		if keep {
			out.Issues = append(out.Issues, issue)
		}
	}
	for _, cancellation := range c.Cancellations {
		if cancellation.Seq > lo && cancellation.Seq < hi {
			out.Cancellations = append(out.Cancellations, cancellation)
		}
	}
	raw, _ := json.Marshal(out)
	var snapshot Capture
	_ = json.Unmarshal(raw, &snapshot)
	return snapshot, nil
}

// EqualBytes preserves SQL NULL separately from an empty non-null value.
func EqualBytes(a, b []byte) bool {
	return (a == nil) == (b == nil) && bytes.Equal(a, b)
}
