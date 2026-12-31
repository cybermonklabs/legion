package workflow

import (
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
	"github.com/sjawhar/legion/daemon/internal/record"
)

func heldInVerifying(t *testing.T, pool *pgxpool.Pool, key string, hold record.PullRequestHold, after string) {
	t.Helper()
	closedDone(t, pool, key, after)
	issue := storedIssue(t, pool, key)
	stored, err := storedWaitOf(issue)
	if err != nil || len(stored.PullRequests) != 1 || stored.PullRequests[0].Repo != deployLink.Repo || stored.PullRequests[0].Number != deployLink.Number ||
		stored.PullRequests[0].Hold != hold {
		t.Fatalf("after %s the stored wait of %s holds the pull requests %+v (%v), want %s alone, %s", after, key, stored.PullRequests, err, linkedPR, hold)
	}
	doc, err := record.CloseWaitDocument(issue)
	if line := fmt.Sprintf("- %s (%s), since ", linkedPR, hold); err != nil || !strings.Contains(doc, line) || strings.Contains(doc, "Nothing holds the close now.") {
		t.Fatalf("after %s close-wait.md of %s is %q (%v), want it to name %s as holding the close (%q)", after, key, doc, err, linkedPR, line)
	}
	if slotted := slottedIssues(t, pool); len(slotted) != 0 {
		t.Fatalf("after %s the slotted issues are %v, want none: an issue in verifying holds no slot", after, slotted)
	}
}

func TestAPullRequestLinkedInVerifyingHoldsTheClose(t *testing.T) {
	t.Parallel()
	nine := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	ten := nine.Add(time.Hour)
	for _, tc := range []struct {
		name    string
		release func(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact) intake.Result, key string)
	}{
		{
			name: "its link removed",
			release: func(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact) intake.Result, key string) {
				mustSpend(t, "the removal of the link of "+linkedPR, apply("unlinked-6990", linkEvent(t, pool, key, "", 3)))
				if got := storedIssue(t, pool, key); got.Phase != phase.Done || got.Status != "done" {
					t.Fatalf("after the removal of the link of %s %s stands in %s at %s, want done: the read of its checks passed", linkedPR, key, got.Phase, got.Status)
				}
			},
		},
		{
			name: "its merge",
			release: func(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact) intake.Result, key string) {
				mustSpend(t, "the read of "+linkedPR+", merged at 10:00", apply("read-6990", mergedDeployRead(key, ten, ten.Add(30*time.Minute))))
				closedDone(t, pool, key, "the merge of "+linkedPR)
				wait, err := storedWaitOf(storedIssue(t, pool, key))
				if err != nil {
					t.Fatal(err)
				}
				mustSpend(t, "the read of the checks after the merge of "+linkedPR, apply("close-read-after-6990", intake.CloseChecksRead{Issue: key,
					Generation: storedIssue(t, pool, key).Generation, ReadAt: wait.Entered.Add(time.Second),
					Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: key}}}))
				if got := storedIssue(t, pool, key); got.Phase != phase.Done || got.Status != "done" {
					t.Fatalf("after the merge of %s and the read of its checks %s stands in %s at %s, want done", linkedPR, key, got.Phase, got.Status)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := noCheckEngine()
			clock := &checkClock{now: stepClock}
			engine.cfg.Clock = clock.Now
			root := stepRoot(t, pool, phase.Merging)
			seedAt(t, pool, root, phase.Merging)
			apply := applyFacts(t, pool, engine)
			own := ownMergedFact()
			own.MergedAt = nine
			mustSpend(t, "the merge of #42", apply("merged-42", own))
			closedDone(t, pool, root.Key, "the merge of #42")

			clock.now = clock.now.Add(time.Minute)
			mustSpend(t, "the link of "+linkedPR, apply("linked-6990", linkEvent(t, pool, root.Key, "", 2, deployLink)))
			readTheChecks(t, pool, apply, root.Key)
			heldInVerifying(t, pool, root.Key, record.PullRequestHoldUnread, "the passing read of its checks while "+linkedPR+" holds its close unread")
			holdToldOnce(t, pool, root.Key, linkedPR, "the link of "+linkedPR+" in verifying and the passing read of its checks")
			mustSpend(t, "the read of "+linkedPR+", open", apply("read-6990-open", linkRead(root.Key, deployLink.Repo, deployLink.Number,
				record.PullRequestOpen, "fix/deploy")))
			heldInVerifying(t, pool, root.Key, record.PullRequestHoldOpen, "the read of "+linkedPR+" open")
			holdToldOnce(t, pool, root.Key, linkedPR, "the read of "+linkedPR+" open")

			clock.now = clock.now.Add(time.Minute)
			tc.release(t, pool, apply, root.Key)
			holdToldOnce(t, pool, root.Key, linkedPR, "the end of the hold")
		})
	}
}

func TestAMergeOfTheSetInVerifyingIsTheMergeItsChecksRead(t *testing.T) {
	t.Parallel()
	nine := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	ten := nine.Add(time.Hour)
	pool := migratedPool(t)
	engine := returnEngine()
	clock := &checkClock{now: stepClock}
	engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
	root := stepRoot(t, pool, phase.Merging)
	seedAt(t, pool, root, phase.Merging)
	apply := applyFacts(t, pool, engine)
	own := ownMergedFact()
	own.MergedAt = nine
	mustSpend(t, "the merge of #42 at 09:00", apply("merged-42", own))
	closedDone(t, pool, root.Key, "the merge of #42")
	entered, err := storedWaitOf(storedIssue(t, pool, root.Key))
	if err != nil || entered.Entered.IsZero() {
		t.Fatalf("premise: the stored wait of %s = %+v, %v; want its entry into verifying", root.Key, entered, err)
	}

	clock.now = clock.now.Add(time.Minute)
	mustSpend(t, "the link of "+linkedPR, apply("linked-6990", linkEvent(t, pool, root.Key, "", 2, deployLink)))
	clock.now = clock.now.Add(time.Minute)
	mustSpend(t, "the read of "+linkedPR+", merged at 10:00", apply("read-6990", mergedDeployRead(root.Key, ten, ten.Add(30*time.Minute))))
	if got := storedIssue(t, pool, root.Key).Merge; got.Repo != deployLink.Repo || got.Number != deployLink.Number || got.SHA != "merge-6990" {
		t.Fatalf("after the merge of %s at 10:00 the merge snapshot of %s = %+v, want %s at merge-6990: GitHub made it after #42's", linkedPR, root.Key, got, linkedPR)
	}
	closedDone(t, pool, root.Key, "the merge of "+linkedPR)
	if told := noticesOf(t, pool, root.Key, "close-waits"); len(told) != 0 {
		t.Fatalf("after the merge of %s the close-waits notices of %s are %+v, want none", linkedPR, root.Key, told)
	}

	mustSpend(t, "a read of the checks begun at #42's merge", apply("read-at-42", intake.CloseChecksRead{Issue: root.Key, Generation: root.Generation,
		ReadAt: entered.Entered.Add(time.Second), Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: root.Key}}}))
	if check := productionCheck(t, pool, root.Key); check != nil {
		t.Fatalf("after a read begun before the merge of %s the check of %s = %+v, want none: that read is of #42's merge", linkedPR, root.Key, check)
	}
	closedDone(t, pool, root.Key, "a read begun before the merge of "+linkedPR)

	readTheChecks(t, pool, apply, root.Key)
	checkOfEachMerge(t, pool, root.Key, "the read of the checks of "+root.Key,
		record.Merge{Repo: "sjawhar/legion", Number: 42, SHA: "merge-42"}, record.Merge{Repo: deployLink.Repo, Number: deployLink.Number, SHA: "merge-6990"})
}

func TestTheCloseUsesTheNewestMergeWhenAnOlderMergeMovesItIntoVerifying(t *testing.T) {
	t.Parallel()
	nine := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	ten := nine.Add(time.Hour)
	pool := migratedPool(t)
	engine := returnEngine()
	clock := &checkClock{now: stepClock}
	engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
	root := stepRoot(t, pool, phase.Merging)
	seedAt(t, pool, root, phase.Merging)
	apply := applyFacts(t, pool, engine)
	mustSpend(t, "the link of "+linkedPR, apply("linked-6990", linkEvent(t, pool, root.Key, "", 2, deployLink)))
	mustSpend(t, "the read of "+linkedPR+", merged at 10:00", apply("read-6990", mergedDeployRead(root.Key, ten, ten.Add(30*time.Minute))))
	own := ownMergedFact()
	own.MergedAt = nine
	clock.now = clock.now.Add(time.Minute)
	mustSpend(t, "the merge of #42 at 09:00", apply("merged-42", own))
	closedDone(t, pool, root.Key, "the merge of #42")
	if got := storedIssue(t, pool, root.Key).Merge; got.Repo != deployLink.Repo || got.Number != deployLink.Number {
		t.Fatalf("premise: after the merge of #42 the merge snapshot of %s = %+v, want %s, made last", root.Key, got, linkedPR)
	}
	if told := noticesOf(t, pool, root.Key, "close-waits"); len(told) != 0 {
		t.Fatalf("the close-waits notices of %s are %+v, want none", root.Key, told)
	}
}

func relinkedEarlierRunMerge(t *testing.T, r *retroRig) time.Time {
	t.Helper()
	const child = "LEGION-209"
	r.root(t, phase.Implementing)
	r.member(t, child, "LEGION-208", phase.Admitted, 43)
	firstStep(t, r.pool, r.engine, child)
	r.seq++
	own := intake.PullRequestLink{Repo: "sjawhar/legion", Number: 43}
	mustSpend(t, "the link of #43", r.apply("linked-43", linkEvent(t, r.pool, child, "LEGION-208", r.seq, own)))
	r.at(time.Hour)
	r.person(t, child, "done")
	merge := retroOpened.Add(2 * time.Hour)
	r.at(2 * time.Hour)
	mustSpend(t, "the merge of #43 after the done", r.apply("merged-43", intake.PullRequestMerged{Repo: own.Repo, Number: own.Number,
		MergeSHA: "merge-43", HeadSHA: retroHead(43), Base: "main", MergedAt: merge}))
	r.at(3 * time.Hour)
	r.person(t, child, "todo")
	nextChangeOf43(t, r.pool)
	r.at(4 * time.Hour)
	read := linkRead(child, own.Repo, own.Number, record.PullRequestMerged, "legion/"+child)
	read.HeadSHA, read.MergeSHA, read.MergedAt, read.UpdatedAt = retroHead(43), "merge-43", merge, merge.Add(time.Minute)
	mustSpend(t, "the clear's read of #43", r.apply("read-43-again", clearsRead(t, r.pool, read)))
	firstStep(t, r.pool, r.engine, child)
	r.at(4*time.Hour + 20*time.Minute)
	r.seq = issueRecord(t, r.pool, child).LastDispatchSeq + 1
	mustSpend(t, "the removal of the link of #43", r.apply("unlinked-43", linkEvent(t, r.pool, child, "LEGION-208", r.seq)))
	r.seq++
	mustSpend(t, "the link of #43 again", r.apply("relinked-43", linkEvent(t, r.pool, child, "LEGION-208", r.seq, own)))
	r.at(4*time.Hour + 30*time.Minute)
	again := read
	again.Cleared = false
	mustSpend(t, "the read of the new link of #43", r.apply("read-43-relinked", again))
	if pr := storedPullRequest(t, r.pool, own.Repo, own.Number); pr != nil {
		t.Fatalf("premise: after the read of the new link of #43 the record holds %+v, want nothing: GitHub merged #43 before the run began", pr)
	}
	return merge
}

func nextChangeOf43(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	const child = "LEGION-209"
	issue := issueRecord(t, pool, child)
	if issue.Generation != 4 || issue.Phase != phase.Admitted || issue.Status != "todo" || issue.NextChange != 4 || issue.NextChanges != 1 ||
		issue.NextChangeFollows != 43 || issue.NextChangeFollowsRepo != "sjawhar/legion" || issue.Merge.Number != 43 || issue.Merge.SHA != "merge-43" {
		t.Fatalf("premise: %s set back to todo = %+v, want its next change (generation 4) at admitted with todo, its one change open, following #43 at merge-43: "+
			"a request for new work on a closed issue whose work merged starts one next change of it", child, issue)
	}
}

func earlierRunToldNothing(t *testing.T, pool *pgxpool.Pool, after string) {
	t.Helper()
	for _, notice := range noticesOf(t, pool, "LEGION-209", "pr-merged") {
		if strings.Contains(notice.Reason, "before this run of LEGION-209 began") {
			t.Fatalf("after %s LEGION-209's architect was told %q, want no notice of a merge of an earlier run", after, notice.Reason)
		}
	}
}

func lateMergeRecordedNothing(t *testing.T, r *retroRig, what string, standing phase.Phase, merge time.Time) {
	t.Helper()
	const child = "LEGION-209"
	if pr := storedPullRequest(t, r.pool, "sjawhar/legion", 43); pr != nil {
		t.Fatalf("after %s the record holds %s#%d %s, want no row of it: GitHub merged it at %s, before the run began",
			what, pr.Repo, pr.Number, pr.State, merge.Format(time.RFC3339))
	}
	if links := storedLinks(t, r.pool, child); len(links) != 0 {
		t.Fatalf("after %s the links of %s are %+v, want none: it links nothing, so no link is marked", what, child, links)
	}
	if got := issueAt(t, r.pool, child); got != standing {
		t.Fatalf("after %s %s stands in %s, want %s, where it stood: GitHub merged #43 before the run began", what, child, got, standing)
	}
	noMergeTold(t, r, child, "sjawhar/legion#43")
	mustSpend(t, "the open of #44", r.apply("opened-44", intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 44, Branch: "legion/" + child,
		Base: "main", HeadSHA: retroHead(44), UpdatedAt: r.clock.now.Add(20 * time.Minute)}))
}

func TestAnOwnMergeOfAnEarlierRunMovesNothingIntoVerifying(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	for _, tc := range []struct {
		name  string
		drive func(t *testing.T, r *retroRig) time.Time
		end   func(t *testing.T, r *retroRig, merge time.Time)
	}{
		{name: "a link removed and added again", drive: func(t *testing.T, r *retroRig) time.Time {
			merge := relinkedEarlierRunMerge(t, r)
			earlierRunToldNothing(t, r.pool, "the read of the new link of #43")
			mustSpend(t, "the open of #44", r.apply("opened-44", intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 44, Branch: "legion/" + child,
				Base: "main", HeadSHA: retroHead(44), UpdatedAt: retroOpened.Add(4*time.Hour + 40*time.Minute)}))
			return merge
		}},
		{name: "a merge event of a row the clear kept open", drive: func(t *testing.T, r *retroRig) time.Time {
			r.root(t, phase.Implementing)
			r.member(t, child, "LEGION-208", phase.Admitted, 43)
			firstStep(t, r.pool, r.engine, child)
			r.at(time.Hour)
			r.person(t, child, "done")
			r.at(3 * time.Hour)
			r.person(t, child, "todo")
			if pr := storedPullRequest(t, r.pool, "sjawhar/legion", 43); pr == nil || pr.State != record.PullRequestOpen {
				t.Fatalf("premise: after the next run's clear #43 is %+v, want its open row kept", pr)
			}
			r.at(4 * time.Hour)
			firstStep(t, r.pool, r.engine, child)
			standing := issueAt(t, r.pool, child)
			merge := retroOpened.Add(2 * time.Hour)
			r.at(4*time.Hour + 20*time.Minute)
			mustSpend(t, "the merge event of #43, delivered late", r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43,
				MergeSHA: "merge-43", HeadSHA: retroHead(43), MergedAt: merge}))
			lateMergeRecordedNothing(t, r, "the merge event of #43, delivered late", standing, merge)
			return merge
		}},
		{name: "a merge event of a row closed while the run had no start", drive: func(t *testing.T, r *retroRig) time.Time {
			r.root(t, phase.Implementing)
			r.member(t, child, "LEGION-208", phase.Admitted, 43)
			firstStep(t, r.pool, r.engine, child)
			r.at(time.Hour)
			r.person(t, child, "done")
			r.at(2 * time.Hour)
			r.person(t, child, "todo")
			r.at(2*time.Hour + 10*time.Minute)
			mustSpend(t, "the close of #43 before the next run starts", r.apply("closed-43", intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 43,
				HeadSHA: retroHead(43), UpdatedAt: r.clock.now}))
			if pr := storedPullRequest(t, r.pool, "sjawhar/legion", 43); pr == nil || pr.State != record.PullRequestClosed {
				t.Fatalf("premise: after its close in a run with no start #43 is %+v, want it closed", pr)
			}
			r.at(3 * time.Hour)
			firstStep(t, r.pool, r.engine, child)
			standing := issueAt(t, r.pool, child)
			merge := retroOpened.Add(2*time.Hour + 20*time.Minute)
			r.at(3*time.Hour + 20*time.Minute)
			mustSpend(t, "the merge event of #43, reopened and merged before the run began", r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion",
				Number: 43, MergeSHA: "merge-43", HeadSHA: retroHead(43), MergedAt: merge}))
			lateMergeRecordedNothing(t, r, "the merge event of #43 on its closed row", standing, merge)
			return merge
		}},
		{name: "a merge event with no merged_at counts in the run", drive: func(t *testing.T, r *retroRig) time.Time {
			r.root(t, phase.Implementing)
			r.member(t, child, "LEGION-208", phase.Admitted, 0)
			changed := retroOpened.Add(30 * time.Minute)
			seedPR(t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: child, Repo: "sjawhar/legion", Number: 43,
				Branch: "legion/" + child, HeadSHA: retroHead(43), HeadUpdatedAt: changed, Failing: []string{}})
			firstStep(t, r.pool, r.engine, child)
			r.at(time.Hour)
			r.person(t, child, "done")
			r.at(3 * time.Hour)
			r.person(t, child, "todo")
			if pr := storedPullRequest(t, r.pool, "sjawhar/legion", 43); pr == nil || pr.State != record.PullRequestOpen || !pr.HeadUpdatedAt.Equal(changed) {
				t.Fatalf("premise: after the next run's clear #43 is %+v, want its open row kept, last changed at %s", pr, changed.Format(time.RFC3339))
			}
			r.at(4 * time.Hour)
			firstStep(t, r.pool, r.engine, child)
			standing := issueAt(t, r.pool, child)
			task := readOnlyWalk(t, r.pool, r.engine, child).Task
			r.at(4*time.Hour + 20*time.Minute)
			mustSpend(t, "the merge event of #43 with no merged_at", r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43,
				MergeSHA: "merge-43", HeadSHA: retroHead(43)}))
			if pr := storedPullRequest(t, r.pool, "sjawhar/legion", 43); pr == nil || pr.State != record.PullRequestMerged || pr.MergeSHA != "merge-43" ||
				!pr.MergedAt.IsZero() {
				t.Fatalf("after the merge event of #43 with no merged_at the record holds %+v, want #43 merged at merge-43 with no merge time: "+
					"the event gives no time of the merge, so the merge is of the run", pr)
			}
			if got := issueAt(t, r.pool, child); got != standing {
				t.Fatalf("after the merge event of #43 with no merged_at %s stands in %s, want %s, where it stood: it merged outside merging", child, got, standing)
			}
			told := false
			for _, notice := range noticesOf(t, r.pool, child, "pr-merged") {
				told = told || (notice.Kind == "pr-merged" && notice.Role == claim.RoleArchitect &&
					strings.Contains(notice.Reason, child) && strings.Contains(notice.Reason, "sjawhar/legion#43") &&
					strings.Contains(notice.Reason, fmt.Sprintf("%q", task)) && strings.Contains(notice.Reason, string(standing)))
			}
			if !told {
				t.Fatalf("after the merge event of #43 with no merged_at %s's architect was told %+v, want the pr-merged notice of #43 merged outside merging",
					child, noticesOf(t, r.pool, child, "pr-merged"))
			}
			return changed
		}, end: func(t *testing.T, r *retroRig, merge time.Time) {
			walksTodaysLine(t, r.pool, child, issueRecord(t, r.pool, child).Generation)
			r.walkTo(t, child, phase.Retro)
			r.at(5 * time.Hour)
			move(t, r.pool, r.engine, child, TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{})
			if got := issueAt(t, r.pool, child); got != phase.Verifying {
				t.Fatalf("after %s's run reached merging it stands in %s, want verifying on #43's merge, which its event recorded in the run "+
					"and the leave takes as the merge the snapshot names, the row's %s standing before the run's start", child, got, merge.Format(time.RFC3339))
			}
			r.readChecks("read:"+child, child, issueRecord(t, r.pool, child).Generation)
			checkOf43(t, r, "the read of "+child+"'s checks")
			earlierRunToldNothing(t, r.pool, "the move into verifying and the read of its checks")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			merge := tc.drive(t, r)
			if tc.end != nil {
				tc.end(t, r, merge)
				return
			}

			walksTodaysLine(t, r.pool, child, issueRecord(t, r.pool, child).Generation)
			r.walkTo(t, child, phase.Retro)
			r.at(5 * time.Hour)
			move(t, r.pool, r.engine, child, TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{})
			if got := issueAt(t, r.pool, child); got != phase.Merging {
				t.Fatalf("after %s's run reached merging it stands in %s, want merging: GitHub merged #43 at %s, before the run began", child, got, merge.Format(time.RFC3339))
			}
			r.readChecks("read:"+child, child, issueRecord(t, r.pool, child).Generation)
			if check := productionCheck(t, r.pool, child); check != nil {
				t.Fatalf("after the read of %s's checks its check = %+v, want none: GitHub merged #43 before the run began", child, check)
			}
			sweepInTx(t, r.pool, r.engine)
			if got := issueAt(t, r.pool, child); got != phase.Merging {
				t.Fatalf("after the boot's sweep %s stands in %s, want merging", child, got)
			}
			earlierRunToldNothing(t, r.pool, "the move into merging and the boot's sweep")
		})
	}
}

func TestAnOwnMergeRecordedBeforeTheRunStartsIsTheRunsMerge(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, child, "LEGION-208", phase.Admitted, 43)
	firstStep(t, r.pool, r.engine, child)
	r.at(time.Hour)
	r.person(t, child, "done")
	r.at(2 * time.Hour)
	r.person(t, child, "todo")
	if pr := storedPullRequest(t, r.pool, "sjawhar/legion", 43); pr == nil || pr.State != record.PullRequestOpen {
		t.Fatalf("premise: after the next run's clear #43 is %+v, want its open row kept", pr)
	}
	merge := retroOpened.Add(2*time.Hour + 20*time.Minute)
	r.at(2*time.Hour + 30*time.Minute)
	mustSpend(t, "the merge of #43 before the next run starts", r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43,
		MergeSHA: "merge-43", HeadSHA: retroHead(43), MergedAt: merge}))
	if pr := storedPullRequest(t, r.pool, "sjawhar/legion", 43); pr == nil || pr.State != record.PullRequestMerged {
		t.Fatalf("premise: after its merge in a run with no start #43 is %+v, want it merged", pr)
	}
	if issue := issueRecord(t, r.pool, child); issue.Phase != phase.Admitted {
		t.Fatalf("premise: after the merge of #43 %s stands in %s, want admitted, its next run not started", child, issue.Phase)
	}
	r.at(3 * time.Hour)
	firstStep(t, r.pool, r.engine, child)

	walksTodaysLine(t, r.pool, child, issueRecord(t, r.pool, child).Generation)
	r.walkTo(t, child, phase.Retro)
	r.at(5 * time.Hour)
	move(t, r.pool, r.engine, child, TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{})
	if got := issueAt(t, r.pool, child); got != phase.Verifying {
		t.Fatalf("after %s's run reached merging it stands in %s, want verifying: GitHub merged #43 at %s, while the run had no start, so that merge is the run's",
			child, got, merge.Format(time.RFC3339))
	}
	r.readChecks("read:"+child, child, issueRecord(t, r.pool, child).Generation)
	if check := productionCheck(t, r.pool, child); check == nil || check.Repo != "sjawhar/legion" || check.Number != 43 || check.MergeSHA != "merge-43" {
		t.Fatalf("after the read of %s's checks its check = %+v, want the check of sjawhar/legion#43 at merge-43", child, check)
	}
	run := issueRecord(t, r.pool, child).Generation
	if row, found := runRetroOf(t, r.pool, child, run); !found || !row.startedAt.Equal(merge) {
		t.Fatalf("the run_retros row of %s run %d = %+v (found %t), want its start at %s, when GitHub made #43's merge, which the run counted while it had no start",
			child, run, row, found, merge.Format(time.RFC3339))
	}
}

func releaseBeforeMergeInVerifying(t *testing.T, r *retroRig) {
	t.Helper()
	const child = "LEGION-209"
	r.root(t, phase.Implementing)
	r.member(t, child, "LEGION-208", phase.Admitted, 43)
	firstStep(t, r.pool, r.engine, child)
	seedPR(t, r.pool, record.PullRequest{State: record.PullRequestMerged, Issue: child, Repo: "sjawhar/legion", Number: 43,
		Branch: "legion/" + child, HeadSHA: retroHead(43), MergeSHA: "merge-43", MergedAt: retroOpened.Add(-time.Hour), Failing: []string{}})
	if row, found := runRetroOf(t, r.pool, child, issueRecord(t, r.pool, child).Generation); !found || !row.startedAt.Equal(retroOpened) {
		t.Fatalf("premise: the run_retros row of %s = %+v (found %t), want its start at %s, after #43's merge", child, row, found, retroOpened.Format(time.RFC3339))
	}
	walksTodaysLine(t, r.pool, child, issueRecord(t, r.pool, child).Generation)
	r.walkTo(t, child, phase.Retro)
	r.at(2 * time.Hour)
	move(t, r.pool, r.engine, child, TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{})
	if got := issueAt(t, r.pool, child); got != phase.Verifying {
		t.Fatalf("after %s's run reached merging it stands in %s, want verifying: the merge of #43 a release before recorded moves it as on main", child, got)
	}
}

func checkOf43(t *testing.T, r *retroRig, after string) {
	t.Helper()
	if check := productionCheck(t, r.pool, "LEGION-209"); check == nil || check.Repo != "sjawhar/legion" || check.Number != 43 || check.MergeSHA != "merge-43" {
		t.Fatalf("after %s the check of LEGION-209 = %+v, want the check of sjawhar/legion#43 at merge-43", after, check)
	}
}

func TestAMergeAReleaseBeforeRecordedBeforeTheRunsStartMovesTheIssueAsOnMain(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, r *retroRig)
	}{
		{name: "the entry into merging", run: func(t *testing.T, r *retroRig) {
			releaseBeforeMergeInVerifying(t, r)
			r.readChecks("read:"+child, child, issueRecord(t, r.pool, child).Generation)
			checkOf43(t, r, "the read of "+child+"'s checks")
		}},
		{name: "a person's done in verifying before the first read of its checks", run: func(t *testing.T, r *retroRig) {
			releaseBeforeMergeInVerifying(t, r)
			if check := productionCheck(t, r.pool, child); check != nil {
				t.Fatalf("premise: before any read of %s's checks its check = %+v, want none", child, check)
			}
			r.at(3 * time.Hour)
			r.person(t, child, "done")
			if issue := issueRecord(t, r.pool, child); issue.Phase != phase.Done {
				t.Fatalf("after a person's done on %s it stands in %s, want done", child, issue.Phase)
			}
			checkOf43(t, r, "a person's done on "+child+" in verifying")
		}},
		{name: "a done after a rerun whose clear deleted the merged row", run: func(t *testing.T, r *retroRig) {
			r.root(t, phase.Implementing)
			r.member(t, child, "LEGION-208", phase.Admitted, 43)
			firstStep(t, r.pool, r.engine, child)
			r.at(time.Hour)
			r.person(t, child, "done")
			r.at(2 * time.Hour)
			mustSpend(t, "the merge of #43 after the done", r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43,
				MergeSHA: "merge-43", HeadSHA: retroHead(43), Base: "main", MergedAt: retroOpened.Add(2 * time.Hour)}))
			if check := productionCheck(t, r.pool, child); check != nil {
				t.Fatalf("premise: after the done with #43 open and its later merge the check of %s = %+v, want none", child, check)
			}
			r.at(3 * time.Hour)
			r.person(t, child, "todo")
			nextChangeOf43(t, r.pool)
			if pr := storedPullRequest(t, r.pool, "sjawhar/legion", 43); pr != nil {
				t.Fatalf("premise: after the next change's start #43 is %+v, want its row cleared with the generation before", pr)
			}
			r.at(4 * time.Hour)
			firstStep(t, r.pool, r.engine, child)
			r.at(5 * time.Hour)
			r.person(t, child, "done")
			if check := productionCheck(t, r.pool, child); check != nil {
				t.Fatalf("after a person's done on %s's next run, which merged nothing, its check = %+v, want none: the snapshot names #43, whose row the clear deleted",
					child, check)
			}
		}},
		{name: "an architect's done on a child running at the release", run: func(t *testing.T, r *retroRig) {
			r.seedOwner(t)
			r.root(t, phase.Implementing)
			r.member(t, child, "LEGION-208", phase.Admitted, 43)
			firstStep(t, r.pool, r.engine, child)
			r.walkTo(t, child, phase.Reviewing)
			merge := retroOpened.Add(-time.Hour)
			seedPR(t, r.pool, record.PullRequest{State: record.PullRequestMerged, Issue: child, Repo: "sjawhar/legion", Number: 43,
				Branch: "legion/" + child, HeadSHA: retroHead(43), MergeSHA: "merge-43", Base: "main", MergedAt: merge, Failing: []string{}})
			seedRecord(t, r.pool, func(tx pgx.Tx) error {
				_, err := record.NewStore().PutMergeSnapshot(t.Context(), tx, child, record.Merge{Number: 43, Head: retroHead(43), SHA: "merge-43",
					Base: "main", Repo: "sjawhar/legion", MergedAt: merge})
				return err
			})
			issue := issueRecord(t, r.pool, child)
			if issue.Merge.Number != 43 || issue.Merge.SHA != "merge-43" {
				t.Fatalf("premise: the snapshot of %s = %+v, want #43 at merge-43", child, issue.Merge)
			}
			if row, found := runRetroOf(t, r.pool, child, issue.Generation); !found || !row.startedAt.Equal(retroOpened) {
				t.Fatalf("premise: the run_retros row of %s = %+v (found %t), want its start at %s, after #43's merge", child, row, found, retroOpened.Format(time.RFC3339))
			}
			r.at(3 * time.Hour)
			r.owner(t, child, record.DoneStatus)
			if got := issueAt(t, r.pool, child); got != phase.Reviewing {
				t.Fatalf("after the owning architect's done on %s it stands in %s, want reviewing: its own merge, which main recorded, sets the done back as on main",
					child, got)
			}
			told := noticesOf(t, r.pool, "LEGION-208", "close-waits")
			setBack := func(n record.Notice) bool {
				return strings.Contains(n.Reason, "The daemon set your done on "+child+" back.")
			}
			if !slices.ContainsFunc(told, setBack) {
				t.Fatalf("the close-waits notices of LEGION-208 are %+v, want one that tells its architect its done on %s was set back", told, child)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t, newRetroRig(t))
		})
	}
}

func TestAnArchitectsDoneOnAChildsNextChangeAfterARelinkedEarlierRunMergeClosesIt(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	r := newRetroRig(t)
	r.seedOwner(t)
	relinkedEarlierRunMerge(t, r)
	if issue := issueRecord(t, r.pool, child); !record.OnNextChange(*issue) {
		t.Fatalf("premise: %s stands in %s with change %d at generation %d, want it on its next change", child, issue.Phase, issue.NextChange, issue.Generation)
	}

	r.at(5 * time.Hour)
	r.owner(t, child, record.DoneStatus)
	if issue := issueRecord(t, r.pool, child); issue.Phase != phase.Done || issue.NextChange != 0 {
		t.Fatalf("after the owning architect's done on %s it stands in %s with change %d open, want done with no change open: the owning architect's done "+
			"on a child on its next change closes it", child, issue.Phase, issue.NextChange)
	}
	told := noticesOf(t, r.pool, "LEGION-208", "close-waits")
	if slices.ContainsFunc(told, func(notice record.Notice) bool {
		return strings.Contains(notice.Reason, "The daemon set your done on "+child+" back.")
	}) {
		t.Fatalf("the close-waits notices of LEGION-208 are %+v, want none that tells its architect its done on %s was set back", told, child)
	}
	closed := "Session " + ownerSession + " closed " + child + " before the checks of its goal closed it."
	if messages := messageBodies(t, r.pool); !slices.ContainsFunc(messages, func(body string) bool { return strings.HasPrefix(body, closed) }) {
		t.Fatalf("messages = %q, want one that starts %q", messages, closed)
	}
	if check := productionCheck(t, r.pool, child); check != nil {
		t.Fatalf("after the owning architect's done on %s its check = %+v, want none: GitHub merged #43 before the run began", child, check)
	}
}

func TestAReadThatFindsAClearedLinkOpenRecordsItAndItHoldsTheClose(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, child, "LEGION-208", phase.Admitted, 43)
	firstStep(t, r.pool, r.engine, child)
	r.seq++
	mustSpend(t, "the link of "+linkedPR, r.apply("linked-6990", linkEvent(t, r.pool, child, "LEGION-208", r.seq, deployLink)))
	opened := linkRead(child, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "fix/deploy")
	opened.HeadSHA = retroHead(deployLink.Number)
	mustSpend(t, "the read of "+linkedPR, r.apply("read-6990", opened))
	r.at(time.Hour)
	r.person(t, child, "done")
	r.at(2 * time.Hour)
	closedInRun := deployClosed
	closedInRun.HeadSHA = retroHead(deployLink.Number)
	closedInRun.UpdatedAt = retroOpened.Add(2 * time.Hour)
	mustSpend(t, "the close of "+linkedPR, r.apply("closed-6990", closedInRun))
	if pr := storedPullRequest(t, r.pool, deployLink.Repo, deployLink.Number); pr == nil || pr.State != record.PullRequestClosed {
		t.Fatalf("premise: after its close %s is %+v, want it closed", linkedPR, pr)
	}
	r.at(3 * time.Hour)
	r.person(t, child, "todo")
	r.at(4 * time.Hour)
	closed := linkRead(child, deployLink.Repo, deployLink.Number, record.PullRequestClosed, "fix/deploy")
	closed.HeadSHA = retroHead(deployLink.Number)
	closed.UpdatedAt = closedInRun.UpdatedAt
	mustSpend(t, "the clear's read of "+linkedPR, r.apply("read-6990-cleared", clearsRead(t, r.pool, closed)))
	if pr := storedPullRequest(t, r.pool, deployLink.Repo, deployLink.Number); pr != nil {
		t.Fatalf("premise: after the clear's read %s is %+v, want no row: its close is the earlier run's", linkedPR, pr)
	}
	if links := storedLinks(t, r.pool, child); len(links) != 1 || !links[0].ClearedRead {
		t.Fatalf("premise: after the clear's read the links of %s are %+v, want %s marked read by it", child, links, linkedPR)
	}
	firstStep(t, r.pool, r.engine, child)

	r.at(4*time.Hour + 10*time.Minute)
	reopened := linkRead(child, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "fix/deploy")
	reopened.HeadSHA = retroHead(deployLink.Number)
	reopened.UpdatedAt = retroOpened.Add(4*time.Hour + 10*time.Minute)
	mustSpend(t, "a read of "+linkedPR+" that finds it open", r.apply("read-6990-reopened", reopened))
	if pr := storedPullRequest(t, r.pool, deployLink.Repo, deployLink.Number); pr == nil || pr.State != record.PullRequestOpen || !pr.Linked || pr.Issue != child {
		t.Fatalf("after a read finds %s open the record holds %+v, want it open, linked by %s", linkedPR, pr, child)
	}

	r.walkTo(t, child, phase.Merging)
	r.at(4*time.Hour + 30*time.Minute)
	mustSpend(t, "the merge of #43", r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43",
		HeadSHA: retroHead(43), MergedAt: retroOpened.Add(4*time.Hour + 30*time.Minute)}))
	stillOpen(t, r.pool, child, phase.Merging, "the merge of #43 while "+linkedPR+" is open")
	holdToldOnce(t, r.pool, child, linkedPR, "the merge of #43 while "+linkedPR+" is open")

	r.at(5*time.Hour + 10*time.Minute)
	merged := mergedDeployRead(child, retroOpened.Add(5*time.Hour), retroOpened.Add(5*time.Hour+time.Minute))
	merged.HeadSHA = retroHead(deployLink.Number)
	mustSpend(t, "a later read of "+linkedPR+", which sees its merge", r.apply("read-6990-merged", merged))
	if pr := storedPullRequest(t, r.pool, deployLink.Repo, deployLink.Number); pr == nil || pr.State != record.PullRequestMerged || pr.MergeSHA != "merge-6990" {
		t.Fatalf("after its merge %s is %+v, want it merged at merge-6990", linkedPR, pr)
	}
	closedDone(t, r.pool, child, "the merge of "+linkedPR)
	if got := storedIssue(t, r.pool, child).Merge; got.Repo != deployLink.Repo || got.Number != deployLink.Number {
		t.Fatalf("after the merge of %s the merge snapshot of %s = %+v, want %s, made after #43's", linkedPR, child, got, linkedPR)
	}
}
