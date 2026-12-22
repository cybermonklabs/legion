package workflow

import (
	"context"
	"fmt"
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
)

// M merges and waits at its merge's gate for X; X's report moves M into its merge, the outbox runs
// its merger's start, and the merger calls handoff_complete at the head of M's own pull request #45,
// as its role does before it merges (prompts/roles/merger.md, step 2): M stands at its merge, its
// merger's row completed, its run open. Then GitHub's close of #45 arrives.
//
//   - A close made before the run began: a person closed #45 on GitHub
//     before this run started, the daemon missed that event, and a new generation's clear kept the
//     row, which is open (record.Postgres.clearGeneration deletes only the rows that are not open).
//     The run starting after the close is seeded: the issue's run starts at stepClock and the close
//     is dated an hour before. The guard on the own pull request of a task at its merge
//     (earlierRunChange) keeps the row and handles the close as a close.
//   - A timely close: the close is dated after the run's start, and the daemon sees it then.
//
// Either way the close is a close: the record keeps #45, closed, and the architect is told
// (pr-closed-others-open, since X's #44 is still open), with no merger start.
func TestAMergeTaskWhoseOwnPullRequestClosesHasANextMove(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		closeAt time.Duration
	}{
		{name: "a close made before the run began, seen late", closeAt: -time.Hour},
		{name: "a timely close", closeAt: time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, own, apply := closedPullMergerReported(t)
			startsBefore := len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m"))
			outboxBefore := closedPullOutboxTop(t, f.pool, f.issue.Key)
			made := stepClock.Add(tc.closeAt)
			mustTake(t, "the close of M's own pull request", apply("closed-45", intake.PullRequestClosed{Repo: own.Repo, Number: own.Number,
				HeadSHA: own.HeadSHA, UpdatedAt: made, ClosedAt: made}))
			row, held := pullRequestsOf(t, f.pool, f.issue.Key)[own.Number]
			m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
			at := issueAt(t, f.pool, f.issue.Key)
			completed := closedPullMergerCompleted(t, f.pool, f.issue.Key)
			starts := len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m")) - startsBefore
			rows := closedPullOutboxSince(t, f.pool, f.issue.Key, outboxBefore)
			notices, told := 0, 0
			for _, row := range rows {
				if row.kind == string(record.OutboxKindNotice) {
					notices++
					if strings.Contains(row.payload, "pr-closed-others-open") {
						told++
					}
				}
				t.Logf("outbox row queued by the close: %s %.300s", row.kind, row.payload)
			}
			t.Logf("after the close: #%d held %t (state %q); issue in %s; M = state %s, place %+v, wait %q; merger row completed %t; merger starts queued %d; notices %d, pr-closed-others-open %d",
				own.Number, held, row.State, at, m.State, m.Place, m.StepWait, completed, starts, notices, told)
			if !held || row.State != record.PullRequestClosed {
				t.Errorf("after the close the record holds #%d %t, state %q; want it held closed: the own pull request of a task standing at its merge is never cleared",
					own.Number, held, row.State)
			}
			if m.State == record.TaskRunning && m.Place.Kind == record.PlaceMerge && m.StepWait == record.StepWaitNone &&
				completed && starts == 0 && notices == 0 {
				t.Fatalf("M stands at its merge with its merger's row completed and nothing owed: no notice, no merger start, no turn (#%d held %t)",
					own.Number, held)
			}
			if told != 1 || starts != 0 {
				t.Fatalf("the close queued %d pr-closed-others-open notices and %d merger starts; want the architect told once and no merger start",
					told, starts)
			}
		})
	}
}

// The same M at its merge, its merger's row completed, and then GitHub's merge of #45 into the
// issue's base arrives:
//
//   - A merge made before the run began, seen late: GitHub merged #45 an hour before the run's start
//     and the daemon missed that event, so the row stayed open. The guard on the own pull request of
//     a task at its merge (earlierRunChange) keeps the row and takes the merge.
//   - A timely merge, dated after the run's start.
//
// Either way the merge is a merge: the record holds #45 merged and M's merge is taken, so M no
// longer stands at its merge.
func TestAMergeTaskWhoseOwnPullRequestMergesTakesTheMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		mergeAt time.Duration
	}{
		{name: "a merge made before the run began, seen late", mergeAt: -time.Hour},
		{name: "a timely merge", mergeAt: time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, own, apply := closedPullMergerReported(t)
			made := stepClock.Add(tc.mergeAt)
			mustTake(t, "the merge of M's own pull request", apply("merged-45", intake.PullRequestMerged{Repo: own.Repo, Number: own.Number,
				MergeSHA: "merge-45", HeadSHA: own.HeadSHA, Base: own.Base, MergedAt: made}))
			row, held := pullRequestsOf(t, f.pool, f.issue.Key)[own.Number]
			m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
			at := issueAt(t, f.pool, f.issue.Key)
			t.Logf("after the merge: #%d held %t (state %q); issue in %s; M = state %s, place %+v, wait %q",
				own.Number, held, row.State, at, m.State, m.Place, m.StepWait)
			if !held || row.State != record.PullRequestMerged {
				t.Errorf("after the merge the record holds #%d %t, state %q; want it held merged: the own pull request of a task standing at its merge is never cleared",
					own.Number, held, row.State)
			}
			if m.Place.Kind == record.PlaceMerge && (m.State == record.TaskRunning || m.State == record.TaskHeld) {
				t.Fatalf("M still stands at its merge (state %s, wait %q, issue in %s): the merge of its own pull request is not taken",
					m.State, m.StepWait, at)
			}
		})
	}
}

// A read of the issue's link to the own pull request of a task at its merge finds it closed an hour
// before the run began, while the record holds it open: the row stays closed, one branch read is
// queued, and the read's end tells the architect pr-closed-unmerged (earlierRunCause's atMerge).
func TestALinkReadOfACloseBeforeTheRunAtTheMergeIsTheTasksClose(t *testing.T) {
	t.Parallel()
	const child, root = "LEGION-209", "LEGION-208"
	own := intake.PullRequestLink{Repo: "sjawhar/legion", Number: 43}
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, child, root, phase.Admitted, own.Number)
	r.runTo(t, child, phase.Merging)
	generation := issueRecord(t, r.pool, child).Generation
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		return record.NewStore().MarkRunStarted(t.Context(), tx, child, generation, root, retroOpened, false)
	})
	r.at(10 * time.Minute)
	r.seq++
	mustSpend(t, "the link of #43", r.apply("links-209", linkEvent(t, r.pool, child, root, r.seq, own)))
	read := linkRead(child, own.Repo, own.Number, record.PullRequestClosed, "legion/"+child)
	made := retroOpened.Add(-time.Hour)
	read.HeadSHA, read.ClosedAt, read.UpdatedAt = retroHead(own.Number), made, made
	r.at(15 * time.Minute)
	mustSpend(t, "the read of #43's link", r.apply("read-43-closed", read))
	pr := storedPullRequest(t, r.pool, own.Repo, own.Number)
	if reads := issueOutboxOf(t, r.pool, child, string(record.OutboxKindPullRequestBranchRead)); pr == nil || pr.State != record.PullRequestClosed || len(reads) != 1 {
		t.Fatalf("after the read the record holds %+v with %d branch reads; want #43 kept closed and one branch read", pr, len(reads))
	}
	mustSpend(t, "the end of the branch read", r.apply("branch-read-43", intake.PullRequestBranchReadDone{Issue: child,
		Generation: generation, Repo: own.Repo, Number: own.Number}))
	if told := noticesOf(t, r.pool, child, "pr-closed-unmerged"); len(told) != 1 || !strings.Contains(told[0].Reason, "sjawhar/legion#43") {
		t.Fatalf("the branch read's end told pr-closed-unmerged %+v, want one that names sjawhar/legion#43", told)
	}
	stillOpen(t, r.pool, child, phase.Merging, "the branch read's end")
}

// A late merge of the own pull request of a task at its merge is taken, and it opens its own
// production check alongside the check of a linked pull request that merged in the run: the merges
// of the run count the own row where it merged as its task's own (mergesOfRun's MergedAsOwn),
// whatever its date. Control: the same own merge made in the run opens both checks too.
func TestALateOwnMergeAndALinkedMergeEachOpenAProductionCheck(t *testing.T) {
	t.Parallel()
	const child, root = "LEGION-209", "LEGION-208"
	own := intake.PullRequestLink{Repo: "sjawhar/legion", Number: 43}
	holder := intake.PullRequestLink{Repo: deployLink.Repo, Number: 7000}
	for _, tc := range []struct {
		name  string
		ownAt time.Duration
	}{
		{"the own merge made in the run (control)", 20 * time.Minute},
		{"the own merge made an hour before the run began, seen late", -time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, child, root, phase.Admitted, own.Number)
			r.runTo(t, child, phase.Merging)
			generation := issueRecord(t, r.pool, child).Generation
			seedRecord(t, r.pool, func(tx pgx.Tx) error {
				return record.NewStore().MarkRunStarted(t.Context(), tx, child, generation, root, retroOpened, false)
			})
			r.at(10 * time.Minute)
			r.seq++
			mustSpend(t, "the link of #7000", r.apply("links-209", linkEvent(t, r.pool, child, root, r.seq, holder)))
			mustSpend(t, "the read of #7000", r.apply("read-7000", linkRead(child, holder.Repo, holder.Number, record.PullRequestOpen, "fix/7000")))
			mustSpend(t, "the merge of #43", r.apply("merged-43", intake.PullRequestMerged{Repo: own.Repo, Number: own.Number,
				MergeSHA: "merge-43", HeadSHA: retroHead(own.Number), MergedAt: retroOpened.Add(tc.ownAt)}))
			if pr := storedPullRequest(t, r.pool, own.Repo, own.Number); pr == nil || pr.State != record.PullRequestMerged || !pr.MergedAsOwn {
				t.Fatalf("premise: after the merge of #43 the record holds %+v, want it merged as the task's own", pr)
			}
			stillOpen(t, r.pool, child, phase.Merging, "the merge of #43 while #7000 holds the close")
			r.at(30 * time.Minute)
			mustSpend(t, "the merge of #7000", r.apply("merged-7000", intake.PullRequestMerged{Repo: holder.Repo, Number: holder.Number,
				MergeSHA: "merge-7000", HeadSHA: "head-7000", MergedAt: retroOpened.Add(30 * time.Minute)}))
			if got := issueAt(t, r.pool, child); got != phase.Verifying {
				t.Fatalf("after both merges %s stands in %s, want verifying", child, got)
			}
			readTheChecks(t, r.pool, r.apply, child)
			checkOfEachMerge(t, r.pool, child, "the read of the checks after both merges",
				record.Merge{Repo: own.Repo, Number: own.Number, SHA: "merge-43"},
				record.Merge{Repo: holder.Repo, Number: holder.Number, SHA: "merge-7000"})
		})
	}
}

// A late merge of the own pull request of a task at its merge, with no other merge of the set,
// moves the member to verifying and opens exactly one check, of the own merge: a merged own row
// whose merged_at is before the run's start is the run's one merge, as the snapshot's merge is on
// main (heldSnapshotMerge).
func TestALateOwnMergeWithNoOtherMergeOpensOneCheck(t *testing.T) {
	t.Parallel()
	const child, root = "LEGION-209", "LEGION-208"
	own := intake.PullRequestLink{Repo: "sjawhar/legion", Number: 43}
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, child, root, phase.Admitted, own.Number)
	r.runTo(t, child, phase.Merging)
	generation := issueRecord(t, r.pool, child).Generation
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		return record.NewStore().MarkRunStarted(t.Context(), tx, child, generation, root, retroOpened, false)
	})
	r.at(10 * time.Minute)
	mustSpend(t, "the merge of #43 an hour before the run", r.apply("merged-43", intake.PullRequestMerged{Repo: own.Repo, Number: own.Number,
		MergeSHA: "merge-43", HeadSHA: retroHead(own.Number), MergedAt: retroOpened.Add(-time.Hour)}))
	if got := issueAt(t, r.pool, child); got != phase.Verifying {
		t.Fatalf("after the own merge %s stands in %s, want verifying", child, got)
	}
	readTheChecks(t, r.pool, r.apply, child)
	checkOfEachMerge(t, r.pool, child, "the read of the checks after the own merge",
		record.Merge{Repo: own.Repo, Number: own.Number, SHA: "merge-43"})
}

// A merged own row as a release before this one wrote it and the migration flagged it
// merged_as_own, its merge made before the run began and the issue's merge snapshot naming it: the
// row heldSnapshotMerge reads. The leave reads it as the run's one merge where no other merge of
// the set counts, as on main (heldSnapshotMerge), and beside a linked merge made in the run where
// one does, each the merge of a check of its own (mergesOfRun's MergedAsOwn).
func TestABackfilledOwnMergeFromBeforeTheRunIsAMergeOfTheLeave(t *testing.T) {
	t.Parallel()
	const child, root = "LEGION-209", "LEGION-208"
	own := intake.PullRequestLink{Repo: "sjawhar/legion", Number: 43}
	linked := intake.PullRequestLink{Repo: deployLink.Repo, Number: 7000}
	before := retroOpened.Add(-time.Hour)
	for _, tc := range []struct {
		name   string
		linked bool
		want   []string
	}{
		{"no other merge of the set counts", false, []string{prName(own.Repo, own.Number)}},
		{"a linked merge made in the run counts", true, []string{prName(own.Repo, own.Number), prName(linked.Repo, linked.Number)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, child, root, phase.Admitted, own.Number)
			r.runTo(t, child, phase.Merging)
			generation := issueRecord(t, r.pool, child).Generation
			seedRecord(t, r.pool, func(tx pgx.Tx) error {
				return record.NewStore().MarkRunStarted(t.Context(), tx, child, generation, root, retroOpened, false)
			})
			if tc.linked {
				r.at(10 * time.Minute)
				r.seq++
				mustSpend(t, "the link of #7000", r.apply("links-209", linkEvent(t, r.pool, child, root, r.seq, linked)))
				read := linkRead(child, linked.Repo, linked.Number, record.PullRequestMerged, "fix/7000")
				read.MergedAt, read.UpdatedAt = retroOpened.Add(30*time.Minute), retroOpened.Add(30*time.Minute)
				mustSpend(t, "the read of #7000 merged in the run", r.apply("read-7000", read))
				if pr := storedPullRequest(t, r.pool, linked.Repo, linked.Number); pr == nil || pr.State != record.PullRequestMerged {
					t.Fatalf("premise: after its read #7000 is %+v, want it merged", pr)
				}
			}
			seedRecord(t, r.pool, func(tx pgx.Tx) error {
				tag, err := tx.Exec(t.Context(), `update pull_requests set state = 'merged', merge_sha = 'merge-43', merged_at = $3,
					merged_into_issue_base = false, merged_as_own = true where issue = $1 and number = $2`, child, own.Number, before)
				if err != nil {
					return err
				}
				if tag.RowsAffected() != 1 {
					return fmt.Errorf("the merge of #43 wrote %d rows, want 1", tag.RowsAffected())
				}
				_, err = tx.Exec(t.Context(), `update issues set merge_number = $2, merge_head = $3, merge_sha = 'merge-43',
					merge_base = 'main', merge_repo = $4, merged_at = $5 where key = $1`, child, own.Number, retroHead(own.Number), own.Repo, before)
				return err
			})
			if pr := storedPullRequest(t, r.pool, own.Repo, own.Number); pr == nil || pr.State != record.PullRequestMerged || !pr.MergedAsOwn ||
				!pr.MergedAt.Before(retroOpened) {
				t.Fatalf("premise: #43 is %+v, want it merged as its task's own before the run's start %s", pr, retroOpened)
			}
			var got []string
			applyInTx(t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := r.engine.store.Issue(ctx, tx, child)
				if err != nil {
					return err
				}
				if issue == nil {
					return fmt.Errorf("the record holds no %s", child)
				}
				merges, _, err := r.engine.mergesOfRun(ctx, tx, *issue, "the leave")
				for _, pr := range merges {
					got = append(got, prName(pr.Repo, pr.Number))
				}
				return err
			})
			if !slices.Equal(got, tc.want) {
				t.Fatalf("the leave of %s reads the merges %q, want %q", child, got, tc.want)
			}
		})
	}
}

// The door of an architect's done on a child (CloseWaits) counts the child's own merge by
// the leave's rule: a merged own row merged as its task's own (merged_as_own) before the run began,
// while the issue's merge snapshot names another merge, an earlier generation's, which the clear of
// that generation's rows left behind. The leave takes that row (mergesOfRun's MergedAsOwn), so the
// door does too: the owning architect's done is set back, the architect is told, and the child
// stays in reviewing. The fault it catches: a door that counts the own merge by madeInRun alone,
// under which the done stands on a child whose merge the leave takes.
func TestAnArchitectsDoneOnAChildWhoseOwnMergeFromBeforeTheRunIsNotTheSnapshotsIsSetBack(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	r := newRetroRig(t)
	r.seedOwner(t)
	r.root(t, phase.Implementing)
	r.member(t, child, "LEGION-208", phase.Admitted, 43)
	firstStep(t, r.pool, r.engine, child)
	r.walkTo(t, child, phase.Reviewing)
	merge := retroOpened.Add(-time.Hour)
	seedPR(t, r.pool, record.PullRequest{State: record.PullRequestMerged, Issue: child, Repo: "sjawhar/legion", Number: 43,
		Branch: "legion/" + child, HeadSHA: retroHead(43), MergeSHA: "merge-43", Base: "main", MergedAt: merge, MergedAsOwn: true,
		Failing: []string{}})
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().PutMergeSnapshot(t.Context(), tx, child, record.Merge{Number: 41, Head: retroHead(41), SHA: "merge-41",
			Base: "main", Repo: "sjawhar/legion", MergedAt: merge.Add(-24 * time.Hour)})
		return err
	})
	issue := issueRecord(t, r.pool, child)
	if issue.Merge.Number != 41 {
		t.Fatalf("premise: the snapshot of %s = %+v, want #41, an earlier generation's merge", child, issue.Merge)
	}
	if pr := storedPullRequest(t, r.pool, "sjawhar/legion", 43); pr == nil || pr.State != record.PullRequestMerged || !pr.MergedAsOwn ||
		!pr.MergedAt.Before(retroOpened) {
		t.Fatalf("premise: #43 is %+v, want it merged as its task's own before the run's start %s", pr, retroOpened)
	}
	if row, found := runRetroOf(t, r.pool, child, issue.Generation); !found || !row.startedAt.Equal(retroOpened) {
		t.Fatalf("premise: the run_retros row of %s = %+v (found %t), want its start at %s, after #43's merge", child, row, found,
			retroOpened.Format(time.RFC3339))
	}
	r.at(3 * time.Hour)
	r.owner(t, child, record.DoneStatus)
	if got := issueAt(t, r.pool, child); got != phase.Reviewing {
		t.Fatalf("after the owning architect's done on %s it stands in %s, want reviewing: its own merge counts at the door as at the leave",
			child, got)
	}
	setBack := func(n record.Notice) bool {
		return strings.HasPrefix(n.Reason, "You set "+child+" to done. The daemon will try to restore its status.")
	}
	if told := noticesOf(t, r.pool, "LEGION-208", "close-waits"); !slices.ContainsFunc(told, setBack) {
		t.Fatalf("the close-waits notices of LEGION-208 are %+v, want one that tells its architect the daemon will try to restore %s's status", told, child)
	}
}

// closedPullMergerReported is closedPullMergeTask with the merger's start delivered and its
// handoff_complete taken at the head of M's own pull request: M at its merge, its merger's row
// completed. It answers the fixture, M's own pull request and the fixture's apply.
func closedPullMergerReported(t *testing.T) (*attestationFixture, record.PullRequest, func(string, intake.Fact) intake.Result) {
	t.Helper()
	f := closedPullMergeTask(t)
	deliverStart(t, f.pool, f.issue.Key, "m", claim.RoleMerger)
	own := f.pulls["m"]
	apply := applyFactsRaw(t, f.pool, f.engine)
	run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "m", claim.RoleMerger)
	report := completedBy(t, f.issue.Key, claim.RoleMerger, "merger", "m", "")
	report.Claim, report.Entry, report.Commit = run.Claim, run.Entry.Entry, own.HeadSHA
	report.HandoffRecord, report.HandoffVersion = "", 0
	report.Summary = fmt.Sprintf("Merging %s#%d at %s.", own.Repo, own.Number, own.HeadSHA)
	if closedPullMergerCompleted(t, f.pool, f.issue.Key) {
		t.Fatalf("premise: M's merger's row is completed before its handoff_complete")
	}
	mustTake(t, "M's merger's handoff_complete", apply("merger-report", report))
	if !closedPullMergerCompleted(t, f.pool, f.issue.Key) {
		t.Fatalf("M's merger's row is not completed after its handoff_complete")
	}
	return f, own, apply
}

// closedPullMergeTask is M in its merge with its merger's start queued: M merges and waits at its
// merge's gate for X, its owner's sign-off standing, and X's implementer report moves it in.
func closedPullMergeTask(t *testing.T) *attestationFixture {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "x", steps: []string{"implementer"}, agents: []claim.Agent{"impl-x"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "m", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-m", "owner"}, needs: []string{"x"},
			state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), f.engine.store
		if err := store.SetPassedHead(ctx, tx, f.issue.Key, 1, "x", "head-x"); err != nil {
			return err
		}
		if err := store.SetJoinedHeads(ctx, tx, f.issue.Key, 1, "x", "head-x", map[string]string{
			record.HeadReadKey("x"): "head-x", record.ReadInputsKey("x"): record.ReadInputsDigest(map[string]string{})}); err != nil {
			return err
		}
		if err := store.SetPassedHead(ctx, tx, f.issue.Key, 1, "m", "head-m"); err != nil {
			return err
		}
		if err := store.SetJoinedHeads(ctx, tx, f.issue.Key, 1, "m", "head-m", map[string]string{"x": "head-x",
			record.HeadReadKey("m"): "head-m", record.ReadInputsKey("m"): record.ReadInputsDigest(map[string]string{"x": "head-x"})}); err != nil {
			return err
		}
		if err := store.PutPhase(ctx, tx, record.PhaseRow{Issue: f.issue.Key, Role: "acceptance", StepTask: "m", StepPlace: 2,
			HandoffCommit: "head-m", HandoffRecord: "owner-m", HandoffVersion: 1, Verdict: "pass", CompletedAt: stepClock}); err != nil {
			return err
		}
		stored, err := store.Plan(ctx, tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		row, _ := stored.TaskOf("m")
		if err := record.NewStore().MarkSignedOff(ctx, tx, row.ID, stepPlace(2), stepClock); err != nil {
			return err
		}
		since := stepClock
		return store.SetStepWait(ctx, tx, f.issue.Key, 1, "m", record.StepWaitAttestation, &since)
	})
	mustTake(t, "X's implementation", f.complete("x", claim.RoleImplementer, "impl-x", "", "x-report"))
	if at := issueAt(t, f.pool, f.issue.Key); len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m")) != 1 {
		t.Fatalf("after X's report the issue stands in %s with %d merger starts of M; want one",
			at, len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m")))
	}
	return f
}

// closedPullMergerCompleted says whether the merger's phases row of task m on key is completed:
// its completed_at is above the zero time. The column is never null; its default, Go's zero time,
// is a row with no completion (migration 0026_phase_completed_at), so `completed_at is not null`
// would hold for every row.
func closedPullMergerCompleted(t *testing.T, pool *pgxpool.Pool, key string) bool {
	t.Helper()
	var completed bool
	if err := pool.QueryRow(context.Background(), `select coalesce(bool_or(completed_at > timestamptz '0001-01-01 00:00:00+00'), false) from phases
		where issue = $1 and role = $2 and step_task = 'm'`, key, string(claim.RoleMerger)).Scan(&completed); err != nil {
		t.Fatalf("read the merger's row of %s: %v", key, err)
	}
	return completed
}

// closedPullOutboxTop is the id of key's newest outbox row, 0 for none.
func closedPullOutboxTop(t *testing.T, pool *pgxpool.Pool, key string) int64 {
	t.Helper()
	var top int64
	if err := pool.QueryRow(t.Context(), "select coalesce(max(id), 0) from outbox where issue = $1", key).Scan(&top); err != nil {
		t.Fatalf("read the newest outbox row of %s: %v", key, err)
	}
	return top
}

type closedPullOutboxRow struct{ kind, payload string }

// closedPullOutboxSince is each outbox row of key queued after the row of id since, oldest first,
// state rows left out.
func closedPullOutboxSince(t *testing.T, pool *pgxpool.Pool, key string, since int64) []closedPullOutboxRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select kind, payload::text from outbox where issue = $1 and id > $2 order by id", key, since)
	if err != nil {
		t.Fatalf("read the outbox rows of %s: %v", key, err)
	}
	got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (closedPullOutboxRow, error) {
		var r closedPullOutboxRow
		return r, row.Scan(&r.kind, &r.payload)
	})
	if err != nil {
		t.Fatalf("read the outbox rows of %s: %v", key, err)
	}
	var kept []closedPullOutboxRow
	for _, row := range got {
		if !strings.HasPrefix(row.kind, "state") {
			kept = append(kept, row)
		}
	}
	return kept
}
