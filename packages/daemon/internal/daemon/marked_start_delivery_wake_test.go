package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A delivery cannot resume the merger ahead of its queued marked start. An unconditional
// workflow wake stays retryable while that start is queued or its marked launch is still owed.
// An obsolete marked start can finish without acting, leaving the wake free to resume without a
// phase fence. These cases run workflow starts and a queued hook delivery, then inspect the
// runtime launches.
func TestADeliveryWakeWaitsForTheMarkedMergerStart(t *testing.T) {
	t.Parallel()

	newRig := func(t *testing.T) (*priorityWakeRig, []claim.Token) {
		r := newSignOffWakeRig(t)
		r.sup.deps.PhaseHolds = (&workflowRuntime{pool: r.pool, records: r.records}).phaseHolds
		r.runner.notices = &outboxPublisher{}
		return r, r.displacedRelaunches(4)
	}
	markedStart := func(r *priorityWakeRig, key string) record.OutboxRow {
		r.t.Helper()
		row := r.superviseRowOf(key, "the marked merger start", `payload->>'role' = 'merger' and payload->>'afterSignOff' = 'true'`)
		// The row's mark and the launch's ready must use the same clock.
		row.CreatedAt = r.clock.Now()
		stampCreated(r.t, r.pool, row.ID, row.CreatedAt)
		return row
	}
	signedOff := func(r *priorityWakeRig) (string, claim.Token, record.OutboxRow, *supervise.Machine) {
		r.t.Helper()
		key := r.signedOffIntoMerging()
		holdSlot(r.t, r.pool, key)
		token := mustClaimToken(r.t, key, claim.RoleMerger)
		return key, token, markedStart(r, key), releasedMergerOf(r.t, r.sup, r.st, key)
	}
	queueDelivery := func(r *priorityWakeRig, key string, token claim.Token) record.OutboxRow {
		r.t.Helper()
		enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, key, record.HookPrompt{Hook: "merge-check", Role: claim.RoleMerger,
			Claim: token, From: phase.Merging, To: phase.Retro, Count: 1, Counts: map[string]int{}, Prompt: "Read the merge finding."}, r.clock.Now()))
		var row record.OutboxRow
		if err := r.pool.QueryRow(r.t.Context(), `select id, kind, issue, payload, created_at, next_at from outbox
			where issue = $1 and kind = 'hook_prompt' order by id desc limit 1`, key).
			Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload, &row.CreatedAt, &row.NextAt); err != nil {
			r.t.Fatal(err)
		}
		return row
	}
	runDelivery := func(r *priorityWakeRig, row record.OutboxRow, held bool) {
		r.t.Helper()
		err := r.runner.execute(r.t.Context(), row)
		if !errors.Is(err, wait.ErrWaiting) {
			r.t.Fatalf("row %d returned %v, want it to wait for the released merger's launch", row.ID, err)
		}
		if held {
			// The wait is one for any change of the merger's claim (launchWait) that keeps its
			// moment, for the marked start that finishes without acting and changes no claim.
			merger := mustClaimToken(r.t, row.Issue, claim.RoleMerger)
			at, until := wait.UntilAt(err)
			var waiting eventWaiting
			if !until || !at.Equal(r.clock.Now().Add(deliveryWakeInRelease)) || !errors.As(err, &waiting) ||
				waiting.key != record.WaitForClaim(merger) {
				r.t.Fatalf("row %d returned %v, want a wait for any change of %s at its moment, for the marked start or launch", row.ID, err, merger)
			}
		}
	}
	finishStart := func(r *priorityWakeRig, row record.OutboxRow) {
		r.t.Helper()
		if err := r.runner.execute(r.t.Context(), row); err != nil {
			r.t.Fatalf("execute start row %d: %v", row.ID, err)
		}
		if _, err := r.pool.Exec(r.t.Context(), `delete from outbox where id = $1`, row.ID); err != nil {
			r.t.Fatal(err)
		}
	}
	queueWake := func(r *priorityWakeRig, key string) record.OutboxRow {
		r.t.Helper()
		if err := r.st.ArmPodBackstop(r.t.Context(), store.PodWakeBackstop{Project: "legion", Issue: key, Role: claim.RoleMerger,
			ArmedAt: r.clock.Now().Add(-time.Hour), DueAt: r.clock.Now()}); err != nil {
			r.t.Fatal(err)
		}
		var id int64
		if err := r.pool.QueryRow(r.t.Context(), `select id from pod_wake_backstops where issue = $1 and role = 'merger' and not fired`, key).Scan(&id); err != nil {
			r.t.Fatal(err)
		}
		applyFact(r.t, r.pool, "backstop", "wake-"+key, intake.PodBackstopDue{ID: id, Issue: key, Role: claim.RoleMerger}, r.engine())
		return r.superviseRowOf(key, "the workflow's backstop wake start", `payload->>'role' = 'merger' and payload->>'wakeKind' = 'backstop'`)
	}
	leaveEntry := func(r *priorityWakeRig, key string, start record.OutboxRow, enterAgain bool) {
		r.t.Helper()
		// A live lane lease keeps EnqueueStart from replacing the old marked row during
		// the move. Release it afterward so the old row can finish without acting.
		if tag, err := r.pool.Exec(r.t.Context(), `update outbox set lease_token = 'a-lane-that-holds-the-row',
			lease_until = $2 where id = $1`, start.ID, r.clock.Now().Add(outboxLease)); err != nil || tag.RowsAffected() != 1 {
			r.t.Fatalf("lease the marked start row %d: %d rows, %v", start.ID, tag.RowsAffected(), err)
		}
		engine := r.engine()
		applyFact(r.t, r.pool, "api", "back-"+key, intake.BackwardMove{Issue: key, Requester: claim.RoleMerger, To: phase.Retro,
			Reason: "the retro missed a finding"}, engine)
		r.wantPhase(key, phase.Retro, "the merger's move back")
		if enterAgain {
			applyFact(r.t, r.pool, "api", "retro-again-"+key, intake.HandoffComplete{Generation: 1, Issue: key,
				Role: claim.RoleImplementer, Claim: mustClaimToken(r.t, key, claim.RoleImplementer), Summary: "retro done again", Commit: "sha-" + key}, engine)
			r.wantPhase(key, phase.Merging, "the unsigned re-entry into merging")
		}
		if row := r.superviseRowOf(key, "the obsolete marked merger start", `payload->>'role' = 'merger' and payload->>'afterSignOff' = 'true'`); row.ID != start.ID {
			r.t.Fatalf("the move replaced marked start %d with %d", start.ID, row.ID)
		}
		if tag, err := r.pool.Exec(r.t.Context(), `update outbox set lease_token = '', lease_until = null where id = $1`,
			start.ID); err != nil || tag.RowsAffected() != 1 {
			r.t.Fatalf("release the marked start row %d: %d rows, %v", start.ID, tag.RowsAffected(), err)
		}
	}
	wantLaunch := func(r *priorityWakeRig, backlog []claim.Token, merger claim.Token, priority bool) {
		r.t.Helper()
		launches := r.run(len(backlog) + 1)
		want, queue, reason := slices.Concat(backlog, []claim.Token{merger}), "other", ""
		if priority {
			want, queue, reason = slices.Concat([]claim.Token{merger}, backlog), "message", signOffReason
			if !launches[0].at.Equal(wakeOrigin.Add(testWakeInterval)) {
				r.t.Errorf("the merger launched at %s, want the earliest held turn %s", launches[0].at, wakeOrigin.Add(testWakeInterval))
			}
		}
		r.wantWakeReason(merger, queue, reason)
		for _, token := range backlog {
			r.wantWakeReason(token, "other", "")
		}
		wantWakeOrder(r.t, launches, want)
	}

	for _, open := range []bool{false, true} {
		name := "delivery before marked start"
		if open {
			name += " with an open resume"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, backlog := newRig(t)
			key, token, start, m := signedOff(r)
			var resume int64
			if open {
				if took, err := r.st.TakePodWake(t.Context(), "legion", key, token, claim.RoleMerger, pods.WakeDelivery, r.clock.Now(), 0); err != nil || !took {
					t.Fatalf("open the earlier wake: taken %t, %v", took, err)
				}
				var err error
				var found bool
				resume, _, found, err = r.st.OpenPodResume(t.Context(), "legion", key, token)
				if err != nil || !found {
					t.Fatalf("read the earlier wake's resume: found %t, %v", found, err)
				}
			}
			delivery := queueDelivery(r, key, token)
			runDelivery(r, delivery, true)
			if !m.Claim().Released() || len(r.rt.launches()) != 0 {
				t.Fatal("the delivery resumed the merger before the marked start")
			}
			if id, _, found, err := r.st.OpenPodResume(t.Context(), "legion", key, token); err != nil || found != open || id != resume {
				t.Fatalf("delivery changed the resume: id %d, found %t, error %v; want id %d, found %t", id, found, err, resume, open)
			}
			finishStart(r, start)
			r.wantWaitingInThePacing(token)
			if err := r.runner.execute(t.Context(), delivery); !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the delivery returned %v, want it to wait for the paced launch", err)
			}
			wantLaunch(r, backlog, token, true)
		})
	}

	for _, wakeFirst := range []bool{false, true} {
		name := "workflow wake runs before the marked start"
		if wakeFirst {
			name = "older workflow wake releases the real lane for the marked start"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, backlog := newRig(t)
			var key string
			var token claim.Token
			var start, wake record.OutboxRow
			var m *supervise.Machine
			if wakeFirst {
				key = r.rootIn(phase.Accepting)
				holdSlot(t, r.pool, key)
				token = mustClaimToken(t, key, claim.RoleMerger)
				m = releasedMergerOf(t, r.sup, r.st, key)
				wake = queueWake(r, key)
				owner := mustClaimToken(t, key, claim.RoleArchitect)
				seedAcceptanceRun(t, r.pool, key, "default", 1, owner, record.RunOpen, r.clock.Now())
				engine := r.engine()
				r.signOff(key, engine)
				r.completeRetro(key, "sha-"+key, engine)
				r.wantPhase(key, phase.Merging, "the sign-off and retro")
				start = markedStart(r, key)
				if wake.ID >= start.ID {
					t.Fatalf("wake row %d must precede marked start %d", wake.ID, start.ID)
				}
			} else {
				key, token, start, m = signedOff(r)
				wake = queueWake(r, key)
			}
			runDelivery(r, wake, true)
			if !m.Claim().Released() || m.Claim().LastStartRow != 0 {
				t.Fatal("the waiting wake mutated the released merger")
			}
			// Use the lane's real due-list, lease, retry and finish for both rows. In particular,
			// the older wake must release its lease and leave the later marked row claimable.
			runListed := func(row record.OutboxRow) {
				t.Helper()
				due, err := r.runner.listDue(t.Context(), key, []record.OutboxKind{record.OutboxKindSupervise}, r.clock.Now())
				if err != nil {
					t.Fatal(err)
				}
				if !slices.ContainsFunc(due, func(listed record.OutboxRow) bool { return listed.ID == row.ID }) {
					t.Fatalf("row %d is not claimable through the real lane: %+v", row.ID, due)
				}
				if err := r.runner.runRow(t.Context(), row); err != nil {
					t.Fatal(err)
				}
			}
			runListed(wake)
			if state := rowStateOf(t, r.pool, wake.ID); state.leaseToken != "" || state.leaseUntil != nil ||
				state.attempts != 1 || !state.nextAt.Equal(r.clock.Now().Add(deliveryWakeInRelease)) {
				t.Fatalf("the deferred wake did not release its lease and record its retry: %+v", state)
			}
			runListed(start)
			if got := r.queuedStarts(key, claim.RoleMerger); len(got) != 1 || got[0].ID != wake.ID {
				t.Fatalf("the lane left starts %+v, want only its retryable wake %d", got, wake.ID)
			}
			runDelivery(r, wake, true)
			if held := m.Claim(); !held.SignOffMarked() || held.LastStartRow != start.ID {
				t.Fatalf("retrying the wake superseded the paced marked launch: %+v", held)
			}
			wantLaunch(r, backlog, token, true)
			r.sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
			readyUpAs(t.Context(), t, m, token, m.Claim().Session)
			if held := m.Claim(); !supervise.SaidReady(held.State) || !held.LastReady.Equal(r.clock.Now()) || !held.LastReady.After(start.CreatedAt) {
				t.Fatalf("the marked launch did not reach ready after its start: %+v", held)
			}
			if m.Claim().SignOffMarked() {
				t.Fatal("the sign-off mark still stands after ready")
			}
			// The ordinary wake's task follows the marked start's task, not its ready alone.
			awaitSent(t, m)
			takeHeldTask(t.Context(), t, m, token)
			endTurn(t.Context(), t, m, token)
			m.Wait()
			if held := m.Claim(); held.State != supervise.StateIdle || held.Pending != nil {
				t.Fatalf("the marked start's turn did not finish: %+v", held)
			}
			resumes := len(r.rt.fake().CallsOf("Resume"))
			runListed(wake)
			if got := r.queuedStarts(key, claim.RoleMerger); len(got) != 0 {
				t.Fatalf("the ready merger left wake starts queued: %+v", got)
			}
			if len(r.rt.fake().CallsOf("Resume")) != resumes || len(r.rt.launches()) != len(backlog)+1 {
				t.Fatal("the wake resumed the merger a second time after the marked launch")
			}
		})
	}

	for _, boot := range []struct {
		name            string
		released, fails bool
	}{
		{name: "workflow wake waits for a restored uncertain marked launch"},
		{name: "workflow wake waits for a restored marked launch released to queued", released: true},
		{name: "a failed boot relaunch of a restored marked launch leaves the wake to bring the merger back",
			released: true, fails: true},
	} {
		released := boot.released
		t.Run(boot.name, func(t *testing.T) {
			t.Parallel()
			r := newSignOffWakeRig(t)
			r.sup.deps.PhaseHolds = (&workflowRuntime{pool: r.pool, records: r.records}).phaseHolds
			r.runner.notices = &outboxPublisher{}
			older := r.start(pods.WakeChecks)
			key, token, start, m := signedOff(r)
			wake := queueWake(r, key)
			finishStart(r, start)
			r.wantWaitingInThePacing(token)
			if held := m.Claim(); !held.SignOffMarked() || held.LastStartRow != start.ID || held.Locator != nil {
				t.Fatalf("the marked start left no processless marked launch to restore: %+v", held)
			}
			if got := r.queuedStarts(key, claim.RoleMerger); len(got) != 1 || got[0].ID != wake.ID || wake.ID <= start.ID {
				t.Fatalf("the marked start left rows %+v, want only its newer wake %d after start %d", got, wake.ID, start.ID)
			}

			// Stop and read the stored claims as bootOwing does, but let the wake run between
			// restoration and the boot's release or placement of the merger's unfinished launch.
			r.sup.stop()
			if err := r.st.PutDelivery(t.Context(), older.Token, supervise.Delivery{
				ID: "owed-0", Task: "Owed work", QueuedAt: wakeOrigin.Add(-time.Hour),
			}); err != nil {
				t.Fatal(err)
			}
			r.st = outboxTreeStore(t, r.pool)
			claims, err := r.st.EveryClaimOfProject(t.Context(), "legion")
			if err != nil {
				t.Fatal(err)
			}
			r.open()
			var admits *admitFailsOnce
			if boot.fails {
				// A machine reads its deps where it is built, so the store goes in before restore.
				admits = &admitFailsOnce{Store: r.sup.deps.Store, token: token}
				r.sup.deps.Store = admits
			}
			r.rt.fake().InPod = true
			r.sup.deps.PhaseHolds = (&workflowRuntime{pool: r.pool, records: r.records}).phaseHolds
			r.runner.notices = &outboxPublisher{}
			unfinished, err := r.sup.restore(t.Context(), claims)
			if err != nil {
				t.Fatal(err)
			}
			var found bool
			m, found = r.sup.Machine(token)
			if !found || !slices.Contains(unfinished, token) {
				t.Fatalf("the boot did not restore the merger among its unfinished launches: %v", unfinished)
			}
			if held := m.Claim(); held.State != supervise.StateLaunchUncertain || held.Locator != nil ||
				!held.SignOffMarked() || held.LastStartRow != start.ID {
				t.Fatalf("the boot did not restore the processless marked launch as uncertain: %+v", held)
			}
			s := supervision{supervisor: r.sup, log: quietLogger()}
			wantState := supervise.StateLaunchUncertain
			if released {
				if outcome := s.releaseUnfinishedClaim(t.Context(), token, m); outcome != releaseQueued {
					t.Fatalf("the boot's release returned %v, want the uncertain launch queued", outcome)
				}
				wantState = supervise.StateQueued
			}
			if held := m.Claim(); held.State != wantState || held.Locator != nil {
				t.Fatalf("the wake will meet %+v, want %s with no locator", held, wantState)
			}

			err = r.runner.execute(t.Context(), wake)
			at, until := wait.UntilAt(err)
			var waiting eventWaiting
			if !errors.Is(err, wait.ErrWaiting) || !errors.As(err, &waiting) || waiting.key != record.WaitForClaim(token) || !until ||
				!at.Equal(r.clock.Now().Add(deliveryWakeInRelease)) ||
				!strings.Contains(err.Error(), "waits for the marked merger start to finish its launch") {
				t.Fatalf("the wake of the %s launch returned %v, want a wait for any change of %s at its moment, for the marked launch", wantState, err, token)
			}
			if held := m.Claim(); held.State != wantState || held.Locator != nil ||
				held.LastStartRow != start.ID || !held.SignOffMarked() {
				t.Fatalf("the waiting wake superseded the restored marked launch: %+v", held)
			}
			if len(r.rt.launches()) != 0 || len(r.rt.fake().CallsOf("Resume")) != 0 {
				t.Fatal("the waiting wake launched or resumed the restored merger")
			}

			if released {
				// The pass would settle the merger's already released launch. Replay the other
				// claim first, then place and post the merger as the pass does after release.
				others := slices.DeleteFunc(unfinished, func(c claim.Token) bool { return c == token })
				if refused := s.launchUnfinished(t.Context(), waitingLaunches(others), recordedDeaths(claims)...); len(refused) != 0 {
					t.Fatalf("boot relaunches refused: %v", refused)
				}
				launch := &bootRelaunch{token: token, m: m, release: releaseQueued}
				s.placeRelaunches([]*bootRelaunch{launch})
				err = m.Handle(t.Context(), supervise.RequestSpawn{Claim: token, Place: launch.place, Unfinished: true})
				if boot.fails && err == nil {
					t.Fatal("the boot's relaunch of the marked merger succeeded, want its admission to fail")
				} else if !boot.fails && err != nil {
					t.Fatalf("relaunch the boot's marked merger: %v", err)
				}
			} else if refused := s.launchUnfinished(t.Context(), waitingLaunches(unfinished), recordedDeaths(claims)...); len(refused) != 0 {
				t.Fatalf("boot relaunches refused: %v", refused)
			}
			if boot.fails {
				// The admission failed with an error the rule owes, which leaves the claim queued
				// with its mark, and nothing relaunches it before the next boot. So the wake runs:
				// it ends the mark and brings the merger back in the queue every other start takes.
				// Its own task waits behind the marked start's task the claim still holds, so its row
				// stays to run again.
				if !admits.failed.Load() {
					t.Fatal("the store failed no admission of the merger")
				}
				if held := m.Claim(); held.State != supervise.StateQueued || held.Locator != nil ||
					held.LastStartRow != start.ID || !held.SignOffMarked() {
					t.Fatalf("the failed relaunch left %+v, want the merger queued with no process and its mark standing", held)
				}
				if len(r.rt.launches()) != 0 || len(r.rt.fake().CallsOf("Resume")) != 0 {
					t.Fatal("the failed relaunch launched or resumed the merger")
				}
				if err := r.runner.execute(t.Context(), wake); !errors.Is(err, supervise.ErrDeliveryPending) {
					t.Fatalf("the wake after the failed relaunch returned %v, want it to bring the merger back, its task waiting behind the marked start's (%v)",
						err, supervise.ErrDeliveryPending)
				}
				if held := m.Claim(); held.LastStartRow != wake.ID || held.SignOffMarked() {
					t.Fatalf("the wake left %+v, want its row the merger's last start and the mark ended", held)
				}
				r.wantWaitingInThePacing(token)
				launches := r.run(2)
				r.wantWakeReason(token, "other", "")
				r.wantWakeReason(older.Token, "other", "")
				wantWakeOrder(t, launches, []claim.Token{older.Token, token})
			} else {
				r.wantWaitingInThePacing(token)
				launches := r.run(2)
				r.wantWakeReason(token, "message", signOffReason)
				r.wantWakeReason(older.Token, "other", "")
				wantWakeOrder(t, launches, []claim.Token{token, older.Token})
			}
			r.sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
			readyUpAs(t.Context(), t, m, token, m.Claim().Session)
			if held := m.Claim(); !supervise.SaidReady(held.State) || !held.LastReady.Equal(r.clock.Now()) ||
				!held.LastReady.After(start.CreatedAt) || held.SignOffMarked() {
				t.Fatalf("the restored marked launch did not reach ready and end its mark: %+v", held)
			}
			awaitSent(t, m)
			takeHeldTask(t.Context(), t, m, token)
			endTurn(t.Context(), t, m, token)
			m.Wait()
			if held := m.Claim(); held.State != supervise.StateIdle || held.Pending != nil {
				t.Fatalf("the restored marked start's turn did not finish: %+v", held)
			}
			resumes := len(r.rt.fake().CallsOf("Resume"))
			finishStart(r, wake)
			if got := r.queuedStarts(key, claim.RoleMerger); len(got) != 0 {
				t.Fatalf("the ready merger left wake starts queued: %+v", got)
			}
			if len(r.rt.fake().CallsOf("Resume")) != resumes || len(r.rt.launches()) != 2 {
				t.Fatal("the wake resumed the merger a second time after the restored marked launch")
			}
		})
	}

	for _, enterAgain := range []bool{false, true} {
		entry := "after leaving merging"
		if enterAgain {
			entry = "after unsigned re-entry into merging"
		}
		t.Run("delivery "+entry, func(t *testing.T) {
			t.Parallel()
			r, backlog := newRig(t)
			key, token, start, m := signedOff(r)
			delivery := queueDelivery(r, key, token)
			leaveEntry(r, key, start, enterAgain)
			finishStart(r, start)
			if !m.Claim().Released() || m.Claim().SignOffMarked() || len(r.rt.launches()) != 0 {
				t.Fatal("the obsolete marked start did not finish without acting")
			}
			runDelivery(r, delivery, false)
			wantLaunch(r, backlog, token, false)
		})
		for _, removeFirst := range []bool{false, true} {
			order := " while the obsolete marked start is queued"
			if removeFirst {
				order = " after the obsolete marked start finishes"
			}
			t.Run("workflow wake "+entry+order, func(t *testing.T) {
				t.Parallel()
				r, backlog := newRig(t)
				key, token, start, m := signedOff(r)
				leaveEntry(r, key, start, enterAgain)
				if removeFirst {
					finishStart(r, start)
				}
				wake := queueWake(r, key)
				if !removeFirst {
					runDelivery(r, wake, true)
					if !m.Claim().Released() || m.Claim().LastStartRow != 0 || len(r.rt.launches()) != 0 {
						t.Fatal("the waiting wake mutated the released merger before the obsolete marked start finished")
					}
					finishStart(r, start)
				}
				if !m.Claim().Released() || m.Claim().SignOffMarked() || m.Claim().LastStartRow != 0 || len(r.rt.launches()) != 0 {
					t.Fatal("the obsolete marked start did not finish without acting")
				}
				finishStart(r, wake)
				if m.Claim().SignOffMarked() {
					t.Fatal("the wake retained an obsolete sign-off mark")
				}
				wantLaunch(r, backlog, token, false)
			})
		}
	}

	t.Run("queued unmarked phase start does not hold delivery", func(t *testing.T) {
		t.Parallel()
		r, backlog := newRig(t)
		key := r.rootIn(phase.Merging)
		holdSlot(t, r.pool, key)
		token := mustClaimToken(t, key, claim.RoleMerger)
		releasedMergerOf(t, r.sup, r.st, key)
		if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return workflow.StartOrOwe(ctx, tx, r.records, key, record.SuperviseRequest{Op: "start", Tree: key,
				Role: claim.RoleMerger, Phase: phase.Merging, Generation: 1, Task: "Merge the unsigned entry."}, r.clock.Now())
		}); err != nil {
			t.Fatal(err)
		}
		runDelivery(r, queueDelivery(r, key, token), false)
		wantLaunch(r, backlog, token, false)
	})

	t.Run("open resume and queued unmarked wake still heal the claim", func(t *testing.T) {
		t.Parallel()
		r, backlog := newRig(t)
		key := r.rootIn(phase.Merging)
		holdSlot(t, r.pool, key)
		token := mustClaimToken(t, key, claim.RoleMerger)
		releasedMergerOf(t, r.sup, r.st, key)
		queueWake(r, key)
		resume, _, found, err := r.st.OpenPodResume(t.Context(), "legion", key, token)
		if err != nil || !found {
			t.Fatalf("the workflow wake left no open resume: %t, %v", found, err)
		}
		runDelivery(r, queueDelivery(r, key, token), false)
		if id, _, found, err := r.st.OpenPodResume(t.Context(), "legion", key, token); err != nil || !found || id != resume {
			t.Fatalf("the heal replaced the workflow's resume %d with %d: %t, %v", resume, id, found, err)
		}
		wantLaunch(r, backlog, token, false)
	})

	t.Run("delivery waits for the pause's queued marked start", func(t *testing.T) {
		t.Parallel()
		r := newSignOffWakeRig(t)
		pauses := r.pausable()
		r.sup.deps.PhaseHolds = (&workflowRuntime{pool: r.pool, records: r.records}).phaseHolds
		r.runner.notices = &outboxPublisher{}
		backlog := r.displacedRelaunches(4)
		key := r.signedOffIntoMerging()
		token := r.runQueuedStart(key, claim.RoleMerger, phase.Merging)
		start := r.pauseStopsTheWaitingMerger(pauses, key, token)
		if _, _, err := pauses.service.Resume(t.Context(), pauseOperator); err != nil {
			t.Fatal(err)
		}
		r.drainEveryMachine("the pause's resume")
		runDelivery(r, queueDelivery(r, key, token), true)
		finishStart(r, start)
		wantLaunch(r, backlog, token, true)
	})

	t.Run("a marked start of another claim does not hold delivery", func(t *testing.T) {
		t.Parallel()
		r, backlog := newRig(t)
		key, _, _, own := signedOff(r)
		token, err := claim.AgentToken("legion", key, claim.NumberedAgentName(claim.RoleMerger, 2))
		if err != nil {
			t.Fatal(err)
		}
		second := own.Claim()
		second.Token = token
		if _, _, err := r.sup.Create(t.Context(), second, ""); err != nil {
			t.Fatal(err)
		}
		runDelivery(r, queueDelivery(r, key, token), false)
		wantLaunch(r, backlog, token, false)
	})

	t.Run("a marked start of an earlier generation does not hold delivery", func(t *testing.T) {
		t.Parallel()
		r, backlog := newRig(t)
		key, token, _, _ := signedOff(r)
		if _, err := r.pool.Exec(t.Context(), `update issues set generation = 2 where key = $1`, key); err != nil {
			t.Fatal(err)
		}
		runDelivery(r, queueDelivery(r, key, token), false)
		wantLaunch(r, backlog, token, false)
	})

	t.Run("cancel owes an unconditional resume beside a fenced phase start", func(t *testing.T) {
		t.Parallel()
		r := newIdleRig(t)
		ctx := t.Context()
		token := mustClaimToken(t, r.issue.Key, claim.RoleMerger)
		locator, err := r.rt.Spawn(ctx, runtime.SpawnSpec{Claim: token, Role: claim.RoleMerger})
		if err != nil {
			t.Fatal(err)
		}
		m, _, err := r.sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: r.issue.Tree, Issue: r.issue.Key,
			Role: claim.RoleMerger, Generation: 1, ServingGeneration: 1, State: supervise.StateIdle, Locator: &locator,
			Session: "ses-merger", SessionFile: "/sessions/merger.jsonl", PluginContract: r.sup.deps.PluginContract}, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.pool.Exec(ctx, `update claims set updated_at = now() - interval '30 minutes', activity_at = now() - interval '25 minutes' where token = $1`, string(token)); err != nil {
			t.Fatal(err)
		}
		r.runner.trees = &releaseRecordRefused{outboxTrees: r.st, err: errors.New("the stop's record did not commit")}
		r.w.releaseIdlePod(ctx, r.issue.Key)
		holdTeardownBack(t, r)
		r.drain(t)
		if !m.Claim().Released() {
			t.Fatal("the release did not stop the merger")
		}
		enqueueOutbox(t, r.pool, r.issues, mustOutboxRow(t, r.issue.Key, record.SuperviseRequest{Op: "start", Tree: r.issue.Tree,
			Role: claim.RoleMerger, Generation: 1, Phase: phase.Merging, Entry: 1, Task: "Merge the old entry.", AfterSignOff: true}, time.Now().UTC()))
		if _, err := r.st.CancelIssueRelease(ctx, "legion", r.issue.Key, r.runner.releaseResume(r.issue.Key, r.issue.Tree), record.OutOfWorkflow, r.runner.pausedCancel()); err != nil {
			t.Fatal(err)
		}
		var obsolete, resume record.OutboxRow
		for _, target := range []struct {
			where string
			row   *record.OutboxRow
		}{{`payload->>'phase' = 'merging'`, &obsolete}, {`coalesce(payload->>'phase', '') = ''`, &resume}} {
			if err := r.pool.QueryRow(ctx, `select id, kind, issue, payload, created_at from outbox where issue = $1
				and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'merger' and `+target.where, r.issue.Key).
				Scan(&target.row.ID, &target.row.Kind, &target.row.Issue, &target.row.Payload, &target.row.CreatedAt); err != nil {
				t.Fatalf("the cancel must queue its own unconditional resume beside the obsolete marked phase start: %v", err)
			}
		}
		if err := r.runner.execute(ctx, obsolete); err != nil || !m.Claim().Released() {
			t.Fatalf("the obsolete marked start must finish without resuming: %v", err)
		}
		if _, err := r.pool.Exec(ctx, `delete from outbox where id = $1`, obsolete.ID); err != nil {
			t.Fatal(err)
		}
		before := len(r.rt.CallsOf("Resume"))
		if err := r.runner.execute(ctx, resume); err != nil {
			t.Fatal(err)
		}
		if m.Claim().Released() || len(r.rt.CallsOf("Resume")) != before+1 {
			t.Fatal("the cancel's unconditional start did not resume the merger exactly once")
		}
		if records := r.records(t); len(records.Resumes) != 0 {
			t.Fatalf("the cancelled release recorded wake resumes: %+v", records.Resumes)
		}
	})
}

// admitFailsOnce is a claim store whose first admission of token fails with an error the rule owes.
type admitFailsOnce struct {
	supervise.Store
	token  claim.Token
	failed atomic.Bool
}

func (s *admitFailsOnce) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	if c.Token == s.token && s.failed.CompareAndSwap(false, true) {
		return supervise.Claim{}, errors.New("the store did not answer the admission")
	}
	return s.Store.AdmitClaim(ctx, c)
}
