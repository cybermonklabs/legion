package admit

import (
	"context"
	"fmt"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/signals"
)

const flowRepoA = "acme/widgets"
const flowRepoB = "acme/tools"

func flowTargets(a *Admission, targets map[string]*big.Rat, reasons map[string][]string) {
	a.UseFlowTargets(targets, func(context.Context, pgx.Tx, time.Time) (map[string][]string, error) { return reasons, nil })
}

func flowSeedRuns(t *testing.T, db *pgxpool.Pool, project, repo string, inFlight, delivered int) {
	t.Helper()
	ctx := t.Context()
	const root = "FLOW-3000"
	putIssue(t, db, record.Issue{Key: root, Project: project, Title: root, Tree: root, Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Phase: phase.Merging, Generation: 1, Status: "in_progress", HandedOver: true})
	seedLifecycleForProject(t, db, project, root)
	if _, err := db.Exec(ctx, `insert into issues (key,tree,parent,project,title,phase,generation,status,rank,last_dispatch_seq,repo,github_repo,default_branch)
		select 'FLOW-' || n,$4,$4,$1,'slotless fixture','merging',1,'in_progress','',1,$2,$2,'main'
		from generate_series(1,$3::int) n`, project, repo, inFlight, root); err != nil {
		t.Fatalf("seed the issues of %d slotless runs: %v", inFlight, err)
	}
	if _, err := db.Exec(ctx, `insert into flow_runs (project,issue,began_at,began_by,delivered_at,delivery_repo,delivery_pr_repo,delivery_pr_number)
		select $1,'FLOW-' || n,$3::timestamptz - interval '2 hours','admission',
			case when n <= $5::int then $3::timestamptz - interval '1 hour' end,
			case when n <= $5::int then $2::text end, case when n <= $5::int then $2::text end,
			case when n <= $5::int then n end from generate_series(1,$4::int) n`,
		project, repo, fixedNow, inFlight, delivered); err != nil {
		t.Fatalf("seed %d runs with %d delivered: %v", inFlight, delivered, err)
	}
}

func flowQueue(t *testing.T, db *pgxpool.Pool, project, key, repo, rank string) {
	t.Helper()
	putIssue(t, db, record.Issue{Key: key, Project: project, Title: key, Tree: key, Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: rank, HandedOver: true})
	seedMirrorIn(t, db, project, key, "todo")
}

func flowStarts(t *testing.T, db *pgxpool.Pool, keys ...string) []string {
	t.Helper()
	var started []string
	for _, key := range keys {
		if treeOpenForProject(t, db, acmeProject, key) {
			started = append(started, key)
		}
	}
	return started
}

func flowPass(t *testing.T, db *pgxpool.Pool, a *Admission, id string) {
	t.Helper()
	applyThrough(t, db, a, "pause", id, intake.ProjectResumed{})
}

func TestFlowOrdinaryStartsNeverExceedTheFlowLimit(t *testing.T) {
	t.Parallel()
	db := migratedPool(t)
	a := ruledAdmission(t, 8, record.MainRule, silent())
	flowSeedRuns(t, db, acmeProject, flowRepoA, 278, 79)
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(171, 2)}, nil)
	var keys []string
	for i := range 5 {
		key := fmt.Sprintf("ACME-%d", 200+i)
		keys = append(keys, key)
		flowQueue(t, db, acmeProject, key, flowRepoA, string(rune('A'+i)))
	}
	flowPass(t, db, a, "flow")
	if got := flowStarts(t, db, keys...); !slices.Equal(got, keys[:3]) {
		t.Fatalf("one pass with 278 in flight and limit 281: got %d starts %v, want 3 starts %v", len(got), got, keys[:3])
	}
}

func TestFlowHoldsAtEquality(t *testing.T) {
	t.Parallel()
	db := migratedPool(t)
	a := ruledAdmission(t, 8, record.MainRule, silent())
	flowSeedRuns(t, db, acmeProject, flowRepoA, 1, 0)
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, nil)
	flowQueue(t, db, acmeProject, "ACME-200", flowRepoA, "A")
	flowPass(t, db, a, "flow")
	if got := flowStarts(t, db, "ACME-200"); len(got) != 0 {
		t.Fatalf("one in flight and limit one: got starts %v, want no start", got)
	}
}

func TestFlowHoldsOnlyItsRepository(t *testing.T) {
	t.Parallel()
	db := migratedPool(t)
	a := ruledAdmission(t, 8, record.MainRule, silent())
	flowSeedRuns(t, db, acmeProject, flowRepoA, 1, 0)
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1), flowRepoB: big.NewRat(24, 1)}, nil)
	flowQueue(t, db, acmeProject, "ACME-200", flowRepoA, "A")
	flowQueue(t, db, acmeProject, "ACME-201", flowRepoB, "B")
	inTx(t, db, func(tx pgx.Tx) {
		gate, err := a.gateFor(t.Context(), tx, signals.PassEvent)
		if err != nil {
			t.Fatal(err)
		}
		entry := record.LineEntry{Kind: record.LineQueuedRoot, Issue: record.Issue{Key: "ACME-202", Project: acmeProject, Phase: phase.Admitted, Status: "todo"}}
		if got := a.capHold(entry, record.SlotHolders{}, record.LineFacts{}, gate); got != "" {
			t.Errorf("entry with no repository: got hold %s, want no hold", got)
		}
	})
	flowPass(t, db, a, "flow")
	if got, want := flowStarts(t, db, "ACME-200", "ACME-201"), []string{"ACME-201"}; !slices.Equal(got, want) {
		t.Fatalf("at the flow limit in A only: got starts %v, want %v (B)", got, want)
	}
}

func TestFlowHeldRunKeepsItsPlace(t *testing.T) {
	t.Parallel()
	db := migratedPool(t)
	a := ruledAdmission(t, 8, record.MainRule, silent())
	flowSeedRuns(t, db, acmeProject, flowRepoA, 1, 0)
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, nil)
	flowQueue(t, db, acmeProject, "ACME-200", flowRepoA, "A")
	flowQueue(t, db, acmeProject, "ACME-201", flowRepoA, "B")
	flowPass(t, db, a, "full")
	if got := flowStarts(t, db, "ACME-200", "ACME-201"); len(got) != 0 {
		t.Fatalf("before room opens: got starts %v, want neither candidate", got)
	}
	if _, err := db.Exec(t.Context(), `update flow_runs set ended_at=$1, ended_by='test' where project=$2 and issue='FLOW-1'`, fixedNow, acmeProject); err != nil {
		t.Fatal(err)
	}
	flowPass(t, db, a, "room")
	if got, want := flowStarts(t, db, "ACME-200", "ACME-201"), []string{"ACME-200"}; !slices.Equal(got, want) {
		t.Fatalf("one place opened: got starts %v, want %v (the first candidate)", got, want)
	}
}

func TestFlowCeilingStillBinds(t *testing.T) {
	t.Parallel()
	db := migratedPool(t)
	a := ruledAdmission(t, 1, record.MainRule, silent())
	flowSeedRuns(t, db, acmeProject, flowRepoA, 1, 0)
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1), flowRepoB: big.NewRat(24, 1)}, nil)
	seedSlottedForProject(t, db, acmeProject, "ACME-199", "A")
	flowQueue(t, db, acmeProject, "ACME-200", flowRepoA, "B")
	flowQueue(t, db, acmeProject, "ACME-201", flowRepoB, "C")
	flowPass(t, db, a, "full")
	if got := flowStarts(t, db, "ACME-200", "ACME-201"); len(got) != 0 {
		t.Fatalf("ceiling full, B under its flow limit: got starts %v, want none", got)
	}
	a = ruledAdmission(t, 2, record.MainRule, silent())
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1), flowRepoB: big.NewRat(24, 1)}, nil)
	flowPass(t, db, a, "ceiling raised")
	if got, want := flowStarts(t, db, "ACME-200", "ACME-201"), []string{"ACME-201"}; !slices.Equal(got, want) {
		t.Fatalf("ceiling has room, A still held by flow: got starts %v, want %v", got, want)
	}
}

func TestFlowSignalsStillBind(t *testing.T) {
	t.Parallel()
	db := migratedPool(t)
	a := signalAdmission(t, 8, signalsRule(), nil, killsSnapshot(2, 2))
	flowSeedRuns(t, db, acmeProject, flowRepoA, 1, 0)
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1), flowRepoB: big.NewRat(24, 1)}, nil)
	flowQueue(t, db, acmeProject, "ACME-200", flowRepoA, "A")
	flowQueue(t, db, acmeProject, "ACME-201", flowRepoB, "B")
	flowPass(t, db, a, "signals holding")
	if got := flowStarts(t, db, "ACME-200", "ACME-201"); len(got) != 0 {
		t.Fatalf("signal holding, B under its flow limit: got starts %v, want none", got)
	}
	a = signalAdmission(t, 8, signalsRule(), nil, killsSnapshot(1, 2))
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1), flowRepoB: big.NewRat(24, 1)}, nil)
	flowPass(t, db, a, "signals clear")
	if got, want := flowStarts(t, db, "ACME-200", "ACME-201"), []string{"ACME-201"}; !slices.Equal(got, want) {
		t.Fatalf("signal clear, A still held by flow: got starts %v, want %v", got, want)
	}
}

func TestFlowGivesNoPriorityAnExemption(t *testing.T) {
	t.Parallel()
	db := migratedPool(t)
	a := prioritizedAdmission(t, 8, record.MainRule, map[string]record.Priority{"ACME-200": record.P0})
	flowSeedRuns(t, db, acmeProject, flowRepoA, 1, 0)
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, nil)
	flowQueue(t, db, acmeProject, "ACME-200", flowRepoA, "A")
	flowPass(t, db, a, "flow")
	if got := flowStarts(t, db, "ACME-200"); len(got) != 0 {
		t.Fatalf("P0 at the flow limit: got starts %v, want none", got)
	}
}

func TestFlowOffWhereTIsUnset(t *testing.T) {
	t.Parallel()
	db := migratedPool(t)
	a := ruledAdmission(t, 8, record.MainRule, silent())
	flowSeedRuns(t, db, acmeProject, flowRepoA, 1, 0)
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, nil)
	flowQueue(t, db, acmeProject, "ACME-200", flowRepoA, "A")
	flowQueue(t, db, acmeProject, "ACME-201", flowRepoB, "B")
	flowQueue(t, db, acmeProject, "ACME-202", flowRepoB, "C")
	flowPass(t, db, a, "flow")
	if got, want := flowStarts(t, db, "ACME-200", "ACME-201", "ACME-202"), []string{"ACME-201", "ACME-202"}; !slices.Equal(got, want) {
		t.Fatalf("A at its limit, B without T: got starts %v, want %v", got, want)
	}
}

func TestFlowUnknownHoldsNothing(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"repository-change-pending", "repository-unread", "repository-unfilled", "record-behind-dispatch", "reconcile-owed", "listed-write-owed", "own-write-pending", "merges-before-record", "runs-before-record"} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			db := migratedPool(t)
			a := ruledAdmission(t, 8, record.MainRule, silent())
			flowSeedRuns(t, db, acmeProject, flowRepoA, 1, 0)
			flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, nil)
			flowQueue(t, db, acmeProject, "ACME-200", flowRepoA, "A")
			flowPass(t, db, a, "known")
			if got := flowStarts(t, db, "ACME-200"); len(got) != 0 {
				t.Fatalf("known reading at equality: got starts %v, want none", got)
			}
			flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, map[string][]string{flowRepoA: {reason}})
			flowPass(t, db, a, "unknown")
			if got, want := flowStarts(t, db, "ACME-200"), []string{"ACME-200"}; !slices.Equal(got, want) {
				t.Fatalf("unknown reading (%s): got starts %v, want %v", reason, got, want)
			}
		})
	}
}

func TestFlowLeavesContinuation(t *testing.T) {
	t.Parallel()
	const waiter, newcomer, blocker = "LEGION-10", "LEGION-11", "LEGION-90"
	db := migratedPool(t)
	a := quiet(t, 3)
	seedStarted(t, db, waiter, phase.Implementing, nil)
	seedMirror(t, db, waiter, "in_progress", blocker)
	seedMirror(t, db, blocker, "in_progress")
	var id int64
	if err := db.QueryRow(t.Context(), `insert into flow_runs(project,issue,began_at,began_by)
		values ($1,$2,$3,'admission') returning id`, testProject, waiter, fixedNow.Add(-time.Hour)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, nil)
	tick(t, db, a, "the-wait-begins")
	assertRowHolders(t, db)
	flowQueue(t, db, testProject, newcomer, flowRepoA, "C")
	dispatchEvent(t, db, a, "blocker-done", blocker, "done")
	if !holdsSlot(t, db, waiter) || holdsSlot(t, db, newcomer) {
		t.Fatalf("return at the flow limit: got slots %v, want %s only and %s still waiting", slots(t, db), waiter, newcomer)
	}
	var got int64
	if err := db.QueryRow(t.Context(), `select id from flow_runs where project=$1 and issue=$2 and ended_at is null`,
		testProject, waiter).Scan(&got); err != nil || got != id {
		t.Fatalf("continued flow run: got %d (%v), want the original identity %d", got, err, id)
	}
}

func TestFlowConfirmedRenameSharesTheLimit(t *testing.T) {
	t.Parallel()
	for _, target := range []string{flowRepoA, flowRepoB} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			db := migratedPool(t)
			a := ruledAdmission(t, 8, record.MainRule, silent())
			flowSeedRuns(t, db, acmeProject, flowRepoA, 1, 0)
			if _, err := db.Exec(t.Context(), `insert into flow_repo_renames(project,old_repo,current_repo)
				values ($1,$2,$3)`, acmeProject, flowRepoA, flowRepoB); err != nil {
				t.Fatal(err)
			}
			flowTargets(a, map[string]*big.Rat{target: big.NewRat(24, 1)}, nil)
			flowQueue(t, db, acmeProject, "ACME-200", flowRepoB, "A")
			flowPass(t, db, a, "confirmed rename")
			if got := flowStarts(t, db, "ACME-200"); len(got) != 0 {
				t.Fatalf("one run of the old spelling, limit one of the current name: got starts %v, want none", got)
			}
		})
	}
}

func TestFlowReenteredMemberDoesNotStartAtLimit(t *testing.T) {
	t.Parallel()
	db, a, _, _, _ := flowReadmittedTree(t, rmMerging, true)
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, nil)
	before := issue(t, db, rmReopened)
	openRootGate(t, db)
	inTx(t, db, func(tx pgx.Tx) {
		if err := a.store.PutRankState(t.Context(), tx, testProject,
			record.RankState{Unread: &record.RankUnread{Reason: record.RankReasonNoRoute, Since: fixedNow}}); err != nil {
			t.Fatal(err)
		}
	})
	applyUnsettled(t, db, "flow-proof", "readmitted-tree", intake.ProjectResumed{}, a.engine, a)
	if got := openMemberFlowRun(t, db, rmReopened); got != 0 {
		t.Fatalf("reentered member at the repository limit: got run %d, want no run", got)
	}
	if got := issue(t, db, rmReopened); got.Generation <= before.Generation || got.Phase != phase.Admitted {
		t.Fatalf("reentered member: got generation %d in %s, want newer than %d in admitted", got.Generation, got.Phase, before.Generation)
	}
}

func TestFlowHandedOverRootContinuesItsRunAtTheLimit(t *testing.T) {
	t.Parallel()
	db, a, _, continued, _ := flowReadmittedTree(t, rmMerging, true)
	ctx := t.Context()
	if _, err := db.Exec(ctx, `delete from flow_unseeded where project=$1 and issue=$2`, testProject, rmRoot); err != nil {
		t.Fatal(err)
	}
	var earlier int64
	if err := db.QueryRow(ctx, `insert into flow_runs(project,issue,began_at,began_by) values ($1,$2,$3,'admission') returning id`,
		testProject, rmRoot, fixedNow).Scan(&earlier); err != nil {
		t.Fatal(err)
	}
	root := issue(t, db, rmRoot)
	root.Phase, root.Status, root.DispatchStatus, root.HandedOverFrom = phase.Implementing, "in_progress", "in_progress", testProject+"-700"
	putIssue(t, db, root)
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, rmRoot, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	inTx(t, db, func(tx pgx.Tx) {
		if err := record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: rmRoot, Role: claim.RoleImplementer, Claim: token}); err != nil {
			t.Fatalf("seed the implementer's row of %s: %v", rmRoot, err)
		}
	})
	putClaimRow(t, db, rmRoot, rmRoot, token, claim.RoleImplementer, int(root.Generation), "suspended")
	if got := issue(t, db, rmRoot); record.StandsAt(got) != phase.Implementing || got.HandedOverFrom == "" || !got.MembersOwed {
		t.Fatalf("handed-over root before the pass: got %s, handed over from %q, members owed %t; want implementing, handed over, members owed",
			record.StandsAt(got), got.HandedOverFrom, got.MembersOwed)
	}
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, nil)
	registerApprovedSpec(t, db, a, "root-gate")
	if got := openMemberFlowRun(t, db, rmAccepting); got != continued || len(memberStarts(t, db, rmAccepting)) == 0 {
		t.Fatalf("member with an open run: got run %d and starts %v, want run %d and a worker start", got, memberStarts(t, db, rmAccepting), continued)
	}
	restarted := slices.ContainsFunc(memberStarts(t, db, rmRoot), func(start memberStart) bool { return start.role == claim.RoleImplementer })
	if run := openMemberFlowRun(t, db, rmRoot); run != earlier || !restarted {
		t.Fatalf("root continuing its open run %d at the limit: got run %d and starts %v, want the same run and its implementer restarted",
			earlier, run, memberStarts(t, db, rmRoot))
	}
}

// A re-admitted tree's gate opens while its root waits for the one slot, before its promotion, and the members' return
// opens one new run: the merging member's, whose run ended at the park, or the root's own.
func TestFlowReturningMemberRecordsItsStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, dbMember, opens string }{
		{name: "member", dbMember: rmMerging, opens: rmMerging},
		{name: "root", dbMember: rmReopened, opens: rmRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db, a, _, _, lines := flowReadmittedTree(t, tc.dbMember, true)
			a.cap = 1
			ctx := t.Context()
			if tc.opens == rmRoot {
				if _, err := db.Exec(ctx, `delete from flow_unseeded where project=$1 and issue=$2`, testProject, rmRoot); err != nil {
					t.Fatal(err)
				}
			}
			mark := lines.Len()
			registerApprovedSpec(t, db, a, "root-gate")
			if holdsSlot(t, db, rmRoot) {
				t.Fatalf("the slots = %#v, want %s on none: its gate opens before its promotion", slots(t, db), rmRoot)
			}
			run := openMemberFlowRun(t, db, tc.opens)
			if run == 0 {
				t.Fatalf("%s after the members' return: got no open run, want the run the return opens", tc.opens)
			}
			type startEntry struct {
				Run                 int64
				Repo                string
				InFlight, Delivered int
				Target, Limit       string
				HoldsOn, Known      bool
				Force, Resume       bool
				WithTheRun          bool
			}
			rows, err := db.Query(ctx, `select coalesce(e.run_id,0), lower(e.repo), e.in_flight, e.delivered, coalesce(e.target_hours,''),
				coalesce(e.flow_limit,''), e.holds_on, e.known, e.force, e.resume, coalesce(e.xmin::text = r.xmin::text, false)
				from admission_flow_entries e left join flow_runs r on r.id=e.run_id
				where e.project=$1 and e.issue=$2 and e.kind='start' order by e.id`, testProject, tc.opens)
			if err != nil {
				t.Fatal(err)
			}
			got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (startEntry, error) {
				var e startEntry
				err := row.Scan(&e.Run, &e.Repo, &e.InFlight, &e.Delivered, &e.Target, &e.Limit, &e.HoldsOn, &e.Known, &e.Force, &e.Resume, &e.WithTheRun)
				return e, err
			})
			if err != nil {
				t.Fatal(err)
			}
			want := []startEntry{{Run: run, Repo: flowRepoA, InFlight: 1, Delivered: 1, Target: "48", Limit: "2", HoldsOn: true, Known: true, WithTheRun: true}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("start entries of %s, whose run %d the members' return opened: got %+v, want %+v (one entry, in the transaction that opened the run, with the pass's in flight 1, delivered 1, T 48, limit 2, holds on, reading known)",
					tc.opens, run, got, want)
			}
			var logged []string
			for line := range strings.SplitSeq(lines.String()[mark:], "\n") {
				if strings.Contains(line, `msg="admit: flow start"`) && strings.Contains(line, " issue="+tc.opens+" ") {
					logged = append(logged, line)
				}
			}
			values := " in_flight=1 delivered=1 target_hours=48 flow_limit=2 holds_on=true known=true reasons=[] force=false resume=false"
			if len(logged) != 1 || !strings.Contains(logged[0], fmt.Sprintf(" run_id=%d ", run)) || !strings.HasSuffix(logged[0], values) {
				t.Fatalf("admit: flow start lines of %s: got %q, want one line with run_id=%d and%s", tc.opens, logged, run, values)
			}
		})
	}
}

func flowReadmittedTree(t *testing.T, dbMember string, usesFlow bool) (*pgxpool.Pool, *Admission, string, int64, *strings.Builder) {
	t.Helper()
	const higher = "LEGION-752"
	db := migratedPool(t)
	a, lines := readmittedAdmission(t, 1)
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
	if _, err := db.Exec(t.Context(), `insert into flow_boots(project,first_boot_at) values ($1,$2)`, testProject, fixedNow.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), `insert into flow_unseeded(project,issue) values ($1,$2),($1,$3)`, testProject, rmRoot, rmActive); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), `update flow_runs set ended_at=$3, ended_by='park' where project=$1 and issue=$2`,
		testProject, rmActive, fixedNow); err != nil {
		t.Fatal(err)
	}
	flowQueue(t, db, testProject, higher, flowRepoA, "0")
	if _, err := db.Exec(t.Context(), `update issues set rank='1' where key=$1`, dbMember); err != nil {
		t.Fatal(err)
	}
	a.cap = 8
	if usesFlow {
		flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(48, 1)}, nil)
	}
	seedFixtureRank(t, db, a)
	return db, a, higher, continued, lines
}

func openMemberFlowRun(t *testing.T, db *pgxpool.Pool, key string) int64 {
	t.Helper()
	var id int64
	if err := db.QueryRow(t.Context(), `select coalesce((select id from flow_runs where project=$1 and issue=$2 and ended_at is null),0)`, testProject, key).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
