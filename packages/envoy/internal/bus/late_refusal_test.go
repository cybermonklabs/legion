//go:build testhooks

package bus

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lateRefusalRig is a client whose connection has an earlier refusal of subject that the client has
// not handled yet: the server refused a publish to subject, and the rig holds the report of that
// refusal back from the client until release.
type lateRefusalRig struct {
	grant   *testnats.NkeyGrant
	hold    *testnats.ReplyHold
	client  *Client
	subject string
	release func()
	handled <-chan error
}

func newLateRefusalRig(t *testing.T, subject string) *lateRefusalRig {
	t.Helper()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, "_INBOX.>")
	hold := testnats.StartReplyHold(t, grant.URL)
	client, err := Connect([]string{hold.URL()}, WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	release, handled := holdErrors(t, conn)
	if err := conn.Publish(subject, nil); err != nil {
		t.Fatalf("publish the earlier message to %s: %v", subject, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the earlier message to %s: %v", subject, err)
	}
	if refused, ok := RefusedPublishSubject(conn.LastError()); !ok || refused != subject {
		t.Fatalf("the connection's last error is %v, want the server's refusal of the earlier message to %s", conn.LastError(), subject)
	}
	return &lateRefusalRig{grant: grant, hold: hold, client: client, subject: subject, release: release, handled: handled}
}

// permit lets the connection's user publish to the rig's subject from now on, on the same connection.
func (r *lateRefusalRig) permit(t *testing.T) {
	t.Helper()
	conn := r.client.Connection()
	r.grant.Grant(t, "_INBOX.>", r.subject)
	if r.client.Connection() != conn || conn.Stats().Reconnects != 0 {
		t.Fatal("the grant came with a new connection, so the earlier refusal is not on the connection of the send and the test proves nothing")
	}
}

// deliver gives the earlier refusal's report to the client and waits until the client has handled it.
func (r *lateRefusalRig) deliver(t *testing.T) {
	t.Helper()
	r.release()
	for {
		got := testwait.Receive(t, "the client to handle the earlier refusal of "+r.subject, r.handled)
		if refused, ok := RefusedPublishSubject(got); ok && refused == r.subject {
			return
		}
	}
}

func (r *lateRefusalRig) refusals() int {
	refused := 0
	for line := range strings.SplitSeq(r.grant.Log(), "\n") {
		if strings.Contains(line, "Publish Violation") && strings.Contains(line, r.subject) {
			refused++
		}
	}
	return refused
}

type lateAnswer struct {
	reply *nats.Msg
	err   error
}

func (r *lateRefusalRig) request(t *testing.T) <-chan lateAnswer {
	t.Helper()
	answered := make(chan lateAnswer, 1)
	ctx := testwait.Context(t)
	go func() {
		reply, err := r.client.requestConfirmed(ctx, r.subject, nil)
		answered <- lateAnswer{reply: reply, err: err}
	}()
	return answered
}

// TestAnEarlierRefusalReportedBeforeASendsPublishDoesNotStopIt gives the client the report of an earlier
// refusal of a request's subject after the request began and before its publish went to nats.go. That
// refusal cannot be the request's, so the request still goes out and gets its own definite answer: the
// server's reply where the grant permits the subject, and the refusal of its own send where the grant
// refuses it.
func TestAnEarlierRefusalReportedBeforeASendsPublishDoesNotStopIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		permits bool
	}{
		{"the grant permits the send", true},
		{"the grant refuses the send", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newLateRefusalRig(t, jsAPI("STREAM.INFO", "ENVOY_LATE_REFUSAL"))
			if row.permits {
				r.permit(t)
			}
			stopped := make(chan error, 1)
			var once sync.Once
			before := func(requestCtx context.Context) {
				once.Do(func() {
					r.deliver(t)
					stopped <- context.Cause(requestCtx)
				})
			}
			r.client.beforeConfirmedPublish.Store(&before)
			got := testwait.Receive(t, "the request's answer", r.request(t))
			r.client.beforeConfirmedPublish.Store(nil)
			if cause := testwait.Receive(t, "the request to reach its publish", stopped); cause != nil {
				t.Errorf("the earlier refusal's report stopped the request before its publish: %v", cause)
			}
			if row.permits {
				if got.err != nil || got.reply == nil || !strings.Contains(string(got.reply.Data), "stream_info_response") {
					t.Fatalf("the permitted request answered %v, %v, want the server's reply: the earlier refusal is not its own", got.reply, got.err)
				}
				return
			}
			if !errors.Is(got.err, ErrPublishDenied) || !strings.Contains(got.err.Error(), r.subject) {
				t.Fatalf("the refused request answered %v, want ErrPublishDenied naming %s", got.err, r.subject)
			}
			if refused := r.refusals(); refused != 3 {
				t.Fatalf("the server refused %d publishes to %s, want 3: the earlier one, the request's send, and its second send on a connection of its own:\n%s", refused, r.subject, r.grant.Log())
			}
		})
	}
}

// TestALaterSendDoesNotTakeAnEarlierRefusalReportedWhileItIsOpen gives the client the report of an
// earlier refusal of a send's subject after the send's publish went out and before its reply. The
// grant permits the send, so the earlier refusal is not its own. A JetStream read through nats.go,
// whose publish the bus does not see, hears the refusal and reads again on a connection of its own,
// which gets the server's answer. A request with no message id whose flush showed that the server took
// its publish gets its reply, or at most an uncertain outcome. Neither is denied.
func TestALaterSendDoesNotTakeAnEarlierRefusalReportedWhileItIsOpen(t *testing.T) {
	t.Parallel()
	t.Run("a read that is safe to send twice", func(t *testing.T) {
		t.Parallel()
		const stream = "ENVOY_LATE_REFUSAL"
		r := newLateRefusalRig(t, jsAPI("STREAM.INFO", stream))
		r.permit(t)
		held := r.hold.Hold(r.subject)
		answered := make(chan error, 1)
		ctx := testwait.Context(t)
		go func() {
			_, err := r.client.JS().StreamInfo(stream, nats.Context(ctx))
			answered <- err
		}()
		testwait.Receive(t, "the hold to withhold the server's reply to the read", held.Withheld())
		r.hold.Release()
		r.deliver(t)
		err := testwait.Receive(t, "the read's answer", answered)
		if !errors.Is(err, nats.ErrStreamNotFound) || errors.Is(err, ErrPublishDenied) || errors.Is(err, ErrPublishUncertain) {
			t.Fatalf("the permitted read answered %v, want the server's answer that %s does not exist, from its second send: the earlier refusal is not its own", err, stream)
		}
	})
	t.Run("a request with no message id", func(t *testing.T) {
		t.Parallel()
		r := newLateRefusalRig(t, "late.refusal.asked")
		r.permit(t)
		reached, respond := make(chan struct{}), make(chan struct{})
		reach := sync.OnceFunc(func() { close(reached) })
		if _, err := r.client.Connection().Subscribe(r.subject, func(msg *nats.Msg) {
			reach()
			<-respond
			_ = msg.Respond([]byte("answered"))
		}); err != nil {
			t.Fatalf("answer %s: %v", r.subject, err)
		}
		answered := r.request(t)
		testwait.Receive(t, "the request to reach its responder", reached)
		r.deliver(t)
		close(respond)
		got := testwait.Receive(t, "the request's answer", answered)
		if errors.Is(got.err, ErrPublishDenied) {
			t.Fatalf("the permitted request answered %v, the earlier refusal, which is not its own", got.err)
		}
		if got.err == nil {
			if got.reply == nil || string(got.reply.Data) != "answered" {
				t.Fatalf("the permitted request answered %v, want the responder's reply", got.reply)
			}
			return
		}
		if !errors.Is(got.err, ErrPublishUncertain) {
			t.Fatalf("the permitted request answered %v, want the responder's reply or ErrPublishUncertain", got.err)
		}
	})
}
