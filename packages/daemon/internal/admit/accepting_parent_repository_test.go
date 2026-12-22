package admit

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAnAcceptingParentReleasesItsSlotWhenItsRunNamesALeftBehindMerge(t *testing.T) {
	t.Parallel()
	spCheckSignOffAcrossRepositories(t, false)
}

func TestAnAcceptingParentKeepsItsSlotWhenItsRunNamesARenamePartner(t *testing.T) {
	t.Parallel()
	spCheckSignOffAcrossRepositories(t, true)
}

func spCheckSignOffAcrossRepositories(t *testing.T, rename bool) {
	t.Helper()
	pool := migratedPool(t)
	admission := pwAdmission(t, 1)
	const parent, child, before, after = "LEGION-200", "LEGION-201", "acme/widgets", "sjawhar/legion"
	if rename {
		admission.engine = workflow.New(record.NewStore(), workflow.Config{
			Project: testProject, Repositories: testRepositories, Steps: admission.engine.GatedSteps(),
			RepositoryRenames: ghrepo.MustRenames(ghrepo.MustRename(before, after)),
		}, nil, workflowtest.Core)
	}
	wait := !rename
	kept := reviewedRoot(t, pool, parent, 0)
	approve(t, pool, admission, parent)
	assertSlots(t, pool, []record.Slot{kept})
	by, generation, entry := rootArchitectsRead(t, pool, parent)
	pwPullRequest(t, pool, parent, record.PullRequestMerged)
	spNameRunPullRequest(t, pool, parent, generation, entry, new(42))
	seedMirrorChild(t, pool, child, "backlog", parent)
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := t.Context(), record.NewStore()
		changed, err := records.CorrectIssueRepository(ctx, tx, parent, after, "main", after, fixedNow)
		if err != nil || !changed {
			t.Fatalf("correct %s from %s to %s: changed %t, %v", parent, before, after, changed, err)
		}
		task := storedTaskID(t, tx, records, parent, generation, entry.Place.Task)
		pr, ran, err := records.PullRequestRowOfLatestRun(ctx, tx, task,
			record.TaskPlace{Kind: entry.Place.Kind, Position: entry.Place.Place})
		if err != nil || !ran || !record.IssueMerged(pr) || pr.Repo != before || pr.Number != 42 {
			t.Fatalf("the run names %+v, ran %t, %v; want the merged pull request %s#42", pr, ran, err, before)
		}
		refusal, _, err := admission.engine.SignOffRefusal(ctx, tx,
			intake.SignOff{Issue: parent, By: by, Generation: generation, Entry: entry})
		if err != nil || (wait && (refusal == nil || refusal.Code != "SIGNOFF_CHILD_OPEN" || !strings.Contains(refusal.Message, child))) ||
			(!wait && refusal != nil) {
			t.Fatalf("sign-off refusal = %+v, %v; want the open child %s to hold it: %t", refusal, err, child, wait)
		}
	})

	tick(t, pool, admission, "judge-accepting-parent-after-repository-correction")

	got := issue(t, pool, parent)
	if slotted := holdsSlot(t, pool, parent); got.Phase != phase.Accepting || slotted == wait || (got.ReleasedForWaitAt != nil) != wait {
		t.Errorf("%s = phase %s, holds a slot %t, release mark %v; want accepting and released for its child: %t",
			parent, got.Phase, slotted, got.ReleasedForWaitAt, wait)
	}
	if blocked, found := pnBlocked(pnState(t, pool, admission), parent); found != wait || (found && !slices.Equal(blocked, []string{child})) {
		t.Errorf("%s has a blocked row: %t, naming %v; want a wait on %s: %t", parent, found, blocked, child, wait)
	}
}

func TestSignOffAndAdmissionUseTheAcceptingRunsPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		pull *int
		wait bool
	}{
		{name: "the run names a different open pull request", pull: new(43), wait: true},
		{name: "the run names no pull request", wait: true},
		{name: "the run names the merged pull request", pull: new(42)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := pwAdmission(t, 1)
			const parent, child = "LEGION-200", "LEGION-201"
			kept := reviewedRoot(t, pool, parent, 0)
			approve(t, pool, admission, parent)
			assertSlots(t, pool, []record.Slot{kept})
			by, generation, entry := rootArchitectsRead(t, pool, parent)
			pwPullRequest(t, pool, parent, record.PullRequestMerged)
			pwPullRequestNumbered(t, pool, parent, 43, record.PullRequestOpen)
			seedMirrorChild(t, pool, child, "backlog", parent)
			spNameRunPullRequest(t, pool, parent, generation, entry, tc.pull)
			inTx(t, pool, func(tx pgx.Tx) {
				ctx := t.Context()
				pr, err := record.NewStore().MergePullRequestRow(ctx, tx, parent)
				if err != nil || !record.IssueMerged(pr) || pr.Number != 42 {
					t.Fatalf("the issue-level pull request = %+v, %v, want merged #42", pr, err)
				}
				refusal, _, err := admission.engine.SignOffRefusal(ctx, tx,
					intake.SignOff{Issue: parent, By: by, Generation: generation, Entry: entry})
				if err != nil || (tc.wait && (refusal == nil || refusal.Code != "SIGNOFF_CHILD_OPEN")) || (!tc.wait && refusal != nil) {
					t.Fatalf("sign-off refusal = %+v, %v, want a child refusal: %t", refusal, err, tc.wait)
				}
			})

			tick(t, pool, admission, "judge-accepting-parent")

			got := issue(t, pool, parent)
			if slotted := holdsSlot(t, pool, parent); slotted == tc.wait || (got.ReleasedForWaitAt != nil) != tc.wait {
				t.Errorf("%s holds a slot: %v, release mark %v; want released for the child: %t", parent, slotted, got.ReleasedForWaitAt, tc.wait)
			}
			if blocked, found := pnBlocked(pnState(t, pool, admission), parent); found != tc.wait || (found && !slices.Equal(blocked, []string{child})) {
				t.Errorf("%s has a blocked row: %v, naming %v; want a wait on %s: %t", parent, found, blocked, child, tc.wait)
			}
		})
	}
}
