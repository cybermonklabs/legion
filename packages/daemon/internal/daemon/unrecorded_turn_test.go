package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestARefreshTimerOverAnUnrecordedTurnReplacesNothingUntilItEnds(t *testing.T) {
	t.Parallel()
	for _, pause := range []bool{false, true} {
		t.Run(fmt.Sprintf("pause=%t", pause), func(t *testing.T) {
			t.Parallel()
			r := newRefreshTimerRig(t, pause, nil, false)
			var streaming atomic.Bool
			streaming.Store(true)
			r.sup.deps.Conns.(*fake.Conns).Register(r.claim.Token, &refreshStateConn{Conn: fake.NewConn(),
				state: func(context.Context) (runtime.ConnState, error) {
					return runtime.ConnState{IsStreaming: streaming.Load()}, nil
				}})
			r.release()
			r.drain()
			r.wantOriginal()
			streaming.Store(false)
			r.refresh()
			if waiting := r.machine().WaitingWake(); waiting != nil {
				r.clock.advanceTo(waiting.At)
				r.drain()
			}
			if got := r.machine().Published(); got.Generation != r.claim.Generation+1 || got.Budgets != r.claim.Budgets ||
				len(r.rt.CallsOf("Resume")) != 1 {
				t.Fatalf("the refresh after the unrecorded turn = %s, want one uncharged replacement", refreshOutcome(got))
			}
		})
	}
}

func TestADaemonAsksAStaleWorkerBeforeItsRegistrationReplacesIt(t *testing.T) {
	t.Parallel()
	for _, running := range []bool{true, false} {
		t.Run(fmt.Sprintf("in a turn=%t", running), func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			cfg := testConfig(t)
			cfg.PostgresDSN = pool.Config().ConnString()
			w := seedHeldWorker(t, cfg)
			rt, logs := fake.NewRuntime(), &syncBuffer{}
			o := fakeRuntime(rt, &built{})
			o.orphanSweep = time.Hour
			connectBootWorkers(t, &o, []bootWaveWorker{{token: w.token, bootToken: w.bootToken, running: running}})
			d := startDaemonLogging(t, cfg, o, jsonLogger(logs))
			if !running {
				heldAt(t, d, rt, logs, w, "boot")
			}
			if err := d.reportActivity(w.token, "ses_implementer", w.secret, claim.BackgroundWork{}); err != nil {
				t.Fatalf("the report that nothing runs: %v", err)
			}
			status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{BootToken: w.bootToken,
				SessionID: "ses_implementer", OmpSessionFile: w.sessionFile, AgentID: "implementer",
				PluginContract: api.DaemonAPIVersion() - 1}, false)
			if !running {
				if status != http.StatusConflict {
					t.Fatalf("the idle stale worker's registration = %d %s, want 409", status, body)
				}
				testwait.Eventually(t, "the idle worker's one relaunch", func() bool { return len(resumesOf(rt, w.token)) == 1 })
				return
			}
			var answer claim.RegisterResponse
			if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || answer.Secret == "" {
				t.Fatalf("the registration of a worker in an unrecorded turn = %d, want 200 and a new secret", status)
			}
			if c := d.claim(w.token); c.Generation != 1 || len(resumesOf(rt, w.token)) != 0 || c.State == string(supervise.StateFailed) {
				t.Fatalf("the worker in an unrecorded turn is at generation %d after %d relaunches, want 1 and none", c.Generation, len(resumesOf(rt, w.token)))
			}
		})
	}
}
