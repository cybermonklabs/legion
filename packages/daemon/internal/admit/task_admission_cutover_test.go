package admit

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTaskAdmissionOfFirstPhaseDoesNotAdvancePositionalWork(t *testing.T) {
	t.Parallel()
	const root = "LEGION-100"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	putIssue(t, pool, record.Issue{
		Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: root, Tree: root, Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A",
		HandedOver: true, LastDispatchSeq: 2,
	})
	seedLifecycle(t, pool, root)
	seedGate(t, pool, record.DesignGate{
		Issue: root, ArtifactID: "artifact-" + root, LatestVersion: 1, ApprovedVersion: new(1),
		ApprovedMark: record.EventMark{Seq: 4, At: fixedNow.Add(-time.Hour)}, EverOpened: true,
	})
	assertStandsAs(t, pool, root, record.LineFirstPhase, record.PartReturned, false)

	tick(t, pool, admission, "tick")

	assertRowHolders(t, pool, root)
	if got := issue(t, pool, root); got.Phase != phase.Admitted {
		t.Fatalf("admission moved %s to positional phase %s after granting its slot", root, got.Phase)
	}
}

func TestTaskAdmissionKeepsAPendingNativeTakeBesideAChildWait(t *testing.T) {
	t.Parallel()
	for _, pending := range []bool{false, true} {
		name := "only the child is runnable"
		if pending {
			name = "independent native work is being taken"
		}
		t.Run(name, func(t *testing.T) {
			const parent, child = "LEGION-100", "LEGION-101"
			pool := migratedPool(t)
			admission := quiet(t, 2)
			spSeedParent(t, pool, parent, phase.Implementing, true, nil)
			facts := record.LineFacts{
				Waits:      map[string]record.StartedWait{parent: {Issues: []string{child}}},
				ChildWaits: map[string]record.ChildWait{parent: {Open: []record.OpenChild{{Key: child}}}},
			}
			stored := issue(t, pool, parent)
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				if pending {
					if _, err := tx.Exec(ctx, `with custody as (
						insert into task_issue_custody (issue) values ($1) returning issue, team_run
					)
					insert into task_take_requests (issue, task_key, team_run, readiness_revision)
					select issue, 'default/a', team_run, 1 from custody`, parent); err != nil {
						return err
					}
				}
				_, err := admission.releaseSlotsForWaits(ctx, tx, []record.Issue{stored},
					[]record.Slot{{Issue: parent}}, facts, &passMoves{})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if held := holdsSlot(t, pool, parent); held != pending {
				t.Fatalf("parent still holds the slot = %t, want %t with pending native take = %t", held, pending, pending)
			}
		})
	}
}

func TestTaskAdmissionDoesNotResendPositionalWorker(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const root, member = "LEGION-900", "LEGION-901"
	seedConvergeRow(t, pool, convergeRow{
		root: root, key: member, stands: phase.Testing,
	})
	admission := quiet(t, 1)

	tick(t, pool, admission, "tick")

	assertRowHolders(t, pool, member)
	if starts := convergeStarts(t, pool, member); len(starts) != 0 {
		t.Fatalf("admission resent the positional worker entry for %s: %+v", member, starts)
	}
}

func TestTaskAdmissionWakesReturningMemberWithoutPositionalStart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const root, member, withoutLegacyRun = "LEGION-900", "LEGION-901", "LEGION-902"
	seedConvergeRow(t, pool, convergeRow{
		root: root, key: member, stands: phase.Testing, claimed: true,
		state: supervise.StateQueued,
	})
	seedTreeAndMember(t, pool, root, withoutLegacyRun, phase.Admitted, convergeGeneration, false)
	admission := quiet(t, 1)
	var wakes []string
	admission.UseTaskReader(func(key string) { wakes = append(wakes, key) })

	promoteMembers(t, pool, admission, issue(t, pool, root))

	if starts := convergeStarts(t, pool, member); len(starts) != 0 {
		t.Fatalf("readmission queued the positional worker for %s: %+v", member, starts)
	}
	if !slices.Contains(wakes, member) || !slices.Contains(wakes, withoutLegacyRun) {
		t.Fatalf("readmission woke %v, want current issue reads for %s and %s", wakes, member, withoutLegacyRun)
	}
	t.Run("only current runnable work in the same tree can return to a slot", testReturnedSlotAuthority)
}

func TestAdmissionConsumesTheKeyedStatusAlreadyRecordedByTheMirror(t *testing.T) {
	const key = "LEGION-905"
	pool := migratedPool(t)
	seedWaiting(t, pool, key, "A")
	seedNoRankRoute(t, pool)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `update issues set last_dispatch_seq = 3 where key = $1`, key); err != nil {
		t.Fatal(err)
	}
	admission := quiet(t, 1)
	view := dispatch.WorkflowSnapshot{Issue: key, Project: testProject, Revision: 3, Status: "todo",
		Open: true, Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true}}
	admission.UseTaskAdmission(func(context.Context, string) (dispatch.WorkflowSnapshot, error) {
		return view, nil
	}, func(string) {})
	admission.UseTaskGrantFence(func(_ context.Context, r record.SlotReservation) (int64, error) {
		if !r.MoveToActive || r.Revision != 3 || r.LocalRevision != 4 {
			t.Fatalf("the mirrored own write changed the saved request: %+v", r)
		}
		return 4, nil
	})
	pass := func(ctx context.Context) {
		t.Helper()
		if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := admission.Apply(ctx, tx, intake.ControllerTick{})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	reservations := func() []record.SlotReservation {
		t.Helper()
		rows, err := store.ReadOnly(ctx, pool, "read pending admission slots", record.NewStore().SlotReservations)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	pass(admission.ReadTaskAdmission(ctx, []string{key}))
	before := reservations()
	if len(before) != 1 {
		t.Fatalf("pending admission before the checked status = %+v", before)
	}
	if _, err := pool.Exec(ctx, `update issues set last_dispatch_seq = 4, status = 'in_progress' where key = $1`, key); err != nil {
		t.Fatal(err)
	}
	view.Status, view.Revision = "in_progress", 4
	view.Admission = dispatch.WorkflowAdmission{BlockedBy: []string{"LEGION-910"}}
	read := admission.ReadTaskAdmission(ctx, []string{key})
	pass(read)
	pending := reservations()
	if len(pending) != 1 || pending[0].ID != before[0].ID || holdsSlot(t, pool, key) {
		t.Fatalf("a mirrored status without its checked receipt changed the reservation or granted its slot: %+v", pending)
	}
	checked, err := admission.ReadTaskGrantChecks(read, pending)
	if err != nil {
		t.Fatal(err)
	}
	pass(checked)
	pass(checked)
	assertSlots(t, pool, []record.Slot{before[0].Slot})
	if rows := reservations(); len(rows) != 0 {
		t.Fatalf("the same reservation stayed owed after conversion: %+v", rows)
	}
	var writes int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = $2`,
		key, record.OutboxKindDispatchStatus).Scan(&writes); err != nil || writes != 0 {
		t.Fatalf("the keyed admission queued %d ordinary status writes: %v", writes, err)
	}
}

func TestPendingAdmissionWaitsForTheRankedIssueAndReleasesARefusedCheckout(t *testing.T) {
	const first, next = "LEGION-900", "LEGION-901"
	for _, race := range []string{"locked ranked issue", "operator checkout"} {
		t.Run(race, func(t *testing.T) {
			pool := migratedPool(t)
			seedWaiting(t, pool, first, "A")
			seedWaiting(t, pool, next, "B")
			seedNoRankRoute(t, pool)
			admission := quiet(t, 1)
			advanced := make(map[string]bool)
			admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
				view := dispatch.WorkflowSnapshot{Issue: key, Project: testProject, Revision: 1,
					Open: true, Labeled: true, Status: "todo", Admission: dispatch.WorkflowAdmission{Eligible: true}}
				if advanced[key] {
					view.Revision, view.Status = 2, "in_progress"
				}
				return view, nil
			}, func(string) {})
			admission.UseTaskGrantFence(func(_ context.Context, reservation record.SlotReservation) (int64, error) {
				if !reservation.MoveToActive {
					t.Fatal("the todo reservation did not ask for the checked status")
				}
				advanced[reservation.Issue] = true
				return 2, nil
			})
			read := admission.ReadTaskAdmission(t.Context(), []string{first, next})
			pass := func(ctx context.Context) {
				t.Helper()
				if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := admission.Apply(ctx, tx, intake.ControllerTick{})
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			pending := func() []record.SlotReservation {
				t.Helper()
				rows, err := store.ReadOnly(t.Context(), pool, "read pending admission slots", record.NewStore().SlotReservations)
				if err != nil {
					t.Fatal(err)
				}
				return rows
			}
			if race == "locked ranked issue" {
				tx, err := pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = tx.Rollback(t.Context()) })
				if _, err := tx.Exec(t.Context(), `select key from issues where key = $1 for update`, first); err != nil {
					t.Fatal(err)
				}
				pass(read)
				if rows := pending(); len(rows) != 0 {
					t.Fatalf("the later candidate reserved the last slot while the ranked issue was locked: %+v", rows)
				}
				if err := tx.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
				pass(read)
				if rows := pending(); len(rows) != 1 || rows[0].Issue != first {
					t.Fatalf("reservation after unlocking the ranked issue = %+v, want %s", rows, first)
				}
				return
			}
			pass(read)
			original := pending()
			if len(original) != 1 || original[0].Issue != first {
				t.Fatalf("initial reservation = %+v, want %s", original, first)
			}
			if _, err := pool.Exec(t.Context(), `insert into tree_lifecycles (project, tree, epoch, authority)
				values ('legion', $1, 1, 'operator')`, first); err != nil {
				t.Fatal(err)
			}
			checked, err := admission.ReadTaskGrantChecks(read, original)
			if err != nil {
				t.Fatal(err)
			}
			pass(checked)
			rows := pending()
			if len(rows) != 1 || rows[0].Issue != next || rows[0].Index != original[0].Index {
				t.Fatalf("reservation after workflow checkout refusal = %+v, want %s at index %d", rows, next, original[0].Index)
			}
			checked, err = admission.ReadTaskGrantChecks(read, rows)
			if err != nil {
				t.Fatal(err)
			}
			pass(checked)
			assertSlots(t, pool, []record.Slot{rows[0].Slot})
		})
	}
}

func testReturnedSlotAuthority(t *testing.T) {
	const root, member = "LEGION-900", "LEGION-901"
	for _, tc := range []struct {
		name, parent    string
		revision        int64
		eligible        bool
		ready           bool
		stopped         bool
		unlabelled      bool
		dispatchChanged bool
		dispatchParked  bool
		wantSlot        bool
		pastReview      bool
		endedNativeWait bool
		mirrorCatchesUp bool
		localAdvances   bool
		localNewer      bool
	}{
		{name: "ready work returns", parent: root, revision: 8, eligible: true, ready: true, wantSlot: true},
		{name: "ready native work returns from a retained merge with no positional slot binding", parent: root, revision: 8, eligible: true, ready: true, wantSlot: true, pastReview: true},
		{name: "a released native wait ended before its queued deadline", parent: root, revision: 8, eligible: true, ready: true, wantSlot: true, endedNativeWait: true},
		{name: "the local mirror catches up to the already checked revision", parent: root, revision: 8, eligible: true, ready: true, wantSlot: true, mirrorCatchesUp: true},
		{name: "local work advances within the same checked revision", parent: root, revision: 8, eligible: true, ready: true, wantSlot: true, localAdvances: true},
		{name: "a newer local revision invalidates the checked grant", parent: root, revision: 8, eligible: true, ready: true, localNewer: true},
		{name: "no ready work", parent: root, revision: 8, eligible: true},
		{name: "Dispatch blocks the issue", parent: root, revision: 8, ready: true},
		{name: "the workflow result is stale", parent: root, revision: 7, eligible: true, ready: true},
		{name: "Dispatch moved the member", parent: "LEGION-902", revision: 8, eligible: true, ready: true},
		{name: "a bound child with ready work has no current Legion label", parent: root, revision: 8, eligible: true, ready: true, unlabelled: true},
		{name: "a newer Dispatch edit preserves eligibility but invalidates this grant", parent: root, revision: 8, eligible: true, ready: true, dispatchChanged: true},
		{name: "Dispatch parks the member after the read while the local record is still active", parent: root, revision: 8, eligible: true, ready: true, dispatchChanged: true, dispatchParked: true},
		{name: "a stop commits after the Dispatch read", parent: root, revision: 8, eligible: true, ready: true, stopped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedSlotted(t, pool, root, "A")
			seedGate(t, pool, record.DesignGate{Issue: root, ArtifactID: "approved-spec", LatestVersion: 1, ApprovedVersion: new(1)})
			at := phase.Testing
			if tc.pastReview {
				at = phase.Merging
			}
			midPhaseChild(t, pool, root, member, at, "in_progress")
			child := issue(t, pool, member)
			child.LastDispatchSeq = 8
			if tc.mirrorCatchesUp {
				child.LastDispatchSeq = 7
			}
			putIssue(t, pool, child)
			if tc.pastReview {
				if child.LiveSlotBinding() != nil {
					t.Fatal("the retained child unexpectedly has a positional slot binding")
				}
				if _, err := pool.Exec(t.Context(), `insert into task_issue_custody (issue) values ($1)`, member); err != nil {
					t.Fatal(err)
				}
			}
			if tc.endedNativeWait {
				deadline, err := record.NewOutboxRow(member, record.WaitDue{ID: "verified-native-wait"}, fixedNow.Add(time.Hour))
				if err != nil {
					t.Fatal(err)
				}
				inTx(t, pool, func(tx pgx.Tx) {
					records := record.NewStore()
					if err := records.PutSlot(t.Context(), tx, record.Slot{Issue: member, Index: 1, AdmittedAt: fixedNow}); err != nil {
						t.Fatal(err)
					}
					if err := records.ReleaseSlotForWait(t.Context(), tx, member, fixedNow); err != nil {
						t.Fatal(err)
					}
					if _, err := records.MarkProcessed(t.Context(), tx, "task-wait-deadline", "verified-native-wait"); err != nil {
						t.Fatal(err)
					}
					if err := records.Enqueue(t.Context(), tx, deadline); err != nil {
						t.Fatal(err)
					}
				})
				if child := issue(t, pool, member); child.ReleasedForWaitAt == nil || holdsSlot(t, pool, member) {
					t.Fatalf("the native wait must have an inherited slot release, got %+v", child)
				}
			}
			seedNoRankRoute(t, pool)
			admission := quiet(t, 2)
			pastAdmissionRead := false
			admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
				view := dispatch.WorkflowSnapshot{Issue: key, Project: testProject, Revision: 8, Open: true,
					Status: "in_progress", Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true}}
				if key == member {
					view.Revision, view.Admission.Eligible = tc.revision, tc.eligible
					view.Labeled = !tc.unlabelled
					view.Parent = &dispatch.WorkflowTaskReference{Issue: tc.parent, TaskKey: "parent-task"}
					view.Tasks = []dispatch.WorkflowTaskSlot{{Key: "check", Ready: tc.ready}}
					if tc.endedNativeWait {
						view.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{
							{TaskWait: &report.TaskWait{ID: "verified-native-wait", EndedAt: new(fixedNow)}},
						}}
					}
					if pastAdmissionRead && tc.dispatchChanged {
						view.Revision++
						if tc.dispatchParked {
							view.Status, view.Admission.Eligible = "backlog", false
						}
					}
				}
				return view, nil
			}, func(string) {})
			admission.UseTaskWorkReadiness(func(_ context.Context, view dispatch.WorkflowSnapshot) (bool, error) {
				return view.Tasks[0].Ready, nil
			})
			admission.UseTaskWaitOwnership(func(_ context.Context, view dispatch.WorkflowSnapshot) (bool, error) {
				return slices.ContainsFunc(view.TaskWaits(), func(wait report.TaskWait) bool { return wait.EndedAt == nil }), nil
			})
			admission.UseTaskGrantFence(func(_ context.Context, reservation record.SlotReservation) (int64, error) {
				if reservation.Issue != member || !pastAdmissionRead || reservation.MoveToActive {
					t.Fatalf("the grant fence checked %+v before reaching the active member’s captured read", reservation)
				}
				expected := tc.revision
				if tc.dispatchChanged {
					expected++
				}
				if reservation.Revision != expected || tc.dispatchParked {
					return 0, nil
				}
				return reservation.Revision, nil
			})
			ctx := admission.ReadTaskAdmission(t.Context(), []string{root, member})
			pastAdmissionRead = true
			runPass := func(ctx context.Context) {
				t.Helper()
				if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := admission.Apply(ctx, tx, intake.ControllerTick{})
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			runPass(ctx)
			if holdsSlot(t, pool, member) || len(workerStartsOf(t, pool, member)) != 0 {
				t.Fatal("reservation granted a slot or queued a worker before the Dispatch check")
			}
			reservations, err := store.ReadOnly(ctx, pool, "read the member's admission reservation", record.NewStore().SlotReservations)
			if err != nil {
				t.Fatal(err)
			}
			wantPending := tc.wantSlot || tc.dispatchChanged || tc.stopped || tc.localNewer
			if (len(reservations) != 0) != wantPending || len(reservations) > 1 {
				t.Fatalf("reservations = %+v, want one pending reservation = %t", reservations, wantPending)
			}
			if wantPending && (reservations[0].ID == "" || reservations[0].Issue != member ||
				reservations[0].Revision != tc.revision || reservations[0].Index != 1) {
				t.Fatalf("reserved the wrong issue, revision or index: %+v", reservations[0])
			}
			if wantPending {
				runPass(ctx)
				if owed, paid, _ := admission.OwedPasses(); owed <= paid {
					t.Errorf("a tick paid the unchecked reservation: owed %d, paid %d", owed, paid)
				}
			}
			ctx, err = admission.ReadTaskGrantChecks(ctx, reservations)
			if err != nil {
				t.Fatal(err)
			}
			if tc.stopped {
				if _, err := pool.Exec(t.Context(), `update issues set stopped_by = $1 where key = $2`, root, member); err != nil {
					t.Fatal(err)
				}
			}
			switch {
			case tc.mirrorCatchesUp:
				if _, err := pool.Exec(t.Context(), `update issues set last_dispatch_seq = 8 where key = $1`, member); err != nil {
					t.Fatal(err)
				}
			case tc.localNewer:
				if _, err := pool.Exec(t.Context(), `update issues set last_dispatch_seq = 9 where key = $1`, member); err != nil {
					t.Fatal(err)
				}
			case tc.localAdvances:
				if _, err := pool.Exec(t.Context(), `update issues set phase = $2 where key = $1`, member, string(phase.Reviewing)); err != nil {
					t.Fatal(err)
				}
			}
			runPass(ctx)
			pending, err := store.ReadOnly(ctx, pool, "read reservations after the grant or refusal", record.NewStore().SlotReservations)
			if err != nil || len(pending) != 0 {
				t.Fatalf("completed check still reserves a slot: %+v (%v)", pending, err)
			}
			if got := holdsSlot(t, pool, member); got != tc.wantSlot {
				t.Fatalf("the returning member holds a slot = %t, want %t", got, tc.wantSlot)
			}
			if tc.pastReview {
				withoutReady := quiet(t, 2)
				tick(t, pool, withoutReady, "the new native attempt has taken the merge work")
				assertRowHolders(t, pool, root, member)
			}
			if tc.endedNativeWait && issue(t, pool, member).ReleasedForWaitAt != nil {
				t.Fatal("the member kept the release-for-wait mark after receiving a slot from the ended wait")
			}
			if starts := workerStartsOf(t, pool, member); len(starts) != 0 {
				t.Fatalf("admission queued positional workers for a native return: %+v", starts)
			}
		})
	}
}

func TestAdmissionReleasesADurablyStoppedIssueBeforePromotingTheQueue(t *testing.T) {
	t.Parallel()
	const stopped, next = "LEGION-900", "LEGION-901"
	pool := migratedPool(t)
	seedSlottedInPhase(t, pool, testProject, stopped, "A", phase.Testing, func(issue *record.Issue) {
		issue.Status = "testing"
		issue.DispatchStatus = "testing"
	})
	slo := record.Slot{Issue: stopped, Index: 0, AdmittedAt: fixedNow}
	seedWaiting(t, pool, next, "B")
	admission := quiet(t, 1)
	tick(t, pool, admission, "the first issue is still active")
	assertSlots(t, pool, []record.Slot{slo})
	inTx(t, pool, func(tx pgx.Tx) {
		marked, err := record.NewStore().MarkStopped(t.Context(), tx, []string{stopped}, stopped)
		if err != nil || len(marked) != 1 || marked[0] != stopped {
			t.Fatalf("record the stop source of the active issue: marked %v, error %v", marked, err)
		}
	})
	tick(t, pool, admission, "the committed stop owes capacity")
	assertRowHolders(t, pool, next)
	if status := issue(t, pool, stopped).Status; status != "testing" {
		t.Fatalf("admission rewrote the stopped issue's lifecycle status to %q", status)
	}
	if starts := architectStarts(t, pool, stopped); starts != 0 {
		t.Fatalf("admission gave the stopped issue %d starts", starts)
	}
	tick(t, pool, admission, "recheck the same durable stop")
	assertRowHolders(t, pool, next)
	if starts := architectStarts(t, pool, next); starts != 1 {
		t.Fatalf("the next issue has %d first starts, want one", starts)
	}
}

type stepReading struct {
	rows  map[string][]record.PhaseRow
	plans map[string]*record.StoredPlan
	runs  []record.Run
}

func (a *Admission) readSteps(ctx context.Context, tx pgx.Tx, issues []record.Issue) (stepReading, error) {
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
		keys = append(keys, issue.Key)
	}
	rows, err := a.store.PhasesOf(ctx, tx, keys)
	if err != nil {
		return stepReading{}, err
	}
	plans, err := a.store.PlansOf(ctx, tx, keys)
	if err != nil {
		return stepReading{}, err
	}
	runs, err := a.store.OpenRuns(ctx, tx, keys)
	if err != nil {
		return stepReading{}, err
	}
	return stepReading{rows: rows, plans: plans, runs: runs}, nil
}

func TestAnActiveNativeReadAtTheCapQueuesNoArchitect(t *testing.T) {
	t.Parallel()
	const holder, waiting = "LEGION-904", "LEGION-905"
	pool := migratedPool(t)
	seedSlotted(t, pool, holder, "A")
	seedWaiting(t, pool, waiting, "B")
	seedNoRankRoute(t, pool)
	admission := quiet(t, 1)
	admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		return dispatch.WorkflowSnapshot{Issue: key, Project: testProject, Revision: 3, Status: "in_progress",
			Open: true, Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true}}, nil
	}, func(string) {})
	admission.UseTaskGrantFence(func(_ context.Context, reservation record.SlotReservation) (int64, error) {
		t.Errorf("the full-cap pass sent a grant for %+v", reservation)
		return 3, nil
	})
	ctx := admission.ReadTaskAdmission(t.Context(), []string{waiting})
	if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := admission.Apply(ctx, tx, intake.ControllerTick{})
		return err
	}); err != nil {
		t.Fatalf("apply admission with the only slot held: %v", err)
	}
	var starts int
	var reserved bool
	if err := pool.QueryRow(t.Context(), `select
		(select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'architect'),
		exists (select 1 from admission_slot_reservations where issue = $1)`, waiting).Scan(&starts, &reserved); err != nil {
		t.Fatalf("read the waiting root's architect starts and reservations: %v", err)
	}
	if !holdsSlot(t, pool, holder) || holdsSlot(t, pool, waiting) || reserved || starts != 0 {
		t.Fatalf("at full cap %s has %d architect starts and reservation %t, want no start or reservation and the slot still held by %s", waiting, starts, reserved, holder)
	}
}
