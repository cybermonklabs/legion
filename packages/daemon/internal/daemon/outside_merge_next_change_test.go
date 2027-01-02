package daemon

import (
	"bytes"
	"cmp"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTheArchitectStartsTheNextChangeWithAnOutsideMergesDefectOnceThePlanIsDone runs the daemon with
// the fake runtime, a GitHub stand-in, an Envoy listener and a scratch Dispatch (R22). Task k has one
// implementer and no merge task; task f has one implementer and one merge task; f's tester needs and
// attests both. k passes and merges outside the plan on the protected base through the repository's
// webhook, and Dispatch qualifies that merge before f's tester starts. f's tester then fails and names
// only k. The architect's session must receive the defect through Envoy, and the architect selects the
// next change with the defect reference it received, through its own grant and session. While f's
// failed result stands, the merge bot's gate, run in print mode, must take f's pull at f's head and
// the protected base. f's merge task must then merge f's pull over that base through the stand-in's
// merge route pinned to f's head, and Dispatch must finalize that merge at the ref the route wrote.
// Dispatch must keep one durable notice of the defect for the architect's session. The daemon must
// hold the fix before and during that merge and start it once on the same issue only after Dispatch
// finalizes f's protected merge, with the selected plan and the started attempt both naming f's failed
// report, k's attempt and launches unchanged.
func TestTheArchitectStartsTheNextChangeWithAnOutsideMergesDefectOnceThePlanIsDone(t *testing.T) {
	t.Parallel()
	r, client, listener, inbox, writes := newOutsideMergeRig(t)
	issue := r.key
	architect := r.worker(claim.RoleArchitect)

	base := r.repo.Head(t, "main")
	kBranch, fBranch := claim.IssueBranch(issue)+".k", claim.IssueBranch(issue)+".f"
	kHead := r.repo.Commit(t, kBranch, map[string]string{"k.txt": "k\n"}, "Implement K")
	fHead := r.repo.Commit(t, fBranch, map[string]string{"f.txt": "f\n"}, "Implement F")
	provider, kPull := attestationPull(r, kBranch, kHead, base)
	_, fPull := attestationPull(r, fBranch, fHead, base)
	if _, err := provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, liveRepo, base); err != nil {
		t.Fatal(err)
	}
	approveAttestationCheck(r)
	block := "dispatch://" + issue + "/artifact/plan-md#b-"
	form := fmt.Sprintf(`:::plan_task{#k role="implementer" merges="false" workspace="worktree"}
Implement K.
:::

:::plan_task{#f role="implementer" merges="true" workspace="worktree"}
Implement F.
:::

:::plan_task{#f-test role="tester" needs=%[1]q attests=%[1]q pull_request=%[2]q}
Test F with K integrated. If the test fails, name only the failed task.
:::
`, block+"k "+block+"f", fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, fPull))
	write := refusalPlanWriter(r)
	artifact := publishRefusalPlan(r, write, "", 1, form)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("the architect's registration of the first plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	k := takeAttestationTask(r, client, "k", claim.RoleImplementer, base, 0)
	f := takeAttestationTask(r, client, "f", claim.RoleImplementer, base, 0)
	kReport := k.submit(t, client, report.Facts{Summary: "Implemented K.", Commit: kHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: kPull}})
	k.worker.endTurn()
	submitted := readTypedPlan(t, client, issue)
	requireAttestationResult(t, submitted, "k", kReport)
	requireTaskNotStarted(r, submitted, "f-test")
	kStarts := launchesOfToken(r.rt, k.worker.token)
	kLaunches := launchIdentities(attestationAttempt(t, submitted, k.start.Run).Launches)
	if want := []string{fmt.Sprintf("%d/%s", k.start.Launch, k.saved.Session)}; kStarts != 1 || !slices.Equal(kLaunches, want) {
		t.Fatalf("before K's merge K ran with %d runtime starts and Dispatch launches %v, want one start and the one launch %v",
			kStarts, kLaunches, want)
	}

	kMerge, kFinalized := mergeThroughRepositoryWebhook(r, listener, kBranch, kHead, kPull)
	var integrated dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to confirm K's integration on its protected base", func() bool {
		integrated = readTypedPlan(t, client, issue)
		return attestationAttempt(t, integrated, k.start.Run).Delivered
	})
	requireAttestationResult(t, integrated, "k", kReport)
	requireProtectedPull(t, integrated, kPull, kHead, kMerge, "K's outside merge")
	requireTaskNotStarted(r, integrated, "f-test")
	if testers := taskRoleRuntimeStarts(r, claim.RoleTester); testers != 0 {
		t.Fatalf("the daemon started %d testers before Dispatch qualified K's protected merge and F reported", testers)
	}
	requireOutsideMergeKStays(r, integrated, k, kStarts, kLaunches, "after K's integration")
	t.Logf("K attempt %s merged outside the plan at %s of #%d; %d runtime starts, Dispatch launches %v",
		k.start.Run, kMerge, kPull, kStarts, kLaunches)

	fReport := f.submit(t, client, report.Facts{Summary: "Implemented F.", Commit: fHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: fPull}})
	f.worker.endTurn()
	tester := takeAttestationTask(r, client, "f-test", claim.RoleTester, fHead, fPull)
	bound := readTypedPlan(t, client, issue)
	requireAttestationInputs(t, bound, tester.start.Run, []dispatch.WorkflowInput{
		{Attempt: k.start.Run, Attests: true}, {Attempt: f.start.Run, Attests: true},
	})
	if tester.placement.Revision != fHead || tester.placement.PullRequest != fPull || taskRoleRuntimeStarts(r, claim.RoleTester) != 1 {
		t.Fatalf("F's tester was bound to %+v with %d tester starts, want one start at F's head %s of #%d",
			tester.placement, taskRoleRuntimeStarts(r, claim.RoleTester), fHead, fPull)
	}
	if testerSeq := grantSequence(t, provider, issue, tester.start.Run); testerSeq <= kFinalized {
		t.Fatalf("F's tester was granted at issue sequence %d, not after Dispatch finalized K's protected merge at %d", testerSeq, kFinalized)
	}
	failed := report.Facts{Summary: "K's integrated work fails F's tests.", Verdict: "fail", Commit: fHead,
		FailedTasks: []string{"k"}, Body: "{}"}
	failure := tester.submit(t, client, failed)
	tester.worker.endTurn()
	recordAttestationCheck(r, fHead, "fail")
	published := awaitAttestationCheck(r, client, fHead, "no", "fail")
	awaitStoredDecision(r, provider, failure.ID, published.Serial, "F's failed report")
	defect := dispatch.WorkflowDefect{Attempt: k.start.Run, Receipt: failure.ID}
	recorded := readTypedPlan(t, client, issue)
	if kept := attestationAttempt(t, recorded, tester.start.Run); kept.Report == nil || kept.Report.ID != failure.ID ||
		kept.Report.Verdict != "fail" || kept.Report.Commit != fHead || !slices.Equal(kept.Report.FailedTasks, []string{"k"}) {
		t.Errorf("Dispatch did not keep F's failed report %s with verdict fail at %s naming only k: report %+v", failure.ID, fHead, kept.Report)
	}
	if !slices.Equal(recorded.Defects, []dispatch.WorkflowDefect{defect}) {
		t.Errorf("the failure against integrated K recorded defects %+v, want only %+v", recorded.Defects, defect)
	}
	if t.Failed() {
		t.FailNow()
	}
	requireOutsideMergeKStays(r, recorded, k, kStarts, kLaunches, "after F's tester failed")

	notice := collectDefectNotices(t, inbox, failure.ID, 1)[0]
	body := relayedBody(t, notice, issue, architect.session)
	requireDurableDefectNotices(r, provider, failure.ID, architect.session, []string{body}, "after F's failure settled")
	if !strings.Contains(body, "`k`") || !strings.Contains(body, k.start.Run) || !strings.Contains(body, kMerge) {
		t.Fatalf("the defect the architect's session received does not name task k, K's attempt %s and its merge %s: %q", k.start.Run, kMerge, body)
	}
	if held := r.d.claim(architect.token); held.Session != architect.session || held.Locator == nil {
		t.Fatalf("the relay named session %s but the daemon has no running architect there: %+v", architect.session, held)
	}
	received := receivedDefectReference(t, body)
	t.Logf("architect %s received event %s naming defect %s: %q", architect.session, notice.EventID, received, body)
	if received != failure.ID {
		t.Fatalf("the architect received defect reference %s, want F's failed report %s", received, failure.ID)
	}

	fKey := typedPlanSlot(t, recorded, "f").Key
	retroID := fmt.Sprintf("generated/retro/%d/%s", recorded.Plan.Generation, fKey)
	mergerID := fmt.Sprintf("generated/merger/%d/%s", recorded.Plan.Generation, fKey)
	var mergeable dispatch.WorkflowSnapshot
	testwait.Holds(outsideMergeSettle, testwait.Poll, func() bool {
		mergeable = readTypedPlan(t, client, issue)
		return slotGranted(mergeable, retroID) || slotGranted(mergeable, mergerID)
	})
	if slotGranted(mergeable, retroID) {
		retro := takeAttestationTask(r, client, retroID, claim.RoleRetro, fHead, fPull)
		retro.submit(t, client, report.Facts{Summary: "Reviewed how F's plan ran.", Rating: new(4),
			RatingReason: new("The tester traced the failure to K's integrated work.")})
		retro.worker.endTurn()
		testwait.Holds(outsideMergeSettle, testwait.Poll, func() bool {
			mergeable = readTypedPlan(t, client, issue)
			return slotGranted(mergeable, mergerID)
		})
	}
	if !slotGranted(mergeable, mergerID) {
		t.Fatalf("F's merge task %s made no protected write of F's head %s: Dispatch did not grant it after the failure against integrated K (writes %+v): checks %+v, tasks %+v",
			mergerID, fHead, writes.of(fHead, fBranch), mergeable.Checks, mergeable.Tasks)
	}
	requireOneMergeTaskForF(t, mergeable)
	takeRefusalPlanGrant(r, client)
	next := fmt.Sprintf(`
:::plan_task{#fix role="implementer" merges="true" workspace="worktree" fixes_defect=%q}
Fix the defect: %s
:::

:::plan_task{#fix-review role="reviewer" attests=%q}
Review the fix for the defect in K.
:::
`, received, body, block+"fix")
	publishRefusalPlan(r, write, artifact, 2, form+next)
	if status, body := r.registerPlan(artifact, 2); status != http.StatusOK {
		t.Fatalf("the architect's own selection of the next change = %d %s, want 200; Dispatch answered the daemon's relay of the architect's session and plan attempt with %q",
			status, strings.TrimSpace(body), relayedPlanRefusals(r))
	}
	selected := readTypedPlan(t, client, issue)
	requireNextChangeFixes(t, selected, artifact, failure.ID, "after the architect recorded the next change")
	implementers := taskRoleRuntimeStarts(r, claim.RoleImplementer)
	requireFixHeld(r, client, implementers, defect, "before F's merge task reports")
	gateBase := requireGateAdmitsF(r, client, fPull, fHead, r.repo.Head(t, "main"))

	merger := takeAttestationTask(r, client, mergerID, claim.RoleMerger, fHead, fPull)
	requireFixHeld(r, client, implementers, defect, "while F's merge task runs")
	fOpen, fMerge := protectedWriteOfMergeTask(r, writes, merger, fBranch, fHead, fPull, gateBase)
	requireFixHeld(r, client, implementers, defect, "after F's merge task wrote F's protected merge")
	finalized := finalizeMergedPull(r, listener, fOpen, fHead, fPull, fMerge)
	if main := r.repo.Head(t, "main"); main != fMerge {
		t.Fatalf("protected main reads %s after Dispatch finalized F's merge task's write at %s", main, fMerge)
	}
	merged := merger.submit(t, client, report.Facts{Summary: "Merged F.", Commit: fHead,
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: fPull, MergeCommit: fMerge}})
	merger.worker.endTurn()
	done := readTypedPlan(t, client, issue)
	if !attestationAttempt(t, done, f.start.Run).Delivered {
		t.Fatalf("F's merge task did not deliver F at its protected merge %s: %+v", fMerge, attestationAttempt(t, done, f.start.Run))
	}
	requireProtectedPull(t, done, fPull, fHead, fMerge, "F's merge task's write")
	requireAttestationResult(t, done, mergerID, merged)
	requireAttestationResult(t, done, "f", fReport)
	var closeState struct {
		Blockers []struct {
			Rule string   `json:"rule"`
			Keys []string `json:"keys"`
		} `json:"blockers"`
	}
	r.person(http.MethodGet, "/api/v2/issues/"+issue+"/close", nil, http.StatusOK, &closeState)
	defectBlocksClose := false
	for _, blocker := range closeState.Blockers {
		if blocker.Rule == "CLOSE_DEFECT_OPEN" && slices.Contains(blocker.Keys, failure.ID) {
			defectBlocksClose = true
			break
		}
	}
	if !defectBlocksClose {
		t.Fatalf("verified Close does not wait for K's defect %s after F's protected merge: %+v", failure.ID, closeState.Blockers)
	}

	if !testwait.Holds(outsideMergeSettle, testwait.Poll, func() bool {
		return typedPlanSlot(t, readTypedPlan(t, client, issue), "fix").Attempt != ""
	}) {
		slot := typedPlanSlot(t, readTypedPlan(t, client, issue), "fix")
		t.Fatalf("once F merged and nothing of the current plan remained, the daemon did not start the next change's fix with K's defect %+v: slot %+v",
			defect, slot)
	}
	fix := takeAttestationTask(r, client, "fix", claim.RoleImplementer, fMerge, 0)
	started := readTypedPlan(t, client, issue)
	attempt := attestationAttempt(t, started, fix.start.Run)
	if attempt.Definition.FixesDefect != failure.ID {
		t.Errorf("the started fix %s names fixes_defect %q, want K's defect report %s", fix.start.Run, attempt.Definition.FixesDefect, failure.ID)
	}
	if fix.worker.issue != issue || attempt.PlanVersion != 2 || started.Plan == nil || attempt.PlanID != started.Plan.ID ||
		len(attempt.Launches) != 1 || attempt.Launches[0].Session != fix.saved.Session {
		t.Errorf("the fix did not start on %s from the selected plan version 2 with one launch in session %s: %+v", issue, fix.saved.Session, attempt)
	}
	if fixes := taskAttempts(started, "fix"); len(fixes) != 1 {
		t.Errorf("the next change started %d attempts of the fix, want one: %+v", len(fixes), fixes)
	}
	grantSeq := grantSequence(t, provider, issue, fix.start.Run)
	if finalized <= 0 || grantSeq < finalized {
		t.Errorf("the fix was granted at issue sequence %d, before F's protected finalization at sequence %d", grantSeq, finalized)
	}
	requireNextChangeFixes(t, started, artifact, failure.ID, "after the fix started")
	if !slices.Equal(started.Defects, []dispatch.WorkflowDefect{defect}) {
		t.Errorf("the start of the fix changed the defects to %+v, want only %+v", started.Defects, defect)
	}
	requireOutsideMergeKStays(r, started, k, kStarts, kLaunches, "after the fix started")
	requireOneMergeTaskForF(t, started)
	t.Logf("fix attempt %s started in session %s at grant sequence %d after F's finalization at %d",
		fix.start.Run, fix.saved.Session, grantSeq, finalized)
	requireDurableDefectNotices(r, provider, failure.ID, architect.session, []string{body}, "after the fix started")
	requireNoFurtherDefectNotice(t, inbox, failure.ID, "after the fix started")
}

// TestAFailureNamingTwoMergedInputsAndOneUnmergedKeepsTwoDefectsAndReturnsOnlyTheUnmerged runs the
// daemon with the fake runtime, a GitHub stand-in, an Envoy listener and a scratch Dispatch. A tester
// needs and attests implementation tasks a, b and c. a and b merge on the protected base at distinct
// commits through the repository's webhook; c's reported work stays unmerged. One failed tester report
// names a, b and c and gives no commit. Dispatch must record exactly two defects, one for a and one for
// b, each told to the architect's session with its own merge commit, and must return c alone to its
// implementer.
func TestAFailureNamingTwoMergedInputsAndOneUnmergedKeepsTwoDefectsAndReturnsOnlyTheUnmerged(t *testing.T) {
	t.Parallel()
	r, client, listener, inbox, _ := newOutsideMergeRig(t)
	issue := r.key
	base := r.repo.Head(t, "main")
	type input struct {
		id, branch, head, merge string
		pull                    int
		task                    attestationTask
		report                  report.Receipt
	}
	inputs := []*input{{id: "a"}, {id: "b"}, {id: "c"}}
	var provider *pgx.Conn
	for _, in := range inputs {
		in.branch = claim.IssueBranch(issue) + "." + in.id
		in.head = r.repo.Commit(t, in.branch, map[string]string{in.id + ".txt": in.id + "\n"}, "Implement "+in.id)
		provider, in.pull = attestationPull(r, in.branch, in.head, base)
	}
	if _, err := provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, liveRepo, base); err != nil {
		t.Fatal(err)
	}
	approveAttestationCheck(r)
	block := "dispatch://" + issue + "/artifact/plan-md#b-"
	form := fmt.Sprintf(`:::plan_task{#a role="implementer" merges="false" workspace="worktree"}
Implement A.
:::

:::plan_task{#b role="implementer" merges="false" workspace="worktree"}
Implement B.
:::

:::plan_task{#c role="implementer" merges="false" workspace="worktree"}
Implement C.
:::

:::plan_task{#test role="tester" needs=%[1]q attests=%[1]q pull_request=%[2]q}
Test A, B and C together. If the test fails, name each failed task.
:::
`, block+"a "+block+"b "+block+"c", fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, inputs[2].pull))
	artifact := publishRefusalPlan(r, refusalPlanWriter(r), "", 1, form)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("the architect's registration of the plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	for _, in := range inputs {
		in.task = takeAttestationTask(r, client, in.id, claim.RoleImplementer, base, 0)
	}
	for _, in := range inputs {
		in.report = in.task.submit(t, client, report.Facts{Summary: "Implemented " + in.id + ".", Commit: in.head, Body: "{}",
			PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: in.pull}})
		in.task.worker.endTurn()
	}
	for _, in := range inputs[:2] {
		in.merge, _ = mergeThroughRepositoryWebhook(r, listener, in.branch, in.head, in.pull)
	}
	if inputs[0].merge == inputs[1].merge {
		t.Fatalf("a and b merged at the same commit %s, want distinct merge commits", inputs[0].merge)
	}
	a, b, c := inputs[0], inputs[1], inputs[2]
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to deliver a and b at their protected merges", func() bool {
		view := readTypedPlan(t, client, issue)
		return attestationAttempt(t, view, a.task.start.Run).Delivered && attestationAttempt(t, view, b.task.start.Run).Delivered
	})
	merged := readTypedPlan(t, client, issue)
	for _, in := range inputs[:2] {
		requireProtectedPull(t, merged, in.pull, in.head, in.merge, in.id+"'s merge")
	}
	if attestationAttempt(t, merged, c.task.start.Run).Delivered {
		t.Fatalf("c's unmerged work %s counts as delivered", c.task.start.Run)
	}
	if i := slices.IndexFunc(merged.PullRequests, func(p dispatch.WorkflowPull) bool { return p.Number == c.pull }); i < 0 ||
		merged.PullRequests[i].State != "open" || merged.PullRequests[i].Merge != "" {
		t.Fatalf("c's pull request #%d is not open and unmerged: %+v", c.pull, merged.PullRequests)
	}

	tester := takeAttestationTask(r, client, "test", claim.RoleTester, c.head, c.pull)
	requireAttestationInputs(t, readTypedPlan(t, client, issue), tester.start.Run, []dispatch.WorkflowInput{
		{Attempt: a.task.start.Run, Attests: true}, {Attempt: b.task.start.Run, Attests: true}, {Attempt: c.task.start.Run, Attests: true},
	})
	launched := dispatchLaunches(readTypedPlan(t, client, issue))
	cStarts := launchesOfToken(r.rt, c.task.worker.token)
	failed := report.Facts{Summary: "The tests fail on A, B and C.", Verdict: "fail", FailedTasks: []string{"a", "b", "c"}, Body: "{}"}
	failure := tester.submit(t, client, failed)
	tester.worker.endTurn()
	recordAttestationCheck(r, c.head, "fail")
	published := awaitAttestationCheck(r, client, c.head, "no", "fail")
	awaitStoredDecision(r, provider, failure.ID, published.Serial, "the failed report naming a, b and c")
	after := readTypedPlan(t, client, issue)
	want := []dispatch.WorkflowDefect{{Attempt: a.task.start.Run, Receipt: failure.ID}, {Attempt: b.task.start.Run, Receipt: failure.ID}}
	slices.SortFunc(want, func(x, y dispatch.WorkflowDefect) int { return strings.Compare(x.Attempt, y.Attempt) })
	got := slices.Clone(after.Defects)
	slices.SortFunc(got, func(x, y dispatch.WorkflowDefect) int { return strings.Compare(x.Attempt, y.Attempt) })
	if !slices.Equal(got, want) {
		t.Fatalf("the failure naming a, b and c recorded defects %+v, want exactly one for a and one for b: %+v", after.Defects, want)
	}
	for _, in := range inputs[:2] {
		i := slices.IndexFunc(after.PullRequests, func(p dispatch.WorkflowPull) bool { return p.Number == in.pull })
		if i < 0 || after.PullRequests[i].Merge != in.merge || !attestationAttempt(t, after, in.task.start.Run).Delivered ||
			typedPlanSlot(t, after, in.id).Attempt != in.task.start.Run {
			t.Fatalf("merged input %s must keep its delivery at merge %s and its attempt %s: %+v", in.id, in.merge, in.task.start.Run, after)
		}
	}
	architect := r.worker(claim.RoleArchitect).session
	notices := map[string]string{}
	for _, notice := range collectDefectNotices(t, inbox, failure.ID, 2) {
		body := relayedBody(t, notice, issue, architect)
		if strings.Contains(body, c.task.start.Run) {
			t.Fatalf("the architect's session received a defect of unmerged c: %q", body)
		}
		var named []string
		for _, in := range inputs[:2] {
			if strings.Contains(body, in.task.start.Run) {
				if !strings.Contains(body, "`"+in.id+"`") || !strings.Contains(body, in.merge) || notices[in.id] != "" {
					t.Fatalf("the architect's session received %q for %s, want one defect naming its merge %s", body, in.id, in.merge)
				}
				notices[in.id] = body
				named = append(named, in.id)
			}
		}
		if len(named) != 1 {
			t.Fatalf("the architect's session received a relay of defect report %s naming %v, want exactly one of a and b: %q", failure.ID, named, body)
		}
	}
	relayed := []string{notices["a"], notices["b"]}
	requireDurableDefectNotices(r, provider, failure.ID, architect, relayed, "after the failure settled")

	returned := awaitTaskReturn(r, client, "c", failure)
	fixer := takeAttestationTask(r, client, "c", claim.RoleImplementer, "", 0, c.pull)
	view := readTypedPlan(t, client, issue)
	again := attestationAttempt(t, view, returned)
	if fixer.start.Run != returned || again.Previous != c.task.start.Run || again.Definition.Role != string(claim.RoleImplementer) {
		t.Fatalf("c did not return to its implementer as attempt %s after %s: started %s, attempt %+v", returned, c.task.start.Run, fixer.start.Run, again)
	}
	if fixer.worker.token != c.task.worker.token {
		t.Fatalf("c returned to implementer claim %s, want c's original implementer claim %s", fixer.worker.token, c.task.worker.token)
	}
	if starts := launchesOfToken(r.rt, c.task.worker.token); starts > cStarts+1 {
		t.Fatalf("the fake runtime started c's implementer claim %s %d times for c's return, want at most one", c.task.worker.token, starts-cStarts)
	}
	for _, id := range []string{"a", "b", "test"} {
		if attempts := taskAttempts(view, id); len(attempts) != 1 {
			t.Fatalf("the failure also returned %s: attempts %+v", id, attempts)
		}
	}
	if got := dispatchLaunches(view); len(again.Launches) != 1 || got != launched+1 {
		t.Fatalf("the failure resulted in %d launches and returned c with launches %+v, want only c's one launch", got-launched, again.Launches)
	}
	if !slices.Equal(view.Defects, after.Defects) {
		t.Fatalf("the return of c changed the defects from %+v to %+v", after.Defects, view.Defects)
	}
	requireDurableDefectNotices(r, provider, failure.ID, architect, relayed, "after c returned")
	requireNoFurtherDefectNotice(t, inbox, failure.ID, "after c returned")
}

func newOutsideMergeRig(t *testing.T) (*tasksRig, *dispatch.HTTPClient, *idleRigListener, <-chan idleRigEnvelope, *standInWrites) {
	t.Helper()
	socket, port := heldSocket(t)
	issuer, identity := outsideMergeDispatchIdentity(t)
	bearer := uuid.NewString()
	bearerFile := filepath.Join(t.TempDir(), "envoy-token")
	if err := os.WriteFile(bearerFile, []byte(bearer), 0o600); err != nil {
		t.Fatal(err)
	}
	var listener *idleRigListener
	writes := &standInWrites{}
	r, client := newAttestationRigOn(t, workflowNATS(t), func(r *tasksRig) {
		listener = startIdleRigListenerOn(t, r.cfg.NatsURLs[0], "outside-merge", socket, port, "ENVOY_WEBHOOKS=github",
			"ENVOY_GITHUB_WEBHOOK_SECRET="+findingWebhookSecret, "ENVOY_REVIEWER_APP_ID=1", "ENVOY_API_TOKEN="+bearer,
			"ENVOY_OIDC_ISSUER="+issuer, "ENVOY_OIDC_AUDIENCE="+outsideMergeAudience,
			"ENVOY_OIDC_ACCOUNTS="+outsideMergeDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL="+outsideMergeDispatchPrincipal)
		listener.bearer = bearer
		r.cfg.EnvoyURL, r.cfg.EnvoyTokenFile = listener.url, bearerFile
	}, writes.observe, fmt.Sprintf("ENVOY_URL=http://127.0.0.1:%d", port), "ENVOY_ACCOUNT_TOKEN_FILE="+identity)
	bus, err := nats.Connect(r.cfg.NatsURLs[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bus.Close)
	return r, client, listener, architectDeliveryInbox(t, listener, bus, r.worker(claim.RoleArchitect)), writes
}

type standInWrite struct {
	Authorization string
	Base          string `json:"base"`
	Head          string `json:"head"`
}

type standInWrites struct {
	mu     sync.Mutex
	merges []standInWrite
}

func (s *standInWrites) observe(req *http.Request) {
	if req.Method != http.MethodPost || req.URL.Path != "/repos/"+liveRepo+"/merges" {
		return
	}
	data, err := io.ReadAll(req.Body)
	req.Body = io.NopCloser(bytes.NewReader(data))
	write := standInWrite{Authorization: req.Header.Get("Authorization")}
	if err != nil || json.Unmarshal(data, &write) != nil {
		write.Head = "unreadable: " + string(data)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.merges = append(s.merges, write)
}

func (s *standInWrites) of(heads ...string) []standInWrite {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.merges), func(write standInWrite) bool { return !slices.Contains(heads, write.Head) })
}

func protectedWriteOfMergeTask(r *tasksRig, writes *standInWrites, merger attestationTask, branch, head string, number int, base string) (map[string]any, string) {
	t := r.t
	t.Helper()
	agent := string(merger.worker.token)
	pullPath := fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number)
	var open map[string]any
	r.hub(agent, http.MethodGet, pullPath, nil, http.StatusOK, &open)
	current, _ := open["head"].(map[string]any)
	target, _ := open["base"].(map[string]any)
	if open["state"] != "open" || current["sha"] != head || target["ref"] != "main" ||
		merger.placement.Revision != head || merger.placement.PullRequest != number {
		t.Fatalf("F's merge task was granted %+v, but #%d reads state %v at head %v into %v, want open at F's head %s into main",
			merger.placement, number, open["state"], current["sha"], target["ref"], head)
	}
	if earlier := writes.of(head, branch); len(earlier) != 0 {
		t.Fatalf("F's head %s was written to the protected base before its merge task wrote it: %+v", head, earlier)
	}
	route := pinnedPullMergeRoute(r)
	path := fmt.Sprintf("/repos/%s/pulls/%d/merge", liveRepo, number)
	if status, answer := pinnedMerge(r, route, agent, path, base); status != http.StatusConflict || r.repo.Head(t, "main") != base ||
		len(writes.of(head, branch)) != 0 {
		t.Fatalf("a merge of #%d pinned to %s, not F's head %s, answered %d %s and left main at %s, not the gate's base %s, with writes %+v, want 409 and no write",
			number, base, head, status, answer, r.repo.Head(t, "main"), base, writes.of(head, branch))
	}
	status, answer := pinnedMerge(r, route, agent, path, head)
	var written struct {
		SHA    string `json:"sha"`
		Merged bool   `json:"merged"`
	}
	if status != http.StatusOK || json.Unmarshal(answer, &written) != nil || !written.Merged || written.SHA == "" {
		t.Fatalf("F's merge task's merge of #%d pinned to F's head %s = %d %s, want 200 merged", number, head, status, answer)
	}
	var protected struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	r.hub(agent, http.MethodGet, "/repos/"+liveRepo+"/git/ref/heads/main", nil, http.StatusOK, &protected)
	parents, err := r.git.Try(r.repo.Dir(), "git", "rev-list", "--parents", "-n", "1", "--end-of-options", written.SHA)
	requests := writes.of(head, branch)
	want := standInWrite{Authorization: "Bearer agent-of-" + agent, Base: "main", Head: head}
	if err != nil || protected.Object.SHA != written.SHA || !slices.Equal(strings.Fields(parents), []string{written.SHA, base, head}) ||
		len(requests) != 1 || requests[0] != want {
		t.Fatalf("F's merge task's protected write of %s does not form one trace: merge %s with parents %q, want first parent the gate's base %s and second parent F's head; protected main reads %s, requests %+v, want %+v (%v)",
			head, written.SHA, parents, base, protected.Object.SHA, requests, want, err)
	}
	return open, written.SHA
}

func pinnedPullMergeRoute(r *tasksRig) string {
	t := r.t
	forward := func(method, path, bearer string, body, into any) (int, []byte, error) {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		request, err := http.NewRequest(method, r.githubURL+path, bytes.NewReader(encoded))
		if err != nil {
			return 0, nil, err
		}
		request.Header.Set("Authorization", bearer)
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return 0, nil, err
		}
		defer response.Body.Close()
		answer, err := io.ReadAll(response.Body)
		if err == nil && into != nil && response.StatusCode < 300 {
			err = json.Unmarshal(answer, into)
		}
		return response.StatusCode, answer, err
	}
	answer := func(w http.ResponseWriter, status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	routes := http.NewServeMux()
	routes.HandleFunc("PUT /repos/"+liveRepo+"/pulls/{number}/merge", func(w http.ResponseWriter, req *http.Request) {
		number, err := strconv.Atoi(req.PathValue("number"))
		var pinned struct {
			SHA string `json:"sha"`
		}
		if err != nil || json.NewDecoder(req.Body).Decode(&pinned) != nil || pinned.SHA == "" {
			answer(w, http.StatusUnprocessableEntity, map[string]string{"message": "Validation Failed"})
			return
		}
		bearer, pullPath := req.Header.Get("Authorization"), fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number)
		var pull struct {
			State string `json:"state"`
			Head  struct {
				SHA string `json:"sha"`
			} `json:"head"`
			Base struct {
				Ref string `json:"ref"`
			} `json:"base"`
		}
		if status, body, err := forward(http.MethodGet, pullPath, bearer, nil, &pull); err != nil || status != http.StatusOK {
			answer(w, cmp.Or(status, http.StatusBadGateway), map[string]string{"message": string(body)})
			return
		}
		switch {
		case pull.State != "open":
			answer(w, http.StatusMethodNotAllowed, map[string]string{"message": "Pull Request is not mergeable"})
			return
		case pull.Head.SHA != pinned.SHA:
			answer(w, http.StatusConflict, map[string]string{"message": "Head branch was modified. Review and try the merge again."})
			return
		}
		var merge struct {
			SHA string `json:"sha"`
		}
		status, body, err := forward(http.MethodPost, "/repos/"+liveRepo+"/merges", bearer, map[string]string{
			"base": pull.Base.Ref, "head": pinned.SHA, "commit_message": fmt.Sprintf("Merge pull request #%d", number),
		}, &merge)
		if err != nil || status != http.StatusCreated || merge.SHA == "" {
			t.Errorf("the pinned merge of #%d could not write its base: %d %s (%v)", number, status, body, err)
			answer(w, http.StatusBadGateway, map[string]string{"message": string(body)})
			return
		}
		if status, body, err := forward(http.MethodPatch, pullPath, bearer, map[string]string{"state": "closed"}, nil); err != nil || status != http.StatusOK {
			t.Errorf("the pinned merge of #%d could not close it: %d %s (%v)", number, status, body, err)
			answer(w, http.StatusBadGateway, map[string]string{"message": string(body)})
			return
		}
		r.githubMu.Lock()
		r.merged[number] = merge.SHA
		r.githubMu.Unlock()
		answer(w, http.StatusOK, map[string]any{"sha": merge.SHA, "merged": true, "message": "Pull Request successfully merged"})
	})
	server := httptest.NewServer(routes)
	t.Cleanup(server.Close)
	return server.URL
}

func pinnedMerge(r *tasksRig, route, agent, path, head string) (int, []byte) {
	t := r.t
	t.Helper()
	body, err := json.Marshal(map[string]string{"sha": head, "merge_method": "merge"})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPut, route+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer agent-of-"+agent)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, answer
}

func slotGranted(view dispatch.WorkflowSnapshot, id string) bool {
	i := slices.IndexFunc(view.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == id })
	return i >= 0 && (view.Tasks[i].Ready || view.Tasks[i].Attempt != "")
}

func dispatchLaunches(view dispatch.WorkflowSnapshot) int {
	n := 0
	for _, attempt := range view.Attempts {
		n += len(attempt.Launches)
	}
	return n
}

func requireProtectedPull(t *testing.T, view dispatch.WorkflowSnapshot, number int, head, merge, who string) {
	t.Helper()
	i := slices.IndexFunc(view.PullRequests, func(p dispatch.WorkflowPull) bool {
		return p.Number == number && strings.EqualFold(p.Repository, liveRepo)
	})
	if i < 0 || view.PullRequests[i].Head != head || view.PullRequests[i].Merge != merge || view.PullRequests[i].State != "merged" ||
		view.PullRequests[i].Base != "main" || !view.PullRequests[i].Protected {
		t.Fatalf("Dispatch did not qualify %s as the protected merge of #%d at head %s into main at %s: %+v", who, number, head, merge, view.PullRequests)
	}
}

func grantSequence(t *testing.T, provider *pgx.Conn, issue, attempt string) int64 {
	t.Helper()
	var seq int64
	if err := provider.QueryRow(t.Context(), `select (task->>'team_seq')::bigint from workflow_task_attempts
		where issue_key = $1 and id = $2::uuid`, issue, attempt).Scan(&seq); err != nil {
		t.Fatalf("read the stored grant sequence of attempt %s: %v", attempt, err)
	}
	return seq
}

var receivedFixesDefect = regexp.MustCompile("fixes_defect is `([0-9a-fA-F-]{36})`")

func receivedDefectReference(t *testing.T, text string) string {
	t.Helper()
	match := receivedFixesDefect.FindStringSubmatch(text)
	if match == nil {
		t.Fatalf("the architect's received defect notice names no fixes_defect reference: %q", text)
	}
	return match[1]
}

func architectDeliveryInbox(t *testing.T, listener *idleRigListener, bus *nats.Conn, architect *stepClaimant) <-chan idleRigEnvelope {
	t.Helper()
	session := architect.session
	messages := make(chan idleRigEnvelope, 128)
	sub, err := bus.Subscribe(idleRigDeliverSubjectPrefix+session, func(msg *nats.Msg) {
		if msg.Header.Get(idleRigProbeHeader) != "1" {
			var envelope idleRigEnvelope
			if err := json.Unmarshal(msg.Data, &envelope); err != nil {
				t.Errorf("decode the Envoy relay of %s: %v", session, err)
				return
			}
			messages <- envelope
		}
		_ = msg.Respond([]byte(idleRigRelayDone))
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := bus.Flush(); err != nil {
		t.Fatal(err)
	}
	for _, call := range []struct {
		path string
		body map[string]any
	}{
		{"/v1/interests/subscribe", map[string]any{"session_id": session, "topics": []string{}, "self_subscribed": true,
			"capabilities": []string{"aside", "steer"},
			"delivery":     map[string]any{"consumer": true, "epoch": fmt.Sprint(architect.r.d.claim(architect.token).Generation)}}},
		{"/v1/roles/set", map[string]any{"session_id": session, "role": string(architect.token)}},
	} {
		if status, answer := listener.call(call.path, call.body); status != http.StatusOK {
			t.Fatalf("%s of %s = %d %s", call.path, session, status, answer)
		}
	}
	return messages
}

func relayedBody(t *testing.T, notice idleRigEnvelope, issue, session string) string {
	t.Helper()
	var relayed struct {
		Event struct {
			Type     string `json:"type"`
			IssueKey string `json:"issue_key"`
			Payload  struct {
				Body string `json:"body"`
			} `json:"payload"`
		} `json:"event"`
		Delivery struct {
			Mode   string `json:"mode"`
			Target string `json:"target"`
		} `json:"delivery"`
	}
	if err := json.Unmarshal([]byte(notice.text()), &relayed); err != nil || relayed.Event.Type != "comment.created" ||
		relayed.Event.IssueKey != issue || relayed.Delivery.Mode != "aside" || relayed.Delivery.Target != "session:"+session {
		t.Fatalf("the architect's session received %q, want an aside delivery of a comment on %s to %s (%v)",
			notice.text(), issue, session, err)
	}
	return relayed.Event.Payload.Body
}

func collectDefectNotices(t *testing.T, inbox <-chan idleRigEnvelope, receipt string, want int) []idleRigEnvelope {
	t.Helper()
	deadline := time.NewTimer(outsideMergeNotices)
	defer deadline.Stop()
	var notices []idleRigEnvelope
	for len(notices) < want {
		select {
		case envelope := <-inbox:
			if strings.Contains(envelope.text(), receipt) {
				if envelope.EventID == "" {
					t.Fatalf("the Envoy relay of defect report %s has no event ID", receipt)
				}
				notices = append(notices, envelope)
			}
		case <-deadline.C:
			t.Fatalf("the architect's session received %d Envoy relays naming defect report %s within %s, want %d", len(notices), receipt, outsideMergeNotices, want)
		}
	}
	return notices
}

func requireNoFurtherDefectNotice(t *testing.T, inbox <-chan idleRigEnvelope, receipt, stage string) {
	t.Helper()
	quiet := time.NewTimer(outsideMergeQuiet)
	defer quiet.Stop()
	for {
		select {
		case envelope := <-inbox:
			if strings.Contains(envelope.text(), receipt) {
				t.Fatalf("the architect's session received another Envoy relay naming defect report %s %s: %q", receipt, stage, envelope.text())
			}
		case <-quiet.C:
			return
		}
	}
}

func awaitStoredDecision(r *tasksRig, db *pgx.Conn, receipt string, serial int64, what string) {
	t := r.t
	t.Helper()
	var decision string
	var stored int64
	var err error
	if !testwait.Holds(outsideMergeSettle, testwait.Poll, func() bool {
		err = db.QueryRow(t.Context(), `select coalesce(task_decision, ''), coalesce(check_serial, 0) from workflow_run_reports
			where issue_key = $1 and id = $2`, r.key, receipt).Scan(&decision, &stored)
		return err == nil && stored == serial && decision != "" && decision != "waiting"
	}) {
		t.Fatalf("Dispatch stored no decision on %s %s at the published check serial %d within %s: it holds decision %q at serial %d (%v)",
			what, receipt, serial, outsideMergeSettle, decision, stored, err)
	}
}

type durableDefectNotice struct {
	Comment string
	Target  string
	Attempt int64
	Body    string
	Type    string
	Mode    string
	State   string
}

func requireDurableDefectNotices(r *tasksRig, db *pgx.Conn, receipt, session string, relayed []string, stage string) {
	t := r.t
	t.Helper()
	rows, err := db.Query(t.Context(), `
		select c.id::text, i.target, i.attempt, c.body, event.type, i.delivery, i.state
		from delivery_intents i
		join comments c on c.id = i.post_id
		join comment_mentions m on m.comment_id = c.id and m.target = i.target
		join events event on event.id = i.event_id and event.issue_key = c.issue_key and event.payload->>'id' = c.id::text
		where c.issue_key = $1 and i.post_kind = 'comment' and strpos(c.body, $2) > 0
		order by event.seq, i.attempt`, r.key, receipt)
	if err != nil {
		t.Fatalf("read Dispatch's durable notices naming defect report %s %s: %v", receipt, stage, err)
	}
	intents, err := pgx.CollectRows(rows, pgx.RowToStructByPos[durableDefectNotice])
	if err != nil {
		t.Fatalf("read Dispatch's durable notices naming defect report %s %s: %v", receipt, stage, err)
	}
	posts := map[string]string{}
	for _, intent := range intents {
		if intent.Target != "session:"+session || intent.Type != "comment.created" || intent.Mode != "aside" {
			t.Fatalf("Dispatch recorded a notice of defect report %s %s that is not an aside comment to the architect's session %s: %+v",
				receipt, stage, session, intent)
		}
		posts[intent.Comment] = intent.Body
	}
	bodies := slices.Sorted(maps.Values(posts))
	want := slices.Sorted(slices.Values(relayed))
	if !slices.Equal(bodies, want) {
		t.Fatalf("Dispatch recorded %d durable notices of defect report %s for the architect's session %s %s, want the %d the session received through Envoy: intents %+v, received %q",
			len(posts), receipt, session, stage, len(want), intents, relayed)
	}
}

func relayedPlanRefusals(r *tasksRig) []string {
	var refusals []string
	for line := range strings.Lines(r.logs.String()) {
		var entry struct {
			Msg   string `json:"msg"`
			Issue string `json:"issue"`
			Error string `json:"error"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(line)), &entry) == nil && entry.Msg == "api: Dispatch did not select the task plan" && entry.Issue == r.key {
			refusals = append(refusals, entry.Error)
		}
	}
	return refusals
}

func launchIdentities(launches []dispatch.WorkflowLaunch) []string {
	identities := make([]string, len(launches))
	for i, launch := range launches {
		identities[i] = fmt.Sprintf("%d/%s", launch.Number, launch.Session)
	}
	return identities
}

func requireOutsideMergeKStays(r *tasksRig, view dispatch.WorkflowSnapshot, k attestationTask, starts int, launches []string, stage string) {
	t := r.t
	t.Helper()
	slot, kept := typedPlanSlot(t, view, "k"), attestationAttempt(t, view, k.start.Run)
	if slot.Attempt != k.start.Run || slot.Ready || slot.LaunchReady || len(taskAttempts(view, "k")) != 1 || !kept.Delivered ||
		len(view.FailureRounds) != 0 {
		t.Fatalf("K returned or started again %s: slot %+v, %d attempts of K, delivered %t, rounds %+v",
			stage, slot, len(taskAttempts(view, "k")), kept.Delivered, view.FailureRounds)
	}
	if got := launchesOfToken(r.rt, k.worker.token); got != starts || !slices.Equal(launchIdentities(kept.Launches), launches) {
		t.Fatalf("K's launch history changed %s: %d runtime starts, want %d; Dispatch launches %v, want %v",
			stage, got, starts, launchIdentities(kept.Launches), launches)
	}
}

func requireOneMergeTaskForF(t *testing.T, view dispatch.WorkflowSnapshot) {
	t.Helper()
	kKey, fKey := typedPlanSlot(t, view, "k").Key, typedPlanSlot(t, view, "f").Key
	var forF, forK, all int
	for _, slot := range view.Tasks {
		if slot.Role != string(claim.RoleMerger) {
			continue
		}
		all++
		if slot.Serves != nil && *slot.Serves == fKey {
			forF++
		}
		if slot.Serves != nil && *slot.Serves == kKey {
			forK++
		}
	}
	if forF != 1 || forK != 0 || all != 1 {
		t.Fatalf("the workflow holds %d merge tasks, %d for F and %d for K, want exactly one for F and none for K: %+v", all, forF, forK, view.Tasks)
	}
}

func requireNextChangeFixes(t *testing.T, view dispatch.WorkflowSnapshot, artifact, receipt, stage string) {
	t.Helper()
	if view.Plan == nil || view.Plan.ArtifactID == nil || *view.Plan.ArtifactID != artifact || view.Plan.Version == nil || *view.Plan.Version != 2 {
		t.Fatalf("the selected plan %s is not version 2 of %s: %+v", stage, artifact, view.Plan)
	}
	i := slices.IndexFunc(view.Plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == "fix" })
	if i < 0 || view.Plan.Tasks[i].FixesDefect != receipt {
		t.Fatalf("the selected plan %s does not fix K's defect report %s: %+v", stage, receipt, view.Plan.Tasks)
	}
}

func requireFixHeld(r *tasksRig, client *dispatch.HTTPClient, implementers int, defect dispatch.WorkflowDefect, stage string) {
	t := r.t
	t.Helper()
	view := readTypedPlan(t, client, r.key)
	slot := typedPlanSlot(t, view, "fix")
	if slot.Ready || slot.LaunchReady || slot.Attempt != "" || len(taskAttempts(view, "fix")) != 0 {
		t.Fatalf("the next change's fix started %s: slot %+v, attempts %+v", stage, slot, taskAttempts(view, "fix"))
	}
	if !slices.Equal(view.Defects, []dispatch.WorkflowDefect{defect}) {
		t.Fatalf("the defects %s are %+v, want only %+v", stage, view.Defects, defect)
	}
	owner := attestationAttempt(t, view, typedPlanSlot(t, view, "k").Attempt)
	_, err := client.TakeTask(t.Context(), r.key, slot.Key, dispatch.TaskTake{
		TeamRun: owner.TeamRun, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision,
	})
	var refused *dispatch.Error
	if !errors.As(err, &refused) || refused.Status != http.StatusConflict || refused.Code != "RUN_REPORT_CONFLICT" {
		t.Fatalf("a take of the next change's fix %s answered %v, want HTTP 409 RUN_REPORT_CONFLICT", stage, err)
	}
	after := readTypedPlan(t, client, r.key)
	if again := typedPlanSlot(t, after, "fix"); again.Attempt != "" || len(taskAttempts(after, "fix")) != 0 ||
		taskRoleRuntimeStarts(r, claim.RoleImplementer) != implementers {
		t.Fatalf("the refused take of the fix %s left slot %+v, attempts %+v and %d implementer starts, want none beyond %d",
			stage, again, taskAttempts(after, "fix"), taskRoleRuntimeStarts(r, claim.RoleImplementer), implementers)
	}
}

func mergeThroughRepositoryWebhook(r *tasksRig, listener *idleRigListener, branch, head string, number int) (string, int64) {
	r.t.Helper()
	var pull map[string]any
	r.hub("merge", http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number), nil, http.StatusOK, &pull)
	merged := mergeAttestationInput(r, "main", branch)
	r.hub("merge", http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number), map[string]string{"state": "closed"}, http.StatusOK, nil)
	r.githubMu.Lock()
	r.merged[number] = merged
	r.githubMu.Unlock()
	return merged, finalizeMergedPull(r, listener, pull, head, number, merged)
}

func finalizeMergedPull(r *tasksRig, listener *idleRigListener, pull map[string]any, head string, number int, merged string) int64 {
	t := r.t
	t.Helper()
	pullPath := fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number)
	var readback map[string]any
	r.hub("merge", http.MethodGet, pullPath, nil, http.StatusOK, &readback)
	if current, _ := readback["head"].(map[string]any); readback["state"] != "closed" || readback["merged"] != true ||
		readback["merge_commit_sha"] != merged || current["sha"] != head {
		t.Fatalf("the repository reads #%d back as %+v, want closed and merged at %s from head %s", number, readback, merged, head)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	pull["state"], pull["merged"], pull["merge_commit_sha"] = "closed", true, merged
	pull["merged_at"], pull["closed_at"], pull["updated_at"] = now, now, now
	pull["user"] = map[string]any{"login": "fixture-worker", "type": "User"}
	payload, err := json.Marshal(map[string]any{
		"action": "closed", "number": number, "pull_request": pull,
		"repository": map[string]any{"id": attestationRepositoryID, "full_name": liveRepo,
			"name": "widgets", "default_branch": "main", "owner": map[string]string{"login": "acme"}},
		"installation": map[string]int{"id": 77}, "sender": map[string]string{"login": "fixture-worker", "type": "User"},
	})
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(findingWebhookSecret))
	mac.Write(payload)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, listener.url+"/webhook/github", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", "pull_request")
	request.Header.Set("X-GitHub-Delivery", fmt.Sprintf("merge-%s-%d", r.key, number))
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("Envoy webhook of merged %s#%d = %d %s", liveRepo, number, response.StatusCode, body)
	}
	var finalized int64
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, fmt.Sprintf("Dispatch to record the protected merge of #%d from the webhook", number), func() bool {
		for _, event := range scratchEventsOf(t, r.dispatch.base, r.key) {
			if event.Type != "pull_request.finalized" {
				continue
			}
			var final struct {
				Repository string `json:"repository"`
				Number     int    `json:"number"`
				Head       string `json:"head"`
				Base       string `json:"base"`
				Merge      string `json:"merge"`
				Protected  bool   `json:"protected"`
			}
			if err := json.Unmarshal(event.Payload, &final); err != nil {
				t.Fatal(err)
			}
			if final.Number == number {
				if !strings.EqualFold(final.Repository, liveRepo) || final.Head != head || final.Base != "main" || final.Merge != merged || !final.Protected {
					t.Fatalf("Dispatch finalized #%d as %s, want %s at head %s merged into protected main at %s", number, event.Payload, liveRepo, head, merged)
				}
				finalized = event.Seq
				return true
			}
		}
		return false
	})
	return finalized
}

const (
	outsideMergeDispatchPrincipal = "system:serviceaccount:dispatch:outside-merge"
	outsideMergeAudience          = "outside-merge-listener"
	outsideMergeSettle            = 10 * time.Second
	outsideMergeNotices           = 20 * time.Second
	outsideMergeQuiet             = 2 * time.Second
	outsideMergeGateWait          = 30 * time.Second
)

func outsideMergeDispatchIdentity(t *testing.T) (string, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": server.URL, "jwks_uri": server.URL + "/keys",
			"id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"kty": "RSA", "use": "sig", "kid": "outside-merge",
			"alg": "RS256", "n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())}}})
	})
	encode := func(value any) string {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(data)
	}
	now := time.Now()
	unsigned := encode(map[string]string{"alg": "RS256", "kid": "outside-merge", "typ": "JWT"}) + "." +
		encode(map[string]any{"iss": server.URL, "sub": outsideMergeDispatchPrincipal, "aud": outsideMergeAudience,
			"iat": now.Unix(), "exp": now.Add(time.Hour).Unix()})
	digest := sha256.Sum256([]byte(unsigned))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "dispatch-identity")
	if err := os.WriteFile(path, []byte(unsigned+"."+base64.RawURLEncoding.EncodeToString(signature)), 0o600); err != nil {
		t.Fatal(err)
	}
	return server.URL, path
}
