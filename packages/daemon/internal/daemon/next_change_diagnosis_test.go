package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	// The pull request of another branch that Dispatch attributes to the issue by its prose and that
	// merges before the passes: its number, branch, head and merge, and a commit of main after that
	// merge, which the after-merge check passes at.
	nextChangeDiagnosisForeignPull   = 43
	nextChangeDiagnosisForeignBranch = "docs/bootstrap-apply-record-links"
	nextChangeDiagnosisForeignHead   = "d0c5d0c5d0c5d0c5d0c5d0c5d0c5d0c5d0c5d0c5"
	nextChangeDiagnosisForeignMerged = "3e46e00000000000000000000000000000000043"
	nextChangeDiagnosisForeignPass   = "c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7"
	// The pull request the change opens on the issue's own branch beside the foreign one, in the
	// case where a row of that branch stands: its number and head.
	nextChangeDiagnosisOwnPull = 44
	nextChangeDiagnosisOwnHead = "a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4"
	// nextChangeDiagnosisTaskText is the text of the one task of the owner's plan of the new change,
	// default, which is the task stopTheTask stops.
	nextChangeDiagnosisTaskText = "Split the guides into documents of their own."
)

// nextChangeDiagnosisPlan is the plan state of the new change when the pull request of another
// branch opens. The rig's one admission slot holds the new change before its first step, where its
// generation has no plan rows though the generations before it hold theirs; each case with plan
// rows registers the owner's plan before that slot frees.
type nextChangeDiagnosisPlan int

const (
	// nextChangeDiagnosisNoPlanRows is no plan rows at the change's generation.
	nextChangeDiagnosisNoPlanRows nextChangeDiagnosisPlan = iota
	// nextChangeDiagnosisStoppedTask is the owner's plan, its one task stopped by the owner.
	nextChangeDiagnosisStoppedTask
	// nextChangeDiagnosisRestartedTask is that stopped task, which a later version of the plan starts
	// again after the merge and before the passes.
	nextChangeDiagnosisRestartedTask
)

// Each case is one real daemon. An issue's merged work and a real failing after-merge result open
// a next change that carries that check and has opened no pull request of its own. A pull request
// of another branch of the issue's repository, which Dispatch attributes to the issue by its prose,
// stands open, or merges, before the passes that resolve the change's reason. It keeps no change
// open: whatever plan the change holds, the read of those passes ends the change, at the
// generation, the count of changes and the merge it had when it opened. The last case is the
// control: a pull request the change opened on the issue's own branch keeps it open beside the
// merged one, though the same read resolves its reason.
func TestAPullRequestOfAnotherBranchKeepsNoNextChangeOpen(t *testing.T) {
	t.Parallel()
	t.Run("an attributed open pull request of another branch, then none, before all-pass reads", func(t *testing.T) {
		t.Parallel()
		nextChangeDiagnosisOpenAttribution(t)
	})
	for _, c := range []struct {
		name   string
		plan   nextChangeDiagnosisPlan
		ownRow bool
	}{
		{name: "plan rows: the owner's task stays stopped across the foreign merge", plan: nextChangeDiagnosisStoppedTask},
		{name: "plan rows: a later plan starts the stopped task again after the foreign merge", plan: nextChangeDiagnosisRestartedTask},
		{name: "no plan rows: the generation rose after its plan rows were written", plan: nextChangeDiagnosisNoPlanRows},
		{name: "no plan rows: the change's own pull request on the issue's branch keeps it open beside the foreign one", plan: nextChangeDiagnosisNoPlanRows, ownRow: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			nextChangeDiagnosisForeignMerge(t, c.plan, c.ownRow)
		})
	}
}

// nextChangeDiagnosisChange boots the rig as options say, merges the issue's own pull request with
// its before-merge checks passing, and records a real failing after-merge result, which opens a
// next change. It walks that change's planning, and answers the rig and the change as it stands in
// implementing, carrying only c-live, with no pull request of its own.
func nextChangeDiagnosisChange(t *testing.T, options doneByChecksOptions) (*doneByChecksRig, nextChangeDiagnosisState) {
	t.Helper()
	const verification = "# Verification\n\n" +
		":::check{#c-unit surface=\"cli\" when=\"before_merge\" run=\"go test ./internal/widgets/\"}\nThe widgets pass their unit tests.\n:::\n\n" +
		":::check{#c-preview surface=\"cli\" when=\"before_merge\" run=\"go test ./internal/widgets/\"}\nThe widgets pass their preview.\n:::\n\n" +
		":::check{#c-live surface=\"cli\" when=\"after_merge\" run=\"go test ./internal/widgets/\"}\nThe merged widgets work.\n:::\n"
	options.issues = []doneByChecksIssueSpec{
		{title: doneByChecksTitle, verification: verification, number: doneByChecksPull, head: stepRecordsHead},
	}
	r := newDoneByChecksRigWith(t, options)
	key := r.key
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("diagnostic failure: daemon boundary log\n%s", r.logs.String())
		}
	})
	r.walkToReview(stepRecordsHead)
	for _, check := range []string{"c-unit", "c-preview"} {
		r.awaitResultFact(r.recordCheck(check, "pass", stepRecordsHead))
	}
	r.walkReviewToMerging(doneByChecksPull, stepRecordsHead)
	merged, status, body := r.mergeAndComplete(doneByChecksPull, doneByChecksMergeCommit)
	if status != http.StatusOK {
		t.Fatalf("the predecessor's merger completion = %d %s, want 200", status, body)
	}
	r.awaitAttribution()
	r.awaitCloseRead(key, "the predecessor merge", merged, namesMerge("c-live", doneByChecksMergeCommit))
	r.awaitIssue(key, "the predecessor merge", inVerifying)
	predecessor := r.issueRow(key)
	if !predecessor.Merge.Complete() || predecessor.NextChange != 0 {
		t.Fatalf("the predecessor lacks a retained complete merge or already has a change: %+v", predecessor)
	}

	failedResult := r.recordCheck("c-live", "fail", r.standIn.commitOnMain(doneByChecksLaterCommit))
	failed := r.awaitResultFact(failedResult)
	r.awaitCloseRead(key, "the real failing result", failed, cLiveFails)
	r.awaitIssue(key, "the check-created next change", func(issue api.Issue) error {
		if issue.Generation != predecessor.Generation+1 || issue.Phase != phase.Planning {
			return fmt.Errorf("generation/phase = %d/%s, want %d/planning", issue.Generation, issue.Phase, predecessor.Generation+1)
		}
		return nil
	})
	r.walkPlanning()
	baseline := nextChangeDiagnosisSnapshot(r)
	if baseline.issue.Phase != phase.Implementing || baseline.issue.NextChange != baseline.issue.Generation ||
		baseline.issue.NextChanges != predecessor.NextChanges+1 || baseline.issue.Merge != predecessor.Merge ||
		baseline.issue.NextChangeFollows != predecessor.Merge.Number || baseline.issue.NextChangeFollowsRepo != predecessor.Merge.Repo ||
		baseline.pull != nil || !nextChangeDiagnosisOnlyCheck(baseline, failedResult, baseline.issue.Generation) {
		t.Fatalf("the fixture did not create a no-PR implementing change carrying only c-live at the retained merge: %+v", baseline)
	}
	if !slices.ContainsFunc(baseline.wait.Checks, func(check record.WaitCheck) bool {
		return check.ID == "c-live" && check.Reason == dispatch.PassStandsReasonFail
	}) {
		t.Fatalf("the fixture has no stored c-live failure before its pass: %+v", baseline.wait)
	}
	r.awaitCloseWaitDocument(key, "the original failed wait", "c-live", "fail")
	return r, baseline
}

// cLiveFails is a read in which Dispatch decides c-live as failed.
func cLiveFails(read doneByChecksRead) error {
	block, found := read.check("c-live")
	if !found || block.PassStands.Answer != dispatch.PassStandsNo || block.PassStands.Reason != dispatch.PassStandsReasonFail {
		return fmt.Errorf("c-live = %+v, want a deciding failure", block.PassStands)
	}
	return nil
}

// nextChangeDiagnosisOpenAttribution resolves the change's only reason while an open pull request
// of another branch is attributed to the issue, and the read of that pass ends the change. Once no
// attributed pull request stays open, a later pass of every check opens no change again.
func nextChangeDiagnosisOpenAttribution(t *testing.T) {
	r, baseline := nextChangeDiagnosisChange(t, doneByChecksOptions{})
	key := r.key
	// Hold only unleased read work while the real attribution and results are committed.
	nextChangeDiagnosisHoldReads(r)
	const unrelatedBranch = "unrelated/widgets"
	r.standIn.open(doneByChecksSecondPull, unrelatedBranch, doneByChecksSecondHead)
	r.standIn.setPullProse(doneByChecksSecondPull, "An unrelated widget change", "This separate work mentions "+key+".")
	// The daemon records no event of a pull request on no issue's branch that no issue links
	// (intake's decodePullRequest), so Dispatch's attribution, which the daemon applies, is the barrier.
	r.publishPullAs(doneByChecksSecondPull, "opened", "diagnosis-unrelated-opened")
	r.awaitApplied("the unrelated PR's prose attribution", key, nextChangeDiagnosisAttribution(key, liveRepo, doneByChecksSecondPull, true))
	r.awaitAnswerOf("c-unit", "the unrelated attributed open head", subjectNamed(doneByChecksSecondHead))
	if t.Failed() {
		t.FailNow()
	}
	for _, check := range []string{"c-unit", "c-preview"} {
		r.awaitResultFact(r.recordCheck(check, "pass", doneByChecksSecondHead))
	}
	const stage = "the resolving pass with the unrelated PR attributed"
	passingCommit := r.standIn.commitOnMain(doneByChecksPassCommit)
	passed := r.awaitResultFact(r.recordCheck("c-live", "pass", passingCommit))
	nextChangeDiagnosisAllPass(r, stage)
	r.heldOutbox.releaseKind(key, record.OutboxKindCloseRead)
	nextChangeDiagnosisEnds(r, stage, passed, baseline.issue)

	nextChangeDiagnosisHoldReads(r)
	r.standIn.setPullProse(doneByChecksSecondPull, "An unrelated widget change", "No issue reference.")
	r.publishPullAs(doneByChecksSecondPull, "edited", "diagnosis-unrelated-unattributed")
	r.awaitApplied("removal of the unrelated PR's attribution", key, nextChangeDiagnosisAttribution(key, liveRepo, doneByChecksSecondPull, false))
	for _, check := range []string{"c-unit", "c-preview"} {
		r.awaitAnswerOf(check, "no attributed open PR remains", func(answer doneByChecksAnswer) error {
			if len(answer.PassStands.Subjects) != 1 || answer.PassStands.Subjects[0].Basis.Commit != stepRecordsHead {
				return fmt.Errorf("subjects = %+v, want only the predecessor's merged head %s", answer.PassStands.Subjects, stepRecordsHead)
			}
			return nil
		})
	}
	if t.Failed() {
		t.FailNow()
	}
	nextChangeDiagnosisAllPass(r, "no attributed open PR and all three checks passing")
	r.awaitResultFact(r.recordCheck("c-live", "pass", passingCommit))
	r.heldOutbox.releaseKind(key, record.OutboxKindCloseRead)
	after := r.issueRow(key)
	if after.NextChange != 0 {
		t.Fatalf("the all-pass result after the change ended opened change %d: %+v", after.NextChange, after)
	}
	nextChangeDiagnosisIdentity(t, baseline.issue, after)
}

// nextChangeDiagnosisForeignMerge walks generation 2, a next change, to the merge of its own pull
// request from the issue's branch, then opens generation 3, a next change that opened no pull
// request, while another root holds the rig's one admission slot. The change takes its plan as plan
// says, and where ownRow says, a pull request opens on the issue's branch. Then a pull request of
// another branch of the issue's repository opens, unlinked, Dispatch attributes it to the issue by
// its prose, and it merges. Only after that merge do the passes that resolve every carried reason
// arrive. The read of those passes ends the change, or, where ownRow says, leaves it open on its
// own open pull request with nothing else to wait for.
func nextChangeDiagnosisForeignMerge(t *testing.T, plan nextChangeDiagnosisPlan, ownRow bool) {
	r, first := nextChangeDiagnosisChange(t, doneByChecksOptions{beforeBoot: func(r *doneByChecksRig, _ []madeIssue) {
		r.cfg.AdmissionCap = 1
	}})
	key, branch := r.key, claim.IssueBranch(r.key)
	// Let a real close read see the passed head while its own pull request is still open.
	nextChangeDiagnosisHoldReads(r)
	r.standIn.open(doneByChecksSecondPull, branch, doneByChecksSecondHead)
	r.awaitProcessed("github", r.publishPullAs(doneByChecksSecondPull, "opened", "diagnosis-own-opened"))
	var passedBefore time.Time
	for _, check := range []string{"c-unit", "c-preview"} {
		passedBefore = r.awaitResultFact(r.recordCheck(check, "pass", doneByChecksSecondHead))
	}
	r.walkImplementing(doneByChecksSecondHead)
	r.walkTesting(doneByChecksSecondHead)
	r.walkReviewToMerging(doneByChecksSecondPull, doneByChecksSecondHead)
	r.heldOutbox.releaseKind(key, record.OutboxKindCloseRead)
	r.awaitCloseRead(key, "the passed head before its own merge", passedBefore, func(read doneByChecksRead) error {
		want := record.UnmergedHead{Task: planmodel.DefaultTask, Head: doneByChecksSecondHead}
		if read.generation != first.issue.Generation || !slices.Contains(read.answer.Unmerged, want) {
			return fmt.Errorf("generation %d, unmerged heads %+v, want generation %d with %+v", read.generation, read.answer.Unmerged, first.issue.Generation, want)
		}
		return nil
	})
	unmerged := nextChangeDiagnosisSnapshot(r)
	if unmerged.issue.Phase != phase.Merging || unmerged.issue.NextChange != first.issue.Generation ||
		!nextChangeDiagnosisOwnRow(unmerged.pull, doneByChecksSecondPull, branch, doneByChecksSecondHead, record.PullRequestOpen) ||
		!nextChangeDiagnosisOnlyCheck(unmerged, first.defects[0].Result, first.issue.Generation) {
		t.Fatalf("the pre-merge read must leave generation %d merging on its own open #%d with only the original c-live reason: %+v",
			first.issue.Generation, doneByChecksSecondPull, unmerged)
	}
	merged, status, body := r.mergeAndComplete(doneByChecksSecondPull, doneByChecksSecondMerge)
	if status != http.StatusOK {
		t.Fatalf("generation %d's merger completion = %d %s, want 200", first.issue.Generation, status, body)
	}
	r.awaitCloseRead(key, "generation 2's own merge", merged, func(read doneByChecksRead) error {
		if err := namesMerge("c-live", doneByChecksSecondMerge)(read); err != nil {
			return err
		}
		block, _ := read.check("c-live")
		if read.generation != first.issue.Generation || len(read.answer.Unmerged) != 0 ||
			block.PassStands.Answer != dispatch.PassStandsNo || block.PassStands.Reason != dispatch.PassStandsReasonNoResult {
			return fmt.Errorf("own merge at generation %d: c-live = %+v, unmerged heads = %+v; want generation %d, no new result and no unmerged heads",
				read.generation, block.PassStands, read.answer.Unmerged, first.issue.Generation)
		}
		return nil
	})
	r.awaitIssue(key, "generation 2's own merge", inVerifying)
	settled := nextChangeDiagnosisSnapshot(r)
	predecessor := settled.issue
	if predecessor.Generation != first.issue.Generation || predecessor.NextChange != 0 || predecessor.NextChanges != first.issue.NextChanges ||
		predecessor.Merge.Number != doneByChecksSecondPull || predecessor.Merge.SHA != doneByChecksSecondMerge ||
		!nextChangeDiagnosisOwnRow(settled.pull, doneByChecksSecondPull, branch, doneByChecksSecondHead, record.PullRequestMerged) ||
		!settled.pull.MergedAsOwn || len(settled.defects) != 0 {
		t.Fatalf("the predecessor = %+v, want generation %d resolved by its own merge of #%d with no open reason or change",
			settled, first.issue.Generation, doneByChecksSecondPull)
	}
	// The publisher clears Ended from the stored wait after Dispatch accepts it. Later
	// versions need not repeat it, so look for the receipt in the document's history.
	lastRead := 0
	receipt := fmt.Sprintf("close-wait.md to record generation %d's merge as #%d", first.issue.Generation, doneByChecksSecondPull)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, receipt, func() bool {
		id, numbers, err := r.documentListing(key, record.CloseWaitDocumentSlug)
		if err != nil {
			t.Fatal(err)
		}
		for _, number := range numbers {
			if number <= lastRead {
				continue
			}
			markdown, err := r.versionMarkdown(id, number)
			if err != nil {
				t.Fatal(err)
			}
			version, err := record.ParseCloseWaitDocument(markdown)
			if err != nil {
				t.Fatalf("parse close-wait.md version %d of %s: %v", number, key, err)
			}
			lastRead = number
			if ended := version.Ended; ended != nil && ended.Generation == first.issue.Generation && ended.PullRequest == doneByChecksSecondPull {
				t.Logf("close-wait.md version %d records generation %d's merge as #%d", number, ended.Generation, ended.PullRequest)
				return true
			}
		}
		return false
	})

	// A root waiting for its design approval holds the rig's one admission slot, so the next change
	// waits before its first step, with no plan rows, until that root closes.
	var filler createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": "An issue awaiting its design approval",
		"spec": "Keep the admission slot until its design is approved.\n"}, http.StatusCreated, &filler)
	r.person(http.MethodPatch, "/api/v1/issues/"+filler.Key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, filler.Key+" to hold the only admission slot", func() bool {
		return slices.Contains(r.d.state().Admission.Active, filler.Key)
	})
	failedResult := r.recordCheck("c-live", "fail", r.standIn.commitOnMain(doneByChecksSecondPassCommit))
	failed := r.awaitResultFact(failedResult)
	r.awaitCloseRead(key, "the failure after generation 2's merge", failed, cLiveFails)
	change := predecessor.Generation + 1
	r.awaitIssue(key, "the next change after generation 2's merge", func(issue api.Issue) error {
		if issue.Generation != change || issue.Phase != phase.Admitted {
			return fmt.Errorf("generation/phase = %d/%s, want %d/admitted", issue.Generation, issue.Phase, change)
		}
		return nil
	})
	opened := nextChangeDiagnosisSnapshot(r)
	if opened.issue.NextChange != change || opened.issue.NextChanges != predecessor.NextChanges+1 || opened.issue.Merge != predecessor.Merge ||
		opened.issue.NextChangeFollowsRepo != predecessor.Merge.Repo || opened.issue.NextChangeFollows != predecessor.Merge.Number ||
		opened.pull != nil || opened.plan != nil || !nextChangeDiagnosisOnlyCheck(opened, failedResult, change) {
		t.Fatalf("the fixture did not open a no-PR change %d carrying only c-live before its first step: %+v", change, opened)
	}
	owner := &ownerStepsRig{stepRecordsRig: r.stepRecordsRig}
	var document stored
	if plan != nextChangeDiagnosisNoPlanRows {
		document = owner.upload("plan.md", textPlan(planmodel.DefaultTask, "implementer tester reviewer", nextChangeDiagnosisTaskText), "")
		if status, body := owner.registerPlan(document.id, document.version); status != http.StatusOK {
			t.Fatalf("register_plan of the change's plan = %d %s, want 200", status, body)
		}
		r.person(http.MethodPatch, "/api/v1/issues/"+filler.Key, map[string]string{"status": "done"}, http.StatusOK, nil)
		r.awaitIssue(key, "the first step of the owner's plan", func(issue api.Issue) error {
			if issue.Generation != change || issue.Phase != phase.Implementing {
				return fmt.Errorf("generation/phase = %d/%s, want %d/implementing", issue.Generation, issue.Phase, change)
			}
			return nil
		})
		stopTheTask(r.stepRecordsRig)
		r.awaitIssue(key, "the owner's stop of its task", inPhase(phase.Held))
		owner.holds(key, record.HoldTaskStopped)
	}
	subjects := []string{nextChangeDiagnosisForeignHead}
	if ownRow {
		r.standIn.open(nextChangeDiagnosisOwnPull, branch, nextChangeDiagnosisOwnHead)
		r.awaitProcessed("github", r.publishPullAs(nextChangeDiagnosisOwnPull, "opened", "diagnosis-own-row-opened"))
		subjects = append(subjects, nextChangeDiagnosisOwnHead)
	}
	before := nextChangeDiagnosisSnapshot(r)
	if before.issue.NextChange != change || !nextChangeDiagnosisOnlyCheck(before, failedResult, change) {
		t.Fatalf("before the foreign pull request, want only the new c-live failure in change %d: %+v", change, before)
	}
	switch {
	case plan == nextChangeDiagnosisNoPlanRows && before.plan != nil:
		t.Fatalf("the change held before its first step holds a plan: %+v", before.plan)
	case plan != nextChangeDiagnosisNoPlanRows && (before.plan == nil || len(before.plan.Tasks) != 1 || before.plan.Tasks[0].Task != planmodel.DefaultTask):
		t.Fatalf("the change does not hold its owner's plan of task %s: %+v", planmodel.DefaultTask, before.plan)
	case plan != nextChangeDiagnosisNoPlanRows && before.plan.Tasks[0].State != record.TaskStopped:
		t.Fatalf("the owner's task is not stopped: %+v", before.plan.Tasks[0])
	case ownRow && !nextChangeDiagnosisOwnRow(before.pull, nextChangeDiagnosisOwnPull, branch, nextChangeDiagnosisOwnHead, record.PullRequestOpen):
		t.Fatalf("the record holds no own open pull request #%d on %s: %+v", nextChangeDiagnosisOwnPull, branch, before)
	}

	nextChangeDiagnosisHoldReads(r)
	r.standIn.open(nextChangeDiagnosisForeignPull, nextChangeDiagnosisForeignBranch, nextChangeDiagnosisForeignHead)
	r.standIn.setPullProse(nextChangeDiagnosisForeignPull, "Link the bootstrap apply records", "These guides follow "+key+".")
	// The daemon records no event of a pull request on no issue's branch that no issue links
	// (intake's decodePullRequest), so Dispatch's attribution, which the daemon applies, is the barrier.
	r.publishPullAs(nextChangeDiagnosisForeignPull, "opened", "diagnosis-foreign-opened")
	r.awaitApplied("the foreign PR's attribution", key, nextChangeDiagnosisAttribution(key, liveRepo, nextChangeDiagnosisForeignPull, true))
	r.awaitAnswerOf("c-unit", "the attributed foreign head", subjectNamed(nextChangeDiagnosisForeignHead))
	if t.Failed() {
		t.FailNow()
	}
	r.standIn.merge(nextChangeDiagnosisForeignPull, nextChangeDiagnosisForeignMerged)
	r.publishPullAs(nextChangeDiagnosisForeignPull, "closed", "diagnosis-foreign-merged")
	if ownRow {
		// With the issue's pull request open, Dispatch removes the merged foreign head from the subjects.
		r.awaitAnswerOf("c-unit", "the foreign merge beside the issue's open pull request", func(answer doneByChecksAnswer) error {
			if _, named := subjectAt(answer.PassStands.Subjects, nextChangeDiagnosisForeignHead); named {
				return fmt.Errorf("pass_stands still names the foreign open head: %+v", answer.PassStands.Subjects)
			}
			return subjectNamed(nextChangeDiagnosisOwnHead)(answer)
		})
	} else {
		r.awaitAnswerOf("c-unit", "the foreign merge", nextChangeDiagnosisMergedSubject(nextChangeDiagnosisForeignPull))
	}
	if t.Failed() {
		t.FailNow()
	}
	atForeignMerge := nextChangeDiagnosisSnapshot(r)
	foreignRow := fmt.Sprintf("%s#%d from ", liveRepo, nextChangeDiagnosisForeignPull)
	if slices.ContainsFunc(atForeignMerge.pulls, func(pull string) bool { return strings.HasPrefix(pull, foreignRow) }) {
		t.Fatalf("the prose-attributed foreign pull request on %s became a daemon pull request row: %v",
			nextChangeDiagnosisForeignBranch, atForeignMerge.pulls)
	}
	if atForeignMerge.issue.NextChange != change || !nextChangeDiagnosisOnlyCheck(atForeignMerge, failedResult, change) ||
		(ownRow && !nextChangeDiagnosisOwnRow(atForeignMerge.pull, nextChangeDiagnosisOwnPull, branch, nextChangeDiagnosisOwnHead, record.PullRequestOpen)) ||
		(!ownRow && atForeignMerge.pull != nil) {
		t.Fatalf("the foreign merge changed the own pull request or the c-live reason of change %d: %+v", change, atForeignMerge)
	}
	if plan == nextChangeDiagnosisRestartedTask {
		revised := owner.upload("plan.md", textPlan(planmodel.DefaultTask, "implementer tester", nextChangeDiagnosisTaskText), owner.live(document.id).Token)
		if revised.id != document.id || revised.version <= document.version {
			t.Fatalf("the revised plan = %+v, want a later version of %+v", revised, document)
		}
		if status, body := owner.registerPlan(revised.id, revised.version); status != http.StatusOK {
			t.Fatalf("register_plan of the revised plan = %d %s, want 200", status, body)
		}
		r.awaitIssue(key, "the stopped task's restart", func(issue api.Issue) error {
			if issue.Generation != change || issue.Phase != phase.Implementing {
				return fmt.Errorf("generation/phase = %d/%s, want %d/implementing", issue.Generation, issue.Phase, change)
			}
			return nil
		})
	}

	const stage = "the passes after the foreign merge"
	type pass struct{ check, commit string }
	var passes []pass
	for _, head := range subjects {
		passes = append(passes, pass{"c-unit", head}, pass{"c-preview", head})
	}
	passes = append(passes, pass{"c-live", r.standIn.commitOnMain(nextChangeDiagnosisForeignPass)})
	var passedAt time.Time
	for _, p := range passes {
		passedAt = r.awaitResultFact(r.recordCheck(p.check, "pass", p.commit))
	}
	nextChangeDiagnosisAllPass(r, stage)
	r.heldOutbox.releaseKind(key, record.OutboxKindCloseRead)
	if !ownRow {
		nextChangeDiagnosisEnds(r, stage, passedAt, opened.issue)
		return
	}
	r.awaitCloseRead(key, stage, passedAt, eachPasses("c-unit", "c-preview", "c-live"))
	kept := nextChangeDiagnosisSnapshot(r)
	nextChangeDiagnosisIdentity(t, opened.issue, kept.issue)
	if kept.issue.NextChange != change || !nextChangeDiagnosisOwnRow(kept.pull, nextChangeDiagnosisOwnPull, branch, nextChangeDiagnosisOwnHead, record.PullRequestOpen) ||
		kept.wait.Unread != nil || len(kept.wait.Checks) != 0 {
		t.Fatalf("after %s the change = %+v, want change %d open on its own open #%d alone, on a counted read with no check waiting",
			stage, kept, change, nextChangeDiagnosisOwnPull)
	}
}

// nextChangeDiagnosisEnds waits for the read, begun after passed, in which every check passes, and
// fails unless the change open at opened has ended by then: no change is open, at the generation,
// the count of changes and the merge opened holds.
func nextChangeDiagnosisEnds(r *doneByChecksRig, stage string, passed time.Time, opened record.Issue) {
	r.t.Helper()
	r.awaitCloseRead(r.key, stage, passed, eachPasses("c-unit", "c-preview", "c-live"))
	state := nextChangeDiagnosisSnapshot(r)
	if state.issue.NextChange != 0 {
		r.t.Fatalf("after %s change %d stays open in %s, want it ended: %+v", stage, state.issue.NextChange, state.issue.Phase, state)
	}
	nextChangeDiagnosisIdentity(r.t, opened, state.issue)
}

// nextChangeDiagnosisMergedSubject is Dispatch's answer of a before-merge check one of whose subjects
// is pull request number, merged.
func nextChangeDiagnosisMergedSubject(number int) func(doneByChecksAnswer) error {
	return func(answer doneByChecksAnswer) error {
		for _, subject := range answer.PassStands.Subjects {
			if subject.Basis.PullRequest != nil && *subject.Basis.PullRequest == number && subject.Basis.Merged {
				return nil
			}
		}
		return fmt.Errorf("pass_stands names no merged subject of #%d: %+v", number, answer.PassStands.Subjects)
	}
}

func nextChangeDiagnosisAttribution(key, repo string, number int, added bool) func(doneByChecksEvent) bool {
	return func(event doneByChecksEvent) bool {
		var payload struct {
			Repo   string  `json:"repo"`
			Number int     `json:"number"`
			From   *string `json:"from"`
			Source string  `json:"source"`
			To     *string `json:"to"`
		}
		if event.Type != "issue.pull_request_attribution_changed" || json.Unmarshal(event.Payload, &payload) != nil ||
			payload.Repo != repo || payload.Number != number {
			return false
		}
		if added {
			return payload.To != nil && *payload.To == key && payload.Source == "title_body"
		}
		return payload.From != nil && *payload.From == key && payload.To == nil
	}
}

func nextChangeDiagnosisAllPass(r *doneByChecksRig, stage string) {
	r.t.Helper()
	for _, check := range []string{"c-unit", "c-preview", "c-live"} {
		r.awaitAnswerOf(check, stage, func(answer doneByChecksAnswer) error {
			if answer.PassStands.Answer != dispatch.PassStandsYes {
				return fmt.Errorf("%s is not a standing pass: %s", check, answer)
			}
			return nil
		})
	}
	if r.t.Failed() {
		r.t.FailNow()
	}
}

func nextChangeDiagnosisHoldReads(r *doneByChecksRig) {
	r.t.Helper()
	r.heldOutbox.hold(r.key, record.OutboxKindCloseRead)
	testwait.WithinPolling(r.t, stepRecordsWait, testwait.Poll, "earlier close reads to finish before changing attribution or results", func() bool {
		var idle bool
		if err := r.st.Pool().QueryRow(context.Background(), `select not exists (
			select 1 from outbox where issue = $1 and kind = $2 and coalesce(lease_token, '') <> '')`,
			r.key, string(record.OutboxKindCloseRead)).Scan(&idle); err != nil {
			r.t.Fatal(err)
		}
		return idle
	})
}

// nextChangeDiagnosisState is the issue's record as one transaction reads it: the issue, its stored
// wait, the row the record reads as the merging task's own pull request
// (record.Store.MergePullRequestRow), its open reasons, its plan at its generation, and each of its
// pull request rows as `<repo>#<number> from <branch>, <state>`.
type nextChangeDiagnosisState struct {
	issue   record.Issue
	wait    record.StoredWait
	pull    *record.PullRequest
	defects []record.Defect
	plan    *record.StoredPlan
	pulls   []string
}

func nextChangeDiagnosisSnapshot(r *doneByChecksRig) nextChangeDiagnosisState {
	t := r.t
	t.Helper()
	var state nextChangeDiagnosisState
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, r.key)
		if err != nil || issue == nil {
			return fmt.Errorf("read the issue: %v", err)
		}
		state.issue = *issue
		if err := json.Unmarshal(issue.CloseWait, &state.wait); err != nil {
			return err
		}
		if state.pull, err = r.records.MergePullRequestRow(ctx, tx, r.key); err != nil {
			return err
		}
		if state.plan, err = r.records.Plan(ctx, tx, r.key, issue.Generation); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "select repo, number, branch, state from pull_requests where issue = $1 order by number", r.key)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var repo, branch, prState string
			var number int
			if err := rows.Scan(&repo, &number, &branch, &prState); err != nil {
				return err
			}
			state.pulls = append(state.pulls, fmt.Sprintf("%s#%d from %s, %s", repo, number, branch, prState))
		}
		if err := rows.Err(); err != nil {
			return err
		}
		state.defects, err = r.records.OpenDefects(ctx, tx, r.key)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return state
}

func nextChangeDiagnosisOwnRow(pull *record.PullRequest, number int, branch, head string, state record.PullRequestState) bool {
	return pull != nil && pull.Repo == liveRepo && pull.Number == number && pull.Branch == branch && pull.HeadSHA == head && pull.State == state
}

func nextChangeDiagnosisOnlyCheck(state nextChangeDiagnosisState, result string, generation uint64) bool {
	if len(state.defects) != 1 {
		return false
	}
	defect := state.defects[0]
	return defect.Kind == record.DefectKindCheck && defect.Check == "c-live" && defect.Result == result && defect.CarriedBy == generation
}

func nextChangeDiagnosisIdentity(t *testing.T, before, after record.Issue) {
	t.Helper()
	if after.Generation != before.Generation || after.NextChanges != before.NextChanges || after.Merge != before.Merge {
		t.Fatalf("the change's generation, count of changes or merge moved: before generation=%d count=%d merge=%+v; after generation=%d count=%d merge=%+v",
			before.Generation, before.NextChanges, before.Merge, after.Generation, after.NextChanges, after.Merge)
	}
}
