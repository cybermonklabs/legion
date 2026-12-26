package admit

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
		state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByDaemon,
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
