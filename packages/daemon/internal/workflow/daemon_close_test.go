package workflow

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestDispatchsCloseOfTheDaemonsOwnRequestIsNoPersonsClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		seed func(rig *waitRig)
	}{
		{name: "an issue in verifying", seed: func(rig *waitRig) {
			rig.seedRoot(phase.Merging, "retro")
			rig.mergeRoot()
			rig.stands(waitRoot, phase.Verifying, "testing")
		}},
		{name: "an issue on its next change", seed: func(rig *waitRig) {
			seedAt(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
				Title: "root", Phase: phase.Implementing, Generation: waitGeneration, NextChange: waitGeneration, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Implementing)
			seedTreeLifecycle(t, rig.pool, waitRoot)
			if issue := rig.issue(waitRoot); !record.OnNextChange(issue) {
				t.Fatalf("%s at generation %d with next change %d is not on its next change, so this case decides nothing", waitRoot, issue.Generation, issue.NextChange)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			tc.seed(rig)
			defect := rig.seedDefect(waitRoot, "The widget breaks on an empty input.")
			if result := rig.fact(intake.CloseRoot{Issue: waitRoot, Reason: "the human decided the issue needs no more work"}); result.Refusal != nil {
				t.Fatalf("close_root refused: %+v; want the close request queued", result.Refusal)
			}
			closeAskedThenClosed(t, rig.pool, func(_ string, fact intake.Fact) intake.Result { return rig.fact(fact) }, waitRoot)

			if issue := rig.issue(waitRoot); record.InWorkflow(issue) || issue.Status != record.DoneStatus {
				t.Fatalf("after Dispatch's close %s stands at %s with status %s in the workflow %t, want it out of the workflow at done",
					waitRoot, issue.Phase, issue.Status, record.InWorkflow(issue))
			}
			for _, body := range messageBodies(t, rig.pool) {
				if strings.Contains(body, "A person closed") {
					t.Fatalf("the daemon queued the comment %q on its own close, want no person's close told", body)
				}
			}
			var open []int64
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				defects, err := record.NewStore().OpenDefects(t.Context(), tx, waitRoot)
				for _, d := range defects {
					open = append(open, d.ID)
				}
				return err
			})
			if !slices.Contains(open, defect) {
				t.Fatalf("open defects of %s after the daemon's own close = %v, want defect %d still open: no person withdrew it", waitRoot, open, defect)
			}
		})
	}
}

func TestDispatchsCloseOfALingeringMemberThatClosedOnItsChecksTellsAndStopsNothingMore(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	until := rig.now.Add(time.Hour)
	seedAt(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: "root", Phase: phase.Done, Generation: waitGeneration, Status: "done", DispatchStatus: "done", Rank: "U", LingerUntil: &until, LastDispatchSeq: 1}, phase.Done)
	rig.seedChild(waitChild, phase.Merging, "retro")
	rig.mergeChild()
	rig.stands(waitChild, phase.Verifying, "testing")
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
	closedOnChecks(t, rig, waitChild)
	notices := len(noticesOfKind(t, rig.pool, waitChild, "child-closed"))
	if notices != 1 {
		t.Fatalf("child-closed notices at the close on its checks = %d, want one", notices)
	}
	suspensions := len(issueSuspensions(t, rig.pool, waitChild))
	closes := superviseRequests(t, rig.pool, "issue_close")
	stops := superviseRequests(t, rig.pool, "suspend")

	rig.dispatchCloses(waitChild)

	if got := len(noticesOfKind(t, rig.pool, waitChild, "child-closed")); got != notices {
		t.Fatalf("child-closed notices after Dispatch's close = %d, want still the one its close on its checks sent", got)
	}
	if got := len(issueSuspensions(t, rig.pool, waitChild)); got != suspensions {
		t.Fatalf("pod suspensions of %s after Dispatch's close = %d, want still the %d it had: the lingering tree keeps its pod", waitChild, got, suspensions)
	}
	for op, before := range map[string]map[string]int{"issue_close": closes, "suspend": stops} {
		if after := superviseRequests(t, rig.pool, op); !maps.Equal(after, before) {
			t.Fatalf("%s rows after Dispatch's close = %v, want still %v", op, after, before)
		}
	}
	rig.stands(waitChild, phase.Done, record.DoneStatus)
	if got := rig.issue(waitChild).DispatchStatus; got != record.DoneStatus {
		t.Fatalf("%s records Dispatch's status %q after Dispatch's close, want done", waitChild, got)
	}
}

func TestDispatchsCloseOfAMemberThatClosedBeforeItsTreeLingeredStillEndsItsRun(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Merging, "retro")
	seedArchitectClaim(t, rig.pool, waitRoot)
	var run int64
	if err := rig.pool.QueryRow(t.Context(), `insert into flow_runs (project, issue, began_at, began_by)
		values ('LEGION', $1, $2, 'admission') returning id`, waitChild, rig.now.Add(-time.Hour)).Scan(&run); err != nil {
		t.Fatalf("seed the run of %s: %v", waitChild, err)
	}
	rig.mergeChild()
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
	onItsChecks := rig.issue(waitChild)
	if onItsChecks.Phase != phase.Done || onItsChecks.ClosedOnChecksAt == nil || onItsChecks.Status == record.DoneStatus {
		t.Fatalf("%s stands at %s with status %s, closed on its checks at %v; want it closed on its checks with Dispatch's close still to come",
			waitChild, onItsChecks.Phase, onItsChecks.Status, onItsChecks.ClosedOnChecksAt)
	}
	if got := len(noticesOfKind(t, rig.pool, waitChild, "child-closed")); got != 0 {
		t.Fatalf("child-closed notices of %s at its close on its checks = %d, want none: its tree lingers at no point there", waitChild, got)
	}

	until := rig.now.Add(time.Hour)
	if _, err := rig.pool.Exec(t.Context(), `update issues set phase = 'done', status = 'done', dispatch_status = 'done', linger_until = $2
		where key = $1`, waitRoot, until); err != nil {
		t.Fatalf("close the root of %s into its linger: %v", waitChild, err)
	}
	if !rig.treeLingers() {
		t.Fatalf("the tree of %s does not linger, so this case decides nothing", waitChild)
	}
	rig.dispatchCloses(waitChild)

	if got := len(noticesOfKind(t, rig.pool, waitChild, "child-closed")); got != 1 {
		t.Fatalf("child-closed notices after Dispatch's close of %s = %d, want the one its leave sends: no lingering close ran for it", waitChild, got)
	}
	var ended bool
	if err := rig.pool.QueryRow(t.Context(), "select ended_at is not null from flow_runs where id = $1", run).Scan(&ended); err != nil || !ended {
		t.Fatalf("the run of %s after Dispatch's close is ended %t, %v; want it ended", waitChild, ended, err)
	}
	if got := superviseRequests(t, rig.pool, "issue_close"); got[waitChild+"/architect"] == 0 {
		t.Fatalf("issue_close rows after Dispatch's close of %s = %v, want one for its architect", waitChild, got)
	}
}

func TestDispatchsCloseOfTheDaemonsOwnRequestClosesTheStoredWait(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.stands(waitRoot, phase.Verifying, "testing")
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	waiting, err := record.CloseWaitDocument(rig.issue(waitRoot))
	if err != nil {
		t.Fatalf("read close-wait.md of %s: %v", waitRoot, err)
	}
	if !strings.Contains(waiting, "c-after") {
		t.Fatalf("close-wait.md of %s before its close = %q, want it naming the check its close waits for", waitRoot, waiting)
	}

	if result := rig.fact(intake.CloseRoot{Issue: waitRoot, Reason: "the human decided the issue needs no more work"}); result.Refusal != nil {
		t.Fatalf("close_root refused: %+v; want the close request queued", result.Refusal)
	}
	closeAskedThenClosed(t, rig.pool, func(_ string, fact intake.Fact) intake.Result { return rig.fact(fact) }, waitRoot)

	if stored := rig.stored(waitRoot); stored.Closed == nil {
		t.Fatalf("the stored wait of %s after Dispatch's close = %+v, want it closed", waitRoot, stored)
	}
	closed, err := record.CloseWaitDocument(rig.issue(waitRoot))
	if err != nil {
		t.Fatalf("read close-wait.md of %s: %v", waitRoot, err)
	}
	if strings.Contains(closed, "c-after") || !strings.Contains(closed, "Nothing holds it now.") {
		t.Fatalf("close-wait.md of %s after Dispatch's close = %q, want it holding nothing", waitRoot, closed)
	}
	if rows := issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindCloseWaitPublish)); len(rows) == 0 {
		t.Fatalf("close-wait publications of %s after Dispatch's close = %d, want the one that writes the closed document", waitRoot, len(rows))
	}
}

func TestAStatusWriteDropsOnlyTheQueuedRowsItSupersedes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, seeded, status string
		want                 []record.StatusRowKind
	}{
		{name: "a close request", seeded: "retro", status: record.DoneStatus,
			want: []record.StatusRowKind{record.PersonHandoverStatusRow, record.HandOverStatusRow, record.CloseStatusRow}},
		{name: "a start", seeded: "todo", status: PhaseStatus(phase.Implementing),
			want: []record.StatusRowKind{record.PersonHandoverStatusRow, record.HandOverStatusRow, record.OrdinaryStatusRow}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Merging, tc.seeded)
			issue := rig.issue(waitRoot)
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				for _, queued := range []record.StatusWrite{
					record.OrdinaryStatusWrite("testing", tc.seeded, ""),
					record.PersonHandoverStatusWrite("todo", tc.seeded),
					record.HandOverStatusWrite("todo", tc.seeded, waitRoot, waitGeneration),
				} {
					if err := rig.engine.enqueue(t.Context(), tx, waitRoot, queued); err != nil {
						return err
					}
				}
				return rig.engine.status(t.Context(), tx, issue, tc.status, "the work ended")
			})
			var kinds []record.StatusRowKind
			for _, write := range statusWrites(t, rig.pool, waitRoot) {
				kinds = append(kinds, write.Kind)
			}
			if !slices.Equal(kinds, tc.want) {
				t.Fatalf("the status rows of %s after %s = %v, want %v: a write drops only the rows of the kinds it supersedes",
					waitRoot, tc.name, kinds, tc.want)
			}
		})
	}
}

func (r *waitRig) treeLingers() bool {
	r.t.Helper()
	var lingers bool
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		var err error
		lingers, err = record.TreeLingers(r.t.Context(), record.NewStore(), tx, waitRoot)
		return err
	})
	return lingers
}
