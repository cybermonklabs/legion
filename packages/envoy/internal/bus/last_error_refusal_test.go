//go:build testhooks

package bus

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASendHearsARefusalInItsConnectionsLastErrorOnlyWhileItIsArmed(t *testing.T) {
	t.Parallel()
	type readAfterFlush func(before connState)
	for _, row := range []struct {
		name  string
		steps func(t *testing.T, conn *nats.Conn, p *openPublish, flushed readAfterFlush)
		heard bool
	}{
		{"its own, refused after the send armed", func(t *testing.T, conn *nats.Conn, p *openPublish, flushed readAfterFlush) {
			p.arm()
			before := observe(conn)
			drawRefusal(t, conn, hiddenSubject)
			flushed(before)
		}, true},
		{"its own, refused before the send armed", func(t *testing.T, conn *nats.Conn, p *openPublish, flushed readAfterFlush) {
			before := observe(conn)
			drawRefusal(t, conn, hiddenSubject)
			flushed(before)
		}, false},
		{"its own, refused after a flush showed the server took the send", func(t *testing.T, conn *nats.Conn, p *openPublish, flushed readAfterFlush) {
			p.arm()
			before := observe(conn)
			flushed(before)
			drawRefusal(t, conn, hiddenSubject)
			flushed(before)
		}, false},
		{"another subject's, refused after the send armed", func(t *testing.T, conn *nats.Conn, p *openPublish, flushed readAfterFlush) {
			p.arm()
			before := observe(conn)
			drawRefusal(t, conn, hidingSubject)
			flushed(before)
		}, false},
		{"its own, refused once the send closed", func(t *testing.T, conn *nats.Conn, p *openPublish, flushed readAfterFlush) {
			p.arm()
			p.close()
			before := observe(conn)
			drawRefusal(t, conn, hiddenSubject)
			flushed(before)
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn := connectRefused(t, refusingGrant()).Connection()
			holdErrors(t, conn)
			p := openPublishOn(conn, subjectIs(hiddenSubject))
			defer p.close()
			ctx := withOpenPublish(testwait.Context(t), p)
			row.steps(t, conn, p, func(before connState) {
				t.Helper()
				if err := confirmPublished(ctx, conn, hiddenSubject, before); errors.Is(err, ErrPublishDenied) {
					t.Fatalf("the flush read after the send answered %v, a denial from the connection's last error, which can hold another send's refusal", err)
				}
			})
			uncertain := p.uncertain()
			if heard := uncertain != nil; heard != row.heard {
				t.Fatalf("the send heard %v from the connection's last error, want heard=%t", uncertain, row.heard)
			}
			if uncertain != nil && (!errors.Is(uncertain, ErrPublishUncertain) || errors.Is(uncertain, ErrPublishDenied) || !errors.Is(uncertain, ErrPublishUnconfirmed)) {
				t.Fatalf("the heard refusal is %v, want ErrPublishUncertain, which is ErrPublishUnconfirmed and never ErrPublishDenied", uncertain)
			}
		})
	}
}

type gapSend struct {
	grant    *testnats.NkeyGrant
	client   *Client
	conn     *nats.Conn
	subject  string
	received chan *nats.Msg
	reached  chan struct{}
	resume   func()
}

func newGapSend(t *testing.T, subject string) *gapSend {
	t.Helper()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, "_INBOX.>")
	client, err := Connect([]string{grant.URL}, answered(t, WithEnvironment(testnats.SeedOnly(seed)))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	holdErrors(t, conn)
	s := &gapSend{grant: grant, client: client, conn: conn, subject: subject, received: make(chan *nats.Msg, 8), reached: make(chan struct{})}
	var sends atomic.Int32
	if _, err := conn.Subscribe(subject, func(msg *nats.Msg) {
		if sends.Add(1) > 1 && msg.Reply != "" {
			_ = msg.Respond([]byte("answered the second send"))
		}
		s.received <- msg
	}); err != nil {
		t.Fatalf("answer %s: %v", subject, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the answer of %s: %v", subject, err)
	}
	resumed := make(chan struct{})
	s.resume = sync.OnceFunc(func() { close(resumed) })
	t.Cleanup(s.resume)
	gap := sync.OnceFunc(func() {
		close(s.reached)
		<-resumed
	})
	before := func(sent string) {
		if sent == subject {
			gap()
		}
	}
	client.beforeArm.Store(&before)
	return s
}

func (s *gapSend) refuseInTheGap(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the send to read its connection's last error and stop before it arms", s.reached)
	drawRefusal(t, s.conn, s.subject)
	s.grant.Grant(t, "_INBOX.>", s.subject)
	if s.client.Connection() != s.conn || s.conn.Stats().Reconnects != 0 {
		t.Fatal("the grant came with a new connection, so the earlier refusal is not on the send's connection and the row proves nothing")
	}
	s.resume()
}

func TestARefusalRecordedBeforeASendsPublishIsNeverItsDenial(t *testing.T) {
	t.Parallel()
	t.Run("a core publish", func(t *testing.T) {
		t.Parallel()
		s := newGapSend(t, "gap.published")
		ctx := testwait.Context(t)
		answered := make(chan error, 1)
		go func() {
			answered <- s.client.PublishCoreContext(ctx, s.subject, contracts.Envelope{Topic: s.subject, Source: "test"})
		}()
		s.refuseInTheGap(t)
		err := testwait.Receive(t, "the core publish to end", answered)
		if !errors.Is(err, ErrPublishUncertain) || errors.Is(err, ErrPublishDenied) {
			t.Fatalf("the core publish answered %v, want ErrPublishUncertain and no ErrPublishDenied: the refusal recorded before its publish can be another send's", err)
		}
		testwait.Receive(t, "the server to take the core publish", s.received)
	})
	t.Run("a request that is safe to send twice", func(t *testing.T) {
		t.Parallel()
		s := newGapSend(t, "gap.asked")
		closed := ownConnOf(s.client)
		ctx := testwait.Context(t)
		answered := make(chan lateAnswer, 1)
		go func() {
			reply, err := s.client.requestConfirmedMsg(ctx, &nats.Msg{Subject: s.subject, Header: nats.Header{nats.MsgIdHdr: []string{"gap-asked"}}})
			answered <- lateAnswer{reply: reply, err: err}
		}()
		s.refuseInTheGap(t)
		got := testwait.Receive(t, "the request to end", answered)
		if got.err != nil || got.reply == nil || string(got.reply.Data) != "answered the second send" {
			t.Fatalf("the request answered %v, %v, want the reply to its second send: the refusal recorded before its publish can be another send's", got.reply, got.err)
		}
		testwait.Receive(t, "the server to take the request's first send", s.received)
		testwait.Receive(t, "the server to take the request's second send", s.received)
		requireAlone(t, closed, s.conn, "the request")
	})
}
