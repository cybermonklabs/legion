//go:build natslive

package catchup_test

import (
	"context"
	"reflect"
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
// after the replica read r. Once the new connection is current, the held send is released: it
// comes to the send hold again, on the renewed connection, where it is decided again under r and
// withheld. N receives no copy of P on either connection, and its read is answered as a read under
// r is, never unavailable: the own-mailbox read with the held copy as a bodyless withheld item, the
// merged and inherited reads with their result, and the stored read refused subject_not_visible.
func renewalDecidesTheHeldSendAgain(t *testing.T, path closingPath) {
	const life = 6 * time.Second
	held, release := make(chan struct{}, 1), make(chan struct{})
	witnessing, witnessGo := make(chan struct{}, 1), make(chan struct{})
	var armed, renewing, released, again atomic.Bool
	var heldMu sync.Mutex
	var heldCtx context.Context
	var heldMsg bus.SubjectWrite
	var releaseOnce, witnessOnce sync.Once
	let := func() {
		releaseOnce.Do(func() {
			released.Store(true)
			close(release)
		})
	}
	t.Cleanup(func() {
		let()
		witnessOnce.Do(func() { close(witnessGo) })
	})
	hooks := catchup.Hooks{
		SendingLife: life,
		SendHeld: func(ctx context.Context, msg bus.SubjectWrite) {
			if armed.CompareAndSwap(true, false) {
				heldMu.Lock()
				heldCtx, heldMsg = ctx, msg
				heldMu.Unlock()
				held <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
				}
				return
			}
			heldMu.Lock()
			same := released.Load() && ctx == heldCtx && reflect.DeepEqual(msg, heldMsg)
			heldMu.Unlock()
			if same {
				again.Store(true)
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
	// The held send waits under its read's bound, which must outlast the renewal at L/2 and the
	// renewed connection's held witness; the own-mailbox read's first frame then holds its page
	// to that bound.
	c := newClosingSendCaseWith(t, path, hooks, catchup.ReadBoundSetting+"=12s")
	renewals := counter(t, c.a.service, catchup.LeaseEventsSeries+`{event="renewal"}`)
	armed.Store(true)
	result := make(chan closingResult, 1)
	go func() { result <- path.start(c, c.n) }()
	testwait.Receive(t, "one of N's sends of P to be held under the public pass record", held)
	renewing.Store(true)
	testwait.Receive(t, "the renewed connection's witness to reach its store", witnessing)
	t.Logf("WITNESSHELD %d", time.Now().UnixMilli())
	c.pass(native.ProjectVisibilityPrivate, 11)
	t.Logf("PASSED %d", time.Now().UnixMilli())
	witnessOnce.Do(func() { close(witnessGo) })
	testwait.Until(t, "the renewed connection to become current after its witness", func() (int64, bool) {
		n := counter(t, c.a.service, catchup.LeaseEventsSeries+`{event="renewal"}`)
		return n, n > renewals
	})
	let()
	got := testwait.Receive(t, "the read whose send was held across the renewal", result)
	if !again.Load() {
		t.Errorf("%s: the send held across the renewal never came to the send hold again on the renewed connection, where it would be decided again", path.name)
	}
	c.requireClosed(got)
	switch {
	case got.answer != nil:
		if got.answer.Refusal != nil || got.answer.Result == nil {
			t.Fatalf("%s was answered %+v, want the result of a read under r", path.name, *got.answer)
		}
		if path.name == "own_mailbox" {
			requireWithheld(t, got.frames, c.copies[0])
		}
	case got.inherited != nil:
		if got.inherited.Refusal != nil || got.inherited.Result == nil {
			t.Fatalf("%s was answered %+v, want the result of a read under r", path.name, *got.inherited)
		}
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
