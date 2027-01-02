package main

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/logging"
	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

// A clear of the relays' term ends their ownership and the fence each act under the term follows,
// and a stopped run's hand-back then reads the hand-over bound of the term it cleared
// (sessionRelays.handOverLeft): the bound the clear names, as the standby decision of a pod that
// received without a lease names one (durableReceiver.joinTerm), and with none named the cleared
// term's own, its loss deadline here, as a term's end keeps it (durableReceiver.end). A term whose
// context ended before the clear keeps its own bound, which for a term no lease bounds is none,
// since setOwned takes no such term in its place. A clear of relays that serve no term gains none
// and records no bound.
func TestAClearOfTheRelaysTermKeepsTheHandOverBoundItNames(t *testing.T) {
	t.Parallel()
	const lossLeft, handOver = time.Hour, 800 * time.Millisecond
	bounded := func() *relayTerm {
		return &relayTerm{ctx: context.Background(), untilLoss: func() time.Duration { return lossLeft }}
	}
	handedOver := func() time.Duration { return handOver }
	ended, end := context.WithCancel(context.Background())
	t.Cleanup(end)
	for _, row := range []struct {
		name       string
		term       *relayTerm
		before     func()
		handedOver func() time.Duration
		left       time.Duration
	}{
		{name: "a clear naming a bound", term: bounded(), handedOver: handedOver, left: handOver},
		{name: "a clear naming none", term: bounded(), left: lossLeft},
		{name: "a clear naming a bound of a term whose context ended", term: &relayTerm{ctx: ended}, before: end, handedOver: handedOver, left: 0},
		{name: "a clear of no term", handedOver: handedOver, left: 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			relays := &sessionRelays{
				delivery: &sessionDelivery{},
				logger:   logging.NewWithWriter("test", &cmdtest.LockedBuffer{}),
			}
			var act context.Context
			if row.term != nil {
				relays.setOwned(row.term)
				var endAct context.CancelFunc
				var current bool
				if act, endAct, current = relays.termContext(context.Background()); !current {
					t.Fatal("termContext answered no term current before the clear")
				}
				defer endAct()
			}
			if row.before != nil {
				row.before()
			}
			relays.clearOwned(row.handedOver)
			if relays.owned.Load() {
				t.Fatal("the relays own a term after the clear")
			}
			if act != nil {
				testwait.Receive(t, "an act begun under the term to end at its clear", act.Done())
			}
			if left := relays.handOverLeft(); left != row.left {
				t.Fatalf("a stopped run may give back for %s after the clear, want %s", left, row.left)
			}
		})
	}
}
