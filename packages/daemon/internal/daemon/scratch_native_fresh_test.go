package daemon

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func (r *taskRetryRig) promptsFor(sh *shim, quiet time.Duration, each func(shimwire.Prompt)) []string {
	r.t.Helper()
	var got []string
	for {
		_ = sh.conn.SetReadDeadline(time.Now().Add(quiet))
		line, err := sh.lines.ReadBytes('\n')
		if err != nil {
			var timeout net.Error
			if !errors.Is(err, os.ErrDeadlineExceeded) && !(errors.As(err, &timeout) && timeout.Timeout()) {
				r.t.Logf("the connection ended: %v", err)
			}
			return got
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			r.t.Fatalf("decode %q: %v", line, err)
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			sh.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			sh.answerState(f.ID, false)
		case shimwire.Prompt:
			got = append(got, f.DeliveryID+" | "+f.Message)
			sh.send(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true})
			sh.send(shimwire.AgentStart{})
			if each != nil {
				each(f)
			}
			sh.send(shimwire.AgentEnd{})
			sh.send(shimwire.PromptResult{ID: f.ID, AgentInvoked: true})
		default:
			r.t.Logf("frame %#v", frame)
		}
	}
}

func (r *taskRetryRig) lastSpawn() runtime.SpawnSpec { return lastLaunch(r.t, r.rt.Runtime, r.token) }

func (r *taskRetryRig) upInANewSession(launch runtime.SpawnSpec, session string) *shim {
	r.t.Helper()
	sh := r.dialShim(launch.BootToken)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		r.t.Fatalf("register = %d; body %s", status, body)
	}
	var registration claim.RegisterResponse
	if err := json.Unmarshal(body, &registration); err != nil {
		r.t.Fatal(err)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: r.token, SessionID: session, Secret: registration.Secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		r.t.Fatalf("ready = %d; body %s", status, body)
	}
	return sh
}

func (r *taskRetryRig) tellLog(mark int) {
	for _, line := range strings.Split(r.logs.String()[mark:], "\n") {
		for _, word := range []string{"retry", "fresh", "launch", "turn started", "outbox row", "restart", "phase task", "relaunch", "deliver", "Session", "session"} {
			if strings.Contains(line, word) && !strings.Contains(line, "gave no totals") {
				r.t.Logf("LOG %.420s", line)
				break
			}
		}
	}
}

func TestScratchFreshSessionOfANativeWorkerGivesItsTaskOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		takes bool
	}{{"the task was taken", true}, {"the task waits", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTaskRetryRig(t)
			t.Logf("SAY %s", r.say("after the boot"))
			if tc.takes {
				sh := r.dialShim(pauseRigBootToken(r.token))
				got := r.promptsFor(sh, 8*time.Second, nil)
				t.Logf("PROMPTS first session %d: %.700q", len(got), got)
				t.Logf("SAY %s", r.say("after the first turn"))
				if err := sh.conn.Close(); err != nil {
					t.Fatal(err)
				}
			}
			mark := r.mark()
			rows := r.phaseStarts()
			r.retryInANewSession("the fresh session")
			t.Logf("SAY %s", r.say("after the fresh session"))
			if !waitsFor(20*time.Second, func() bool { return r.launches() > r.spawned }) {
				r.tellLog(mark)
				t.Fatalf("NOTHING started; %s", r.say("20 seconds after"))
			}
			sh := r.upInANewSession(r.lastSpawn(), "ses-new-1")
			got := r.promptsFor(sh, 20*time.Second, nil)
			t.Logf("PROMPTS new session %d: %.1500q", len(got), got)
			t.Logf("SAY %s", r.say("at the end"))
			t.Logf("COUNT prompts %d, runtime launches %d, old start rows %d before and %d now, legacy restarts %d", len(got),
				r.launches()-r.spawned, rows, r.phaseStarts(), len(r.linesAfter(mark, taskRetryLegacyRestart)))
			r.tellLog(mark)
			if len(got) != 1 || r.launches()-r.spawned != 1 {
				t.Errorf("RESULT %s: %d prompts and %d launches, want one of each", tc.name, len(got), r.launches()-r.spawned)
			}
		})
	}
}

func waitsFor(d time.Duration, holds func() bool) bool {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if holds() {
			return true
		}
	}
	return holds()
}
