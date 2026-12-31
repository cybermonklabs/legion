package supervise

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// importedFailedTaskClaim is a task claim as the release before failed it at its launch: failed under
// launch_refused at generation 2 with the time of the failure, its budget of launches spent, and its
// session kept.
func importedFailedTaskClaim(failedAt time.Time) Claim {
	c := testerClaim()
	c.State, c.Generation, c.Session = StateFailed, 2, "ses_tester_legion-209"
	c.Failure, c.FailureCause, c.FailedAt = "the tester's launch failed at each try", CauseLaunchRefused, failedAt
	c.Budgets = Budgets{LaunchFailures: 3}
	c.LaunchFailureTimes = []time.Time{failedAt}
	return c
}

// TestAnImportedTaskClaimTheReleaseBeforeFailedAtItsLaunchIsQueuedAgainOnlyWhileItIsThatClaim holds the
// one transition that lets a step the release before held at a refused launch go on in its kept
// session after the upgrade (spec R20, "Running agents finish under their original attempts"): the
// claim is written queued, without its failure, with fresh budgets as a retry gives, in its session
// and at its generation; a claim that is not failed at that generation, that holds a process, or that
// a stop holds (spec R36) is left as it is.
func TestAnImportedTaskClaimTheReleaseBeforeFailedAtItsLaunchIsQueuedAgainOnlyWhileItIsThatClaim(t *testing.T) {
	t.Parallel()
	failedAt := time.Date(2026, 12, 30, 23, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		name        string
		claim       func(Claim) Claim
		generation  uint64
		notImported bool
		writeError  error
		resumed     bool
	}{
		{name: "the claim the release before failed at its launch", generation: 2, resumed: true},
		{name: "a claim that never registered", generation: 2, resumed: true, claim: func(c Claim) Claim {
			c.FailureCause = CauseNeverRegistered
			return c
		}},
		{name: "a provider failure", generation: 2, claim: func(c Claim) Claim {
			c.FailureCause = CauseProviderError
			return c
		}},
		{name: "a failure with no recorded cause", generation: 2, claim: func(c Claim) Claim {
			c.FailureCause = ""
			return c
		}},
		{name: "a failure with no kept session", generation: 2, claim: func(c Claim) Claim {
			c.Session = ""
			return c
		}},
		{name: "a claim that is not failed", generation: 2, claim: func(c Claim) Claim {
			c.State, c.Failure, c.FailureCause, c.FailedAt = StateLaunching, "", "", time.Time{}
			return c
		}},
		{name: "a claim that holds a process", generation: 2, claim: func(c Claim) Claim {
			c.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.Token, Incarnation: "4242:2"}
			return c
		}},
		{name: "a claim a stop holds", generation: 2, claim: func(c Claim) Claim {
			c.StoppedStartRow, c.LastStartRow = 7, 5
			return c
		}},
		{name: "a claim at another generation than the one read", generation: 1},
		{name: "a launch the import did not write", generation: 2, notImported: true},
		{name: "a requeue the store refused to write", generation: 2, writeError: errBoom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newBareHarness(t)
			h.token = testerToken
			seeded := importedFailedTaskClaim(failedAt)
			if tc.claim != nil {
				seeded = tc.claim(seeded)
			}
			if _, err := h.store.PutClaim(h.ctx, seeded); err != nil {
				t.Fatal(err)
			}
			h.start(seeded)
			if tc.writeError != nil {
				h.store.fail("PutClaim", tc.writeError)
			}
			imported := func(context.Context) (bool, error) { return !tc.notImported, nil }
			resumed, err := h.m.ResumeImportedFailedTaskClaim(h.ctx, tc.generation, imported)
			if !errors.Is(err, tc.writeError) || resumed != tc.resumed {
				t.Fatalf("resume at generation %d = %t, %v, want %t, %v", tc.generation, resumed, err, tc.resumed, tc.writeError)
			}
			if tc.resumed {
				again, err := h.m.ResumeImportedFailedTaskClaim(h.ctx, tc.generation, imported)
				if err != nil || again {
					t.Fatalf("second resume at generation %d = %t, %v, want a refusal", tc.generation, again, err)
				}
			}
			for _, got := range []struct {
				where string
				claim Claim
			}{{"the machine", h.m.Claim()}, {"the store", h.store.load(testerToken)}} {
				c := got.claim
				if !tc.resumed {
					if c.State != seeded.State || c.Failure != seeded.Failure || c.FailureCause != seeded.FailureCause ||
						!c.FailedAt.Equal(seeded.FailedAt) || c.Budgets != seeded.Budgets || c.Generation != seeded.Generation ||
						c.BootRelaunchOwed || c.KeptSessionResume != 0 {
						t.Fatalf("%s holds %s, %q, %s, %v, %+v at generation %d after a refused resume, want the claim as it was: %s, %q, %s, %v, %+v at %d",
							got.where, c.State, c.Failure, c.FailureCause, c.FailedAt, c.Budgets, c.Generation,
							seeded.State, seeded.Failure, seeded.FailureCause, seeded.FailedAt, seeded.Budgets, seeded.Generation)
					}
					continue
				}
				if c.State != StateQueued || c.Failure != "" || c.FailureCause != "" || !c.FailedAt.IsZero() {
					t.Fatalf("%s holds %s, %q, %s, %v, want the claim queued with no failure", got.where, c.State, c.Failure, c.FailureCause, c.FailedAt)
				}
				if c.Budgets != (Budgets{}) {
					t.Fatalf("%s holds the budgets %+v, want fresh budgets, as a retry gives", got.where, c.Budgets)
				}
				if c.Session != "ses_tester_legion-209" || c.Generation != 2 || c.Locator != nil {
					t.Fatalf("%s holds session %q at generation %d with locator %v, want session ses_tester_legion-209 at 2 with no process",
						got.where, c.Session, c.Generation, c.Locator)
				}
				if !c.BootRelaunchOwed || c.KeptSessionResume != 2 {
					t.Fatalf("%s owes launch %t and resume generation %d, want a relaunch of generation 2", got.where, c.BootRelaunchOwed, c.KeptSessionResume)
				}
				if len(c.LaunchFailureTimes) != 1 || !c.LaunchFailureTimes[0].Equal(failedAt) {
					t.Fatalf("%s holds the failed launches %v, want %v kept, as a retry nobody asked keeps them", got.where, c.LaunchFailureTimes, failedAt)
				}
			}
		})
	}
}

func TestTheImportedFailedTaskClaimResumesItsKeptSession(t *testing.T) {
	t.Parallel()
	for _, wait := range []bool{false, true} {
		name := "the first launch"
		if wait {
			name = "the launch after a temporary wait"
		}
		t.Run(name, func(t *testing.T) {
			h := newBareHarness(t)
			c := importedFailedTaskClaim(h.clock.Now())
			c.SessionFile = sessionFile
			h.token = c.Token
			h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return token == c.Token, nil }
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			resumed, err := h.m.ResumeImportedFailedTaskClaim(h.ctx, c.Generation, func(context.Context) (bool, error) { return true, nil })
			if err != nil || !resumed {
				t.Fatalf("requeue the imported claim %s: resumed %t, error %v", c.Token, resumed, err)
			}
			h.must(RequestSpawn{Claim: c.Token, Unfinished: true, UnfinishedGeneration: new(c.Generation - 1)})
			h.wantCalls("Resume", 0)
			if err := h.m.StartTaskProcess(h.ctx, "a second roster pass", func(context.Context, uint64, string) error {
				return errors.New("the roster tried to bind a new process before the owed resume")
			}); err != nil {
				t.Fatalf("the native start must leave the owed resume to its unfinished request: %v", err)
			}
			h.wantCalls("Resume", 0)
			h.wantCalls("Spawn", 0)
			if current := h.m.Claim(); current.Generation != c.Generation || !current.ResumesKeptSession() {
				t.Fatalf("a native start changed the owed resume before launch: generation %d, mark %d", current.Generation, current.KeptSessionResume)
			}

			spawn := RequestSpawn{Claim: c.Token, Unfinished: true, UnfinishedGeneration: new(c.Generation)}
			if wait {
				h.specs.err = ErrLaunchWaits
				if err := h.handle(spawn); !errors.Is(err, ErrLaunchWaits) {
					t.Fatalf("the first launch returned %v, want the spec's temporary wait", err)
				}
				h.wantCalls("Resume", 0)
				h.specs.err = nil
				h.clock.Advance(testProbe)
			} else {
				h.must(spawn)
			}
			call := h.wantCalls("Resume", 1)[0]
			if call.Spec.ResumeSessionFile != sessionFile || call.Spec.Generation <= c.Generation {
				t.Fatalf("the replacement launch used %+v, want a later generation resuming %s", call.Spec, sessionFile)
			}
			if err := h.handle(spawn); err == nil {
				t.Fatal("a request for the original generation was accepted after the session resumed")
			}
			h.wantCalls("Resume", 1)
			h.wantCalls("Spawn", 0)
			if machine, stored := h.m.Claim(), h.store.load(c.Token); machine.KeptSessionResume != 0 || stored.KeptSessionResume != 0 {
				t.Fatalf("the successful resume left marks in the machine (%d) or store (%d)", machine.KeptSessionResume, stored.KeptSessionResume)
			}
		})
	}
}

func TestAnUnfinishedTaskLaunchRequiresItsOwnCurrentKeptSessionMark(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		mark uint64
	}{
		{name: "a mark from the previous generation", mark: 1},
		{name: "a current mark for a different claim"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			c := testerClaim()
			c.Generation, c.Session, c.SessionFile = 2, "ses_tester_legion-209", sessionFile
			c.BootRelaunchOwed, c.KeptSessionResume = true, tc.mark
			h.token = c.Token
			h.deps.TaskClaim = func(context.Context, claim.Token) (bool, error) { return true, nil }
			other := queuedClaim()
			other.Generation, other.Session, other.KeptSessionResume = 2, "ses_implementer", 2
			for _, row := range []Claim{c, other} {
				if _, err := h.store.PutClaim(h.ctx, row); err != nil {
					t.Fatal(err)
				}
			}
			h.start(c)
			h.must(RequestSpawn{Claim: c.Token, Unfinished: true, UnfinishedGeneration: new(c.Generation)})
			h.wantCalls("Resume", 0)
			h.wantCalls("Spawn", 0)
		})
	}
}
