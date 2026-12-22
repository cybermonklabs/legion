// The whole-daemon tests of an issue that closes when the checks of its goal pass, on the rig of
// done_by_checks_rig_test.go: a real Dispatch of this checkout that reads the rig's GitHub
// stand-in, the fake runtime, and the daemon's own store. TestAnIssueClosesWhenTheChecksOfItsGoalPass
// drives the root's check v-done, a merge that closes nothing, a fail that starts the next change,
// and the close once each check passes at a basis that counts for the recorded merge. Its
// descendant cases keep the primary merge/head and production check while targeting a later
// containing merge. TestANextChangeNeedsAPassAtItsOwnHead reads the next change's own head and
// proves an independent repair's head cannot cover a missing primary-head pass.
// TestAWriteToItsOwnIssueIsTakenWhileTheIssueWaits and TestAChildFiledAfterTheBootHoldsItsRootsClose
// are an issue's own write while it waits and a child filed after the boot.
// TestARequestOnAMergedIssueEndsWithNoPullRequestOnAFreshAssessment is the controller's request
// for new work on a merged issue whose record lost its snapshot. Every wait is on a row the daemon
// or Dispatch wrote, which the log names.
package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	// doneByChecksBeforeCheck is a check that runs before the merge, at each open pull request's
	// head, or at the newest merged one's final head where none is open.
	doneByChecksBeforeCheck = "c-before-merge"
	// doneByChecksSecondPull is the pull request of the first issue's next change, or an
	// independent repair in the descendant cases, at doneByChecksSecondHead and merged as
	// doneByChecksSecondMerge. A next change uses the primary branch; a repair uses repair/<KEY>.
	doneByChecksSecondPull  = 42
	doneByChecksSecondHead  = "ae7f00d5a1b2c3d4e5f60718293a4b5c6d7e8f42"
	doneByChecksSecondMerge = "3e46e00000000000000000000000000000000042"
	// doneByChecksPassCommit is a commit of main after the fail's (doneByChecksLaterCommit) that
	// holds the first merge and not the second; doneByChecksSecondPassCommit is one after the second
	// merge; doneByChecksLateFailCommit is the commit of a fail recorded after the close.
	doneByChecksPassCommit       = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
	doneByChecksSecondPassCommit = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
	doneByChecksLateFailCommit   = "c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"
	// The pull request of the second issue, of the third, and of the fifth, the third's child: each
	// its number, its head and its merge.
	doneByChecksGadgetsPull   = 51
	doneByChecksGadgetsHead   = "be7f00d5a1b2c3d4e5f60718293a4b5c6d7e8f51"
	doneByChecksGadgetsMerge  = "3e46e00000000000000000000000000000000051"
	doneByChecksSprocketPull  = 61
	doneByChecksSprocketHead  = "ce7f00d5a1b2c3d4e5f60718293a4b5c6d7e8f61"
	doneByChecksSprocketMerge = "3e46e00000000000000000000000000000000061"
	doneByChecksGearsPull     = 62
	doneByChecksGearsHead     = "de7f00d5a1b2c3d4e5f60718293a4b5c6d7e8f62"
	doneByChecksGearsMerge    = "3e46e00000000000000000000000000000000062"
	// The pull request of the sixth issue, in the run whose project runs no production check: its
	// number, its head and its merge. Its next change opens doneByChecksSecondPull.
	doneByChecksPinsPull  = 71
	doneByChecksPinsHead  = "fe7f00d5a1b2c3d4e5f60718293a4b5c6d7e8f71"
	doneByChecksPinsMerge = "3e46e00000000000000000000000000000000071"
	// doneByChecksOpenItems is the issue's own document that its check after the merge reads, and
	// doneByChecksOpenItemsCheck that check.
	doneByChecksOpenItems      = "open-items.md"
	doneByChecksOpenItemsCheck = "c-open-items"
)

// doneByChecksBothChecks is a Verification document of two checks: one that runs before the merge,
// and one after it of code (a block that names no subject reads as code).
const doneByChecksBothChecks = "# Verification\n\n:::check{#" + doneByChecksBeforeCheck +
	` surface="cli" when="before_merge" run="go test ./internal/widgets/"}` + "\nThe widgets pass their tests at the pull request's head.\n:::\n\n" +
	":::check{#" + doneByChecksCheck + ` surface="cli" when="after_merge" run="go test ./internal/widgets/"}` +
	"\nThe widgets report their merge once it reaches main.\n:::\n"

// doneByChecksBeforeOnly is a Verification document with no check after the merge.
const doneByChecksBeforeOnly = "# Verification\n\n:::check{#" + doneByChecksBeforeCheck +
	` surface="cli" when="before_merge" run="go test ./internal/widgets/"}` + "\nThe gadgets pass their tests at the pull request's head.\n:::\n"

// doneByChecksOpenItemsVerification is a Verification document whose one check runs after the
// merge and reads the issue's own document, doneByChecksOpenItems.
const doneByChecksOpenItemsVerification = "# Verification\n\n:::check{#" + doneByChecksOpenItemsCheck +
	` surface="cli" when="after_merge" run="go test ./internal/widgets/"}` +
	"\nThe open items of this issue name each issue with its merged pull request.\n:::\n"

// The issue's own document before the role's edit, and after it.
const (
	doneByChecksOpenItemsBefore = "# Open items\n\n- ACME-7: no merged pull request named\n"
	doneByChecksOpenItemsAfter  = "# Open items\n\n- ACME-7: merged as acme/widgets#7\n"
)

// An issue closes when the checks of its goal pass: the root's check v-done
// (dispatch://INFRA-3570/artifact/verification-md), and the whole-daemon cases of this issue's
// checks c-merge-no-close, c-close-on-checks, c-fail-opens-change, c-wait-visible,
// c-running-issues and c-no-checks.
//
// The first run's project runs a production check. The first issue's Verification document holds
// one check before the merge and one of code after it. Its merge closes nothing: it stands in
// verifying, with no slot and the status testing, and its production check's first look stays
// open with no report. A fail of the check after the merge, at a commit of main that holds the
// merge, starts its next change: generation 2 on the same branch, moved to main's head, with the
// working copy's start at the branch named in its first task, which names the check, and in the
// change's next worker's task too: every phase task of the generation names that start, which the
// role makes with `legion working-copy`. The change closes the first merge's production check as not
// run, so the tester's report on its look 1 is refused. With the change's pull request open, both
// checks pass, the one before the merge at the change's own head: the open change holds the close,
// and the production term waits for the change's own check. The change merges. Its own production
// check opens, a pass of the check after the merge at a commit that holds the second merge is
// recorded, the check reports pass, and the issue closes, marked closed on its checks. A fail after
// the close tells the controller once and reopens nothing. The daemon posts no message on the issue
// from its entry into verifying to its close, and close-wait.md has a version for each change of
// the wait, the last naming the close.
//
// The second issue has no check after the merge: its production check reports pending, then pass,
// and it closes at that pass. The third issue's record is written before the boot at its review,
// each column of this release at its default: after its merge it stays open, as the first did. The
// fifth issue is the third's child: the architect that owns it sets it done after its merge, while
// its check after the merge has no pass, and the daemon sets that back and tells the architect.
//
// The second run's project runs no production check. Its fourth issue has no Verification
// document: it closes at the first read after its merge. Its sixth issue holds both checks, and a
// fail after its merge starts its next change. With that change's pull request open, each check
// passes and no production term stands, so the open change is the one term that holds the close
// (v-done's second control). The issue stays in its change, and closes once the change merged and
// its check after the merge passed at a commit that holds the second merge.
//
// Three independent-repair cases keep the recorded primary merge/head and its production
// check, while a directed ancestry read lets the normal look target the later containing merge.
// They cover the descendant alone, a separate before_merge primary-head pass, and a later fail
// whose outstanding defect starts the next change instead of closing the issue.
func TestAnIssueClosesWhenTheChecksOfItsGoalPass(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name   string
		before bool
		fail   bool
	}{
		{name: "later_containing_basis"},
		{name: "later_basis_with_separate_primary_head", before: true},
		{name: "later_basis_with_defects_starts_next_change", fail: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			laterBasisRecovery(t, laterBasisCase{before: scenario.before, fail: scenario.fail})
		})
	}
	t.Run("a project that runs a production check", func(t *testing.T) {
		t.Parallel()
		// The second issue's look 2 starts at a wake brought due by SQL, which the outbox's sweep
		// runs (wakeComesDue).
		sweep := func(o *overrides) { o.outboxSweep = doneByChecksOutboxSweep }
		r := newDoneByChecksRigWith(t, doneByChecksOptions{production: claim.RoleTester, tune: sweep, issues: []doneByChecksIssueSpec{
			{title: doneByChecksTitle, verification: doneByChecksBothChecks, number: doneByChecksPull, head: stepRecordsHead},
			{title: "Gadgets publish a changelog", verification: doneByChecksBeforeOnly, number: doneByChecksGadgetsPull, head: doneByChecksGadgetsHead},
			{title: "Sprockets rotate under load", verification: doneByChecksVerification, number: doneByChecksSprocketPull, head: doneByChecksSprocketHead, reviewing: true},
		}})
		first, second, third := r.issues[0].key, r.issues[1].key, r.issues[2].key
		thirdSeeded(r, third)
		look := firstToItsMerge(r, first)
		secondClosesAtItsProductionPass(r, second)
		r.on(third)
		r.walkReview(doneByChecksSprocketPull, doneByChecksSprocketHead)
		thirdToItsMerge(r, third)
		fifth := fifthSetBack(r, third)
		thirdWaitsForTheFifth(r, third, fifth)
		firstThroughItsNextChange(r, first, look)
		if got := r.d.state().Issues[second]; got.Phase != phase.Done {
			t.Errorf("%s stands in %s at the run's end, want done since its production check's pass", second, got.Phase)
		}
		r.standIn.logRequests()
	})
	t.Run("a project that runs no production check", func(t *testing.T) {
		t.Parallel()
		r := newDoneByChecksRigWith(t, doneByChecksOptions{issues: []doneByChecksIssueSpec{
			{title: "Levers report no checks", number: doneByChecksPull, head: stepRecordsHead},
			{title: "Pins hold while their change is open", verification: doneByChecksBothChecks, number: doneByChecksPinsPull, head: doneByChecksPinsHead},
		}})
		fourth, sixth := r.issues[0].key, r.issues[1].key
		r.walkToMerging(doneByChecksPull, stepRecordsHead)
		merged := r.mergeOf(fourth, doneByChecksPull, doneByChecksMergeCommit)
		read := r.awaitCloseRead(fourth, "the merge of the fourth issue", merged, func(read doneByChecksRead) error {
			if len(read.answer.Results.Checks) != 0 {
				return fmt.Errorf("the read holds %d checks, want none: the issue has no Verification document", len(read.answer.Results.Checks))
			}
			return nil
		})
		r.awaitIssue(fourth, "the first read after its merge", inPhase(phase.Done))
		row := r.issueRow(fourth)
		if row.ClosedOnChecksAt == nil || row.ClosedOnChecksAt.Before(read.recordedAt) {
			t.Fatalf("%s closed on its checks at %v, want a close at the read stored at %s", fourth, row.ClosedOnChecksAt, read.recordedAt)
		}
		t.Logf("%s closed on its checks at %s, at the first read after its merge", fourth, row.ClosedOnChecksAt.UTC().Format(time.RFC3339Nano))
		sixthHeldByItsOpenChange(r, sixth)
	})
}

// laterBasisCase varies the checks and outcome of one independently attributed repair.
type laterBasisCase struct {
	before         bool
	missingPrimary bool
	fail           bool
}

// laterBasisRecovery makes GitHub merge an independent repair before the daemon learns the
// primary merge. Dispatch attributes repair/<KEY>, but Legion records only legion/<KEY>.
// The stored close read therefore needs directed ancestry, not a rewritten merge snapshot.
func laterBasisRecovery(t *testing.T, scenario laterBasisCase) {
	t.Helper()
	verification := doneByChecksVerification
	if scenario.before {
		verification = doneByChecksBothChecks
	}
	r := newDoneByChecksRigWith(t, doneByChecksOptions{production: claim.RoleTester, issues: []doneByChecksIssueSpec{
		{title: doneByChecksTitle, verification: verification, number: doneByChecksPull, head: stepRecordsHead},
	}})
	key := r.key
	var primaryPass string
	if scenario.before {
		primaryPass = r.walkToMergingPassingBefore(doneByChecksPull, stepRecordsHead)
	} else {
		r.walkToMerging(doneByChecksPull, stepRecordsHead)
	}
	merged, status, body := r.mergeAndCompleteAfter(doneByChecksPull, doneByChecksMergeCommit, func() {
		if scenario.missingPrimary {
			r.person(http.MethodPost, "/api/v1/results/"+primaryPass+"/retract",
				map[string]string{"reason": "The primary-head observation is withdrawn; only the independent repair was checked."},
				http.StatusCreated, nil)
		}
		r.standIn.open(doneByChecksSecondPull, "repair/"+key, doneByChecksSecondHead)
		r.publishPull(doneByChecksSecondPull, "opened")
		if scenario.before {
			r.recordCheck(doneByChecksBeforeCheck, "pass", doneByChecksSecondHead)
		}
		r.standIn.merge(doneByChecksSecondPull, doneByChecksSecondMerge)
		r.publishPull(doneByChecksSecondPull, "closed")
		r.awaitAnswer("the independent repair's merge", func(answer doneByChecksAnswer) error {
			for _, basis := range answer.ComparedWith {
				if basis.Kind == dispatch.CheckBasisBranch && basis.Branch == "main" && basis.MergeCommit == doneByChecksSecondMerge {
					return nil
				}
			}
			return fmt.Errorf("the after_merge basis is %+v, want the independent repair's merge %s", answer.ComparedWith, doneByChecksSecondMerge)
		})
		if t.Failed() {
			t.FailNow()
		}
	})
	if status != http.StatusOK {
		t.Fatalf("the primary merger's completion = %d %s, want 200", status, body)
	}
	read := r.awaitCloseRead(key, "the later containing basis", merged, func(read doneByChecksRead) error {
		if err := namesMerge(doneByChecksCheck, doneByChecksSecondMerge)(read); err != nil {
			return err
		}
		if scenario.before {
			block, _ := read.check(doneByChecksBeforeCheck)
			repair, named := subjectAt(block.PassStands.Subjects, doneByChecksSecondHead)
			if _, primary := subjectAt(block.PassStands.Subjects, stepRecordsHead); primary || !named || repair.Answer != dispatch.PassStandsYes {
				return fmt.Errorf("Dispatch still names subjects %+v, want only the independent repair's passing head after both merges", block.PassStands.Subjects)
			}
		}
		return nil
	})
	row := r.issueRow(key)
	recorded := row.Merge
	if recorded.SHA != doneByChecksMergeCommit || recorded.Head != stepRecordsHead || recorded.Number != doneByChecksPull ||
		recorded.Repo != liveRepo || recorded.Base != "main" || row.CloseWaitSince == nil {
		t.Fatalf("the independent repair replaced the primary merge/head: %+v", row)
	}
	consume := func(read doneByChecksRead) record.CloseWait {
		t.Helper()
		answer, err := json.Marshal(read.answer)
		if err != nil {
			t.Fatal(err)
		}
		return record.CloseWaitOf(record.CloseFacts{Repo: row.Repo, Merge: recorded, Entered: *row.CloseWaitSince,
			Read: &record.CheckRead{ReadAt: read.readAt, Answer: answer}})
	}
	if scenario.before {
		if !t.Run("primary_head_supplement_isolated", func(t *testing.T) {
			before, held := read.check(doneByChecksBeforeCheck)
			repair, named := subjectAt(before.PassStands.Subjects, doneByChecksSecondHead)
			_, primary := subjectAt(before.PassStands.Subjects, stepRecordsHead)
			if !held || !named || repair.Answer != dispatch.PassStandsYes || primary {
				t.Fatalf("Dispatch's default before_merge subjects = %+v, want only the independent repair's passing head", before.PassStands.Subjects)
			}
			if read.answer.AtMergeHead == nil {
				t.Fatal("the stored read lacks the recorded-primary-head supplement; the repair-head pass cannot replace it")
			}
			want := record.CheckStatePass
			if scenario.missingPrimary {
				want = record.CheckStateNoResult
			}
			if len(read.answer.AtMergeHead.Checks) == 0 {
				t.Fatal("the primary-head supplement holds no check")
			}
			supplement := read.answer.AtMergeHead.Checks[0]
			if supplement.BlockID != doneByChecksBeforeCheck || record.CloseCheckOf(supplement).State != want ||
				!slices.ContainsFunc(supplement.ComparedWith, func(basis dispatch.CheckBasis) bool {
					return basis.Kind == dispatch.CheckBasisNamed && basis.Commit == stepRecordsHead
				}) {
				t.Fatalf("recorded-primary-head supplement = %+v, want %s at %s, not the repair-head pass", supplement, want, stepRecordsHead)
			}
			wait := consume(read)
			missing := slices.ContainsFunc(wait.Checks, func(check record.CheckWait) bool {
				return check.Check == doneByChecksBeforeCheck && check.State == record.CheckStateNoResult
			})
			if missing != scenario.missingPrimary {
				t.Fatalf("primary-head isolation = %+v, want missing primary pass %t despite the repair-head pass", wait, scenario.missingPrimary)
			}
		}) {
			t.FailNow()
		}
	}
	if !t.Run("descendant_read_counts", func(t *testing.T) {
		want := []record.MergeAncestry{{Repo: liveRepo, Base: "main", RecordedMerge: doneByChecksMergeCommit, BasisMerge: doneByChecksSecondMerge}}
		if !slices.Equal(read.answer.MergeAncestry, want) {
			t.Fatalf("serialized descendant proof = %+v, want the bound directed proof %+v", read.answer.MergeAncestry, want)
		}
		if wait := consume(read); wait.Unread {
			t.Fatalf("descendant read is unread: %+v; the later containing basis must count at the unchanged primary merge", wait)
		}
	}) {
		t.FailNow()
	}
	tester := r.worker(claim.RoleTester)
	opened, lookID, task := r.lookOf(tester, 1, stepRecordsWait)
	if !strings.Contains(task, "Production target: merge commit "+doneByChecksSecondMerge+", which contains the recorded merge.") ||
		!strings.Contains(task, "Check "+doneByChecksCheck+", when after_merge: record its result at a commit of the merge's branch that holds merge commit "+doneByChecksSecondMerge+".") {
		t.Fatalf("normal descendant look targets no later containing basis: %s", task)
	}
	if strings.Contains(task, "Check "+doneByChecksBeforeCheck+",") {
		t.Fatalf("normal descendant look lists the before_merge check: %s", task)
	}
	check := readProductionCheck(t, r.st.Pool(), r.records, key)
	if check.MergeSHA != recorded.SHA || check.Number != recorded.Number || check.Repo != recorded.Repo ||
		check.Generation != row.Generation || !check.OpenedAt.Equal(opened) || check.CurrentLookID() != lookID {
		t.Fatalf("normal descendant look changed the recorded production identity: %+v", check)
	}
	verdict := "pass"
	if scenario.fail {
		verdict = "fail"
	}
	result := r.record(verdict, doneByChecksSecondMerge)
	resultAt := r.awaitResultFact(result)
	laterRead := r.awaitCloseRead(key, "the "+verdict+" at the later basis", resultAt, func(read doneByChecksRead) error {
		if err := namesMerge(doneByChecksCheck, doneByChecksSecondMerge)(read); err != nil {
			return err
		}
		block, _ := read.check(doneByChecksCheck)
		if !slices.Contains(block.PassStands.Results, result) {
			return fmt.Errorf("the read's deciding results = %q, want %s", block.PassStands.Results, result)
		}
		want := record.CheckStatePass
		if scenario.fail {
			want = record.CheckStateFail
		}
		if got := record.CloseCheckOf(block); got.State != want {
			return fmt.Errorf("Dispatch's later-basis result = %+v, want %s", got, want)
		}
		return nil
	})
	if scenario.fail {
		r.awaitIssue(key, "the computed descendant fail starts its next change, not a close", func(issue api.Issue) error {
			if issue.Generation != 2 || issue.Phase == phase.Done || issue.Phase == phase.Verifying {
				return fmt.Errorf("computed descendant fail left %s, want generation 2 working its next change", stateOf(issue))
			}
			return nil
		})
		tester.endTurn()
		r.reportRefused(tester, opened, 1, "pass")
		planner := r.worker(claim.RolePlanner)
		prompt := r.taskOf(planner)
		if !strings.Contains(prompt.Message, doneByChecksCheck) {
			t.Fatalf("the computed descendant fail's next-change task names no failed check %s", doneByChecksCheck)
		}
		planner.endTurn()
		var defects int
		if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from defects
			where issue = $1 and kind = $2 and check_block = $3 and result_id = $4 and merged_at is null and withdrawn_at is null`,
			key, record.DefectKindCheck, doneByChecksCheck, result).Scan(&defects); err != nil || defects != 1 {
			t.Fatalf("computed descendant fail's outstanding defect count = %d, %v; want its one real result-backed defect", defects, err)
		}
		if row := r.issueRow(key); row.ClosedOnChecksAt != nil || row.Merge != recorded {
			t.Fatalf("computed descendant fail claimed a close or replaced the recorded merge: %+v", row)
		}
		check = readProductionCheck(t, r.st.Pool(), r.records, key)
		if check.Outcome != record.CheckNotRun || check.Open() {
			t.Fatalf("the next change left the original production check %+v, want closed not_run", check)
		}
	} else {
		if wait := consume(laterRead); wait.Unread {
			t.Fatalf("the normal descendant pass became unread: %+v", wait)
		}
		if scenario.missingPrimary {
			wait := r.storedWait(key)
			if wait.Unread != nil || !slices.ContainsFunc(wait.Checks, func(check record.WaitCheck) bool {
				return check.ID == doneByChecksBeforeCheck && check.Answer == dispatch.PassStandsNo && check.Reason == dispatch.PassStandsReasonNoResult
			}) {
				t.Fatalf("repair-head pass covered the missing primary-head pass: %+v", wait)
			}
			passed := r.awaitResultFact(r.recordCheck(doneByChecksBeforeCheck, "pass", stepRecordsHead))
			r.awaitCloseRead(key, "the real primary-head pass", passed, func(read doneByChecksRead) error {
				if read.answer.AtMergeHead == nil {
					return fmt.Errorf("no supplement at the recorded primary head")
				}
				for _, block := range read.answer.AtMergeHead.Checks {
					if block.BlockID == doneByChecksBeforeCheck && block.PassStands.Answer == dispatch.PassStandsYes {
						return nil
					}
				}
				return fmt.Errorf("the recorded-primary-head supplement has no pass")
			})
		}
		if got := readProductionCheck(t, r.st.Pool(), r.records, key); !got.OpenedAt.Equal(opened) || got.Looks != 1 || got.CurrentLookID() != lookID {
			t.Fatalf("a later descendant read reopened the normal check/look: %+v", got)
		}
		reported := r.reportLook(tester, opened, 1, lookID, "pass", nil)
		tester.endTurn()
		r.awaitCloseReadApplied(key, "the real descendant look's pass report", reported, namesMerge(doneByChecksCheck, doneByChecksSecondMerge))
		r.awaitIssue(key, "the normal descendant close", inPhase(phase.Done))
		testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "Dispatch's normal descendant close", func() bool {
			status, err := r.dispatchStatus(key)
			return err == nil && status == "done"
		})
		if row := r.issueRow(key); row.ClosedOnChecksAt == nil || row.Merge != recorded {
			t.Fatalf("normal descendant close lost its recorded primary merge/head: %+v", row)
		}
		check = readProductionCheck(t, r.st.Pool(), r.records, key)
		if check.Outcome != record.CheckRecorded || check.Open() {
			t.Fatalf("the task-generated descendant report left check %+v, want closed recorded", check)
		}
	}
	var checks int
	if err := r.st.Pool().QueryRow(t.Context(), "select count(*) from production_checks where issue = $1", key).Scan(&checks); err != nil || checks != 1 {
		t.Fatalf("descendant recovery made %d production checks, %v; want the original check alone", checks, err)
	}
	if check.MergeSHA != recorded.SHA || !check.OpenedAt.Equal(opened) || check.Looks != 1 || check.LookOpen {
		t.Fatalf("descendant recovery reopened or replaced the recorded check/look: %+v", check)
	}
}

// thirdSeeded holds the third issue's record as the boot found it: in reviewing at generation 1,
// with every column of this release at its default, as the migration leaves a row of the release
// before, and on that release's line, whose tester runs before its reviewer: no step of it runs
// together with another (runsTogetherOf).
func thirdSeeded(r *doneByChecksRig, third string) {
	t := r.t
	t.Helper()
	row := r.issueRow(third)
	switch {
	case row.Phase != phase.Reviewing || row.Generation != 1:
		t.Fatalf("%s stands in %s at generation %d after the boot, want reviewing at 1", third, row.Phase, row.Generation)
	case len(row.CloseWait) != 0 || row.CloseWaitSince != nil || row.ClosedOnChecksAt != nil || row.Merge.Merged() ||
		row.NextChange != 0 || row.NextChanges != 0 || row.MergerCompletionOwed || row.StandingToldAt != nil || row.TreeGeneration != row.Generation:
		t.Fatalf("%s's columns of this release after the boot are %+v, want each at its default", third, row)
	case r.runsTogetherOf(third):
		t.Fatalf("%s's stored steps run the tester and the reviewer together after the boot, want the release before's line, whose tester runs before its reviewer", third)
	}
	t.Logf("%s holds the record of the release before: reviewing at generation 1, each column of this release at its default, and no step joined", third)
}

// firstToItsMerge is items 1 and 2 of TestAnIssueClosesWhenTheChecksOfItsGoalPass, the numbers the
// Verification document's checks name. It walks the first issue to merging, with a pass of its
// check before the merge at its head, and its pull request merges while the merger works. The
// first read after the merge names the merge on main: the issue stands in verifying, status
// testing, with no slot, close-wait.md names what it waits for and since when, and the production
// check opens at that read. Its look 1 is told to the tester, whose turn ends with no report, so
// the production term reads open. It answers the check's opening and the count of the daemon's
// messages on the issue at its entry.
func firstToItsMerge(r *doneByChecksRig, first string) firstLook {
	t := r.t
	t.Helper()
	r.on(first)
	r.walkToMergingPassingBefore(doneByChecksPull, stepRecordsHead)
	r.awaitIssue(first, "its retro's end", func(issue api.Issue) error {
		if issue.Phase != phase.Merging || issue.Status != "retro" {
			return fmt.Errorf("it stands in %s with status %s, want merging with status retro", issue.Phase, issue.Status)
		}
		return nil
	})
	merged, status, body := r.mergeAndComplete(doneByChecksPull, doneByChecksMergeCommit)
	r.awaitCloseRead(first, "the first merge", merged, namesMerge(doneByChecksCheck, doneByChecksMergeCommit))
	r.awaitIssue(first, "the entry into verifying", func(issue api.Issue) error {
		switch {
		case issue.Phase != phase.Verifying || issue.Status != "testing":
			return fmt.Errorf("it stands in %s with status %s, want verifying with status testing", issue.Phase, issue.Status)
		case issue.Slot != nil:
			return fmt.Errorf("it holds a slot %+v, want none in verifying", *issue.Slot)
		}
		return nil
	})
	row := r.issueRow(first)
	if row.CloseWaitSince == nil || row.Merge.SHA != doneByChecksMergeCommit {
		t.Fatalf("%s's row after its merge waits since %v at merge %q, want the merge's time at %s", first, row.CloseWaitSince, row.Merge.SHA, doneByChecksMergeCommit)
	}
	wait := r.storedWait(first)
	if !slices.ContainsFunc(wait.Checks, func(check record.WaitCheck) bool { return check.ID == doneByChecksCheck }) || wait.Production == nil {
		t.Fatalf("%s's stored wait at its entry is %+v, want check %s and the production check", first, wait, doneByChecksCheck)
	}
	// The entry itself sets since when the issue waits and the merge its production check opens
	// at, so close-wait.md names both from the entry's own version on. The check the issue waits
	// for reaches the document only in a version rendered after the first read of the checks
	// applied, a later change of the wait than the entry, so this wait names what the entry set
	// alone.
	r.awaitCloseWaitDocument(first, "the entry into verifying", closeWaitTime(*row.CloseWaitSince), doneByChecksMergeCommit)
	messages := r.daemonMessages(first)
	t.Logf("%s holds %d messages in Dispatch at its entry into verifying", first, messages)

	tester := r.worker(claim.RoleTester)
	opened, _, _ := r.lookOf(tester, 1, stepRecordsWait)
	tester.endTurn()
	r.awaitIssue(first, "look 1 open with no report", func(issue api.Issue) error {
		production := productionOf(issue)
		if production == nil || production.State != record.ProductionOpen || production.Generation != 1 || production.Merge != doneByChecksMergeCommit {
			return fmt.Errorf("its production term is %+v, want open at generation 1 and merge %s", production, doneByChecksMergeCommit)
		}
		return nil
	})
	if check := readProductionCheck(t, r.st.Pool(), r.records, first); check.Looks != 1 || !check.LookOpen {
		t.Fatalf("%s's production check after its look's turn is %+v, want look 1 open", first, check)
	}
	return firstLook{opened: opened, messages: messages, completion: status, completionBody: body}
}

// firstLook is what firstToItsMerge leaves for the rest of the first issue's run: the opening of
// its production check, the count of the daemon's messages on it at its entry into verifying, and
// the daemon's answer to its merger's completion after the merge.
type firstLook struct {
	opened         time.Time
	messages       int
	completion     int
	completionBody string
}

// secondClosesAtItsProductionPass is the second issue, whose one check runs before the merge: it
// passes at the pull request's head, the issue merges and waits in verifying, its production
// check's look 1 reports pending with a wake, which the workflow moves out to its floor, look 2
// starts at that wake once it comes due (wakeComesDue) and reports pass, and the read after it
// closes the issue.
func secondClosesAtItsProductionPass(r *doneByChecksRig, second string) {
	t := r.t
	t.Helper()
	r.on(second)
	r.walkToMergingPassingBefore(doneByChecksGadgetsPull, doneByChecksGadgetsHead)
	merged := r.mergeOf(second, doneByChecksGadgetsPull, doneByChecksGadgetsMerge)
	r.awaitCloseRead(second, "the second issue's merge", merged, passesAt(doneByChecksBeforeCheck, doneByChecksGadgetsHead))
	r.awaitIssue(second, "its merge, its production check open", func(issue api.Issue) error {
		if production := productionOf(issue); issue.Phase != phase.Verifying || production == nil || production.State != record.ProductionOpen {
			return fmt.Errorf("it stands in %s with its production term %+v, want verifying with the term open", issue.Phase, production)
		}
		return nil
	})
	tester := r.worker(claim.RoleTester)
	opened, firstID, _ := r.lookOf(tester, 1, stepRecordsWait)
	wake := time.Now().Add(time.Second)
	r.reportLook(tester, opened, 1, firstID, "pending", &wake)
	tester.endTurn()
	r.awaitIssue(second, "the pending of look 1", func(issue api.Issue) error {
		if production := productionOf(issue); issue.Phase != phase.Verifying || production == nil || production.NextLookAt == nil {
			return fmt.Errorf("it stands in %s with its production term %+v, want verifying with its next look named", issue.Phase, production)
		}
		return nil
	})
	r.wakeComesDue(1, wake)
	again, againID, _ := r.lookOf(tester, 2, stepRecordsWait)
	if !again.Equal(opened) {
		t.Fatalf("look 2 of %s names the check opened at %s, want %s, the check of look 1", second, again, opened)
	}
	passed := r.reportLook(tester, opened, 2, againID, "pass", nil)
	tester.endTurn()
	r.awaitCloseReadApplied(second, "the production check's pass", passed, passesAt(doneByChecksBeforeCheck, doneByChecksGadgetsHead))
	r.awaitIssue(second, "the production check's pass", inPhase(phase.Done))
}

// fifthSetBack is the fifth issue, a child a person files under the third once the third waits in
// verifying, walked from its first phase to its merge, its pull request approved and signed off by
// the tree's architect. The daemon starts an architect of the child's own, which each notice of
// the child reaches while it holds its role: the close-waits of the child's entry into verifying
// among them. Then the tree's architect writes done on the child, while its check after the merge
// has no pass: Dispatch takes the done of an architect of an issue above the child, the daemon
// sets it back, and the child stays in verifying with the status testing. The architect that wrote
// the done, the third's, is told why. It answers the fifth issue's key.
func fifthSetBack(r *doneByChecksRig, third string) string {
	t := r.t
	t.Helper()
	r.on(third)
	fifth := r.childFiled(doneByChecksIssueSpec{title: "Gears mesh with the new axle", verification: doneByChecksVerification,
		number: doneByChecksGearsPull, head: doneByChecksGearsHead})
	r.stepOf(fifth, claim.RolePlanner, "plan", api.HandoffCompleteRequest{Summary: "planned"}, phase.Implementing)
	r.stepOf(fifth, claim.RoleImplementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: doneByChecksGearsHead}, phase.Testing)
	r.stepOf(fifth, claim.RoleTester, "test", testCompletion(doneByChecksGearsHead), r.testedInto(fifth))
	r.reviewOf(fifth, doneByChecksGearsPull, doneByChecksGearsHead, phase.Accepting)
	r.signOff(fifth)
	r.stepOf(fifth, claim.RoleImplementer, "", r.retroAt(doneByChecksGearsHead), phase.Merging)
	merged := r.mergeOf(fifth, doneByChecksGearsPull, doneByChecksGearsMerge)
	r.awaitCloseRead(fifth, "the fifth issue's merge", merged, namesMerge(doneByChecksCheck, doneByChecksGearsMerge))
	r.awaitIssue(fifth, "its merge", inVerifying)
	toldOn := func(key string) int {
		count := 0
		for _, notice := range r.architectNotices(key, "close-waits") {
			if strings.Contains(notice.Payload, fifth) {
				count++
			}
		}
		return count
	}
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the close-waits notice of "+fifth+"'s entry into verifying to its own architect",
		func() bool { return toldOn(fifth) > 0 })
	before := toldOn(third)
	architect := r.worker(claim.RoleArchitect)
	seq := r.sessionStatus(fifth, architect, record.DoneStatus)
	r.awaitApplied("the owning architect's done on "+fifth, fifth, func(event doneByChecksEvent) bool { return event.Seq == seq })
	r.awaitIssue(fifth, "the architect's done", inVerifying)
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the architect of "+third+", which wrote the done, told why "+fifth+" stays open",
		func() bool { return toldOn(third) > before })
	var status string
	testwait.WithinPolling(t, stepRecordsWait, 200*time.Millisecond, "Dispatch's status of "+fifth+" set back to testing", func() bool {
		var err error
		status, err = r.dispatchStatus(fifth)
		return err == nil && status == "testing"
	})
	t.Logf("%s's done on %s set back: Dispatch shows it %s, %s holds %d close-waits notices naming it, and %s's own architect %d",
		architect.token, fifth, status, architect.token, toldOn(third), fifth, toldOn(fifth))
	return fifth
}

// firstThroughItsNextChange is items 3 to 8 of TestAnIssueClosesWhenTheChecksOfItsGoalPass. It runs
// the first issue, whose look 1 stands open with no report, from the fail that starts its next
// change to its close on its checks, and then a fail after the close.
func firstThroughItsNextChange(r *doneByChecksRig, first string, look firstLook) {
	t := r.t
	t.Helper()
	r.on(first)
	branch := claim.IssueBranch(first)

	// Item 3: the fail at a commit of main that holds the merge starts the next change.
	later := r.standIn.commitOnMain(doneByChecksLaterCommit)
	fail := r.record("fail", later)
	failed := r.awaitResultFact(fail)
	r.awaitCloseRead(first, "the fail at "+later, failed, func(read doneByChecksRead) error {
		block, held := read.check(doneByChecksCheck)
		if !held || block.PassStands.Answer != dispatch.PassStandsNo || block.PassStands.Reason != dispatch.PassStandsReasonFail {
			return fmt.Errorf("%s answers %+v, want no for reason fail", doneByChecksCheck, block.PassStands)
		}
		return nil
	})
	r.awaitIssue(first, "the fail: the next change's start", func(issue api.Issue) error {
		if issue.Generation != 2 {
			return fmt.Errorf("it stands at generation %d in %s, want generation 2; the merger's completion after the merge answered %d %s",
				issue.Generation, issue.Phase, look.completion, look.completionBody)
		}
		return nil
	})
	if look.completion != http.StatusOK {
		t.Fatalf("the merger's completion of %s in verifying = %d %s, want 200", first, look.completion, look.completionBody)
	}
	planner := r.worker(claim.RolePlanner)
	prompt := r.taskOf(planner)
	moves := r.standIn.refWritesOf(branch)
	if len(moves) == 0 || moves[len(moves)-1].sha != later || moves[len(moves)-1].caller != "daemon" {
		t.Fatalf("the writes of %s on GitHub at the change's first task are %+v, want the daemon's move to main's head %s", branch, moves, later)
	}
	if head := r.standIn.head(branch); head != later {
		t.Fatalf("%s stands at %s on GitHub at the change's first task, want main's head %s", branch, head, later)
	}
	start := fmt.Sprintf("legion working-copy --branch %s --base main --merged-head %s", branch, stepRecordsHead)
	if !strings.Contains(prompt.Message, start) {
		t.Fatalf("the next change's first task of %s does not name `%s`, the start of its working copy at %s: %q", planner.token, start, branch, prompt.Message)
	}
	if !strings.Contains(prompt.Message, doneByChecksCheck) {
		t.Fatalf("the next change's first task of %s names no check %s", planner.token, doneByChecksCheck)
	}
	t.Logf("generation 2 of %s started: the daemon's %s of %s to %s, then %s's first task, which names `%s` and %s",
		first, moves[len(moves)-1].method, branch, later, planner.token, start, doneByChecksCheck)
	r.finish(planner, "plan", api.HandoffCompleteRequest{Summary: "planned the change"}, phase.Implementing)
	r.standIn.open(doneByChecksSecondPull, branch, doneByChecksSecondHead)
	opened := r.publishPull(doneByChecksSecondPull, "opened")
	t.Logf("the pull request's opened fact applied: processed_events row (source github, event_id %s, processed_at %s) of #%d at %s",
		opened, r.awaitProcessed("github", opened).UTC().Format(time.RFC3339Nano), doneByChecksSecondPull, doneByChecksSecondHead)
	r.awaitAnswerOf(doneByChecksBeforeCheck, fmt.Sprintf("#%d opened", doneByChecksSecondPull), subjectNamed(doneByChecksSecondHead))

	// Item 4: with the change's pull request open, each check passes, and the change holds the
	// close. The production check of the first merge is no input of it any more: StartNextChange
	// closed it as not run (D6), so the tester's report of its look 1 is refused, and the
	// production term reads awaiting_change until the change's own check opens.
	tester := r.worker(claim.RoleTester)
	refusal := r.reportRefused(tester, look.opened, 1, "pass")
	if check := readProductionCheck(t, r.st.Pool(), r.records, first); check.Open() || check.Outcome != record.CheckNotRun || check.Generation != 1 {
		t.Fatalf("%s's production check while its change is open is %+v, want generation 1's closed not_run", first, check)
	}
	t.Logf("the report of look 1 after the change started: %s; the check of generation 1 is closed not_run", refusal)
	passBefore := r.recordCheck(doneByChecksBeforeCheck, "pass", doneByChecksSecondHead)
	passAfter := r.record("pass", r.standIn.commitOnMain(doneByChecksPassCommit))
	both := r.awaitResultFact(passBefore)
	if at := r.awaitResultFact(passAfter); at.After(both) {
		both = at
	}
	r.awaitCloseRead(first, "both passes", both, eachPasses(doneByChecksBeforeCheck, doneByChecksCheck))
	r.awaitIssue(first, "both passes while its change is open", func(issue api.Issue) error {
		if issue.Generation != 2 || issue.Phase == phase.Done || issue.Phase == phase.Verifying {
			return fmt.Errorf("it stands in %s at generation %d, want generation 2 in a phase of its change", issue.Phase, issue.Generation)
		}
		return nil
	})
	if wait := r.storedWait(first); len(wait.Checks) != 0 || len(wait.Beneath) != 0 || len(wait.Defects) != 0 || wait.NextChange == nil ||
		wait.Production == nil || wait.Production.State != record.ProductionAwaitingChange {
		t.Fatalf("%s's stored wait while its change is open is %+v, want no check, nothing beneath, no reported defect, the open change and the production term awaiting it", first, wait)
	}

	// Item 5: the change runs to its merge, and the production check of that merge opens. The
	// change's next worker, the implementer, takes its task with the start of the working copy at
	// the branch, as the planner's task carried it: every phase task of the generation names it.
	implementer := r.worker(claim.RoleImplementer)
	if task := r.taskOf(implementer); !strings.Contains(task.Message, start) {
		t.Fatalf("the task of %s does not name `%s`: %q", implementer.token, start, task.Message)
	}
	t.Logf("%s took its task of generation 2, which names `%s`", implementer.token, start)
	r.finish(implementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: doneByChecksSecondHead}, phase.Testing)
	r.walkTesting(doneByChecksSecondHead)
	r.walkReviewToMerging(doneByChecksSecondPull, doneByChecksSecondHead)
	merged, status, body := r.mergeAndComplete(doneByChecksSecondPull, doneByChecksSecondMerge)
	if status != http.StatusOK {
		t.Fatalf("the merger's completion of the change of %s in verifying = %d %s, want 200", first, status, body)
	}
	r.awaitCloseRead(first, "the second merge", merged, noResultAtMerge(doneByChecksCheck, doneByChecksSecondMerge))
	second, secondID, _ := r.lookOf(tester, 1, stepRecordsWait)
	if check := readProductionCheck(t, r.st.Pool(), r.records, first); second.Equal(look.opened) || check.Generation != 2 || check.MergeSHA != doneByChecksSecondMerge {
		t.Fatalf("%s's production check after the second merge is %+v, want a check of generation 2 at %s", first, check, doneByChecksSecondMerge)
	}
	pass := r.record("pass", r.standIn.commitOnMain(doneByChecksSecondPassCommit))
	r.awaitResultFact(pass)
	reported := r.reportLook(tester, second, 1, secondID, "pass", nil)
	tester.endTurn()

	// Item 6: the issue closes on its checks.
	r.awaitCloseReadApplied(first, "the second production check's pass", reported, passesAt(doneByChecksBeforeCheck, doneByChecksSecondHead))
	r.awaitIssue(first, "the close", func(issue api.Issue) error {
		if issue.Phase != phase.Done || issue.LingerUntil == nil {
			return fmt.Errorf("it stands in %s, lingering until %v, want done with its tree lingering", issue.Phase, issue.LingerUntil)
		}
		return nil
	})
	row := r.issueRow(first)
	if row.ClosedOnChecksAt == nil {
		t.Fatalf("%s closed with no closed_on_checks_at", first)
	}

	// Item 8: the wait was told in close-wait.md's versions, and in no message.
	versions := r.awaitCloseWaitDocument(first, "the close", closeWaitTime(*row.ClosedOnChecksAt))
	for place := 1; place < len(versions); place++ {
		if versions[place] == versions[place-1] {
			t.Errorf("versions %d and %d of close-wait.md of %s are the same: a version that no change of the wait made", place, place+1, first)
		}
	}
	if len(versions) < 3 {
		t.Errorf("close-wait.md of %s has %d versions, want one at the entry, one at the change's start and one at the close at least", first, len(versions))
	}
	if got := r.daemonMessages(first); got != look.messages {
		t.Errorf("%s holds %d messages in Dispatch at its close, want %d, as at its entry into verifying: a change of the wait posts none", first, got, look.messages)
	}
	t.Logf("close-wait.md of %s has %d versions from its entry to its close, and its messages stood at %d", first, len(versions), look.messages)

	// Item 7: a fail after the close tells the controller once and reopens nothing.
	lateFail := r.record("fail", r.standIn.commitOnMain(doneByChecksLateFailCommit))
	r.awaitResultFact(lateFail)
	var notices []listenerPublish
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the controller's closed-check-failed notice", func() bool {
		notices = r.controllerNotices(string(record.ClosedCheckFailedNotice))
		return len(notices) > 0
	})
	if len(notices) != 1 {
		t.Fatalf("the controller was told %d closed-check-failed notices, want one: %+v", len(notices), notices)
	}
	t.Logf("the controller was told once: %s, %s", notices[0].Message, notices[0].Payload)
	r.awaitIssue(first, "the fail after the close", inPhase(phase.Done))
}

// thirdToItsMerge is the third issue, which the release before left at its review, from its
// architect's sign-off to its merge: after it, it stands in verifying as the first does, with its
// check after the merge unpassed.
func thirdToItsMerge(r *doneByChecksRig, third string) {
	r.t.Helper()
	r.on(third)
	r.walkSignOff()
	r.walkRetro(doneByChecksSprocketHead)
	merged := r.mergeOf(third, doneByChecksSprocketPull, doneByChecksSprocketMerge)
	r.awaitCloseRead(third, "the third issue's merge", merged, namesMerge(doneByChecksCheck, doneByChecksSprocketMerge))
	awaitParentBoardStatus(r, "testing")
	r.awaitIssue(third, "its merge", inVerifying)
}

// thirdWaitsForTheFifth is the third issue once the fifth stands in verifying beneath it: its own
// close waits for that issue beneath it, whatever its checks say.
func thirdWaitsForTheFifth(r *doneByChecksRig, third, fifth string) {
	r.t.Helper()
	r.awaitIssue(third, "the fifth issue beneath it", func(issue api.Issue) error {
		if err := inVerifying(issue); err != nil {
			return err
		}
		if !slices.ContainsFunc(issue.CloseWait.Beneath, func(beneath api.CloseWaitIssueView) bool { return beneath.Key == fifth }) {
			return fmt.Errorf("its closeWait %+v names no %s beneath it", issue.CloseWait, fifth)
		}
		return nil
	})
}

// sixthHeldByItsOpenChange is the sixth issue, in the project that runs no production check: v-done's
// pass while the next change is open, where the open change is the one term that holds the close.
// The issue merges, and a fail of its check after the merge starts its next change, which opens its
// pull request. Then each check passes, the one before the merge at the change's own head. Nothing
// is beneath it, no defect is reported, and no production term stands, so only the open change
// holds the close: the issue stays in its change. The code holds that change open by one rule: a
// change that opened a pull request of its own generation does not end when its reasons are
// resolved (workflow's changeOpenedNoPullRequest), and v-done's second control takes that rule out.
// The change then merges, a pass of the check after the merge at a commit that holds the second
// merge is recorded, and the issue closes at the read after it.
func sixthHeldByItsOpenChange(r *doneByChecksRig, sixth string) {
	t := r.t
	t.Helper()
	r.on(sixth)
	r.walkToMergingPassingBefore(doneByChecksPinsPull, doneByChecksPinsHead)
	merged, status, body := r.mergeAndComplete(doneByChecksPinsPull, doneByChecksPinsMerge)
	if status != http.StatusOK {
		t.Fatalf("the merger's completion of %s in verifying = %d %s, want 200", sixth, status, body)
	}
	r.awaitCloseRead(sixth, "the sixth issue's merge", merged, namesMerge(doneByChecksCheck, doneByChecksPinsMerge))
	r.awaitIssue(sixth, "its merge", inVerifying)

	failed := r.awaitResultFact(r.record("fail", r.standIn.commitOnMain(doneByChecksLaterCommit)))
	r.awaitCloseRead(sixth, "the fail", failed, func(read doneByChecksRead) error {
		if block, held := read.check(doneByChecksCheck); !held || block.PassStands.Reason != dispatch.PassStandsReasonFail {
			return fmt.Errorf("%s answers %+v, want no for reason fail", doneByChecksCheck, block.PassStands)
		}
		return nil
	})
	r.awaitIssue(sixth, "the fail: the next change's start", func(issue api.Issue) error {
		if issue.Generation != 2 {
			return fmt.Errorf("it stands at generation %d in %s, want generation 2", issue.Generation, issue.Phase)
		}
		return nil
	})
	r.walkPlanning()
	r.standIn.open(doneByChecksSecondPull, claim.IssueBranch(sixth), doneByChecksSecondHead)
	opened := r.publishPull(doneByChecksSecondPull, "opened")
	r.awaitProcessed("github", opened)
	r.awaitAnswerOf(doneByChecksBeforeCheck, fmt.Sprintf("#%d opened", doneByChecksSecondPull), subjectNamed(doneByChecksSecondHead))

	passBefore := r.recordCheck(doneByChecksBeforeCheck, "pass", doneByChecksSecondHead)
	passAfter := r.record("pass", r.standIn.commitOnMain(doneByChecksPassCommit))
	both := r.awaitResultFact(passBefore)
	if at := r.awaitResultFact(passAfter); at.After(both) {
		both = at
	}
	r.awaitCloseRead(sixth, "both passes", both, eachPasses(doneByChecksBeforeCheck, doneByChecksCheck))
	r.awaitIssue(sixth, "each check passing while its change's pull request is open", func(issue api.Issue) error {
		switch {
		case issue.Phase == phase.Done:
			return fmt.Errorf("it closed at generation %d while its next change's pull request #%d is open", issue.Generation, doneByChecksSecondPull)
		case issue.Phase == phase.Verifying:
			return fmt.Errorf("its next change ended at generation %d while its pull request #%d is open, and it stands in verifying", issue.Generation, doneByChecksSecondPull)
		case issue.Generation != 2:
			return fmt.Errorf("it stands in %s at generation %d, want generation 2 in a phase of its change", issue.Phase, issue.Generation)
		}
		return nil
	})
	wait := r.storedWait(sixth)
	if len(wait.Checks) != 0 || len(wait.Beneath) != 0 || len(wait.OpenChildren) != 0 || len(wait.Defects) != 0 || wait.Production != nil ||
		wait.Unread != nil || wait.Unapproved != nil || wait.NextChange == nil || wait.NextChange.Generation != 2 {
		t.Fatalf("%s's stored wait with each check passing is %+v, want its open change 2 and no other term", sixth, wait)
	}
	t.Logf("%s stays in %s at generation 2 with #%d open and each check passing: its stored wait names the open change alone", sixth,
		r.d.state().Issues[sixth].Phase, doneByChecksSecondPull)

	r.walkImplementing(doneByChecksSecondHead)
	r.walkTesting(doneByChecksSecondHead)
	r.walkReviewToMerging(doneByChecksSecondPull, doneByChecksSecondHead)
	merged, status, body = r.mergeAndComplete(doneByChecksSecondPull, doneByChecksSecondMerge)
	if status != http.StatusOK {
		t.Fatalf("the merger's completion of the change of %s in verifying = %d %s, want 200", sixth, status, body)
	}
	r.awaitCloseRead(sixth, "the second merge", merged, noResultAtMerge(doneByChecksCheck, doneByChecksSecondMerge))
	r.awaitIssue(sixth, "the second merge", inVerifying)
	passed := r.awaitResultFact(r.record("pass", r.standIn.commitOnMain(doneByChecksSecondPassCommit)))
	r.awaitCloseReadApplied(sixth, "the pass at the second merge", passed, eachPasses(doneByChecksCheck))
	r.awaitIssue(sixth, "the pass at the second merge", inPhase(phase.Done))
}

// A next change needs a pass at its own head (c-before-merge-next-head). An issue merges with its
// check before the merge passed at its pull request's head, and a fail of its check after the
// merge starts its next change. With that change's pull request open, Dispatch answers that the
// check before the merge has no pass that stands: its one pass is at the first pull request's
// head. The retro's gate reads that answer. After the change merges, with a pass at its own head,
// the close reads the check at the subject whose basis is the second pull request's final head.
// The independent-repair case instead leaves Dispatch's default subject at the repair's passing
// head. That pass cannot cover a missing primary-head pass: the recorded-head supplement holds
// the close until a pass at that original head is recorded.
func TestANextChangeNeedsAPassAtItsOwnHead(t *testing.T) {
	t.Parallel()
	t.Run("independent_repair_head_does_not_cover_missing_primary_pass", func(t *testing.T) {
		// Release this run's shared NATS fixture before the parent's original walk takes it.
		laterBasisRecovery(t, laterBasisCase{before: true, missingPrimary: true})
	})
	r := newDoneByChecksRigWith(t, doneByChecksOptions{issues: []doneByChecksIssueSpec{
		{title: doneByChecksTitle, verification: doneByChecksBothChecks, number: doneByChecksPull, head: stepRecordsHead},
	}})
	key, branch := r.key, claim.IssueBranch(r.key)
	r.walkToMergingPassingBefore(doneByChecksPull, stepRecordsHead)
	merged, status, body := r.mergeAndComplete(doneByChecksPull, doneByChecksMergeCommit)
	r.awaitCloseRead(key, "the first merge", merged, passesAt(doneByChecksBeforeCheck, stepRecordsHead))
	failed := r.awaitResultFact(r.record("fail", r.standIn.commitOnMain(doneByChecksLaterCommit)))
	r.awaitCloseRead(key, "the fail", failed, func(read doneByChecksRead) error {
		if block, held := read.check(doneByChecksCheck); !held || block.PassStands.Reason != dispatch.PassStandsReasonFail {
			return fmt.Errorf("%s answers %+v, want no for reason fail", doneByChecksCheck, block.PassStands)
		}
		return nil
	})
	r.awaitIssue(key, "the fail: the next change's start", func(issue api.Issue) error {
		if issue.Generation != 2 {
			return fmt.Errorf("it stands at generation %d in %s, want generation 2; the merger's completion after the merge answered %d %s",
				issue.Generation, issue.Phase, status, body)
		}
		return nil
	})
	r.walkPlanning()
	r.standIn.open(doneByChecksSecondPull, branch, doneByChecksSecondHead)
	opened := r.publishPull(doneByChecksSecondPull, "opened")
	r.awaitProcessed("github", opened)
	r.awaitAnswerOf(doneByChecksBeforeCheck, fmt.Sprintf("#%d opened", doneByChecksSecondPull), func(answer doneByChecksAnswer) error {
		if err := subjectNamed(doneByChecksSecondHead)(answer); err != nil {
			return err
		}
		if answer.PassStands.Answer != dispatch.PassStandsNo {
			return fmt.Errorf("pass_stands answers %q, want no: its one pass is at the first pull request's head %s", answer.PassStands.Answer, stepRecordsHead)
		}
		return nil
	})
	if t.Failed() {
		t.FailNow()
	}
	t.Logf("with #%d open, Dispatch answers no for %s, as the retro's gate reads it", doneByChecksSecondPull, doneByChecksBeforeCheck)
	r.walkImplementing(doneByChecksSecondHead)
	r.walkTesting(doneByChecksSecondHead)
	r.recordCheck(doneByChecksBeforeCheck, "pass", doneByChecksSecondHead)
	r.walkReviewToMerging(doneByChecksSecondPull, doneByChecksSecondHead)
	merged, _, _ = r.mergeAndComplete(doneByChecksSecondPull, doneByChecksSecondMerge)
	r.awaitCloseRead(key, "the second merge", merged, passesAt(doneByChecksBeforeCheck, doneByChecksSecondHead))
	r.awaitIssue(key, "the second merge", func(issue api.Issue) error {
		if issue.CloseWait == nil || issue.Phase != phase.Verifying {
			return fmt.Errorf("it stands in %s with closeWait %+v, want verifying", issue.Phase, issue.CloseWait)
		}
		if slices.ContainsFunc(issue.CloseWait.Checks, func(check api.CloseWaitCheckView) bool { return check.ID == doneByChecksBeforeCheck }) {
			return fmt.Errorf("its close waits for %s, which passes at the second pull request's final head %s", doneByChecksBeforeCheck, doneByChecksSecondHead)
		}
		return nil
	})
}

// A write of its own issue while the issue waits (D17, ruling 4): an issue in verifying waits for a
// check after the merge whose evidence is an edit of the issue's own document. A role's edit of
// that document, made once Dispatch shows the status the merge wrote, is taken by Dispatch, the
// check's result is recorded as a pass, and the issue closes at the read after it. The same edit
// once the issue closed is refused ISSUE_CLOSED, which is what the release before met: it closed
// the issue at its merge, so the edit made at the merge's status write was refused.
func TestAWriteToItsOwnIssueIsTakenWhileTheIssueWaits(t *testing.T) {
	t.Parallel()
	r := newDoneByChecksRigWith(t, doneByChecksOptions{issues: []doneByChecksIssueSpec{
		{title: doneByChecksTitle, verification: doneByChecksOpenItemsVerification, documents: map[string]string{doneByChecksOpenItems: doneByChecksOpenItemsBefore},
			number: doneByChecksPull, head: stepRecordsHead},
	}})
	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	merged := r.mergeOf(r.key, doneByChecksPull, doneByChecksMergeCommit)
	r.awaitCloseRead(r.key, "the merge", merged, namesMerge(doneByChecksOpenItemsCheck, doneByChecksMergeCommit))
	awaitParentBoardStatus(r, "testing")
	implementer := r.worker(claim.RoleImplementer)
	editOpenItems(r, implementer)
	r.awaitIssue(r.key, "the merge", inVerifying)
	closesOnPassOf(r, doneByChecksOpenItemsCheck, doneByChecksMergeCommit)
	openItemsRefused(r, implementer)
}

func TestDispatchTakesOnlyTheInitiatingPersonsCloseAfterDaemonRestart(t *testing.T) {
	t.Parallel()
	testDispatchTakesOnlyTheInitiatingPersonsCloseAfterDaemonRestart(t, false)
}

func TestDispatchTakesOnlyTheInitiatingPersonsBearerCloseAfterDaemonRestart(t *testing.T) {
	t.Parallel()
	testDispatchTakesOnlyTheInitiatingPersonsCloseAfterDaemonRestart(t, true)
}

func testDispatchTakesOnlyTheInitiatingPersonsCloseAfterDaemonRestart(t *testing.T, bearer bool) {
	t.Helper()
	const older, initiator = "older-person", "initiating-person"
	r := newDoneByChecksRigWith(t, doneByChecksOptions{issues: []doneByChecksIssueSpec{
		{title: doneByChecksTitle, verification: doneByChecksVerification, number: doneByChecksPull, head: stepRecordsHead},
	}})
	key := r.key
	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	merged, status, body := r.mergeAndComplete(doneByChecksPull, doneByChecksMergeCommit)
	if status != http.StatusOK {
		t.Fatalf("complete the merge: %d %s", status, body)
	}
	r.awaitCloseRead(key, "the merge", merged, namesMerge(doneByChecksCheck, doneByChecksMergeCommit))
	awaitParentBoardStatus(r, "testing")
	before := r.issueRow(key)
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.PutDefect(ctx, tx, record.Defect{
			Issue: key, Generation: before.Generation, CarriedBy: before.Generation, Kind: record.DefectKindRequest,
			Role: record.RequesterPerson, Person: older, Text: "An older request still needs work.", ReportedAt: time.Now(),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	path := "/api/v2/issues/" + key
	patchAs := func(login string, move map[string]string) (int, []byte) {
		return r.dispatchRequest(http.MethodPatch, path, move, "X-Dispatch-User", login)
	}
	if bearer {
		sign := map[string]func(*http.Request){
			older: personStatusBearer(t, older), initiator: personStatusBearer(t, initiator),
		}
		patchAs = func(login string, move map[string]string) (int, []byte) {
			return dispatchAnswerWith(t, r.dispatch.base, http.MethodPatch, path, move, sign[login])
		}
	}
	status, response := patchAs(initiator, map[string]string{"status": "todo"})
	if status != http.StatusOK {
		t.Fatalf("the initiating Todo = %d %s, want 200", status, response)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "both requests to ride the next change", func() bool {
		issue := r.issueRow(key)
		if issue.NextChange != before.Generation+1 {
			return false
		}
		var count int
		err := r.st.Pool().QueryRow(t.Context(), "select count(*) from defects where issue = $1 and kind = 'request' and carried_by = $2 and person in ($3, $4)",
			key, issue.NextChange, older, initiator).Scan(&count)
		return err == nil && count == 2
	})

	// Configure Dispatch to read the restarted daemon's real observed state. No fixture writes
	// the close decision into Dispatch.
	tokens := t.TempDir()
	if err := os.WriteFile(filepath.Join(tokens, r.cfg.Project), []byte(testOperatorToken), 0o600); err != nil {
		t.Fatal(err)
	}
	r.restart()
	r.dispatch.stop()
	r.dispatch.env = append(r.dispatch.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+r.cfg.Project,
		"DISPATCH_LEGION_STATE_TOKEN_DIR="+tokens, "DISPATCH_LEGION_STATE_TOKEN_URLS="+r.cfg.Project+"="+r.cfg.DaemonURL)
	r.dispatch.start()
	r.person(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/legion/daemon",
		map[string]string{"state_url": r.cfg.DaemonURL}, http.StatusOK, nil)
	board, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatal(err)
	}
	defer board.Close(context.Background())
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to read the observed close wait and its requester", func() bool {
		var waits, requester string
		err := board.QueryRow(t.Context(), `select coalesce(max(value::text) filter (where field = 'close_waits'), ''),
			coalesce(max(value #>> '{}') filter (where field = 'close_wait_requester'), '')
			from legion_current where project = $1 and issue_key = $2`, r.cfg.Project, key).Scan(&waits, &requester)
		return err == nil && waits == "true" && requester == initiator
	})

	move := map[string]string{"status": "done"}
	status, response = patchAs(older, move)
	if status != http.StatusForbidden || !strings.Contains(string(response), "STATUS_WRITE_NOT_PERMITTED") ||
		!strings.Contains(string(response), initiator) {
		t.Fatalf("older requester's close = %d %s, want 403 naming %s", status, response, initiator)
	}
	if shown, err := r.dispatchStatus(key); err != nil || shown == "done" {
		t.Fatalf("after refusal Dispatch shows %q (%v), want the issue still open", shown, err)
	}
	status, response = patchAs(initiator, move)
	if status != http.StatusOK {
		t.Fatalf("initiator's close after restart = %d %s, want 200", status, response)
	}
	awaitParentBoardStatus(r, "done")
	r.awaitIssue(key, "the initiator's close after restart", func(issue api.Issue) error {
		if issue.Phase != phase.Done || issue.Status != record.DoneStatus {
			return fmt.Errorf("the issue stands in %s with status %s, want done with status done", issue.Phase, issue.Status)
		}
		return nil
	})
	for login, want := range map[string]string{older: "", initiator: record.DefectClosedByPerson} {
		var got string
		if err := r.st.Pool().QueryRow(t.Context(), `select coalesce(withdraw_reason, '') from defects
			where issue = $1 and kind = 'request' and carried_by = $2 and person = $3`,
			key, before.Generation+1, login).Scan(&got); err != nil || got != want {
			t.Errorf("withdrawal of %s's request = %q (%v), want %q", login, got, err, want)
		}
	}
}

// personStatusBearer mints a person's own credential at the fixture broker. Dispatch still
// verifies the proof and resolves the person and their scopes itself.
func personStatusBearer(t *testing.T, login string) func(*http.Request) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().store(ciphertest.Introspection{
		Active: true, Session: "person-status:" + login, Person: login, ProjectScope: "person",
		ClientID: "dispatch-token-exchange", Thumbprint: keyThumbprint(t, key), ExpiresAt: time.Now().Add(time.Hour).Unix(),
	})
	signer := cipherclient.NewDPoPTransport(key, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Request: req}, nil
	}))
	return func(req *http.Request) {
		req.Header.Set("Authorization", "DPoP "+token)
		signed, err := signer.RoundTrip(req)
		if err != nil {
			t.Fatalf("sign %s %s: %v", req.Method, req.URL, err)
		}
		req.Header.Set("DPoP", signed.Request.Header.Get("DPoP"))
	}
}

// editOpenItems is c's edit of the issue's open items, which Dispatch must take while the issue
// waits: its new version in Dispatch is the barrier.
func editOpenItems(r *doneByChecksRig, c *stepClaimant) {
	t := r.t
	t.Helper()
	if status, body := r.editDocument(r.key, c, doneByChecksOpenItems, doneByChecksOpenItemsAfter); status != http.StatusCreated {
		t.Fatalf("%s's edit of %s of %s = %d %s, want 201: the issue waits in verifying", c.token, doneByChecksOpenItems, r.key, status, body)
	}
	var versions int
	testwait.WithinPolling(t, stepRecordsWait, 200*time.Millisecond, "the edit's version of "+doneByChecksOpenItems, func() bool {
		versions = r.documentVersions(r.key, strings.ReplaceAll(doneByChecksOpenItems, ".", "-"))
		return versions == 2
	})
	t.Logf("Dispatch took %s's edit of %s of %s: version %d", c.token, doneByChecksOpenItems, r.key, versions)
}

// closesOnPassOf records a pass of check at commit, and the read after it closes the walk's issue,
// both in the daemon and in Dispatch.
func closesOnPassOf(r *doneByChecksRig, check, commit string) {
	t := r.t
	t.Helper()
	passed := r.awaitResultFact(r.recordCheck(check, "pass", commit))
	r.awaitCloseReadApplied(r.key, "the pass of "+check, passed, eachPasses(check))
	r.awaitIssue(r.key, "the read after the pass", inPhase(phase.Done))
	var status string
	testwait.WithinPolling(t, stepRecordsWait, 200*time.Millisecond, "Dispatch's status of "+r.key+" done", func() bool {
		var err error
		status, err = r.dispatchStatus(r.key)
		return err == nil && status == record.DoneStatus
	})
	t.Logf("%s closed at the read after the pass of %s: Dispatch shows it %s", r.key, check, status)
}

// openItemsRefused is c's same edit once the issue closed: Dispatch refuses it ISSUE_CLOSED.
func openItemsRefused(r *doneByChecksRig, c *stepClaimant) {
	t := r.t
	t.Helper()
	status, body := r.editDocument(r.key, c, doneByChecksOpenItems, doneByChecksOpenItemsAfter+"- ACME-8: merged as acme/widgets#8\n")
	if status != http.StatusConflict || !strings.Contains(string(body), `"ISSUE_CLOSED"`) {
		t.Fatalf("%s's edit of %s of the closed %s = %d %s, want 409 ISSUE_CLOSED", c.token, doneByChecksOpenItems, r.key, status, body)
	}
	t.Logf("the same edit on the closed %s: %d %s", r.key, status, body)
}

func TestAReadyChildStartsAndPassesItsFirstStepAfterItsRootSignsOff(t *testing.T) {
	t.Parallel()
	r := newDoneByChecksRigWith(t, doneByChecksOptions{issues: []doneByChecksIssueSpec{
		{title: doneByChecksTitle, number: doneByChecksPull, head: stepRecordsHead},
	}})
	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	root := r.key
	file := func(title, parent string, blockers ...string) string {
		t.Helper()
		body := map[string]any{"project": r.cfg.Project, "title": title}
		if parent != "" {
			body["parent"] = parent
		}
		if len(blockers) != 0 {
			body["blocked_by"] = blockers
		}
		var child createdIssue
		r.person(http.MethodPost, "/api/v1/issues", body, http.StatusCreated, &child)
		return child.Key
	}
	todo := func(key string) {
		t.Helper()
		r.person(http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	}

	t.Run("a backlog ancestor still stops work", func(t *testing.T) {
		parent := file("A parked parent", root)
		r.person(http.MethodPatch, "/api/v1/issues/"+parent, map[string]string{"status": "backlog"}, http.StatusOK, nil)
		child := file("Work under the parked parent", parent)
		todo(child)
		state, _ := settled(t, r.d, "report the backlog ancestor of "+child, func(state api.State) bool {
			return slices.ContainsFunc(state.Admission.Held, func(held api.HeldIssue) bool {
				return held.Issue == child && held.Reason == record.HeldAncestry
			})
		})
		if got := state.Issues[child]; got.Phase != phase.Admitted || got.Slot != nil {
			t.Fatalf("%s under the backlog ancestor: %s; want admitted with no slot", child, stateOf(got))
		}
	})

	blocker := file("An unfinished prerequisite", "")
	child := file("Independent work under the signed-off root", root, blocker)
	todo(child)
	t.Run("a real dependency still delays the start", func(t *testing.T) {
		state, _ := settled(t, r.d, "report the prerequisite of "+child, func(state api.State) bool {
			waitingFor, ok := blockedOn(state, child)
			return ok && slices.Equal(waitingFor, []string{blocker})
		})
		if got := state.Issues[child]; got.Tree != root || got.Phase != phase.Admitted || got.Slot != nil {
			t.Fatalf("%s waiting on %s: %s in tree %s; want admitted in %s with no slot", child, blocker, stateOf(got), got.Tree, root)
		}
	})

	r.person(http.MethodPatch, "/api/v1/issues/"+blocker, map[string]string{"status": "done"}, http.StatusOK, nil)
	r.awaitIssue(child, "its prerequisite closed while its root awaits merge", func(issue api.Issue) error {
		if issue.Phase != phase.Planning || issue.Tree != root {
			return fmt.Errorf("%s in %s in tree %s, want planning in %s", child, issue.Phase, issue.Tree, root)
		}
		return nil
	})
	r.stepOf(child, claim.RolePlanner, "plan", api.HandoffCompleteRequest{Summary: "planned"}, phase.Implementing)
	if got := r.d.state().Issues[root].Phase; got != phase.Merging {
		t.Fatalf("%s stands at %s after %s passed planning, want merging", root, got, child)
	}
}

// A child filed after the boot holds its root's close (c-children-read). After the daemon's boot,
// the architect files a child of the merged root in backlog in Dispatch. The root's check passes,
// and the root stays in verifying. The child's move to icebox still holds the close; only its
// close prompts the read that lets the root close.
func TestAChildFiledAfterTheBootHoldsItsRootsClose(t *testing.T) {
	t.Parallel()
	r := newDoneByChecksRigWith(t, doneByChecksOptions{issues: []doneByChecksIssueSpec{
		{title: doneByChecksTitle, verification: doneByChecksVerification, number: doneByChecksPull, head: stepRecordsHead},
	}})
	root := r.key
	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	awaitParentBoardStatus(r, "retro")
	beforeMerge := r.newestSeq()
	merged := r.mergeOf(root, doneByChecksPull, doneByChecksMergeCommit)
	r.awaitCloseRead(root, "the merge", merged, namesMerge(doneByChecksCheck, doneByChecksMergeCommit))
	r.awaitIssue(root, "the merge", inVerifying)
	r.awaitApplied("the testing status from the counted read", root, func(event doneByChecksEvent) bool {
		return event.Seq > beforeMerge && treeStatusChange(event) == "testing"
	})
	architect := r.worker(claim.RoleArchitect)
	child := r.fileChild(architect, "Bolts tighten after the merge")
	passed := r.awaitResultFact(r.record("pass", doneByChecksMergeCommit))
	inBacklog := r.awaitCloseRead(root, "the pass with the child filed", passed, func(read doneByChecksRead) error {
		block, held := read.check(doneByChecksCheck)
		if !held || block.PassStands.Answer != dispatch.PassStandsYes {
			return fmt.Errorf("%s answers %+v, want yes", doneByChecksCheck, block.PassStands)
		}
		if filed, listed := read.child(child); !listed || filed.Status != "backlog" {
			return fmt.Errorf("the read's children name %s as %+v, want it in backlog", child, filed)
		}
		return nil
	})
	r.awaitIssue(root, "the child in backlog", func(issue api.Issue) error {
		if err := inVerifying(issue); err != nil {
			return err
		}
		if !slices.ContainsFunc(issue.CloseWait.OpenChildren, func(open api.CloseWaitIssueView) bool { return open.Key == child }) {
			return fmt.Errorf("its closeWait %+v names no open child %s", issue.CloseWait, child)
		}
		return nil
	})
	r.awaitCloseWaitDocument(root, "the child in backlog", child)
	// The wait starts from the read that named the child in backlog, not from the write: a close
	// read's read_at is when it began, before it read the children (outbox.closeRead), so the read
	// that sees the move can begin before the write. Each read that read the children before the
	// write names the child in backlog and does not hold, and close_reads keeps only the newest
	// read, so the read that holds read the children after the move.
	r.sessionStatus(child, architect, "icebox")
	iceboxed := r.awaitCloseRead(root, "the child's move to icebox", inBacklog.readAt, func(read doneByChecksRead) error {
		if filed, listed := read.child(child); !listed || filed.Status != "icebox" {
			return fmt.Errorf("the read's children name %s as %+v, want it in icebox", child, filed)
		}
		return nil
	})
	r.awaitIssue(root, "the child still open in icebox", inVerifying)
	r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "done"}, http.StatusOK, nil)
	r.awaitCloseRead(root, "the child's close", iceboxed.readAt, parentSubtree(child, 1, 1))
	r.awaitIssue(root, "the child's close", inPhase(phase.Done))
}

// fileChild is c's session filing a child of the walk's issue in Dispatch, as a role's `dispatch
// create` files one, and moving it to backlog, where Dispatch files it elsewhere. It answers the
// child's key. Dispatch takes the create only from an architect it names on the walk's issue or
// above it, so the create waits for Dispatch to name c's session (awaitHolds).
func (r *doneByChecksRig) fileChild(c *stepClaimant, title string) string {
	t := r.t
	t.Helper()
	r.awaitHolds(c)
	code, body := r.agent(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": r.cfg.Project, "title": title, "parent": r.key, "actor": map[string]string{"kind": "session", "id": c.session},
	})
	if code != http.StatusCreated {
		t.Fatalf("%s's child of %s = %d %s, want 201", c.token, r.key, code, body)
	}
	var filed struct {
		Key    string `json:"key"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(body, &filed); err != nil || filed.Key == "" {
		t.Fatalf("decode %s's child of %s %s: %v", c.token, r.key, body, err)
	}
	if filed.Status != "backlog" {
		r.sessionStatus(filed.Key, c, "backlog")
	}
	t.Logf("%s filed %s under %s after the boot, in backlog", c.token, filed.Key, r.key)
	return filed.Key
}

// documentVersions is how many versions issue's document of slug holds in Dispatch, 0 for none.
func (r *doneByChecksRig) documentVersions(issue, slug string) int {
	r.t.Helper()
	_, numbers, err := r.documentListing(issue, slug)
	if err != nil {
		r.t.Fatalf("read the documents of %s: %v", issue, err)
	}
	return len(numbers)
}

// namesMerge is a read that holds the merge: check's branch basis of main names merge as its
// merge_commit.
func namesMerge(check, merge string) func(doneByChecksRead) error {
	return func(read doneByChecksRead) error {
		block, held := read.check(check)
		if !held {
			return fmt.Errorf("the read holds no check %s", check)
		}
		if got := mainMergeCommit(block); got != merge {
			return fmt.Errorf("%s's branch basis of main names merge_commit %q, want %s", check, got, merge)
		}
		return nil
	}
}

// passesAt is a read whose before_merge check passes at the subject whose basis is head.
func passesAt(check, head string) func(doneByChecksRead) error {
	return func(read doneByChecksRead) error {
		block, held := read.check(check)
		if !held {
			return fmt.Errorf("the read holds no check %s", check)
		}
		if subject, named := subjectAt(block.PassStands.Subjects, head); !named || subject.Answer != dispatch.PassStandsYes {
			return fmt.Errorf("%s's subject at %s is %+v (named %t), want a pass there", check, head, subject, named)
		}
		return nil
	}
}

// eachPasses is a read in which each of checks answers yes.
func eachPasses(checks ...string) func(doneByChecksRead) error {
	return func(read doneByChecksRead) error {
		for _, check := range checks {
			if block, held := read.check(check); !held || block.PassStands.Answer != dispatch.PassStandsYes {
				return fmt.Errorf("%s answers %+v, want yes", check, block.PassStands)
			}
		}
		return nil
	}
}

// noResultAtMerge is the read after a next change merged as merge: check's branch basis of main
// names merge as its merge_commit, and check answers no for reason no_result, since its pass was
// recorded before that second merge.
func noResultAtMerge(check, merge string) func(doneByChecksRead) error {
	return func(read doneByChecksRead) error {
		block, held := read.check(check)
		switch {
		case !held || mainMergeCommit(block) != merge:
			return fmt.Errorf("%s's branch basis of main names merge_commit %q, want %s", check, mainMergeCommit(block), merge)
		case block.PassStands.Answer != dispatch.PassStandsNo || block.PassStands.Reason != dispatch.PassStandsReasonNoResult:
			return fmt.Errorf("%s answers %+v, want no for reason no_result: its pass does not hold the second merge", check, block.PassStands)
		}
		return nil
	}
}

// subjectNamed is Dispatch's answer of a before_merge check whose subjects name head.
func subjectNamed(head string) func(doneByChecksAnswer) error {
	return func(answer doneByChecksAnswer) error {
		if _, named := subjectAt(answer.PassStands.Subjects, head); !named {
			return fmt.Errorf("pass_stands names no subject at %s", head)
		}
		return nil
	}
}

// inPhase is an issue the state shows in want.
func inPhase(want phase.Phase) func(api.Issue) error {
	return func(issue api.Issue) error {
		if issue.Phase != want {
			return fmt.Errorf("it stands in %s, want %s", issue.Phase, want)
		}
		return nil
	}
}

// inVerifying is an issue the state shows in verifying with the status testing, and what its close
// waits for.
func inVerifying(issue api.Issue) error {
	if issue.Phase != phase.Verifying || issue.Status != "testing" || issue.CloseWait == nil {
		return fmt.Errorf("it stands in %s with status %s and closeWait %+v, want verifying with status testing", issue.Phase, issue.Status, issue.CloseWait)
	}
	return nil
}

// productionOf is the production check the state shows an issue's close waiting for, nil for none.
func productionOf(issue api.Issue) *api.CloseWaitProductionView {
	if issue.CloseWait == nil {
		return nil
	}
	return issue.CloseWait.Production
}

// Task 13's case on the whole daemon (plan Task 11b, Step 3b, written in Task 13's Step 4b): a
// request for new work on an issue whose work merged, whose record a clear of the release before
// left with no merge snapshot and no pull request. The issue merges, its production check passes,
// and a person's done closes it while its check after the merge has no pass. The test then takes
// the snapshot and the pull request row out of its record, so its production check of generation
// 1, closed recorded, is the one row that names the merge: its merge history is ANSWERED by that
// row alone. The controller comments "Reopened after an early close:" and asks todo with its grant.
// The request saves the snapshot that row knows and reads no candidate, and it starts the issue's
// next change at generation 2 with its gate kept. The change's branch moves to main's head before
// its first task, and the pull request's read fills the base and the final head the snapshot
// lacks. The owner withdraws the request with its evidence, and the change ends with no pull
// request. A production check of generation 2 replaces the first one's row. The check after the
// merge passes, and the issue still waits for that new check: only its pass closes the issue.
func TestARequestOnAMergedIssueEndsWithNoPullRequestOnAFreshAssessment(t *testing.T) {
	t.Parallel()
	r := newDoneByChecksRigWith(t, doneByChecksOptions{production: claim.RoleTester, issues: []doneByChecksIssueSpec{
		{title: doneByChecksTitle, verification: doneByChecksBothChecks, number: doneByChecksPull, head: stepRecordsHead},
	}})
	key := r.key
	first := closedByAPersonAfterItsMerge(r, key)
	gates := r.forgetMerge(key)
	sent := r.controllerRequest(key)
	requestTaken(r, key, gates, sent)
	changeStarted(r, key, sent)
	endedOnTheOwnersWithdrawal(r, key)
	closesOnTheNewAssessment(r, key, first)
}

// closedByAPersonAfterItsMerge walks issue to its merge with a pass of its check before the merge at
// its head. Its production check opens at the first read after the merge, and the tester's look 1
// reports pass, so the check closes recorded at generation 1. Its check after the merge has no
// pass, so it waits in verifying, and a person's done closes it. The done queues the close's
// message, which waits until Dispatch holds it (awaitCloseMessage), and the close suspends its
// claims, whose role holders Dispatch then holds none of (awaitNoRoleHolders). It answers the
// closed check.
func closedByAPersonAfterItsMerge(r *doneByChecksRig, issue string) record.ProductionCheck {
	t := r.t
	t.Helper()
	r.walkToMergingPassingBefore(doneByChecksPull, stepRecordsHead)
	merged, status, body := r.mergeAndComplete(doneByChecksPull, doneByChecksMergeCommit)
	if status != http.StatusOK {
		t.Fatalf("the merger's completion of %s in verifying = %d %s, want 200", issue, status, body)
	}
	r.awaitCloseRead(issue, "the merge", merged, namesMerge(doneByChecksCheck, doneByChecksMergeCommit))
	r.awaitIssue(issue, "its merge", inVerifying)
	tester := r.worker(claim.RoleTester)
	opened, lookID, _ := r.lookOf(tester, 1, stepRecordsWait)
	passed := r.reportLook(tester, opened, 1, lookID, "pass", nil)
	tester.endTurn()
	r.awaitCloseRead(issue, "the production check's pass", passed, namesMerge(doneByChecksCheck, doneByChecksMergeCommit))
	r.awaitIssue(issue, "the production check's pass", func(got api.Issue) error {
		if err := inVerifying(got); err != nil {
			return err
		}
		if production := productionOf(got); production != nil {
			return fmt.Errorf("its production term is %+v, want none: its check of the merge closed recorded", production)
		}
		return nil
	})
	check := readProductionCheck(t, r.st.Pool(), r.records, issue)
	if check.Open() || check.Outcome != record.CheckRecorded || check.Generation != 1 || check.Number != doneByChecksPull || check.MergeSHA != doneByChecksMergeCommit {
		t.Fatalf("%s's production check after its pass is %+v, want generation 1's closed recorded at #%d and %s", issue, check, doneByChecksPull, doneByChecksMergeCommit)
	}
	r.person(http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": record.DoneStatus}, http.StatusOK, nil)
	r.awaitIssue(issue, "a person's done", inPhase(phase.Done))
	r.awaitCloseMessage(issue)
	r.awaitNoRoleHolders(issue)
	return check
}

// awaitCloseMessage waits until Dispatch holds the message a person's done of issue queued in the
// same fact (workflow's personClosedPast, "A person closed <issue> before the checks of its goal
// closed it.") and the outbox holds no message row of issue. The message is an event of the issue,
// so a reading taken before it is posted is one Dispatch refuses a write fenced on once it is
// posted: the controller's request reads the issue after it.
func (r *doneByChecksRig) awaitCloseMessage(issue string) {
	t := r.t
	t.Helper()
	opening := fmt.Sprintf("A person closed %s before the checks of its goal closed it.", issue)
	var why error
	if !testwait.Holds(stepRecordsWait, 200*time.Millisecond, func() bool {
		var queued int
		if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2`,
			issue, string(record.OutboxKindDispatchMessage)).Scan(&queued); err != nil {
			why = err
			return false
		}
		if queued != 0 {
			why = fmt.Errorf("the outbox still holds %d message rows of %s", queued, issue)
			return false
		}
		var threads []struct {
			Message struct {
				Body string `json:"body"`
			} `json:"message"`
		}
		if err := r.personRead("/api/v1/issues/"+issue+"/messages", &threads); err != nil {
			why = err
			return false
		}
		for _, thread := range threads {
			if strings.HasPrefix(thread.Message.Body, opening) {
				return true
			}
		}
		why = fmt.Errorf("Dispatch holds %d messages of %s, none of them the close's", len(threads), issue)
		return false
	}) {
		t.Fatalf("the message of the person's close of %s: %v", issue, why)
	}
	t.Logf("Dispatch holds the message of the person's close of %s, and the outbox holds no message row of it", issue)
}

// awaitNoRoleHolders waits until Dispatch names no role holder of issue and the daemon publishes
// none. The close lets issue's tree linger, which suspends each of its claims, and a claim the
// linger suspended holds no role (record.Store.RoleHolders), so the daemon publishes the set without
// it (record.RoleHoldersPublish). Each publication that changes the set is an event of the issue,
// issue.role_holders_changed, so a reading taken before the last of them lands is one Dispatch
// refuses a write fenced on. The wait reads, in this order, that the daemon's record names no
// holder of issue, that the outbox holds no role-holders row of it, and that Dispatch names no
// holder (GET /api/v1/issues/{key}/role-holders): the controller's request reads the issue after
// it.
func (r *doneByChecksRig) awaitNoRoleHolders(issue string) {
	t := r.t
	t.Helper()
	began := time.Now()
	var why error
	if !testwait.Holds(stepRecordsWait, 200*time.Millisecond, func() bool {
		var holders []record.RoleHolder
		if err := store.TransactWith(context.Background(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			holders, err = r.records.RoleHolders(ctx, tx, issue)
			return err
		}); err != nil {
			why = err
			return false
		}
		if len(holders) != 0 {
			why = fmt.Errorf("the daemon's record names the role holders %+v of %s", holders, issue)
			return false
		}
		var queued int
		if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2`,
			issue, string(record.OutboxKindRoleHoldersPublish)).Scan(&queued); err != nil {
			why = err
			return false
		}
		if queued != 0 {
			why = fmt.Errorf("the outbox still holds %d role-holders rows of %s", queued, issue)
			return false
		}
		var held struct {
			Holders []dispatch.RoleHolder `json:"holders"`
		}
		if err := r.personRead("/api/v1/issues/"+issue+"/role-holders", &held); err != nil {
			why = err
			return false
		}
		if len(held.Holders) != 0 {
			why = fmt.Errorf("Dispatch names the role holders %+v of %s", held.Holders, issue)
			return false
		}
		return true
	}) {
		t.Fatalf("the role holders of %s after a person's done: %v", issue, why)
	}
	t.Logf("Dispatch names no role holder of %s, and the daemon publishes none, %s after the wait began", issue, time.Since(began).Round(time.Millisecond))
}

// forgetMerge takes issue's merge snapshot and its pull request row out of the daemon's store, as a
// clear of the release before left the record of a merged issue, and checks what stays: its merge
// history is ANSWERED by its production check's row alone, and its spec gate stands approved. It
// answers issue's gates.
func (r *doneByChecksRig) forgetMerge(issue string) map[record.DesignStep]record.DesignGate {
	t := r.t
	t.Helper()
	var gates map[record.DesignStep]record.DesignGate
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update issues set merge_number = null, merge_head = null, merge_sha = null, merge_base = null,
			merge_repo = null, merged_at = null where key = $1`, issue); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from pull_requests where issue = $1`, issue); err != nil {
			return err
		}
		var err error
		gates, err = record.NewStore().GatesOf(ctx, tx, issue)
		return err
	}); err != nil {
		t.Fatalf("take the merge snapshot and the pull request of %s out of the store: %v", issue, err)
	}
	history := r.mergeHistoryOf(issue)
	evidence := history.Evidence
	if history.Class != record.MergeHistoryAnswered || evidence.Snapshot || evidence.MergedRow || evidence.PullRequest != nil || !evidence.MergeOnlyCheck ||
		evidence.Merge.Number != doneByChecksPull || evidence.Merge.SHA != doneByChecksMergeCommit {
		t.Fatalf("%s's merge history with no snapshot and no pull request is %s from %+v, want ANSWERED by its production check of #%d alone",
			issue, history.Class, evidence, doneByChecksPull)
	}
	if spec, held := gates[record.DesignStepSpec]; !held || spec.ApprovedVersion == nil {
		t.Fatalf("%s's gates after its close are %+v, want its spec gate approved", issue, gates)
	}
	t.Logf("%s holds no merge snapshot and no pull request: its merge history is %s by its production check of #%d at %s, and its spec gate stands at %+v",
		issue, history.Class, evidence.Merge.Number, evidence.Merge.SHA, gates[record.DesignStepSpec])
	return gates
}

// mergeHistoryOf is issue's merge history as the daemon's store derives it from its rows.
func (r *doneByChecksRig) mergeHistoryOf(issue string) record.MergeHistoryRow {
	r.t.Helper()
	var history record.MergeHistoryRow
	if err := store.TransactWith(context.Background(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		history, err = record.NewStore().MergeHistoryOf(ctx, tx, issue)
		return err
	}); err != nil {
		r.t.Fatalf("read the merge history of %s: %v", issue, err)
	}
	return history
}

// gatesOf is issue's gates as the daemon's store holds them.
func (r *doneByChecksRig) gatesOf(issue string) map[record.DesignStep]record.DesignGate {
	r.t.Helper()
	var gates map[record.DesignStep]record.DesignGate
	if err := store.TransactWith(context.Background(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		gates, err = record.NewStore().GatesOf(ctx, tx, issue)
		return err
	}); err != nil {
		r.t.Fatalf("read the gates of %s: %v", issue, err)
	}
	return gates
}

// openRequest is issue's open request for new work (record.DefectKindRequest), and whether it holds
// one.
func (r *doneByChecksRig) openRequest(issue string) (record.Defect, bool) {
	r.t.Helper()
	var open []record.Defect
	if err := store.TransactWith(context.Background(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		open, err = r.records.OpenDefects(ctx, tx, issue)
		return err
	}); err != nil {
		r.t.Fatalf("read the open reasons of %s: %v", issue, err)
	}
	for _, defect := range open {
		if defect.Kind == record.DefectKindRequest {
			return defect, true
		}
	}
	return record.Defect{}, false
}

// mergeReads is the number of merge_read rows the outbox holds for issue.
func (r *doneByChecksRig) mergeReads(issue string) int {
	r.t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2`,
		issue, string(record.OutboxKindMergeRead)).Scan(&count); err != nil {
		r.t.Fatalf("count the merge reads of %s: %v", issue, err)
	}
	return count
}

// controllerRequest is the controller's request for new work on issue, a closed issue whose work
// merged, as D17's procedure has the controller make it. The rig's registered controller
// (registerController) mints its grant, comments `Reopened after an early close:` on the issue from
// its session, reads the issue's sequence after its comment, as set_status requires the sequence of
// the caller's reading, and asks todo with that grant at that sequence. It answers how many requests
// the GitHub stand-in had taken before the ask, from which the test reads the daemon's requests.
func (r *doneByChecksRig) controllerRequest(issue string) int {
	t := r.t
	t.Helper()
	session := r.controllerSession
	status, body := r.d.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{SessionID: session, Secret: r.controllerSecret}, false)
	if status != http.StatusOK {
		t.Fatalf("mint the controller's grant = %d %s, want 200", status, body)
	}
	var grant api.GrantResponse
	if err := json.Unmarshal(body, &grant); err != nil {
		t.Fatalf("decode the controller's grant %s: %v", body, err)
	}
	if code, posted := r.agent(http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body":  "Reopened after an early close: the widgets report no merge on main. The early-close table of this project records it.",
		"actor": map[string]string{"kind": "session", "id": session},
	}); code != http.StatusCreated {
		t.Fatalf("the controller's comment on %s = %d %s, want 201", issue, code, posted)
	}
	code, read := r.agent(http.MethodGet, "/api/v1/issues/"+issue, nil)
	if code != http.StatusOK {
		t.Fatalf("read %s after the controller's comment = %d %s, want 200", issue, code, read)
	}
	var reading createdIssue
	if err := json.Unmarshal(read, &reading); err != nil {
		t.Fatalf("decode %s as Dispatch reads it %s: %v", issue, read, err)
	}
	_, from := r.standIn.requestsSince(0)
	status, body = r.d.request(http.MethodPost, "/legion/v1/issues/status",
		api.IssueStatusRequest{GrantID: grant.GrantID, Issue: issue, Status: "todo", ExpectedSequence: reading.LastSeq}, false)
	if status != http.StatusOK {
		t.Fatalf("the controller's todo on %s = %d %s, want 200", issue, status, body)
	}
	t.Logf("the controller (session %s) commented on %s and asked todo with its grant: %d %s", session, issue, status, body)
	return from
}

// requestTaken is the first barrier after the request: its generation 2. The request saved the
// snapshot the production check's row knows (D17's ANSWERED), queued no merge read and sent no
// candidate read of a commit's pull requests, kept the gate, and started a next change carrying a
// request of the controller's.
func requestTaken(r *doneByChecksRig, issue string, gates map[record.DesignStep]record.DesignGate, sent int) {
	t := r.t
	t.Helper()
	r.awaitIssue(issue, "the controller's request", func(got api.Issue) error {
		if got.Generation < 2 {
			return fmt.Errorf("it stands in %s at generation %d, want the request's generation 2", got.Phase, got.Generation)
		}
		return nil
	})
	row := r.issueRow(issue)
	if row.Merge.Number != doneByChecksPull || row.Merge.SHA != doneByChecksMergeCommit || row.Merge.Repo != liveRepo {
		t.Fatalf("the request on %s saved no snapshot of its merge: its row names %+v, want #%d at %s of %s, which its production check's row knows",
			issue, row.Merge, doneByChecksPull, doneByChecksMergeCommit, liveRepo)
	}
	if spec, kept := r.gatesOf(issue)[record.DesignStepSpec], gates[record.DesignStepSpec]; spec.ArtifactID != kept.ArtifactID ||
		spec.ApprovedVersion == nil || *spec.ApprovedVersion != *kept.ApprovedVersion {
		t.Fatalf("the request on %s cleared its gate: its spec gate is %+v, want %+v as it stood", issue, spec, kept)
	}
	if history := r.mergeHistoryOf(issue); history.Class != record.MergeHistoryAnswered || !history.Evidence.Snapshot {
		t.Fatalf("%s's merge history after the request is %s from %+v, want ANSWERED by its saved snapshot", issue, history.Class, history.Evidence)
	}
	if reads := r.mergeReads(issue); reads != 0 {
		t.Fatalf("the outbox holds %d merge reads of %s, want none: an ANSWERED history reads no candidate", reads, issue)
	}
	after, _ := r.standIn.requestsSince(sent)
	if candidate := slices.IndexFunc(after, func(request string) bool {
		return strings.HasPrefix(request, "daemon GET /repos/"+liveRepo+"/commits/") && strings.HasSuffix(request, "/pulls")
	}); candidate >= 0 {
		t.Fatalf("the daemon read a candidate of %s's merge after the request (%s), want none: an ANSWERED history reads no candidate", issue, after[candidate])
	}
	if row.Generation != 2 || row.NextChange != 2 || row.NextChanges != 1 {
		t.Fatalf("%s after the request stands at generation %d with next change %d of %d started, want generation 2, its first next change",
			issue, row.Generation, row.NextChange, row.NextChanges)
	}
	if request, held := r.openRequest(issue); !held || request.Role != claim.RoleController || request.CarriedBy != 2 {
		t.Fatalf("%s's open request after the controller's todo is %+v (held %t), want the controller's, carried by generation 2", issue, request, held)
	}
	t.Logf("the request on %s saved #%d at %s as its snapshot, read no candidate, kept its gate, and started generation 2 in %s",
		issue, row.Merge.Number, row.Merge.SHA, row.Phase)
}

// changeStarted is the change's start: the branch moves to main's head before the first task, the
// pull request's read fills the snapshot's base and final head, and the first task names the start
// of the working copy at the branch with the final head the earlier change merged, as every task of
// a next change does (`legion working-copy --merged-head`).
func changeStarted(r *doneByChecksRig, issue string, sent int) {
	t := r.t
	t.Helper()
	branch := claim.IssueBranch(issue)
	planner := r.worker(claim.RolePlanner)
	if task := r.taskOf(planner); !strings.Contains(task.Message, fmt.Sprintf("legion working-copy --branch %s --base main --merged-head %s", branch, stepRecordsHead)) {
		t.Fatalf("the first task of %s names no start of its working copy at %s with the merged head %s: %q", planner.token, branch, stepRecordsHead, task.Message)
	}
	moves := r.standIn.refWritesOf(branch)
	if len(moves) == 0 || moves[len(moves)-1].sha != doneByChecksMergeCommit || moves[len(moves)-1].caller != "daemon" {
		t.Fatalf("the writes of %s on GitHub at the change's first task are %+v, want the daemon's move to main's head %s", branch, moves, doneByChecksMergeCommit)
	}
	after, _ := r.standIn.requestsSince(sent)
	read := fmt.Sprintf("daemon GET /repos/%s/pulls/%d", liveRepo, doneByChecksPull)
	if row := r.issueRow(issue); !slices.Contains(after, read) || row.Merge.Head != stepRecordsHead || row.Merge.Base != "main" {
		t.Fatalf("%s's snapshot at the change's first task is %+v after the daemon's requests %v, want the base main and the final head %s that %s fills",
			issue, row.Merge, after, stepRecordsHead, read)
	}
	planner.endTurn()
	t.Logf("the change of %s started: the daemon's %s of %s to %s, %s, and the first task names the start of the working copy at %s",
		issue, moves[len(moves)-1].method, branch, doneByChecksMergeCommit, read, branch)
}

// endedOnTheOwnersWithdrawal is the owning architect's withdrawal of the controller's request with
// its evidence: the change opened no pull request, so it ends, and the issue waits in verifying at
// generation 2. The request's start launches the architect again in a lingering tree's resume, so
// its pane comes up in that launch (relaunched) before it asks for a grant.
func endedOnTheOwnersWithdrawal(r *doneByChecksRig, issue string) {
	t := r.t
	t.Helper()
	request, held := r.openRequest(issue)
	if !held {
		t.Fatalf("%s holds no open request to withdraw", issue)
	}
	architect := r.worker(claim.RoleArchitect)
	if lastLaunch(t, r.rt, architect.token).BootToken != architect.bootToken {
		r.relaunched(architect)
	}
	// Once close-wait.md shows the end, its row takes the end out of the stored wait (ClearWaitShown).
	r.heldOutbox.hold(issue, record.OutboxKindCloseWaitPublish)
	status, body := r.d.request(http.MethodPost, "/legion/v1/defects/withdraw", api.DefectWithdrawRequest{GrantID: architect.grant(), Issue: issue,
		Defect: strconv.FormatInt(request.ID, 10), Reason: "The widgets report their merge on main: the check after the merge passes there."}, false)
	var withdrawn api.DefectWithdrawResponse
	if status != http.StatusOK || json.Unmarshal(body, &withdrawn) != nil || withdrawn.State != "withdrawn" {
		t.Fatalf("the owner's withdrawal of request %d of %s = %d %s, want 200 withdrawn", request.ID, issue, status, body)
	}
	r.awaitIssue(issue, "the request's withdrawal", func(got api.Issue) error {
		if err := inVerifying(got); err != nil {
			return err
		}
		if got.Generation != 2 {
			return fmt.Errorf("it stands at generation %d, want the change's 2", got.Generation)
		}
		return nil
	})
	if ended := r.storedWait(issue).Ended; ended == nil || ended.Generation != 2 || ended.PullRequest != 0 {
		t.Fatalf("%s's stored wait after the withdrawal names the end %+v, want change 2 ended with no pull request", issue, ended)
	}
	r.heldOutbox.releaseKind(issue, record.OutboxKindCloseWaitPublish)
}

// closesOnTheNewAssessment is the close after the change's end. A pass of the check after the merge,
// at a commit that holds the merge, comes first, and the issue still waits: a production check of
// generation 2 opens at the retained merge, replaces first's row, and holds the close. Its look 1
// reports pass, and the read after it closes the issue. The hold is asserted before the test reads
// the new check or its look, so a daemon that closes on the earlier generation's pass fails there.
func closesOnTheNewAssessment(r *doneByChecksRig, issue string, first record.ProductionCheck) {
	t := r.t
	t.Helper()
	passed := r.awaitResultFact(r.record("pass", r.standIn.commitOnMain(doneByChecksLaterCommit)))
	r.awaitCloseRead(issue, "the pass of the check after the merge", passed, func(read doneByChecksRead) error {
		if block, held := read.check(doneByChecksCheck); !held || block.PassStands.Answer != dispatch.PassStandsYes {
			return fmt.Errorf("%s answers %+v, want yes", doneByChecksCheck, block.PassStands)
		}
		return nil
	})
	r.awaitIssue(issue, "each check passing before the new production check's pass", func(got api.Issue) error {
		if got.Phase == phase.Done {
			return fmt.Errorf("it closed at generation %d before its new production check's pass", got.Generation)
		}
		if production := productionOf(got); got.Phase != phase.Verifying || production == nil || production.State != record.ProductionOpen || production.Generation != 2 {
			return fmt.Errorf("it stands in %s with its production term %+v, want verifying with generation 2's check open", got.Phase, production)
		}
		return nil
	})
	if check := readProductionCheck(t, r.st.Pool(), r.records, issue); !check.Open() || check.Generation != 2 || check.MergeSHA != doneByChecksMergeCommit ||
		check.OpenedAt.Equal(first.OpenedAt) {
		t.Fatalf("%s's production check after the change's end is %+v, want generation 2's own open at %s in place of generation 1's", issue, check, doneByChecksMergeCommit)
	}
	tester := r.worker(claim.RoleTester)
	opened, lookID, _ := r.lookOf(tester, 1, stepRecordsWait)
	reported := r.reportLook(tester, opened, 1, lookID, "pass", nil)
	tester.endTurn()
	r.awaitCloseReadApplied(issue, "the new production check's pass", reported, passesAt(doneByChecksBeforeCheck, stepRecordsHead))
	r.awaitIssue(issue, "the new production check's pass", inPhase(phase.Done))
	if row := r.issueRow(issue); row.ClosedOnChecksAt == nil {
		t.Fatalf("%s closed with no closed_on_checks_at", issue)
	}
}

// A person's todo on a merged issue whose branch holds a commit after its merged head starts the
// next change with the branch left where it stands. The owning architect is told once that the
// branch was left and that the base is to be merged into it, though the admission and the gate's
// opening each queue a branch row that finds the branch left. The planner's first task names the
// start of its working copy at the branch, `legion working-copy --branch legion/<KEY> --base main
// --merged-head <head>`, whose run tells the worker to merge main first where the branch is behind
// it; no daemon prompt carries that hint itself.
func TestANextChangesBranchWithLaterCommitsTellsTheOwnerToMergeItsBase(t *testing.T) {
	t.Parallel()
	r := newDoneByChecksRigWith(t, doneByChecksOptions{production: claim.RoleTester,
		issues: []doneByChecksIssueSpec{
			{title: doneByChecksTitle, verification: doneByChecksBothChecks, number: doneByChecksPull, head: stepRecordsHead},
		}})
	key := r.key
	branch := claim.IssueBranch(key)
	closedByAPersonAfterItsMerge(r, key)
	pool := r.st.Pool()
	recordOutboxWrites(t, pool)
	writes := len(r.standIn.refWritesOf(branch))
	later := r.standIn.commitOnBranch(branch, doneByChecksBranchLaterCommit)
	r.person(http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "todo"}, http.StatusOK, nil)

	planner := r.worker(claim.RolePlanner)
	prompt := r.taskOf(planner)
	if start := fmt.Sprintf("legion working-copy --branch %s --base main --merged-head %s", branch, stepRecordsHead); !strings.Contains(prompt.Message, start) {
		t.Fatalf("the planner's first task of the next change does not name `%s`, whose run tells it to merge main first: %q", start, prompt.Message)
	}
	if head := r.standIn.head(branch); head != later {
		t.Fatalf("%s on GitHub at the next change's first task stands at %s, want %s, the commit after its merged head", branch, head, later)
	}
	if moves := r.standIn.refWritesOf(branch); len(moves) > writes {
		t.Fatalf("GitHub took the writes %+v of %s after the person's todo, want none: its tip %s is work the merge does not hold", moves[writes:], branch, later)
	}

	// The planner's start waited for every older issue_branch row of the issue (record's
	// outboxInOrder), so by its task each branch row has run and queued whatever notice it queues.
	if written, standing := outboxWrites(t, pool, key, record.OutboxKindIssueBranch), outboxRowsOfKind(t, pool, key, record.OutboxKindIssueBranch); written < 2 || standing != 0 {
		t.Fatalf("%s's next change wrote %d issue_branch rows, %d of them standing, at the planner's first task; want the admission's and the gate opening's, each run", key, written, standing)
	}
	// Each branch row has run, so its notice stands in the outbox or has gone; the publisher's own
	// lane is all this waits for, and a notice that never comes fails here rather than at the test
	// binary's deadline (the tester's reading of c1 at dd516edc: 1,170 s).
	testwait.WithinPolling(t, 30*time.Second, 100*time.Millisecond, "the delivery of every next-change-workspace notice of "+key, func() bool {
		return len(noticesOfKind(t, pool, key, "next-change-workspace")) == 0
	})
	notices := r.architectNotices(key, "next-change-workspace")
	if len(notices) != 1 {
		t.Fatalf("the owning architect of %s was told %d next-change-workspace notices of its one next change, want one: %+v", key, len(notices), notices)
	}
	for _, name := range []string{branch, later, "main"} {
		if !strings.Contains(notices[0].Payload, name) {
			t.Fatalf("the owning architect of %s was told %q, want it to name %s", key, notices[0].Payload, name)
		}
	}
	ownerSentences := noticeSentences(notices[0].Payload)
	ownerLast := ownerSentences[len(ownerSentences)-1]
	if !strings.Contains(ownerLast, "main") || !strings.Contains(ownerLast, branch) {
		t.Fatalf("the last sentence of the owner's notice = %q, want it to name both main and %s", ownerLast, branch)
	}
}

// A fresh generation-2 read passes a before_merge check outside the production look's set while
// its after_merge check, which the look runs, still answers no result, so the production repair
// stays open. Before that read a result of the after_merge check at a commit before the merge asked
// for the failure's bound assessment, and the tester's look passed it, so the failure's own
// assessment answers it and only the look's check without a pass keeps the repair open. The
// admitted case awaits gate registration; the held case stops its planner's task through the
// owner's route. Both keep the production failure and unfinished task at the read, then ordinary
// gate registration, or the owner's replan that gives the stopped task new steps, starts the repair
// on its own new PR.
func TestAProductionRepairSurvivesACheckReadBeforeItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name string
		held bool
	}{
		{name: "admitted"},
		{name: "held", held: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			var holdReads atomic.Bool
			holdReads.Store(true)
			var spec string
			var failure record.Defect
			r := newDoneByChecksRigWith(t, doneByChecksOptions{production: claim.RoleTester,
				tune: func(o *overrides) {
					o.controllerTicks = make(chan time.Time)
					o.holdOutbox = func(row record.OutboxRow) bool {
						return row.Kind == record.OutboxKindCloseRead && holdReads.Load()
					}
				},
				beforeBoot: func(r *doneByChecksRig, made []madeIssue) {
					spec = made[0].spec
					failure = r.seedProductionRepair()
				},
				issues: []doneByChecksIssueSpec{{title: doneByChecksTitle, verification: doneByChecksBothChecks,
					number: doneByChecksPull, head: stepRecordsHead, mergedAs: doneByChecksMergeCommit, mergedBase: "main"}},
			})
			owner := &ownerStepsRig{stepRecordsRig: r.stepRecordsRig}
			registerGate := func() {
				status, body := r.d.request(http.MethodPost, "/legion/v1/gates/register", map[string]any{
					"grantId": r.worker(claim.RoleArchitect).grant(), "issue": r.key, "artifactId": spec, "version": 1}, false)
				if status != http.StatusOK {
					t.Fatalf("register the repair's approved gate = %d %s, want 200", status, body)
				}
				r.awaitIssue(r.key, "ordinary admission after gate registration", inPhase(phase.Planning))
			}
			readFailure := func() record.Defect {
				var got *record.Defect
				if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) (err error) {
					got, err = r.records.Defect(ctx, tx, r.key, failure.ID)
					return err
				}); err != nil {
					t.Fatalf("read the repair's production failure: %v", err)
				}
				if got == nil {
					t.Fatal("the repair lost its production failure")
				}
				return *got
			}
			tester := r.worker(claim.RoleTester)
			if scenario.held {
				registerGate()
				planner := r.worker(claim.RolePlanner)
				r.taskOf(planner)
				stopTheTask(r.stepRecordsRig)
				planner.endTurn()
				r.awaitIssue(r.key, "the owner's stop of the repair", inPhase(phase.Held))
				testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the stopped planner to be suspended", func() bool {
					return r.d.claim(planner.token).State == "suspended"
				})
				owner.holds(r.key, record.HoldTaskStopped)
			} else {
				r.awaitIssue(r.key, "the repair awaiting its gate registration", inPhase(phase.Admitted))
			}
			if check := readProductionCheck(t, r.st.Pool(), r.records, r.key); check.Generation != 1 || check.Outcome != record.CheckDefect || check.Open() {
				t.Fatalf("the predecessor's production check = %+v, want generation 1's failed check, closed", check)
			}
			// Each read here passes the before_merge check, which the production look does not run,
			// and answers no result for the after_merge check, which it runs.
			outsidePassOnly := func(read doneByChecksRead) error {
				if err := namesMerge(doneByChecksCheck, doneByChecksMergeCommit)(read); err != nil {
					return err
				}
				if err := passesAt(doneByChecksBeforeCheck, stepRecordsHead)(read); err != nil {
					return err
				}
				if block, held := read.check(doneByChecksCheck); !held ||
					block.PassStands.Answer != dispatch.PassStandsNo || block.PassStands.Reason != dispatch.PassStandsReasonNoResult {
					return fmt.Errorf("%s answers %+v (present %t), want no for reason no_result", doneByChecksCheck, block.PassStands, held)
				}
				return nil
			}
			// A result asks for the bound assessment only where the newest read holds a check the
			// look runs and the stored wait carries the failure, which a first read of generation 2
			// writes.
			passedAt := r.awaitResultFact(r.recordCheck(doneByChecksBeforeCheck, "pass", stepRecordsHead))
			holdReads.Store(false)
			r.awaitCloseRead(r.key, "the independent Verification result", passedAt, outsidePassOnly)
			holdReads.Store(true)
			// A pass at main's head before the merge holds no merge, so the after_merge check still
			// answers no result, and the result asks for the assessment all the same.
			r.awaitResultFact(r.record("pass", doneByChecksBaseCommit))
			lookOpened, lookID, _ := r.lookOf(tester, 1, stepRecordsWait)
			assessed := r.reportLook(tester, lookOpened, 1, lookID, "pass", nil)
			tester.endTurn()
			checkBefore := readProductionCheck(t, r.st.Pool(), r.records, r.key)
			if checkBefore.Generation != 2 || checkBefore.MergeSHA != doneByChecksMergeCommit || checkBefore.Open() ||
				checkBefore.Outcome != record.CheckRecorded || !checkBefore.OpenedAt.After(failure.ReportedAt) {
				t.Fatalf("the failure's assessment = %+v, want generation 2's at the retained merge %s, opened after the failure and passed",
					checkBefore, doneByChecksMergeCommit)
			}
			before := r.issueRow(r.key)
			taskBefore, ok := owner.storedPlan(r.key, 2).TaskOf("default")
			if !ok {
				t.Fatal("the repair's plan holds no default task")
			}
			wantState := record.TaskWaiting
			if scenario.held {
				wantState = record.TaskStopped
			}
			if before.Generation != 2 || before.NextChange != 2 || taskBefore.State != wantState ||
				!reflect.DeepEqual(readFailure(), failure) {
				t.Fatalf("the repair before the read = %+v, task %+v, failure %+v; want change 2 with its unfinished task and original production failure",
					before, taskBefore, readFailure())
			}
			if before.Merge.Number != doneByChecksPull || before.Merge.SHA != doneByChecksMergeCommit ||
				before.NextChangeFollows != doneByChecksPull || before.NextChangeFollowsRepo != liveRepo {
				t.Fatalf("the repair retains merge %+v and follows %s#%d, want predecessor %s#%d at %s", before.Merge,
					before.NextChangeFollowsRepo, before.NextChangeFollows, liveRepo, doneByChecksPull, doneByChecksMergeCommit)
			}
			shown := r.d.state().Issues[r.key]
			if pr := shown.PullRequest; pr != nil {
				t.Fatalf("the repair already has a pull request row: %+v, want none beyond the retained predecessor merge", pr)
			}

			// The read the result and the report asked for is the first to begin after the passed
			// assessment; releasing the outbox lets the daemon make it and run judgeOpenChange on it
			// before the assertions below.
			holdReads.Store(false)
			read := r.awaitCloseRead(r.key, "the read after the passed assessment", assessed, outsidePassOnly)
			if read.generation != 2 {
				t.Fatalf("the applied read was for generation %d, want the repair's generation 2", read.generation)
			}
			after := r.issueRow(r.key)
			taskAfter, ok := owner.storedPlan(r.key, 2).TaskOf("default")
			if !ok {
				t.Fatal("the repair's plan holds no default task")
			}
			if after.Generation != before.Generation || after.NextChange != before.NextChange || after.NextChanges != before.NextChanges ||
				after.Phase != before.Phase || after.Status != before.Status || !reflect.DeepEqual(taskAfter, taskBefore) {
				t.Fatalf("the check read completed or moved the unperformed production repair: before generation %d change %d phase %s task %+v; after generation %d change %d phase %s task %+v",
					before.Generation, before.NextChange, before.Phase, taskBefore, after.Generation, after.NextChange, after.Phase, taskAfter)
			}
			if wait := r.storedWait(r.key); wait.Unread != nil {
				t.Fatalf("the repair survived only because the applied read did not count: %+v", wait.Unread)
			}
			if !reflect.DeepEqual(after.Hold, before.Hold) || !reflect.DeepEqual(readFailure(), failure) {
				t.Fatalf("the check read changed the repair's hold or failure: hold %+v -> %+v, failure %+v -> %+v",
					before.Hold, after.Hold, failure, readFailure())
			}
			if got := readProductionCheck(t, r.st.Pool(), r.records, r.key); !reflect.DeepEqual(got, checkBefore) {
				t.Fatalf("the check read changed the passed assessment: before %+v, after %+v", checkBefore, got)
			}
			var checks, looks int
			if err := r.st.Pool().QueryRow(context.Background(), `select
				(select count(*) from production_checks where issue = $1),
				(select count(*) from outbox where issue = $1 and kind = 'supervise' and (payload->>'checkLook')::int > 0)`,
				r.key).Scan(&checks, &looks); err != nil {
				t.Fatal(err)
			}
			if checks != 2 || looks != 0 {
				t.Fatalf("the repair has %d production checks and %d queued looks, want the predecessor's failed check, the passed assessment and no new look", checks, looks)
			}

			if scenario.held {
				// A version that gives the stopped task new steps is the supported release; no store
				// edit or forced execution stands in for the owner's decision. The task holds
				// implementation work, so the version keeps it.
				artifact := owner.document("plan.md", strings.Replace(planOf("implementer", "tester"), "#a ", "#default ", 1))
				if status, body := owner.registerPlan(artifact, 1); status != http.StatusOK {
					t.Fatalf("register_plan of %s's plan that gives task default new steps = %d %s, want 200", r.key, status, body)
				}
			} else {
				registerGate()
				r.walkPlanning()
			}
			r.awaitIssue(r.key, "the repair's ordinary start of implementation", inPhase(phase.Implementing))
			if row := r.issueRow(r.key); row.Generation != 2 || row.NextChange != 2 || row.Hold != nil {
				t.Fatalf("the repair's implementation = %+v, want the same change 2, with no hold", row)
			}
			implementer := r.worker(claim.RoleImplementer)
			r.taskOf(implementer)
			base := r.standIn.head("main")
			if head := r.standIn.head(claim.IssueBranch(r.key)); head != base {
				t.Fatalf("the repair's branch starts at %s, want main's %s before its new commit", head, base)
			}
			r.standIn.open(doneByChecksSecondPull, claim.IssueBranch(r.key), doneByChecksSecondHead)
			opened := r.publishPull(doneByChecksSecondPull, "opened")
			r.awaitProcessed("github", opened)
			r.awaitIssue(r.key, "the repair's own nonempty pull request", func(issue api.Issue) error {
				if pr := issue.PullRequest; pr == nil || pr.Number != doneByChecksSecondPull || pr.Head != doneByChecksSecondHead ||
					pr.State != string(record.PullRequestOpen) || pr.Head == base || pr.Head == before.Merge.Head {
					return fmt.Errorf("the repair's pull request = %+v, want its own open #%d at a new head above %s", pr, doneByChecksSecondPull, base)
				}
				return nil
			})
			r.finish(implementer, "implement", api.HandoffCompleteRequest{Summary: "repaired the widget cache", Commit: doneByChecksSecondHead}, phase.Testing)
			if row := r.issueRow(r.key); row.Generation != 2 || row.NextChange != 2 || !reflect.DeepEqual(readFailure(), failure) {
				t.Fatalf("the repair after implementation = %+v, failure %+v; want the same change and carried failure until its own merge", row, readFailure())
			}
		})
	}
}
