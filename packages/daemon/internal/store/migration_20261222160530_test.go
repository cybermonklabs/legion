package store

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const startFenceVersion = 20261222160530

func TestTheClaimStartFenceSurvivesBootAndItsWayBackKeepsTheLaunch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, startFenceVersion-1)
	const columns = `select column_name::text from information_schema.columns where table_name = 'claims' order by column_name`
	before := rowsAsText(t, st, columns)
	const token = "legion-legion-legion-209-tester"
	// A preceding binary writes its launch pair and phase work, but names no start_fence.
	const oldWrite = `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, deaths, prompt_failures, prompt_retires, uncertain_streak, last_start_row,
		launch_origin, launch_start_row, start_phase, start_generation, start_plan_task)
		values ($1, 'legion', 'LEGION-209', 'LEGION-209', 'tester', 2, '', '', 'launching', 0, 0, 0, 0, 0, 19,
		'started', $2, 'testing', 5, 'b') on conflict (token) do update set state = excluded.state,
		launch_origin = excluded.launch_origin, launch_start_row = excluded.launch_start_row, relaunch_owed_at = null,
		start_phase = excluded.start_phase, start_generation = excluded.start_generation, start_plan_task = excluded.start_plan_task`
	writeOld := func(token string, row int64) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, oldWrite, token, row); err != nil {
			t.Fatalf("write a launch with the earlier writer: %v", err)
		}
	}
	writeOld(token, 7)
	applyVersion(t, st, startFenceVersion)
	const afterUpgradeToken = "legion-legion-legion-209-tester-b"
	writeOld(afterUpgradeToken, 8)
	assertStart := func(token claim.Token, row int64, start supervise.StartWork) supervise.Claim {
		t.Helper()
		from := supervise.WorkflowLaunch(row)
		c, found, err := st.ReadClaim(ctx, token)
		if err != nil || !found || c.Start != start || c.Pending != nil || c.LaunchFrom != from || c.LastStartRow != 19 {
			t.Fatalf("restore %s: found %t, work %+v, pending %+v, launch %+v, last start %d, error %v; want work %+v and launch %+v, with no pending task and last start 19",
				token, found, c.Start, c.Pending, c.LaunchFrom, c.LastStartRow, err, start, from)
		}
		facts, err := st.AdmitTry(ctx, token)
		if err != nil || facts.Start != start || facts.LaunchFrom != from {
			t.Fatalf("read %s at launch: work %+v, launch %+v, error %v; want %+v and %+v", token, facts.Start, facts.LaunchFrom, err, start, from)
		}
		return c
	}
	old := supervise.StartWork{Phase: phase.Testing, Generation: 5, PlanTask: "b"}
	c := assertStart(token, 7, old)
	assertStart(afterUpgradeToken, 8, old)

	c.State = supervise.StateQueued
	c.RelaunchOwedAt = time.Date(2026, time.November, 2, 12, 0, 0, 0, time.UTC)
	c.Start = supervise.StartWork{Generation: 5, Fence: supervise.StartFence{Role: claim.RoleTester, Special: supervise.StartCheckLook,
		CheckLook: supervise.CheckLook{Look: 2, OpenedAt: c.RelaunchOwedAt.Add(-time.Hour)}, LookID: "second-look"}}
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatalf("record the check look of the owed boot relaunch: %v", err)
	}
	assertStart(token, 7, c.Start)

	// An older update leaves the new column intact, but its new launch must not inherit row 7's look.
	writeOld(token, 11)
	assertStart(token, 11, old)
	if got := rowsAsText(t, st, `select start_fence->>'lookId' from claims where launch_start_row = 11`); !slices.Equal(got, []string{"second-look"}) {
		t.Fatalf("the older writer did not leave the previous look in the column: %v", got)
	}

	block := wayBackOf(t, startFenceVersion, "the exact work of a claim's unfinished launch")
	for range 2 {
		if err := runWayBack(t, st, block); err != nil {
			t.Fatalf("run the start fence way back: %v", err)
		}
	}
	if got := rowsAsText(t, st, columns); !slices.Equal(got, before) {
		t.Fatalf("the way back left columns %v, want %v", got, before)
	}
	if ran := migrateThrough(t, st, startFenceVersion); ran != 1 {
		t.Fatalf("roll forward applied %d migrations, want the start fence reapplied", ran)
	}
	assertStart(token, 11, old)
	assertStart(afterUpgradeToken, 8, old)
}
