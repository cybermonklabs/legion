package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const overlapRounds = 100

type overlapRig struct {
	grant  *testnats.NkeyGrant
	client *Client
}

func newOverlapRig(t *testing.T, allow ...string) overlapRig {
	t.Helper()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, append(allow, "_INBOX.>")...)
	client, err := Connect([]string{grant.URL}, WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	return overlapRig{grant: grant, client: client}
}

func (r overlapRig) answers(t *testing.T, subject string) {
	t.Helper()
	if _, err := r.client.Connection().Subscribe(subject, func(msg *nats.Msg) { _ = msg.Respond([]byte("answered " + msg.Subject)) }); err != nil {
		t.Fatalf("answer %s: %v", subject, err)
	}
}

func (r overlapRig) atOnce(t *testing.T, asks ...func(context.Context) error) {
	t.Helper()
	ctx := testwait.Context(t)
	for range overlapRounds {
		answers := make([]error, len(asks))
		var all sync.WaitGroup
		for i, ask := range asks {
			all.Go(func() { answers[i] = ask(ctx) })
		}
		all.Wait()
		if err := errors.Join(answers...); err != nil {
			t.Fatal(err)
		}
	}
}

func (r overlapRig) confirmed(ctx context.Context, subject string) (*nats.Msg, error) {
	return r.client.requestConfirmed(ctx, subject, nil)
}

func (r overlapRig) core(ctx context.Context, subject string) (*nats.Msg, error) {
	return r.client.RequestCore(ctx, subject, r.client.Connection().NewInbox(), nil)
}

func (r overlapRig) onConn(ctx context.Context, subject string) (*nats.Msg, error) {
	return RequestConfirmedOnConn(ctx, r.client.Connection(), subject, nil)
}

func (r overlapRig) forward(ctx context.Context, subject string) (*nats.Msg, error) {
	pending, err := r.client.StartRequestStoredWithin(ctx, subject, contracts.Envelope{EventID: subject, Source: "test", Topic: subject}, subject, Keep{})
	if err != nil {
		return nil, err
	}
	_, err = pending.Wait()
	return nil, err
}

type overlapRequest func(ctx context.Context, subject string) (*nats.Msg, error)

// hearsItsRefusal asks subject, which the grant refuses, and wants want, naming the refusal of subject:
// ErrPublishUncertain for a request with no message id, which the bus does not send again, and
// ErrPublishDenied for a forward, which the bus sends again as the one publish of a connection of its
// own.
func hearsItsRefusal(request overlapRequest, subject string, want error) func(context.Context) error {
	return func(ctx context.Context) error {
		_, err := request(ctx, subject)
		if !errors.Is(err, want) || !strings.Contains(err.Error(), fmt.Sprintf("Publish to %q", subject)) {
			return fmt.Errorf("the refused request to %s ended with %w, want %w naming its refusal", subject, err, want)
		}
		if want == ErrPublishUncertain && errors.Is(err, ErrPublishDenied) {
			return fmt.Errorf("the refused request to %s ended with %w, a denial, but the bus cannot tell its refusal from another send's", subject, err)
		}
		return nil
	}
}

func getsItsAnswer(request overlapRequest, subject string) func(context.Context) error {
	return func(ctx context.Context) error {
		reply, err := request(ctx, subject)
		if err != nil {
			return fmt.Errorf("the allowed request to %s: %w", subject, err)
		}
		if want := "answered " + subject; string(reply.Data) != want {
			return fmt.Errorf("the allowed request to %s was answered %q, want %q", subject, reply.Data, want)
		}
		return nil
	}
}

func TestRequestsRefusedAtOnceEachHearTheirOwnRefusal(t *testing.T) {
	t.Parallel()
	rig := newOverlapRig(t)
	rig.atOnce(t,
		hearsItsRefusal(rig.confirmed, "overlap.one", ErrPublishUncertain), hearsItsRefusal(rig.confirmed, "overlap.two", ErrPublishUncertain),
		hearsItsRefusal(rig.core, "overlap.three", ErrPublishUncertain), hearsItsRefusal(rig.core, "overlap.four", ErrPublishUncertain),
		hearsItsRefusal(rig.forward, "overlap.five", ErrPublishDenied), hearsItsRefusal(rig.forward, "overlap.six", ErrPublishDenied),
		hearsItsRefusal(rig.onConn, "overlap.seven", ErrPublishUncertain), hearsItsRefusal(rig.onConn, "overlap.eight", ErrPublishUncertain),
	)
}

func TestAnAllowedRequestBesideRefusedOnesGetsItsAnswer(t *testing.T) {
	t.Parallel()
	rig := newOverlapRig(t, "overlap.allowed.>")
	rig.answers(t, "overlap.allowed.*")
	rig.atOnce(t,
		hearsItsRefusal(rig.confirmed, "overlap.one", ErrPublishUncertain), hearsItsRefusal(rig.core, "overlap.two", ErrPublishUncertain),
		getsItsAnswer(rig.confirmed, "overlap.allowed.one"), getsItsAnswer(rig.core, "overlap.allowed.two"),
	)
}

func TestARefusalFromBeforeTheGrantDoesNotEndTheRequestAfterIt(t *testing.T) {
	t.Parallel()
	const granted = "overlap.granted-later"
	rig := newOverlapRig(t)
	rig.answers(t, granted)
	conn := rig.client.Connection()
	for _, request := range []overlapRequest{rig.confirmed, rig.core} {
		if err := hearsItsRefusal(request, granted, ErrPublishUncertain)(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
	}
	rig.grant.Grant(t, "_INBOX.>", granted)
	if rig.client.Connection() != conn || conn.Stats().Reconnects != 0 {
		t.Fatal("the grant came with a new connection; the test proves nothing")
	}
	rig.atOnce(t, hearsItsRefusal(rig.confirmed, "overlap.one", ErrPublishUncertain), getsItsAnswer(rig.confirmed, granted), getsItsAnswer(rig.core, granted))
}

// TestAnOpenSendHearsOnlyARefusalOfItsSubjectAfterItsPublish reads what an open send hears of the
// refusals that nats.go reports on its connection: only a refusal of its own subject, only once the bus
// gave its publish to nats.go (arm), and only until its answer (close). A refusal before the publish
// went to nats.go is an earlier send's, and stops nothing.
func TestAnOpenSendHearsOnlyARefusalOfItsSubjectAfterItsPublish(t *testing.T) {
	t.Parallel()
	const subject, other = "overlap.asked", "overlap.other"
	refused := func(subject string) error {
		return fmt.Errorf("%w: Permissions Violation for Publish to %q", nats.ErrPermissionViolation, subject)
	}
	for _, row := range []struct {
		name  string
		steps func(conn *nats.Conn, p *openPublish)
		heard bool
	}{
		{"its own after its publish", func(conn *nats.Conn, p *openPublish) { p.arm(); hearPublishRefusal(conn, refused(subject)) }, true},
		{"its own before its publish", func(conn *nats.Conn, p *openPublish) { hearPublishRefusal(conn, refused(subject)); p.arm() }, false},
		{"another subject's after its publish", func(conn *nats.Conn, p *openPublish) { p.arm(); hearPublishRefusal(conn, refused(other)) }, false},
		{"its own after its answer", func(conn *nats.Conn, p *openPublish) { p.arm(); p.close(); hearPublishRefusal(conn, refused(subject)) }, false},
		{"its own on another connection", func(conn *nats.Conn, p *openPublish) { p.arm(); hearPublishRefusal(&nats.Conn{}, refused(subject)) }, false},
		{"an error of another kind", func(conn *nats.Conn, p *openPublish) { p.arm(); hearPublishRefusal(conn, nats.ErrSlowConsumer) }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn := &nats.Conn{}
			p := openPublishOn(conn, subjectIs(subject))
			defer p.close()
			row.steps(conn, p)
			uncertain := p.uncertain()
			if heard := uncertain != nil; heard != row.heard {
				t.Fatalf("the send heard %v, want heard=%t", uncertain, row.heard)
			}
			if uncertain != nil && (!errors.Is(uncertain, ErrPublishUncertain) || errors.Is(uncertain, ErrPublishDenied) || !errors.Is(uncertain, ErrPublishUnconfirmed)) {
				t.Fatalf("the heard refusal is %v, want ErrPublishUncertain, which is ErrPublishUnconfirmed and never ErrPublishDenied", uncertain)
			}
		})
	}
}
