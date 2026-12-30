package admit

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const ciWait = "CI on head-42"

func TestADeclaredWaitGivesTheSlotBackAndItsReturnNeedsNoSpareSlot(t *testing.T) {
	t.Parallel()
	const (
		filler = "LEGION-50"
		waiter = "LEGION-51"
		root   = "LEGION-60"
	)
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedStarted(t, pool, filler, phase.Implementing, nil)
	seedMirror(t, pool, filler, "in_progress")
	seedStarted(t, pool, waiter, phase.Implementing, nil)
	seedMirror(t, pool, waiter, "in_progress")
	pwPullRequest(t, pool, waiter, record.PullRequestOpen)
	implementer := putWorkerClaim(t, pool, waiter, waiter, claim.RoleImplementer, 1, supervise.StateIdle, "")
	session := pnSession(t, pool, implementer)
	seedWaiting(t, pool, root, "B")
	seedMirror(t, pool, root, "todo")

	tick(t, pool, admission, "before-the-wait")
	assertRowHolders(t, pool, filler, waiter)

	var run record.Run
	inTx(t, pool, func(tx pgx.Tx) {
		var found bool
		var err error
		run, found, err = record.NewStore().RunOfClaim(context.Background(), tx, waiter, 1, implementer)
		if err != nil || !found || run.Mark != record.RunOpen {
			t.Fatalf("the run %s works = %+v (found %t, %v), want its open implementing run", implementer, run, found, err)
		}
	})
	pwApplied(t, pool, admission, "api", "wait-declared:ci", intake.WaitDeclared{Run: run.Ref, Claim: implementer, Session: session,
		ID: "ci-wait", WaitingOn: ciWait, At: fixedNow, WakeAt: fixedNow.Add(time.Hour), TakenEntry: run.Entry.Entry})

	assertRowHolders(t, pool, filler, root)
	if released := issue(t, pool, waiter); released.ReleasedForWaitAt == nil {
		t.Fatalf("%s holds no row and carries no release mark, want the mark of the row its declared wait gave back", waiter)
	}
	state := pnState(t, pool, admission)
	if by, listed := pnBlocked(state, waiter); listed {
		t.Fatalf("admission.blocked names %s blocked by %v, want no row: a declared wait is no issue", waiter, by)
	}
	entry := spEntry(spLine(t, pool), waiter)
	if entry == nil || entry.Kind != record.LineWaitingOnIssue || entry.WaitingOn != ciWait || len(entry.Waits) != 0 {
		t.Fatalf("the line holds %s as %+v, want a member that gave its slot back for its worker's declared wait %q and no issue", waiter, entry, ciWait)
	}
	pwApplied(t, pool, admission, "github", "settled", intake.PullRequestChecks{Repo: "acme/widgets", Number: 42, HeadSHA: "head-42",
		Generation: 1, Snapshot: "settled-head-42", CheckRuns: []record.AttemptRun{{Name: "unit", ID: 70}}, Failing: []string{"unit"},
		Cancelled: []string{}})

	told := slices.ContainsFunc(pwPayloads[record.RoleMessage](t, pool, waiter), func(message record.RoleMessage) bool {
		return message.Role == string(implementer) && strings.Contains(message.Body, "unit")
	})
	if !told {
		t.Fatalf("the role messages of %s = %+v, want the settlement told to %s", waiter, pwPayloads[record.RoleMessage](t, pool, waiter), implementer)
	}
	assertRowHolders(t, pool, filler, root)
	pwApplied(t, pool, admission, "api", "wait-redeclared:ci", intake.WaitDeclared{Run: run.Ref, Claim: implementer, Session: session,
		ID: "ci-wait", WaitingOn: ciWait, At: fixedNow.Add(time.Minute), WakeAt: fixedNow.Add(time.Hour), TakenEntry: run.Entry.Entry})
	assertRowHolders(t, pool, filler, root)

	pwApplied(t, pool, admission, "api", "wait-news:ci", intake.WaitNews{Issue: waiter, Claim: implementer, Session: session, ID: "ci-wait"})

	assertRowHolders(t, pool, filler, root, waiter)
	if back := issue(t, pool, waiter); back.ReleasedForWaitAt != nil || back.Phase != phase.Implementing {
		t.Fatalf("%s after its wait ended = phase %s, release mark %v; want implementing with the mark gone", waiter, back.Phase, back.ReleasedForWaitAt)
	}
}

func TestTheSlotADeclaredWaitReleasedComesBackHoweverTheWaitEnds(t *testing.T) {
	t.Parallel()
	const (
		waiter = "LEGION-61"
		filler = "LEGION-62"
		wait   = "first-wait"
	)
	type rig struct {
		pool        *pgxpool.Pool
		admission   *Admission
		implementer claim.Token
		session     string
	}
	openRun := func(t *testing.T, r rig) record.Run {
		t.Helper()
		var run record.Run
		inTx(t, r.pool, func(tx pgx.Tx) {
			var found bool
			var err error
			run, found, err = record.NewStore().RunOfClaim(context.Background(), tx, waiter, 1, r.implementer)
			if err != nil || !found || run.Mark != record.RunOpen {
				t.Fatalf("the run %s works = %+v (found %t, %v), want its open implementing run", r.implementer, run, found, err)
			}
		})
		return run
	}
	declare := func(t *testing.T, r rig, id string) {
		t.Helper()
		run := openRun(t, r)
		pwApplied(t, r.pool, r.admission, "api", "wait-declared:"+id, intake.WaitDeclared{Run: run.Ref, Claim: r.implementer, Session: r.session,
			ID: id, WaitingOn: ciWait, At: fixedNow, WakeAt: fixedNow.Add(time.Hour), TakenEntry: run.Entry.Entry})
		assertRowHolders(t, r.pool, filler)
	}
	news := func(t *testing.T, r rig, id string) {
		t.Helper()
		pwApplied(t, r.pool, r.admission, "api", "wait-news:"+id, intake.WaitNews{Issue: waiter, Claim: r.implementer, Session: r.session, ID: id})
	}
	for _, tc := range []struct {
		name string
		ends func(*testing.T, rig)
	}{
		{"another declared wait replaces it, and news ends that one", func(t *testing.T, r rig) {
			declare(t, r, "second-wait")
			news(t, r, "second-wait")
		}},
		{"new work is delivered to the waiting run", func(t *testing.T, r rig) {
			if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), testpg.ForProject(r.pool), func(ctx context.Context, tx pgx.Tx) error {
				return r.admission.engine.EndWaitAtSend(ctx, tx, supervise.Claim{Issue: waiter, Token: r.implementer},
					supervise.Delivery{ID: "outbox:7"}, wait)
			}); err != nil {
				t.Fatalf("end the wait at the send of new work: %v", err)
			}
			tick(t, r.pool, r.admission, "after-the-delivery")
		}},
		{"new work starts another run of the step", func(t *testing.T, r rig) {
			startRoleStep(t, r.pool, waiter, claim.RoleImplementer, r.implementer, 2)
			tick(t, r.pool, r.admission, "after-the-new-run")
		}},
		{"new work starts another run of the step, and news ends that run's own wait", func(t *testing.T, r rig) {
			startRoleStep(t, r.pool, waiter, claim.RoleImplementer, r.implementer, 2)
			declare(t, r, "second-wait")
			news(t, r, "second-wait")
		}},
		{"a followed topic wakes its session", func(t *testing.T, r rig) {
			run := openRun(t, r)
			inTx(t, r.pool, func(tx pgx.Tx) {
				if ended, err := record.NewStore().EndRunWait(context.Background(), tx, run.Ref, wait, "wake: followed_topic",
					"wake:followed_topic", fixedNow); err != nil || !ended {
					t.Fatalf("end the wait at the wake: ended %t, %v", ended, err)
				}
			})
			tick(t, r.pool, r.admission, "after-the-wake")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := rig{pool: migratedPool(t), admission: quiet(t, 1)}
			seedStarted(t, r.pool, waiter, phase.Implementing, nil)
			seedMirror(t, r.pool, waiter, "in_progress")
			r.implementer = putWorkerClaim(t, r.pool, waiter, waiter, claim.RoleImplementer, 1, supervise.StateIdle, "")
			r.session = pnSession(t, r.pool, r.implementer)
			seedWaiting(t, r.pool, filler, "B")
			seedMirror(t, r.pool, filler, "todo")
			tick(t, r.pool, r.admission, "before-the-wait")
			assertRowHolders(t, r.pool, waiter)
			declare(t, r, wait)

			tc.ends(t, r)

			assertRowHolders(t, r.pool, filler, waiter)
			if back := issue(t, r.pool, waiter); back.ReleasedForWaitAt != nil {
				t.Fatalf("%s holds a slot and still carries the release mark %v", waiter, back.ReleasedForWaitAt)
			}
		})
	}
}

func TestAnIssueGivesItsSlotBackForDeclaredWaitsOnlyWhileNoTaskHasWork(t *testing.T) {
	t.Parallel()
	const key = "LEGION-52"
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedStarted(t, pool, key, phase.Implementing, nil)
	seedMirror(t, pool, key, "in_progress")
	tokens := []claim.Token{agentToken(t, key, "impl-a"), agentToken(t, key, "impl-b")}
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: agentToken(t, key, claim.Agent(claim.RoleArchitect)), GivenAt: fixedNow}
		place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, task := range []string{"a", "b"} {
			tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: task, PlanVersion: 1, BlockText: "Do " + task + ".",
				State: record.TaskRunning, Place: place})
			steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: task, Position: 1, Role: "implementer",
				Type: "implementation", Agent: claim.Agent("impl-" + task)})
		}
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Join a and b.",
			Needs: []string{"a", "b"}, State: record.TaskWaiting})
		steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: 1, Role: "implementer",
			Type: "implementation", Agent: claim.Agent("impl-c")})
		if err := replaceSeededPlan(ctx, tx, records, key, version, tasks, steps, phase.Implementing); err != nil {
			return err
		}
		for i, task := range tasks[:len(tokens)] {
			startStepRun(t, tx, records, key, 1, task.Task, place, tokens[i], record.RunEntry{Entry: 1}, fixedNow)
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of %s and its runs: %v", key, err)
	}
	sessions := make([]string, len(tokens))
	for i, token := range tokens {
		seedStoredClaim(t, pool, key, key, token, claim.RoleImplementer, "idle", "")
		sessions[i] = pnSession(t, pool, token)
		markGivenEntry(t, pool, token, 1)
	}
	tick(t, pool, admission, "before-the-waits")
	assertRowHolders(t, pool, key)

	declare := func(worker int, id string) {
		var run record.Run
		inTx(t, pool, func(tx pgx.Tx) {
			var found bool
			var err error
			run, found, err = record.NewStore().RunOfClaim(context.Background(), tx, key, 1, tokens[worker])
			if err != nil || !found || run.Mark != record.RunOpen {
				t.Fatalf("the run %s works = %+v (found %t, %v), want its open implementing run", tokens[worker], run, found, err)
			}
		})
		pwApplied(t, pool, admission, "api", "wait-declared:"+id, intake.WaitDeclared{Run: run.Ref, Claim: tokens[worker],
			Session: sessions[worker], ID: id, WaitingOn: ciWait, At: fixedNow, WakeAt: fixedNow.Add(time.Hour), TakenEntry: run.Entry.Entry})
	}

	declare(0, "wait-a")
	assertRowHolders(t, pool, key)
	if held := issue(t, pool, key); held.ReleasedForWaitAt != nil {
		t.Fatalf("%s gave its slot back at %s for task a's wait while task b has work", key, held.ReleasedForWaitAt)
	}

	declare(1, "wait-b")
	assertRowHolders(t, pool)
	if released := issue(t, pool, key); released.ReleasedForWaitAt == nil {
		t.Fatalf("%s holds no row and carries no release mark while both its tasks wait", key)
	}
	for _, filler := range []string{"LEGION-53", "LEGION-54"} {
		seedStarted(t, pool, filler, phase.Implementing, nil)
		seedMirror(t, pool, filler, "in_progress")
	}
	tick(t, pool, admission, "other-issues-fill-the-cap")
	assertRowHolders(t, pool, "LEGION-53", "LEGION-54")

	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		run, found, err := records.RunOfClaim(ctx, tx, key, 1, tokens[1])
		if err != nil || !found {
			t.Fatalf("read task b's waiting run: found %t, %v", found, err)
		}
		if _, ended, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil || !ended {
			t.Fatalf("end task b's waiting run: ended %t, %v", ended, err)
		}
		place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		startStepRun(t, tx, records, key, 1, "b", place, tokens[1],
			record.RunEntry{Entry: 2, Task: "Resume task b.", Given: "Resume task b."}, fixedNow)
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleImplementer,
			Claim: tokens[1], StepTask: "b", StepPlace: 1, Entry: 2, EntryTask: "Resume task b."}); err != nil {
			t.Fatalf("record task b's next entry: %v", err)
		}
	})
	tick(t, pool, admission, "task-b-owes-its-next-entry")
	assertRowHolders(t, pool, "LEGION-53", "LEGION-54", key)
	want := []agentStart{{claim: tokens[1], planTask: "b", entry: 2}}
	if got := agentStartsOf(t, pool, key, claim.RoleImplementer); !slices.Equal(got, want) {
		t.Fatalf("the owed starts of %s = %+v, want %+v while task a still waits", key, got, want)
	}
	if got := startsOf(t, pool, key); len(got) != 1 || !got[0].claimable {
		t.Fatalf("the starts of %s = %+v, want task b's next entry claimable while task a still waits", key, got)
	}

	pwApplied(t, pool, admission, "api", "wait-news:a", intake.WaitNews{Issue: key, Claim: tokens[0], Session: sessions[0], ID: "wait-a"})
	assertRowHolders(t, pool, "LEGION-53", "LEGION-54", key)
}

func TestALinkWaitReturnNeedsASpareSlotBesideATasksDeclaredWait(t *testing.T) {
	t.Parallel()
	for _, endDeclaration := range []bool{false, true} {
		name := "the task's declaration still stands"
		if endDeclaration {
			name = "the task's declaration ends after the link releases the slot"
		}
		t.Run(name, func(t *testing.T) {
			const (
				key     = "LEGION-55"
				filler  = "LEGION-56"
				blocker = "LEGION-95"
			)
			pool := migratedPool(t)
			admission := quiet(t, 1)
			step := steppingClock(admission)
			seedStarted(t, pool, key, phase.Implementing, nil)
			seedMirror(t, pool, key, "in_progress")
			tokens := []claim.Token{agentToken(t, key, "impl-a"), agentToken(t, key, "impl-b")}
			if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
					Source: record.PlanSourceOwner, GivenBy: agentToken(t, key, claim.Agent(claim.RoleArchitect)), GivenAt: fixedNow}
				place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
				var tasks []record.PlanTask
				var steps []record.PlanStep
				for _, task := range []string{"a", "b"} {
					tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: task, PlanVersion: 1, BlockText: "Do " + task + ".",
						State: record.TaskRunning, Place: place})
					steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: task, Position: 1, Role: "implementer",
						Type: "implementation", Agent: claim.Agent("impl-" + task)})
				}
				tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Join a and b.",
					Needs: []string{"a", "b"}, State: record.TaskWaiting})
				steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: 1, Role: "implementer",
					Type: "implementation", Agent: claim.Agent("impl-c")})
				if err := replaceSeededPlan(ctx, tx, records, key, version, tasks, steps, phase.Implementing); err != nil {
					return err
				}
				for i, task := range tasks[:len(tokens)] {
					startStepRun(t, tx, records, key, 1, task.Task, place, tokens[i], record.RunEntry{Entry: 1}, fixedNow)
				}
				return nil
			}); err != nil {
				t.Fatalf("seed the plan of %s and its runs: %v", key, err)
			}
			for _, token := range tokens {
				seedStoredClaim(t, pool, key, key, token, claim.RoleImplementer, "idle", "")
				markGivenEntry(t, pool, token, 1)
			}
			session := pnSession(t, pool, tokens[0])
			tick(t, pool, admission, "before-the-task-wait")
			var run record.Run
			inTx(t, pool, func(tx pgx.Tx) {
				var found bool
				var err error
				run, found, err = record.NewStore().RunOfClaim(context.Background(), tx, key, 1, tokens[0])
				if err != nil || !found || run.Mark != record.RunOpen {
					t.Fatalf("read task a's open run: found %t, run %+v, %v", found, run, err)
				}
			})
			pwApplied(t, pool, admission, "api", "wait-declared:a", intake.WaitDeclared{Run: run.Ref, Claim: tokens[0],
				Session: session, ID: "wait-a", WaitingOn: ciWait, At: fixedNow, WakeAt: fixedNow.Add(time.Hour), TakenEntry: run.Entry.Entry})
			assertRowHolders(t, pool, key)
			if held := issue(t, pool, key); held.ReleasedForWaitAt != nil {
				t.Fatalf("%s released its slot while task b still works", key)
			}

			seedMirror(t, pool, blocker, "in_progress")
			seedWaiting(t, pool, filler, "B")
			seedMirror(t, pool, filler, "todo")
			releasedAt := fixedNow.Add(time.Minute)
			step(releasedAt)
			dispatchEvent(t, pool, admission, "link-wait-begins", key, "in_progress", blocker)
			assertRowHolders(t, pool, filler)
			if released := issue(t, pool, key); released.ReleasedForWaitAt == nil || !released.ReleasedForWaitAt.Equal(releasedAt) {
				t.Fatalf("%s released its slot at %v, want its link's release at %s", key, released.ReleasedForWaitAt, releasedAt)
			}
			if endDeclaration {
				step(releasedAt.Add(time.Minute))
				pwApplied(t, pool, admission, "api", "wait-news:a", intake.WaitNews{Issue: key, Claim: tokens[0], Session: session, ID: "wait-a"})
			}

			step(releasedAt.Add(2 * time.Minute))
			dispatchEvent(t, pool, admission, "blocker-done", blocker, "done")
			assertRowHolders(t, pool, filler)
			if held := issue(t, pool, key); held.ReleasedForWaitAt == nil || !held.ReleasedForWaitAt.Equal(releasedAt) {
				t.Fatalf("%s lost its link-wait release mark at the full cap", key)
			}

			dispatchEvent(t, pool, admission, "filler-done", filler, "done")
			assertRowHolders(t, pool, key)
			if back := issue(t, pool, key); back.ReleasedForWaitAt != nil || back.Phase != phase.Implementing {
				t.Fatalf("%s after a slot became free = phase %s, release mark %v; want implementing with the mark gone", key, back.Phase, back.ReleasedForWaitAt)
			}
		})
	}
}

func TestADeclaredWaitReleaseWithoutItsCauseNeedsASpareSlot(t *testing.T) {
	t.Parallel()
	const (
		waiter = "LEGION-57"
		filler = "LEGION-58"
	)
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedStarted(t, pool, waiter, phase.Implementing, nil)
	seedMirror(t, pool, waiter, "in_progress")
	implementer := putWorkerClaim(t, pool, waiter, waiter, claim.RoleImplementer, 1, supervise.StateIdle, "")
	session := pnSession(t, pool, implementer)
	seedWaiting(t, pool, filler, "B")
	seedMirror(t, pool, filler, "todo")
	tick(t, pool, admission, "before-the-wait")
	var run record.Run
	inTx(t, pool, func(tx pgx.Tx) {
		var found bool
		var err error
		run, found, err = record.NewStore().RunOfClaim(context.Background(), tx, waiter, 1, implementer)
		if err != nil || !found || run.Mark != record.RunOpen {
			t.Fatalf("read the implementer's open run: found %t, run %+v, %v", found, run, err)
		}
	})
	pwApplied(t, pool, admission, "api", "wait-declared:legacy", intake.WaitDeclared{Run: run.Ref, Claim: implementer, Session: session,
		ID: "legacy-wait", WaitingOn: ciWait, At: fixedNow, WakeAt: fixedNow.Add(time.Hour), TakenEntry: run.Entry.Entry})
	assertRowHolders(t, pool, filler)
	if _, err := pool.Exec(context.Background(), `update step_starts set declared_wait = declared_wait - 'slotReleasedAt' where issue = $1`, waiter); err != nil {
		t.Fatalf("remove the release cause absent before the upgrade: %v", err)
	}

	pwApplied(t, pool, admission, "api", "wait-news:legacy", intake.WaitNews{Issue: waiter, Claim: implementer, Session: session, ID: "legacy-wait"})
	assertRowHolders(t, pool, filler)
	if held := issue(t, pool, waiter); held.ReleasedForWaitAt == nil {
		t.Fatalf("%s lost its release mark without a free slot or a known release cause", waiter)
	}

	dispatchEvent(t, pool, admission, "legacy-filler-done", filler, "done")
	assertRowHolders(t, pool, waiter)
	if back := issue(t, pool, waiter); back.ReleasedForWaitAt != nil {
		t.Fatalf("%s kept its release mark after a slot became free", waiter)
	}
}
