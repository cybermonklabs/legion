package stream

//ci:reads tests/models/issue-pod/** TestIssuePodModelAgreesWithTheCode holds a real old socket open while replaying hellos

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/legion/daemon/internal/claim"
	evidence "github.com/sjawhar/legion/daemon/internal/podmodelevidence"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestIssuePodModelAgreesWithTheCode(t *testing.T) {
	for _, tc := range []struct {
		name  string
		steps int
	}{{"new_hello", 2}, {"same_hello", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			var generation atomic.Uint64
			generation.Store(1)
			var h *harness
			var old *peer
			evidence.Replay(t, tc.name, tc.steps, func(state modelreplay.State, event string, want modelreplay.Record) error {
				if state.Index == 0 {
					h = startListener(t, harnessOptions{resolver: &resolver{fn: func(token string) (claim.Token, uint64, bool, bool, error) {
						return testClaim, generation.Load(), false, token == testToken, nil
					}}})
					old = h.connect(testToken)
				}
				switch event {
				case "init", "stutter":
				case "new-generation":
					generation.Store(uint64(evidence.Number(t, evidence.Role(t, want, 0), "generation")))
				case "worker-hello":
					candidate := dial(t, h.listener.Addr())
					candidate.hello(testToken)
					bound := evidence.Number(t, evidence.Record(t, want, "hang"), "boundConnection")
					if bound > 1 {
						select {
						case frame := <-candidate.frames:
							if frame.FrameType() != shimwire.TypeHelloAck {
								return evidence.Difference("new generation hello", frame.FrameType(), shimwire.TypeHelloAck)
							}
						case <-candidate.closed:
							return fmt.Errorf("Go refused generation %d while the old generation's socket remained open; model binds it", bound)
						case <-time.After(wait):
							return fmt.Errorf("new generation hello got no production answer")
						}
						if _, ok := h.next().(Closed); !ok {
							return fmt.Errorf("old Closed was not queued before the new Hello")
						}
						if hello, ok := h.next().(Hello); !ok || hello.Generation != uint64(bound) {
							return fmt.Errorf("new Hello was not queued at generation %d", bound)
						}
						select {
						case <-old.closed:
						case <-time.After(wait):
							return fmt.Errorf("old generation connection was not closed")
						}
					} else {
						candidate.awaitClosed()
						if _, ok := h.listener.Conn(testClaim); !ok {
							return fmt.Errorf("duplicate hello displaced the live connection")
						}
						select {
						case <-old.closed:
							return fmt.Errorf("duplicate hello closed the old live connection")
						default:
						}
						lines := strings.Join(h.logs.Lines(), "\n")
						if !strings.Contains(lines, testToken) || !strings.Contains(lines, candidate.conn.LocalAddr().String()) || !strings.Contains(lines, old.conn.LocalAddr().String()) {
							return fmt.Errorf("same-generation refusal kept the live connection, but its log omitted the required token/peer/bound-peer fields: %q", lines)
						}
					}
				default:
					return fmt.Errorf("interface gap: worker-stream input %q", event)
				}
				return nil
			})
		})
	}
}
