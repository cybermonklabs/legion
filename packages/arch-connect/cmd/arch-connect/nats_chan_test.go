package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func natsRowSubscribedAt(t *testing.T, rows []row, expr string) row {
	t.Helper()
	var found []row
	for _, r := range rows {
		if r.Kind == "nats" && strings.Contains(r.Join.Detail, "the subscription is made at ") && strings.Contains(r.Join.Detail, "("+expr+")") {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want one NATS row subscribed at %s, got %d: %+v", expr, len(found), found)
	}
	return found[0]
}

// A channel subscription's messages are read where its channel is received, also through an
// unexported method that returns the channel and in each case of a select. The audit reader
// subscribes $JS.EVENT.ADVISORY.API into link.events (auditreader/reader.go:338); link.messages
// returns the field (link.go:141), and Reader.Run receives from it at reader.go:136 and :139, and
// readWaiting at :415. Only the NATS server sends that subject, so the row runs from those
// receives to the server. The line does not end at the ChanSubscribe, which reads nothing. A channel that an exported method returns has callers the trace cannot
// list, so its reader stays open; a server-sent subscription whose reader is open gets no server
// end.
func TestNATSChannelReaderIsTheReceiveThroughAReturningMethod(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"context"

	"github.com/nats-io/nats.go"
)

const auditSubject = "$JS.EVENT.ADVISORY.API"

type link struct {
	conn   *nats.Conn
	events chan *nats.Msg
	sub    *nats.Subscription
}

func dial(conn *nats.Conn) *link { return &link{conn: conn, events: make(chan *nats.Msg, 8)} }

func (l *link) messages() <-chan *nats.Msg {
	if l == nil {
		return nil
	}
	return l.events
}

type Reader struct {
	current, next, pending *link
	seen                   int
}

func (r *Reader) Accept(conn *nats.Conn) error {
	r.pending = dial(conn)
	var err error
	r.pending.sub, err = r.pending.conn.ChanSubscribe(auditSubject, r.pending.events)
	return err
}

func (r *Reader) read(l *link, msg *nats.Msg) { r.seen++ }

func (r *Reader) Run(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case msg := <-r.current.messages():
			r.read(r.current, msg)
		case msg := <-r.next.messages():
			r.read(r.next, msg)
		}
	}
}

func (r *Reader) readWaiting(l *link) {
	for range len(l.messages()) {
		r.read(l, <-l.messages())
	}
}

func (r *Reader) Lose(l *link) { r.readWaiting(l) }

type Open struct {
	conn *nats.Conn
	ch   chan *nats.Msg
}

func (o *Open) Messages() <-chan *nats.Msg { return o.ch }

func (o *Open) Listen() {
	o.ch = make(chan *nats.Msg)
	o.conn.ChanSubscribe("fixture.open", o.ch)
}

func Unread(nc *nats.Conn, ch chan *nats.Msg) { nc.ChanSubscribe("$SYS.REQ.USER.AUTH", ch) }
`)
	rows := natsRows(w)
	r := natsRowSubscribedAt(t, rows, `r.pending.conn.ChanSubscribe(auditSubject, r.pending.events)`)
	if got, _ := json.Marshal(r.To); string(got) != `{"thing":"nats"}` {
		t.Fatalf("to %s, want the NATS server", got)
	}
	var from []string
	for _, e := range r.From {
		from = append(from, e.Expr+" in "+e.Symbol[strings.LastIndex(e.Symbol, ".")+1:])
	}
	want := []string{"<-r.current.messages() in Run", "<-r.next.messages() in Run", "<-l.messages() in readWaiting"}
	if !slices.Equal(from, want) {
		t.Fatalf("readers %q, want the three receives %q", from, want)
	}
	if !strings.Contains(r.Via[0].How, "returned by (*example.org/fixture.link).messages") {
		t.Fatalf("the how must cite the method that returns the channel: %s", r.Via[0].How)
	}
	if _, joined := natsRowAt(t, rows, `o.conn.ChanSubscribe("fixture.open", o.ch)`).To.([]end); joined {
		t.Fatal("a channel an exported method returns must keep its reader open")
	}
	unread := natsRowAt(t, rows, `nc.ChanSubscribe("$SYS.REQ.USER.AUTH", ch)`)
	if open, ok := unread.To.(openEnd); !ok || !strings.Contains(open.Reason, "only the NATS server sends this subject, and the code that reads the subscription's messages is not resolved") {
		t.Fatalf("a server-sent subscription with no reader must stay open, got %+v", unread.To)
	}
}
