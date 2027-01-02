package bus

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

func TestACallAPlannedRenewalCutsIsMadeOnceMoreAndACallCutOtherwiseIsNot(t *testing.T) {
	t.Parallel()
	const subject = "renewal.probe"
	for _, tc := range []struct {
		name  string
		cut   func(t *testing.T, srv *testnats.Server, conn *natsgo.Conn)
		calls int64
	}{
		{name: "the login's planned renewal", calls: 2, cut: func(t *testing.T, _ *testnats.Server, conn *natsgo.Conn) {
			if !natscred.Renew(testwait.Context(t), conn) {
				t.Fatal("the planned renewal never read its connection connected again")
			}
		}},
		{name: "a reconnect that no renewal planned", calls: 1, cut: func(t *testing.T, _ *testnats.Server, conn *natsgo.Conn) {
			if err := conn.ForceReconnect(); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "the server's restart", calls: 1, cut: func(t *testing.T, srv *testnats.Server, _ *natsgo.Conn) {
			srv.Stop(t)
			srv.Start(t)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, uri := testnats.Start(t)
			ctx := testwait.Context(t)
			responder := testnats.Connect(t, uri)
			t.Cleanup(responder.Close)
			reached := make(chan struct{}, 1)
			var seen atomic.Int64
			if _, err := responder.Subscribe(subject, func(msg *natsgo.Msg) {
				if seen.Add(1) == 1 {
					reached <- struct{}{}
					return
				}
				_ = msg.Respond([]byte("answered"))
			}); err != nil {
				t.Fatal(err)
			}
			if err := responder.Flush(); err != nil {
				t.Fatal(err)
			}
			client, err := Connect([]string{uri}, answered(t, WithReconnectWait(10*time.Millisecond))...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)

			type answer struct {
				reply string
				err   error
			}
			var calls atomic.Int64
			answers := make(chan answer, 1)
			go func() {
				reply, err := OnceMoreAfterRenewal(ctx, client, func() (string, error) {
					calls.Add(1)
					msg, err := client.requestRead(ctx, subject, nil, readTry{})
					if err != nil {
						return "", err
					}
					return string(msg.Data), nil
				})
				answers <- answer{reply: reply, err: err}
			}()
			testwait.Receive(t, "the first request to reach the responder, which does not answer it", reached)
			tc.cut(t, srv, client.Connection())
			got := testwait.Receive(t, "the call's answer", answers)

			if made := calls.Load(); made != tc.calls {
				t.Fatalf("the call was made %d times and answered %q, %v; want %d", made, got.reply, got.err, tc.calls)
			}
			if tc.calls == 2 && (got.err != nil || got.reply != "answered") {
				t.Fatalf("the call made once more answered %q, %v; want the responder's answer", got.reply, got.err)
			}
			if tc.calls == 1 && !cutWithConnection(got.err) {
				t.Fatalf("the call answered %q, %v; want its loss with the connection, which this row cuts it with", got.reply, got.err)
			}
		})
	}
}

func TestAnErrorNotOfTheConnectionIsNotMadeAgainAfterAPlannedRenewal(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	ctx := testwait.Context(t)
	client, err := Connect([]string{uri}, answered(t, WithReconnectWait(10*time.Millisecond))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	refused := errors.New("the responder refused the call")
	var calls atomic.Int64
	_, err = OnceMoreAfterRenewal(ctx, client, func() (struct{}, error) {
		calls.Add(1)
		if !natscred.Renew(ctx, client.Connection()) {
			t.Error("the planned renewal never read its connection connected again")
		}
		return struct{}{}, refused
	})
	if made := calls.Load(); made != 1 || !errors.Is(err, refused) {
		t.Fatalf("the call was made %d times and answered %v; want once, with its own refusal", made, err)
	}
}

func TestTheWaitForTheConnectionAfterAPlannedRenewalEndsWithTheCallersBudget(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	ctx := testwait.Context(t)
	client, err := Connect([]string{uri}, answered(t, WithReconnectWait(10*time.Millisecond))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	srv.Stop(t)
	renewing, stopRenewal := context.WithCancel(ctx)
	renewed := make(chan bool, 1)
	go func() { renewed <- natscred.Renew(renewing, conn) }()
	t.Cleanup(func() {
		stopRenewal()
		<-renewed
	})
	testwait.Until(t, "the planned renewal to be under way while the server is down", func() (string, bool) {
		renewal := natscred.Renewals(conn)
		return fmt.Sprintf("renewals %+v", renewal), renewal.Pending
	})

	const budget = 300 * time.Millisecond
	call, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	var calls atomic.Int64
	began := time.Now()
	answers := make(chan error, 1)
	go func() {
		_, err := OnceMoreAfterRenewal(call, client, func() (struct{}, error) {
			calls.Add(1)
			return struct{}{}, Reconnecting(natsgo.ErrConnectionReconnecting)
		})
		answers <- err
	}()
	select {
	case err = <-answers:
	case <-time.After(budget + 2*time.Second):
		t.Fatalf("the call still waits for the connection %s after its budget of %s ended", 2*time.Second, budget)
	}
	took := time.Since(began)
	if made := calls.Load(); made != 1 || !errors.Is(err, ErrReconnecting) {
		t.Fatalf("the call was made %d times and answered %v; want once, with its refusal while the connection reconnected", made, err)
	}
	if took < budget-50*time.Millisecond {
		t.Fatalf("the call answered after %s, before its budget of %s ended: it did not wait for the connection, so this test shows no bound", took, budget)
	}
}
