package supervise

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// TestAClaimLaunchRefusedBecauseItsIssueLeftTheTreeWaitsAtTheProbeChargingNothing refuses a launch because its issue
// left the tree. The launch is tried again at the probe interval and charges no failure, also where the claim already
// holds one failure less than the limit. Any other launch error still charges one.
func TestAClaimLaunchRefusedBecauseItsIssueLeftTheTreeWaitsAtTheProbeChargingNothing(t *testing.T) {
	t.Parallel()
	leftTree := func(c Claim) error {
		return fmt.Errorf("spawn %s: %w: sandbox legion-legion-%s stays with tree LEGION-300, which its issue is in; a launch of tree %s does not take it back",
			c.Token, runtime.ErrLaunchOfLeftTree, strings.ToLower(c.Issue), c.Tree)
	}
	childArchitect := rootClaim()
	childArchitect.Token, childArchitect.Issue = "legion-legion-legion-209-architect", "LEGION-209"
	for name, row := range map[string]struct {
		claim    Claim
		failures int
		refusal  func(Claim) error
		charges  bool
	}{
		"a claim with no launch failures": {claim: queuedClaim(), refusal: leftTree},
		"a child's architect whose restart holds launch failures one short of the limit": {claim: childArchitect,
			failures: testLimits().LaunchFailures - 1, refusal: leftTree},
		"MUSTPASS: another launch error still charges one launch failure": {claim: queuedClaim(), charges: true,
			refusal: func(c Claim) error { return fmt.Errorf("spawn %s: the runtime failed", c.Token) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newBareHarness(t)
			obligation := StartObligation{Project: "LEGION", Issue: row.claim.Issue, Generation: 2, Kind: "step",
				Subject: row.claim.Issue + "/a/1/" + string(row.claim.Role) + "/1", Episode: 17}
			recorded := 0
			h.deps.RecordStartFailure = func(_ context.Context, _ claim.Token, got StartObligation, _ uint64, _ string) (bool, error) {
				if got == obligation {
					recorded++
				}
				return true, nil
			}
			c := row.claim
			c.Budgets.LaunchFailures = row.failures
			for i := range row.failures {
				c.LaunchFailureTimes = append(c.LaunchFailureTimes, h.clock.Now().Add(time.Duration(i-row.failures)*10*time.Minute))
			}
			h.token = c.Token
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.rt.ScriptSpawn(fake.SpawnResult{Err: row.refusal(c)})

			err := h.handle(RequestSpawn{Claim: c.Token, Start: StartWork{Phase: phase.Implementing, Generation: 1, Obligation: obligation}})
			got := h.claim()
			if row.charges {
				if err != nil || len(h.calls("Spawn")) != 2 || got.Budgets != (Budgets{LaunchFailures: 1}) ||
					len(got.LaunchFailureTimes) != 1 || recorded != 1 || got.Locator == nil {
					t.Fatalf("the launch failed for another reason answered %v after %d spawns, with budgets %+v, failed launches %v, %d start failures recorded and locator %v; "+
						"want no error, the failure charged and recorded once and the next try at once launched",
						err, len(h.calls("Spawn")), got.Budgets, got.LaunchFailureTimes, recorded, got.Locator)
				}
				return
			}
			uncharged := func(when string, spawns int) {
				t.Helper()
				got := h.claim()
				held := h.m.View().WakeWaiting
				if len(h.calls("Spawn")) != spawns || got.Budgets != (Budgets{LaunchFailures: row.failures}) ||
					len(got.LaunchFailureTimes) != row.failures || recorded != 0 || held != nil && held.Kind == WakeLaunchHeld {
					t.Fatalf("%s: %d spawns, budgets %+v, failed launches %v, %d start failures recorded and wake %+v; "+
						"want %d spawns and the claim's %d launch failures alone, nothing recorded and no wait for the launch failures",
						when, len(h.calls("Spawn")), got.Budgets, got.LaunchFailureTimes, recorded, held, spawns, row.failures)
				}
			}
			uncharged("after the refusal", 1)
			if err != nil || got.State != StateLaunching || got.Locator != nil {
				t.Fatalf("the refused launch answered %v and left the claim %s over %v, want no error and the claim launching with no process",
					err, got.State, got.Locator)
			}
			h.advance(testProbe - time.Millisecond)
			uncharged("just before the probe interval", 1)
			h.advance(time.Millisecond)
			uncharged("at the probe interval", 2)
			if got := h.claim(); got.State != StateLaunching || got.Locator == nil {
				t.Fatalf("the claim is %s over %v once the runtime took the launch, want it launched", got.State, got.Locator)
			}
		})
	}
}

// TestALaunchRefusedAgainAndAgainBecauseItsIssueLeftTheTreeWarnsOnce wants one warning for the tree and a debug line at
// each later try.
// TestALaunchRefusedAgainAndAgainBecauseItsIssueLeftTheTreeWarnsOnce: a launch that starts ends the wait, so the next
// refusal warns again.
func TestALaunchRefusedAgainAndAgainBecauseItsIssueLeftTheTreeWarnsOnce(t *testing.T) {
	t.Parallel()
	const wait = "supervise: launch waits: its issue left the tree the launch names"
	h := newBareHarness(t)
	c := queuedClaim()
	h.token = c.Token
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	refusal := fmt.Errorf("spawn %s: %w", c.Token, runtime.ErrLaunchOfLeftTree)
	h.rt.ScriptSpawn(fake.SpawnResult{Err: refusal}, fake.SpawnResult{Err: refusal}, fake.SpawnResult{Err: refusal})
	if err := h.handle(RequestSpawn{Claim: c.Token}); err != nil {
		t.Fatalf("the refused launch answered %v, want no error", err)
	}
	h.advance(testProbe)
	h.advance(testProbe)
	levels := h.records.levels(wait)
	if spawns := len(h.calls("Spawn")); spawns != 3 || !slices.Equal(levels, []slog.Level{slog.LevelWarn, slog.LevelDebug, slog.LevelDebug}) {
		t.Fatalf("after %d refused launches the wait logged at %v, want 3 launches and one Warn line, then Debug", spawns, levels)
	}
	h.advance(testProbe)
	h.wantState(StateLaunching)
	h.rt.ScriptSpawn(fake.SpawnResult{Err: refusal})
	h.observe(runtime.Gone)
	h.advance(testProbe)
	levels = h.records.levels(wait)
	if spawns := len(h.calls("Spawn")); spawns < 5 || len(levels) < 4 || levels[3] != slog.LevelWarn {
		t.Fatalf("after a start and %d launches in all the wait logged at %v, want a Warn line for the first refusal after the start", spawns, levels)
	}
}

func TestAStartAMessageAsksOfAKeptIssueWaitsUnchargedUntilTheRuntimeTakesIt(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	c := queuedClaim()
	h.token = c.Token
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	refused := fake.SpawnResult{Err: fmt.Errorf("launch %s: %w", c.Token, runtime.ErrPodKept)}
	h.rt.ScriptSpawn(refused, refused, refused)
	if err := h.handle(RequestSpawn{Claim: c.Token}); err != nil {
		t.Fatalf("the refused start answered %v, want no error", err)
	}
	h.advance(testProbe)
	h.advance(testProbe)
	h.wantBudgets(Budgets{})
	levels := h.records.levels("supervise: launch waits while the setting kept_pods names its issue")
	if got := h.claim(); got.Locator != nil || !slices.Equal(levels, []slog.Level{slog.LevelWarn, slog.LevelDebug, slog.LevelDebug}) {
		t.Fatalf("after three refusals the claim runs at %v and the wait logged at %v, want no process and one Warn line, then Debug", got.Locator, levels)
	}
	h.advance(testProbe)
	h.wantCalls("Spawn", 4)
	h.wantBudgets(Budgets{})
	if got := h.claim(); got.State != StateLaunching || got.Locator == nil {
		t.Fatalf("the claim is %s over %v once the runtime took the start, want it launched", got.State, got.Locator)
	}
}
