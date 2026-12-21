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
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// passingAt is check id, of when, passing: a branch check compared with main of sjawhar/legion at
// merge, or a before_merge check whose one subject is #42 at head.
func passingAt(id, when, merge string) dispatch.CheckBlock {
	if when == dispatch.CheckBeforeMerge {
		pr := 42
		head := dispatch.CheckBasis{Kind: dispatch.CheckBasisPullRequest, Repo: "sjawhar/legion", Commit: "head", PullRequest: &pr, Merged: true}
		return dispatch.CheckBlock{BlockID: id, ArtifactID: waitDocument, When: when, ComparedWith: []dispatch.CheckBasis{head},
			PassStands: dispatch.PassStands{Answer: dispatch.PassStandsYes, Subjects: []dispatch.PassStandsSubject{{Basis: head, Answer: dispatch.PassStandsYes}}}}
	}
	return dispatch.CheckBlock{BlockID: id, ArtifactID: waitDocument, When: when,
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Repo: "sjawhar/legion", Branch: "main", MergeCommit: merge}},
		PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsYes}}
}

// readChecksOf applies a read of key's checks, made after after its newest entry into verifying,
// that answers checks, under id.
func readChecksOf(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact) intake.Result, key, id string, after time.Duration, checks ...dispatch.CheckBlock) {
	t.Helper()
	issue := storedIssue(t, pool, key)
	wait, err := storedWaitOf(issue)
	if err != nil || wait.Entered.IsZero() {
		t.Fatalf("the stored wait of %s = %+v, %v; want an entry into verifying", key, wait, err)
	}
	mustSpend(t, "the read of "+key+"'s checks", apply(id, intake.CloseChecksRead{Issue: key, Generation: issue.Generation,
		ReadAt: wait.Entered.Add(after), Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: key, Checks: checks}}}))
}

// finishedAtMerge is LEGION-208 at its merge (seedAt) in verifying: where merged, by today's merge of
// its own pull request #42 into main at merge-42; else with #42 gone and no link, by the merger's
// report and the read of its task's branch that finds nothing main lacks (answerBranchRead), which
// finish its merge with nothing merged.
func finishedAtMerge(t *testing.T, engine *Engine, merged bool) (*pgxpool.Pool, func(string, intake.Fact) intake.Result, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Merging)
	seedAt(t, pool, root, phase.Merging)
	apply := applyFacts(t, pool, engine)
	if merged {
		mustSpend(t, "the merge of #42", apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42,
			MergeSHA: "merge-42", HeadSHA: "head", Base: "main", MergedAt: linkedAt.Add(time.Hour)}))
	} else {
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().DeletePullRequest(t.Context(), tx, "sjawhar/legion", 42)
		})
		reportMerger(t, pool, apply, root.Key, "merger-report")
		answerBranchRead(t, pool, apply, root.Key, plan.DefaultTask, "head", "the merger's report")
	}
	closedDone(t, pool, root.Key, "the end of the merge")
	return pool, apply, root
}

// notRunChecks is the id of each check key's stored wait records not run for no merge to check
// (StoredWait.NotRun), after it checks that none of them is listed among the checks that hold the
// close (StoredWait.Checks).
func notRunChecks(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	stored, err := storedWaitOf(storedIssue(t, pool, key))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, check := range stored.NotRun {
		if check.Answer != "not_run" || check.Reason != "no merge to check" {
			t.Fatalf("the stored wait of %s records %+v not run; want the answer not_run for no merge to check", key, check)
		}
		ids = append(ids, check.ID)
	}
	for _, check := range stored.Checks {
		if check.Answer == "not_run" {
			t.Fatalf("the stored wait of %s lists %+v among the checks that hold its close", key, check)
		}
	}
	return ids
}

// The run at its merge holds no pull request of its own and links none, so its merger's report and
// the read of its branch, which finds nothing main lacks, finish its merge with nothing merged: the
// issue stands in verifying with no merge snapshot. The read of its checks answers its Verification
// document's one check, passing, of each kind the document can name (after_merge, default_branch,
// before_merge), or none. Nothing merged that the check could read, so the check is recorded not
// run, for no merge to check, never as passed, and the issue goes on to done: close-wait.md's last
// version and the done notice say it. The control, "merged", is today's merge of #42 into main at
// merge-42, whose snapshot each passing check proves: the same read closes it with no check recorded
// not run. The fault it catches is a close that waits for ever on a check no merge can ever let
// count (its basis read against an empty snapshot).
func TestAMergeThatFinishedWithNothingMergedRecordsItsChecksNotRunAndCloses(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"", dispatch.CheckAfterMerge, dispatch.CheckDefaultBranch, dispatch.CheckBeforeMerge} {
		for _, merged := range []bool{false, true} {
			name := cmpOr(when, "no check") + "/nothing merged"
			if merged {
				name = cmpOr(when, "no check") + "/control: merged"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				pool, apply, root := finishedAtMerge(t, noCheckEngine(), merged)
				var checks []dispatch.CheckBlock
				if when != "" {
					checks = append(checks, passingAt("c-"+when, when, "merge-42"))
				}
				readChecksOf(t, pool, apply, root.Key, "close-read", time.Second, checks...)
				got := storedIssue(t, pool, root.Key)
				stored, _ := storedWaitOf(got)
				if got.Phase != phase.Done || got.ClosedOnChecksAt == nil || stored.Closed == nil {
					t.Fatalf("after the read of its checks %s stands in %s at %s, closed on its checks %v; want done. The stored wait: %+v",
						root.Key, got.Phase, got.Status, got.ClosedOnChecksAt, stored)
				}
				want := []string(nil)
				if when != "" && !merged {
					want = []string{"c-" + when}
				}
				if notRun := notRunChecks(t, pool, root.Key); !slices.Equal(notRun, want) {
					t.Fatalf("the checks %s's stored wait records not run for no merge to check are %v; want %v (stored %+v)", root.Key, notRun, want, stored.Checks)
				}
			})
		}
	}
}

// The child LEGION-209 finishes its merge with nothing merged, as above, and its one after_merge
// check is recorded not run. The architect above it is told child-closed, and that notice names the
// check as not run for no merge to check, so no reader takes the close for a pass. The control is
// the same child with its own #43 merged, whose child-closed notice names no check not run.
func TestTheDoneNoticeOfAChildWhoseMergeHadNothingToCheckNamesItsChecksNotRun(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{false, true} {
		name := "nothing merged"
		if merged {
			name = "control: merged"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Implementing, "in_progress")
			rig.seedChild(waitChild, phase.Merging, "retro")
			if !merged {
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					return record.NewStore().DeletePullRequest(t.Context(), tx, waitRepo, waitChildNumber)
				})
				reportMerger(t, rig.pool, rig.apply, waitChild, "merger-report")
				answerBranchRead(t, rig.pool, rig.apply, waitChild, plan.DefaultTask, "head", "the merger's report")
			} else {
				rig.mergeChild()
			}
			rig.stands(waitChild, phase.Verifying, "testing")
			rig.read(waitChild, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
			closedOnChecks(t, rig, waitChild)
			closed := noticesOfKind(t, rig.pool, waitChild, "child-closed")
			if len(closed) != 1 {
				t.Fatalf("child-closed notices = %+v, want one", closed)
			}
			says := strings.Contains(closed[0].Reason, "check c-after not run: no merge to check")
			if says == merged || strings.Contains(closed[0].Reason, "passed") {
				t.Fatalf("the child-closed notice = %q; want it to say \"check c-after not run: no merge to check\": %t, and never that a check passed",
					closed[0].Reason, !merged)
			}
		})
	}
}

// The run finishes its merge with nothing merged, as above, in a project that runs a production
// check, and its read answers no check. Nothing merged, so there is nothing to check in production:
// no production check opens and the issue goes on to done. The control, "merged", is today's merge
// of #42, whose read opens the production check of merge-42, which holds the close. The fault it
// catches is a production check opened at no merge, a look at nothing that holds the close.
func TestAMergeThatFinishedWithNothingMergedOpensNoProductionCheck(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{false, true} {
		name := "nothing merged"
		if merged {
			name = "control: merged"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			engine := returnEngine()
			if engine.checkRole() == "" {
				t.Fatalf("premise: the engine runs no production check")
			}
			pool, apply, root := finishedAtMerge(t, engine, merged)
			readChecksOf(t, pool, apply, root.Key, "close-read", time.Second)
			got := storedIssue(t, pool, root.Key)
			var checks []record.ProductionCheck
			seedRecord(t, pool, func(tx pgx.Tx) (err error) {
				checks, err = record.NewStore().ProductionChecksOfIssue(context.Background(), tx, root.Key)
				return err
			})
			if merged {
				if len(checks) != 1 || checks[0].MergeSHA != "merge-42" || got.Phase != phase.Verifying {
					t.Fatalf("after the read %s stands in %s with production checks %+v; want verifying on the open check of merge-42", root.Key, got.Phase, checks)
				}
				return
			}
			if len(checks) != 0 || got.Phase != phase.Done {
				t.Fatalf("after the read %s stands in %s with production checks %+v; want done and none opened: nothing merged", root.Key, got.Phase, checks)
			}
		})
	}
}

// LEGION-208's own #42 merged into main at merge-42, so its merge is real. Its after_merge check has
// no result at merge-42: the issue stays in verifying, the check listed with Dispatch's answer and
// never recorded not run; once the check passes there, the issue closes. The fault it catches is a
// not-run state that reaches a real merge and lets the close past a check that has not passed.
func TestARealMergeWithAnAfterMergeCheckStaysInVerifyingUntilItPasses(t *testing.T) {
	t.Parallel()
	pool, apply, root := finishedAtMerge(t, noCheckEngine(), true)
	waiting := passingAt("c-after", dispatch.CheckAfterMerge, "merge-42")
	waiting.PassStands = dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult}
	readChecksOf(t, pool, apply, root.Key, "close-read-1", time.Second, waiting)
	got := storedIssue(t, pool, root.Key)
	stored, _ := storedWaitOf(got)
	if got.Phase != phase.Verifying || len(stored.Checks) != 1 || stored.Checks[0].Answer != dispatch.PassStandsNo {
		t.Fatalf("after a read with c-after at no result %s stands in %s, its stored checks %+v; want verifying on c-after's no", root.Key, got.Phase, stored.Checks)
	}
	if notRun := notRunChecks(t, pool, root.Key); len(notRun) != 0 {
		t.Fatalf("the checks recorded not run are %v; want none: #42 merged", notRun)
	}
	readChecksOf(t, pool, apply, root.Key, "close-read-2", 2*time.Second, passingAt("c-after", dispatch.CheckAfterMerge, "merge-42"))
	if got := storedIssue(t, pool, root.Key); got.Phase != phase.Done {
		t.Fatalf("after c-after passed at merge-42 %s stands in %s; want done", root.Key, got.Phase)
	}
}

// A task with no pull request of its own finishes its merge on the merge of the one pull request
// its issue links, acme/deploy#6990 at merge-6990, and the read of its branch that follows: the
// merge snapshot names that merge, and an after_merge check runs against it as against any merge,
// recorded not run in no case. In "failing", the check has no result at merge-6990 yet, so the
// issue stays in verifying; in "passing" the check passes there and the issue closes. The fault it
// catches is a merge snapshot left empty by a finish at a linked merge, under which the check is
// recorded not run though a merge exists.
func TestAMergeFinishedOnItsLinkedMergeChecksThatMerge(t *testing.T) {
	t.Parallel()
	for _, pass := range []bool{false, true} {
		name := "failing"
		if pass {
			name = "passing"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, apply, root := linkedAtMerge(t, false, deployLink)
			reportMerger(t, pool, apply, root.Key, "merger-report")
			merged := deployMerged
			merged.Base, merged.MergedAt = "main", linkedAt.Add(time.Hour)
			mustSpend(t, "the merge of "+linkedPR, apply("merged-6990", merged))
			answerBranchRead(t, pool, apply, root.Key, plan.DefaultTask, "head", "the merge of "+linkedPR)
			closedDone(t, pool, root.Key, "the merge of "+linkedPR)
			if snapshot := storedIssue(t, pool, root.Key).Merge; snapshot.Number != 6990 || snapshot.SHA != "merge-6990" {
				t.Fatalf("the merge snapshot of %s is %+v; want acme/deploy#6990 at merge-6990", root.Key, snapshot)
			}
			check := dispatch.CheckBlock{BlockID: "c-after", ArtifactID: waitDocument, When: dispatch.CheckAfterMerge,
				ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Repo: "acme/deploy", Branch: "main", MergeCommit: "merge-6990"}},
				PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult}}
			if pass {
				check.PassStands = dispatch.PassStands{Answer: dispatch.PassStandsYes}
			}
			readChecksOf(t, pool, apply, root.Key, "close-read", time.Second, check)
			got := storedIssue(t, pool, root.Key)
			if want := map[bool]phase.Phase{false: phase.Verifying, true: phase.Done}[pass]; got.Phase != want {
				t.Fatalf("after the read of c-after %s stands in %s; want %s", root.Key, got.Phase, want)
			}
			if notRun := notRunChecks(t, pool, root.Key); len(notRun) != 0 {
				t.Fatalf("the checks recorded not run are %v; want none: %s merged", notRun, linkedPR)
			}
		})
	}
}

// M merges and has no pull request of its own; X, which M needs, merged its own pull request into
// main at merge-x before M's merger reports. The merger's report and the read of M's branch that
// follows finish M's merge, and the merge snapshot names X's merge, the work M's merge brings to
// main, so a merge-based check runs against it. The fault it catches is a snapshot that reads the
// merging task's own pull request alone and drops a needed task's merge, under which every check is
// recorded not run though work merged.
func TestAMergeFinishedWithNoPullRequestOfItsOwnTakesANeededTasksMerge(t *testing.T) {
	t.Parallel()
	f := mergeTaskAtItsMerge(t)
	key, own, x := f.issue.Key, f.pulls["m"], f.pulls["x"]
	apply := applyFactsRaw(t, f.pool, f.engine)
	mustTake(t, "the merge of X's pull request into main", apply("merged-x", intake.PullRequestMerged{Repo: x.Repo, Number: x.Number,
		MergeSHA: "merge-x", HeadSHA: x.HeadSHA, Base: "main", MergedAt: stepClock.Add(time.Hour)}))
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return record.NewStore().DeletePullRequest(t.Context(), tx, own.Repo, own.Number)
	})
	deliverStart(t, f.pool, key, "m", claim.RoleMerger)
	run := taskRoleRun(t, f.pool, f.engine, key, "m", claim.RoleMerger)
	report := completedBy(t, key, claim.RoleMerger, "merger", "m", "")
	report.Claim, report.Entry, report.HandoffRecord, report.HandoffVersion = run.Claim, run.Entry.Entry, "", 0
	mustTake(t, "M's merger's report", apply("merger-report", report))
	answerBranchRead(t, f.pool, apply, key, "m", "head", "M's merger's report")
	closedDone(t, f.pool, key, "M's merger's report")
	if snapshot := storedIssue(t, f.pool, key).Merge; snapshot.Number != x.Number || snapshot.SHA != "merge-x" {
		t.Fatalf("the merge snapshot of %s is %+v; want X's %s at merge-x", key, snapshot, fmt.Sprintf("%s#%d", x.Repo, x.Number))
	}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
