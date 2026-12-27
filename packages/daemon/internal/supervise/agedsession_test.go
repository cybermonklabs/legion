package supervise

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func agedSession(now time.Time, age time.Duration) string {
	ms := now.Add(-age).UnixMilli()
	return fmt.Sprintf("%08x-%04x-7abc-8def-0123456789ab", ms>>16, ms&0xffff)
}

func (h *harness) withSessionAge(maxAge time.Duration) {
	h.t.Helper()
	h.deps.ControllerSessionMaxAge = maxAge
	h.m.deps.ControllerSessionMaxAge = maxAge
}

func (h *harness) upOn(id string) {
	h.t.Helper()
	h.launch()
	h.wantState(StateLaunching)
	h.connect()
	h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: id, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
	h.must(RequestReady{Claim: h.token, Generation: h.generation(), Session: id})
	h.wantState(StateReady)
}

func TestPreparedControllerKeepsOrdinarySessionPolicy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                         string
		age                          time.Duration
		exempt, ended, fresh, refuse bool
	}{
		{"current", time.Hour, false, false, false, false},
		{"expired", 73 * time.Hour, false, false, true, false},
		{"exempt", 73 * time.Hour, true, false, false, false},
		{"ended", time.Hour, false, true, true, false},
		{"refused after expiry", 73 * time.Hour, false, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := controllerUp(t)
			h.withSessionAge(72 * time.Hour)
			generation := h.generation()
			original := agedSession(h.clock.Now(), tc.age)
			h.m.claim.Session = original
			h.m.claim.Locator = &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: h.token, Incarnation: runtime.SandboxIncarnation("controller-pod", generation),
				Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "pod", PodUID: "controller-pod", Container: runtime.ControllerPodContainer, Generation: generation}}
			if tc.ended {
				h.m.claim.SessionRun.Ends = controllerSessionEnds
			}
			if err := h.m.persist(h.ctx); err != nil {
				t.Fatal(err)
			}
			prior := h.claim()
			r := &harnessPreflightRuntime{Runtime: h.rt}
			h.m.deps.Runtime = r
			resumes, spawns := h.startsSoFar()
			check := func(ctx context.Context) error {
				if h.store.load(h.token).Session != original {
					t.Fatal("rollover changed the incumbent before retirement")
				}
				if tc.refuse {
					return &runtime.HarnessStartPreserved{Previous: *prior.Locator, Cause: fmt.Errorf("refused before stop")}
				}
				publish := runtime.HarnessCredentialFrom(ctx)
				if publish == nil {
					t.Fatal("unguarded controller replacement")
				}
				return publish(ctx)
			}
			h.rt.OnSpawn, h.rt.OnResume = check, check
			err := h.m.launchNow(h.ctx, false, tc.exempt, false, endStalePlugin)
			if tc.refuse != (err != nil) || r.next != generation+1 {
				t.Fatalf("wrong preparation or result: next=%d err=%v", r.next, err)
			}
			if tc.fresh {
				h.wantCalls("Spawn", spawns+1)
				h.wantCalls("Resume", resumes)
			} else {
				h.wantResumedSince(resumes, spawns, original)
			}
			for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
				if tc.fresh && !tc.refuse {
					if c.Session != "" || c.SessionFile != "" || c.Abandoned.Session != original {
						t.Fatalf("did not replace the expired or ended conversation: %+v", c.Abandoned)
					}
				} else if c.Session != original || c.SessionFile != prior.SessionFile || c.Abandoned.Session == original || tc.refuse && c.Generation != generation {
					t.Fatal("lost the controller's previous conversation")
				}
			}
		})
	}
}

func TestTheAgeRuleIsTheControllersAndSaysOnceItCannotReadAnAge(t *testing.T) {
	t.Parallel()
	t.Run("a worker's session 73 hours old is resumed at its relaunch", func(t *testing.T) {
		h := newHarness(t)
		h.withSessionAge(72 * time.Hour)
		old := agedSession(h.clock.Now(), 73*time.Hour)
		h.upOn(old)
		resumes, spawns := h.startsSoFar()
		h.dies()

		h.wantResumedSince(resumes, spawns, old)
		if lines := h.records.of(sessionAgedOutLine); len(lines) != 0 {
			t.Fatalf("the worker's relaunch wrote %d R3 lines, want none", len(lines))
		}
	})

	t.Run("a controller session id that is no UUIDv7 is named once across two relaunches", func(t *testing.T) {
		h := controllerUp(t)
		h.withSessionAge(72 * time.Hour)
		resumes, spawns := h.startsSoFar()
		h.dies()
		h.wantResumedSince(resumes, spawns, session)
		h.relaunched()
		h.must(StreamTurnStart{Claim: h.token})
		h.must(StreamTurnEnd{Claim: h.token})
		resumes, spawns = h.startsSoFar()
		h.dies()
		h.wantResumedSince(resumes, spawns, session)
		h.relaunched()

		if lines := h.records.of(sessionUnagedLine); len(lines) != 1 {
			t.Fatalf("the lines for an id the rule reads no age off are %d over two relaunches, want one", len(lines))
		}
	})
}
