package record_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// A claim's run is a run that stores that claim (Run.Claim), never a run of a step whose plan step
// names the claim's agent: a keyed agent of another role runs that step on the step's role's own
// claim (PlaceAgents). Under the issue's plan `implementer:a tester:a reviewer`, key a's agent is
// named implementer, and the tester step it is named on runs on the tester's own claim. The
// implementer's run of step 1 raised entry 1 and ended; the tester's run of step 2 raised the
// tester's entry 1 and runs. The implementer's claim reads its own ended run, at entry 1 too, and
// its completion is of implementing; the tester's claim reads the tester's run. The fault it
// catches is a read that also takes a run whose plan step names the claim's agent (its control:
// RunOfClaim's and RunOfEntry's `claim = $2` widened to a run whose plan step at its place names
// the token's agent), under which the implementer's claim reads the tester's open run, of
// testing, and its entry 1 the tester's later one.
func TestAClaimsRunIsARunThatStoresTheClaim(t *testing.T) {
	st := migratedStore(t)
	store := NewStore()
	const implementer, tester claim.Token = "legion-legion-legion-1-implementer", "legion-legion-legion-1-tester"
	early, late := time.Date(2026, 11, 17, 1, 0, 0, 0, time.UTC), time.Date(2026, 11, 17, 2, 0, 0, 0, time.UTC)
	first, second := StepPlace{Task: "a", Kind: PlaceStep, Place: 1}, StepPlace{Task: "a", Kind: PlaceStep, Place: 2}
	inTx(t, st, func(tx pgx.Tx) {
		steps := NameAgents(nil, nil, nil, []PlanStep{
			{Issue: "LEGION-1", Generation: 1, Task: "a", Position: 1, Role: "implementer", AgentKey: "a", Type: BuiltinDeployment.Roles["implementer"].Type},
			{Issue: "LEGION-1", Generation: 1, Task: "a", Position: 2, Role: "tester", AgentKey: "a", Type: BuiltinDeployment.Roles["tester"].Type},
			{Issue: "LEGION-1", Generation: 1, Task: "a", Position: 3, Role: "reviewer", Type: BuiltinDeployment.Roles["reviewer"].Type},
		})
		if steps[1].AgentName() != claim.Agent(claim.RoleImplementer) {
			t.Fatalf("UNKNOWN: key a's tester step names the agent %q, want implementer, so the case cannot tell the two reads apart", steps[1].AgentName())
		}
		v := PlanVersion{Issue: "LEGION-1", Generation: 1, Version: 1, ArtifactID: "doc", Source: PlanSourceOwner,
			GivenBy: "legion-legion-legion-1-architect", GivenAt: early}
		task := PlanTask{Issue: "LEGION-1", Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: TaskRunning,
			Place: TaskPlace{Kind: PlaceStep, Position: 2}}
		seedPlan(t, tx, v, []PlanTask{task}, steps)
		begin := func(place StepPlace, token claim.Token, at time.Time) Run {
			t.Helper()
			start := runStart(place, token, at)
			start.Entry = RunEntry{Entry: 1}
			run, err := store.StartRun(t.Context(), tx, runTask(t, tx, "LEGION-1", 1, place.Task), TaskPlace{Kind: place.Kind, Position: place.Place}, start)
			must(t, err)
			return run
		}
		ran := begin(first, implementer, early)
		end(t, tx, ran.Ref)
		runs := begin(second, tester, late)
		if run, found, err := store.RunOfClaim(t.Context(), tx, "LEGION-1", 1, implementer); err != nil || !found || run.Ref != ran.Ref || run.Role != claim.RoleImplementer {
			t.Fatalf("the run of the implementer's claim = %+v of %q, %t, %v; want its own ended run of step 1 %+v, not the tester's run its key's name is on", run.Ref, run.Role, found, err, ran.Ref)
		}
		if run, found, err := store.RunOfEntry(t.Context(), tx, "LEGION-1", 1, implementer, claim.RoleImplementer, 1); err != nil || !found || run.Ref != ran.Ref {
			t.Fatalf("the run of the implementer's entry 1 = %+v, %t, %v; want its own run of step 1 %+v", run.Ref, found, err, ran.Ref)
		}
		if run, found, err := store.RunOfClaim(t.Context(), tx, "LEGION-1", 1, implementer); err != nil || !found {
			t.Fatalf("the run of the implementer's claim = %t, %v; want its own run", found, err)
		} else if p, known := run.Phase(); !known || p != phase.Implementing {
			t.Fatalf("the phase of the implementer's completion = %q, %t; want implementing, the phase of its own run", p, known)
		}
		if run, found, err := store.RunOfClaim(t.Context(), tx, "LEGION-1", 1, tester); err != nil || !found || run.Ref != runs.Ref || run.Role != claim.RoleTester {
			t.Fatalf("the run of the tester's claim = %+v of %q, %t, %v; want the tester's open run of step 2 %+v", run.Ref, run.Role, found, err, runs.Ref)
		}
		end(t, tx, runs.Ref)
		shared := begin(second, implementer, late.Add(time.Hour))
		for _, want := range []Run{ran, shared} {
			if got, found, err := store.RunOfEntry(t.Context(), tx, "LEGION-1", 1, implementer, want.Role, 1); err != nil ||
				!found || got.Ref != want.Ref {
				t.Fatalf("the shared claim's %s entry 1 = %+v, %t, %v; want its own run %+v", want.Role, got, found, err, want.Ref)
			}
		}
	})
}

// A run keeps the role its step ran as, whatever a later version of the plan does to its place.
// The step-role SQL names only a run whose step runs as step: the checker does, the tester does not.
//
// The fault it catches is a reader of a run's role that takes the plan rows in force rather than
// the run's own role.
func TestARunKeepsItsRoleWhenALaterVersionChangesItsPlace(t *testing.T) {
	for _, tc := range []struct {
		role     claim.Role
		runsAs   phase.Phase
		stepRole claim.Role
	}{
		{role: claim.RoleTester, runsAs: phase.Testing},
		{role: "checker", runsAs: phase.Step, stepRole: "checker"},
	} {
		t.Run(string(tc.role), func(t *testing.T) {
			st := migratedStore(t)
			store := NewStore()
			worker := claim.Token("legion-legion-legion-1-" + string(tc.role))
			place2 := StepPlace{Task: "a", Kind: PlaceStep, Place: 2}
			at := time.Date(2026, 11, 17, 1, 0, 0, 0, time.UTC)
			// give writes version of the issue's plan at generation 1: its one task a, running at
			// step 2, with a step of each of roles in order.
			give := func(tx pgx.Tx, version int, roles ...string) {
				t.Helper()
				v := PlanVersion{Issue: "LEGION-1", Generation: 1, Version: version, ArtifactID: "doc", Source: PlanSourceOwner,
					GivenBy: "legion-legion-legion-1-architect", GivenAt: at}
				task := PlanTask{Issue: "LEGION-1", Generation: 1, Task: "a", PlanVersion: version, BlockText: "Build the widget.", State: TaskRunning,
					Place: TaskPlace{Kind: PlaceStep, Position: 2}}
				steps := make([]PlanStep, len(roles))
				for i, role := range roles {
					typ := BuiltinDeployment.Roles[role].Type
					if role == string(tc.role) {
						typ = BuiltinDeployment.Roles[string(claim.RoleTester)].Type
					}
					steps[i] = PlanStep{Issue: "LEGION-1", Generation: 1, Task: "a", Position: i + 1, Role: role, Type: typ}
				}
				seedPlan(t, tx, v, []PlanTask{task}, steps)
			}
			inTx(t, st, func(tx pgx.Tx) {
				give(tx, 1, "implementer", string(tc.role), "reviewer")
				run := start(t, tx, "LEGION-1", place2, worker, at)
				reads := func(when string, open bool) {
					t.Helper()
					latest, ran, err := store.LatestRun(t.Context(), tx, "LEGION-1", place2)
					if err != nil || !ran || latest.Ref != run.Ref || latest.Role != tc.role {
						t.Fatalf("the run of task a's step 2 %s = %+v of %q, %t, %v; want the %s's run %+v, of the %s", when, latest.Ref, latest.Role, ran, err, tc.role, run.Ref, tc.role)
					}
					if latest, ran, err := store.RunOfClaim(t.Context(), tx, "LEGION-1", 1, worker); err != nil || !ran {
						t.Fatalf("the run of the %s's claim %s = %t, %v; want its run", tc.role, when, ran, err)
					} else if p, known := latest.Phase(); !known || p != tc.runsAs {
						t.Fatalf("the phase of the %s's completion %s = %q, %t; want %s, the phase its run ran as", tc.role, when, p, known, tc.runsAs)
					}
					if !open {
						return
					}
					for p, want := range map[phase.Phase]bool{tc.runsAs: true, phase.Reviewing: false} {
						if stands, err := store.StepStands(t.Context(), tx, "LEGION-1", 1, worker, p); err != nil || stands != want {
							t.Fatalf("whether the %s's step stands at %s %s = %t, %v; want %t", tc.role, p, when, stands, err, want)
						}
					}
					runs, err := store.OpenRuns(t.Context(), tx, []string{"LEGION-1"})
					if err != nil {
						t.Fatalf("the open runs of LEGION-1 %s: %v", when, err)
					}
					for role, want := range map[claim.Role]bool{tc.role: true, claim.RoleReviewer: false} {
						if got, ran := recordtest.RunOfRole(runs, "LEGION-1", role); ran != want || ran && got.Ref != run.Ref {
							t.Fatalf("the %s's open run %s = %+v, %t; want the %s's run: %t", role, when, got.Ref, ran, tc.role, want)
						}
					}
					var role string
					if err := tx.QueryRow(t.Context(), `select `+stepRoleSQL("$1::text", "$2::bigint"), "LEGION-1", int64(1)).Scan(&role); err != nil ||
						role != string(tc.stepRole) {
						t.Fatalf("the step role of LEGION-1 %s = %q, %v; want %q, of its open run of the %s", when, role, err, tc.stepRole, tc.role)
					}
				}
				reads("at its start", true)
				if run.Role != tc.role {
					t.Fatalf("the start answered the run of %q, want the %s's, the role of its place in version 1", run.Role, tc.role)
				}
				give(tx, 2, "implementer", "reviewer", string(tc.role))
				reads("once version 2 puts the reviewer at its place", true)
				give(tx, 3, "implementer")
				reads("once version 3 takes its place off the task's line", true)
				end(t, tx, run.Ref)
				reads("once it ended", false)
			})
		})
	}
}
