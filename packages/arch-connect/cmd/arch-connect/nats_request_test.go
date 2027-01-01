package main

import (
	"strings"
	"testing"
)

// PublishRequest names a reply inbox, so it is a request, and it waits where its caller reads that
// inbox after it: agentstream's requestControl (agentstream.go:218) subscribes the inbox with
// ChanSubscribe and blocks on the channel at :222. A session pull's request (session_pull.go:269)
// returns at once; a callback elsewhere reads its inbox, so it does not wait. A request to the
// JetStream API waits for the server's answer, as any request does, a RequestWithContext to
// $JS.API.CONSUMER.NAMES included.
func TestNATSPublishRequestIsARequestThatWaitsWhereItsInboxIsRead(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"context"
	"time"

	"github.com/nats-io/nats.go"
)

func control(ctx context.Context, nc *nats.Conn, body []byte) ([]byte, error) {
	reply := nats.NewInbox()
	replies := make(chan *nats.Msg, 1)
	sub, err := nc.ChanSubscribe(reply, replies)
	if err != nil {
		return nil, err
	}
	defer sub.Unsubscribe()
	if err := nc.PublishRequest("fixture.control", reply, body); err != nil {
		return nil, err
	}
	select {
	case answer := <-replies:
		return answer.Data, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func syncControl(nc *nats.Conn) {
	reply := nats.NewInbox()
	sub, _ := nc.SubscribeSync(reply)
	nc.PublishRequest("fixture.sync", reply, nil)
	sub.NextMsg(time.Second)
}

type pull struct {
	nc    *nats.Conn
	inbox string
}

func start(p *pull) { p.nc.Subscribe(p.inbox, func(*nats.Msg) {}) }

func next(p *pull) error {
	return p.nc.PublishRequest("$JS.API.CONSUMER.MSG.NEXT.FIXTURE.puller", p.inbox, nil)
}

func early(nc *nats.Conn) {
	reply := nats.NewInbox()
	replies := make(chan *nats.Msg, 1)
	nc.ChanSubscribe(reply, replies)
	<-replies
	nc.PublishRequest("fixture.early", reply, nil)
}

func names(ctx context.Context, nc *nats.Conn) {
	nc.RequestWithContext(ctx, "$JS.API.CONSUMER.NAMES.FIXTURE", nil)
}
`)
	rows := natsRows(w)
	for expr, wantWaits := range map[string]bool{
		`nc.PublishRequest("fixture.control", reply, body)`:                             true,
		`nc.PublishRequest("fixture.sync", reply, nil)`:                                 true,
		`p.nc.PublishRequest("$JS.API.CONSUMER.MSG.NEXT.FIXTURE.puller", p.inbox, nil)`: false,
		`nc.PublishRequest("fixture.early", reply, nil)`:                                false,
		`nc.RequestWithContext(ctx, "$JS.API.CONSUMER.NAMES.FIXTURE", nil)`:             true,
	} {
		r := natsRowAt(t, rows, expr)
		if len(r.Via) != 1 {
			t.Fatalf("%s: want one via, got %+v", expr, r.Via)
		}
		v := r.Via[0]
		if v.Role != "request" || v.Waits != wantWaits {
			t.Errorf("%s: role %q waits %v, want a request that waits=%v: %s", expr, v.Role, v.Waits, wantWaits, v.How)
		}
		if strings.Contains(expr, "PublishRequest") {
			want := "the caller does not wait here for the reply"
			if wantWaits {
				want = "the caller waits for the reply"
			}
			if !strings.Contains(v.How, want) {
				t.Errorf("%s: the how must say %q: %s", expr, want, v.How)
			}
		}
	}
}

// natscensus subscribes its reply inbox, keeps the subscription for a deferred Unsubscribe, sends
// PublishRequest, and reads the answers in reader.listen (census.go:423-431): the caller waits.
// So the call at census.go:428 waits. A callee that does not read the
// subscription does not make the caller wait.
func TestNATSPublishRequestWaitsWhereACalleeReadsItsSubscription(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"time"

	"github.com/nats-io/nats.go"
)

func Census(nc *nats.Conn) {
	inbox := nc.NewInbox()
	sub, err := nc.SubscribeSync(inbox)
	if err != nil {
		return
	}
	defer func() { _ = sub.Unsubscribe() }()
	nc.PublishRequest("fixture.census", inbox, nil)
	listen(sub)
}

func listen(sub *nats.Subscription) {
	for {
		if _, err := sub.NextMsg(time.Second); err != nil {
			return
		}
	}
}

func Unread(nc *nats.Conn) {
	inbox := nc.NewInbox()
	sub, _ := nc.SubscribeSync(inbox)
	defer func() { _ = sub.Unsubscribe() }()
	nc.PublishRequest("fixture.unread", inbox, nil)
	keep(sub)
}

func keep(sub *nats.Subscription) { _ = sub.Subject }
`)
	rows := natsRows(w)
	for expr, wantWaits := range map[string]bool{
		`nc.PublishRequest("fixture.census", inbox, nil)`: true,
		`nc.PublishRequest("fixture.unread", inbox, nil)`: false,
	} {
		v := natsRowAt(t, rows, expr).Via[0]
		if v.Role != "request" || v.Waits != wantWaits {
			t.Errorf("%s: role %q waits %v, want a request that waits=%v: %s", expr, v.Role, v.Waits, wantWaits, v.How)
		}
	}
}
