package admit

import (
	"math/big"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

func TestFlowReadmittedMemberCompetesInRankOrder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, member string
		usesFlow     bool
	}{
		{"implementing member", rmImplementing, true},
		{"slotless merging member", rmMerging, true},
		{"flow target unset", rmMerging, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db, a, higher, continuing := flowReadmittedTree(t, row.member, row.usesFlow)
			registerApprovedSpec(t, db, a, "root-gate")
			if len(memberStarts(t, db, rmAccepting)) == 0 || openMemberFlowRun(t, db, rmAccepting) != continuing {
				t.Fatalf("continuing member: got starts %v, run %d; want a direct return with run %d", memberStarts(t, db, rmAccepting), openMemberFlowRun(t, db, rmAccepting), continuing)
			}
			if !row.usesFlow {
				if got := openMemberFlowRun(t, db, row.member); got == 0 || len(memberStarts(t, db, row.member)) == 0 {
					t.Fatalf("unset target: got run %d and starts %v, want the existing direct restart", got, memberStarts(t, db, row.member))
				}
				if got := outstandingFlowMember(t, db, row.member); got {
					t.Fatal("unset target: got a deferred member, want no obligation")
				}
				return
			}
			if got := openMemberFlowRun(t, db, higher); got == 0 {
				t.Fatalf("one place in flight: higher ranked %s got no run, want it to start ahead of %s", higher, row.member)
			}
			if got := openMemberFlowRun(t, db, row.member); got != 0 || len(memberStarts(t, db, row.member)) != 0 {
				t.Fatalf("lower ranked %s got run %d and starts %v, want neither while the flow limit holds it", row.member, got, memberStarts(t, db, row.member))
			}
			line := waitingLine(t, db, testProject, nil)
			if !outstandingFlowMember(t, db, row.member) || !slices.Contains(line, row.member) {
				t.Fatalf("lower ranked %s: got line %v, want it listed with an outstanding restart", row.member, line)
			}
			// A fresh Admission uses the same database but keeps none of the prior pass's memory.
			restarted, logs := readmittedAdmission(t, 8)
			a = restarted
			flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(48, 1)}, nil)
			applyFact(t, db, a, "after-restart", intake.ProjectResumed{})
			if got := openMemberFlowRun(t, db, row.member); got != 0 {
				t.Fatalf("still at the limit after admission restarts: got run %d, want no run", got)
			}
			apply(t, db, a, "higher-leaves", intake.DispatchIssue{Key: higher, ResolvedRepo: flowRepoA, Seq: 2, Type: "issue.updated", Status: "backlog", Title: higher, Rank: "0"}, a.engine)
			if got := openMemberFlowRun(t, db, higher); got != 0 {
				t.Fatalf("closing the rank winner: got open run %d and issue status %s, want the run ended", got, issue(t, db, higher).Status)
			}
			if got := openMemberFlowRun(t, db, row.member); got == 0 || outstandingFlowMember(t, db, row.member) {
				t.Fatalf("member after a place opens: got run %d and pending=%t, want a run and no obligation\nline=%v slots=%v starts=%v\n%s",
					got, outstandingFlowMember(t, db, row.member), waitingLine(t, db, testProject, nil), slots(t, db), memberStarts(t, db, row.member), logs)
			}
		})
	}
}

func TestFlowReadmittedMemberClearsItsObligation(t *testing.T) {
	t.Parallel()
	for _, departing := range []string{rmImplementing, rmRoot} {
		t.Run(departing, func(t *testing.T) {
			t.Parallel()
			db, a, _, _ := flowReadmittedTree(t, rmImplementing, true)
			registerApprovedSpec(t, db, a, "root-gate")
			if !outstandingFlowMember(t, db, rmImplementing) {
				t.Fatal("before leave: got no member obligation, want one")
			}
			apply(t, db, a, "park", intake.DispatchIssue{Key: departing, ResolvedRepo: flowRepoA, Seq: 4, Type: "issue.updated", Status: "backlog", Title: departing, Rank: "B"}, a.engine)
			if outstandingFlowMember(t, db, rmImplementing) {
				t.Fatalf("%s leaves: got a pending restart for %s, want none", departing, rmImplementing)
			}
		})
	}
}

func flowReadmittedTree(t *testing.T, dbMember string, usesFlow bool) (*pgxpool.Pool, *Admission, string, int64) {
	t.Helper()
	const higher = "LEGION-752"
	db := migratedPool(t)
	a, _ := readmittedAdmission(t, 1)
	readmittedTree(t, db, a, false)
	var continued int64
	if err := db.QueryRow(t.Context(), `insert into flow_runs(project,issue,began_at,began_by,delivered_at,delivery_repo,delivery_pr_repo,delivery_pr_number)
		values ($1,$2,$3,'admission',$3,$4,$4,303) returning id`, testProject, rmAccepting, fixedNow.Add(-time.Hour), flowRepoA).Scan(&continued); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), `insert into flow_runs(project,issue,began_at,began_by,ended_at,ended_by) values ($1,$2,$3,'admission',$4,'park')`,
		testProject, dbMember, fixedNow.Add(-time.Hour), fixedNow); err != nil {
		t.Fatal(err)
	}
	// The root first ran at gate registration. Its identity must not consume the opening in the fixture.
	if _, err := db.Exec(t.Context(), `insert into flow_boots(project,first_boot_at) values ($1,$2)`, testProject, fixedNow.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), `insert into flow_unseeded(project,issue) values ($1,$2),($1,$3)`, testProject, rmRoot, rmActive); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), `delete from flow_runs where project=$1 and issue=$2`, testProject, rmActive); err != nil {
		t.Fatal(err)
	}
	flowQueue(t, db, testProject, higher, flowRepoA, "0")
	// Keep the selected member ahead of other fixture members, but behind the ordinary start.
	if _, err := db.Exec(t.Context(), `update issues set rank='1' where key=$1`, dbMember); err != nil {
		t.Fatal(err)
	}
	a.cap = 8
	if usesFlow {
		flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(48, 1)}, nil)
	}
	seedFixtureRank(t, db, a)
	return db, a, higher, continued
}

func openMemberFlowRun(t *testing.T, db *pgxpool.Pool, key string) int64 {
	t.Helper()
	var id int64
	if err := db.QueryRow(t.Context(), `select coalesce((select id from flow_runs where project=$1 and issue=$2 and ended_at is null),0)`, testProject, key).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func outstandingFlowMember(t *testing.T, db *pgxpool.Pool, key string) bool {
	t.Helper()
	var owed bool
	if err := db.QueryRow(t.Context(), `select coalesce((to_jsonb(i)->>'flow_restart_owed')::bool,false) from issues i where project=$1 and key=$2`, testProject, key).Scan(&owed); err != nil {
		t.Fatalf("read the durable restart obligation of %s: %v", key, err)
	}
	return owed
}
