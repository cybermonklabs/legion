package daemon

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestPauseResumeDeliversParkedWakeInEitherOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		resumeFirst bool
	}{
		{name: "resume commits before the stop write", resumeFirst: true},
		{name: "stop commits before resume"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPauseRig(t)
			var err error
			r.pauses.service, err = pause.New(pause.Options{Store: r.st, Records: record.NewStore(),
				Project: r.pauses.project, Effects: r.pauses, Log: r.pauses.log})
			if err != nil {
				t.Fatal(err)
			}
			sup, rt := r.supervisor()
			onTheClaimsStore(sup, r.st, false)
			r.pauses.supervisor = sup
			clock := newWaveClock()
			sup.deps.Clock, rt.Now = clock, clock.Now
			sup.deps.Timeouts.ClaimWrite = time.Minute

			atStopWrite := make(chan struct{}, 1)
			allowStopWrite := make(chan struct{})
			release := sync.OnceFunc(func() { close(allowStopWrite) })
			writeResult := make(chan error, 1)
			sup.deps.PauseStands = r.pauses.pauseStands
			sup.deps.PauseLaunchOwed = func(ctx context.Context, c supervise.Claim, id int64, write func(context.Context) error) error {
				select {
				case atStopWrite <- struct{}{}:
				default:
				}
				select {
				case <-allowStopWrite:
				case <-ctx.Done():
					return ctx.Err()
				}
				err := r.pauses.launchOwed(ctx, c, id, write)
				select {
				case writeResult <- err:
				default:
				}
				return err
			}

			held := r.pauseLegion()
			const unrecordedIssue = "LEGION-301"
			if _, err := r.st.OpenTreeLifecycle(r.ctx, "legion", unrecordedIssue, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatalf("open the unrecorded issue's tree: %v", err)
			}
			worker, err := r.st.AdmitClaim(r.ctx, supervise.Claim{Token: mustClaimToken(t, unrecordedIssue, claim.RoleImplementer),
				Project: "legion", Tree: unrecordedIssue, Issue: unrecordedIssue, Role: claim.RoleImplementer,
				Generation: 1, ServingGeneration: 1, State: supervise.StateQueued, Session: "ses-implementer"})
			if err != nil {
				t.Fatalf("admit the worker with a kept session: %v", err)
			}
			machine, _, err := createPinnedForTest(t, sup, r.ctx, worker)
			if err != nil {
				t.Fatalf("load the worker's machine: %v", err)
			}
			readClaim := func() supervise.Claim {
				t.Helper()
				c, found, err := r.st.ReadClaim(r.ctx, worker.Token)
				if err != nil || !found {
					t.Fatalf("read the worker's claim: found %t, error %v", found, err)
				}
				return c
			}
			if err := machine.Handle(r.ctx, supervise.RequestSpawn{Claim: worker.Token}); err != nil {
				t.Fatalf("request a launch under the pause: %v", err)
			}
			timerDone := make(chan struct{})
			const waitFor = 20 * time.Second
			const waitWhy = "the controlled transaction and supervisor decisions run on the local fixture"
			t.Cleanup(func() {
				release()
				testwait.ReceiveWithin(t, waitFor, "the pause timer to finish", waitWhy, timerDone)
			})
			go func() {
				defer close(timerDone)
				clock.advance(0)
			}()
			testwait.ReceiveWithin(t, waitFor, "the stop write after the pause timer read that the pause still held", waitWhy, atStopWrite)
			if ev, ok := machine.Deciding().(supervise.Timer); !ok || ev.Kind != supervise.TimerPause {
				t.Fatalf("the held stop write came from %T (%v), want the pause timer", machine.Deciding(), machine.Deciding())
			}
			if tc.resumeFirst {
				r.resume()
			}
			if p, err := r.st.PauseByID(r.ctx, held.ID); err != nil || p.Ended() != tc.resumeFirst {
				t.Fatalf("at the stop write barrier, stored pause ended = %t (error %v), want %t", p.Ended(), err, tc.resumeFirst)
			}
			if c := readClaim(); c.State != supervise.StateLaunching || c.Locator != nil {
				t.Fatalf("at the stop write barrier, stored claim is %s with process %v, want a parked launch", c.State, c.Locator)
			}
			if got := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")); got != 0 {
				t.Fatalf("the parked wake started %d processes before the stop write, want 0", got)
			}

			release()
			t.Logf("the pause's stop transaction answered %v", testwait.ReceiveWithin(t, waitFor, "the stop transaction result", waitWhy, writeResult))
			testwait.ReceiveWithin(t, waitFor, "the pause timer to finish", waitWhy, timerDone)
			if !tc.resumeFirst {
				if c := readClaim(); c.State != supervise.StateQueued || c.Locator != nil {
					t.Fatalf("before resume, stored claim is %s with process %v, want queued with no process", c.State, c.Locator)
				}
				if stops := r.stopsOf(held.ID, worker.Token); len(stops) != 1 || stops[0] != (pauseStopRecord{end: store.PauseStopStopped, owed: true}) {
					t.Fatalf("before resume, stored stops = %+v, want one stopped with a launch owed", stops)
				}
				r.resume()
			}
			drained := make(chan struct{})
			sup.drained(worker.Token, drained)
			testwait.ReceiveWithin(t, waitFor, "the supervisor to handle the resume's events", waitWhy, drained)
			testwait.Returns(t, "the worker's launch decisions to finish", machine.Wait)

			spawns, resumes := rt.CallsOf("Spawn"), rt.CallsOf("Resume")
			if got := len(spawns) + len(resumes); got != 1 {
				t.Fatalf("replacement runtime launches = %d (%d resume, %d spawn), want 1", got, len(resumes), len(spawns))
			}
			if len(resumes) != 1 || resumes[0].Spec.Claim != worker.Token || resumes[0].Spec.ResumeSession != worker.Session {
				t.Fatalf("replacement did not resume the kept session %q of %s", worker.Session, worker.Token)
			}
			if c := readClaim(); c.Locator == nil || c.Generation <= worker.Generation {
				t.Fatalf("the replacement left generation %d with process %v, want a recorded process after generation %d", c.Generation, c.Locator, worker.Generation)
			}
		})
	}
}
