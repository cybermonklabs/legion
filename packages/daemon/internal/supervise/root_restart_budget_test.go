package supervise

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// rootRestartLimit is the launch failure limit of these tests: two failed launches of the hour fill it.
const rootRestartLimit = 2

// A root architect that the workflow starts again after a failure no failure budget counts, here a system prompt
// too large to launch at every launch, takes each such start as a failed launch of the hour once the start passes
// the launch hold. Once the hour holds as many as the limit, the next start is held until the oldest is an hour old,
// as INFRA-3570 holds an architect at the launch limit, so a failure that stays cannot start the architect again at
// once forever. The starts leave the claim's launch failures alone, which INFRA-3570 tells the issue about. A retry
// with no outbox row, which a person or the controller asks now, and the start of a child architect count nothing.
func TestARootArchitectsStartsAfterAFailureNoBudgetCountsSpendItsLaunchBudget(t *testing.T) {
	t.Parallel()
	child := rootClaim()
	child.Token, child.Issue = "legion-legion-legion-209-architect", "LEGION-209"
	// after is what each of the three starts leaves: the failed launches of the hour, the launches in all (the first
	// launch is one), and whether the start waits in the launch hold.
	type after struct {
		hour, spawns int
		held         bool
	}
	for _, tc := range []struct {
		name  string
		claim Claim
		row   func(start int) int64
		want  []after
	}{
		{name: "the workflow's starts of a root architect", claim: rootClaim(), row: func(start int) int64 { return int64(start) },
			want: []after{{hour: 1, spawns: 2}, {hour: 2, spawns: 3}, {hour: 2, spawns: 3, held: true}}},
		{name: "control: retries of a root architect with no outbox row", claim: rootClaim(), row: func(int) int64 { return 0 },
			want: []after{{hour: 0, spawns: 2}, {hour: 0, spawns: 3}, {hour: 0, spawns: 4}}},
		{name: "control: the workflow's starts of a child architect", claim: child, row: func(start int) int64 { return int64(start) },
			want: []after{{hour: 0, spawns: 2}, {hour: 0, spawns: 3}, {hour: 0, spawns: 4}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newBareHarness(t)
			h.deps.Limits.LaunchFailures = rootRestartLimit
			h.token = tc.claim.Token
			if _, err := h.store.PutClaim(h.ctx, tc.claim); err != nil {
				t.Fatal(err)
			}
			h.start(tc.claim)
			for range len(tc.want) + 1 {
				h.rt.ScriptSpawn(fake.SpawnResult{Err: architectFrameRefusal()})
			}
			_ = h.handle(RequestSpawn{Claim: tc.claim.Token})
			h.wantState(StateFailed)
			h.wantBudgets(Budgets{})
			for i, want := range tc.want {
				start := i + 1
				_ = h.handle(RequestRetry{Claim: tc.claim.Token, Row: tc.row(start)})
				got := h.claim()
				wake := h.m.View().WakeWaiting
				held := got.State == StateLaunching && wake != nil && wake.Kind == WakeLaunchHeld
				if res := (after{hour: len(got.LaunchFailureTimes), spawns: len(h.calls("Spawn")), held: held}); res != want || got.Budgets != (Budgets{}) {
					t.Fatalf("after start %d the claim is %s with %+v and budgets %+v, want %+v and nothing charged: a start counts as a failed "+
						"launch of the hour once it launches, and with %d of them in the hour the next start is held",
						start, got.State, res, got.Budgets, want, rootRestartLimit)
				}
				if want.held {
					continue
				}
				h.wantState(StateFailed)
				if strings.HasPrefix(got.Failure, LaunchFailuresRanOut) || !strings.Contains(got.Failure, "charged no launch failure") {
					t.Fatalf("after start %d the claim fails with %q, want the system prompt too large to launch alone", start, got.Failure)
				}
			}
		})
	}
}

// A root architect keeps its failed launches of the hour through ready, so a failure soon after each ready counts
// toward the hold of its starts. Here each of three provider errors that cannot clear fails the architect while it
// works, soon after its ready: with a limit of two, the starts after the first two failures launch at once and fill
// the hour, and the start after the third is held.
func TestARootArchitectsStartsAfterFailuresSoonAfterReadyFillTheHour(t *testing.T) {
	t.Parallel()
	h := workingClaimOf(t, rootClaim(), func(d *Deps) { d.Limits.LaunchFailures = rootRestartLimit })
	// after is what the start after each failure leaves: the failed launches of the hour, the launches in all (the
	// first launch is one; a start resumes the architect's session, so a launch is a Spawn or a Resume), and whether
	// the start waits in the launch hold.
	type after struct {
		hour, launches int
		held           bool
	}
	for i, want := range []after{{hour: 1, launches: 2}, {hour: 2, launches: 3}, {hour: 2, launches: 3, held: true}} {
		failure := i + 1
		h.errorTurn(StreamPromptResult{Error: "invalid_request_error", HTTPStatus: 400})
		if got := h.claim(); got.State != StateFailed || !strings.Contains(got.Failure, "a provider error that cannot clear") {
			t.Fatalf("failure %d leaves the claim %s with failure %q, want it failed for the provider error", failure, got.State, got.Failure)
		}
		_ = h.handle(RequestRetry{Claim: h.token, Row: int64(failure)})
		got := h.claim()
		wake := h.m.View().WakeWaiting
		res := after{hour: len(got.LaunchFailureTimes), launches: len(h.calls("Spawn")) + len(h.calls("Resume")),
			held: got.State == StateLaunching && wake != nil && wake.Kind == WakeLaunchHeld}
		if res != want || got.Budgets != (Budgets{}) {
			t.Fatalf("the start after failure %d leaves the claim %s with %+v and budgets %+v, want %+v and nothing charged",
				failure, got.State, res, got.Budgets, want)
		}
		if want.held {
			return
		}
		h.relaunched()
		// The architect's task stays owed through the failure, so the relaunched architect is prompted with it again.
		h.wantPrompts(failure + 1)
		h.must(StreamTurnStart{Claim: h.token})
	}
}

// A root architect held at its launch failure limit, outside its acceptance, is launched again once the hour passes.
// With a limit of one, a provider error that cannot clear fails the architect while it works, and the workflow's
// start after it launches at once and is the hour's failed launch. The same error fails the next run soon after its
// ready; the start after it is held until that failed launch is an hour old, and then launches.
func TestARootArchitectHeldAtItsLimitIsLaunchedAgainOnceTheHourPasses(t *testing.T) {
	t.Parallel()
	h := workingClaimOf(t, rootClaim(), func(d *Deps) { d.Limits.LaunchFailures = 1 })
	// A start resumes the architect's session, so a launch is a Spawn or a Resume.
	launches := func() int { return len(h.calls("Spawn")) + len(h.calls("Resume")) }
	h.errorTurn(StreamPromptResult{Error: "invalid_request_error", HTTPStatus: 400})
	_ = h.handle(RequestRetry{Claim: h.token, Row: 1})
	if got := launches(); got != 2 {
		t.Fatalf("premise: after the start after the first failure the architect was launched %d times in all, want 2: it launches at once", got)
	}
	h.relaunched()
	h.wantPrompts(2)
	h.must(StreamTurnStart{Claim: h.token})
	h.errorTurn(StreamPromptResult{Error: "invalid_request_error", HTTPStatus: 400})
	_ = h.handle(RequestRetry{Claim: h.token, Row: 2})
	if got, wake := launches(), h.m.View().WakeWaiting; got != 2 || wake == nil || wake.Kind != WakeLaunchHeld {
		t.Fatalf("the start after the second failure left %d launches in all and wake %+v, want 2 and a %s wake: the hour holds the "+
			"limit of one failed launch", got, wake, WakeLaunchHeld)
	}
	// The rig moves its clock by literal durations, not by launchFailureWindow, so a window other than the hour fails here.
	h.advance(59 * time.Minute)
	if got := launches(); got != 2 {
		t.Fatalf("59m after the held start the architect was launched %d times in all, want 2: the hour's failed launch is not an "+
			"hour old yet", got)
	}
	h.advance(time.Minute)
	if got := launches(); got != 3 {
		t.Fatalf("an hour after the held start the architect was launched %d times in all, want 3: the hold ends when the hour's "+
			"failed launch is an hour old", got)
	}
}
