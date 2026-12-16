package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// labelRoot is a root handed to Legion that runs in implementing on its slot, its tree open.
const labelRoot = "LEGION-77"

func runningLabelledRoot(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	putIssue(t, pool, record.Issue{
		Key: labelRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "run", Tree: labelRoot,
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 5,
	})
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutSlot(context.Background(), tx, record.Slot{Issue: labelRoot, Index: 0, AdmittedAt: fixedNow}); err != nil {
			t.Fatalf("seed slot: %v", err)
		}
		seedLifecycleTx(t, tx, labelRoot)
	})
}

// labelEvent is a person's Dispatch event of labelRoot at seq showing status, with the legion
// label where labelled.
func labelEvent(seq int64, status string, labelled bool) intake.DispatchIssue {
	var labels []string
	if labelled {
		labels = []string{dispatch.LegionLabel}
	}
	return intake.DispatchIssue{Key: labelRoot, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: status, Title: "run",
		Rank: "A", HandedOver: labelled, Labels: labels, PersonActor: "alice"}
}

// saves is the number of backlog saves queued for labelRoot (record.IssueWorkspaceCheck.Save).
func saves(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2 and (payload->>'save')::boolean`,
		labelRoot, string(record.OutboxKindIssueBundle)).Scan(&n); err != nil {
		t.Fatalf("count the saves of %s: %v", labelRoot, err)
	}
	return n
}

// A boot listing that shows the legion label off a running root, at the status the record holds,
// pauses the root as the label's own event does: the label moved while the daemon was down.
func TestABootListingThatShowsTheLabelOffARunningRootPausesIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	runningLabelledRoot(t, pool)

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: labelRoot, ResolvedRepo: "acme/widgets", Title: "run", Status: "in_progress", Rank: "A", HandedOver: false, LastSeq: 7},
	}, 10, 10, true)

	got := issue(t, pool, labelRoot)
	if got.Backlog == nil || got.HandedOver || got.Status != "in_progress" || got.Phase != phase.Implementing || got.LastDispatchSeq != 7 {
		t.Fatalf("%s after the listing = %#v, want it paused at in_progress and implementing, its label off, at the listing's sequence", labelRoot, got)
	}
	if n := saves(t, pool); n != 1 {
		t.Fatalf("the listing queued %d saves of %s, want one", n, labelRoot)
	}
}

// A boot listing at todo of a root the record shows in_progress is no echo of the daemon's own
// write where it moves the root's legion label: taken off, the root is paused at the todo with its
// label off, so its save cannot bring it back; put back on a root the label's removal paused and
// saved, the root carries its label again and its pause returns.
func TestABootListingAtTodoRecordsTheLabelItMoves(t *testing.T) {
	t.Parallel()
	listed := func(seq int64, labelled bool) []dispatch.IssueSummary {
		return []dispatch.IssueSummary{{Key: labelRoot, ResolvedRepo: "acme/widgets", Title: "run", Status: "todo", Rank: "A", HandedOver: labelled, LastSeq: seq}}
	}
	t.Run("the label taken off", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		runningLabelledRoot(t, pool)
		reconcileWithPosition(t, pool, admission, listed(7, false), 10, 10, true)
		if got := issue(t, pool, labelRoot); got.Backlog == nil || got.HandedOver || got.Status != "todo" || got.LastDispatchSeq != 7 {
			t.Fatalf("%s after the listing = %#v, want it paused at todo, its label off, at the listing's sequence", labelRoot, got)
		}
	})
	t.Run("the label put back", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		runningLabelledRoot(t, pool)
		apply(t, pool, admission, "label-off", labelEvent(6, "in_progress", false), admission.engine)
		if _, err := pool.Exec(context.Background(), `update issues set backlog_saved_at = now() where key = $1`, labelRoot); err != nil {
			t.Fatal(err)
		}
		reconcileWithPosition(t, pool, admission, listed(8, true), 10, 10, true)
		if got := issue(t, pool, labelRoot); !got.HandedOver || got.LastDispatchSeq != 8 || (got.Backlog != nil && !got.ReturnsFromBacklog()) {
			t.Fatalf("%s after the listing = %#v, want its label back at the listing's sequence and its pause returning or resumed", labelRoot, got)
		}
	})
}

// Before its save succeeds, a pause the label's removal made stands through a todo while the label
// is still off, since only the label hands the root back; the label put back then ends it, as a
// todo ends a backlog's pause before its save: nothing of the root stopped.
func TestOnlyTheLabelEndsThePauseItsRemovalMade(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	runningLabelledRoot(t, pool)

	apply(t, pool, admission, "label-off", labelEvent(6, "in_progress", false), admission.engine)
	if got := issue(t, pool, labelRoot); got.Backlog == nil || got.HandedOver {
		t.Fatalf("%s after its label came off = %#v, want it paused with the label off", labelRoot, got)
	}
	apply(t, pool, admission, "todo-label-off", labelEvent(7, "todo", false), admission.engine)
	if got := issue(t, pool, labelRoot); got.Backlog == nil || got.Status != "todo" {
		t.Fatalf("%s after a todo with the label off = %#v, want its pause standing at todo", labelRoot, got)
	}
	apply(t, pool, admission, "label-back", labelEvent(8, "todo", true), admission.engine)
	if got := issue(t, pool, labelRoot); got.Backlog != nil || !got.HandedOver {
		t.Fatalf("%s after its label came back = %#v, want its pause ended and the label on", labelRoot, got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: labelRoot, Index: 0, AdmittedAt: fixedNow}})
}

// A root whose run started and then gave its slot back while it waits on another issue
// (record.Issue.ReleasedForWaitAt), its architect still at work, is paused when its label comes
// off, as one that holds its slot is: its run started though it holds no row and stood in no
// phase of its run (reviewer finding 1 of INFRA-3570's label lane).
func TestTheLabelTakenOffARootReleasedForAWaitPausesIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	putIssue(t, pool, record.Issue{
		Key: labelRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "run", Tree: labelRoot,
		Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 5,
	})
	inTx(t, pool, func(tx pgx.Tx) { seedLifecycleTx(t, tx, labelRoot) })
	// The mark is ReleaseSlotForWait's alone (PutStanding keeps the stored value), so it is set as
	// that release sets it.
	if _, err := pool.Exec(context.Background(), `update issues set released_for_wait_at = $2 where key = $1`, labelRoot, fixedNow.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}

	apply(t, pool, admission, "label-off", labelEvent(6, "in_progress", false), admission.engine)
	if got := issue(t, pool, labelRoot); got.Backlog == nil || got.HandedOver {
		t.Fatalf("%s after its label came off = %#v, want it paused with the label off", labelRoot, got)
	}
	if n := saves(t, pool); n != 1 {
		t.Fatalf("the label's removal queued %d saves of %s, want one", n, labelRoot)
	}
}

// A root that waits on a person and loses its legion label is paused as a move to backlog pauses
// it (Main's ruling on INFRA-3570 design row 31: one rule), not taken out of the workflow. A
// person's answer while the label is off — an approval that opens its gate, or an answer of its
// ask — resumes nothing; the label put back brings the root back by that answer: the pause ends
// and the architect starts once, on the slot the root kept.
func TestTheLabelTakenOffARootThatWaitsOnAPersonPausesItAndTheLabelBackResumesItsAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		awaiting record.Awaiting
		answer   func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
	}{
		{name: "an approval opens its gate", awaiting: record.Awaiting{GateVersion: 3, Artifact: "artifact-root"},
			answer: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "approved-gate",
					intake.DispatchArtifact{Key: labelRoot, ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved, Version: 3, Actor: alice}, admission.engine, admission); err != nil {
					t.Fatalf("approve gate: %v", err)
				}
			}},
		{name: "a person answers its ask", awaiting: record.Awaiting{Ask: "ask-77", Since: record.EventMark{Seq: 5}},
			answer: func(t *testing.T, pool *pgxpool.Pool, _ *Admission) {
				if _, err := pool.Exec(context.Background(), `update issues set awaiting_answered_at = now(), awaiting_answered_by = 'ask' where key = $1`, labelRoot); err != nil {
					t.Fatal(err)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			root := record.Issue{
				Key: labelRoot, Tree: labelRoot, Project: testProject, Title: "run", Phase: phase.AwaitingPerson,
				Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				LastDispatchSeq: 5, Awaiting: &tc.awaiting,
			}
			putIssue(t, pool, root)
			seedLifecycle(t, pool, root.Key)
			takeSlot(t, pool, root.Key)
			inTx(t, pool, func(tx pgx.Tx) {
				if err := record.NewStore().PutGate(context.Background(), tx, record.DesignGate{Issue: root.Key, ArtifactID: "artifact-root", LatestVersion: 3}); err != nil {
					t.Fatalf("seed closed gate: %v", err)
				}
			})

			apply(t, pool, admission, "label-off", labelEvent(6, "in_progress", false), admission.engine)
			if got := issue(t, pool, labelRoot); got.Backlog == nil || got.Status != "in_progress" || got.Phase != phase.AwaitingPerson {
				t.Fatalf("%s after its label came off = phase %s, status %s, pause %+v; want it paused, still waiting on its person at in_progress", labelRoot, got.Phase, got.Status, got.Backlog)
			}
			if n := saves(t, pool); n != 1 {
				t.Fatalf("the label's removal queued %d saves of %s, want one", n, labelRoot)
			}
			if _, err := pool.Exec(context.Background(), `update issues set backlog_saved_at = now() where key = $1`, labelRoot); err != nil {
				t.Fatal(err)
			}

			tc.answer(t, pool, admission)
			apply(t, pool, admission, "pass-label-off", labelEvent(7, "in_progress", false), admission.engine)
			if got := issue(t, pool, labelRoot); got.Backlog == nil || got.Phase != phase.AwaitingPerson {
				t.Fatalf("%s after an answer with its label off = phase %s, pause %+v; want it still paused, nothing resumed", labelRoot, got.Phase, got.Backlog)
			}

			apply(t, pool, admission, "label-back", labelEvent(8, "in_progress", true), admission.engine)
			got := issue(t, pool, labelRoot)
			if got.Backlog != nil || got.Awaiting != nil || got.Phase == phase.AwaitingPerson || !got.HandedOver {
				t.Fatalf("%s after its label came back = phase %s, pause %+v, awaiting %+v; want its pause ended and its answer resumed", labelRoot, got.Phase, got.Backlog, got.Awaiting)
			}
			starts := 0
			for _, effect := range effects(t, pool) {
				if payload, ok := effect.payload.(record.SuperviseRequest); ok && effect.issue == labelRoot && payload.Op == "start" && payload.Role == claim.RoleArchitect {
					starts++
				}
			}
			if starts != 1 {
				t.Fatalf("%s's return queued %d architect starts, want one", labelRoot, starts)
			}
		})
	}
}

// Rule 2 of INFRA-6532's tree model, as the store reads it (record.Issue.AncestorStopped): an
// issue is stopped by any recorded ancestor, of its own project or another, that is held (triage,
// backlog, icebox) or is a root whose legion label is off, and by no closed one: 6 under the done
// 5 of another project runs (design point 6).
func TestAnIssueIsStoppedByAHeldOrUnlabelledAncestorOfAnyProjectAndNeverByAClosedOne(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	put := func(key, parent, project, status string, handed bool) {
		t.Helper()
		issue := record.Issue{Key: key, Tree: key, Project: project, Title: key, Phase: phase.Implementing, Generation: 1, Status: status,
			Rank: "A", HandedOver: handed, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", LastDispatchSeq: 1}
		if parent != "" {
			issue.Parent = &parent
		}
		putIssue(t, pool, issue)
	}
	put("OTHER-5", "", "OTHER", "done", true)
	put("LEGION-6", "OTHER-5", testProject, "in_progress", true)
	put("OTHER-7", "", "OTHER", "backlog", true)
	put("LEGION-8", "OTHER-7", testProject, "in_progress", true)
	put("LEGION-9", "", testProject, "in_progress", false)
	put("LEGION-10", "LEGION-9", testProject, "in_progress", true)
	put("OTHER-11", "", "OTHER", "icebox", true)
	put("OTHER-12", "OTHER-11", "OTHER", "done", true)
	put("LEGION-13", "OTHER-12", testProject, "todo", true)
	for key, want := range map[string]bool{"LEGION-6": false, "LEGION-8": true, "LEGION-10": true, "LEGION-13": true, "OTHER-12": true, "OTHER-5": false} {
		if got := issue(t, pool, key).AncestorStopped; got != want {
			t.Errorf("%s AncestorStopped = %t, want %t", key, got, want)
		}
	}
}

// The chain verdict is a cache of rule 2 over Dispatch's ancestor_states with the projects the
// deployment runs, which change only at a start: the boot listing writes it again for each issue it
// lists, whatever else the listing leaves (here a todo echo of the running root, which writes
// nothing else). A root under an unlabelled SAMI-1 epic runs while the deployment does not run SAMI;
// a start whose `projects` names SAMI reads the epic's missing label and stops the root, and a start
// that drops SAMI again runs it.
func TestABootAfterAProjectsChangeRewritesEachIssuesChainVerdict(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	runningLabelledRoot(t, pool)
	listed := []dispatch.IssueSummary{{Key: labelRoot, ResolvedRepo: "acme/widgets", Title: "run", Status: "todo", Rank: "A", HandedOver: true,
		LastSeq: 5, Parent: new("SAMI-1"), AncestorStates: []dispatch.AncestorState{{Key: "SAMI-1", Project: "SAMI"}}}}
	boot := func(runs ...string) bool {
		t.Helper()
		engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, RunProjects: runs, Repositories: testRepositories,
			Clock: func() time.Time { return fixedNow }}, nil)
		admission := New(record.NewStore(), engine, 1, testProject, nil)
		admission.now = func() time.Time { return fixedNow }
		reconcileWithPosition(t, pool, admission, listed, 10, 10, true)
		return issue(t, pool, labelRoot).AncestorStopped
	}
	if boot(testProject) {
		t.Fatalf("%s under an unlabelled epic of a project the deployment does not run is stopped, want it running", labelRoot)
	}
	if !boot(testProject, "SAMI") {
		t.Fatalf("after a start that runs SAMI, %s under SAMI-1's missing label is not stopped", labelRoot)
	}
	if boot(testProject) {
		t.Fatalf("after a start that drops SAMI again, %s is still stopped", labelRoot)
	}
}
