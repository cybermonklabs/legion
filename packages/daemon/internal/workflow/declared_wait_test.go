package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

func claimRunOf(t *testing.T, pool *pgxpool.Pool, issue string, generation uint64, token claim.Token) record.Run {
	t.Helper()
	var run record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var found bool
		var err error
		run, found, err = record.NewStore().RunOfClaim(t.Context(), tx, issue, generation, token)
		if err == nil && !found {
			t.Fatalf("no stored run of %s at %s generation %d", token, issue, generation)
		}
		return err
	})
	return run
}

func runWaitOf(t *testing.T, pool *pgxpool.Pool, ref record.StepRef) record.Run {
	t.Helper()
	var run record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var found bool
		var err error
		run, found, err = record.NewStore().Run(t.Context(), tx, ref)
		if err == nil && !found {
			t.Fatalf("the original stored run disappeared: %v", ref)
		}
		return err
	})
	return run
}

func claimGenerationOf(t *testing.T, pool *pgxpool.Pool, token claim.Token) uint64 {
	t.Helper()
	var generation uint64
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		generation, err = record.NewStore().ClaimGeneration(t.Context(), tx, token)
		return err
	})
	return generation
}

func applyWaitFacts(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, fact intake.Fact) intake.Result {
	t.Helper()
	result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "test", id, fact, engine, admissionStub{}, WaitReconciler{Engine: engine})
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply %s: result %+v, error %v", id, result, err)
	}
	return result
}

func declareWaitOn(t *testing.T, pool *pgxpool.Pool, engine *Engine, run record.Run, session, id string, at time.Time) record.Run {
	t.Helper()
	result := applyWaitFacts(t, pool, engine, "declare:"+id, intake.WaitDeclared{
		Run: run.Ref, Claim: run.Claim, Generation: claimGenerationOf(t, pool, run.Claim), Session: session, ID: id, WaitingOn: "the remote check",
		At: at, WakeAt: at.Add(time.Hour), TakenEntry: run.Entry.Entry, TakenDelivery: "taken-delivery",
	})
	if result.Wait == nil || result.Wait.Ref != run.Ref || result.Wait.Wait == nil || result.Wait.Wait.ID != id {
		t.Fatalf("declaration did not keep its stored run: %+v", result.Wait)
	}
	return *result.Wait
}

func inFactTx(t *testing.T, pool *pgxpool.Pool, write func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	if err := store.TransactScoped(t.Context(), testpg.ForProject(pool), "the test's fact", treelock.Exclusive(), write); err != nil {
		t.Fatal(err)
	}
}

const (
	waitTesterIssue = "LEGION-209"
	waitTesterEntry = 3
)

func waitTesterClock() time.Time { return time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC) }

func seedWaitTester(t *testing.T, pool *pgxpool.Pool) record.Run {
	t.Helper()
	return seedWaitTesterOn(t, pool, waitTesterIssue, waitTesterIssue, "ses", 0)
}

func seedWaitTesterOn(t *testing.T, pool *pgxpool.Pool, key, tree, session string, slot int) record.Run {
	t.Helper()
	at := waitTesterClock()
	issue := record.Issue{Key: key, Tree: tree, Project: "LEGION",
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: "a worker declaring a wait",
		Phase: phase.Testing, Generation: 1, Status: "in_progress", Rank: "U"}
	if tree != key {
		issue.Parent = &tree
	}
	seedAt(t, pool, issue, issue.Phase)
	seedSlot(t, pool, record.Slot{Issue: issue.Key, Index: slot, AdmittedAt: at})
	token := wakeTokenOf(t, issue.Key, claim.RoleTester)
	seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: claim.RoleTester, Claim: token})
	seedEntry(t, pool, issue.Key, claim.RoleTester, record.RunEntry{Entry: waitTesterEntry, Task: "Test the change."}, at.Add(-2*time.Hour))
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, given_entry, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $3, 'tester', 1, $4, $5, 'ready', $6, 0, 0, 0, 0)`,
		token, tree, key, session, "/sessions/"+session+".jsonl", waitTesterEntry); err != nil {
		t.Fatalf("seed the tester's claim of %s: %v", issue.Key, err)
	}
	return claimRunOf(t, pool, issue.Key, issue.Generation, token)
}

type waitSQLMeter struct {
	pgx.Tx
	statements int
}

func (m *waitSQLMeter) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	m.statements++
	return m.Tx.Query(ctx, sql, args...)
}

func (m *waitSQLMeter) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	m.statements++
	return m.Tx.QueryRow(ctx, sql, args...)
}

func (m *waitSQLMeter) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	m.statements++
	return m.Tx.Exec(ctx, sql, args...)
}

func (m *waitSQLMeter) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	m.statements += batch.Len()
	return m.Tx.SendBatch(ctx, batch)
}

type meteredWaitSettlement struct {
	WaitReconciler
	statements int
}

func (m *meteredWaitSettlement) SettleFact(ctx context.Context, tx pgx.Tx) error {
	meter := &waitSQLMeter{Tx: tx}
	err := m.WaitReconciler.SettleFact(ctx, meter)
	m.statements += meter.statements
	return err
}

func seedOpenRunWait(t *testing.T, pool *pgxpool.Pool, run record.Run, id, session string) {
	t.Helper()
	at := waitTesterClock()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutRunWait(t.Context(), tx, run.Ref, run.Claim, record.RunWait{
			ID: id, Session: session, WaitingOn: "the remote check", DeclaredAt: at,
			WakeAt: at.Add(time.Hour), TakenEntry: run.Entry.Entry,
		})
	})
}

func assertCurrentOpenWaits(t *testing.T, pool *pgxpool.Pool, want int) {
	t.Helper()
	var total, open, issues, claims int
	err := pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (
			where not (r.declared_wait ? 'endedAt') and r.run = 'open'
			and i.project = 'LEGION' and r.generation = i.generation
			and c.session = r.declared_wait->>'session'),
			count(distinct r.issue), count(distinct r.claim)
		from step_starts r left join issues i on i.key = r.issue
		left join claims c on c.token = r.claim
		where r.declared_wait is not null`).Scan(&total, &open, &issues, &claims)
	if err != nil {
		t.Fatal(err)
	}
	if total != want || open != want || issues != want || claims != want {
		t.Fatalf("waits: %d total, %d open and current, %d issues, %d claims; want %d of each",
			total, open, issues, claims, want)
	}
}

type observedWaitingRuns struct {
	record.Store
	refs []record.StepRef
}

func (s *observedWaitingRuns) WaitingRuns(ctx context.Context, tx pgx.Tx, project string) ([]record.Run, error) {
	runs, err := s.Store.WaitingRuns(ctx, tx, project)
	for _, run := range runs {
		s.refs = append(s.refs, run.Ref)
	}
	return runs, err
}

func TestWaitSettlementUsesConstantSQLForStandingRuns(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	reconciler := WaitReconciler{Engine: testEngine(config.DesignGateRootIssues, nil)}
	observed := &observedWaitingRuns{Store: reconciler.Engine.store}
	reconciler.Engine.store = observed
	var refs []record.StepRef
	var counts [3]int
	var lineCounts [3]int
	var seeded int
	for i, size := range [...]int{1, 49, 200} {
		for ; seeded < size; seeded++ {
			tree := fmt.Sprintf("LEGION-%d", 1000+seeded/4)
			if seeded%4 == 0 {
				seedAt(t, pool, record.Issue{Key: tree, Tree: tree, Project: "LEGION", Repo: "acme/widgets",
					GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: "waiting workers' tree",
					Generation: 1, Status: "in_progress", Rank: "U"}, phase.Admitted)
			}
			issue := fmt.Sprintf("LEGION-%d", 2000+seeded)
			session := fmt.Sprintf("session-%d", seeded)
			run := seedWaitTesterOn(t, pool, issue, tree, session, seeded)
			seedOpenRunWait(t, pool, run, issue, session)
			refs = append(refs, run.Ref)
		}
		assertCurrentOpenWaits(t, pool, size)

		meter := meteredWaitSettlement{WaitReconciler: reconciler}
		event := fmt.Sprintf("standing-waits:%d", size)
		observed.refs = nil
		started := time.Now()
		result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "test", event, intake.ControllerTick{}, &meter)
		elapsed := time.Since(started)
		if err != nil || result.Refusal != nil || result.Duplicate || result.Unspent {
			t.Fatalf("apply %s: result %+v, error %v", event, result, err)
		}
		if !slices.Equal(observed.refs, refs) {
			t.Fatalf("settlement read %d runs, want the %d seeded standing runs in issue order", len(observed.refs), size)
		}
		counts[i] = meter.statements
		t.Logf("%d standing waits: %d SQL statements in SettleFact, %s per fact", size, counts[i], elapsed)
		assertCurrentOpenWaits(t, pool, size)
		inFactTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
			issues, err := observed.LiveIssues(ctx, tx, "LEGION")
			if err != nil {
				return err
			}
			meter := &waitSQLMeter{Tx: tx}
			facts, err := record.ReadLineFacts(ctx, meter, observed, "LEGION", issues, nil)
			if err != nil {
				return err
			}
			if len(facts.DeclaredWaits) != size || len(facts.DeclaredWaitReturns) != 0 {
				t.Fatalf("want %d standing waits and no returns, got %d and %d", size, len(facts.DeclaredWaits), len(facts.DeclaredWaitReturns))
			}
			for _, ref := range refs {
				if got := facts.DeclaredWaits[ref.Issue()].ID; got != ref.Issue() {
					t.Fatalf("wait of %s = %q, want its own declaration", ref.Issue(), got)
				}
			}
			lineCounts[i] = meter.statements
			t.Logf("%d standing waits: %d SQL statements in ReadLineFacts", size, meter.statements)
			return nil
		})
	}
	if counts[0] == 0 || counts[0] != counts[1] || counts[0] != counts[2] {
		t.Fatalf("want a nonzero constant SQL statement count for 1, 49, and 200 waits; got %v", counts)
	}
	if lineCounts[0] == 0 || lineCounts[0] != lineCounts[1] || lineCounts[0] != lineCounts[2] {
		t.Fatalf("want constant admission SQL for 1, 49, and 200 waits; got %v", lineCounts)
	}
}

func TestAdmissionKeepsTheFirstStandingWaitOfAnIssue(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Implementing)
	records := record.NewStore()
	first := agentClaim(t, root.Key, "impl-a")
	second := agentClaim(t, root.Key, "impl-b")
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "a", steps: []string{"implementer:impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "b", steps: []string{"implementer:impl-b"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "z", steps: []string{"implementer:impl-z"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	assertSupportedPlan(t, pool, root.Key, root.Generation)
	runA := seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1},
		first, record.RunEntry{Entry: 1, Task: "work of a"}, stepClock, true)
	runB := seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1},
		second, record.RunEntry{Entry: 2, Task: "work of b"}, stepClock.Add(time.Minute), true)
	seedClaimSessionAs(t, pool, first, claim.RoleImplementer, "a")
	seedClaimSessionAs(t, pool, second, claim.RoleImplementer, "b")
	seedOpenRunWait(t, pool, runA, "a", "a")
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 1, AdmittedAt: stepClock})
	other := seedWaitTester(t, pool)
	seedOpenRunWait(t, pool, other, "outside", "ses")
	tag, err := pool.Exec(t.Context(), `update phases set decision = '[]'::jsonb where issue = $1 and role = $2`, other.Ref.Issue(), string(other.Role))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set an undecodable phase outside the line: %s, %v", tag, err)
	}
	inFactTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
		issues, err := records.LiveIssues(ctx, tx, "OTHER")
		if err != nil {
			return err
		}
		observed := &observedWaitingRuns{Store: records}
		facts, err := record.ReadLineFacts(ctx, tx, observed, "OTHER", issues, nil)
		if err != nil {
			return err
		}
		if len(observed.refs) != 0 || len(facts.DeclaredWaits) != 0 || len(facts.DeclaredWaitReturns) != 0 {
			t.Fatal("a different project read a declared wait or return")
		}
		return nil
	})
	check := func(want string, returned bool) {
		t.Helper()
		inFactTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := records.Issue(ctx, tx, root.Key)
			if err != nil {
				return err
			}
			if issue == nil {
				t.Fatalf("no stored issue for %s", root.Key)
			}
			facts, err := record.ReadLineFacts(ctx, tx, records, root.Project, []record.Issue{*issue}, nil)
			if err != nil {
				return err
			}
			got, waiting := facts.DeclaredWaits[root.Key]
			_, back := facts.DeclaredWaitReturns[root.Key]
			if waiting != (want != "") || got.ID != want || back != returned {
				t.Fatalf("standing wait %q (present %t), returned %t; want %q, returned %t", got.ID, waiting, back, want, returned)
			}
			return nil
		})
	}
	issue := issueRecord(t, pool, root.Key)
	if len(issue.Running) != 2 || issue.Running[0].Task != "a" || issue.Running[1].Task != "b" {
		t.Fatalf("running steps = %+v, want both working siblings a and b", issue.Running)
	}
	check("", false)
	seedOpenRunWait(t, pool, runB, "b", "b")
	check("a", false)
	releasedAt := stepClock.Add(time.Hour)
	inFactTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.ReleaseSlotForWait(ctx, tx, root.Key, releasedAt); err != nil {
			return err
		}
		return records.MarkDeclaredWaitRelease(ctx, tx, root.Key, releasedAt)
	})
	seedClaimSessionAs(t, pool, first, claim.RoleImplementer, "new-a")
	check("", true)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return recordtest.SeedHeldTask(t.Context(), tx, runA.Ref.Task(), record.HoldEscalated)
	})
	check("b", false)
	seedClaimSessionAs(t, pool, second, claim.RoleImplementer, "new-b")
	check("", true)
	seedClaimSessionAs(t, pool, second, claim.RoleImplementer, "b")
	check("b", false)
	execSQL(t, pool, `update issues set generation = generation + 1 where key = $1`, root.Key)
	check("", false)
}

func TestAdmissionReadsTheRetroPhaseOnlyWhenTheMergeWaitNoLongerStands(t *testing.T) {
	t.Parallel()
	rig, root := retroAtTheMerge(t)
	records := rig.engine.store
	var runs []record.Run
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		runs, err = records.OpenRuns(t.Context(), tx, []string{root.Key})
		return err
	})
	if len(runs) != 2 || runs[0].Ref.Kind() != record.PlaceMerge || runs[1].Ref.Kind() != record.PlaceRetro {
		t.Fatalf("want a merge and a retro in order, got %+v", runs)
	}
	for _, run := range runs {
		id := run.Ref.Kind()
		seedClaimSessionAs(t, rig.pool, run.Claim, run.Role, id)
		seedOpenRunWait(t, rig.pool, run, id, id)
	}
	retro := runs[1]
	blocked := runWaitOf(t, rig.pool, retro.Ref).Wait
	blocked.Blockers = []string{firstBlocker}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return records.PutRunWait(t.Context(), tx, retro.Ref, retro.Claim, *blocked)
	})
	issue := issueRecord(t, rig.pool, root.Key)
	inFactTx(t, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		facts, err := record.ReadLineFacts(ctx, tx, records, root.Project, []record.Issue{*issue}, nil)
		if err != nil {
			return err
		}
		if got := facts.DeclaredWaits[root.Key].ID; got != record.PlaceMerge {
			t.Fatalf("standing wait = %q, want the merger's wait", got)
		}
		if !slices.Equal(facts.BlockerWaiters, []string{root.Key}) {
			t.Fatalf("blocker waiters = %v, want %s for the later retro wait", facts.BlockerWaiters, root.Key)
		}
		return nil
	})
	seedOpenRunWait(t, rig.pool, retro, record.PlaceRetro, record.PlaceRetro)
	tag, err := rig.pool.Exec(t.Context(), `update phases set decision = '[]'::jsonb where issue = $1`, root.Key)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("set an undecodable phase for the retro: %s, %v", tag, err)
	}
	inFactTx(t, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		facts, err := record.ReadLineFacts(ctx, tx, records, root.Project, []record.Issue{*issue}, nil)
		if err != nil {
			return fmt.Errorf("the standing merge wait should skip the retro: %w", err)
		}
		if got := facts.DeclaredWaits[root.Key].ID; got != record.PlaceMerge {
			t.Fatalf("standing wait = %q, want the merger's wait", got)
		}
		return nil
	})
	seedClaimSessionAs(t, rig.pool, runs[0].Claim, runs[0].Role, "replacement")
	inFactTx(t, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.ReadLineFacts(ctx, tx, records, root.Project, []record.Issue{*issue}, nil)
		var decodeErr *json.UnmarshalTypeError
		if !errors.As(err, &decodeErr) || decodeErr.Value != "array" {
			t.Fatalf("after the merger changed sessions: got %v, want the retro's phase decode error", err)
		}
		return nil
	})
}

func TestSessionNewsEndsADeclaredWaitBeforeItsBlockerCloses(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	run := declareBlockedWait(t, rig, firstBlocker)
	news := intake.WaitNews{Issue: run.Ref.Issue(), Claim: run.Claim, Session: run.Wait.Session, ID: run.Wait.ID}
	if !applyWaitFacts(t, rig.pool, rig.engine, "wake-news", news).WaitEnded {
		t.Fatal("news delivered to the waiting session did not end the wait")
	}
	blockerMoves(t, rig, firstBlocker, "done", 2)
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("news already reached the session; got extra starts: %+v", starts)
	}
}

func TestCheckAndMessageNewsLeavesADeclaredWaitOpenUntilTheWorkerReportsIt(t *testing.T) {
	t.Parallel()
	const issue, session = "LEGION-208", "session-implementer"
	for _, name := range []string{"CI settlement", "role message", "session message"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			token := wakeToken(t, claim.RoleImplementer)
			changed, err := rig.pool.Exec(t.Context(), `update claims set state = 'working' where token = $1`, string(token))
			if err != nil || changed.RowsAffected() != 1 {
				t.Fatalf("make the implementer's claim live: %d rows, %v", changed.RowsAffected(), err)
			}
			run := claimRunOf(t, rig.pool, issue, wakeIssueGeneration, token)
			run = declareWaitOn(t, rig.pool, rig.engine, run, session, "wake-wait", wakeAt)
			var fact intake.Fact
			switch name {
			case "CI settlement":
				fact = settlement("head1", "build")
			case "role message":
				fact = intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token), At: wakeAt, Report: "role-news"}
			case "session message":
				fact = intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: session, At: wakeAt, Report: "session-news"}
			}
			applyWaitFacts(t, rig.pool, rig.engine, "wake-news", fact)
			if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
				t.Fatalf("%s queued worker starts: %+v", name, starts)
			}
			if name == "CI settlement" {
				told := false
				for _, message := range roleMessagesOf(t, rig.pool, issue) {
					if message.Role == string(token) && strings.Contains(message.Body, "head1") && strings.Contains(message.Body, "build") {
						told = true
					}
				}
				if !told {
					t.Fatal("the settlement queued no implementer notice naming its head and check")
				}
			} else if marked := messageMarked(t, rig.pool); !slices.Contains(marked, string(token)) {
				t.Fatalf("%s did not mark the implementer's message: %v", name, marked)
			}
			kept := runWaitOf(t, rig.pool, run.Ref)
			if kept.Wait == nil || kept.Wait.EndedAt != nil {
				t.Fatalf("%s ended the wait before session receipt: %+v", name, kept.Wait)
			}
			generation := claimGenerationOf(t, rig.pool, token)
			for _, unmatched := range []intake.WaitNews{
				{Issue: issue, Claim: token, Generation: generation, Session: "old-session", ID: run.Wait.ID},
				{Issue: issue, Claim: token, Generation: generation, Session: session, ID: "old-wait"},
			} {
				result := applyWaitFacts(t, rig.pool, rig.engine, unmatched.Session+":"+unmatched.ID, unmatched)
				kept = runWaitOf(t, rig.pool, run.Ref)
				if result.WaitEnded || kept.Wait == nil || kept.Wait.EndedAt != nil {
					t.Fatalf("unmatched receipt %+v ended the wait: result %+v, wait %+v", unmatched, result, kept.Wait)
				}
			}
			news := applyWaitFacts(t, rig.pool, rig.engine, "wait-news", intake.WaitNews{
				Issue: issue, Claim: token, Generation: generation, Session: session, ID: run.Wait.ID,
			})
			kept = runWaitOf(t, rig.pool, run.Ref)
			if !news.WaitEnded || kept.Wait == nil || kept.Wait.EndedAt == nil ||
				kept.Wait.EndCause != "news reached the session" || kept.Wait.EndedBy != "news:"+run.Wait.ID {
				t.Fatalf("the session's receipt did not end its wait: result %+v, wait %+v", news, kept.Wait)
			}
			current := claimRunOf(t, rig.pool, issue, wakeIssueGeneration, token)
			if current.Ref != run.Ref || current.Entry.Entry != run.Entry.Entry || current.Mark != record.RunOpen ||
				current.Wait == nil || current.Wait.ID != run.Wait.ID {
				t.Fatalf("session receipt changed the worker's run: before %+v, after %+v", run, current)
			}
			if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
				t.Fatalf("session receipt queued worker starts: %+v", starts)
			}
			if stored := issueRecord(t, rig.pool, issue); stored == nil || stored.Phase != phase.Implementing {
				t.Fatalf("news changed the issue's phase: %+v", stored)
			}
		})
	}
}

func TestDeclaredWaitTimeStartsTheClaimButAReplacedTimeSendsNothing(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	token := wakeToken(t, claim.RoleImplementer)
	run := claimRunOf(t, rig.pool, "LEGION-208", wakeIssueGeneration, token)
	first := declareWaitOn(t, rig.pool, rig.engine, run, "session-implementer", "first-time", wakeAt)
	second := declareWaitOn(t, rig.pool, rig.engine, run, "session-implementer", "second-time", wakeAt)
	rig.clock.now = second.Wait.WakeAt
	applyWaitFacts(t, rig.pool, rig.engine, "first-time-due", intake.WaitDue{Issue: "LEGION-208", ID: first.Wait.ID})
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("a replaced wait sent a time task: %+v", starts)
	}
	applyWaitFacts(t, rig.pool, rig.engine, "second-time-due", intake.WaitDue{Issue: "LEGION-208", ID: second.Wait.ID})
	starts := superviseRowsOf(t, rig.pool, "LEGION-208", "start")
	if len(starts) != 1 || starts[0].Role != claim.RoleImplementer || starts[0].WaitID != second.Wait.ID ||
		!strings.Contains(starts[0].Task, second.Wait.ID) || !strings.Contains(starts[0].Task, second.Wait.WaitingOn) {
		t.Fatalf("start rows = %+v, want the implementer's one time task, fenced on and naming wait %s", starts, second.Wait.ID)
	}
	kept := runWaitOf(t, rig.pool, run.Ref)
	if kept.Wait == nil || kept.Wait.EndedAt == nil || kept.Wait.EndCause != "its time came" {
		t.Fatalf("the time task left its wait standing: %+v", kept.Wait)
	}
}

func TestDeclaredWaitTimeQueuesTheTaskOfAClaimNeverReleased(t *testing.T) {
	t.Parallel()
	for _, state := range []supervise.ClaimState{supervise.StateWorking, supervise.StateIdle} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			token := wakeToken(t, claim.RoleImplementer)
			made, err := rig.pool.Exec(t.Context(), `update claims set state = $2 where token = $1`,
				string(token), string(state))
			if err != nil || made.RowsAffected() != 1 {
				t.Fatalf("make the implementer's claim live: %d rows, %v", made.RowsAffected(), err)
			}
			run := claimRunOf(t, rig.pool, "LEGION-208", wakeIssueGeneration, token)
			wait := declareWaitOn(t, rig.pool, rig.engine, run, "session-implementer", "live-time", wakeAt)
			rig.clock.now = wait.Wait.WakeAt
			applyWaitFacts(t, rig.pool, rig.engine, "live-time-due", intake.WaitDue{Issue: "LEGION-208", ID: wait.Wait.ID})
			starts := superviseRowsOf(t, rig.pool, "LEGION-208", "start")
			if len(starts) != 1 || starts[0].Role != claim.RoleImplementer || starts[0].WaitID != wait.Wait.ID ||
				!strings.Contains(starts[0].Task, wait.Wait.ID) || !strings.Contains(starts[0].Task, wait.Wait.WaitingOn) {
				t.Fatalf("start rows = %+v, want the %s implementer's one time task, fenced on and naming wait %s", starts, state, wait.Wait.ID)
			}
			kept := runWaitOf(t, rig.pool, run.Ref)
			if kept.Wait == nil || kept.Wait.EndedAt == nil || kept.Wait.EndCause != "its time came" {
				t.Fatalf("the %s claim's time task left its wait standing: %+v", state, kept.Wait)
			}
		})
	}
}

func TestDeclaredWaitSendGuardDistinguishesTakenWorkFromNewWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		delivery supervise.Delivery
		holds    bool
	}{
		{"same taken entry", supervise.Delivery{ID: "outbox:old", Entry: waitTesterEntry}, true},
		{"death in the taken task's first turn", supervise.Delivery{ID: "outbox:taken", Entry: waitTesterEntry, Interrupted: true}, true},
		{"the taken task of no entry sent again", supervise.Delivery{ID: "taken-delivery"}, true},
		{"relaunch sentence", supervise.Delivery{ID: "relaunch:notice"}, true},
		{"owed newer entry", supervise.Delivery{ID: "outbox:new", Entry: waitTesterEntry + 1}, false},
		{"operator task with no entry", supervise.Delivery{ID: "operator-task"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := testEngine(config.DesignGateRootIssues, nil)
			run := seedWaitTester(t, pool)
			run = declareWaitOn(t, pool, engine, run, "ses", "send-wait", waitTesterClock())
			inFactTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
				c := supervise.Claim{Token: run.Claim, Issue: waitTesterIssue, Role: claim.RoleTester, Session: "ses"}
				id, holds, err := engine.WaitHoldsSend(ctx, tx, c, tc.delivery)
				if err != nil {
					return err
				}
				if id != run.Wait.ID || holds != tc.holds {
					t.Fatalf("send %s = %q, held %t, want %q held %t", tc.name, id, holds, run.Wait.ID, tc.holds)
				}
				if !holds {
					return engine.EndWaitAtSend(ctx, tx, c, tc.delivery, id)
				}
				return nil
			})
			kept := runWaitOf(t, pool, run.Ref)
			if (kept.Wait.EndedAt == nil) != tc.holds {
				t.Fatalf("send %s left wait %+v", tc.name, kept.Wait)
			}
		})
	}
}

func TestDeclaredWaitSettlementFollowsTheStoredRunsLifecycle(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"unchanged", "completion", "held", "phase changed", "left workflow", "tree lingers", "fresh session", "run ended"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := testEngine(config.DesignGateRootIssues, nil)
			run := seedWaitTester(t, pool)
			run = declareWaitOn(t, pool, engine, run, "ses", "lifecycle-wait", waitTesterClock())
			inFactTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
				ctx = engine.OpenFact(ctx)
				records := record.NewStore()
				issue, err := records.Issue(ctx, tx, waitTesterIssue)
				if err != nil {
					return err
				}
				switch name {
				case "completion":
					rows, err := records.Phases(ctx, tx, waitTesterIssue)
					if err != nil {
						return err
					}
					row, _ := record.StepRowOf(rows, run.Role, run.Ref.Task().String(), run.Ref.Position())
					row.Issue, row.HandoffRecord = waitTesterIssue, "test-result"
					if err := records.PutPhase(ctx, tx, row); err != nil {
						return err
					}
				case "held":
					if err := recordtest.SeedHeldTask(ctx, tx, run.Ref.Task(), record.HoldEscalated); err != nil {
						return err
					}
				case "phase changed":
					if err := records.MoveTask(ctx, tx, run.Ref.Task(), record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
						return err
					}
					if err := engine.WriteIssue(ctx, tx, *issue); err != nil {
						return err
					}
				case "left workflow":
					issue.Status = "backlog"
					if err := recordtest.WriteIssue(ctx, tx, records, *issue); err != nil {
						return err
					}
				case "tree lingers":
					until := waitTesterClock().Add(time.Hour)
					issue.LingerUntil = &until
					if err := recordtest.WriteIssue(ctx, tx, records, *issue); err != nil {
						return err
					}
				case "fresh session":
					if _, err := tx.Exec(ctx, "update claims set session = 'new-session' where token = $1", string(run.Claim)); err != nil {
						return err
					}
				case "run ended":
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
				}
				if name == "phase changed" {
					if err := engine.SettleFact(ctx, tx); err != nil {
						return err
					}
				}
				return (WaitReconciler{Engine: engine}).SettleFact(ctx, tx)
			})
			kept := runWaitOf(t, pool, run.Ref)
			if kept.Wait == nil || kept.Wait.ID != run.Wait.ID {
				t.Fatalf("%s lost the original declaration: %+v", name, kept.Wait)
			}
			if name == "unchanged" {
				if kept.Wait.EndedAt != nil {
					t.Fatalf("unchanged work ended its wait: %+v", kept.Wait)
				}
				return
			}
			if kept.Wait.EndedAt == nil || kept.Wait.EndCause == "" {
				t.Fatalf("%s left the old run's wait standing: %+v", name, kept.Wait)
			}
			if name == "run ended" {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					next, err := record.NewStore().StartRun(t.Context(), tx, run.Ref.Task(), run.Ref.Place().TaskPlace(), record.RunStart{
						Claim: run.Claim, StartedAt: waitTesterClock(), Entry: record.RunEntry{Entry: run.Entry.Entry + 1},
						Record: func(ref record.StepRef) record.StepRecord {
							kept := run.Kept
							kept.ID = StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts())
							return kept
						},
					})
					if err == nil && (next.Wait != nil || next.Ref == run.Ref) {
						t.Fatalf("the next run inherited the old wait: %+v", next)
					}
					return err
				})
			}
		})
	}
}

type waitingRunsWithOrphan struct {
	record.Store
	orphan record.StepRef
}

func (s waitingRunsWithOrphan) WaitingRuns(ctx context.Context, tx pgx.Tx, project string) ([]record.Run, error) {
	runs, err := s.Store.WaitingRuns(ctx, tx, project)
	if err != nil {
		return nil, err
	}
	for _, run := range runs {
		if run.Ref == s.orphan {
			return nil, fmt.Errorf("the project scan already returns the orphaned wait of %s; remove the test injection", s.orphan.Issue())
		}
	}
	run, found, err := s.Store.Run(ctx, tx, s.orphan)
	if err != nil {
		return nil, err
	}
	if !found || run.Wait == nil || run.Wait.EndedAt != nil {
		return nil, fmt.Errorf("deleting issue %s must leave its open wait in step_starts, outside the project scan", s.orphan.Issue())
	}
	return append(runs, run), nil
}

func seedNoPhaseRetroWait(t *testing.T, pool *pgxpool.Pool, issue, tree, session, id string) record.Run {
	t.Helper()
	at := waitTesterClock()
	const generation = 1
	seedAt(t, pool, record.Issue{Key: issue, Tree: tree, Parent: &tree, Project: "LEGION", Repo: "acme/widgets",
		GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: "a child with an independent retro",
		Generation: generation, Status: "in_progress", Rank: "U"}, phase.Verifying)
	agent := wakeTokenOf(t, issue, claim.RoleImplementer)
	records := record.NewStore()
	var run record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx := t.Context()
		task := storedTaskID(t, tx, records, issue, generation, "default")
		var err error
		run, err = records.StartRun(ctx, tx, task, record.TaskPlace{Kind: record.PlaceRetro}, record.RunStart{
			Claim: agent, StartedAt: at, Entry: record.RunEntry{Entry: 1, Task: "Review the completed work."},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: StepID(issue, generation, ref.Place(), ref.Starts()), Task: ref.Task().String(),
					Kind: ref.Kind(), Role: string(claim.RoleImplementer), Generation: generation, Agent: string(agent), StartedAt: &at}
			},
		})
		if err != nil {
			return err
		}
		if err := records.MarkRunStarted(ctx, tx, issue, generation, tree, at.Add(-time.Hour), true); err != nil {
			return err
		}
		if err := records.MarkRetroStarted(ctx, tx, issue, generation, at); err != nil {
			return err
		}
		if err := records.OpenRetroAfterClose(ctx, tx, issue, generation, tree, at, at.Add(time.Hour), agent, run.Entry.Entry); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, given_entry, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', $2, $3, 'implementer', 1, $4, $5, 'ready', $6, 0, 0, 0, 0)`,
			agent, tree, issue, session, "/sessions/"+session+".jsonl", run.Entry.Entry)
		return err
	})
	seedOpenRunWait(t, pool, run, id, session)
	return run
}

func TestWaitSettlementEndsSeveralRunsForTheirOwnCauses(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	records := engine.store
	at := waitTesterClock()

	const deletedRoot = "LEGION-3000"
	const lingeringRoot = "LEGION-3100"
	const standingRoot = "LEGION-3200"
	for _, root := range []string{lingeringRoot, standingRoot} {
		seedAt(t, pool, record.Issue{Key: root, Tree: root, Project: "LEGION", Repo: "acme/widgets",
			GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: "a waiting child's root",
			Generation: 1, Status: "in_progress", Rank: "U"}, phase.Admitted)
	}
	cases := []struct {
		name, issue, tree, cause string
		retro, backlog           bool
		run                      record.Run
	}{
		{name: "deleted issue", issue: deletedRoot, cause: "issue no longer recorded"},
		{name: "ended run", cause: "run ended"},
		{name: "issue readmitted", cause: "new generation"},
		{name: "issue backlogged", backlog: true, cause: "left the workflow"},
		{name: "child of deleted root", tree: deletedRoot, cause: "tree closed or lingers"},
		{name: "child of lingering root", tree: lingeringRoot, cause: "tree closed or lingers"},
		{name: "step lost its role", cause: "run has no working phase"},
		{name: "held task", cause: "step no longer open"},
		{name: "step reported completion", cause: "completed"},
		{name: "claim replaced its session", cause: "fresh session"},
		{name: "child still waiting", tree: standingRoot, cause: ""},
		{name: "open retro after close", tree: standingRoot, retro: true, backlog: true, cause: ""},
		{name: "open retro in lingering tree", tree: lingeringRoot, retro: true, cause: ""},
		{name: "ended retro after close", tree: standingRoot, retro: true, backlog: true, cause: "left the workflow"},
		{name: "open retro with fresh session", tree: lingeringRoot, retro: true, cause: "fresh session"},
	}
	for i := range cases {
		tc := &cases[i]
		if tc.issue == "" {
			tc.issue = fmt.Sprintf("LEGION-%d", 3300+i)
		}
		if tc.tree == "" {
			tc.tree = tc.issue
		}
		if tc.retro {
			tc.run = seedNoPhaseRetroWait(t, pool, tc.issue, tc.tree, tc.issue, tc.issue)
		} else {
			tc.run = seedWaitTesterOn(t, pool, tc.issue, tc.tree, tc.issue, i)
			seedOpenRunWait(t, pool, tc.run, tc.issue, tc.issue)
		}
	}
	assertCurrentOpenWaits(t, pool, len(cases))
	applyWaitSettlementTestFact(t, pool, "before-wait-causes", intake.ControllerTick{}, WaitReconciler{Engine: engine})
	assertCurrentOpenWaits(t, pool, len(cases))
	for _, tc := range cases {
		if tc.name != "claim replaced its session" && tc.name != "open retro with fresh session" {
			continue
		}
		tag, err := pool.Exec(t.Context(), "update claims set session = $2 where token = $1",
			string(tc.run.Claim), tc.issue+"-new-session")
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("replace the session outside a fact for %s: %s, %v", tc.issue, tag, err)
		}
	}

	inFactTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
		change := func(sql string, args ...any) error {
			tag, err := tx.Exec(ctx, sql, args...)
			if err == nil && tag.RowsAffected() != 1 {
				return fmt.Errorf("%q with %v changed %d rows, want 1", sql, args, tag.RowsAffected())
			}
			return err
		}
		if err := change("update issues set linger_until = $2 where key = $1", lingeringRoot, at.Add(time.Hour)); err != nil {
			return err
		}
		for _, tc := range cases {
			if tc.backlog {
				if err := change("update issues set status = 'backlog' where key = $1", tc.issue); err != nil {
					return err
				}
			}
			run := tc.run
			var err error
			switch tc.name {
			case "deleted issue":
				err = change("delete from issues where key = $1", tc.issue)
			case "ended run":
				var ended bool
				_, ended, err = records.EndRun(ctx, tx, run.Ref, "")
				if err == nil && !ended {
					err = fmt.Errorf("did not end the run of %s", tc.issue)
				}
			case "issue readmitted":
				err = change("update issues set generation = generation + 1 where key = $1", tc.issue)
			case "step lost its role":
				err = change("update step_starts set role = '' where issue = $1 and run = 'open'", tc.issue)
			case "held task":
				err = recordtest.SeedHeldTask(ctx, tx, run.Ref.Task(), record.HoldEscalated)
			case "step reported completion":
				err = records.PutPhase(ctx, tx, record.PhaseRow{Issue: tc.issue, Role: run.Role, Claim: run.Claim,
					StepTask: run.Ref.Task().String(), StepPlace: run.Ref.Position(), HandoffRecord: "test-result", CompletedAt: at})
			case "ended retro after close":
				var ended bool
				_, ended, err = records.EndRetroAfterClose(ctx, tx, tc.issue, run.Ref.Generation(), at,
					record.RetroOutcomePassed, record.RetroEndReport)
				if err == nil && !ended {
					err = fmt.Errorf("did not end the retro of %s", tc.issue)
				}
			}
			if err != nil {
				return fmt.Errorf("set up %s: %w", tc.name, err)
			}
		}
		return nil
	})

	engine.store = waitingRunsWithOrphan{Store: records, orphan: cases[0].run.Ref}
	applyWaitSettlementTestFact(t, pool, "several-wait-causes", intake.ControllerTick{}, WaitReconciler{Engine: engine})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertWaitSettlementCause(t, pool, tc.run, tc.issue, tc.cause)
		})
	}
}

func applyWaitSettlementTestFact(t *testing.T, pool *pgxpool.Pool, id string, fact intake.Fact, handlers ...intake.Handler) {
	t.Helper()
	result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "test", id, fact, handlers...)
	if err != nil || result.Refusal != nil || result.Duplicate || result.Unspent {
		t.Fatalf("apply %s: result %+v, error %v", id, result, err)
	}
}

func assertWaitSettlementCause(t *testing.T, pool *pgxpool.Pool, run record.Run, id, cause string) {
	t.Helper()
	wait := runWaitOf(t, pool, run.Ref).Wait
	if wait == nil || wait.ID != id {
		t.Fatalf("original wait %q disappeared: %+v", id, wait)
	}
	if open := wait.EndedAt == nil; open != (cause == "") || wait.EndCause != cause {
		t.Fatalf("wait %s: open=%t, cause=%q; want open=%t, cause=%q", id, open, wait.EndCause, cause == "", cause)
	}
}

func TestWaitSettlementReturnsDecodeErrorsOnlyForNeededPhases(t *testing.T) {
	t.Parallel()
	for _, ended := range []bool{true, false} {
		t.Run(map[bool]string{true: "run ended", false: "phase needed"}[ended], func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := testEngine(config.DesignGateRootIssues, nil)
			const id = "phase-read-wait"
			run := declareWaitOn(t, pool, engine, seedWaitTester(t, pool), "ses", id, waitTesterClock())
			var standing record.Run
			const standingID = "other-phase-read-wait"
			if ended {
				standing = seedWaitTesterOn(t, pool, "LEGION-210", "LEGION-210", "standing", 1)
				seedOpenRunWait(t, pool, standing, standingID, "standing")
			}
			inFactTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
				if ended {
					_, changed, err := record.NewStore().EndRun(ctx, tx, run.Ref, "")
					if err != nil {
						return err
					}
					if !changed {
						return fmt.Errorf("did not end run %v", run.Ref)
					}
				}
				tag, err := tx.Exec(ctx, `update phases set decision = '[]'::jsonb
					where issue = $1 and role = $2`, run.Ref.Issue(), string(run.Role))
				if err != nil {
					return err
				}
				if tag.RowsAffected() != 1 {
					return fmt.Errorf("set the undecodable decision on %d phases, want 1", tag.RowsAffected())
				}
				return nil
			})

			result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "test",
				"settle-undecodable-phase", intake.ControllerTick{}, WaitReconciler{Engine: engine})
			wantCause := ""
			if ended {
				wantCause = "run ended"
				if err != nil || result.Refusal != nil || result.Duplicate || result.Unspent {
					t.Fatalf("settle ended run: result %+v, error %v", result, err)
				}
				assertWaitSettlementCause(t, pool, standing, standingID, "")
			} else {
				var decodeErr *json.UnmarshalTypeError
				if !errors.As(err, &decodeErr) || decodeErr.Value != "array" {
					t.Fatalf("settle a run that needs the phase: got %v, want a JSON array decode error", err)
				}
			}
			wait := runWaitOf(t, pool, run.Ref).Wait
			if wait == nil || wait.ID != id || (wait.EndedAt != nil) != ended || wait.EndCause != wantCause {
				t.Fatalf("stored wait = %+v, want id %q, ended=%t, cause=%q", wait, id, ended, wantCause)
			}
		})
	}
}

func TestAResumeStartKeepsTheWaitButAnOwedNewEntryEndsItAtEnqueue(t *testing.T) {
	t.Parallel()
	for _, resume := range []bool{true, false} {
		t.Run(map[bool]string{true: "resume", false: "new entry"}[resume], func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := testEngine(config.DesignGateRootIssues, nil)
			run := seedWaitTester(t, pool)
			run = declareWaitOn(t, pool, engine, run, "ses", "enqueue-wait", waitTesterClock())
			inFactTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
				start := record.SuperviseRequest{Op: "start", Tree: waitTesterIssue, Role: claim.RoleTester,
					Generation: 1, Phase: phase.Testing, Task: "the new task", ResumeTask: resume}
				if !resume {
					start.Entry = waitTesterEntry + 1
				}
				return StartOrOwe(ctx, tx, record.NewStore(), waitTesterIssue, start, waitTesterClock())
			})
			kept := runWaitOf(t, pool, run.Ref)
			if (kept.Wait.EndedAt == nil) != resume {
				t.Fatalf("resume %t left wait %+v", resume, kept.Wait)
			}
			rows := outboxOf(t, pool, string(record.OutboxKindSupervise))
			if len(rows) != 1 {
				t.Fatalf("supervise rows = %+v, want exactly one", rows)
			}
			task, ok := rows[0].payload["task"].(string)
			if rows[0].issue != waitTesterIssue || !ok || !strings.Contains(task, "the new task") {
				t.Fatalf("the start was lost while deciding its wait: %+v", rows)
			}
		})
	}
}
