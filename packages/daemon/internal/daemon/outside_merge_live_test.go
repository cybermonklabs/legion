//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// outsideMergeTakeSource is the processed_events source under which the daemon keeps each merge a
// task took (corerun/workflowcore's takenMergeKind, S5 of INFRA-3570), one mark per task and
// generation, named `<KEY>:<generation>:<task>:<repository>#<number>` (takenMergeKey).
const outsideMergeTakeSource = "workflow-taken-merge"

// TestOutsideMergeLive is INFRA-3570's verification check v-outside-merge (scripts/e2e/tasks.sh
// with TASKS_CASE=outside-merge): the whole daemon on the fake runtime, a fake GitHub over a real
// git repository that is the remote of each task's branch, and a real Dispatch. The issue's plan
// holds task k, with the step implementer, and task f, with the step tester alone, which needs k,
// attests it and alone merges. The issue's Verification document holds no check that k's work
// fails. Once k's implementer passed, a person merges k's pull request to main through the fake
// GitHub, outside Legion's merge; then f's tester runs, and its fake agent fails its step naming
// only k. Each failure names the sentence of the check's expected result it breaks:
//
//   - outside-merge-k-never-returns: k does not return, and no step of k starts again;
//   - outside-merge-f-fail-stands: the record of f's step keeps its fail;
//   - outside-merge-f-one-defect: Legion records one defect of the issue that names k and holds
//     the report of f's tester;
//   - outside-merge-owner-one-receipt: the owner of the issue gets one message for it, counted
//     apart from the early pr-merged notice of k's merge (outside-merge-owner-early-notice);
//   - outside-merge-f-merges-after-fail: f carries on to its merge, which alone is taken
//     (outside-merge-f-take); k is on main by its own merged pull request, which no take names;
//   - outside-merge-next-carries-defect: once the issue is verifying, the next change of the issue
//     starts, and it holds that defect.
//
// A tester-only task's branch starts at the head of its first need, so f's pull request would
// hold nothing main lacks once k merged. A person's fixture commit on f's branch, pushed while main
// still lacks k, gives f work of its own to merge; f's tester reads and fails that head.
func TestOutsideMergeLive(t *testing.T) {
	fixtureenv.Live(t)
	natsURL := os.Getenv(liveNATSURLEnv)
	if natsURL == "" {
		t.Fatalf("%s is unset; run scripts/e2e/tasks.sh with TASKS_CASE=outside-merge", liveNATSURLEnv)
	}
	root := liveCLICheckout(t)
	listener := startIdleRigListener(t, natsURL, "outside-merge-proof")
	proof := newLiveProofWith(t, natsURL, false, true) // The listener owns the notification stream.
	proof.cfg.EnvoyURL = listener.url
	dispatchServer := startHandoffDispatch(t, root)
	r := newLiveTasksRun(t, proof, dispatchServer.scratchDispatch, 1, (*tasksRig).boot)
	reader := &stepRecordsLive{stepRecordsRig: r.stepRecordsRig, root: root, cliHome: t.TempDir()}
	reader.mintReader("outside-merge-reader")
	owner := r.worker(claim.RoleArchitect)
	delivery := &retroLive{liveProof: r.liveProof, listener: listener, natsURL: natsURL}
	var inbox *retroEnvoy
	delivery.run("outside-merge-owner-subscribed", func() {
		inbox = delivery.joinEnvoy(&retroAgent{token: owner.token, session: owner.session, issue: r.key, role: claim.RoleArchitect})
	})
	if inbox == nil {
		t.Fatal("outside-merge-owner-subscribed: the issue owner's session has no real listener receipt stream")
	}
	const defectWords = "Legion recorded defect "

	verification := r.document("verification.md", "# Verification\n\nNo check records a failure of K.\n")
	readOutsideMergeChecks(t, reader, verification)
	// f is the only sink (no task needs it), so it is the plan's only merge.
	r.givePlanText(r.planText(tasksPlan{order: []string{"k", "f"},
		needs: map[string][]string{"f": {"k"}}, steps: map[string]string{"k": "implementer", "f": "tester"}}))
	r.openGate(phase.Implementing)
	base := readOutsideMergeState(t, r, 0)
	gen := base.issue.Generation
	kPlan, hasK := base.plan.TaskOf("k")
	fPlan, hasF := base.plan.TaskOf("f")
	if gen == 0 || !hasK || !hasF || len(base.plan.Tasks) != 2 || !base.plan.TaskAttestations ||
		len(kPlan.Needs) != 0 || !slices.Equal(fPlan.Needs, []string{"k"}) ||
		!slices.Equal(r.stepWords("k"), []string{"implementer"}) || !slices.Equal(r.stepWords("f"), []string{"tester"}) ||
		!slices.Equal(base.plan.AttestedInputs("f", 1), []string{"k"}) ||
		base.issue.NextChange != 0 || len(base.defects) != 0 {
		t.Fatalf("outside-merge-plan: incorrect stored plan or nonempty initial defect/next change: %+v, %+v, defects %+v", base.plan, base.issue, base.defects)
	}

	implementer, k := r.firstStepOf("k")
	if k.phase != string(phase.Implementing) || implementer.role != claim.RoleImplementer {
		t.Fatalf("outside-merge-k-pass: k did not get its implementer: %+v", k)
	}
	r.implement(implementer, k)
	kHead := r.lasts["k"]
	if kHead == "" {
		t.Fatal("outside-merge-k-pass: the implementer pushed no commit")
	}
	r.waitTasks("k's own step to pass before any outside merge", func(tasks map[string]liveTask) bool {
		return record.TaskState(tasks["k"].state).StepsPassed()
	})
	passed, _ := readOutsideMergeState(t, r, gen).plan.TaskOf("k")
	kStep := readOutsideMergeStep(t, r, gen, "k", "implementer", 1)
	kStarts := outsideMergeTaskStarts(t, r, gen, "k")
	if passed.PassedHead != kHead || kStep.Result != "passed" || kStarts != 1 {
		t.Fatalf("outside-merge-k-pass: passed head %s, step result %q, starts of k %d; want %s, passed, 1", passed.PassedHead, kStep.Result, kStarts, kHead)
	}

	// Legion's join makes f's branch at k's head and opens f's pull request while main still lacks
	// k: GitHub refuses an open with no commit ahead of main. No tester pane has been played yet;
	// firstStepOf below lets it take its turn after the outside merge.
	fBranch := fPlan.BranchOf(r.key)
	var fPull int
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the real join to open f's pull request before k's outside merge", func() bool {
		fPull = r.openPullOf(fBranch)
		return fPull > 0
	})
	mainBeforeK := r.repo.Head(t, "main")
	if r.openPullOf(k.branch) == 0 || r.openPullOf(k.branch) == fPull || r.ancestor(kHead, mainBeforeK) ||
		outsideMergeStarts(t, r, gen, "k", record.PlaceMerge, 0) != 0 ||
		outsideMergeStarts(t, r, gen, "f", record.PlaceMerge, 0) != 0 {
		t.Fatal("outside-merge-k-external: want two pull requests, k not yet on main, and no Legion merge start")
	}
	fBefore := r.repo.Head(t, fBranch)
	fHead := r.repo.Commit(t, fBranch, map[string]string{"outside-merge-fixture.txt": "f's own merge input\n"}, "Give f work of its own to merge")
	publishOutsideMergePull(t, r, fPull, "synchronize", map[string]string{
		"head_sha": fHead, "head_ref": fBranch, "head_repo": liveRepo, "base_ref": "main",
		"before": fBefore, "sender": stepRecordsPerson, "updated_at": time.Now().UTC().Format(time.RFC3339Nano),
	})
	if fSync := readOutsideMergeState(t, r, gen).fPull; !r.ancestor(kHead, fBefore) || !r.ancestor(fBefore, fHead) || fSync == nil || fSync.Number != fPull ||
		fSync.HeadSHA != fHead || fSync.State != record.PullRequestOpen || fSync.Base != "main" {
		t.Fatalf("outside-merge-f-head: f's branch stood at %s (want it to hold k's head %s), and its synchronize to %s recorded %+v; want pull #%d open against main",
			fBefore, kHead, fHead, fSync, fPull)
	}

	kPull, kMerge := driveOutsideMergeGitHub(t, r, k, kHead, stepRecordsPerson)
	mergedK := readOutsideMergeState(t, r, gen)
	if mergedK.kPull == nil || mergedK.kPull.Number != kPull || mergedK.kPull.State != record.PullRequestMerged || mergedK.kPull.Base != "main" ||
		mergedK.kPull.HeadSHA != kHead || mergedK.kPull.MergeSHA != kMerge || mergedK.issue.Generation != gen ||
		mergedK.issue.Phase == phase.Verifying || mergedK.issue.Phase == phase.Done || mergedK.issue.NextChange != 0 {
		t.Fatalf("outside-merge-k-external: k's merge did not leave the issue awaiting f: k pull %+v, issue %+v", mergedK.kPull, mergedK.issue)
	}
	if len(mergedK.defects) != 0 || kMerge == mainBeforeK || r.repo.Head(t, "main") != kMerge || !r.ancestor(kHead, kMerge) || r.ancestor(fHead, kMerge) ||
		outsideMergeStarts(t, r, gen, "k", record.PlaceMerge, 0) != 0 || outsideMergeStarts(t, r, gen, "f", record.PlaceMerge, 0) != 0 {
		t.Fatalf("outside-merge-k-external: want k's work on main, f's not, and no defect or planned merge start; defects %+v", mergedK.defects)
	}
	if takes := outsideMergeTakes(t, r, gen); len(takes) != 0 {
		t.Errorf("outside-merge-f-take: k's merge, outside Legion's merge and outside k's own steps, was taken: %v", takes)
	}
	t.Logf("outside-merge-k-external: k's pull #%d at %s merged to main at %s by %s, before f's tester took its turn", kPull, kHead, kMerge, stepRecordsPerson)

	// k's merge tells the owner once, as the early pr-merged notice. That notice is no message for
	// the defect, and it comes before any defect exists.
	early := fmt.Sprintf("pull request %s#%d of %s merged while its task %q was in ", liveRepo, kPull, r.key, "k")
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool { return inbox.got(early) > 0 }) || inbox.got(early) != 1 {
		t.Errorf("outside-merge-owner-early-notice: session %s got %d early pr-merged notices of k's pull #%d, want one", owner.session, inbox.got(early), kPull)
	}
	if got := inbox.got(defectWords); got != 0 {
		t.Errorf("outside-merge-owner-one-receipt: session %s got %d defect messages before f's tester failed, want none", owner.session, got)
	}

	tester, f := r.firstStepOf("f")
	if f.phase != string(phase.Testing) || tester.role != claim.RoleTester || f.branch != fBranch || r.openPullOf(f.branch) != fPull {
		t.Fatalf("outside-merge-f-testing: f's tester did not get f's joined branch and its own pull request: %+v", f)
	}
	r.inPod(f.dir, "fetch", "--quiet", "origin")
	r.inPod(f.dir, "merge", "--quiet", "--ff-only", "origin/"+f.branch)
	if got := r.inPod(f.dir, "rev-parse", "HEAD"); got != fHead {
		t.Fatalf("outside-merge-f-testing: tester's head %s, want f's head %s, which holds k %s and is not on main %s", got, fHead, kHead, kMerge)
	}
	const summary = "Outside-merge fixture: k drops the last item during reconciliation."
	report := fmt.Sprintf(`{"schemaVersion":1,"phase":"test","issue":%q,"summary":%q}`, r.key, summary)
	if status, body := r.complete(tester, api.HandoffCompleteRequest{Summary: summary, Report: report,
		Commit: fHead, Verdict: "fail", FailedTasks: []string{"k"}}); status != http.StatusOK {
		t.Fatalf("outside-merge-f-report: the tester's failure naming k alone at %s was refused: %d %s", fHead, status, body)
	}
	tester.endTurn()

	// Read the completed attempt even where a control records no defect. Never return early here:
	// a missing defect must not hide a missing next change. No tester or k turn is ever played again.
	failed := readOutsideMergeStep(t, r, gen, "f", "tester", 1)
	if failed.Result != "failed" || failed.ReturnedTo != nil || failed.Session != tester.session ||
		failed.EndCommit == nil || *failed.EndCommit != fHead {
		t.Errorf("outside-merge-f-fail-stands: the tester's attempt = %+v, want failed, returned nowhere, at %s", failed, fHead)
	}
	if output, code := reader.steps(); code != 0 {
		t.Errorf("outside-merge-f-fail-stands: dispatch steps exited %d: %s", code, output)
	} else {
		printed, err := parseSteps(r.key, output)
		lines := slices.DeleteFunc(printed.lines, func(line stepLine) bool {
			return line.task != "f" || line.kind != "step" || line.role != "tester" || line.step != 1
		})
		if err != nil || len(lines) != 1 || lines[0].attempt != 1 || lines[0].result != "failed" {
			t.Errorf("outside-merge-f-fail-stands: dispatch steps printed %v for f's tester, want exactly its failed first attempt (parse error: %v)", lines, err)
		}
		t.Logf("dispatch steps --issue %s:\n%s", r.key, output)
	}
	handoff := dispatchServer.latest(r.key, "test")
	if handoff.ID == "" || handoff.IssueKey != r.key || handoff.Phase != "test" || !strings.Contains(handoff.Body, summary) ||
		!writtenForStep(handoff.Author.Kind, handoff.Author.ID, handoff.StepSession, r.key, tester.session) {
		t.Errorf("outside-merge-f-one-defect: real Dispatch holds %+v, want f's report under tester session %s", handoff, tester.session)
	}
	stood := readOutsideMergeState(t, r, gen)
	var defectID int64
	row, found := outsideMergeTesterRow(stood.phases)
	if len(stood.defects) != 1 {
		t.Errorf("outside-merge-f-one-defect: got %d defects, want one: %+v", len(stood.defects), stood.defects)
	} else {
		d := stood.defects[0]
		defectID = d.ID
		if d.ID == 0 || d.Issue != r.key || d.Generation != gen || d.Kind != record.DefectKindDefect ||
			d.Role != claim.RoleTester || d.Head != fHead || d.CarriedBy != 0 || !d.Open() ||
			!found || row.HandoffRecord == "" || row.HandoffRecord != handoff.ID || row.HandoffSession != tester.session ||
			row.HandoffCommit != fHead || !strings.Contains(d.Text, "failed task k,") ||
			!strings.Contains(d.Text, summary) || !strings.Contains(d.Text, "record "+handoff.ID) {
			t.Errorf("outside-merge-f-one-defect: defect %+v, tester report %+v; want one open defect naming k that holds f's report", d, row)
		}
	}
	// The fail stands as a fail: f's evidence of k is a fail at f's head, and no pass of k is made up.
	if evidence := slices.DeleteFunc(slices.Clone(stood.attestations), func(a record.Attestation) bool { return a.Task != "k" }); len(evidence) != 1 ||
		evidence[0].Attester != "f" || evidence[0].Verdict != "fail" || evidence[0].SourceHead != kHead || evidence[0].ReadHead != fHead {
		t.Errorf("outside-merge-f-fail-stands: the evidence of k on %s's generation %d is %+v, want f's one fail of k at %s read at %s", r.key, gen, evidence, kHead, fHead)
	}

	// The owner's retro of f can come before or beside its merge. Finish it in the owner's turn
	// without merging f early: an open retro holds the next change.
	var merger *stepClaimant
	var mergeStep taskStep
	for retroDone := false; !retroDone || merger == nil; {
		agent, step, given := r.drainUntil("f's retro and merge", func(taskStep) bool { return true })
		if got := outsideMergeTaskStarts(t, r, gen, "k"); got != kStarts || given && step.task == "k" {
			t.Fatalf("outside-merge-k-never-returns: k's starts went from %d to %d, next step %+v", kStarts, got, step)
		}
		if !given || step.task != "f" || step.branch != f.branch || r.repo.Head(t, step.branch) != fHead {
			t.Fatalf("outside-merge-f-merges-after-fail: f did not carry on to its retro and merge at %s; given=%t next=%+v tasks=%+v", fHead, given, step, r.tasks())
		}
		switch {
		case step.phase == string(phase.Retro) && !retroDone && agent.token == owner.token:
			r.retroOf(agent, step)
			retroDone = true
		case step.phase == string(phase.Merging) && merger == nil && agent.role == claim.RoleMerger:
			merger, mergeStep = agent, step
		default:
			t.Fatalf("outside-merge-f-merges-after-fail: unexpected step after f's failure: %+v on %s", step, agent.token)
		}
	}
	if r.openPullOf(mergeStep.branch) != fPull || outsideMergeStarts(t, r, gen, "f", record.PlaceMerge, 0) != 1 ||
		outsideMergeStarts(t, r, gen, "k", record.PlaceMerge, 0) != 0 {
		t.Fatalf("outside-merge-f-merges-after-fail: want f's one merge of pull #%d and no merge of k; got step %+v", fPull, mergeStep)
	}
	// Count the defect's message by its own id, apart from k's early pr-merged notice and f's
	// phase-finished notice, which reach the owner on the same role.
	ownerDefect := defectWords
	if defectID != 0 {
		ownerDefect = fmt.Sprintf("%s%d of %s at head %s:", defectWords, defectID, r.key, fHead)
	}
	testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool { return inbox.got(ownerDefect) > 0 })
	if inbox.got(ownerDefect) != 1 || inbox.got(defectWords) != 1 || inbox.got(early) != 1 {
		t.Errorf("outside-merge-owner-one-receipt: session %s got %d messages %q (%d defect messages in all) and %d early pr-merged notices; want one of each",
			owner.session, inbox.got(ownerDefect), ownerDefect, inbox.got(defectWords), inbox.got(early))
	}

	// The merger's turn is open, and GitHub's real merge event reaches the daemon, not a write to its
	// store. At this boundary the merger still owes its completion.
	gotPull, fMerge := driveOutsideMergeGitHub(t, r, mergeStep, fHead, "")
	if gotPull != fPull || fMerge == kMerge || !r.ancestor(fHead, fMerge) || !r.ancestor(kMerge, fMerge) {
		t.Fatalf("outside-merge-f-merges-after-fail: merge %s of pull #%d does not hold f %s and k's earlier merge %s", fMerge, gotPull, fHead, kMerge)
	}
	atMerge := readOutsideMergeState(t, r, gen)
	if atMerge.fPull == nil || atMerge.fPull.Number != fPull || atMerge.fPull.State != record.PullRequestMerged ||
		atMerge.fPull.Base != "main" || atMerge.fPull.HeadSHA != fHead || atMerge.fPull.MergeSHA != fMerge || r.repo.Head(t, "main") != fMerge {
		t.Fatalf("outside-merge-f-merges-after-fail: merge not recorded against f's branch and main: %+v", atMerge.fPull)
	}
	if takes, want := outsideMergeTakes(t, r, gen), fmt.Sprintf("%s:%d:f:%s#%d", r.key, gen, liveRepo, fPull); !slices.Equal(takes, []string{want}) {
		t.Errorf("outside-merge-f-take: the merges taken on generation %d are %v, want f's alone, %s", gen, takes, want)
	}
	if atMerge.issue.Phase != phase.Verifying || atMerge.issue.Generation != gen || atMerge.issue.NextChange != 0 {
		t.Errorf("outside-merge-next-carries-defect: after f's merge and before its merger reports, issue = %+v; want verifying on generation %d with no next change yet", atMerge.issue, gen)
	}
	if starts := outsideMergeTaskStarts(t, r, gen, "k"); starts != kStarts {
		t.Errorf("outside-merge-k-never-returns: k's starts were %d before the outside merge and %d after f's merge", kStarts, starts)
	}
	if kAt, ok := atMerge.plan.TaskOf("k"); !ok || !record.TaskState(kAt.State).StepsPassed() {
		t.Errorf("outside-merge-k-never-returns: after f's merge k stands %+v, want its own pass kept", kAt)
	}
	if again := readOutsideMergeStep(t, r, gen, "f", "tester", 1); again.ID != failed.ID || again.Result != "failed" {
		t.Errorf("outside-merge-f-fail-stands: after f merged, the failed attempt %q reads %+v", failed.ID, again)
	}
	if status, body := r.complete(merger, api.HandoffCompleteRequest{Summary: "f merged to main.", Commit: fMerge}); status != http.StatusOK {
		t.Errorf("outside-merge-f-merge-completion: %d %s at the real merge %s", status, body, fMerge)
	}
	merger.endTurn()

	var next outsideMergeState
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		next = readOutsideMergeState(t, r, gen)
		return next.issue.Generation > gen || next.issue.Phase == phase.Done
	}) || next.issue.Generation != gen+1 || next.issue.NextChange != gen+1 || next.issue.NextChanges != base.issue.NextChanges+1 {
		t.Errorf("outside-merge-next-carries-defect: issue = %+v, want one next change at generation %d", next.issue, gen+1)
	}
	if len(next.defects) != 1 || defectID == 0 || next.defects[0].ID != defectID || !next.defects[0].Open() ||
		next.defects[0].Generation != gen || next.defects[0].CarriedBy != gen+1 {
		t.Errorf("outside-merge-next-carries-defect: got %+v, want defect %d of generation %d carried, open, by generation %d", next.defects, defectID, gen, gen+1)
	}
	if testwait.Holds(liveSettle, 100*time.Millisecond, func() bool { return inbox.got(defectWords) > 1 || inbox.got(early) > 1 }) {
		t.Errorf("outside-merge-owner-one-receipt: a message came again: %d defect messages and %d early pr-merged notices", inbox.got(defectWords), inbox.got(early))
	}
	readOutsideMergeChecks(t, reader, verification)
	t.Logf("outside-merge: issue %s, k merged at %s, f merged at %s, defect %d carried by generation %d", r.key, kMerge, fMerge, defectID, next.issue.NextChange)
}

// driveOutsideMergeGitHub is the GitHub side of tasksRig.mergeOf, without its wait for done: it
// merges the open pull request of step's branch at head into main, closes it, and relays the
// merge. A nonempty sender is a person's act, not a Legion merger's.
func driveOutsideMergeGitHub(t *testing.T, r *liveTasksRun, step taskStep, head, sender string) (int, string) {
	t.Helper()
	number := r.openPullOf(step.branch)
	if number == 0 || head == "" || r.repo.Head(t, step.branch) != head {
		t.Fatalf("outside-merge GitHub fixture: task %s has no open pull at %s on %s", step.task, head, step.branch)
	}
	var result struct {
		SHA string `json:"sha"`
	}
	r.hub(step.task, http.MethodPost, "/repos/"+liveRepo+"/merges", map[string]string{
		"base": "main", "head": step.branch, "commit_message": fmt.Sprintf("Merge pull request #%d from %s", number, step.branch),
	}, http.StatusCreated, &result)
	r.hub(step.task, http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number), map[string]string{"state": "closed"}, http.StatusOK, nil)
	r.githubMu.Lock()
	r.merged[number] = result.SHA
	r.githubMu.Unlock()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	fields := map[string]string{
		"merged": "true", "merge_commit_sha": result.SHA, "head_sha": head, "base_ref": "main", "head_ref": step.branch, "head_repo": liveRepo,
		"updated_at": now, "merged_at": now}
	if sender != "" {
		fields["sender"] = sender
	}
	publishOutsideMergePull(t, r, number, "closed", fields)
	return number, result.SHA
}

// publishOutsideMergePull relays GitHub's action on pull request number, with fields, as Envoy
// relays a pull-request event, and waits for the daemon to process it.
func publishOutsideMergePull(t *testing.T, r *liveTasksRun, number int, action string, fields map[string]string) {
	t.Helper()
	fields["action"], fields["kind"], fields["repo"], fields["number"] = action, "pr", liveRepo, strconv.Itoa(number)
	payload, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	event := r.publish(fmt.Sprintf("%s.pr.%d", intake.GitHubRepositoryPrefix(r.issueRepo()), number),
		"github", fmt.Sprintf("outside-merge-pr-%d-%s-%s", number, action, fields["head_sha"]), string(payload))
	r.waitProcessed(event)
}

// readOutsideMergeChecks is the person's `dispatch results --issue <KEY> --json`, which must name
// artifact as the issue's Verification document and hold no check block.
func readOutsideMergeChecks(t *testing.T, reader *stepRecordsLive, artifact string) {
	t.Helper()
	out, code := reader.personsShell().bun(nil, dispatchCLI(reader.root), "results", "--issue", reader.key, "--json")
	var results dispatch.IssueResults
	if code != 0 {
		t.Fatalf("outside-merge-verification: dispatch results exited %d: %s", code, out.stderr)
	}
	if err := json.Unmarshal(out.stdout, &results); err != nil || results.Issue != reader.key ||
		results.VerificationArtifactID != artifact || len(results.Checks) != 0 {
		t.Fatalf("outside-merge-verification: want %s's Verification document %s with no check blocks; got %s (%v)", reader.key, artifact, out.stdout, err)
	}
}

// readOutsideMergeStep is the one ended Dispatch record of attempt of task's first step, by role,
// on generation.
func readOutsideMergeStep(t *testing.T, r *liveTasksRun, generation uint64, task, role string, attempt int) stepRecordRead {
	t.Helper()
	var matched []stepRecordRead
	var lastErr error
	testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		var read stepRecordsRead
		read, lastErr = r.readSteps()
		matched = nil
		if lastErr != nil || read.Issue != r.key {
			return false
		}
		for _, step := range read.records() {
			if step.Generation == generation && step.Task == task && step.Kind == "step" && step.Role == role && step.Step == 1 && step.Attempt == attempt {
				matched = append(matched, step)
			}
		}
		return len(matched) > 1 || len(matched) == 1 && matched[0].EndedAt != nil
	})
	if len(matched) != 1 || matched[0].ID == "" || matched[0].StartedAt == nil || matched[0].EndedAt == nil {
		t.Errorf("outside-merge-step-record: task %s generation %d attempt %d: no unique ended Dispatch run: %+v (%v)", task, generation, attempt, matched, lastErr)
		return stepRecordRead{}
	}
	return matched[0]
}

// outsideMergeStarts is the count of starts of task's act of kind at place on generation.
func outsideMergeStarts(t *testing.T, r *liveTasksRun, generation uint64, task, kind string, place int) int {
	t.Helper()
	var starts int
	if err := r.st.Pool().QueryRow(t.Context(), `select coalesce(sum(starts), 0) from step_starts
		where issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5`, r.key, int64(generation), task, kind, place).Scan(&starts); err != nil {
		t.Fatalf("read the %s starts of %s/%s: %v", kind, r.key, task, err)
	}
	return starts
}

// outsideMergeTaskStarts is the count of starts of every act of task on generation: its steps, its
// retro and its merge.
func outsideMergeTaskStarts(t *testing.T, r *liveTasksRun, generation uint64, task string) int {
	t.Helper()
	var starts int
	if err := r.st.Pool().QueryRow(t.Context(), `select coalesce(sum(starts), 0) from step_starts
		where issue = $1 and generation = $2 and task = $3`, r.key, int64(generation), task).Scan(&starts); err != nil {
		t.Fatalf("read the starts of %s/%s: %v", r.key, task, err)
	}
	return starts
}

// outsideMergeTakes is each mark of a merge a task of the walk's issue took on generation
// (outsideMergeTakeSource), in order.
func outsideMergeTakes(t *testing.T, r *liveTasksRun, generation uint64) []string {
	t.Helper()
	var marks []string
	if err := store.TransactWith(t.Context(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		marks, err = record.ProcessedUnder(ctx, tx, outsideMergeTakeSource, fmt.Sprintf("%s:%d:", r.key, generation))
		return err
	}); err != nil {
		t.Fatalf("read the merges taken on %s's generation %d: %v", r.key, generation, err)
	}
	return marks
}

// outsideMergeState is one read of the walk's issue: the issue, and on the generation read its
// plan, the pull requests of k and f, its phase rows and its attestation evidence; and the defects.
type outsideMergeState struct {
	issue        record.Issue
	plan         *record.StoredPlan
	kPull, fPull *record.PullRequest
	phases       []record.PhaseRow
	attestations []record.Attestation
	defects      []record.Defect
}

// readOutsideMergeState reads the walk's issue in one repeatable-read transaction. On generation
// (the issue's own where it is 0) it reads the plan, the pull requests, the phase rows and the
// evidence together with the defects. Once the issue has left generation, only the issue and its
// defects are read: the old run's rows may have been cleared.
func readOutsideMergeState(t *testing.T, r *liveTasksRun, generation uint64) outsideMergeState {
	t.Helper()
	var got outsideMergeState
	if err := store.TransactWith(t.Context(), r.st.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, r.key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("no issue %s", r.key)
		}
		got.issue = *issue
		if generation == 0 {
			generation = issue.Generation
		}
		if got.defects, err = r.records.Defects(ctx, tx, r.key); err != nil {
			return err
		}
		if issue.Generation != generation {
			return nil
		}
		if got.plan, err = r.records.Plan(ctx, tx, r.key, generation); err != nil {
			return err
		}
		if got.plan == nil {
			return fmt.Errorf("no plan of %s at generation %d", r.key, generation)
		}
		if got.phases, err = r.records.Phases(ctx, tx, r.key); err != nil {
			return err
		}
		if got.attestations, err = r.records.Attestations(ctx, tx, r.key, generation); err != nil {
			return err
		}
		for task, dest := range map[string]**record.PullRequest{"k": &got.kPull, "f": &got.fPull} {
			row, ok := got.plan.TaskOf(task)
			if !ok {
				return fmt.Errorf("no task %s in %s's plan at generation %d", task, r.key, generation)
			}
			if *dest, err = r.records.PullRequestOfTask(ctx, tx, row.ID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read the outside merge state of %s: %v", r.key, err)
	}
	return got
}

// outsideMergeTesterRow is the phase row of f's tester at its first step.
func outsideMergeTesterRow(rows []record.PhaseRow) (record.PhaseRow, bool) {
	for _, row := range rows {
		if row.Role == claim.RoleTester && row.StepTask == "f" && row.StepPlace == 1 {
			return row, true
		}
	}
	return record.PhaseRow{}, false
}
