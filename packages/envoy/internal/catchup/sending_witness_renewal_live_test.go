//go:build natslive

package catchup_test

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Case (k), once for each row of closingPaths. The sendHeld hook holds one of N's sends of P under
// the public pass record across a renewal of the sending lease. The pass record of r, which closes
// P, is stored while the new connection's witness waits at its store, so that witness lands only
// after the replica read r. Once the new connection is current, the held send is released: it is
// decided again under r and withheld, and N receives no copy of P on either connection.
func renewalDecidesTheHeldSendAgain(t *testing.T, path closingPath) {
	const life = 6 * time.Second
	held, release := make(chan struct{}, 1), make(chan struct{})
	witnessing, witnessGo := make(chan struct{}, 1), make(chan struct{})
	var armed, renewing atomic.Bool
	var releaseOnce, witnessOnce sync.Once
	t.Cleanup(func() {
		releaseOnce.Do(func() { close(release) })
		witnessOnce.Do(func() { close(witnessGo) })
	})
	hooks := catchup.Hooks{
		SendingLife: life,
		SendHeld: func(ctx context.Context, _ bus.SubjectWrite) {
			if armed.CompareAndSwap(true, false) {
				held <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
		},
		ClientDialed: func(client *bus.Client) {
			if !strings.HasSuffix(client.Connection().Opts.Name, "-pinned") {
				return
			}
			client.AnswerStoresForTest(func(write bus.StoredWrite, store func() (bus.StoredAck, error)) (bus.StoredAck, error) {
				if witnessStore(write) && renewing.CompareAndSwap(true, false) {
					witnessing <- struct{}{}
					<-witnessGo
				}
				return store()
			})
		},
	}
	// The held send waits under its read's bound, which must outlast the renewal at L/2.
	c := newClosingSendCaseWith(t, path, hooks, catchup.ReadBoundSetting+"=20s")
	renewals := counter(t, c.a.service, catchup.LeaseEventsSeries+`{event="renewal"}`)
	armed.Store(true)
	result := make(chan closingResult, 1)
	go func() { result <- path.start(c, c.n) }()
	testwait.Receive(t, "one of N's sends of P to be held under the public pass record", held)
	renewing.Store(true)
	testwait.Receive(t, "the renewed connection's witness to reach its store", witnessing)
	c.pass(native.ProjectVisibilityPrivate, 11)
	witnessOnce.Do(func() { close(witnessGo) })
	testwait.Until(t, "the renewed connection to become current after its witness", func() (int64, bool) {
		n := counter(t, c.a.service, catchup.LeaseEventsSeries+`{event="renewal"}`)
		return n, n > renewals
	})
	releaseOnce.Do(func() { close(release) })
	got := testwait.Receive(t, "the read whose send was held across the renewal", result)
	if sent := c.content(got); len(sent) != 0 {
		t.Fatalf("%s sent N the copies %v of P, closed before the renewed connection's witness", path.name, sent)
	}
}

func renewalsPart(t *testing.T, part, parts int) {
	for i, path := range closingPaths {
		if i%parts == part-1 {
			t.Run(path.name, func(t *testing.T) { renewalDecidesTheHeldSendAgain(t, path) })
		}
	}
}

func TestARenewalDecidesTheHeldSendAgainPart1Of2(t *testing.T) {
	renewalsPart(t, 1, 2)
}

func TestARenewalDecidesTheHeldSendAgainPart2Of2(t *testing.T) {
	renewalsPart(t, 2, 2)
}
