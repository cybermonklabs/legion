package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// A keep whose first send went unanswered and whose resend the stream refused as in process may
// have stored its copy (publishPastInProcess), so the 503 a kept role-route send answers says
// maybe_stored however the keep then ends: at the end of its window with the stream still answering
// "in process", or with the next send refused by a full stream. The control is a keep whose every
// send is answered as the first was, which ends with the unacknowledged error last.
//
// The keep's window (300 ms) and the pause it waits after each refusal as in process
// (inProcessPause, 50 ms) both run on a clock the row moves (cfg.clock), one pause at a time and
// each once the keep has armed it: the window ends at the keep's sixth pause, as it does on the
// machine's clock, and the full stream's refusal meets a window that is still open, however slow
// the machine is. The stand-in counts the keep's sends, and a keep that sends again with no pause
// armed after a refusal as in process fails its row at that send.
func TestAKeepWhoseOwnSendWentUnansweredSaysMaybeStoredHoweverItEnds(t *testing.T) {
	t.Parallel()
	unanswered := fmt.Errorf("%w: %w", bus.ErrUnacknowledged, fmt.Errorf("%w: nats: duplicate message id is in process", bus.ErrDuplicateInProcess))
	for _, row := range []struct {
		name  string
		later error
	}{
		{"control: every later send answered as the first was", unanswered},
		{"every later send answered in process until the window ends", fmt.Errorf("%w: nats: duplicate message id is in process", bus.ErrDuplicateInProcess)},
		{"the next send refused by a full stream", fmt.Errorf("%w: maximum bytes exceeded", bus.ErrStreamFull)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(time.Now())
			cfg := listenerDeliveryHandlerConfig{now: time.Now, clock: clk}
			var calls atomic.Int64
			publish := func(ctx context.Context, subject string, item contracts.Envelope, msgID string) (bus.StoredAck, error) {
				if calls.Add(1) == 1 {
					return bus.StoredAck{}, unanswered
				}
				return bus.StoredAck{}, row.later
			}
			ctx, cancel := clk.WithTimeout(testwait.Context(t), 300*time.Millisecond)
			defer cancel()
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+"own-send", "own-send-00")
			ended := make(chan error, 1)
			go func() {
				_, err := storeKeptRoleCopy(ctx, cfg, "own-send", item, publish)
				ended <- err
			}()
			// The keep answers each send before it pauses, and no pause ends until the row moves the
			// clock past it, so a keep that pauses or ends has made one send more than the pauses the
			// row passed. A send past that count came with no pause before it: the row fails there at
			// once, naming it, rather than waiting for a pause that does not come.
			type keepStep struct {
				paused, ended bool
				err           error
				sends         int64
			}
			var err error
			for sends := int64(1); ; sends++ {
				at := clk.Now().Add(inProcessPause)
				step := testwait.Until(t, fmt.Sprintf("the keep to end, or to arm its pause of %s after send %d", inProcessPause, sends), func() (keepStep, bool) {
					if made := calls.Load(); made > sends {
						return keepStep{sends: made}, true
					}
					select {
					case err := <-ended:
						return keepStep{ended: true, err: err}, true
					default:
					}
					return keepStep{paused: true}, calls.Load() == sends && slices.Contains(clk.Armed(), at)
				})
				if step.ended {
					err = step.err
					break
				}
				if !step.paused {
					t.Fatalf("the keep made send %d with no pause of %s armed on its clock after send %d (armed: %v): after a refusal as in process it sent again at once", step.sends, inProcessPause, sends, clk.Armed())
				}
				clk.Advance(inProcessPause)
			}
			if err == nil {
				t.Fatal("the keep stored the copy; want it to fail")
			}
			recorder := httptest.NewRecorder()
			status := writeBusUnavailable(recorder, fmt.Errorf("the kept lane of role own-send did not store the message: %w", err))
			var body listenerwire.APIError
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode the answer %q: %v", recorder.Body.String(), err)
			}
			if body.Code != listenerwire.CodeMaybeStored {
				t.Fatalf("after %d sends the keep is answered %d with code %q (%s); want %q", calls.Load(), status, body.Code, body.Error, listenerwire.CodeMaybeStored)
			}
		})
	}
}
