package daemon

import (
	"context"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The outbox reads first that no stop holds against the start of the word, and a stop can come after that read.
func TestAStopThatMeetsTheStartOfTheWordOfAWorkersWaitKeepsTheWord(t *testing.T) {
	t.Parallel()
	for name, cuts := range map[string]bool{
		"the stop took its number before the word": false,
		"the stop cuts the launch of the start":    true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newHeldWords(t, []record.Issue{implementingRoot()}, claim.RoleImplementer)
			takeNumber := outboxStopRow(w.st)
			w.sup.deps.StopRow = takeNumber
			if !cuts {
				number, err := takeNumber(w.ctx)
				if err != nil {
					t.Fatal(err)
				}
				w.sup.deps.StopRow = func(context.Context) (int64, error) { return number, nil }
			}
			w.restores()
			stopped := make(chan error, 1)
			stop := sync.OnceFunc(func() {
				stopped <- w.machine.Handle(w.ctx, supervise.RequestStop{Claim: w.token, By: supervise.AskedByOperator, Asked: true})
			})
			cut := true
			launches := func(ctx context.Context) error {
				if !cut {
					return nil
				}
				go stop()
				<-ctx.Done()
				return ctx.Err()
			}
			if cuts {
				w.rt.OnSpawn, w.rt.OnResume = launches, launches
			} else {
				w.runner.passedStartStop = func(context.Context, record.OutboxRow) { stop() }
			}
			id := w.queue(w.waitTimeCame())
			if err := testwait.Receive(t, "the stop that meets the start", stopped); err != nil {
				t.Fatalf("stop the implementer: %v", err)
			}
			cut = false
			for range 2 {
				if held := w.machine.Claim(); held.State != supervise.StateQueued || !held.StopHolds() {
					t.Fatalf("the implementer is %s, and its stop holds: %t; want it stopped", held.State, held.StopHolds())
				}
				if _, _, waits := rowUnder(t, w.pool, id); !waits {
					t.Fatal("the word of the wait left the outbox under the stop, want it kept for the retry")
				}
				w.run(id)
			}
			if err := w.machine.Handle(w.ctx, supervise.RequestAskedRetry{Claim: w.token, By: supervise.AskedByOperator}); err != nil {
				t.Fatalf("retry the implementer: %v", err)
			}
			readyUp(w.ctx, t, w.machine, w.token)
			for range 3 {
				w.run(id)
			}
			w.said("The time of your wait wait-9 came.")
			wantRowDone(t, w.pool, id)
		})
	}
}
