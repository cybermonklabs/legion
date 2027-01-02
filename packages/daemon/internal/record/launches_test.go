package record

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type agentClaim struct {
	token      claim.Token
	issue      string
	tree       string
	role       claim.Role
	generation uint64
	live       bool
	state      supervise.ClaimState
}

func putAgentClaim(t *testing.T, tx pgx.Tx, c agentClaim) {
	t.Helper()
	var locator []byte
	if c.live {
		encoded, err := json.Marshal(runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.token,
			Incarnation: fmt.Sprintf("31001:%d", c.generation), Tmux: &runtime.TmuxLocator{Window: "@3", Pane: "%41"}})
		must(t, err)
		locator = encoded
	}
	state := c.state
	if state == "" {
		state = supervise.StateIdle
	}
	if _, err := tx.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		locator, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'LEGION', $2, $3, $4, $5, '', '', $6, $7, 0, 0, 0, 0)`,
		string(c.token), c.tree, c.issue, string(c.role), int64(c.generation), locator, string(state)); err != nil {
		t.Fatalf("record the claim %s: %v", c.token, err)
	}
}

func putLaunch(t *testing.T, tx pgx.Tx, agent claim.Token, generation uint64) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), `insert into claim_launches (claim, generation) values ($1, $2)`, string(agent), int64(generation)); err != nil {
		t.Fatalf("record the launch %s at %d: %v", agent, generation, err)
	}
}

func launchesText(launches []Launch) string {
	parts := make([]string, len(launches))
	for i, launch := range launches {
		parts[i] = fmt.Sprintf("%d profile %q", launch.Generation, launch.Profile)
	}
	return "[" + strings.Join(parts, "; ") + "]"
}

func assertLaunches(t *testing.T, what string, launches []Launch, want ...Launch) {
	t.Helper()
	same := len(launches) == len(want)
	for i := 0; same && i < len(want); i++ {
		same = launches[i] == want[i]
	}
	if !same {
		t.Fatalf("%s: the launches are %s, want %s", what, launchesText(launches), launchesText(want))
	}
}

func TestAgentLaunchesReadsEachLaunchSinceAGeneration(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	store := NewStore()
	const agent, other, unlaunched claim.Token = "legion-legion-legion-209-reviewer", "legion-legion-legion-210-reviewer",
		"legion-legion-legion-211-reviewer"
	inTx(t, st, func(tx pgx.Tx) {
		putAgentClaim(t, tx, agentClaim{token: agent, issue: "LEGION-209", tree: "LEGION-208", role: claim.RoleReviewer, generation: 5, live: true})
		putAgentClaim(t, tx, agentClaim{token: other, issue: "LEGION-210", tree: "LEGION-208", role: claim.RoleReviewer, generation: 3, live: true})
		putAgentClaim(t, tx, agentClaim{token: unlaunched, issue: "LEGION-211", tree: "LEGION-208", role: claim.RoleReviewer, generation: 4})
		for _, generation := range []uint64{2, 3, 5} {
			putLaunch(t, tx, agent, generation)
		}
		putLaunch(t, tx, other, 3)
		putLaunch(t, tx, unlaunched, 2)
		putLaunch(t, tx, unlaunched, 3)
		for _, tc := range []struct {
			since uint64
			want  []Launch
		}{
			{0, []Launch{{Generation: 2}, {Generation: 3}, {Generation: 5}}},
			{3, []Launch{{Generation: 3}, {Generation: 5}}},
			{4, []Launch{{Generation: 5}}},
			{6, nil},
		} {
			got, err := store.AgentLaunches(t.Context(), tx, agent, tc.since)
			must(t, err)
			if got.Generation != 5 || !got.Live {
				t.Fatalf("AgentLaunches since %d = generation %d, live %t; want the claim's generation 5, live", tc.since, got.Generation, got.Live)
			}
			assertLaunches(t, fmt.Sprintf("since %d", tc.since), got.Launches, tc.want...)
		}
		now, err := store.AgentLaunchNow(t.Context(), tx, agent)
		must(t, err)
		if now.Generation != 5 || !now.Live {
			t.Fatalf("AgentLaunchNow = generation %d, live %t; want the claim's generation 5, live", now.Generation, now.Live)
		}
		assertLaunches(t, "AgentLaunchNow", now.Launches, Launch{Generation: 5})
		bare, err := store.AgentLaunchNow(t.Context(), tx, unlaunched)
		must(t, err)
		if bare.Generation != 4 || bare.Live {
			t.Fatalf("AgentLaunchNow of a claim with no row at its generation = generation %d, live %t; want generation 4, not live", bare.Generation, bare.Live)
		}
		assertLaunches(t, "AgentLaunchNow of a claim with no row at its generation", bare.Launches)
		if _, err := tx.Exec(t.Context(), `update claims set locator = null, state = 'queued' where token = $1`, string(agent)); err != nil {
			t.Fatalf("let the claim's process go: %v", err)
		}
		got, err := store.AgentLaunches(t.Context(), tx, agent, 5)
		must(t, err)
		if got.Generation != 5 || got.Live {
			t.Fatalf("AgentLaunches of a claim with no process = generation %d, live %t; want generation 5, not live", got.Generation, got.Live)
		}
		assertLaunches(t, "with no process", got.Launches, Launch{Generation: 5})
		unknown, err := store.AgentLaunches(t.Context(), tx, "legion-legion-legion-404-reviewer", 0)
		must(t, err)
		if unknown.Generation != 0 || unknown.Live || len(unknown.Launches) != 0 {
			t.Fatalf("AgentLaunches of a claim the store does not hold = generation %d, live %t, %s; want nothing",
				unknown.Generation, unknown.Live, launchesText(unknown.Launches))
		}
	})
}

func TestAgentLaunchesGiveTheStartTotalsAndTheirFirstLaunchFromZero(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		launches AgentLaunches
		want     StartLaunch
	}{
		{"a live launch with a row", AgentLaunches{Generation: 5, Live: true, Launches: []Launch{{Generation: 2}, {Generation: 5}}},
			StartLaunch{Generation: 5, Live: true, FromZero: 6}},
		{"a live launch with no row", AgentLaunches{Generation: 5, Live: true, Launches: []Launch{{Generation: 2}}},
			StartLaunch{Generation: 5, Live: true, FromZero: 6}},
		{"a launch that ended before the step", AgentLaunches{Generation: 5, Launches: []Launch{{Generation: 2}, {Generation: 5}}},
			StartLaunch{Generation: 5, FromZero: 6}},
		{"a generation not launched yet", AgentLaunches{Generation: 5, Launches: []Launch{{Generation: 2}, {Generation: 3}}},
			StartLaunch{Generation: 5, FromZero: 5}},
		{"a claim never launched", AgentLaunches{}, StartLaunch{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.launches.StartLaunch(); got != tc.want {
				t.Fatalf("StartLaunch = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestANewStartClearsTheStartTotalsOfTheRunBefore(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	store := NewStore()
	const tester = "legion-legion-legion-1-tester"
	testing3 := StepPlace{Task: "default", Kind: "step", Place: 3}
	at := time.Date(2026, 11, 24, 5, 0, 0, 0, time.UTC)
	kept := StartLaunch{Generation: 2, Live: true, FromZero: 3}
	startTotalsOf := func(tx pgx.Tx) *StartLaunch {
		t.Helper()
		latest, _, err := store.LatestRun(t.Context(), tx, "LEGION-1", testing3)
		must(t, err)
		return latest.StartLaunch
	}
	sameStart := func(what string, got *StartLaunch, want *StartLaunch) {
		t.Helper()
		if (got == nil) != (want == nil) || got != nil && *got != *want {
			t.Fatalf("%s: the start totals are %+v, want %+v", what, got, want)
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		first := start(t, tx, "LEGION-1", testing3, tester, at)
		sameStart("a start that kept none", startTotalsOf(tx), nil)
		must(t, store.KeepStartLaunch(t.Context(), tx, first.Ref, kept))
		sameStart("the start's own read", startTotalsOf(tx), &kept)
		sameStart("the end's read of its run", end(t, tx, first.Ref).StartLaunch, &kept)
		second := start(t, tx, "LEGION-1", testing3, tester, at.Add(time.Hour))
		sameStart("the next start", startTotalsOf(tx), nil)

		must(t, store.KeepStartLaunch(t.Context(), tx, second.Ref, kept))
		if _, err := tx.Exec(t.Context(), `update step_starts set run = 'uncounted' where issue = 'LEGION-1' and run = 'open'`); err != nil {
			t.Fatalf("mark the place's latest run uncounted, as the roll forward of a rollback does: %v", err)
		}
		opened, err := store.OpenUncountedStep(t.Context(), tx, second.Ref.Task(), TaskPlace{Kind: testing3.Kind, Position: testing3.Place}, RunStart{Claim: tester,
			Record: func(ref StepRef) StepRecord {
				return StepRecord{ID: fmt.Sprint(ref.Starts()), Task: "default", Step: 3, Kind: "step", Role: "tester", Agent: tester, Generation: 1}
			}})
		if err != nil || !opened {
			t.Fatalf("OpenUncountedStep = %t, %v; want the uncounted run opened", opened, err)
		}
		sameStart("the boot's open of an uncounted run", startTotalsOf(tx), nil)

		missing := start(t, tx, "LEGION-1", StepPlace{Task: "default", Kind: "step", Place: 4}, tester, at)
		_, err = tx.Exec(t.Context(), `delete from step_starts where `+runKey, missing.Ref.keyArgs()...)
		must(t, err)
		err = store.KeepStartLaunch(t.Context(), tx, missing.Ref, kept)
		if err == nil || !strings.Contains(err.Error(), "no such run") {
			t.Fatalf("KeepStartLaunch of a run no start began = %v, want a refusal naming no such run", err)
		}
	})
}
