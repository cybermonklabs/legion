package admit

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const activeEntryRuling = "Main's ruling of 2026-12-28 10:47:26Z (R48: an eligible active issue enters admission with its status " +
	"kept, and starts only on a slot the daemon acquires; a status change alone grants none) and ruling line 5 (2026-12-27 17:55:41Z: " +
	"a person-started root starts on its slot with no status write)"

func TestAWaitingRootAPersonStartsWaitsAsActiveAndOneAForeignSessionStartsLeaves(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, actor, person, status string
		phase                       phase.Phase
		handedOverFrom              string
		generation                  uint64
		authorized                  bool
	}{
		{name: "a person's in_progress", person: "smoke", status: "in_progress", phase: phase.Admitted, authorized: true},
		{name: "an outside session's in_progress", actor: "ses-outsider", status: "in_progress", phase: phase.Admitted},
		{name: "an outside session's needs_review", actor: "ses-outsider", status: "needs_review", phase: phase.Admitted},
		{name: "a person's testing", person: "smoke", status: "testing", phase: phase.Admitted, authorized: true},
		{name: "an outside session's retro", actor: "ses-outsider", status: "retro", phase: phase.Admitted},
		{name: "a person's in_progress on a root carried into implementing", person: "smoke", status: "in_progress", phase: phase.Implementing,
			handedOverFrom: "LEGION-200", generation: 2, authorized: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			seedSlotted(t, pool, "LEGION-1", "A")
			seedWaiting(t, pool, "LEGION-5", "B")
			seedMirror(t, pool, "LEGION-5", "todo")
			waiting := issue(t, pool, "LEGION-5")
			waiting.Phase, waiting.HandedOverFrom = tc.phase, tc.handedOverFrom
			if tc.generation != 0 {
				waiting.Generation = tc.generation
			}
			putIssue(t, pool, waiting)
			assertWaiting(t, pool, []string{"LEGION-5"})

			applyMirrored(t, pool, admission, "taken", intake.DispatchIssue{Key: "LEGION-5", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
				Status: tc.status, Title: "LEGION-5", Rank: "B", HandedOver: true, ActorSession: tc.actor, PersonActor: tc.person,
				StatusChanged: true}, engine)
			if tc.authorized {
				got := issue(t, pool, "LEGION-5")
				if got.Phase != tc.phase || got.LingerUntil != nil || got.Generation != waiting.Generation || got.DispatchStatus != tc.status {
					t.Fatalf("LEGION-5 after the %s = %#v, want it still waiting for its admission at generation %d, Dispatch showing %s: %s",
						tc.name, got, waiting.Generation, tc.status, activeEntryRuling)
				}
				assertWaiting(t, pool, []string{"LEGION-5"})
				assertSlots(t, pool, []record.Slot{{Issue: "LEGION-1", Index: 0, AdmittedAt: fixedNow}})
				if started, writes := architectStarts(t, pool, "LEGION-5"), statusWrites(t, pool, "LEGION-5"); started != 0 || writes != 0 {
					t.Fatalf("at a full cap LEGION-5 has %d architect starts and %d status writes, want none: %s", started, writes, activeEntryRuling)
				}

				applyMirrored(t, pool, admission, "first-done", intake.DispatchIssue{Key: "LEGION-1", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "done", Title: "LEGION-1", Rank: "A", HandedOver: true}, engine)
				assertSlots(t, pool, []record.Slot{{Issue: "LEGION-5", Index: 0, AdmittedAt: fixedNow}})
				if started, writes := architectStarts(t, pool, "LEGION-5"), statusWrites(t, pool, "LEGION-5"); started != 1 || writes != 0 {
					t.Fatalf("on release LEGION-5 has %d architect starts and %d status writes, want one start and no write: %s", started, writes, activeEntryRuling)
				}
				if got := issue(t, pool, "LEGION-5"); got.Status != tc.status {
					t.Fatalf("LEGION-5 admitted = %#v, want its record at %s, the status Dispatch shows, with no status moved again: %s", got, tc.status, activeEntryRuling)
				}
				return
			}
			got := issue(t, pool, "LEGION-5")
			if got.Phase != phase.Done || got.LingerUntil == nil || got.Status != tc.status {
				t.Fatalf("LEGION-5 after the %s = %#v, want it out of the workflow: phase done, lingering, status %s: a foreign session's start "+
					"has no authority, and Legion runs nothing another owner took", tc.status, got, tc.status)
			}
			assertWaiting(t, pool, nil)
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-1", Index: 0, AdmittedAt: fixedNow}})
			if notices := controllerNotices(t, pool); len(notices) != 0 {
				t.Fatalf("controller notices = %#v, want none: the root's phase done beside its %s is what the controller reads", notices, tc.status)
			}

			applyMirrored(t, pool, admission, "first-done", intake.DispatchIssue{Key: "LEGION-1", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "done", Title: "LEGION-1", Rank: "A", HandedOver: true}, engine)
			assertSlots(t, pool, nil)
			if started := architectStarts(t, pool, "LEGION-5"); started != 0 {
				t.Fatalf("architect starts for LEGION-5 = %d, want none: Legion runs nothing someone else took", started)
			}

			applyMirrored(t, pool, admission, "queued-again", intake.DispatchIssue{Key: "LEGION-5", ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "todo", Title: "LEGION-5", Rank: "B", HandedOver: true}, engine)
			next := waiting.Generation + 1
			if got := issue(t, pool, "LEGION-5"); got.Phase != phase.Admitted || got.Generation != next || got.LingerUntil != nil || got.Status != "in_progress" {
				t.Fatalf("LEGION-5 set back to todo = %#v, want it admitted at generation %d and running", got, next)
			}
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-5", Index: 0, AdmittedAt: fixedNow}})
			if started := architectStarts(t, pool, "LEGION-5"); started != 1 {
				t.Fatalf("architect starts for LEGION-5 = %d, want one, for its generation %d", started, next)
			}
		})
	}

	t.Run("a person's in_progress on a root whose key an operator's tree holds", func(t *testing.T) {
		const key = "LEGION-OPS"
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
		seedSlotted(t, pool, "LEGION-1", "A")
		seedWaiting(t, pool, key, "B")
		seedMirror(t, pool, key, "todo")
		inTx(t, pool, func(tx pgx.Tx) {
			project, err := claim.ProjectToken(testProject)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := record.NewStore().OpenTreeLifecycle(testpg.Held(t, context.Background()), tx, project, key, treelifecycle.AuthorityOperator); err != nil {
				t.Fatalf("open the operator's tree under %s: %v", key, err)
			}
		})
		assertWaiting(t, pool, []string{key})

		applyMirrored(t, pool, admission, "taken", intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress",
			Title: key, Rank: "B", HandedOver: true, PersonActor: "smoke", StatusChanged: true}, engine)
		applyMirrored(t, pool, admission, "first-done", intake.DispatchIssue{Key: "LEGION-1", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "done", Title: "LEGION-1", Rank: "A", HandedOver: true}, engine)
		if got := issue(t, pool, key); got.Phase != phase.Admitted || got.LingerUntil != nil || got.DispatchStatus != "in_progress" {
			t.Errorf("%s after the in_progress = %#v, want it waiting for its admission: %s", key, got, activeEntryRuling)
		}
		if started := architectStarts(t, pool, key); started != 0 {
			t.Errorf("architect starts for %s = %d, want none while the operator holds its tree: a start needs a tree no operator holds", key, started)
		}
		assertSlots(t, pool, nil)
		assertWaiting(t, pool, []string{key})
		if notices := controllerNotices(t, pool); len(notices) != 0 {
			t.Fatalf("controller notices = %#v, want none", notices)
		}
	})
}

func TestAStartedRootWithoutAuthorityLabelOrEligibilityTakesNoSlot(t *testing.T) {
	t.Parallel()
	const holder, root, blocker = "LEGION-1", "LEGION-70", "LEGION-71"
	for _, route := range []string{"direct", "repair"} {
		for _, tc := range []struct {
			name, why string
			shape     func(*intake.DispatchIssue)
		}{
			{name: "a foreign session's start", why: "a start needs a person's or the project controller's authority (" + activeEntryRuling + ")",
				shape: func(f *intake.DispatchIssue) { f.PersonActor, f.ActorSession = "", "ses-outsider" }},
			{name: "no legion label", why: "admission needs the legion label (R48)",
				shape: func(f *intake.DispatchIssue) { f.HandedOver = false }},
			{name: "not eligible", why: "admission needs an eligible issue (R48)",
				shape: func(f *intake.DispatchIssue) { f.Blockers = []string{blocker} }},
		} {
			t.Run(route+": "+tc.name, func(t *testing.T) {
				pool := migratedPool(t)
				admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
				engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
				seedSlotted(t, pool, holder, "A")
				seedMirror(t, pool, blocker, "in_progress")
				if route == "repair" {
					seedFinishedRoot(t, pool, root)
				} else {
					seedWaiting(t, pool, root, "B")
					seedMirror(t, pool, root, "todo")
				}
				fact := intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress",
					Title: root, Rank: "B", HandedOver: true, PersonActor: "smoke", StatusChanged: true}
				tc.shape(&fact)
				applyMirrored(t, pool, admission, "started", fact, engine)
				applyMirrored(t, pool, admission, "released", intake.DispatchIssue{Key: holder, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "done", Title: holder, Rank: "A", HandedOver: true}, engine)
				if holdsSlot(t, pool, root) || architectStarts(t, pool, root) != 0 {
					t.Fatalf("%s took the freed slot (slots %#v, %d architect starts) on %s, want no slot and no turn: %s",
						root, slots(t, pool), architectStarts(t, pool, root), tc.name, tc.why)
				}
			})
		}
	}
}

func TestARepairedRootWaitsAtAFullCapTakesTheFreedSlotOnceAndItsStopReleasesIt(t *testing.T) {
	t.Parallel()
	const holder, repaired, todo = "LEGION-1", "LEGION-60", "LEGION-61"
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	seedSlotted(t, pool, holder, "A")
	finished := seedFinishedRoot(t, pool, repaired)
	seedWaiting(t, pool, todo, "B")
	seedMirror(t, pool, todo, "todo")

	applyMirrored(t, pool, admission, "repair", intake.DispatchIssue{Key: repaired, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "in_progress", Title: repaired, Rank: "A", HandedOver: true, PersonActor: "smoke", StatusChanged: true}, engine)
	if got := issue(t, pool, repaired); got.Phase != phase.Admitted || got.Generation != finished.Generation+1 || got.DispatchStatus != "in_progress" {
		t.Fatalf("%s after its repair to in_progress = %#v, want it readmitted at generation %d, Dispatch showing in_progress: %s",
			repaired, got, finished.Generation+1, activeEntryRuling)
	}
	assertSlots(t, pool, []record.Slot{{Issue: holder, Index: 0, AdmittedAt: fixedNow}})
	if started, writes := architectStarts(t, pool, repaired), statusWrites(t, pool, repaired); started != 0 || writes != 0 {
		t.Fatalf("at a full cap %s has %d architect starts and %d status writes, want none: %s", repaired, started, writes, activeEntryRuling)
	}

	applyMirrored(t, pool, admission, "released", intake.DispatchIssue{Key: holder, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "done", Title: holder, Rank: "A", HandedOver: true}, engine)
	tick(t, pool, admission, "another-pass")
	if !holdsSlot(t, pool, repaired) {
		t.Fatalf("the slots after %s's release = %#v, want the freed slot on %s, first in the line: %s", holder, slots(t, pool), repaired, activeEntryRuling)
	}
	if started, writes := architectStarts(t, pool, repaired), statusWrites(t, pool, repaired); started != 1 || writes != 0 {
		t.Fatalf("on release %s has %d architect starts and %d status writes, want its first turn once and no write: %s",
			repaired, started, writes, activeEntryRuling)
	}

	applyMirrored(t, pool, admission, "stopped", intake.DispatchIssue{Key: repaired, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
		Status: "backlog", Title: repaired, Rank: "A", HandedOver: true, PersonActor: "smoke", StatusChanged: true}, engine)
	if holdsSlot(t, pool, repaired) {
		t.Fatalf("%s holds its slot after a person moved it to backlog, want the stop to release it (R58)", repaired)
	}
	if !holdsSlot(t, pool, todo) {
		t.Fatalf("the slots after %s's stop = %#v, want the freed slot on %s (R58)", repaired, slots(t, pool), todo)
	}
}

func TestAnActiveRootHoldingNoSlotWaitsInTheLineAndTakesTheNextFreeSlotInRankOrder(t *testing.T) {
	t.Parallel()
	const holder, active, todo = "LEGION-1", "LEGION-62", "LEGION-63"
	const why = "R48: an active issue reserves a slot without moving status again; R72: such work is not stranded; " + activeEntryRuling
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	seedSlotted(t, pool, holder, "A")
	putIssue(t, pool, record.Issue{Key: active, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: active, Tree: active, Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B",
		HandedOver: true, LastDispatchSeq: 1})
	seedLifecycle(t, pool, active)
	seedMirror(t, pool, active, "in_progress")
	seedWaiting(t, pool, todo, "C")
	seedMirror(t, pool, todo, "todo")

	tick(t, pool, admission, "a-pass")
	if got := waitingLine(t, pool, testProject, nil); !slices.Equal(got, []string{active, todo}) {
		t.Fatalf("the waiting line after a pass = %v, want %s, at in_progress with no slot and no run, ahead of %s in rank order: %s",
			got, active, todo, why)
	}
	assertSlots(t, pool, []record.Slot{{Issue: holder, Index: 0, AdmittedAt: fixedNow}})
	if started, writes := architectStarts(t, pool, active), statusWrites(t, pool, active); started != 0 || writes != 0 {
		t.Fatalf("at a full cap %s has %d architect starts and %d status writes, want none: %s", active, started, writes, why)
	}

	applyMirrored(t, pool, admission, "released", intake.DispatchIssue{Key: holder, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "done", Title: holder, Rank: "A", HandedOver: true}, engine)
	tick(t, pool, admission, "another-pass")
	if !holdsSlot(t, pool, active) || holdsSlot(t, pool, todo) {
		t.Fatalf("the slots after %s's release = %#v, want the freed slot on %s, first in rank order, and none on %s: %s",
			holder, slots(t, pool), active, todo, why)
	}
	if started, writes := architectStarts(t, pool, active), statusWrites(t, pool, active); started != 1 || writes != 0 {
		t.Fatalf("on release %s has %d architect starts and %d status writes, want its first turn once and no write: %s",
			active, started, writes, why)
	}
	if got := issue(t, pool, active); got.Status != "in_progress" {
		t.Fatalf("the admitted %s = %#v, want its record at in_progress, the status it already had: %s", active, got, why)
	}
}

func TestAStartedRootReservesWithNoStatusMoveAndTakesItsSlotOnlyOnTheCheckedGrant(t *testing.T) {
	t.Parallel()
	const key = "LEGION-906"
	pool := migratedPool(t)
	seedWaiting(t, pool, key, "A")
	seedNoRankRoute(t, pool)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `update issues set last_dispatch_seq = 3, dispatch_status = 'in_progress' where key = $1`, key); err != nil {
		t.Fatal(err)
	}
	admission := quiet(t, 1)
	view := dispatch.WorkflowSnapshot{Issue: key, Project: testProject, Revision: 3, Status: "in_progress",
		Open: true, Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true}}
	admission.UseTaskAdmission(func(context.Context, string) (dispatch.WorkflowSnapshot, error) {
		return view, nil
	}, func(string) {})
	var fenced []record.SlotReservation
	admission.UseTaskGrantFence(func(_ context.Context, r record.SlotReservation) (int64, error) {
		fenced = append(fenced, r)
		return 3, nil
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

	read := admission.ReadTaskAdmission(ctx, []string{key})
	pass(read)
	pending := reservations()
	if len(pending) != 1 || pending[0].MoveToActive {
		t.Fatalf("the reservations of the started %s = %+v, want one that moves no status: %s", key, pending, activeEntryRuling)
	}
	if holdsSlot(t, pool, key) || architectStarts(t, pool, key) != 0 {
		t.Fatalf("%s holds a slot (%v) or a start (%d) on its reservation alone, want neither before the daemon's checked grant: %s",
			key, slots(t, pool), architectStarts(t, pool, key), activeEntryRuling)
	}
	pass(admission.ReadTaskAdmission(ctx, []string{key}))
	if holdsSlot(t, pool, key) || architectStarts(t, pool, key) != 0 {
		t.Fatalf("%s took a slot (%v) or a start (%d) from its active status alone, want none: %s",
			key, slots(t, pool), architectStarts(t, pool, key), activeEntryRuling)
	}

	checked, err := admission.ReadTaskGrantChecks(read, pending)
	if err != nil {
		t.Fatal(err)
	}
	pass(checked)
	if len(fenced) != 1 || fenced[0].MoveToActive {
		t.Fatalf("the grant checks sent for %s = %+v, want one check that moves no status: %s", key, fenced, activeEntryRuling)
	}
	assertSlots(t, pool, []record.Slot{pending[0].Slot})
	if started := architectStarts(t, pool, key); started != 1 {
		t.Fatalf("architect starts for %s = %d after its checked grant, want its first turn once: %s", key, started, activeEntryRuling)
	}
	if writes := statusWrites(t, pool, key); writes != 0 {
		t.Fatalf("the started %s queued %d status writes on its grant, want none: %s", key, writes, activeEntryRuling)
	}
	if got := issue(t, pool, key); got.Status != "in_progress" {
		t.Fatalf("the admitted %s = %#v, want its record at in_progress, the status Dispatch shows: %s", key, got, activeEntryRuling)
	}
}

func seedFinishedRoot(t *testing.T, pool *pgxpool.Pool, key string) record.Issue {
	t.Helper()
	finished := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: key, Tree: key, Phase: phase.Done, Generation: 3, Status: "done", DispatchStatus: "done", Rank: "A", HandedOver: true,
		LastDispatchSeq: 1}
	putIssue(t, pool, finished)
	confirmNeverMerged(t, pool, key)
	return finished
}

func TestReleaseAppliesAHeldRunningStatusBeforeUnslottedRepair(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	seedWaiting(t, pool, "LEGION-754", "A")
	waiting := issue(t, pool, "LEGION-754")
	waiting.LastDispatchSeq = 1
	putIssue(t, pool, waiting)

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: waiting.Key, ResolvedRepo: "acme/widgets", Title: waiting.Title, Status: "in_progress", Rank: waiting.Rank, HandedOver: true, LastSeq: 2},
	}, 5, 2, false)
	if got := issue(t, pool, waiting.Key); got.Status != "todo" || got.Phase != phase.Admitted {
		t.Fatalf("held root before release = %#v, want its stored todo admission left untouched", got)
	}
	assertSlots(t, pool, nil)
	if notices := controllerNotices(t, pool); len(notices) != 0 {
		t.Fatalf("controller notices before release = %#v, want none", notices)
	}

	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "held-position-reached", intake.DispatchConsumerPosition{AckFloorStream: 5}, engine, admission); err != nil {
		t.Fatalf("release held position: %v", err)
	}
	got := issue(t, pool, waiting.Key)
	if got.Status != "in_progress" || got.Phase != phase.Done || got.LingerUntil == nil {
		t.Fatalf("held root after release = %#v, want it released from the workflow", got)
	}
	if started := architectStarts(t, pool, waiting.Key); started != 0 {
		t.Fatalf("architect starts after held release = %d, want none", started)
	}
	if notices := controllerNotices(t, pool); len(notices) != 0 {
		t.Fatalf("controller notices after release = %#v, want none: the released root is read from the state", notices)
	}
}

func TestReleasingAnUnslottedRootDropsTheStatusWritesQueuedBeforeIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	seedSlotted(t, pool, "LEGION-RUN", "A")
	seedWaiting(t, pool, "LEGION-753", "B")
	inTx(t, pool, func(tx pgx.Tx) {
		row, err := record.NewOutboxRow("LEGION-753", record.OrdinaryStatusWrite("todo", "backlog", ""), fixedNow)
		if err != nil {
			t.Fatalf("build the queued status write: %v", err)
		}
		if err := record.NewStore().Enqueue(context.Background(), tx, row); err != nil {
			t.Fatalf("queue the status write: %v", err)
		}
	})

	apply(t, pool, admission, "taken", intake.DispatchIssue{Key: "LEGION-753", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress", Title: "LEGION-753", Rank: "B", HandedOver: true}, engine)

	if got := issue(t, pool, "LEGION-753"); got.Phase != phase.Done || got.Status != "in_progress" {
		t.Fatalf("LEGION-753 after the in_progress = %#v, want it out of the workflow", got)
	}
	for _, effect := range effects(t, pool) {
		if _, ok := effect.payload.(record.StatusWrite); ok && effect.issue == "LEGION-753" {
			t.Fatalf("status write %#v still queued for the released root, want it dropped", effect.payload)
		}
	}
}

func TestAnUnknownStatusDoesNotReleaseAnUnslottedRoot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	stranded := record.Issue{Key: "LEGION-UNKNOWN", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "unknown status", Tree: "LEGION-UNKNOWN",
		Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1}
	putIssue(t, pool, stranded)

	apply(t, pool, admission, "unknown-status", intake.DispatchIssue{Key: stranded.Key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "blocked", Title: stranded.Title, Rank: stranded.Rank, HandedOver: true}, engine)

	got := issue(t, pool, stranded.Key)
	if got.Phase != phase.Admitted || got.LingerUntil != nil || got.Status != "blocked" {
		t.Fatalf("unknown-status root = %#v, want it left admitted without a linger", got)
	}
	if notices := controllerNotices(t, pool); len(notices) != 0 {
		t.Fatalf("controller notices = %#v, want none for an unknown status", notices)
	}
}

func controllerNotices(t *testing.T, pool *pgxpool.Pool) []effect {
	t.Helper()
	var got []effect
	for _, row := range effects(t, pool) {
		if row.kind == record.OutboxKindControllerNotice {
			got = append(got, row)
		}
	}
	return got
}

func TestTheBootReadReleasesARootThatHeldNoSlotAndWaitedForNone(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"in_progress", "testing", "needs_review", "retro"} {
		t.Run(status, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 3, slog.New(slog.NewTextHandler(io.Discard, nil)))
			seedSlotted(t, pool, "LEGION-RUN", "A")
			putIssue(t, pool, record.Issue{Key: "LEGION-81", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
				Title: "LEGION-81", Tree: "LEGION-81", Phase: phase.Admitted, Generation: 1, Status: status, DispatchStatus: status, Rank: "B",
				HandedOver: true, LastDispatchSeq: 5})
			putIssue(t, pool, record.Issue{Key: "LEGION-OFF", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-OFF", Tree: "LEGION-OFF",
				Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "C", LastDispatchSeq: 5})
			putIssue(t, pool, record.Issue{Key: "OTHER-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "OTHER", Title: "OTHER-1", Tree: "OTHER-1",
				Phase: phase.Admitted, Generation: 1, Status: status, DispatchStatus: status, Rank: "D", HandedOver: true, LastDispatchSeq: 5})

			reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
				{Key: "LEGION-81", ResolvedRepo: "acme/widgets", Title: "LEGION-81", Status: status, Rank: "B", LastSeq: 5, HandedOver: true},
				{Key: "LEGION-OFF", ResolvedRepo: "acme/widgets", Title: "LEGION-OFF", Status: "todo", Rank: "C", LastSeq: 5},
			}, 1, 1, true)

			if got := issue(t, pool, "LEGION-81"); got.Phase != phase.Done || got.LingerUntil == nil || got.Status != status {
				t.Fatalf("LEGION-81 after the boot read = %#v, want it out of the workflow: phase done, lingering, status %s", got, status)
			}
			if got := issue(t, pool, "LEGION-OFF"); got.Phase != phase.Admitted || got.LingerUntil != nil {
				t.Fatalf("LEGION-OFF after the boot read = %#v, want it left admitted: the label puts it back in the line", got)
			}
			if got := issue(t, pool, "LEGION-RUN"); got.Phase != phase.Admitted || got.Status != "in_progress" {
				t.Fatalf("LEGION-RUN after the boot read = %#v, want it running as it was", got)
			}
			if got := issue(t, pool, "OTHER-1"); got.Phase != phase.Admitted || got.LingerUntil != nil {
				t.Fatalf("OTHER-1 after the boot read = %#v, want another project's root left to its own daemon", got)
			}
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-RUN", Index: 0, AdmittedAt: fixedNow}})
			assertWaiting(t, pool, nil)
			if started := architectStarts(t, pool, "LEGION-81"); started != 0 {
				t.Fatalf("architect starts for LEGION-81 = %d, want none", started)
			}
			if notices := controllerNotices(t, pool); len(notices) != 0 {
				t.Fatalf("controller notices = %#v, want none: the released LEGION-81 is read from the state", notices)
			}
		})
	}
}
