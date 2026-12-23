package supervise

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

const promptBound = 500 * time.Millisecond

func promptly[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	return testwait.ReceiveWithin(t, promptBound, what, "it waits on another role's session load", ch)
}

func (h *harness) claimPromptly(r *podRole) Claim {
	h.t.Helper()
	read := make(chan Claim, 1)
	go func() { read <- r.m.Claim() }()
	return promptly(h.t, string(r.token)+"'s Claim, read through its machine's lock", read)
}

func (h *harness) postPromptly(r *podRole, ev Event) error {
	h.t.Helper()
	return promptly(h.t, fmt.Sprintf("the answer to %T of %s", ev, r.token), h.postAsync(r.m, ev))
}

func (h *harness) wantNoStartsAfter(roles ...*podRole) {
	h.t.Helper()
	before := make([]int, len(roles))
	for i, r := range roles {
		before[i] = h.starts(r.token)
	}
	h.clock.Advance(podLoadBound + podLoadSettle)
	for i, r := range roles {
		testwait.Returns(h.t, "the decisions in flight of "+string(r.token)+"'s machine to end", r.m.Wait)
		if got := h.starts(r.token); got != before[i] {
			h.t.Fatalf("the runtime was asked to start %s %d times, want %d: nothing is left to start", r.token, got, before[i])
		}
	}
	if waiting := h.podWaiting(); len(waiting) > 0 {
		h.t.Fatalf("starts waiting for the pod = %v, want none", waiting)
	}
}

func (h *harness) waitingTrio() (first, second, third *podRole) {
	h.t.Helper()
	first, second, third = h.podRole(claim.RoleArchitect, StateSuspended), h.podRole(claim.RoleImplementer, StateSuspended),
		h.podRole(claim.RoleTester, StateSuspended)
	h.mustPostTo(first.m, RequestResume{Claim: first.token, By: SuspendedByOperator})
	h.wantStarts(first.token, 1)
	for _, r := range []*podRole{second, third} {
		h.parks(r, RequestResume{Claim: r.token, By: SuspendedByOperator}, 0)
	}
	return first, second, third
}

func (h *harness) stopsWithoutWaiting(second *podRole, ev Event, state ClaimState) {
	h.t.Helper()
	if c := h.claimPromptly(second); c.State != StateLaunching || c.Locator != nil {
		h.t.Fatalf("%s is %s recording %+v while its start waits at the gate, want launching with no process", second.token, c.State, c.Locator)
	}
	if err := h.postPromptly(second, ev); err != nil {
		h.t.Fatalf("%T of %s, whose start waits at the gate: %v", ev, second.token, err)
	}
	if c := h.claimPromptly(second); c.State != state {
		h.t.Fatalf("%s is %s after %T, want %s", second.token, c.State, ev, state)
	}
	h.wantStarts(second.token, 0)
	if waiting := h.podWaiting(); slices.Contains(waiting, second.token) {
		h.t.Fatalf("starts waiting for the pod = %v after %T of %s, want its start out of the queue", waiting, ev, second.token)
	}
	if lines := h.podRecords(podLaunchCutShortLine, second.token); len(lines) != 1 {
		h.t.Fatalf("cut-short lines of %s = %d, want 1", second.token, len(lines))
	}
}

func aSuspensionOfTheWaitingClaim(t *testing.T) {
	h := podHarness(t, "")
	first, second, third := h.waitingTrio()

	h.stopsWithoutWaiting(second, RequestSuspend{Claim: second.token, By: SuspendedByOperator, Reason: "a person stops the role"}, StateSuspended)

	h.loadEnds(first)
	h.wantGrantedStart(third, 1)
	h.wantStartLine(third.token, podIssue, &podWait{claim: first.token, waited: podLoadSettle, endedBy: "load end"})
	h.wantStarts(second.token, 0)
}

func aRetirementOfTheWaitingClaim(t *testing.T) {
	h := podHarness(t, "")
	first, second, third := h.waitingTrio()

	h.stopsWithoutWaiting(second, RequestStop{Claim: second.token, By: SuspendedByOperator}, StateRetired)

	h.clock.Advance(testProbe)
	testwait.Returns(t, "the second role's machine's decisions in flight to end", second.m.Wait)
	h.wantClaimState(second, StateRetired)
	h.wantStarts(second.token, 0)
	h.loadEnds(first)
	h.wantGrantedStart(third, 1)
	h.wantStartLine(third.token, podIssue, &podWait{claim: first.token, waited: testProbe + podLoadSettle, endedBy: "load end"})
	h.wantStarts(second.token, 0)
}

func aReleaseOfThePodDuringAWait(t *testing.T) {
	h := podHarness(t, "")
	first, second, third := h.waitingTrio()

	release := func(r *podRole) Event {
		return RequestSuspend{Claim: r.token, By: SuspendedByReleased, Reason: "the issue's idle pod is released"}
	}
	h.stopsWithoutWaiting(second, release(second), StateSuspended)

	if err := promptly(t, "the loading claim's release", h.postAsync(first.m, release(first))); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the loading claim's release answered %v, want %v", err, ErrSuspendHeld)
	}
	h.wantClaimState(first, StateLaunching)
	if waiting := h.podWaiting(); !slices.Equal(waiting, []claim.Token{third.token}) {
		t.Fatalf("starts waiting for the pod = %v, want the third role's alone", waiting)
	}

	h.registered(first)
	h.mustPostTo(first.m, RequestReady{Claim: first.token, Generation: first.m.View().Claim.Generation, Session: first.session})
	h.wantClaimState(first, StateSuspended)
	h.wantLoadEndLine(first.token, podIssue, podLoadWant{endedBy: "suspension", registered: true})
	h.wantGrantedStart(third, 1)
	h.wantStartLine(third.token, podIssue, &podWait{claim: first.token, endedBy: "suspension"})
	for _, r := range []*podRole{first, second} {
		if by := r.m.View().Claim.SuspendedBy; by != SuspendedByReleased {
			t.Fatalf("%s is suspended by %q, want %q", r.token, by, SuspendedByReleased)
		}
	}
	h.wantNoStartsAfter(first, second)
}

func aDeletionOfThePodDuringAWait(t *testing.T) {
	h := podHarness(t, "")
	first, second, third := h.waitingTrio()

	closed := func(r *podRole) Event { return RequestIssueClose{Claim: r.token} }
	h.stopsWithoutWaiting(second, closed(second), StateRetired)

	if err := promptly(t, "the loading claim's close", h.postAsync(first.m, closed(first))); err != nil {
		t.Fatalf("the loading claim's close: %v", err)
	}
	h.wantClaimState(first, StateRetired)
	h.wantLoadEndLine(first.token, podIssue, podLoadWant{endedBy: "retirement"})
	h.wantCalls("Release", 2)

	h.wantGrantedStart(third, 1)
	h.wantStartLine(third.token, podIssue, &podWait{claim: first.token, endedBy: "retirement"})

	for _, r := range []*podRole{first, second} {
		if c := r.m.View().Claim; c.Session != r.session || c.SessionFile != r.sessionFile || c.Locator != nil {
			t.Fatalf("%s is %+v after the close, want it retired with its session and resume path kept and no locator", r.token, c)
		}
	}
	h.wantNoStartsAfter(first, second)
}

func aCloseOfTheTreeDuringAWait(t *testing.T) {
	h := podHarness(t, "")
	first, second, third := h.waitingTrio()

	h.stopsWithoutWaiting(second, RequestTreeClose{Claim: second.token}, StateRetired)

	h.loadEnds(first)
	h.wantGrantedStart(third, 1)
	h.wantStartLine(third.token, podIssue, &podWait{claim: first.token, waited: podLoadSettle, endedBy: "load end"})
	h.wantStarts(second.token, 0)
}

func aGrantAfterTheDaemonsStop(t *testing.T) {
	h := podHarness(t, "")
	stopping, stop := context.WithCancel(h.ctx)
	t.Cleanup(stop)
	first := h.podRole(claim.RoleArchitect, StateSuspended)
	second := h.podRoleUnder(stopping, claim.RoleImplementer, StateSuspended)
	third := h.podRole(claim.RoleTester, StateSuspended)
	h.mustPostTo(first.m, RequestResume{Claim: first.token, By: SuspendedByOperator})
	for _, r := range []*podRole{second, third} {
		h.parks(r, RequestResume{Claim: r.token, By: SuspendedByOperator}, 0)
	}

	stop()
	if waiting := h.podWaiting(); !slices.Equal(waiting, []claim.Token{second.token, third.token}) {
		t.Fatalf("starts waiting for the pod = %v after the second's machine stopped, want the second's and the third's", waiting)
	}

	h.loadEnds(first)
	h.wantGrantedStart(third, 1)
	h.wantStartLine(third.token, podIssue, &podWait{claim: second.token, waited: podLoadSettle, endedBy: "failed launch"})
	h.wantStarts(second.token, 0)
	h.postsReturned()
	if lines := h.podRecords(podLaunchCutShortLine, second.token); len(lines) != 1 {
		t.Fatalf("cut-short lines of the stopped role = %d, want 1", len(lines))
	}
	h.wantClaimState(second, StateLaunching)
}

func aGrantedStartCutBeforeItRan(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cut   func(h *harness, r *podRole) error
		state ClaimState
		ended string
	}{
		{name: "a suspension", state: StateSuspended, ended: "suspension", cut: func(h *harness, r *podRole) error {
			return h.postPromptly(r, RequestSuspend{Claim: r.token, By: SuspendedByOperator, Reason: "a person stops the role"})
		}},
		{name: "a retirement", state: StateRetired, ended: "retirement", cut: func(h *harness, r *podRole) error {
			return h.postPromptly(r, RequestStop{Claim: r.token, By: SuspendedByOperator})
		}},
		{name: "a close of the issue", state: StateRetired, ended: "retirement", cut: func(h *harness, r *podRole) error {
			return h.postPromptly(r, RequestIssueClose{Claim: r.token})
		}},
		{name: "a failure of its claim", state: StateFailed, ended: "process end", cut: func(h *harness, r *podRole) error {
			return h.postPromptly(r, RequestTurnOutcome{Claim: r.token, Generation: r.m.View().Claim.Generation, Sequence: 1,
				Refused: true, Message: "400 the provider refused the turn", HTTPStatus: 400, Unprompted: true})
		}},
		{name: "another park", state: StateLaunching, ended: "failed launch", cut: func(h *harness, r *podRole) error {
			return h.insideDecision(r.m, func() error {
				pacer := NewPacer(wakepace.New(1, 1, func(time.Duration) time.Duration { return time.Hour }), h.clock)
				pacer.Join(wakepace.Second)
				place := pacer.Join(wakepace.Second)
				if _, out := r.m.bindWake(place); out {
					return errors.New("the place behind the bucket's one token was let out at its join")
				}
				return r.m.waitOnMachine(h.ctx, &wake{place: place, joined: h.clock.Now(), kind: WakeLaunch, state: StateLaunching,
					run: func(context.Context) error { return nil }})
			})
		}},
		{name: "a decision that drops the wake alone", state: StateLaunching, ended: "failed launch", cut: func(h *harness, r *podRole) error {
			return h.insideDecision(r.m, func() error {
				r.m.wake = nil
				return nil
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := podHarness(t, "")
			first := h.podRole(claim.RoleArchitect, StateSuspended)
			held := make(chan struct{})
			release := sync.OnceFunc(func() { close(held) })
			t.Cleanup(release)
			h.deps.Worker = func(ctx context.Context) context.Context { <-held; return ctx }
			second := h.podRole(claim.RoleImplementer, StateSuspended)
			h.deps.Worker = nil
			third := h.podRole(claim.RoleTester, StateSuspended)
			h.mustPostTo(first.m, RequestResume{Claim: first.token, By: SuspendedByOperator})
			for _, r := range []*podRole{second, third} {
				h.parks(r, RequestResume{Claim: r.token, By: SuspendedByOperator}, 0)
			}
			parked := second.m.View().Claim.Generation
			h.loadEnds(first)
			if waiting := h.podWaiting(); !slices.Equal(waiting, []claim.Token{third.token}) {
				t.Fatalf("starts waiting for the pod = %v once the second's start was granted, want the third's alone", waiting)
			}

			if err := tc.cut(h, second); err != nil {
				t.Fatalf("%s of the second, whose granted start has not run: %v", tc.name, err)
			}
			h.wantClaimState(second, tc.state)
			h.wantGrantedStart(third, 1)
			h.wantStartLine(third.token, podIssue, &podWait{claim: second.token, waited: podLoadSettle, endedBy: tc.ended})
			lines := h.podRecords(podLaunchCutShortLine, second.token)
			if len(lines) != 1 {
				t.Fatalf("cut-short lines of the second = %d, want 1", len(lines))
			}
			h.wantAttr(lines[0], "by", tc.ended)
			h.wantAttr(lines[0], "generation", fmt.Sprint(parked))

			release()
			testwait.Eventually(t, "the second's grant to reach its machine", func() bool {
				return len(h.podRecords("supervise: dropped a stale event", second.token)) == 1
			})
			testwait.Returns(t, "the second role's machine's decisions in flight to end", second.m.Wait)
			h.wantStarts(second.token, 0)
			h.wantClaimState(second, tc.state)
		})
	}
}

func aRelaunchThatWaitsStopsAtThePark(t *testing.T) {
	h := podHarness(t, "")
	first, second := h.podRole(claim.RoleArchitect, StateSuspended), h.podRole(claim.RoleImplementer, StateSuspended)
	h.runs(second)
	replaced := *second.m.View().Claim.Locator
	h.mustPostTo(first.m, RequestResume{Claim: first.token, By: SuspendedByOperator})
	h.wantStarts(first.token, 1)

	h.parks(second, RuntimeObservation{Observation: runtime.Observation{Locator: replaced, Kind: runtime.StaleAddress, At: h.clock.Now()}}, 1)
	if stops := h.calls("Suspend"); len(stops) != 1 || stops[0].Locator != replaced {
		t.Fatalf("stops = %+v while the relaunch waits at the gate, want the one stop of the process it let go, %+v", stops, replaced)
	}

	if err := h.postPromptly(second, RequestSuspend{Claim: second.token, By: SuspendedByOperator, Reason: "a person stops the role"}); err != nil {
		t.Fatalf("suspend the second, whose relaunch waits at the gate: %v", err)
	}
	if c := h.claimPromptly(second); c.State != StateSuspended || c.Locator != nil {
		t.Fatalf("the second is %s recording %+v after the suspension, want it suspended with no process", c.State, c.Locator)
	}
	if stops := h.calls("Suspend"); len(stops) != 1 || stops[0].Locator != replaced {
		t.Fatalf("stops = %+v after the suspension, want the stop the park made of the process the relaunch let go, %+v, and no other", stops, replaced)
	}
	h.wantStarts(second.token, 1)
	h.wantNoStartsAfter(second)
}

func aResumeParkedOverARefusedStop(t *testing.T) {
	h := podHarness(t, "")
	first, second := h.podRole(claim.RoleArchitect, StateSuspended), h.podRole(claim.RoleImplementer, StateSuspended)
	h.runs(second)
	ran := *second.m.View().Claim.Locator
	h.mustPostTo(second.m, RequestSuspend{Claim: second.token, By: SuspendedByOperator, Reason: "a person stops the role"})
	h.mustPostTo(first.m, RequestResume{Claim: first.token, By: SuspendedByOperator})
	h.wantStarts(first.token, 1)
	h.rt.FailSuspend(errors.New("the runtime refused the stop"))

	if err := h.postPromptly(second, RequestResume{Claim: second.token, By: SuspendedByOperator}); err != nil {
		t.Fatalf("the operator's resume of the second, whose launch parks over a stop the runtime refused, answered %v, want no failure", err)
	}
	h.wantWaitsForPod(second, 1)
	if stops := h.calls("Suspend"); len(stops) != 2 || stops[1].Locator != ran {
		t.Fatalf("stops = %+v, want the suspension's and then the park's of the process the launch let go, %+v", stops, ran)
	}
	second.m.mu.Lock()
	unconfirmed := second.m.stopUnconfirmed
	second.m.mu.Unlock()
	if !unconfirmed {
		t.Fatal("the stop the runtime refused at the park is not recorded as unconfirmed")
	}
	const refusedLine = "supervise: the runtime did not confirm the stop of the process this launch let go; the launch waits for its issue pod's start all the same"
	if lines := h.podRecords(refusedLine, second.token); len(lines) != 1 || lines[0].level != slog.LevelWarn {
		t.Fatalf("the lines saying the runtime refused the park's stop = %+v, want one at Warn", lines)
	}

	h.rt.FailSuspend(nil)
	h.loadEnds(first)
	h.wantGrantedStart(second, 2)
	h.wantClaimState(second, StateLaunching)
}

func pausedPodWithAWaitingStart(t *testing.T) (h *harness, first, second *podRole, flag *pauseFlag, stops *stopTransaction) {
	t.Helper()
	h = podHarness(t, "")
	flag, stops = &pauseFlag{}, &stopTransaction{store: h.store}
	h.deps.Paused, h.deps.PauseStopped = flag.Paused, stops.PauseStopped
	first = h.podRole(claim.RoleArchitect, StateSuspended)
	second = h.podRole(claim.RoleImplementer, StateSuspended)
	h.mustPostTo(first.m, RequestResume{Claim: first.token, By: SuspendedByOperator})
	h.wantStarts(first.token, 1)
	h.parks(second, RequestResume{Claim: second.token, By: SuspendedByOperator}, 0)
	flag.set(7)
	return h, first, second, flag, stops
}

func pauseStopPosted(r *podRole) bool {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	_, posted := r.m.timers[TimerPause]
	return posted
}

func grantedDuringAPause(t *testing.T) (h *harness, second *podRole, flag *pauseFlag, stops *stopTransaction) {
	t.Helper()
	h, first, second, flag, stops := pausedPodWithAWaitingStart(t)
	h.loadEnds(first)
	testwait.Eventually(t, "the second's grant, during the pause, to start its process or to post its stop for the pause", func() bool {
		return h.starts(second.token) > 0 || pauseStopPosted(second)
	})
	testwait.Returns(t, "the second role's machine's decisions in flight to end", second.m.Wait)
	if n := h.starts(second.token); n != 0 {
		t.Fatalf("the runtime was asked to start the second %d times, want none: its start was granted while the project was paused", n)
	}
	if holder := h.podHolder(); holder != "" {
		t.Fatalf("the pod's start is held by %s once the pause's gate took the second's launch, want it free", holder)
	}
	if lines := h.podRecords(podLaunchCutShortLine, second.token); len(lines) != 1 {
		t.Fatalf("cut-short lines of the second = %d, want 1", len(lines))
	} else {
		h.wantAttr(lines[0], "by", "failed launch")
	}
	return h, second, flag, stops
}

func aGrantWhileTheProjectIsPaused(t *testing.T) {
	h, second, _, stops := grantedDuringAPause(t)

	h.clock.Advance(0)
	testwait.Returns(t, "the second role's machine's decisions in flight to end", second.m.Wait)
	if c := second.m.View().Claim; c.State != StateSuspended || c.SuspendedBy != SuspendedByReleased || c.Locator != nil {
		t.Fatalf("the second is %s by %q recording %+v, want it stopped for the pause with no process", c.State, c.SuspendedBy, c.Locator)
	}
	h.wantStarts(second.token, 0)
	stops.wantStops(t, stopCall{stop: PauseStop{Pause: 7, LaunchOwed: true}, landed: true})
	if waiting := h.podWaiting(); len(waiting) != 0 {
		t.Fatalf("starts waiting for the pod = %v, want none", waiting)
	}
}

func aGrantWhoseLaunchThePauseLetsOut(t *testing.T) {
	h, second, flag, stops := grantedDuringAPause(t)
	parked := second.m.View().Claim.Generation

	flag.set(0)
	h.clock.Advance(0)
	h.wantGrantedStart(second, 1)
	if c := second.m.View().Claim; c.State != StateLaunching || c.Locator == nil || c.Generation != parked+1 {
		t.Fatalf("the second is %s at generation %d recording %+v, want it launching a fresh try (generation %d) with its process", c.State,
			c.Generation, c.Locator, parked+1)
	}
	if holder := h.podHolder(); holder != second.token {
		t.Fatalf("the pod's start is held by %q, want the second's load to hold it", holder)
	}
	h.wantStartLine(second.token, podIssue, nil)
	stops.wantStops(t)
	if lines := h.podRecords(WakeRanMessage, second.token); len(lines) != 1 {
		t.Fatalf("wake lines of the second = %d, want the one its resume wrote at the wake gate", len(lines))
	}
}
