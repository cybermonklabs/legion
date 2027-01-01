package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

func hearsItsRefusal(request overlapRequest, subject string) func(context.Context) error {
	return func(ctx context.Context) error {
		if _, err := request(ctx, subject); !errors.Is(err, ErrPublishDenied) || !strings.Contains(err.Error(), fmt.Sprintf("Publish to %q", subject)) {
			return fmt.Errorf("the refused request to %s ended with %w, want its own refusal", subject, err)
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
		hearsItsRefusal(rig.confirmed, "overlap.one"), hearsItsRefusal(rig.confirmed, "overlap.two"),
		hearsItsRefusal(rig.core, "overlap.three"), hearsItsRefusal(rig.core, "overlap.four"),
		hearsItsRefusal(rig.forward, "overlap.five"), hearsItsRefusal(rig.forward, "overlap.six"),
		hearsItsRefusal(rig.onConn, "overlap.seven"), hearsItsRefusal(rig.onConn, "overlap.eight"),
	)
}

func TestAnAllowedRequestBesideRefusedOnesGetsItsAnswer(t *testing.T) {
	t.Parallel()
	rig := newOverlapRig(t, "overlap.allowed.>")
	rig.answers(t, "overlap.allowed.*")
	rig.atOnce(t,
		hearsItsRefusal(rig.confirmed, "overlap.one"), hearsItsRefusal(rig.core, "overlap.two"),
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
		if err := hearsItsRefusal(request, granted)(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
	}
	rig.grant.Grant(t, "_INBOX.>", granted)
	if rig.client.Connection() != conn || conn.Stats().Reconnects != 0 {
		t.Fatal("the grant came with a new connection; the test proves nothing")
	}
	rig.atOnce(t, hearsItsRefusal(rig.confirmed, "overlap.one"), getsItsAnswer(rig.confirmed, granted), getsItsAnswer(rig.core, granted))
}

func TestOnlyARefusalOfItsOwnPublishEndsARequest(t *testing.T) {
	t.Parallel()
	const subject, other = "overlap.asked", "overlap.other"
	refused := func(subject string) error {
		return fmt.Errorf("%w: Permissions Violation for Publish to %q", nats.ErrPermissionViolation, subject)
	}
	sent := time.Now()
	earlier, found, own, last := refused(subject), refused(other), refused(subject), refused(other)
	for _, row := range []struct {
		name          string
		before, after error
		read          []orderedRefusal
		want          error
	}{
		{"its own, with another after it", nil, last, []orderedRefusal{{subject, own, sent}, {other, last, sent}}, own},
		{"its own, before the last one is recorded", nil, last, []orderedRefusal{{subject, own, sent}}, nil},
		{"one that the connection had read before the publish", earlier, last, []orderedRefusal{{subject, earlier, sent}, {other, last, sent}}, nil},
		{"one from before the refusal that the publish found", found, last, []orderedRefusal{{subject, earlier, sent}, {other, found, sent}, {other, last, sent}}, nil},
		{"one recorded before the publish", nil, last, []orderedRefusal{{subject, earlier, sent.Add(-time.Nanosecond)}, {other, last, sent}}, nil},
		{"one of a later publish", nil, last, []orderedRefusal{{other, last, sent}, {subject, own, sent}}, nil},
		{"one after an error of another kind", nil, nats.ErrSlowConsumer, []orderedRefusal{{subject, own, sent}}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			order := &refusalOrder{read: row.read}
			publish := undecidedPublish{subject: subject, before: connState{at: sent, lastError: row.before}, after: connState{lastError: row.after}}
			if got := order.refusalOf(publish); !SameError(got, row.want) {
				t.Fatalf("the request ended with %v, want %v", got, row.want)
			}
		})
	}
}
