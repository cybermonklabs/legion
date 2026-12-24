//go:build catchupload

package loadrun

import (
	"context"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (l *Load) installRefusalFixtures(t *testing.T) {
	t.Helper()
	clients := l.clients["session"]
	if len(clients) < 2 {
		t.Fatal("hold and byte-budget evidence needs two session contexts")
	}
	held, rate := clients[0], clients[1]
	rate.kind, rate.changeSubject = "context_change", "notifications.team.load.budget.new"
	holdSubject := must(native.ContextHoldKeySubject(held.sid, held.cid))
	budgetSubject := must(native.ContextBudgetKeySubject(rate.sid, rate.cid))
	js := must(l.operator.JetStream(testnats.MaxWait(t)))
	ctx, cancel := context.WithCancel(testnats.Context(t))
	l.fixtureStop = cancel
	done := make(chan struct{})
	l.fixtureDone = done
	write := func(subject string, body []byte, ttl string) error {
		message := natsgo.NewMsg(subject)
		message.Data = body
		message.Header.Set("Nats-TTL", ttl)
		_, err := js.PublishMsg(message, natsgo.Context(ctx))
		return err
	}
	put := func() error {
		hold, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextHold{Replica: "0123456789abcdef", Attempt: "fedcba9876543210"})
		if err != nil {
			return err
		}
		if err := write(holdSubject, hold, "30s"); err != nil {
			return err
		}
		budget, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextByteBudget{Balance: -264448, AtMs: uint64(time.Now().UnixMilli()), Nonce: "0123456789abcdef"})
		if err != nil {
			return err
		}
		return write(budgetSubject, budget, "6h")
	}
	if err := put(); err != nil {
		cancel()
		close(done)
		t.Fatal(err)
	}
	go func() {
		defer close(done)
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := put(); err != nil && ctx.Err() == nil {
					t.Errorf("renew refusal fixtures in %s: %v", catchuptest.ContextRecordsStream, err)
					return
				}
			}
		}
	}()
	t.Cleanup(func() { cancel(); <-done })
}
