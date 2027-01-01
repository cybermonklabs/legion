package supervise

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const failureLimit = 20

func windowLimits(d *Deps) { d.Limits.LaunchFailures = failureLimit }

func windowHarnessOf(t *testing.T, c Claim, paced bool) *harness {
	t.Helper()
	h := newBareHarness(t)
	if paced {
		h.pace = pacedDeps(wakeRate)
		h.pace(&h.deps)
	}
	windowLimits(&h.deps)
	h.token = c.Token
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

func failBeforeReady(h *harness) {
	h.t.Helper()
	h.observe(runtime.Gone)
	h.advance(wakeInterval + wakePart)
}

func wantWaitingOutTheHour(h *harness, starts int, until time.Time) {
	h.t.Helper()
	h.wantStarts(h.token, starts)
	for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
		if c.State != StateLaunching || c.Locator != nil {
			h.t.Fatalf("%s is %s over %+v, want launching with no process while it waits out the hour", whose, c.State, c.Locator)
		}
	}
	h.wantNoFailure()
	if held := h.m.View().WakeWaiting; held == nil || held.Kind != WakeLaunchHeld || !held.At.Equal(until) {
		h.t.Fatalf("the claim's view names wake %+v, want a %s wake due at %s", held, WakeLaunchHeld, until)
	}
	if first, second := h.deps.WakePace.Pacer.Lengths(); first != 0 || second != 0 {
		h.t.Fatalf("the pacing's queues hold %d and %d places, want none: the claim takes no turn of either", first, second)
	}
}

func TestAnArchitectRetriesPastTheLaunchFailureLimitUntilAStopEndsIt(t *testing.T) {
	t.Parallel()
	child := rootClaim()
	child.Token, child.Issue = "legion-legion-legion-209-architect", "LEGION-209"
	for name, c := range map[string]Claim{"a root architect": rootClaim(), "a child architect": child} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := windowHarnessOf(t, c, true)
			h.launch()
			var failedAt []time.Time
			for launch := 1; launch < failureLimit; launch++ {
				failedAt = append(failedAt, h.clock.Now())
				failBeforeReady(h)
				h.wantStarts(h.token, launch+1)
			}
			failedAt = append(failedAt, h.clock.Now())
			h.observe(runtime.Gone)
			wantWaitingOutTheHour(h, failureLimit, failedAt[0].Add(time.Hour))

			h.advance(failedAt[0].Add(time.Hour).Sub(h.clock.Now()))
			h.wantStarts(h.token, failureLimit+1)
			h.observe(runtime.Gone)
			wantWaitingOutTheHour(h, failureLimit+1, failedAt[1].Add(time.Hour))
			h.wantBudgets(Budgets{LaunchFailures: failureLimit + 1})

			h.must(RequestStop{Claim: h.token, By: AskedByOperator})
			h.advance(3 * time.Hour)
			h.wantStarts(h.token, failureLimit+1)
			if got := h.claim().State; IsGone(got) || got == StateLaunching {
				t.Fatalf("the stopped architect is %s, want it neither ended nor launching", got)
			}
		})
	}
}

func TestAnArchitectsIssueIsToldEachTimeItsFailedLaunchesReachTheLimit(t *testing.T) {
	t.Parallel()
	const limit = 3
	for name, tc := range map[string]struct {
		c    Claim
		want []int
	}{
		"an architect": {rootClaim(), []int{limit, 2 * limit}},
		"a worker":     {queuedClaim(), nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newBareHarness(t)
			h.pace = pacedDeps(wakeRate)
			h.pace(&h.deps)
			h.deps.Limits.LaunchFailures = limit
			var told []int
			h.deps.ArchitectLaunchesFailing = func(c Claim) {
				if stored := h.store.load(c.Token); stored.Budgets.LaunchFailures != c.Budgets.LaunchFailures {
					t.Errorf("told at %d failed launches while the store holds %d: the issue is told only after the claim's write",
						c.Budgets.LaunchFailures, stored.Budgets.LaunchFailures)
				}
				told = append(told, c.Budgets.LaunchFailures)
			}
			h.token = tc.c.Token
			if _, err := h.store.PutClaim(h.ctx, tc.c); err != nil {
				t.Fatal(err)
			}
			h.start(tc.c)
			h.launch()
			for failures := 1; failures <= 2*limit && !IsGone(h.claim().State); failures++ {
				h.observe(runtime.Gone)
				if wake := h.m.View().WakeWaiting; wake != nil && wake.Kind == WakeLaunchHeld {
					h.advance(wake.At.Sub(h.clock.Now()))
					continue
				}
				h.advance(wakeInterval + wakePart)
			}
			if !slices.Equal(told, tc.want) {
				t.Fatalf("the issue was told at %v failed launches, want %v", told, tc.want)
			}
			if tc.want == nil {
				h.wantState(StateExhausted)
			}
		})
	}
}

func failedWithinTheHour(failures int) Claim {
	c := queuedClaim()
	c.State, c.Generation = StateFailed, failureLimit
	c.Budgets.LaunchFailures = failureLimit
	c.Failure, c.FailureCause, c.FailedAt = "launch failures ran out", CauseDied, epoch
	for i := range failures {
		c.LaunchFailureTimes = append(c.LaunchFailureTimes, epoch.Add(time.Duration(i-failures)*time.Minute))
	}
	return c
}

func TestALaunchThatFailsPastTheLimitWaitsOutTheWindow(t *testing.T) {
	t.Parallel()
	t.Run("the launches that end before ready within the hour hold the next one until the hour has passed", func(t *testing.T) {
		h := windowHarnessOf(t, queuedClaim(), true)
		h.launch()
		first := h.clock.Now()
		for launch := 1; launch < failureLimit; launch++ {
			failBeforeReady(h)
			h.wantStarts(h.token, launch+1)
		}
		h.observe(runtime.Gone)
		h.wantState(StateExhausted)
		h.wantStarts(h.token, failureLimit)

		h.advance(time.Minute)
		h.must(RequestRetry{Claim: h.token})
		wantWaitingOutTheHour(h, failureLimit, first.Add(time.Hour))
		h.wantBudgets(Budgets{})

		h.advance(first.Add(time.Hour - time.Second).Sub(h.clock.Now()))
		wantWaitingOutTheHour(h, failureLimit, first.Add(time.Hour))

		h.advance(time.Second)
		h.wantStarts(h.token, failureLimit+1)
		h.wantState(StateLaunching)

		second := first.Add(wakeInterval + wakePart)
		h.observe(runtime.Gone)
		wantWaitingOutTheHour(h, failureLimit+1, second.Add(time.Hour))
		h.wantBudgets(Budgets{LaunchFailures: 1})

		h.advance(second.Add(time.Hour - time.Millisecond).Sub(h.clock.Now()))
		wantWaitingOutTheHour(h, failureLimit+1, second.Add(time.Hour))
		h.advance(time.Millisecond)
		h.wantStarts(h.token, failureLimit+2)
	})

	t.Run("a controller's retry of the exhausted claim launches it at once with its count started over", func(t *testing.T) {
		h := windowHarnessOf(t, queuedClaim(), true)
		h.launch()
		for launch := 1; launch < failureLimit; launch++ {
			failBeforeReady(h)
		}
		h.observe(runtime.Gone)
		h.wantState(StateExhausted)

		h.advance(time.Minute)
		h.must(RequestAskedRetry{Claim: h.token, By: AskedByController})

		h.wantStarts(h.token, failureLimit+1)
		h.wantBudgets(Budgets{})
		if times := h.claim().LaunchFailureTimes; len(times) != 0 {
			t.Fatalf("the retried claim counts the failed launches %v, want none", times)
		}
		failBeforeReady(h)
		h.wantStarts(h.token, failureLimit+2)
	})

	t.Run("a controller's retry of a claim that waits out the hour launches it at once with its count started over", func(t *testing.T) {
		h := windowHarnessOf(t, failedWithinTheHour(failureLimit), true)
		h.must(RequestRetry{Claim: h.token})
		wantWaitingOutTheHour(h, 0, epoch.Add(40*time.Minute))

		h.must(RequestAskedRetry{Claim: h.token, By: AskedByController})

		h.wantStarts(h.token, 1)
		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{})
		if times := h.claim().LaunchFailureTimes; len(times) != 0 {
			t.Fatalf("the retried claim counts the failed launches %v, want none", times)
		}
		if stored := h.store.load(h.token); len(stored.LaunchFailureTimes) != 0 {
			t.Fatalf("the store counts the failed launches %v, want none", stored.LaunchFailureTimes)
		}
	})

	t.Run("a person's retry that empties the window of a claim the workflow's retry holds launches it", func(t *testing.T) {
		h := windowHarnessOf(t, failedWithinTheHour(failureLimit), true)
		h.must(RequestRetry{Claim: h.token})
		wantWaitingOutTheHour(h, 0, epoch.Add(40*time.Minute))

		if _, err := h.m.PrepareAskedRetry(h.ctx, AskedByOperator, false); err != nil {
			t.Fatalf("empty the window: %v", err)
		}
		h.advance(0)

		h.wantStarts(h.token, 1)
		h.wantState(StateLaunching)
		if stored := h.store.load(h.token); len(stored.LaunchFailureTimes) != 0 {
			t.Fatalf("the store counts the failed launches %v, want none", stored.LaunchFailureTimes)
		}
		if wake := h.m.View().WakeWaiting; wake != nil && wake.Kind == WakeLaunchHeld {
			t.Fatalf("the claim's view names the wake %+v, want no launch held", wake)
		}
	})

	t.Run("a person's retry that empties the window of a failed claim lets the workflow's retry launch it", func(t *testing.T) {
		h := windowHarnessOf(t, failedWithinTheHour(failureLimit), true)
		if _, err := h.m.PrepareAskedRetry(h.ctx, AskedByOperator, false); err != nil {
			t.Fatalf("empty the window: %v", err)
		}
		h.wantState(StateFailed)
		if stored := h.store.load(h.token); len(stored.LaunchFailureTimes) != 0 {
			t.Fatalf("the store counts the failed launches %v, want none", stored.LaunchFailureTimes)
		}

		h.must(RequestRetry{Claim: h.token})

		h.wantStarts(h.token, 1)
		h.wantState(StateLaunching)
	})

	t.Run("the project controller over the limit is held, and the operator's retry launches it", func(t *testing.T) {
		held := controllerClaim()
		held.State, held.Generation = StateFailed, failureLimit
		held.Budgets.LaunchFailures = failureLimit
		held.Failure, held.FailureCause, held.FailedAt = "launch failures ran out", CauseDied, epoch
		held.LaunchFailureTimes = failedWithinTheHour(failureLimit).LaunchFailureTimes
		h := windowHarnessOf(t, held, true)

		h.must(RequestRetry{Claim: h.token})
		wantWaitingOutTheHour(h, 0, epoch.Add(40*time.Minute))
		h.wantBudgets(Budgets{})

		h.must(RequestAskedRetry{Claim: h.token, By: AskedByOperator})

		h.wantStarts(h.token, 1)
		h.wantState(StateLaunching)
		if times := h.claim().LaunchFailureTimes; len(times) != 0 {
			t.Fatalf("the retried controller counts the failed launches %v, want none", times)
		}
	})

	readmitted := Readmission{Issue: "LEGION-209", Seq: 12}
	took := func(rs ...Readmission) Readmissions {
		taken := Readmissions{}
		for _, r := range rs {
			taken[r.Issue] = r.Seq
		}
		return taken
	}
	t.Run("a re-admission's start the outbox attempts three times within the hour launches the claim once", func(t *testing.T) {
		h := windowHarnessOf(t, failedWithinTheHour(failureLimit), true)
		refused := make([]fake.SpawnResult, failureLimit)
		for i := range refused {
			refused[i].Err = errBoom
		}
		h.rt.ScriptSpawn(refused...)

		for attempt := 1; attempt <= 3; attempt++ {
			if err := h.handle(RequestRetry{Claim: h.token, Readmission: readmitted}); err != nil && attempt > 1 {
				t.Fatalf("attempt %d of the re-admission's start answered %v, want nothing: the claim took the re-admission at the first", attempt, err)
			}
			if attempt == 1 {
				h.wantCalls("Spawn", failureLimit)
				h.wantState(StateExhausted)
			}
			h.advance(65 * time.Second)
		}

		h.wantCalls("Spawn", failureLimit)
		wantWaitingOutTheHour(h, failureLimit, epoch.Add(time.Hour))
		for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
			if !maps.Equal(c.Readmissions, took(readmitted)) || len(c.LaunchFailureTimes) != failureLimit {
				t.Fatalf("%s took the re-admissions %v and counts %d failed launches, want %+v taken and the %d failures since its reset",
					whose, c.Readmissions, len(c.LaunchFailureTimes), readmitted, failureLimit)
			}
		}

		later := Readmission{Issue: "LEGION-209", Seq: 15}
		h.must(RequestRetry{Claim: h.token, Readmission: later})

		h.wantCalls("Spawn", failureLimit+1)
		h.wantState(StateLaunching)
		if c := h.claim(); c.Locator == nil || !maps.Equal(c.Readmissions, took(later)) || len(c.LaunchFailureTimes) != 0 {
			t.Fatalf("after the later re-admission the claim runs %+v, took %v and counts %v, want a process, %+v taken and no failed launch",
				c.Locator, c.Readmissions, c.LaunchFailureTimes, later)
		}
		if wake := h.m.View().WakeWaiting; wake != nil && wake.Kind == WakeLaunchHeld {
			t.Fatalf("the claim's view names the wake %+v, want no launch held", wake)
		}
	})

	t.Run("a re-admission the claim took resets nothing after another issue's came between", func(t *testing.T) {
		child, root, older := readmitted, Readmission{Issue: "LEGION-208", Seq: 30}, Readmission{Issue: "LEGION-208", Seq: 21}
		h := windowHarnessOf(t, failedWithinTheHour(failureLimit), true)
		refused := make([]fake.SpawnResult, 2*failureLimit)
		for i := range refused {
			refused[i].Err = errBoom
		}
		h.rt.ScriptSpawn(refused...)

		for _, r := range []Readmission{child, root} {
			_ = h.handle(RequestRetry{Claim: h.token, Readmission: r})
			h.wantState(StateExhausted)
			h.advance(65 * time.Second)
		}
		h.wantCalls("Spawn", 2*failureLimit)
		if c := h.claim(); len(c.LaunchFailureTimes) != failureLimit {
			t.Fatalf("the claim counts %d failed launches, want the %d since the root's re-admission", len(c.LaunchFailureTimes), failureLimit)
		}

		for _, r := range []Readmission{child, older} {
			_ = h.handle(RequestRetry{Claim: h.token, Readmission: r})
			h.wantCalls("Spawn", 2*failureLimit)
			h.advance(65 * time.Second)
		}

		wantWaitingOutTheHour(h, 2*failureLimit, epoch.Add(time.Hour+65*time.Second))
		for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
			if !maps.Equal(c.Readmissions, took(child, root)) {
				t.Fatalf("%s holds the re-admissions %v, want %+v and %+v taken", whose, c.Readmissions, child, root)
			}
		}
	})

	t.Run("a re-admission's start releases a launch already held for its failed launches", func(t *testing.T) {
		h := windowHarnessOf(t, failedWithinTheHour(failureLimit), true)
		h.must(RequestRetry{Claim: h.token})
		wantWaitingOutTheHour(h, 0, epoch.Add(40*time.Minute))

		h.must(RequestRetry{Claim: h.token, Readmission: readmitted})

		h.wantStarts(h.token, 1)
		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{})
		if stored := h.store.load(h.token); len(stored.LaunchFailureTimes) != 0 || !maps.Equal(stored.Readmissions, took(readmitted)) {
			t.Fatalf("the store counts the failed launches %v and took %v, want none counted and %+v taken", stored.LaunchFailureTimes, stored.Readmissions, readmitted)
		}
	})

	t.Run("a re-admission a launching claim took resets nothing at a later start that names it", func(t *testing.T) {
		h := windowHarnessOf(t, queuedClaim(), true)
		h.launch()
		first := h.clock.Now()
		if err := h.m.TakeReadmission(h.ctx, readmitted); err != nil {
			t.Fatalf("take the re-admission: %v", err)
		}
		for launch := 1; launch < failureLimit; launch++ {
			failBeforeReady(h)
		}
		h.observe(runtime.Gone)
		h.wantState(StateExhausted)

		h.advance(time.Minute)
		h.must(RequestRetry{Claim: h.token, Readmission: readmitted})

		wantWaitingOutTheHour(h, failureLimit, first.Add(time.Hour))
		for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
			if !maps.Equal(c.Readmissions, took(readmitted)) || len(c.LaunchFailureTimes) != failureLimit {
				t.Fatalf("%s took the re-admissions %v and counts %d failed launches, want %+v taken and the %d failures since",
					whose, c.Readmissions, len(c.LaunchFailureTimes), readmitted, failureLimit)
			}
		}
	})

	t.Run("a re-admission taken by a claim that waits out the hour ends the hold", func(t *testing.T) {
		h := windowHarnessOf(t, failedWithinTheHour(failureLimit), true)
		h.must(RequestRetry{Claim: h.token})
		wantWaitingOutTheHour(h, 0, epoch.Add(40*time.Minute))

		if err := h.m.TakeReadmission(h.ctx, readmitted); err != nil {
			t.Fatalf("take the re-admission: %v", err)
		}
		h.advance(0)

		h.wantStarts(h.token, 1)
		h.wantState(StateLaunching)
		if stored := h.store.load(h.token); len(stored.LaunchFailureTimes) != 0 || !maps.Equal(stored.Readmissions, took(readmitted)) {
			t.Fatalf("the store counts the failed launches %v and took %v, want none counted and %+v taken", stored.LaunchFailureTimes, stored.Readmissions, readmitted)
		}
		if err := h.m.TakeReadmission(h.ctx, readmitted); err != nil {
			t.Fatalf("take the re-admission again: %v", err)
		}
		h.wantStarts(h.token, 1)
	})

	parkedWhileHeld := func(t *testing.T, taken Readmissions) *harness {
		t.Helper()
		held := failedWithinTheHour(failureLimit)
		held.Readmissions = taken
		h := windowHarnessOf(t, held, true)
		h.must(RequestRetry{Claim: h.token})
		wantWaitingOutTheHour(h, 0, epoch.Add(40*time.Minute))
		h.must(RequestEnd{Claim: h.token, Reason: "the tree of LEGION-209 is parked"})
		h.wantState(StateQueued)
		return h
	}

	t.Run("a re-admission's resume of a claim its tree's park suspended while it waited out the hour launches it at once", func(t *testing.T) {
		h := parkedWhileHeld(t, nil)

		h.must(RequestSpawn{Claim: h.token, Readmission: readmitted})

		h.wantStarts(h.token, 1)
		h.wantState(StateLaunching)
		if c := h.claim(); len(c.LaunchFailureTimes) != 0 || !maps.Equal(c.Readmissions, took(readmitted)) {
			t.Fatalf("the re-admitted claim counts the failed launches %v and took %v, want none and %+v", c.LaunchFailureTimes, c.Readmissions, readmitted)
		}
	})

	t.Run("a resume by rule of a re-admission the claim took waits out the hour, and a later one launches it", func(t *testing.T) {
		h := parkedWhileHeld(t, took(readmitted))

		h.must(RequestSpawn{Claim: h.token, Readmission: readmitted})
		wantWaitingOutTheHour(h, 0, epoch.Add(40*time.Minute))

		h.must(RequestEnd{Claim: h.token, Reason: "the tree of LEGION-209 is parked again"})
		h.wantState(StateQueued)
		later := Readmission{Issue: "LEGION-209", Seq: 15}
		h.must(RequestSpawn{Claim: h.token, Readmission: later})

		h.wantStarts(h.token, 1)
		h.wantState(StateLaunching)
		if c := h.claim(); len(c.LaunchFailureTimes) != 0 || !maps.Equal(c.Readmissions, took(later)) {
			t.Fatalf("the claim counts the failed launches %v and took %v, want none and %+v", c.LaunchFailureTimes, c.Readmissions, later)
		}
	})

	t.Run("a resume by rule no re-admission wrote waits out the hour", func(t *testing.T) {
		h := parkedWhileHeld(t, nil)

		h.must(RequestSpawn{Claim: h.token})

		wantWaitingOutTheHour(h, 0, epoch.Add(40*time.Minute))
	})

	t.Run("a death whose relaunch waits in the pacing keeps its charge's moment across a restart", func(t *testing.T) {
		h := pacedHarness(t, wakeRate)
		h.reach(StateIdle)
		queueAhead(h, 1)
		died := h.clock.Now()
		h.observe(runtime.Gone)
		h.wantWaitingWake(WakeLaunch)
		stored := h.store.load(h.token)
		if len(stored.LaunchFailureTimes) != 1 || !stored.LaunchFailureTimes[0].Equal(died) || stored.PendingCause != CauseDied ||
			stored.Budgets.LaunchFailures != 1 {
			t.Fatalf("while the death's relaunch waits the store counts %+v with the failed launches %v and %q pending, want its one charge at %s with died pending",
				stored.Budgets, stored.LaunchFailureTimes, stored.PendingCause, died)
		}

		restartBehindAWave(t, h)
		h.advance(10 * time.Minute)
		h.must(RecordedDeath{Claim: h.token, Generation: h.claim().Generation})

		if c := h.claim(); len(c.LaunchFailureTimes) != 1 || !c.LaunchFailureTimes[0].Equal(died) || c.Budgets.LaunchFailures != 1 {
			t.Fatalf("after the restart's replay the claim counts %+v with the failed launches %v, want the one death charged once, at %s",
				c.Budgets, c.LaunchFailureTimes, died)
		}
	})

	t.Run("a suspension of a claim that waits out the hour suspends it at once", func(t *testing.T) {
		h := windowHarnessOf(t, failedWithinTheHour(failureLimit), true)
		h.must(RequestRetry{Claim: h.token})
		wantWaitingOutTheHour(h, 0, epoch.Add(40*time.Minute))

		h.must(RequestEnd{Claim: h.token, Reason: "the daemon drains the issue"})

		h.wantState(StateQueued)
		if stored := h.store.load(h.token); stored.State != StateQueued {
			t.Fatalf("the store holds the claim %s, want it suspended", stored.State)
		}
		h.advance(time.Hour)
		h.wantStarts(h.token, 0)
	})

	t.Run("a launch the runtime refuses is tried no more once the hour holds the limit", func(t *testing.T) {
		h := windowHarnessOf(t, failedWithinTheHour(failureLimit-1), false)
		h.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom})

		if err := h.handle(RequestRetry{Claim: h.token}); !errors.Is(err, errBoom) {
			t.Fatalf("the retry answered %v, want the runtime's refusal of its one try", err)
		}

		h.wantCalls("Spawn", 1)
		h.wantState(StateLaunching)
		h.wantNoFailure()
		h.wantBudgets(Budgets{LaunchFailures: 1})
		if times := h.claim().LaunchFailureTimes; len(times) != failureLimit {
			t.Fatalf("the claim counts the failed launches %v, want %d", times, failureLimit)
		}
		h.advance(41*time.Minute - time.Second)
		h.wantCalls("Spawn", 1)
		h.advance(time.Second)
		h.wantCalls("Spawn", 2)
	})

	t.Run("a launch that reaches ready clears the count", func(t *testing.T) {
		h := windowHarnessOf(t, queuedClaim(), true)
		h.launch()
		for launch := 1; launch < failureLimit; launch++ {
			failBeforeReady(h)
		}
		h.connect()
		h.register()
		h.ready()
		if times := h.claim().LaunchFailureTimes; len(times) != 0 {
			t.Fatalf("the ready claim counts the failed launches %v, want none", times)
		}

		failBeforeReady(h)

		h.wantStarts(h.token, failureLimit+1)
		if times := h.claim().LaunchFailureTimes; len(times) != 1 {
			t.Fatalf("the claim counts the failed launches %v after the ready, want the one death since", times)
		}
	})

	t.Run("a launch a suspension cancels adds nothing", func(t *testing.T) {
		h := windowHarnessOf(t, queuedClaim(), false)
		h.launch()
		started, cut := make(chan struct{}), make(chan error, 1)
		h.rt.OnSpawn = func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			cut <- ctx.Err()
			return ctx.Err()
		}
		dying := make(chan error, 1)
		go func() {
			dying <- h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}})
		}()
		testwait.Receive(t, "the relaunch at the runtime", started)
		suspended := make(chan error, 1)
		go func() {
			suspended <- h.handle(RequestEnd{Claim: h.token, Reason: "the daemon suspended it"})
		}()
		if err := testwait.Receive(t, "the relaunch's cut", cut); err == nil {
			t.Fatal("the relaunch ran to completion, want it cut short by the suspension")
		}
		testwait.Receive(t, "the death's decision", dying)
		if err := testwait.Receive(t, "the suspension's answer", suspended); err != nil {
			t.Fatalf("the suspend answered %v, want the claim suspended", err)
		}
		h.rt.OnSpawn = nil

		h.wantState(StateQueued)
		h.wantBudgets(Budgets{LaunchFailures: 1})
		if times := h.claim().LaunchFailureTimes; len(times) != 1 {
			t.Fatalf("the claim counts the failed launches %v, want the one death and not the relaunch the suspension cut short", times)
		}
	})

	t.Run("a launch the daemon's stop cancels adds nothing", func(t *testing.T) {
		h := windowHarnessOf(t, queuedClaim(), false)
		h.launch()
		started := make(chan struct{})
		h.rt.OnSpawn = func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		}
		stopping, stop := context.WithCancel(h.ctx)
		dying := make(chan error, 1)
		go func() {
			dying <- h.m.Handle(stopping, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}})
		}()
		testwait.Receive(t, "the relaunch at the runtime", started)
		stop()
		if err := testwait.Receive(t, "the cut relaunch's answer", dying); !errors.Is(err, context.Canceled) {
			t.Fatalf("the relaunch the stop cut short answered %v, want its context's cancellation", err)
		}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.rt.OnSpawn = nil

		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{LaunchFailures: 1})
		if times := h.claim().LaunchFailureTimes; len(times) != 1 {
			t.Fatalf("the claim counts the failed launches %v, want the one death and not the relaunch the stop cut short", times)
		}
	})

	t.Run("an end the charge policy exempts adds nothing", func(t *testing.T) {
		r := newByIDRig(t, byIDQueued(0), func(h *harness) {
			olderLauncher(h)
			windowLimits(&h.deps)
		})
		r.startByAgentLookup()

		r.observe(runtime.Gone)

		if ends := r.records.prefixed(unchargedEndLine); len(ends) != 1 {
			t.Fatalf("the end was logged %d times by %q, want once: an end the policy charges nothing", len(ends), unchargedEndLine)
		}
		r.wantBudgets(Budgets{})
		if times := r.claim().LaunchFailureTimes; len(times) != 0 {
			t.Fatalf("the claim counts the failed launches %v, want none for an end the policy exempts", times)
		}
	})
}
