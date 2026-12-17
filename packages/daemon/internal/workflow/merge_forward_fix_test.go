package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A fix holds the branch of its task from its opening until its way is taken, and nothing else
// pushes there meanwhile: a confirmed conflict waits for the fix, a merge forward the implementer
// owes when the fix opens, an ask that still stands, is the fix's own first work, and the way after
// the fix reads the conflict again. These tests read the merge-forward rows' kinds, steps, roles
// and heads, the record's ask, the fix's typed start facts and the steps' records, never a
// sentence.

// unreadRules are base rules the daemon could not read, under which R0 acts on every confirmed
// conflict (classify.ConflictNeedsMerge).
var unreadRules = &record.BaseRules{Unread: "HTTP 502"}

// ownedByFix1 names fix 1 of task a of LEGION-208's generation 1 as a merge forward's owner.
var ownedByFix1 = &record.MergeForwardFix{Generation: 1, Task: "a", Number: 1}

// conflictRecorded writes on LEGION-208's pull request that its head is held in a confirmed
// conflict with main, as two CONFLICTING reads a minute apart leave it (mergeability); green says
// whether the settlement standing on the head reads the base's required check ci green there.
func (r *fixRig) conflictRecorded(head string, green bool) {
	r.t.Helper()
	pr := recordedPR(r.t, r.pool, "LEGION-208")
	pr.Base, pr.ConflictingHead = "main", head
	if green {
		pr.CheckedHead, pr.CheckRuns = head, []record.AttemptRun{{Name: "ci", ID: 1, Head: head, Conclusion: record.RunSucceeded}}
	}
	seedPR(r.t, r.pool, pr)
}

// conflictRead is one read of LEGION-208's pull request finding head CONFLICTING with main, with
// the base's rules as the daemon read them, applied as the event id.
func (r *fixRig) conflictRead(id, head string, rules *record.BaseRules) {
	r.t.Helper()
	if result := r.apply(id, intake.PullRequestMergeability{Repo: statesRepo, Number: 42, Base: "main", HeadSHA: head,
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, Rules: rules}); result.Refusal != nil {
		r.t.Fatalf("the conflicting read %s was refused: %+v", id, result.Refusal)
	}
}

// asked is the merge forward LEGION-208's pull request record holds now, nil for none.
func (r *fixRig) asked() *record.MergeForward {
	r.t.Helper()
	return recordedPR(r.t, r.pool, "LEGION-208").MergeForward
}

// deliveries is, for each merge-forward message the outbox holds, why the executor would finish it
// undelivered at its next attempt (MergeForwardAt), "" for one it would deliver.
func (r *fixRig) deliveries() []string {
	r.t.Helper()
	var whys []string
	for _, message := range mergeForwardMessages(r.t, r.pool) {
		applyInTx(r.t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
			_, _, why, err := MergeForwardAt(ctx, r.engine.store, tx, r.engine.cfg.Deployment, "LEGION-208", message)
			whys = append(whys, why)
			return err
		})
	}
	return whys
}

// A confirmed conflict at the head while a fix of the task holds its branch asks nobody: a
// CONFLICTING read of X, the record's confirmed conflicting head, writes no merge-forward row of
// any step, no checks-red notice and no ask on the record, with fix 1 running beside the review,
// with fix 1 reading its job, and with fix 1 ended and its way pending. The record keeps the
// conflicting head. Its red is the rule before, a conflict asked whether or not a fix holds the
// branch (mergeForward): the implementer is then asked at X.
func TestAConflictBesideAFixAsksNoMergeForward(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		given func(r *fixRig)
	}{
		{name: "fix 1 runs", given: func(r *fixRig) {
			r.readJob(intake.FixJobRead{Name: "unit", URL: fixPage})
			assertStrings(r.t, "the fixes", r.fixes(), []string{fixOf(1, "running", "k-ci")})
		}},
		{name: "fix 1 reads its job", given: func(r *fixRig) {
			assertStrings(r.t, "the fixes", r.fixes(), []string{fixOf(1, "reading", "k-ci")})
		}},
		{name: "fix 1 ended, its way pending", given: func(r *fixRig) {
			r.readJob(intake.FixJobRead{Name: "unit", URL: fixPage})
			if result := r.apply("fix-done", fixCompletion(fixHead)); result.Refusal != nil {
				r.t.Fatalf("the fix's completion was refused: %+v", result.Refusal)
			}
			if fix := r.latestFix(); fix.State != record.FixEnded || fixWay(fix.Way) != wayPending {
				r.t.Fatalf("the fix = %+v, want it ended with its way pending while the review runs", fix)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := reviewing(t)
			r.fails(fixHead, "k-ci")
			tc.given(r)
			r.conflictRecorded(fixHead, false)
			r.conflictRead("conflict", fixHead, unreadRules)
			if messages := mergeForwardMessages(t, r.pool); len(messages) != 0 {
				t.Fatalf("merge-forward messages %+v, want none while the fix holds the branch", messages)
			}
			if told := capNotices(t, r.pool, "checks-red"); told != 0 {
				t.Fatalf("%d checks-red notices, want none while the fix holds the branch", told)
			}
			// classify.ConflictDefersForRound's rule beside a fix: a conflict confirmed in reviewing
			// asks nobody and defers for the round, and the phase's own worker is told of it once,
			// whatever else is read at the head; a second read of the same head tells it nothing more.
			told := r.told(claim.RoleReviewer)
			r.conflictRead("conflict-again", fixHead, unreadRules)
			if again := r.told(claim.RoleReviewer); len(told) != 1 || len(again) != len(told) {
				t.Fatalf("the reviewer's messages = %q, and %q after a second read of the same head; want the one conflict notice, told once", told, again)
			}
			if facts := r.startFactsIn(phase.Implementing); facts.MergeHead != "" || facts.MergeBase != "" {
				t.Fatalf("the fix's start facts = %+v, want no merge: the fix takes a merge only where an ask stands", facts)
			}
			pr := recordedPR(t, r.pool, "LEGION-208")
			if pr.MergeForward != nil || pr.ConflictingHead != fixHead {
				t.Fatalf("the record holds merge forward %+v and conflicting head %q, want no ask and %s still conflicting", pr.MergeForward, pr.ConflictingHead, fixHead)
			}
		})
	}
}

// askedOfImplementer is LEGION-208 on `implementer tester reviewer`, standing at its implementer
// step, with the record's confirmed conflict at X asked of the implementer there: the ask, and no
// hold, since the role asked is the role that works.
func askedOfImplementer(t *testing.T, engine *Engine) *fixRig {
	t.Helper()
	r := newFixRig(t, engine, []string{"implementer", "tester", "reviewer"})
	assertPhase(t, r.pool, phase.Implementing)
	r.conflictRecorded(fixHead, false)
	r.conflictRead("conflict", fixHead, unreadRules)
	if asked := r.asked(); asked == nil || asked.Head != fixHead || asked.Asked() != claim.RoleImplementer || asked.Landed != "" || asked.Fix != nil {
		t.Fatalf("the record's merge forward = %+v, want an ask of %s to the implementer, not landed and taken by no fix", asked, fixHead)
	}
	return r
}

// askedInPlanning is LEGION-208 on `implementer planner tester`, standing at its planner's step
// after the implementer, with the record's confirmed conflict at X asked there, the base's rules
// unread: the base's rules decide a confirmed conflict in that step (classify.ConflictNeedsMerge),
// so the implementer is asked and the planner held, as in
// TestAPlannerAfterTheImplementerIsHeldAndFenced, and the ask still stands when a fix opens there.
func askedInPlanning(t *testing.T, engine *Engine) *fixRig {
	t.Helper()
	r := newFixRig(t, engine, []string{"implementer", "planner", "tester"}, TriggerImplementationReady)
	assertPhase(t, r.pool, phase.Planning)
	r.conflictRecorded(fixHead, false)
	r.conflictRead("conflict", fixHead, unreadRules)
	if asked := r.asked(); asked == nil || asked.Head != fixHead || asked.Asked() != claim.RoleImplementer || asked.Phase != phase.Planning ||
		asked.Withdrawn || asked.Landed != "" || asked.Fix != nil {
		t.Fatalf("the record's merge forward = %+v, want an ask of %s to the implementer made in planning, standing, not landed and taken by no fix", asked, fixHead)
	}
	if messages := mergeForwardMessages(t, r.pool); len(messages) != 2 ||
		messages[0].Role != claim.RoleImplementer || messages[0].Step != record.MergeForwardAsk || messages[0].Head != fixHead ||
		messages[1].Role != claim.RolePlanner || messages[1].Step != record.MergeForwardHold || messages[1].Head != fixHead {
		t.Fatalf("merge-forward messages %+v, want the implementer's ask and the planner's hold at %s", messages, fixHead)
	}
	return r
}

// A fix that opens while the implementer owes the merge forward of the head, an ask that still
// stands, takes that merge as its own first work: the fix opens at once, its job read stands, and
// its failure row names it; the record's ask names the fix (record.MergeForward.Fix), so each
// message of that ask still queued ends undelivered; the fix's start facts hold the ask's head and
// base; and the synchronize of the fix's one end push records the ask landed there, asking no
// review and starting no second writer of the branch. An ask the move out of implementing withdrew
// (withdrawUnowed) no longer stands: the fix takes nothing, its task asks no merge, the withdrawal
// is still delivered, and the fix ending with no commit counts no return.
//
// The control, kept: a fix that opens with no owed merge holds none. Its reds are the rule that
// withheld the fix while a merge is owed (openFix), under which no fix opens; the owed merge left
// out of the fix's start facts (fixFacts), under which those facts hold no merge; the ask left
// untaken by the fix (takeOwedMerge), under which the record's ask names no fix; and a withdrawn
// ask taken (owedMerge), under which the withdrawn case's fix takes it.
func TestAFixTakesTheMergeItsAgentOwes(t *testing.T) {
	t.Parallel()
	t.Run("the takeover, of an ask standing in a planner's step after the implementer", func(t *testing.T) {
		r := askedInPlanning(t, returnEngine())
		queued := len(mergeForwardMessages(t, r.pool))
		implementerStarts := len(r.startsOf(claim.RoleImplementer))
		r.fails(fixHead, "k-ci")
		assertStrings(t, "the fixes", r.fixes(), []string{fixOf(1, "reading", "k-ci")})
		if reads := r.jobReads(); len(reads) != 1 {
			t.Fatalf("job reads %+v, want one", reads)
		}
		assertStrings(t, "the failures", r.failures(), []string{failureOf("k-ci", "fix", 1)})
		if asked := r.asked(); asked == nil || asked.Fix == nil || *asked.Fix != *ownedByFix1 || asked.Landed != "" {
			t.Fatalf("the record's merge forward = %+v, want the ask taken by fix 1, not landed", asked)
		}
		for i, why := range r.deliveries() {
			if why == "" {
				t.Fatalf("merge-forward message %d of %+v would be delivered, want every message of the taken ask finished undelivered", i, mergeForwardMessages(t, r.pool))
			}
		}

		r.readJob(intake.FixJobRead{Name: "unit", URL: fixPage})
		if facts := r.startFactsIn(phase.Implementing); !facts.Own || facts.Fix != 1 || facts.MergeHead != fixHead || facts.MergeBase != "main" {
			t.Fatalf("the fix's start facts = %+v, want fix 1's own, owing the merge of main at %s", facts, fixHead)
		}
		if starts := r.fixStarts(); len(starts) != 1 {
			t.Fatalf("fix starts %+v, want one", starts)
		}

		r.fixPushes(headTwo)
		if asked := r.asked(); asked == nil || asked.Landed != headTwo || asked.Fix == nil || *asked.Fix != *ownedByFix1 {
			t.Fatalf("the record's merge forward = %+v, want fix 1's merge landed at %s", asked, headTwo)
		}
		if result := r.apply("fix-done", fixCompletion(headTwo)); result.Refusal != nil {
			t.Fatalf("the fix's completion was refused: %+v", result.Refusal)
		}
		if got := len(mergeForwardMessages(t, r.pool)); got != queued {
			t.Fatalf("merge-forward messages %+v, want only the %d queued before the fix took the ask", mergeForwardMessages(t, r.pool), queued)
		}
		if starts, fixStarts := r.startsOf(claim.RoleImplementer), r.fixStarts(); len(starts) != implementerStarts || len(fixStarts) != 1 {
			t.Fatalf("implementer starts %+v and fix starts %+v, want no start of the implementer beside fix 1's: no second writer of the branch", starts, fixStarts)
		}
	})

	t.Run("no fix takes an ask the move out of implementing withdrew", func(t *testing.T) {
		r := askedOfImplementer(t, returnEngine())
		move(t, r.pool, r.engine, "LEGION-208", TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		move(t, r.pool, r.engine, "LEGION-208", TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
		queued := len(mergeForwardMessages(t, r.pool))
		if queued != 2 {
			t.Fatalf("merge-forward messages %+v, want the ask made in implementing and its withdrawal on the move out of it", mergeForwardMessages(t, r.pool))
		}
		implementerStarts := len(r.startsOf(claim.RoleImplementer))
		r.fails(fixHead, "k-ci")
		assertStrings(t, "the fixes", r.fixes(), []string{fixOf(1, "reading", "k-ci")})
		if asked := r.asked(); asked == nil || !asked.Withdrawn || asked.Fix != nil || asked.Landed != "" {
			t.Fatalf("the record's merge forward = %+v, want the withdrawn ask taken by no fix, not landed", asked)
		}
		messages := mergeForwardMessages(t, r.pool)
		for i, why := range r.deliveries() {
			if withdrawal := messages[i].Step == record.MergeForwardWithdrawn; withdrawal != (why == "") {
				t.Fatalf("merge-forward message %d of %+v answers %q at its next attempt; want the withdrawal delivered and the ask, owed to no role, not", i, messages, why)
			}
		}

		r.readJob(intake.FixJobRead{Name: "unit", URL: fixPage})
		if facts := r.startFactsIn(phase.Implementing); !facts.Own || facts.Fix != 1 || facts.MergeHead != "" || facts.MergeBase != "" {
			t.Fatalf("the fix's start facts = %+v, want fix 1's own, owing no merge", facts)
		}
		if result := r.apply("fix-done", fixCompletion(fixHead)); result.Refusal != nil {
			t.Fatalf("the fix's completion with no commit was refused: %+v", result.Refusal)
		}
		if got := len(mergeForwardMessages(t, r.pool)); got != queued {
			t.Fatalf("merge-forward messages %+v, want only the %d queued before the fix", mergeForwardMessages(t, r.pool), queued)
		}
		if starts, fixStarts := r.startsOf(claim.RoleImplementer), r.fixStarts(); len(starts) != implementerStarts || len(fixStarts) != 1 {
			t.Fatalf("implementer starts %+v and fix starts %+v, want no start of the implementer beside fix 1's", starts, fixStarts)
		}
		testerStarts, reviewerStarts := len(r.startsOf(claim.RoleTester)), len(r.startsOf(claim.RoleReviewer))
		r.move(TriggerReviewApproved, "", reviewReport("approved"))
		r.assertRunEnded(3, 1, ResultPassed, 0)
		if fix := r.latestFix(); fixWay(fix.Way) != wayOn {
			t.Fatalf("the fix = %+v, want way %d taken after the review ended", fix, wayOn)
		}
		if counts := r.counts(); counts.Pass != 0 {
			t.Fatalf("the task counts %+v after the way was taken, want no return: the fix made no commit", counts)
		}
		if got := len(r.startsOf(claim.RoleTester)); got != testerStarts {
			t.Fatalf("tester starts %+v, want the same %d starts after the way was taken", r.startsOf(claim.RoleTester), testerStarts)
		}
		if got := len(r.startsOf(claim.RoleReviewer)); got != reviewerStarts {
			t.Fatalf("reviewer starts %+v, want the same %d starts after the way was taken", r.startsOf(claim.RoleReviewer), reviewerStarts)
		}
	})

	for _, delivery := range []struct {
		name      string
		pushFirst bool
		secondFix bool
	}{
		{name: "push before completion", pushFirst: true},
		{name: "completion and way before synchronize"},
		{name: "a later fix before synchronize", secondFix: true},
	} {
		for _, later := range []string{"synchronize", "reopen"} {
			t.Run(delivery.name+"/a withdrawn ask stays unlanded after a later "+later, func(t *testing.T) {
				r := askedOfImplementer(t, returnEngine())
				move(t, r.pool, r.engine, "LEGION-208", TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
				pr := recordedPR(t, r.pool, "LEGION-208")
				pr.MergeForward.Earlier = []record.LandedMergeForward{{Head: leftHead, Landed: fixHead}}
				seedPR(t, r.pool, pr)
				r.fails(fixHead, "k-ci")
				if asked := r.asked(); asked == nil || !asked.Withdrawn || asked.Fix != nil || asked.Landed != "" {
					t.Fatalf("the fix took the withdrawn ask: %+v", asked)
				}
				r.readJob(intake.FixJobRead{Name: "unit", URL: fixPage})
				if facts := r.startFactsIn(phase.Implementing); !facts.Own || facts.Fix != 1 || facts.MergeHead != "" || facts.MergeBase != "" {
					t.Fatalf("the fix's start facts = %+v, want fix 1's own, owing no merge", facts)
				}
				queued := len(mergeForwardMessages(t, r.pool))
				if delivery.pushFirst {
					r.fixPushes(headTwo)
					if asked := r.asked(); asked == nil || asked.Fix != nil || asked.Landed != "" ||
						asked.PassedByFix == nil || *asked.PassedByFix != *ownedByFix1 {
						t.Fatalf("the fix's push left ask %+v, want it passed by fix 1 without a landing or takeover", asked)
					}
				}
				if result := r.apply("fix-done", fixCompletion(headTwo)); result.Refusal != nil {
					t.Fatalf("the fix's completion was refused: %+v", result.Refusal)
				}
				if asked := r.asked(); asked == nil || asked.Fix != nil || asked.Landed != "" ||
					asked.PassedByFix == nil || *asked.PassedByFix != *ownedByFix1 {
					t.Fatalf("the fix's completion left ask %+v, want it passed by fix 1 without a landing or takeover", asked)
				}
				entry := roleEntryOf(t, r.pool, r.engine, "LEGION-208", claim.RoleTester).Entry.Entry
				r.at(fixHead, stateOf("k-unit", stateYes, "", "tester"), ciPassing("k-ci2"))
				if result := r.testerCompletesAt(fixHead, "test-at-x"); result.Refusal != nil {
					t.Fatalf("the tester's report at X was refused: %+v", result.Refusal)
				}
				r.assertRunEnded(2, 1, ResultPassed, 0)
				var rerun []record.SuperviseRequest
				for _, start := range r.startsOf(claim.RoleTester) {
					if start.Entry > entry {
						rerun = append(rerun, start)
					}
				}
				if len(rerun) != 1 || rerun[0].Entry != entry+1 || rerun[0].MoveTo != headTwo {
					t.Fatalf("tester starts after entry %d: %+v, want one rerun at %s", entry, rerun, headTwo)
				}
				testerStarts := len(r.startsOf(claim.RoleTester))
				if counts := r.counts(); counts.Pass != 1 {
					t.Fatalf("the task counts %+v, want exactly one return", counts)
				}
				if fix := r.latestFix(); fixWay(fix.Way) != wayAfterFix {
					t.Fatalf("the fix = %+v, want way %d taken", fix, wayAfterFix)
				}
				if delivery.secondFix {
					r.fails(fixHead, "k-ci2")
					if fix := r.latestFix(); fix.Fix != 2 || fix.Head != fixHead || fix.State != record.FixReading {
						t.Fatalf("the later fix = %+v, want fix 2 reading its job at X before fix 1's synchronize", fix)
					}
					if result := r.apply("second-fix-job", intake.FixJobRead{Key: "LEGION-208", Generation: 1, Task: "a",
						Fix: 2, Name: "unit", URL: fixPage}); result.Refusal != nil {
						t.Fatalf("the second fix's job read was refused: %+v", result.Refusal)
					}
				}
				if !delivery.pushFirst {
					r.fixPushes(headTwo)
				}
				if asked := r.asked(); asked == nil || asked.Fix != nil || asked.Landed != "" ||
					asked.PassedByFix == nil || *asked.PassedByFix != *ownedByFix1 {
					t.Fatalf("the synchronize changed the ask passed by fix 1: %+v", asked)
				}
				if delivery.secondFix {
					completion := fixCompletion(headTwo)
					completion.Fix, completion.HandoffRecord = 2, "second-fix-done"
					if result := r.apply("second-fix-done", completion); result.Refusal != nil {
						t.Fatalf("the second fix's completion was refused: %+v", result.Refusal)
					}
					r.at(headTwo, stateOf("k-unit", stateYes, "", "tester"), ciPassing("k-ci"), ciPassing("k-ci2"))
					if result := r.testerCompletesAt(headTwo, "test-at-y"); result.Refusal != nil {
						t.Fatalf("the tester's report beside the second fix was refused: %+v", result.Refusal)
					}
					if fix := r.latestFix(); fix.Fix != 2 || fixWay(fix.Way) != wayAfterFix {
						t.Fatalf("the later fix = %+v, want fix 2's way taken before the next move", fix)
					}
				} else {
					if counts := r.counts(); counts.Pass != 1 {
						t.Fatalf("the task counts %+v after synchronize, want exactly one return", counts)
					}
					if starts := r.startsOf(claim.RoleTester); len(starts) != testerStarts {
						t.Fatalf("tester starts after synchronize: %+v, want the same %d starts", starts, testerStarts)
					}
				}
				switch later {
				case "reopen":
					pr := recordedPR(t, r.pool, "LEGION-208")
					pr.State = record.PullRequestClosed
					seedPR(t, r.pool, pr)
					if result := r.apply("later-reopen", intake.PullRequestOpened{Repo: statesRepo, Number: 42, Branch: "legion/LEGION-208",
						Base: "main", HeadSHA: headThree, Reopened: true}); result.Refusal != nil {
						t.Fatalf("the later reopen was refused: %+v", result.Refusal)
					}
				case "synchronize":
					if result := r.apply("later-sync", intake.PullRequestSynchronized{Repo: statesRepo, Number: 42, Branch: "legion/LEGION-208",
						Before: headTwo, HeadSHA: headThree}); result.Refusal != nil {
						t.Fatalf("the later synchronize was refused: %+v", result.Refusal)
					}
				}
				if asked := r.asked(); asked == nil || asked.Head != fixHead || asked.Fix != nil || asked.Landed != "" ||
					asked.PassedByFix == nil || *asked.PassedByFix != *ownedByFix1 ||
					len(asked.Earlier) != 1 || asked.Earlier[0].Head != leftHead || asked.Earlier[0].Landed != fixHead || asked.Earlier[0].Fix != nil {
					t.Fatalf("the later move changed the passed ask or its prior ordinary landing: %+v", asked)
				}
				if got := len(mergeForwardMessages(t, r.pool)); got != queued {
					t.Fatalf("merge-forward messages %+v, want only the %d queued before the fix's push", mergeForwardMessages(t, r.pool), queued)
				}
				if pr := recordedPR(t, r.pool, "LEGION-208"); pr.HeadSHA != headThree {
					t.Fatalf("the later move left head %s, want %s", pr.HeadSHA, headThree)
				}
				if code := refusalCode(r.testerCompletesAt(leftHead, "test-before-x-again")); code != "HANDOFF_HEAD_MERGED_FORWARD" {
					t.Fatalf("the preserved ordinary landing's completion fence answered %q, want HANDOFF_HEAD_MERGED_FORWARD", code)
				}
			})
		}
	}

	t.Run("control: an ordinary merge of a withdrawn ask keeps its fence", func(t *testing.T) {
		r := askedOfImplementer(t, returnEngine())
		move(t, r.pool, r.engine, "LEGION-208", TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		if result := r.apply("ordinary-sync", intake.PullRequestSynchronized{Repo: statesRepo, Number: 42, Branch: "legion/LEGION-208",
			Before: fixHead, HeadSHA: headTwo}); result.Refusal != nil {
			t.Fatalf("the ordinary synchronize was refused: %+v", result.Refusal)
		}
		if asked := r.asked(); asked == nil || !asked.Withdrawn || asked.Fix != nil || asked.Landed != headTwo {
			t.Fatalf("the ordinary withdrawn ask's landing = %+v, want %s with no fix", asked, headTwo)
		}
		if code := refusalCode(r.testerCompletesAt(fixHead, "ordinary-test-at-x")); code != "HANDOFF_HEAD_MERGED_FORWARD" {
			t.Fatalf("the ordinary landing's completion fence answered %q, want HANDOFF_HEAD_MERGED_FORWARD", code)
		}
	})

	t.Run("control: a fix with no owed merge holds none", func(t *testing.T) {
		r := reviewing(t)
		r.fails(fixHead, "k-ci")
		r.readJob(intake.FixJobRead{Name: "unit", URL: fixPage})
		if facts := r.startFactsIn(phase.Implementing); !facts.Own || facts.Fix != 1 || facts.MergeHead != "" || facts.MergeBase != "" {
			t.Fatalf("the fix's start facts = %+v, want fix 1's own with no merge owed", facts)
		}
	})

	// The fix takes the merge in the planner's step, where the ask stands: after the takeover no
	// message of the ask reaches the implementer or the held planner; the fix's end push lands the
	// merge at Y; and the planner's completion at X, through the engine's handoff, is recorded with
	// its report and its end, and the way after the fix starts the planner once more, at Y, with one
	// return. So again after a restart of the daemon, and after the fix's landing moved into the
	// record's earlier landings. Its red is the ask left a merge no fix took (takeOwedMerge): the
	// planner's completion at X is then refused as one at a head a merge forward replaced.
	for _, tc := range []struct {
		name   string
		before func(r *fixRig)
	}{
		{name: "the planner's report at X stands"},
		{name: "the planner's report at X stands after a restart", before: func(r *fixRig) { r.engine = returnEngine() }},
		{name: "the planner's report at X stands once the landing is an earlier one", before: func(r *fixRig) {
			pr := recordedPR(r.t, r.pool, "LEGION-208")
			pr.MergeForward = &record.MergeForward{Head: headTwo, Base: "main", Role: claim.RoleImplementer, Phase: phase.Planning,
				Why: record.ConflictRulesUnread, AskedAt: stepClock, Earlier: []record.LandedMergeForward{{Head: fixHead, Landed: headTwo, Fix: ownedByFix1}}}
			seedPR(r.t, r.pool, pr)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := askedInPlanning(t, returnEngine())
			r.fails(fixHead, "k-ci")
			assertPhase(t, r.pool, phase.Planning)
			for i, why := range r.deliveries() {
				if why == "" {
					t.Fatalf("merge-forward message %d of %+v answers %q at its next attempt; want every message of the taken ask finished undelivered", i, mergeForwardMessages(t, r.pool), why)
				}
			}
			r.readJob(intake.FixJobRead{Name: "unit", URL: fixPage})
			r.fixPushes(headTwo)
			if result := r.apply("fix-done", fixCompletion(headTwo)); result.Refusal != nil {
				t.Fatalf("the fix's completion was refused: %+v", result.Refusal)
			}
			if tc.before != nil {
				tc.before(r)
			}
			// A pending start of a phase takes the place of the one before it, so the start the way
			// makes is read by the planner's entry it raises.
			entry := roleEntryOf(t, r.pool, r.engine, "LEGION-208", claim.RolePlanner).Entry.Entry

			result := r.apply("plan-at-x", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RolePlanner,
				Claim: claim.Token(treeRoleToken(t, "LEGION-208", claim.RolePlanner)), Summary: "planned", Commit: fixHead, HandoffRecord: "plan-at-x", HandoffVersion: 1})
			if result.Refusal != nil {
				t.Fatalf("the planner's completion at %s was refused: %+v", fixHead, result.Refusal)
			}
			end := r.runEnd(2, 1)
			if end == nil || end.Result == nil || *end.Result != string(ResultPassed) || end.Report == nil || *end.Report != "plan-at-x" ||
				end.EndCommit == nil || *end.EndCommit != fixHead {
				t.Fatalf("the planner's run end = %+v, want it passed at %s with its report plan-at-x", end, fixHead)
			}
			var rerun []record.SuperviseRequest
			for _, start := range r.startsOf(claim.RolePlanner) {
				if start.Entry > entry {
					rerun = append(rerun, start)
				}
			}
			if len(rerun) != 1 || rerun[0].Entry != entry+1 || rerun[0].MoveTo != headTwo {
				t.Fatalf("planner starts after entry %d: %+v, want one, at entry %d, moving its working copy to %s", entry, rerun, entry+1, headTwo)
			}
			if counts := r.counts(); counts.Pass != 1 {
				t.Fatalf("the task counts %+v, want one return", counts)
			}
			if fix := r.latestFix(); fixWay(fix.Way) != wayAfterFix {
				t.Fatalf("the fix = %+v, want way %d taken", fix, wayAfterFix)
			}
		})
	}

	// The fence still stands for a merge no fix took: with a landing of X at Y that no fix took
	// kept before a later landing that fix 1 took, the tester's completion at X is refused.
	t.Run("control: an ordinary landing beside the fix's own history refuses X", func(t *testing.T) {
		r := newFixRig(t, returnEngine(), []string{"implementer", "tester", "reviewer"}, TriggerImplementationReady)
		pr := recordedPR(t, r.pool, "LEGION-208")
		pr.HeadSHA, pr.Base = headThree, "main"
		pr.MergeForward = &record.MergeForward{Head: headThree, Base: "main", Role: claim.RoleImplementer, Phase: phase.Testing,
			Why: record.ConflictRulesUnread, AskedAt: stepClock, Earlier: []record.LandedMergeForward{
				{Head: fixHead, Landed: headTwo}, {Head: headTwo, Landed: headThree, Fix: ownedByFix1}}}
		seedPR(t, r.pool, pr)
		if code := refusalCode(r.testerCompletesAt(fixHead, "test-at-x")); code != "HANDOFF_HEAD_MERGED_FORWARD" {
			t.Fatalf("the tester's completion at %s was answered %q, want HANDOFF_HEAD_MERGED_FORWARD", fixHead, code)
		}
		if code := refusalCode(r.testerCompletesAt(headTwo, "test-at-y")); code != "" {
			t.Fatalf("the tester's completion at %s, the head the fix's own merge replaced, was answered %q, want it past the fence", headTwo, code)
		}
	})
}

// The way after a fix reads the conflict that waited for it (Task 5g, row 4): the review requests
// changes while fix 1 runs, X being the record's confirmed conflicting head, and fix 1 ends with no
// commit. Way 2 starts the tester at X, writes no merge-forward row in its transaction, and queues
// one read of GitHub's merge state, whose answer R0 judges at X: CONFLICTING with every check the
// base requires green and no current-branch rule asks nobody; the same answer with the required
// check not green asks the implementer once, where an ask stands, and a second answer asks
// nothing more. A conflict confirmed in testing or in reviewing defers for the round
// (classify.ConflictDefersForRound), so the second case reads its
// answer in implementing, which the tester's fail returns the work to. Where the fix's end push
// moved the head to Y (row 3), the way reads nothing for X. Its reds are the conflict asked at
// the way with no rules read (mergeForwardAfterFix), which asks the implementer in case one, and
// the read taken out of the way, which asks nothing in case two.
func TestAConflictBesideAFixIsAskedAtItsWay(t *testing.T) {
	t.Parallel()
	ciRequired := &record.BaseRules{Required: []string{"ci"}}
	beside := func(t *testing.T, engine *Engine, green bool, end string) (*fixRig, *[]string) {
		t.Helper()
		var reads []string
		engine.cfg.ReadMergeState = func(pr PullRequestKey, _ bool) { reads = append(reads, prName(pr.Repo, pr.Number)) }
		r := newFixRig(t, engine, []string{"implementer", "tester", "reviewer"}, TriggerImplementationReady, TriggerTesterPassed)
		r.fails(fixHead, "k-ci")
		r.readJob(intake.FixJobRead{Name: "unit", URL: fixPage})
		r.conflictRecorded(fixHead, green)
		r.conflictRead("conflict-beside", fixHead, ciRequired)
		if messages := mergeForwardMessages(t, r.pool); len(messages) != 0 {
			t.Fatalf("merge-forward messages %+v while the fix runs, want none", messages)
		}
		r.reviewedX()
		r.move(TriggerReviewRejected, "", reviewReport("the review's report"))
		if end != fixHead {
			r.fixPushes(end)
		}
		// The reads the fix's own push owes are Y's; only the reads from the fix's end on count here.
		reads = nil
		if result := r.apply("fix-done", fixCompletion(end)); result.Refusal != nil {
			t.Fatalf("the fix's completion was refused: %+v", result.Refusal)
		}
		return r, &reads
	}
	asks := func(r *fixRig) []record.MergeForwardMessage { return mergeForwardMessages(r.t, r.pool) }

	t.Run("case one: a conflict R0 leaves alone asks nobody", func(t *testing.T) {
		r, reads := beside(t, returnEngine(), true, fixHead)
		// At a head held in a confirmed conflict the return is a conflict round's, counted apart from
		// the pairs (record.ReturnCounts.ConflictRounds), so only the one return is read here.
		r.assertWay(wayAfterFix, phase.Testing, claim.RoleTester, fixHead, 1, "")
		if messages := asks(r); len(messages) != 0 {
			t.Fatalf("merge-forward messages %+v in the way's transaction, want none", messages)
		}
		if len(*reads) != 1 || (*reads)[0] != prName(statesRepo, 42) {
			t.Fatalf("merge-state reads asked %v, want one of %s", *reads, prName(statesRepo, 42))
		}
		r.conflictRead("answer-1", fixHead, ciRequired)
		if messages := asks(r); len(messages) != 0 {
			t.Fatalf("merge-forward messages %+v after the answer, want none: R0 leaves the conflict alone", messages)
		}
	})

	t.Run("case two: a conflict R0 acts on is asked once at the answer, in implementing", func(t *testing.T) {
		r, reads := beside(t, returnEngine(), false, fixHead)
		if messages := asks(r); len(messages) != 0 || len(*reads) != 1 {
			t.Fatalf("merge-forward messages %+v and reads %v after the way, want none and one read", messages, *reads)
		}
		// A conflict confirmed in testing or in reviewing defers for the round and asks nobody
		// (classify.ConflictDefersForRound), so the answer is read
		// where an ask stands: implementing, which the tester's fail returns the work to.
		r.move(TriggerTesterFailed, "", record.PhaseRow{})
		assertPhase(t, r.pool, phase.Implementing)
		r.conflictRead("answer-1", fixHead, ciRequired)
		want := []record.MergeForwardMessage{
			{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: fixHead, Base: "main", Phase: phase.Implementing, Repo: statesRepo, PullRequest: 42,
				Why: record.ConflictCheckNotGreen, Checks: ciRequired.Required},
		}
		if got := asks(r); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("merge-forward messages %+v, want %+v", got, want)
		}
		r.conflictRead("answer-2", fixHead, ciRequired)
		if got := asks(r); len(got) != len(want) {
			t.Fatalf("merge-forward messages %+v after a second answer, want no second ask", got)
		}
	})

	t.Run("row 3: a head the fix moved reads nothing for X", func(t *testing.T) {
		r, reads := beside(t, returnEngine(), false, headTwo)
		r.assertWay(wayAfterFix, phase.Testing, claim.RoleTester, headTwo, 1, "")
		if messages := asks(r); len(messages) != 0 || len(*reads) != 0 {
			t.Fatalf("merge-forward messages %+v and reads %v, want none: Y's own reads decide", messages, *reads)
		}
	})
}
