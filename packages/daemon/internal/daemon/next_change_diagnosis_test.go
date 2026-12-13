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
	// nextChangeDiagnosisTask is the one task of the owner's plan of the new change.
	nextChangeDiagnosisTask = "t-doc-splits"
	// nextChangeDiagnosisAsksRead is resultChanged's decision that asks for a read of the checks.
	nextChangeDiagnosisAsksRead = "workflow: a change of Dispatch's results asks for a read of the issue's checks"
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

// Each case is one real daemon. An issue's merged work and a real failing after-merge result
// open a next change that opened no pull request of its own and carries that check. Each case logs
// what keeps the change open after the passes that resolve its reason, or that it ended, and
// asserts no outcome. A missing result or read barrier is a failure, not evidence that the change
// stayed open.
func TestANextChangesResolvingPassDiagnosesAttributedAndUnattributedReads(t *testing.T) {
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
		{name: "no plan rows: a pull request on the issue's branch stands beside the foreign one", plan: nextChangeDiagnosisNoPlanRows, ownRow: true},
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
	r.walkToReviewing(stepRecordsHead)
	for _, check := range []string{"c-unit", "c-preview"} {
		r.awaitResultFact(r.recordCheck(check, "pass", stepRecordsHead))
	}
	r.walkReviewingToMerging(doneByChecksPull, stepRecordsHead)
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

	failed := r.awaitResultFact(r.recordCheck("c-live", "fail", r.standIn.commitOnMain(doneByChecksLaterCommit)))
	r.awaitCloseRead(key, "the real failing result", failed, cLiveFails)
	r.awaitIssue(key, "the check-created next change", func(issue api.Issue) error {
		if issue.Generation != predecessor.Generation+1 || issue.Phase != phase.Planning {
			return fmt.Errorf("generation/phase = %d/%s, want %d/planning", issue.Generation, issue.Phase, predecessor.Generation+1)
		}
		return nil
	})
	r.walkPlanning()
	baseline := nextChangeDiagnosisSnapshot(r, "before resolving the only reason", 0)
	if baseline.issue.Phase != phase.Implementing || baseline.issue.NextChange != baseline.issue.Generation ||
		baseline.issue.NextChanges != predecessor.NextChanges+1 || baseline.issue.Merge != predecessor.Merge ||
		baseline.issue.NextChangeFollows != predecessor.Merge.Number || baseline.issue.NextChangeFollowsRepo != predecessor.Merge.Repo ||
		baseline.pull != nil || len(baseline.defects) != 1 || baseline.defects[0].Kind != record.DefectKindCheck ||
		baseline.defects[0].Check != "c-live" || baseline.defects[0].CarriedBy != baseline.issue.Generation {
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

// nextChangeDiagnosisOpenAttribution resolves the change's only reason first while an open pull
// request of another branch is attributed to the issue, and again once no attributed pull request
// stays open.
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
	mark := len(r.logs.String())
	passingCommit := r.standIn.commitOnMain(doneByChecksPassCommit)
	passed := nextChangeDiagnosisResult(r, r.recordCheck("c-live", "pass", passingCommit))
	nextChangeDiagnosisAllPass(r, "the resolving pass with the unrelated PR attributed")
	r.heldOutbox.releaseKind(key, record.OutboxKindCloseRead)
	nextChangeDiagnosisRead(r, "the resolving pass with the unrelated PR attributed", passed)
	attributed := nextChangeDiagnosisSnapshot(r, "after the attributed resolving pass", mark)
	nextChangeDiagnosisIdentity(t, baseline.issue, attributed.issue)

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
	beforeLast := r.issueRow(key)
	mark = len(r.logs.String())
	lastResult := r.recordCheck("c-live", "pass", passingCommit)
	last := nextChangeDiagnosisResult(r, lastResult)
	r.heldOutbox.releaseKind(key, record.OutboxKindCloseRead)
	if beforeLast.Phase == phase.Done {
		// Closing at the first pass is a diagnostic outcome, not a fixture failure.
		t.Logf("%s ended before the final stage; the new all-pass/no-attributed-open-PR result %s was still consumed", key, lastResult)
	} else {
		nextChangeDiagnosisRead(r, "the new result with no attributed open PR and all checks passing", last)
	}
	unattributed := nextChangeDiagnosisSnapshot(r, "after the unattributed all-pass result", mark)
	nextChangeDiagnosisIdentity(t, baseline.issue, unattributed.issue)
	if attributed.issue.NextChange == 0 && unattributed.issue.NextChange != 0 {
		t.Fatal("the final all-pass result reopened a change that had already ended")
	}
}

// nextChangeDiagnosisForeignMerge walks generation 2, a next change, to the merge of its own pull
// request from the issue's branch, then opens generation 3, a next change that opened no pull
// request, while another root holds the rig's one admission slot. The change takes its plan as plan
// says, and where ownRow says, a pull request opens on the issue's branch. Then a pull request of
// another branch of the issue's repository opens, unlinked, Dispatch attributes it to the issue by
// its prose, and it merges. Only after that merge do the passes that resolve every carried reason
// arrive.
func nextChangeDiagnosisForeignMerge(t *testing.T, plan nextChangeDiagnosisPlan, ownRow bool) {
	r, first := nextChangeDiagnosisChange(t, doneByChecksOptions{beforeBoot: func(r *doneByChecksRig, _ []madeIssue) {
		r.cfg.AdmissionCap = 1
	}})
	key := r.key
	r.standIn.open(doneByChecksSecondPull, claim.IssueBranch(key), doneByChecksSecondHead)
	r.awaitProcessed("github", r.publishPullAs(doneByChecksSecondPull, "opened", "diagnosis-own-opened"))
	for _, check := range []string{"c-unit", "c-preview"} {
		r.awaitResultFact(r.recordCheck(check, "pass", doneByChecksSecondHead))
	}
	r.walkImplementing(doneByChecksSecondHead)
	r.walkTesting()
	r.walkReviewingToMerging(doneByChecksSecondPull, doneByChecksSecondHead)
	merged, status, body := r.mergeAndComplete(doneByChecksSecondPull, doneByChecksSecondMerge)
	if status != http.StatusOK {
		t.Fatalf("generation %d's merger completion = %d %s, want 200", first.issue.Generation, status, body)
	}
	r.awaitCloseRead(key, "generation 2's own merge", merged, namesMerge("c-live", doneByChecksSecondMerge))
	r.awaitIssue(key, "generation 2's own merge", inVerifying)
	predecessor := r.issueRow(key)
	if predecessor.Generation != first.issue.Generation || predecessor.NextChange != 0 || predecessor.Merge.Number != doneByChecksSecondPull {
		t.Fatalf("the predecessor = %+v, want generation %d at the merge of #%d with no change open", predecessor, first.issue.Generation, doneByChecksSecondPull)
	}

	// A root waiting for its design approval holds the rig's one admission slot, so the next change
	// waits before its first step, with no plan rows, until that root closes.
	var filler createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": "An issue awaiting its design approval",
		"spec": "Keep the admission slot until its design is approved.\n"}, http.StatusCreated, &filler)
	r.person(http.MethodPatch, "/api/v1/issues/"+filler.Key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, filler.Key+" to hold the only admission slot", func() bool {
		return slices.Contains(r.d.state().Admission.Active, filler.Key)
	})
	failed := r.awaitResultFact(r.recordCheck("c-live", "fail", r.standIn.commitOnMain(doneByChecksSecondPassCommit)))
	r.awaitCloseRead(key, "the failure after generation 2's merge", failed, cLiveFails)
	change := predecessor.Generation + 1
	r.awaitIssue(key, "the next change after generation 2's merge", func(issue api.Issue) error {
		if issue.Generation != change || issue.Phase != phase.Admitted {
			return fmt.Errorf("generation/phase = %d/%s, want %d/admitted", issue.Generation, issue.Phase, change)
		}
		return nil
	})
	opened := nextChangeDiagnosisSnapshot(r, "the next change before its first step", 0)
	if opened.issue.NextChange != change || opened.issue.NextChanges != predecessor.NextChanges+1 || opened.issue.Merge != predecessor.Merge ||
		opened.pull != nil || opened.plan != nil || len(opened.defects) != 1 || opened.defects[0].Check != "c-live" || opened.defects[0].CarriedBy != change {
		t.Fatalf("the fixture did not open a no-PR change %d carrying only c-live before its first step: %+v", change, opened)
	}
	owner := &ownerStepsRig{stepRecordsRig: r.stepRecordsRig}
	var document stored
	if plan != nextChangeDiagnosisNoPlanRows {
		document = owner.upload("plan.md", nextChangeDiagnosisPlanText("implementer", "tester", "reviewer"), "")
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
		if plan == nextChangeDiagnosisStoppedTask || plan == nextChangeDiagnosisRestartedTask {
			nextChangeDiagnosisStop(r, nextChangeDiagnosisTask)
		}
	}
	subjects := []string{nextChangeDiagnosisForeignHead}
	if ownRow {
		r.standIn.open(nextChangeDiagnosisOwnPull, claim.IssueBranch(key), nextChangeDiagnosisOwnHead)
		r.awaitProcessed("github", r.publishPullAs(nextChangeDiagnosisOwnPull, "opened", "diagnosis-own-row-opened"))
		subjects = append(subjects, nextChangeDiagnosisOwnHead)
	}
	before := nextChangeDiagnosisSnapshot(r, "before the pull request of another branch opens", 0)
	switch {
	case plan == nextChangeDiagnosisNoPlanRows && before.plan != nil:
		t.Fatalf("the change held before its first step holds a plan: %+v", before.plan)
	case plan != nextChangeDiagnosisNoPlanRows && (before.plan == nil || len(before.plan.Tasks) != 1 || before.plan.Tasks[0].Task != nextChangeDiagnosisTask):
		t.Fatalf("the change does not hold its owner's plan of task %s: %+v", nextChangeDiagnosisTask, before.plan)
	case plan != nextChangeDiagnosisNoPlanRows && before.plan.Tasks[0].State != record.TaskStopped:
		t.Fatalf("the owner's task is not stopped: %+v", before.plan.Tasks[0])
	case ownRow && !slices.ContainsFunc(before.pulls, func(pull string) bool {
		return strings.Contains(pull, fmt.Sprintf("#%d from %s,", nextChangeDiagnosisOwnPull, claim.IssueBranch(key)))
	}):
		t.Fatalf("the record holds no row of #%d on %s: %v", nextChangeDiagnosisOwnPull, claim.IssueBranch(key), before.pulls)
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
	if plan == nextChangeDiagnosisRestartedTask {
		revised := owner.upload("plan.md", nextChangeDiagnosisPlanText("implementer", "tester"), owner.live(document.id).Token)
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
	mark := len(r.logs.String())
	var decisions []map[string]any
	var passedAt time.Time
	var passes []struct{ check, commit string }
	for _, head := range subjects {
		passes = append(passes, struct{ check, commit string }{"c-unit", head}, struct{ check, commit string }{"c-preview", head})
	}
	passes = append(passes, struct{ check, commit string }{"c-live", r.standIn.commitOnMain(nextChangeDiagnosisForeignPass)})
	for _, pass := range passes {
		result := r.recordCheck(pass.check, "pass", pass.commit)
		passedAt = nextChangeDiagnosisResult(r, result)
		decisions = append(decisions, nextChangeDiagnosisDecision(r, result))
	}
	nextChangeDiagnosisAllPass(r, stage)
	r.heldOutbox.releaseKind(key, record.OutboxKindCloseRead)
	asked := slices.ContainsFunc(decisions, func(decision map[string]any) bool { return decision["msg"] == nextChangeDiagnosisAsksRead })
	if asked {
		nextChangeDiagnosisRead(r, stage, passedAt)
	}
	state := nextChangeDiagnosisSnapshot(r, stage, mark)
	pick := nextChangeDiagnosisPull(state.pull)
	if state.pull != nil && state.pull.Number == nextChangeDiagnosisForeignPull {
		pick = "the foreign pull request " + pick
	}
	t.Logf("diagnosis %s: the merge pull request row (ownPullRequest's pick) is %s; observed: %s", stage,
		pick, nextChangeDiagnosisBranch(r, state, decisions, asked, mark))
}

// nextChangeDiagnosisBranch names, from the daemon's record and from the issue's lines logged from
// logFrom on, what keeps the change open, or that it ended: (1) the resolving results asked no read,
// (2) a read was made that the judge does not count, (3) the own-pull-request predicate, or (4)
// another carried reason. It reads the cause judgeOpenChange logged, and names no cause where the
// judge logged none.
func nextChangeDiagnosisBranch(r *doneByChecksRig, state nextChangeDiagnosisState, decisions []map[string]any, asked bool, logFrom int) string {
	if state.issue.NextChange == 0 {
		return fmt.Sprintf("the change ended: generation %d stands in %s", state.issue.Generation, state.issue.Phase)
	}
	if !asked {
		causes := make([]any, 0, len(decisions))
		for _, decision := range decisions {
			causes = append(causes, decision["cause"])
		}
		return fmt.Sprintf("(1) no read: each resolving result's decision asked no read of the checks, causes %v", causes)
	}
	var judged map[string]any
	for _, entry := range loggedMessages(r.t, r.logs.String()[logFrom:], "workflow: an open next change stays open") {
		if entry["issue"] == r.key {
			judged = entry
		}
	}
	if judged == nil {
		return "unclassified: the change is open and judgeOpenChange logged no cause after the read"
	}
	detail := fmt.Sprintf("judgeOpenChange cause %v, no_own_pull_request %v, resolved %v, unread %v, read_generation %v",
		judged["cause"], judged["no_own_pull_request"], judged["resolved"], judged["unread"], judged["read_generation"])
	switch judged["cause"] {
	case "opened_pr":
		return "(3) the own-pull-request predicate: " + detail
	case "unread", "read_generation_differs":
		return "(2) a read the judge does not count: " + detail
	case "unresolved_reason":
		return fmt.Sprintf("(4) another carried reason: %s, open reasons %+v", detail, state.defects)
	}
	return "unclassified: " + detail
}

// nextChangeDiagnosisPlanText is a plan.md of the one task nextChangeDiagnosisTask with steps.
func nextChangeDiagnosisPlanText(steps ...string) string {
	return ":::plan_task{#" + nextChangeDiagnosisTask + " steps=\"" + strings.Join(steps, " ") + "\"}\nSplit the guides into documents of their own.\n:::\n"
}

// nextChangeDiagnosisStop is the issue's architect stopping task (stop_task), and the daemon's state
// showing the issue held for its stopped task.
func nextChangeDiagnosisStop(r *doneByChecksRig, task string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/stop", api.TaskStopRequest{
		GrantID: r.worker(claim.RoleArchitect).grant(), Issue: r.key, Task: task}, false)
	if status != http.StatusOK {
		r.t.Fatalf("stop_task of %s's task %s = %d %s, want 200", r.key, task, status, body)
	}
	r.awaitIssue(r.key, "the owner's stop of task "+task, func(issue api.Issue) error {
		if issue.Phase != phase.Held || issue.HoldReason != string(record.HoldTaskStopped) {
			return fmt.Errorf("it stands in %s held for %q, want held for its stopped task", issue.Phase, issue.HoldReason)
		}
		return nil
	})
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

// nextChangeDiagnosisPull is pull, the row the record reads as the merging task's own pull request
// (record.Store.MergePullRequestRow), as a log shows it, or none.
func nextChangeDiagnosisPull(pull *record.PullRequest) string {
	if pull == nil {
		return "none"
	}
	return fmt.Sprintf("%s#%d from %s, %s", pull.Repo, pull.Number, pull.Branch, pull.State)
}

func nextChangeDiagnosisAttribution(key, repo string, number int, added bool) func(doneByChecksEvent) bool {
	return func(event doneByChecksEvent) bool {
		var payload struct {
			Repo   string  `json:"repo"`
			Number int     `json:"number"`
			From   *string `json:"from"`
			To     *string `json:"to"`
		}
		if event.Type != "issue.pull_request_attribution_changed" || json.Unmarshal(event.Payload, &payload) != nil ||
			payload.Repo != repo || payload.Number != number {
			return false
		}
		if added {
			return payload.To != nil && *payload.To == key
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

func nextChangeDiagnosisResult(r *doneByChecksRig, result string) time.Time {
	r.t.Helper()
	at := r.awaitResultFact(result)
	testwait.WithinPolling(r.t, stepRecordsWait, testwait.Poll, "the resultChanged decision for "+result, func() bool {
		return nextChangeDiagnosisDecision(r, result) != nil
	})
	return at
}

// nextChangeDiagnosisDecision is resultChanged's logged decision for result on the issue, nil for
// none yet.
func nextChangeDiagnosisDecision(r *doneByChecksRig, result string) map[string]any {
	for _, entry := range loggedMessages(r.t, r.logs.String(), "workflow: a change of Dispatch's results asks for") {
		if entry["issue"] == r.key && entry["result"] == result {
			return entry
		}
	}
	return nil
}

func nextChangeDiagnosisRead(r *doneByChecksRig, stage string, after time.Time) {
	r.t.Helper()
	read := r.awaitCloseRead(r.key, stage, after, eachPasses("c-unit", "c-preview", "c-live"))
	testwait.WithinPolling(r.t, stepRecordsWait, testwait.Poll, "the real close-read executor's committed reply at "+stage, func() bool {
		for _, entry := range logLines[struct {
			Issue   string    `json:"issue"`
			Outcome string    `json:"outcome"`
			ReadAt  time.Time `json:"read_at"`
		}](r.stepRecordsRig, "outbox close read ended") {
			if entry.Issue == r.key && entry.Outcome == "fact_committed" && entry.ReadAt.Truncate(time.Microsecond).Equal(read.readAt) {
				return true
			}
		}
		return false
	})
}

type nextChangeDiagnosisState struct {
	issue   record.Issue
	wait    record.StoredWait
	pull    *record.PullRequest
	defects []record.Defect
	plan    *record.StoredPlan
	pulls   []string
	// rowGeneration is issues.generation and planTasks the plan_tasks rows at that generation, both
	// read in the snapshot's transaction.
	rowGeneration, planTasks int64
}

func nextChangeDiagnosisSnapshot(r *doneByChecksRig, stage string, logFrom int) nextChangeDiagnosisState {
	t := r.t
	t.Helper()
	var state nextChangeDiagnosisState
	var read *record.CheckRead
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, r.key)
		if err != nil || issue == nil {
			return fmt.Errorf("read the diagnostic issue: %v", err)
		}
		state.issue = *issue
		if err := json.Unmarshal(issue.CloseWait, &state.wait); err != nil {
			return err
		}
		if read, err = r.records.NewestCheckRead(ctx, tx, r.key); err != nil {
			return err
		}
		if state.pull, err = r.records.MergePullRequestRow(ctx, tx, r.key); err != nil {
			return err
		}
		if state.plan, err = r.records.Plan(ctx, tx, r.key, issue.Generation); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select i.generation, (select count(*) from plan_tasks p where p.issue = i.key and p.generation = i.generation)
			from issues i where i.key = $1`, r.key).Scan(&state.rowGeneration, &state.planTasks); err != nil {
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
	t.Logf("diagnosis %s: issues.generation=%d plan_tasks_at_generation=%d", stage, state.rowGeneration, state.planTasks)
	t.Logf("diagnosis %s: generation=%d next_change=%d next_changes=%d phase=%s status=%s merge=%+v follows=%s#%d gate_PR=%+v pull_request_rows=%v plan=%+v open_reasons=%+v stored_wait=%s newest_read=%s",
		stage, state.issue.Generation, state.issue.NextChange, state.issue.NextChanges, state.issue.Phase, state.issue.Status,
		state.issue.Merge, state.issue.NextChangeFollowsRepo, state.issue.NextChangeFollows, state.pull, state.pulls, state.plan,
		state.defects, state.issue.CloseWait, mustJSON(t, read))
	for _, prefix := range []string{"workflow: a change of Dispatch's results asks for", "workflow: a read of an issue's checks is asked for",
		"outbox close read", "workflow: an open next change stays open", "workflow: a next change that opened no pull request ended",
		"workflow: a next change merged its pull request", "workflow: an issue at done works no change"} {
		for _, entry := range loggedMessages(t, r.logs.String()[logFrom:], prefix) {
			if entry["issue"] == r.key {
				t.Logf("diagnosis %s structured boundary: %s", stage, mustJSON(t, entry))
			}
		}
	}
	id, versions, err := r.documentListing(r.key, record.CloseWaitDocumentSlug)
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != 0 {
		markdown, err := r.versionMarkdown(id, versions[len(versions)-1])
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("diagnosis %s: close-wait.md version=%d (publication snapshot, not a publication barrier)\n%s", stage, versions[len(versions)-1], markdown)
	}
	return state
}

func nextChangeDiagnosisIdentity(t *testing.T, before, after record.Issue) {
	t.Helper()
	if after.Generation != before.Generation || after.NextChanges != before.NextChanges || after.Merge != before.Merge {
		t.Fatalf("diagnostic input identity changed: before generation=%d count=%d merge=%+v; after generation=%d count=%d merge=%+v",
			before.Generation, before.NextChanges, before.Merge, after.Generation, after.NextChanges, after.Merge)
	}
}
