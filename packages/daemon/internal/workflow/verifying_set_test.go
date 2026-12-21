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

// heldInVerifying fails the test unless key, after after, waits in verifying with no done written
// (closedDone), holds no slot, and its stored wait and close-wait.md name acme/deploy#6990, held
// as hold, as the one pull request that holds its close, rather than saying that nothing holds it.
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

// A pull request linked after the merge stood the issue in verifying holds its close there, as it
// would have held the move into verifying (dispatch://INFRA-5910 D4): every place that closes a
// merged issue holds the condition of the set. LEGION-208's own #42 merges at 09:00 with nothing of
// its set holding the close, so it waits in verifying. A person then links acme/deploy#6990, whose
// read is still owed, and the read of the issue's checks passes. The issue stays in verifying, no
// slot held, its stored wait and close-wait.md name #6990 as unread, and the architect is told of
// #6990 once; the read of #6990 then finds it open, which the wait names in its turn, and tells the
// architect nothing more. Two rows end the hold: the removal of the link, after which the read
// already made closes the issue, and the merge of #6990 at 10:00, which its read records, after
// which the issue closes at the next read of its checks.
//
// The fault it catches: a close in verifying that reads no pull request of the set (judgeClose
// over a predicate with no term of the set, takeLinks' judge returning for an issue that does not
// await its merge), under which the passing read closes the issue while #6990 holds it.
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
				// readTheChecks names its fact by the issue alone, and the fact of the passing read
				// above holds that name, so the read after this entry is applied under its own.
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

// A merge of the issue's set that GitHub made after the issue's own, recorded while the issue waits
// in verifying, is the merge its checks read (dispatch://INFRA-5910 D6, the newest merge of the set
// by GitHub's merge time): the issue's merge snapshot becomes that merge, and the read of its
// checks counts only where it began after (record.CloseFacts.Entered), so no read made at the
// earlier merge opens a check or closes the issue. LEGION-208's own #42 merges at 09:00 and the
// issue waits in verifying. A person links acme/deploy#6990, whose read finds it merged at 10:00. A
// read of the checks begun before that read is then applied and opens nothing; the next read opens
// the production check of #6990's merge and the one of #42's, each merge of the run having its own.
//
// The fault it catches: a merge in verifying that leaves the snapshot where the move into verifying
// wrote it (mergedNotOwn's judge returning for an issue that does not await its merge), under which
// the read made at #42's merge counts and opens the check of #42 alone, made an hour before #6990.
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
	if told := noticesOf(t, pool, root.Key, "close-waits"); len(told) != 2 ||
		!strings.HasPrefix(told[1].Reason, "Pull request "+linkedPR+" of "+root.Key+" merged. "+root.Key+" now waits in verifying for the checks of its goal") {
		t.Fatalf("after the merge of %s the close-waits notices of %s are %+v, want a second one that names the merge as %s", linkedPR, root.Key, told, linkedPR)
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

// The close-waits notice of an entry into verifying names, as owner/name#number, the merge whose
// checks the close reads, the issue's merge snapshot (dispatch://INFRA-5910 D6), and, where another
// pull request's merge made the move, names that one apart as the merge that made it. LEGION-208,
// in merging, links acme/deploy#6990, whose read finds it merged at 10:00; its own #42 then merges,
// with GitHub's merge time 09:00, and moves it into verifying at #6990's merge, made last.
//
// The fault it catches: a notice that names the merge as `#42` alone, the number of the merge that
// made the move, under which the architect reads the wait as on the issue's own merge while its
// checks are read at acme/deploy#6990's.
func TestTheCloseWaitsNoticeNamesTheMergeItsChecksRead(t *testing.T) {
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
	want := "Pull request sjawhar/legion#42 of " + root.Key + " merged. " + root.Key + " now waits in verifying for the checks of its goal at the merge of " +
		linkedPR + ", the newest merge of its pull requests by GitHub's merge time."
	if told := noticesOf(t, pool, root.Key, "close-waits"); len(told) != 1 || !strings.HasPrefix(told[0].Reason, want) {
		t.Fatalf("the close-waits notices of %s are %+v, want one that opens %q", root.Key, told, want)
	}
}

// relinkedEarlierRunMerge runs a member of r's tree into a next change whose own pull
// request merged in the run before: it starts its run with its own #43 open and links it, a person
// sets it done, GitHub then merges #43 into main, and a person sets it back to todo. Its work
// merged, so the todo starts one next change of it rather than a new run (nextChangeOf43),
// whose clear deletes the merged row
// (record.Store.ClearChangeGeneration), and the read of the link the clear queued records nothing
// of it; the change starts its first phase, which begins its run. A person then removes the link
// of #43 and adds it again, whose read records nothing of #43 either, since GitHub merged it
// before the change's run began (decision
// dispatch://INFRA-5910/comment/4247e846-a1ee-4a26-98d5-7ea34578bc64). It answers when GitHub made
// that merge, before that run began. The rig's clock stands at 4:30 past retroOpened.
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

// nextChangeOf43 fails the test unless the child, closed with its own sjawhar/legion#43 merged and
// then set back to todo by a person, stands on the next change that todo started, as
// StartNextChange writes it: generation 4, admitted with the status todo, its one change open, and
// following #43's merge at merge-43 (record.Issue.NextChangeFollows). A request for new work on a
// closed issue whose work merged starts one next change of that issue and never a new run of the
// whole tree. The merge event gave #43's base, so the merge history
// holds the base and the final head a change's branch starts from, and the request waits for no
// merge read (RouteRequest).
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

// earlierRunToldNothing fails the test if LEGION-209's architect was told, by after, of #43's merge
// as one of an earlier run (`pr-merged`, naming sjawhar/legion#43, that it merged before the run
// began): no fact of a run records a merge GitHub made before it began, neither a read of a link
// (earlierRunCause) nor a merge event delivered late (earlierRunChange), so none tells of one.
func earlierRunToldNothing(t *testing.T, pool *pgxpool.Pool, after string) {
	t.Helper()
	for _, notice := range noticesOf(t, pool, "LEGION-209", "pr-merged") {
		if strings.Contains(notice.Reason, "before this run of LEGION-209 began") {
			t.Fatalf("after %s LEGION-209's architect was told %q, want no notice of a merge of an earlier run", after, notice.Reason)
		}
	}
}

// lateMergeRecordedNothing fails the test unless what, the merge event of LEGION-209's own #43 just
// applied, recorded nothing of #43, whose merge a leave places at merge, before the run began: the
// record holds no row of #43 and marks no link, LEGION-209 stands where it stood (standing), and
// its architect is told nothing of #43. It then opens LEGION-209's own #44 on legion/LEGION-209,
// twenty minutes past the rig's clock, which the run goes on with.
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

// The issue's own merge that GitHub made before the run began is no merge of that run
// (dispatch://INFRA-5910 D6): no fact of the run records it, so no read there opens the check of a
// merge of an earlier run. Three rows bring the child's next run, or its next change, its own #43,
// merged before the run began:
//
//   - a link removed and added again (relinkedEarlierRunMerge): a person's todo after #43 merged
//     into main starts the child's next change rather than a new run,
//     and the read of the new link records nothing of #43, merged at 11:00 in the run before, the
//     change's run having begun at 13:00; the change opens its own #44 on the child's branch, and
//     the architect is told nothing of #43;
//   - a merge event of a row the clear kept open: a person sets LEGION-209 done while #43 is open,
//     GitHub merges it at 11:00 and its event does not reach the daemon then, and a person sets
//     LEGION-209 back to todo, whose clear keeps #43's open row; the next run begins at 13:00, and
//     #43's merge event, delivered late, records nothing of #43 (decision
//     dispatch://INFRA-5910/comment/79bdb032-dba3-46c4-9d5d-3571b2c0bf3e): its row goes as a clear
//     takes a row, LEGION-209 stays where it stands, and the architect is told nothing of #43; the
//     run opens its own #44 on legion/LEGION-209;
//   - a merge event of a row closed while the run had no start: after the re-entry #43 closes at
//     11:10, which the record holds, GitHub reopens it and merges it at 11:20 and neither event
//     reaches the daemon then; the next run begins at 12:00, and the merge event, delivered late,
//     finds #43 closed and records nothing of it, as of an open row.
//
// The run then reaches merging: LEGION-209 stays there, waiting for a merge of its run, the read of
// its checks opens nothing, and neither that move nor the boot's sweep tells the architect of a
// merge of an earlier run.
//
// A fourth row holds the time a merge event places its merge by, GitHub's merged_at alone: a merge
// event with no merged_at counts in the run. A row the clear kept open, whose head GitHub last
// changed at 09:30, merges in the next run, begun at 13:00, and its merge event carries no merged_at.
// The head's last change is a bound below the merge's time, not that time, so the event records #43
// merged, LEGION-209 stands where it stood, and its architect is told of that merge outside merging
// (`pr-merged`). The run then reaches merging, and the entry into merging moves LEGION-209 into
// verifying on #43's merge: the leave counts the same unknown-time merge as its event
// (madeInRun), without substituting the older head update or requiring the snapshot fallback.
// The read of its checks opens the check of #43 at merge-43, and the architect is told of no merge
// of an earlier run.
//
// The faults it catches: a read or a merge event that records the merge of an earlier run, of a
// row the record holds open or closed, under which the row stands merged for every reader of a
// merged row (the leave, PhaseFinished, pickOwnRow), the architect is told of it, and the entry
// into merging takes a merge that counts for no leave of the run (closeMerged with
// newestMergeOfRun finding none) as main does, under which the issue waits in verifying on that
// merge and the read there opens the check of #43; and a merge event with no merged_at placed by
// the head's last change, under which it records nothing of the run's own merge and the issue waits
// in merging with no way out.
func TestAnOwnMergeOfAnEarlierRunMovesNothingIntoVerifying(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	for _, tc := range []struct {
		name string
		// drive starts LEGION-209's next run with #43 of the run before as the row answers, and
		// answers when GitHub merged #43, as a leave times that merge.
		drive func(t *testing.T, r *retroRig) time.Time
		// end, where set, follows drive in place of the run's way into merging that moves nothing
		// into verifying, merge being what drive answered.
		end func(t *testing.T, r *retroRig, merge time.Time)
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

// The issue's own merge that GitHub made while its run had no start counts then, as main's rule has
// it for a run that leaves before its first phase (dispatch://INFRA-5910 D6; decision
// dispatch://INFRA-5910/comment/8ab5708d-fe20-45ad-b097-165781bcf5ef), so its event records the
// merge, and it stays the run's merge once the run's first phase writes the start (decision
// dispatch://INFRA-5910/comment/0d33da28-d342-4987-8e3d-3796f2b7b54a): the entry into merging on
// that pull request, already merged, moves the issue into verifying, as on main (D4), and the check
// verifying opens is of that merge. LEGION-209 starts its run with its own #43 open, a person sets
// it done and then back to todo, whose clear keeps #43's open row; GitHub merges #43 at 11:20,
// while LEGION-209 stands admitted with no start of its next run, and the event records that
// merge. The next run's first phase starts at 12:00 and writes the run's start at 11:20, the time
// of that merge (runStart), and the run reaches merging: LEGION-209 moves into verifying on #43's
// merge, and the read of its checks opens the check of #43 at merge-43.
//
// The fault it catches: a first phase that writes the run's start after the merge the run counted
// while it had no start, under which that merge counts for no leave of the run (madeInRun), the
// entry into merging finds no merge of the run (newestMergeOfRun), and the issue waits in merging
// with no way out.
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

// releaseBeforeMergeInVerifying seeds LEGION-209 of r's tree with the record a release before this
// one leaves of an own merge GitHub made before the start that release wrote of the run: its run
// starts at 09:00, and its record then holds its own #43 merged at 08:00. The run reaches merging,
// and the entry into merging moves LEGION-209 into verifying on #43's merge, as on main.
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

// checkOf43 fails the test unless LEGION-209's production check, after after, is the check of its
// own sjawhar/legion#43 at merge-43.
func checkOf43(t *testing.T, r *retroRig, after string) {
	t.Helper()
	if check := productionCheck(t, r.pool, "LEGION-209"); check == nil || check.Repo != "sjawhar/legion" || check.Number != 43 || check.MergeSHA != "merge-43" {
		t.Fatalf("after %s the check of LEGION-209 = %+v, want the check of sjawhar/legion#43 at merge-43", after, check)
	}
}

// A merged row that a release before this one wrote, whose merge GitHub made before the start that
// release wrote of the run, is a merge in hand that counts for no leave of the run (madeInRun):
// main records every merge, among them an own merge GitHub made while the run had no start, and
// writes the start at the first phase, after it, while this release writes that start no later
// than the merge (runStart) and records no merge that GitHub's own time places before the run
// (earlierRunChange, earlierRunCause). A merge with no merged_at instead counts directly in the
// run, without substituting head_updated_at or requiring the snapshot fallback (the fourth row
// of TestAnOwnMergeOfAnEarlierRunMovesNothingIntoVerifying). An issue that runs at the release keeps
// its work and its phase (dispatch://INFRA-5910 D10; decisions
// dispatch://INFRA-5910/comment/a846b6dc-2461-4a95-8b68-654e77f96dc4,
// dispatch://INFRA-5910/comment/43272276-9769-4e4d-8951-a7841325e1ee and
// dispatch://INFRA-5910/comment/8fb0bf13-1fca-4ec7-ab04-13330c71b03c), so there main's rule
// decides: the merge in hand moves the issue as on main (closeMerged), and a leave that finds no
// merge of the run, and the door of an architect's done on a child, take the merge the issue's
// snapshot names, where the record still holds its row merged (heldSnapshotMerge). Four rows:
//
//   - the entry into merging (releaseBeforeMergeInVerifying): LEGION-209 moves into verifying on
//     #43's merge, made at 08:00 before its run's start at 09:00, and the read of its checks opens
//     the check of #43 at merge-43;
//   - a person's done while LEGION-209 waits in verifying on that merge, before the first read of
//     its checks: the leave opens the check of #43 at merge-43;
//   - a done after a rerun whose clear deleted the merged row: LEGION-209's run starts with its own
//     #43 open, a person sets it done, GitHub then merges #43 into main, and a person sets it back
//     to todo, which starts its next change since its work merged; the
//     change's clear deletes #43's merged row and keeps its merge as the snapshot, which the change
//     follows; a person sets it done with no merge in the change: no check opens, though the
//     snapshot names #43's merge;
//   - an architect's done on a child running at the release: LEGION-209 stands in reviewing, its
//     run started at 09:00, and its record holds its own #43 merged at 08:00 and the snapshot of
//     that merge, as main leaves them; the root's architect writes done on it: the done is set back
//     and the architect told so, and LEGION-209 stays in reviewing, as on main.
//
// The faults it catches: an entry into merging that takes that merge in hand with no merge of the
// run (closeMerged with newestMergeOfRun finding none) and reads no merge, under which the fact
// fails, or moves the issue nowhere, under which it waits in merging with no way out; a leave that
// finds no merge of the run and takes none, under which the done opens no check; a leave that
// takes the snapshot's merge whatever the record holds, under which the done on the next change
// opens the check of the run before's merge; and a door that counts the issue's own merge by
// madeInRun alone (mergedThisGeneration), under which the architect's done stands on a child whose
// merge the leave takes, and the child leaves with the check of a merge its door said it never
// made.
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

// The owning architect's done on a child's next change that a person's request started is set
// back (D16, door 7; closesByChecks): the change's work is the merged work, which its checks or a
// person close, and the owning architect does not end a person's request alone.
// The child's own #43 merged after a person's done, and a person's
// todo then started its next change rather than a new run (R1). A link of #43 removed and added
// again is read with nothing recorded of #43, which GitHub merged before the change's run began
// (relinkedEarlierRunMerge). The root's architect then
// writes done on the child: the done is set back, the child stays out of done, the root's
// architect is told so (setBackAndJudge), and the set-back opens no check of #43.
//
// The faults it catches: a read that records the child's merge of the run before; a door that lets
// the owning architect's done stand on a next change (closesByChecks without record.OnNextChange),
// under which the child leaves the workflow and ends a person's request alone; and a set-back whose
// judgement opens the check of a merge GitHub made before the change's run began.
func TestAnArchitectsDoneOnAChildsNextChangeAfterARelinkedEarlierRunMergeIsSetBack(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	r := newRetroRig(t)
	r.seedOwner(t)
	relinkedEarlierRunMerge(t, r)

	r.at(5 * time.Hour)
	r.owner(t, child, record.DoneStatus)
	if issue := issueRecord(t, r.pool, child); issue.Phase == phase.Done || issue.Status == record.DoneStatus {
		t.Fatalf("after the owning architect's done on %s it stands in %s at %s, want it out of done: the owning architect's done on a next change "+
			"a person's request started is set back, since its checks or a person close it", child, issue.Phase, issue.Status)
	}
	told := noticesOf(t, r.pool, "LEGION-208", "close-waits")
	setBack := 0
	for _, notice := range told {
		if strings.Contains(notice.Reason, "The daemon set your done on "+child+" back.") {
			setBack++
		}
	}
	if setBack != 1 {
		t.Fatalf("the close-waits notices of LEGION-208 are %+v, want one that tells its architect its done on %s was set back", told, child)
	}
	if check := productionCheck(t, r.pool, child); check != nil {
		t.Fatalf("after the owning architect's done on %s its check = %+v, want none: GitHub merged #43 before the run began", child, check)
	}
}

// A link marked read with nothing recorded (record.PullRequestLink.ClearedRead), its pull request
// closed in the run before (D3), is read again as any link once a read finds the pull request open
// (dispatch://INFRA-5910/comment/512298e9-4147-4624-81b8-6838d96cd4c7): that read records the row,
// and the open pull request holds the issue's close again; its merge, which a later read of the
// link is the one to see (the boot's, or a link change's), is recorded as any merge, and the close
// goes on at it. LEGION-209 links acme/deploy#6990 in its run, a person sets it done, and #6990
// closes unmerged. A person sets LEGION-209 back to todo: the clear's read finds #6990 closed,
// records nothing and marks the link. The next run starts, and a read finds #6990 reopened. The run
// reaches merging and its own #43 merges: #6990 holds the close. GitHub then merges #6990, and the
// daemon hears it from a later read of the link, which moves LEGION-209 into verifying at #6990's
// merge, made last.
//
// The faults it catches: a read that records nothing of a pull request it finds open on a link so
// marked, under which the open pull request holds no close; and a later read of such a link that
// still takes it for the earlier run's, under which its merge is suppressed and the close waits on
// a row recorded open for ever.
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
	if got := storedIssue(t, r.pool, child); got.Status != "retro" {
		t.Fatalf("after the linked merge the child stands at %s, want the retro its merger chose, not the earlier todo observation", got.Status)
	}
	if got := storedIssue(t, r.pool, child).Merge; got.Repo != deployLink.Repo || got.Number != deployLink.Number {
		t.Fatalf("after the merge of %s the merge snapshot of %s = %+v, want %s, made after #43's", linkedPR, child, got, linkedPR)
	}
}
