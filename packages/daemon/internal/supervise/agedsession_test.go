package supervise

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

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
	h.upAgainOn(id)
}

func (h *harness) upAgainOn(id string) {
	h.t.Helper()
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
			h.m.claim.SessionRun.Began = time.Time{}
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
				if len(h.records.of(sessionAgedOutLine))+len(h.records.of(sessionReplacedLine)) != 0 {
					t.Fatal("the old session was reported forgotten before retirement")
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
			diagnostics := len(h.records.of(sessionAgedOutLine)) + len(h.records.of(sessionReplacedLine))
			if (diagnostics == 1) != (tc.fresh && !tc.refuse) || diagnostics > 1 {
				t.Fatalf("reported %d replacements", diagnostics)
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

	t.Run("a controller session id that is no UUIDv7, recorded before its start was, is named once across two relaunches", func(t *testing.T) {
		h := controllerUp(t)
		h.m.claim.SessionRun.Began = time.Time{}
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

// TestTheAgeOfASessionWhoseIDTellsNoTimeCountsFromItsFirstRegistration: Claude Code gives a session a random ID.
func TestTheAgeOfASessionWhoseIDTellsNoTimeCountsFromItsFirstRegistration(t *testing.T) {
	t.Parallel()
	const maxAge = 72 * time.Hour
	for _, tc := range []struct {
		name  string
		age   time.Duration
		fresh bool
	}{
		{"a second before the limit", maxAge - time.Second, false},
		{"at the limit", maxAge, false},
		{"a second after the limit", maxAge + time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessOf(t, controllerClaim())
			h.withSessionAge(maxAge)
			id := uuid.NewString()
			h.upOn(id)
			began := h.clock.Now()

			for range 2 {
				h.clock.setNow(h.clock.Now().Add(time.Hour))
				h.must(StreamClosed{Claim: h.token})
				h.connect()
				h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: id, SessionFile: sessionFile,
					CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
				if kept := h.claim().SessionRun.Began; !kept.Equal(began) {
					t.Fatalf("after a new connection of the same process the session began at %s, want %s", kept, began)
				}
				h.dies()
				h.upAgainOn(id)
				h.restart()
				h.withSessionAge(maxAge)
				if kept := h.claim().SessionRun.Began; !kept.Equal(began) {
					t.Fatalf("after another start of the session and a restart of the daemon it began at %s, want %s", kept, began)
				}
			}

			h.clock.setNow(began.Add(tc.age))
			resumes, spawns := h.startsSoFar()
			h.dies()
			if !tc.fresh {
				h.wantResumedSince(resumes, spawns, id)
				return
			}
			if gotResumes, gotSpawns := h.startsSoFar(); gotResumes != resumes || gotSpawns != spawns+1 {
				t.Fatalf("the relaunch made %d resumes and %d spawns, want one spawn", gotResumes-resumes, gotSpawns-spawns)
			}
			if c := h.claim(); c.Session != "" || c.Abandoned.Session != id || !c.SessionRun.Began.IsZero() {
				t.Fatalf("the claim records session %q that began at %s and left %q behind, want none and %q", c.Session, c.SessionRun.Began, c.Abandoned.Session, id)
			}
		})
	}
}

func TestOnlyAControllersSessionWithoutATimeInItsIDKeepsItsStart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.upOn(uuid.NewString())
	if began := h.claim().SessionRun.Began; !began.IsZero() {
		t.Errorf("a worker's session began at %s, want no time kept", began)
	}

	h = newHarnessOf(t, controllerClaim())
	h.upOn(uuid.NewString())
	if h.claim().SessionRun.Began.IsZero() {
		t.Fatal("the controller's session with a random ID keeps no start")
	}
	h.withSessionAge(time.Hour)
	h.clock.setNow(h.clock.Now().Add(2 * time.Hour))
	h.dies()
	h.upAgainOn(agedSession(h.clock.Now(), time.Minute))
	if began := h.claim().SessionRun.Began; !began.IsZero() {
		t.Errorf("the controller's next session tells its own start, and the claim still keeps %s", began)
	}
}

func TestPreparedControllerRetriesOnlyAConfirmedFreshFailure(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"credential", "startup", "unconfirmed"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			h := controllerUp(t)
			h.withSessionAge(time.Hour)
			old := agedSession(h.clock.Now(), 2*time.Hour)
			h.m.claim.Session = old
			h.m.claim.SessionRun.Began = time.Time{}
			h.m.deps.Runtime = &harnessPreflightRuntime{Runtime: h.rt}
			generation := h.generation()
			stops := len(h.calls("Stop"))
			attempts := 0
			h.rt.OnSpawn = func(ctx context.Context) error {
				attempts++
				publish := runtime.HarnessCredentialFrom(ctx)
				if attempts > 1 {
					if publish != nil {
						t.Fatal("replayed the retired controller start")
					}
					return nil
				}
				if publish == nil {
					t.Fatal("missing credential handoff")
				}
				if failure == "credential" {
					h.store.fail("PutClaim", brokenConnection())
				}
				err := publish(ctx)
				h.store.fail("PutClaim", nil)
				if (err != nil) != (failure == "credential") {
					t.Fatalf("publication: %v", err)
				}
				if failure == "unconfirmed" {
					return runtime.ErrHarnessUnconfirmed
				}
				return runtime.ErrFreshHarnessRefused
			}
			err := h.m.launchNow(h.ctx, false, false, false, endStalePlugin)
			h.wantCalls("Stop", stops)
			if failure == "unconfirmed" {
				if err == nil || attempts != 1 || h.claim().State != StateFailed {
					t.Fatalf("ambiguous refusal retried: attempts=%d err=%v", attempts, err)
				}
				return
			}
			if err != nil || attempts != 2 || h.generation() != generation+2 || h.claim().Budgets.LaunchFailures != 1 || h.claim().Abandoned.Session != old {
				t.Fatalf("wanted one charged fresh retry, attempts=%d generation=%d charges=%d err=%v", attempts, h.generation(), h.claim().Budgets.LaunchFailures, err)
			}
		})
	}
}
