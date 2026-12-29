//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const nativeJoinedProof = "joined-content"
const nativeJoinedBoundEnv = "LEGION_E2E_COMPOSED_NATIVE_JOINED_BASELINE_BOUND"

// The isolated PostgreSQL, broker and NATS servers are owned by each case.
//
//nolint:paralleltest
func TestNativeJoinedOutageTesterFirst(t *testing.T) {
	runNativeJoinedOutage(t, "tester-first", false, false)
}

//nolint:paralleltest // Each case owns its isolated services and evidence.
func TestNativeJoinedOutageReviewerFirst(t *testing.T) {
	runNativeJoinedOutage(t, "reviewer-first", false, false)
}

//nolint:paralleltest // Each case owns its isolated services and evidence.
func TestNativeJoinedOutageRejectsUnattestedTarget(t *testing.T) {
	runNativeJoinedOutage(t, "j-only", true, false)
}

//nolint:paralleltest // This control owns the worker process it stops and its isolated daemon.
func TestNativeJoinedOutageRestartsAnExitedWorker(t *testing.T) {
	runNativeJoinedOutage(t, "tester-first-exited", false, true)
}

type nativeJoinedOutage struct {
	*composedOutside
	key      string
	listener *statesListener
	pull     composedPull
	bound    map[string]composedPull
	starts   []composedWorkerStart
	receipts []report.Receipt
}

func runNativeJoinedOutage(t *testing.T, order string, jOnly, exited bool) {
	t.Helper()
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	const a = "a"
	const b = "b"
	const j = "j"
	const tester = "t"
	const reviewer = "r"
	f := newNativeJoinedOutage(t, order)
	headA := f.gitHome.Commit(t, "native-a", map[string]string{"a.txt": "the failing A\n"}, "Produce independent A")
	headB := f.gitHome.Commit(t, "native-b", map[string]string{"b.txt": "the independent B\n"}, "Produce independent B")
	joinedBranch := claim.IssueBranch(f.key)
	f.branchAt(joinedBranch, headA)
	joinedHead := f.mergeInput(joinedBranch, "native-b", headB)
	f.requireTree(joinedHead, "the failing A\n")
	if headA == headB || joinedHead == headA || joinedHead == headB {
		t.Fatalf("seed: inputs must have distinct heads from each other and J: A=%s B=%s J=%s", headA, headB, joinedHead)
	}
	f.pull = f.openPull(joinedBranch, joinedHead)
	// The immutable carrier picks an attested input by UUID order when no pull is bound.
	// Give each checker a distinct provider identity at the same J object for the red run.
	baselineBound := !jOnly && os.Getenv(nativeJoinedBoundEnv) == "1"
	if baselineBound {
		for _, id := range []string{tester, reviewer} {
			branch := "native-joined-" + id
			f.branchAt(branch, joinedHead)
			f.bound[id] = f.openPull(branch, joinedHead)
		}
	}
	t.Logf("seed: case %s uses %d provider pulls at J=%s (explicit baseline checker bindings: %t)",
		order, len(f.bound)+1, joinedHead, baselineBound)
	f.awaitCapturedPulls(f.pull, f.bound)
	f.selectPlan(order, jOnly)
	f.awaitPulls(f.pull, f.bound)
	if !jOnly {
		f.recordCheck(joinedHead, "fail")
	}

	workerA := f.start(a, "")
	workerB := f.start(b, "")
	firstA := f.submitInput(workerA, composedWorkerReportInput{
		Facts:         report.Facts{Summary: "A changed independently", Commit: headA, Body: `{}`},
		AwaitNextTask: !jOnly, ReconnectBeforeNextTask: !jOnly,
	})
	firstB := f.submit(workerB, report.Facts{Summary: "B changed independently", Commit: headB, Body: `{}`}, false)
	workerJ := f.start(j, "")
	f.requireInputs(f.read("initial-join-inputs"), workerJ, false, firstA.Run, firstB.Run)
	firstJ := f.submitInput(workerJ, composedWorkerReportInput{
		Facts:         report.Facts{Summary: "Joined A and B", Commit: joinedHead, Body: `{}`, PullRequest: f.pull.result()},
		AwaitNextTask: !jOnly, ReconnectBeforeNextTask: !jOnly,
	})
	workerR := f.start(reviewer, "")
	if jOnly {
		f.requireChecker(f.read("j-only-confirmed"), workerR, joinedHead, firstJ.Run)
		f.rejectNamesA(workerR, workerA, joinedHead)
		return
	}
	workerT := f.start(tester, "")
	initial := f.read("seed-both-checks-confirmed")
	f.requireChecker(initial, workerT, joinedHead, firstA.Run, firstB.Run, firstJ.Run)
	f.requireChecker(initial, workerR, joinedHead, firstA.Run, firstB.Run, firstJ.Run)
	f.requireAttempts(initial, workerA, workerB, workerJ, workerT, workerR)
	f.t.Logf("seed: confirmed A=%s B=%s J=%s T=%s R=%s at joined head %s", firstA.Run, firstB.Run, firstJ.Run, workerT.start.Attempt, workerR.start.Attempt, joinedHead)

	testFacts := report.Facts{Summary: "T reproduced the A failure", Commit: joinedHead, FailedTasks: []string{a}, Body: `{"finding":"T reproduced the missing A case"}`}
	reviewFacts := report.Facts{Summary: "R independently found the A defect", Commit: joinedHead, Verdict: "fail", FailedTasks: []string{a}, Body: `{"finding":"R inspected the faulty A path"}`}
	first, last, firstFacts, lastFacts := workerT, workerR, testFacts, reviewFacts
	if order == "reviewer-first" {
		first, last, firstFacts, lastFacts = workerR, workerT, reviewFacts, testFacts
	}
	one := f.submitInput(first, composedWorkerReportInput{
		Facts: firstFacts, AwaitNextTask: true, ReconnectBeforeNextTask: true,
	})
	held := f.read("one-report-held")
	f.requireAttempts(held, workerA, workerB, workerJ, workerT, workerR)
	f.requireFailure(held, first, one, first.start.Attempt == workerT.start.Attempt)
	if candidate := nativeJoinedAttempt(t, held, last.start.Attempt); candidate.Report != nil {
		t.Fatalf("behavior: the held peer has a report before submission: %+v", candidate.Report)
	}
	f.requireRound(held, firstA.Run, workerT.start.Attempt, workerR.start.Attempt, one.ID)
	t.Logf("behavior: first failure receipt %s settled with both checks in the fixed group and A still %s", one.ID, firstA.Run)

	var firstWakes []nativeJoinedWake
	if !baselineBound {
		firstWakes = f.wakeCopies(f.reportWake(one))
	}
	f.home.d.stop()
	bothMark := f.proxy.count()
	two := f.submitInput(last, composedWorkerReportInput{
		Facts: lastFacts, ExpectClosedStream: true, AwaitNextTask: true, ReconnectBeforeNextTask: true,
	})
	down := f.read("daemon-down-both-receipts")
	f.requireFailure(down, first, one, first.start.Attempt == workerT.start.Attempt)
	f.requireFailure(down, last, two, last.start.Attempt == workerT.start.Attempt)
	if nativeJoinedTakeSeen(f.proxy.landedSince(bothMark), f.key, nativeJoinedSlot(t, initial, a).Key) {
		t.Fatal("behavior: the stopped daemon issued a take while accepting the second report")
	}
	if got := nativeJoinedSlot(t, down, a).Attempt; got != firstA.Run {
		t.Fatalf("behavior: Dispatch created A's replacement before daemon restart: original=%s current=%s reports=%s,%s", firstA.Run, got, one.ID, two.ID)
	}
	f.requireAttempts(down, workerA, workerB, workerJ, workerT, workerR)
	f.requireRound(down, firstA.Run, workerT.start.Attempt, workerR.start.Attempt, one.ID, two.ID)
	t.Logf("behavior: both authored failures %s and %s survived the outage with original A and B", one.ID, two.ID)
	replay := f.loseRetryAnswer(nativeJoinedSlot(t, down, a).Key)
	withheld := f.withholdReportWakes(firstWakes, two)
	if exited {
		f.exitOriginalWorker(workerA.start)
	}

	// Between the mark and the observed take only the daemon contacts Dispatch.
	// Its normal boot gets the current structured facts with no return supplied by this driver.
	bootMark := f.proxy.count()
	f.home.restart()
	workflowRoute := "/api/v2/issues/" + f.key + "/workflow"
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "behavior: startup read did not cause A's take", func() bool {
		requests := f.proxy.landedSince(bootMark)
		read := slices.IndexFunc(requests, func(r proxyRecord) bool {
			return r.Method == http.MethodGet && r.Route == workflowRoute && r.Status == http.StatusOK
		})
		return read >= 0 && nativeJoinedTakeSeen(requests[read+1:], f.key, nativeJoinedSlot(t, initial, a).Key)
	})
	composedCapture(t, f.name+"-startup-reads-and-take.json", f.proxy.landedSince(bootMark))
	replacement := f.requireRetryReplay(replay, down.FailureRounds[0].ID, firstA.Run, firstB.Run, one.ID, two.ID)
	var newA composedWorker
	if exited {
		newA = f.startAfterWorkerExit(workerA.start, replacement, bootMark)
	} else {
		newA = f.startReplacement(workerA, replacement, bootMark)
	}
	f.requireReplacement(f.read("replacement-started"), newA.start.Attempt, firstA.Run, firstB.Run, one.ID, two.ID)
	t.Logf("behavior: startup took A from %s to %s with both findings and unchanged B %s after withholding Dispatch events %v",
		firstA.Run, newA.start.Attempt, firstB.Run, withheld)
	last = f.reconnectWorker(last)
	if got := last.readWithin(t, 30*time.Second).TurnEndAck; got != 1 {
		t.Fatalf("the restarted daemon did not acknowledge the offline checker's original turn end: got %d, want 1", got)
	}
	composedCapture(t, f.name+"-offline-checker-turn-end.json", map[string]any{"start": last.start, "acknowledged_turn_end": 1})
	if last.start.Attempt == workerT.start.Attempt {
		workerT = last
	} else {
		workerR = last
	}

	fixedA := f.gitHome.Commit(t, "native-a", map[string]string{"a.txt": "the repaired A\n"}, "Repair A")
	fixedHead := f.mergeInput(joinedBranch, "native-a", fixedA)
	f.requireTree(fixedHead, "the repaired A\n")
	f.pull = f.refreshPull(f.pull, fixedHead)
	f.awaitPulls(f.pull, nil)
	f.recordCheck(fixedHead, "pass")
	secondA := f.submit(newA, report.Facts{Summary: "Repaired only A", Commit: fixedA, Body: `{}`}, false)
	newJ := f.start(j, firstJ.Run, workerJ)
	f.requireInputs(f.read("fresh-join-inputs"), newJ, false, secondA.Run, firstB.Run)
	secondJ := f.submit(newJ, report.Facts{Summary: "Joined repaired A and original B", Commit: fixedHead, Body: `{}`, PullRequest: f.pull.result()}, false)
	previous := map[string]composedWorker{tester: workerT, reviewer: workerR}
	freshWorkers := make(map[string]composedWorker, len(previous))
	for len(previous) > 0 {
		worker := f.startMatching("either fresh attester", func(slot dispatch.WorkflowTaskSlot) bool {
			old, remains := previous[slot.ID]
			return remains && slot.Attempt != old.start.Attempt
		}, previous[tester], previous[reviewer])
		state := f.read("fresh-check-confirmed-" + worker.start.Attempt)
		id := tester
		if worker.start.Task == nativeJoinedSlot(t, state, reviewer).Key {
			id = reviewer
		}
		freshWorkers[id] = worker
		delete(previous, id)
	}
	fresh := f.read("both-fresh-checks-confirmed")
	newT, newR := freshWorkers[tester], freshWorkers[reviewer]
	f.requireChecker(fresh, newT, fixedHead, secondA.Run, firstB.Run, secondJ.Run)
	f.requireChecker(fresh, newR, fixedHead, secondA.Run, firstB.Run, secondJ.Run)
	passT := f.submit(newT, report.Facts{Summary: "The joined check passes on repaired A", Commit: fixedHead, Body: `{}`}, false)
	passR := f.submit(newR, report.Facts{Summary: "The repaired joined head passes review", Commit: fixedHead, Verdict: "pass", Body: `{}`}, false)
	f.requirePass(f.read("fresh-checks-settled"), passT, passR)
	merger := f.startGenerated(claim.RoleMerger)
	retroGrant := f.waitForHeldRetro(secondJ.Run, passT.Run, passR.Run)
	// GitHub reports merged_at at second precision. The recorded approval must
	// predate the entire reported second for Dispatch to credit the merge.
	observedApproval := time.Now().Truncate(time.Second)
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		return time.Now().Truncate(time.Second).After(observedApproval)
	}) {
		t.Fatal("the simulated provider's merge clock did not advance past the observed approval")
	}
	final := f.landDeliveryPull(f.listener, "merged-repaired-join", f.pull, true)
	f.requireTree(final.Merge, "the repaired A\n")
	var landed dispatch.WorkflowSnapshot
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		landed = f.snapshot()
		joined := nativeJoinedAttempt(t, landed, secondJ.Run)
		return joined.Delivered && joined.Report != nil && joined.Report.ID == secondJ.ID
	}) {
		composedCapture(t, f.name+"-joined-delivery-pending.json", landed)
		t.Fatalf("Dispatch did not verify joined receipt %s in finalized merge %s", secondJ.ID, final.Merge)
	}
	composedCapture(t, f.name+"-joined-delivery-confirmed.json", landed)
	pull := report.ResultPullRequest{Repository: final.Repository, Number: final.Number, MergeCommit: final.Merge}
	merged := f.submit(merger, report.Facts{
		Summary: "Delivered the exact repaired joined head", Commit: final.Head, PullRequest: &pull,
	}, false)
	if recorded := merged.PullRequest; merged.Commit != final.Head || recorded == nil ||
		recorded.Repository != pull.Repository || recorded.Number != pull.Number || recorded.MergeCommit != pull.MergeCommit {
		t.Fatalf("merger receipt %s must name the finalized pull %+v and head %s: %+v", merged.ID, pull, final.Head, merged)
	}
	retro := f.startMatching("held-retro", func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.Key == retroGrant.TaskKey && slot.Attempt == retroGrant.ID
	})
	start := retro.start
	if start.Attempt != retroGrant.ID || start.Launch != retroGrant.Launches[0].Number ||
		start.Session == "" || start.BindingID == "" || start.Delivery == "" {
		t.Fatalf("the first retro prompt did not use the held launch %s/%d: %+v",
			retroGrant.ID, retroGrant.Launches[0].Number, start)
	}
	f.requireInputs(f.read("held-retro-first-prompt"), retro, false, secondJ.Run, passT.Run, passR.Run)
	retrospective := f.submitInput(retro, composedWorkerReportInput{
		Facts: report.Facts{Summary: "Review the joined repair and both findings"}, Replay: true,
	})
	f.requireSingleRetroReceipt(retrospective)
	finalView := f.read("generated-roles-reported")
	f.requirePass(finalView, merged, retrospective)
	f.requireReplacement(finalView, newA.start.Attempt, firstA.Run, firstB.Run, one.ID, two.ID)
	f.finish(f.starts, f.receipts)
}

func (f *nativeJoinedOutage) waitForHeldRetro(joined, tester, reviewer string) dispatch.WorkflowAttempt {
	f.t.Helper()
	var view dispatch.WorkflowSnapshot
	var held dispatch.WorkflowAttempt
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		view = f.snapshot()
		for _, attempt := range view.Attempts {
			if !attempt.Current || !strings.HasPrefix(attempt.TaskKey, "generated/retro/") ||
				len(attempt.Launches) != 1 || attempt.Launches[0].Retired {
				continue
			}
			var inputs []string
			for _, input := range attempt.Inputs {
				if !input.Attests {
					inputs = append(inputs, input.Attempt)
				}
			}
			held = attempt
			return attempt.Report == nil && attempt.Launches[0].Session == "" &&
				!nativeJoinedAttempt(f.t, view, joined).Delivered && nativeJoinedIDs(inputs, joined, tester, reviewer)
		}
		return false
	}) {
		composedCapture(f.t, f.name+"-retro-hold-missing.json", view)
		f.t.Fatalf("before merge, no unbound retro held the exact joined attempt %s and checker attempts %s and %s",
			joined, tester, reviewer)
	}
	composedCapture(f.t, f.name+"-retro-held-before-merge.json", held)
	return held
}

func (f *nativeJoinedOutage) requireSingleRetroReceipt(receipt report.Receipt) {
	f.t.Helper()
	ctx := f.t.Context()
	conn, err := pgx.Connect(ctx, f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer conn.Close(ctx)
	var count int
	var id, session string
	if err := conn.QueryRow(ctx, `
		select count(*), coalesce(min(r.id::text), ''), coalesce(min(l.session), '')
		from workflow_run_reports r
		join workflow_run_launches l using (issue_key, run_id, launch)
		where r.issue_key = $1 and r.run_id = $2
	`, f.key, receipt.Run).Scan(&count, &id, &session); err != nil {
		f.t.Fatal(err)
	}
	if count != 1 || id != receipt.ID || session != receipt.Session {
		f.t.Fatalf("retro replay left %d receipts with ID %q and session %q, want one receipt %s for session %s",
			count, id, session, receipt.ID, receipt.Session)
	}
	composedCapture(f.t, f.name+"-retro-single-stored-receipt.json", map[string]any{
		"count": count, "receipt": id, "attempt": receipt.Run, "launch": receipt.Launch, "session": session,
	})
}

func newNativeJoinedOutage(t *testing.T, name string) *nativeJoinedOutage {
	t.Helper()
	reviews := new(githubReviews)
	f := newComposedOutsideWithGitHub(t, "native-joined-"+name, func(w http.ResponseWriter, r *http.Request) bool {
		return strings.HasPrefix(r.URL.Path, "/repos/"+composedSourceRepo+"/pulls/") && strings.HasSuffix(r.URL.Path, "/reviews") && reviews.serve(w, r)
	})
	issue := f.issue(f.home, "Native joined work outage", "backlog", "")
	listener := f.deliveryListener()
	f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(issue.Key), composedSourceRepo)
	f.home.boot()
	f.admitWithApprovedSpec(f.home, issue)
	verification := f.home.uploadDocument(issue.Key, "verification.md", ":::check{#"+nativeJoinedProof+` surface="api" negative_control="Submit A without the required case and require the check to fail."}`+"\nExercise A in the joined revision.\n:::\n")
	f.home.approve(verification)
	return &nativeJoinedOutage{composedOutside: f, key: issue.Key, listener: listener, bound: map[string]composedPull{}}
}

func (f *nativeJoinedOutage) selectPlan(order string, jOnly bool) {
	f.t.Helper()
	ref := func(id string) string { return "dispatch://" + f.key + "/artifact/plan-md#b-" + id }
	pull := func(p composedPull) string {
		if p.number == 0 {
			return ""
		}
		return fmt.Sprintf(` pull_request="https://github.com/%s/pull/%d"`, composedSourceRepo, p.number)
	}
	a := ":::plan_task{#a role=\"implementer\" agent=\"component-a\" merges=\"false\"}\nProduce A on its own revision.\n:::\n\n"
	b := ":::plan_task{#b role=\"implementer\" agent=\"component-b\" merges=\"false\"}\nProduce B on its own revision.\n:::\n\n"
	inputs := ref("a") + " " + ref("b")
	if order == "reviewer-first" {
		a, b = b, a
		inputs = ref("b") + " " + ref("a")
	}
	markdown := a + b + fmt.Sprintf(":::plan_task{#j role=\"joiner\" agent=\"joined-work\" merges=\"true\" needs=%q%s}\nJoin both reported inputs.\n:::\n\n", inputs, pull(f.pull))
	checks := inputs + " " + ref("j")
	if jOnly {
		checks = ref("j")
	} else {
		markdown += fmt.Sprintf(":::plan_task{#t role=\"tester\" needs=%q attests=%q%s}\nTest both components on J.\n:::\n\n", ref("j"), checks, pull(f.bound["t"]))
	}
	markdown += fmt.Sprintf(":::plan_task{#r role=\"reviewer\" needs=%q attests=%q%s}\nReview the stated inputs on J.\n:::\n", ref("j"), checks, pull(f.bound["r"]))
	team := f.planTeam(f.home, f.key)
	document := f.publishPlan("authored-plan", team, f.key, markdown)
	f.requireDaemonPlanSelection("registered-plan", team, f.key, document)
	selected := f.read("selected-native-plan")
	wantTasks := 5
	if jOnly {
		wantTasks = 4
	}
	if selected.Plan == nil || selected.Plan.ArtifactID == nil || *selected.Plan.ArtifactID != document ||
		selected.Plan.Version == nil || *selected.Plan.Version != 1 || len(selected.Plan.Tasks) != wantTasks {
		f.t.Fatalf("seed: the daemon did not select the typed native plan: %+v", selected.Plan)
	}
}

func (f *nativeJoinedOutage) branchAt(branch, head string) {
	f.t.Helper()
	status, body := dispatchAnswerWith(f.t, f.home.github, http.MethodPost, "/repos/"+composedSourceRepo+"/git/refs",
		map[string]string{"ref": "refs/heads/" + branch, "sha": head}, func(*http.Request) {})
	if status != http.StatusCreated || f.gitHome.Head(f.t, branch) != head {
		f.t.Fatalf("seed: create branch %s at %s: HTTP %d %s", branch, head, status, body)
	}
}

func (f *nativeJoinedOutage) mergeInput(branch, input, wantParent string) string {
	f.t.Helper()
	status, body := dispatchAnswerWith(f.t, f.home.github, http.MethodPost, "/repos/"+composedSourceRepo+"/merges",
		map[string]string{"head": input, "base": branch}, func(*http.Request) {})
	var revision struct {
		SHA     string `json:"sha"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	if status != http.StatusCreated || json.Unmarshal(body, &revision) != nil || len(revision.Parents) != 2 ||
		revision.Parents[1].SHA != wantParent || f.gitHome.Head(f.t, branch) != revision.SHA {
		f.t.Fatalf("merge %s into %s with input %s: HTTP %d %s", input, branch, wantParent, status, body)
	}
	return revision.SHA
}

func (f *nativeJoinedOutage) requireTree(head, wantA string) {
	f.t.Helper()
	for _, file := range []struct{ path, want string }{{"a.txt", wantA}, {"b.txt", "the independent B\n"}} {
		git := exec.CommandContext(f.t.Context(), "git", "-C", f.gitHome.Dir(), "show", head+":"+file.path)
		if out, err := git.CombinedOutput(); err != nil || string(out) != file.want {
			f.t.Fatalf("joined checkout %s:%s = %q (%v), want %q", head, file.path, out, err, file.want)
		}
	}
}

func (f *nativeJoinedOutage) openPull(branch, head string) composedPull {
	f.t.Helper()
	status, body := dispatchAnswerWith(f.t, f.home.github, http.MethodPost, "/repos/"+composedSourceRepo+"/pulls",
		map[string]string{"head": branch, "base": "main", "title": f.key + " " + branch, "body": f.key}, func(*http.Request) {})
	var identity struct {
		ID     int64 `json:"id"`
		Number int   `json:"number"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	var object map[string]any
	if status != http.StatusCreated || json.Unmarshal(body, &identity) != nil || json.Unmarshal(body, &object) != nil ||
		identity.ID <= 0 || identity.Number <= 0 || identity.Head.SHA != head {
		f.t.Fatalf("seed: open distinct provider pull on %s at %s: HTTP %d %s", branch, head, status, body)
	}
	pull := composedPull{issue: f.key, branch: branch, head: head, base: "main", number: identity.Number, object: object}
	object["user"] = map[string]any{"login": "composed-worker", "type": "User"}
	object["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	f.deliveryObservation(f.listener, "opened", pull, object)
	return pull
}

func (f *nativeJoinedOutage) refreshPull(pull composedPull, head string) composedPull {
	f.t.Helper()
	var object map[string]any
	originalHead, ok := pull.object["head"].(map[string]any)
	body, err := json.Marshal(pull.object)
	if !ok || err != nil || json.Unmarshal(body, &object) != nil || originalHead["sha"] != pull.head {
		f.t.Fatalf("the original pull %d lacks its exact head %s: %+v", pull.number, pull.head, pull.object)
	}
	object["head"].(map[string]any)["sha"] = head
	object["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	pull.head, pull.object = head, object
	f.deliveryObservation(f.listener, "synchronize", pull, object)
	return pull
}

type nativeJoinedPullHead struct {
	report.ResultPullRequest
	Branch, Head, State string
}

func (f *nativeJoinedOutage) providerPull(pull composedPull) nativeJoinedPullHead {
	f.t.Helper()
	base, _ := pull.object["base"].(map[string]any)
	repo, _ := base["repo"].(map[string]any)
	repositoryID, _ := repo["id"].(float64)
	pullID, _ := pull.object["id"].(float64)
	if repo["full_name"] != composedSourceRepo || repositoryID != 81 || pullID <= 0 || pullID != float64(int64(pullID)) ||
		pull.number < 1 || pull.head == "" || pull.branch == "" {
		f.t.Fatalf("seed: provider did not return a complete pull subject for %s#%d at %s: %+v",
			composedSourceRepo, pull.number, pull.head, pull.object)
	}
	return nativeJoinedPullHead{
		ResultPullRequest: report.ResultPullRequest{Repository: composedSourceRepo, Number: pull.number,
			RepositoryID: int64(repositoryID), PullID: int64(pullID)},
		Branch: pull.branch, Head: pull.head, State: "open",
	}
}

func (f *nativeJoinedOutage) awaitCapturedPulls(j composedPull, others map[string]composedPull) {
	f.t.Helper()
	joined := f.providerPull(j)
	want := []nativeJoinedPullHead{joined}
	for _, p := range others {
		candidate := f.providerPull(p)
		if candidate.Head != joined.Head || slices.ContainsFunc(want, func(other nativeJoinedPullHead) bool {
			return other.Number == candidate.Number || other.PullID == candidate.PullID || other.Branch == candidate.Branch
		}) {
			f.t.Fatalf("seed: baseline needs distinct provider pulls at J's exact head: expected %v, additional pull %+v", want, candidate)
		}
		want = append(want, candidate)
	}
	ctx := f.t.Context()
	conn, err := pgx.Connect(ctx, f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer conn.Close(ctx)
	var observed []nativeJoinedPullHead
	// The workflow projection exposes task subjects after selection. The webhook
	// record is authoritative for the provider facts needed to select that plan.
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		observed = observed[:0]
		for _, expected := range want {
			got := nativeJoinedPullHead{ResultPullRequest: report.ResultPullRequest{
				Repository: expected.Repository, Number: expected.Number,
			}}
			err := conn.QueryRow(ctx, `
				select coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0), head_ref, head_sha, state
				from pull_request_heads where repo = $1 and number = $2
			`, expected.Repository, expected.Number).Scan(&got.RepositoryID, &got.PullID, &got.Branch, &got.Head, &got.State)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				f.t.Fatal(err)
			}
			observed = append(observed, got)
		}
		return slices.Equal(observed, want)
	}) {
		f.t.Fatalf("seed: Dispatch did not capture the opened pulls at J: wanted %+v, observed %+v", want, observed)
	}
	composedCapture(f.t, f.name+"-provider-pulls-before-plan.json", observed)
}

func (f *nativeJoinedOutage) awaitPulls(j composedPull, others map[string]composedPull) {
	f.t.Helper()
	want := []nativeJoinedPullHead{f.providerPull(j)}
	for _, p := range others {
		want = append(want, f.providerPull(p))
	}
	var observed []dispatch.WorkflowPull
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		observed = f.snapshot().PullRequests
		for _, expected := range want {
			if !slices.ContainsFunc(observed, func(p dispatch.WorkflowPull) bool {
				return p.Repository == expected.Repository && p.Number == expected.Number &&
					p.RepositoryID == expected.RepositoryID && p.PullID == expected.PullID &&
					p.Head == expected.Head && p.State == expected.State
			}) {
				return false
			}
		}
		return true
	}) {
		f.t.Fatalf("seed: selected workflow did not expose the bound provider pulls: wanted %+v, observed %+v", want, observed)
	}
	composedCapture(f.t, f.name+"-workflow-pulls-"+j.head+".json", observed)
}

func (f *nativeJoinedOutage) recordCheck(head, verdict string) {
	f.t.Helper()
	status, answer := dispatchAnswerAs(f.t, f.board.base, http.MethodPost, "/api/v1/issues/"+f.key+"/results", map[string]string{
		"check": nativeJoinedProof, "verdict": verdict, "commit": head,
		"observed": "Observed " + verdict + " on the joined checkout", "negative_control": "The original A is missing its required case.",
	}, asPerson)
	if status != http.StatusCreated || !json.Valid(answer) {
		f.t.Fatalf("seed: publish the non-CI check on J's exact revision: HTTP %d %s", status, answer)
	}
	composedCapture(f.t, f.name+"-check-result-"+verdict+".json", json.RawMessage(answer))
	state := "yes"
	if verdict == "fail" {
		state = "no"
	}
	testwait.WithinPolling(f.t, 30*time.Second, testwait.Poll, "seed: Dispatch to settle the applicable non-CI "+verdict+" on J", func() bool {
		for _, set := range f.snapshot().Checks {
			if set.Repository != composedSourceRepo || set.Head != head || !set.Current || set.Serial <= 0 {
				continue
			}
			for _, check := range set.Checks {
				if check.ID == nativeJoinedProof && check.State == state && check.CI == "" && (state == "yes" || check.Reason == "fail") {
					composedCapture(f.t, f.name+"-check-set-"+verdict+".json", set)
					return true
				}
			}
		}
		return false
	})
}

func (f *nativeJoinedOutage) snapshot() dispatch.WorkflowSnapshot {
	f.t.Helper()
	status, body := dispatchAnswerWithClient(f.t, f.clients[f.home], f.origin, http.MethodGet,
		"/api/v2/issues/"+f.key+"/workflow", nil, func(*http.Request) {})
	var view dispatch.WorkflowSnapshot
	if status != http.StatusOK || json.Unmarshal(body, &view) != nil || view.Issue != f.key || view.Project != f.home.cfg.Project {
		f.t.Fatalf("UNKNOWN: authoritative read of %s: HTTP %d %s", f.key, status, body)
	}
	return view
}

func (f *nativeJoinedOutage) read(label string) dispatch.WorkflowSnapshot {
	f.t.Helper()
	view := f.snapshot()
	if len(view.Tasks) == 0 || view.Attempts == nil {
		f.t.Fatalf("UNKNOWN: %s enumerated no tasks or attempt population for %s", label, f.key)
	}
	composedCapture(f.t, f.name+"-"+label+".json", view)
	return view
}

func nativeJoinedSlot(t *testing.T, view dispatch.WorkflowSnapshot, id string) dispatch.WorkflowTaskSlot {
	t.Helper()
	for _, slot := range view.Tasks {
		if slot.ID == id && slot.Key != "" && slot.ReadinessRevision > 0 {
			return slot
		}
	}
	t.Fatalf("UNKNOWN: %s has no slot or readiness revision for %s", view.Issue, id)
	return dispatch.WorkflowTaskSlot{}
}

func nativeJoinedAttempt(t *testing.T, view dispatch.WorkflowSnapshot, id string) dispatch.WorkflowAttempt {
	t.Helper()
	for _, attempt := range view.Attempts {
		if attempt.ID == id && id != "" {
			return attempt
		}
	}
	t.Fatalf("UNKNOWN: %s does not enumerate attempt %s", view.Issue, id)
	return dispatch.WorkflowAttempt{}
}

func (f *nativeJoinedOutage) exitOriginalWorker(start composedWorkerStart) {
	f.t.Helper()
	rt := f.workerRuntimes[f.home]
	processes := rt.launchesFor(f.key)
	var child *composedChild
	var loc runtime.Locator
	for _, candidate := range processes {
		if candidate.attempt == start.Attempt && candidate.spec.Claim == start.Claim && candidate.spec.Generation == start.Generation {
			loc = candidate.locator
			rt.mu.Lock()
			if process := rt.processes[composedProcessOf(loc)]; process != nil {
				child = process.child
			}
			rt.mu.Unlock()
			break
		}
	}
	if child == nil || child.command.Process.Pid != start.PID {
		f.t.Fatalf("did not observe the original worker process for the exit control: %+v", start)
	}
	ctx, cancel := context.WithTimeout(f.t.Context(), 30*time.Second)
	defer cancel()
	if err := child.stop(ctx); err != nil {
		f.t.Fatalf("stop original PID %d during the outage: %v", start.PID, err)
	}
	observation, err := rt.Probe(ctx, loc)
	if err != nil || observation.Kind != runtime.Gone || composedProcessOf(observation.Locator) != composedProcessOf(loc) {
		f.t.Fatalf("the runtime did not observe the departure of the original PID %d: %+v (%v)", start.PID, observation, err)
	}
	// The tmux observer publishes this probe result. Feed the observed departure through the fake runtime's observer.
	rt.Emit(observation)
	composedCapture(f.t, f.name+"-original-process-exited.json", map[string]any{"start": start, "locator": loc, "observation": observation.Kind})
}

func (f *nativeJoinedOutage) startAfterWorkerExit(old composedWorkerStart, attempt string, bootMark int) composedWorker {
	f.t.Helper()
	defer f.captureReplacementProcess("replacement-process", old.Task, attempt, old.Attempt, bootMark)
	worker := f.startMatching("replacement after original process exit", func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.Key == old.Task && slot.Attempt == attempt
	})
	start := worker.start
	if (start.PID == old.PID && start.StartTicks == old.StartTicks) || start.Generation <= old.Generation ||
		start.BindingID == "" || start.BindingID == old.BindingID || start.Delivery != start.BindingID {
		f.t.Fatalf("departure must lead to a new process and binding for %s: previous %+v, new %+v", attempt, old, start)
	}
	return worker
}

func (f *nativeJoinedOutage) startReplacement(worker composedWorker, attempt string, bootMark int) composedWorker {
	f.t.Helper()
	old := worker.start
	defer f.captureReplacementProcess("replacement-process", old.Task, attempt, old.Attempt, bootMark)
	deadline := time.Now().Add(30 * time.Second)
	worker = f.reconnectRetainedWorker(worker, attempt, 1, deadline)
	bound := worker.start
	built := f.streams[f.home]
	built.mu.Lock()
	local := built.store
	built.mu.Unlock()

	view := f.read("replacement-registered")
	current := nativeJoinedAttempt(f.t, view, attempt)
	original := nativeJoinedAttempt(f.t, view, old.Attempt)
	originalLaunch := slices.IndexFunc(original.Launches, func(launch dispatch.WorkflowLaunch) bool {
		return launch.Number == old.Launch && launch.Session == old.Session && launch.Placement != nil
	})
	matches := originalLaunch >= 0 && slices.ContainsFunc(current.Launches, func(launch dispatch.WorkflowLaunch) bool {
		return !launch.Retired && launch.Number == bound.Launch && launch.Session == old.Session &&
			launch.ReportWriteRoute == report.DurableWriteRoute && launch.Placement != nil &&
			launch.Placement.Repository == composedSourceRepo && launch.Placement.PlaceKey == f.key &&
			*launch.Placement == *original.Launches[originalLaunch].Placement
	})
	if !matches || current.Previous != old.Attempt {
		f.t.Fatalf("the replacement launch did not retain the registered worker and original placement: prior %+v, new %+v", original.Launches, current.Launches)
	}
	identity := claim.TaskLaunch{Issue: f.key, Task: old.Task, Attempt: attempt, Launch: bound.Launch}
	proof := claim.TaskLaunchProof{TeamRun: current.TeamRun, BindingID: bound.BindingID}
	saved, err := local.ReadTaskLaunch(f.t.Context(), identity, proof.TeamRun)
	runtimeStarts := f.workerRuntimes[f.home].launchesFor(f.key)
	runtimeStarts = slices.DeleteFunc(runtimeStarts, func(launch composedLaunch) bool { return launch.spec.Claim != old.Claim })
	if err != nil || saved.EndedAt != nil || saved.Claim != old.Claim || saved.Session != old.Session ||
		saved.BindingID != proof.BindingID || saved.ProcessGeneration != old.Generation || saved.ProcessLocator == nil ||
		len(runtimeStarts) != 1 || runtimeStarts[0].method != "Spawn" || runtimeStarts[0].attempt != old.Attempt ||
		composedProcessOf(*saved.ProcessLocator) != composedProcessOf(runtimeStarts[0].locator) {
		f.t.Fatalf("replacement %s needed the original process and a new binding, got launch %+v (%v) with %d runtime starts",
			attempt, saved, err, len(runtimeStarts))
	}
	testwait.WithinPolling(f.t, time.Until(deadline), testwait.Poll, "original worker to acknowledge the replacement delivery", func() bool {
		ctx := f.t.Context()
		held, err := store.TaskDeliveryHeld(ctx, local.Pool(), identity, proof, old.Claim, old.Generation, old.Session)
		if err != nil {
			f.t.Fatal(err)
		}
		observation, found, err := local.ReadClaim(ctx, old.Claim)
		if err != nil {
			f.t.Fatal(err)
		}
		return held && found && observation.Pending != nil && observation.Pending.ID == proof.BindingID &&
			!observation.Pending.ConfirmedAt.IsZero()
	})
	return worker
}

func (f *nativeJoinedOutage) reconnectWorker(worker composedWorker) composedWorker {
	f.t.Helper()
	built := f.streams[f.home]
	built.mu.Lock()
	socket := built.address
	built.mu.Unlock()
	if err := worker.input.Encode(composedWorkerConnection{Stream: socket, Daemon: f.home.d.base}); err != nil {
		f.t.Fatalf("reconnect original worker %s to the restarted daemon: %v", worker.start.Session, err)
	}
	worker.reconnected = true
	return worker
}

func (f *nativeJoinedOutage) reconnectRetainedWorker(worker composedWorker, attempt string, launch uint64, deadline time.Time) composedWorker {
	f.t.Helper()
	old := worker.start
	if !worker.reconnected {
		worker = f.reconnectWorker(worker)
	}
	bound := worker.readWithin(f.t, time.Until(deadline)).Start
	if bound == nil || bound.PID != old.PID || bound.Session != old.Session || bound.Claim != old.Claim ||
		bound.Generation != old.Generation || bound.TeamIssue != old.TeamIssue || bound.Issue != f.key ||
		bound.Task != old.Task || bound.Attempt != attempt || bound.Launch != launch ||
		bound.BindingID == "" || bound.BindingID == old.BindingID || bound.Delivery != bound.BindingID {
		f.t.Fatalf("original process did not receive the exact replacement attempt %s: previous %+v, new %+v", attempt, old, bound)
	}
	ticks, _, err := startTicks(bound.PID)
	if err != nil || ticks == 0 || ticks != old.StartTicks {
		f.t.Fatalf("replacement delivery reached PID %d with start ticks %d (%v), want the original process at %d", bound.PID, ticks, err, old.StartTicks)
	}
	bound.StartTicks = ticks
	worker.start, worker.reused = *bound, true
	f.starts = append(f.starts, worker.start)
	composedCapture(f.t, f.name+"-reused-start-"+attempt+".json", bound)
	return worker
}

func (f *nativeJoinedOutage) captureReplacementProcess(name, task, attempt, previous string, bootMark int) {
	f.t.Helper()
	ctx := f.t.Context()
	built := f.streams[f.home]
	built.mu.Lock()
	local := built.store
	built.mu.Unlock()
	route := "/api/v2/issues/" + f.key + "/runs/" + attempt + "/launches/"
	var confirmations []map[string]any
	for _, request := range f.proxy.landedSince(bootMark) {
		if request.Method == http.MethodPut && strings.HasPrefix(request.Route, route) {
			confirmations = append(confirmations, map[string]any{
				"at": request.At, "route": request.Route, "status": request.Status, "code": request.Code,
			})
		}
	}
	view := f.snapshot()
	var remote []dispatch.WorkflowLaunch
	for _, run := range view.Attempts {
		if run.ID == attempt {
			remote = run.Launches
			break
		}
	}
	launches, launchErr := local.TaskLaunches(ctx, f.key, task)
	launches = slices.DeleteFunc(launches, func(launch store.SavedTaskLaunch) bool {
		return launch.Attempt != previous && launch.Attempt != attempt
	})
	candidates := f.workerRuntimes[f.home].launchesFor(f.key)
	processes := make([]map[string]any, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.task != task && !slices.ContainsFunc(launches, func(launch store.SavedTaskLaunch) bool {
			return launch.Claim == candidate.spec.Claim
		}) {
			continue
		}
		processes = append(processes, map[string]any{
			"method": candidate.method, "task": candidate.task, "attempt": candidate.attempt,
			"team_run": candidate.teamRun, "team_issue": candidate.teamIssue,
			"claim": candidate.spec.Claim, "generation": candidate.spec.Generation, "locator": candidate.locator,
			"tree": candidate.spec.Tree, "boot_token_present": candidate.spec.BootToken != "",
		})
	}
	claims := make(map[claim.Token]map[string]any, len(launches))
	for _, launch := range launches {
		if claims[launch.Claim] != nil {
			continue
		}
		c, found, err := local.ReadClaim(ctx, launch.Claim)
		observation := map[string]any{
			"found": found, "read_error": fmt.Sprint(err), "state": c.State, "issue": c.Issue, "tree": c.Tree,
			"generation": c.Generation, "locator": c.Locator, "session": c.Session, "process_ended_at": c.ProcessEndedAt(),
			"last_start_failure": c.LastStartFailure,
		}
		if c.Pending != nil {
			observation["pending_id"] = c.Pending.ID
			observation["pending_launch"] = c.Pending.TaskLaunch
			observation["pending_confirmed_at"] = c.Pending.ConfirmedAt
		}
		claims[launch.Claim] = observation
	}
	composedCapture(f.t, f.name+"-"+name+".json", map[string]any{
		"attempt": attempt, "previous": previous, "task": task, "workflow_revision": view.Revision,
		"confirmations": confirmations, "workflow_launches": remote, "saved_launches": launches,
		"saved_launch_read_error": fmt.Sprint(launchErr), "claims": claims, "runtime_launches": processes,
	})
}

func (f *nativeJoinedOutage) start(task, previous string, idle ...composedWorker) composedWorker {
	f.t.Helper()
	return f.startMatching(task, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == task && slot.Attempt != previous }, idle...)
}

func (f *nativeJoinedOutage) startGenerated(role claim.Role) composedWorker {
	f.t.Helper()
	return f.startMatching(string(role), func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.Role == string(role) && strings.HasPrefix(slot.Key, "generated/")
	})
}

func (f *nativeJoinedOutage) startMatching(label string, match func(dispatch.WorkflowTaskSlot) bool, idle ...composedWorker) composedWorker {
	f.t.Helper()
	built := f.streams[f.home]
	built.mu.Lock()
	launchStore := built.store
	built.mu.Unlock()
	var launched composedLaunch
	var saved store.SavedTaskLaunch
	var retained composedWorker
	deadline := time.Now().Add(30 * time.Second)
	previous := make(map[string]composedWorker, len(idle))
	for _, worker := range idle {
		if worker.start.Attempt != "" {
			previous[worker.start.Task] = worker
		}
	}
	defer func() {
		if f.t.Failed() {
			for _, slot := range f.snapshot().Tasks {
				if match(slot) && slot.Attempt != "" {
					f.captureReplacementProcess("pending-"+url.PathEscape(slot.ID), slot.Key, slot.Attempt, previous[slot.Key].start.Attempt, 0)
				}
			}
		}
	}()
	testwait.WithinPolling(f.t, time.Until(deadline), testwait.Poll, "daemon to start the exact current process for "+label, func() bool {
		view := f.snapshot()
		candidates := f.workerRuntimes[f.home].launchesFor(f.key)
		for _, slot := range view.Tasks {
			if !match(slot) || slot.Attempt == "" {
				continue
			}
			binding, found, err := launchStore.LatestTaskLaunch(f.t.Context(), f.key, slot.Key, slot.Attempt)
			if err != nil {
				f.t.Fatal(err)
			}
			if !found || binding.EndedAt != nil || binding.ProcessLocator == nil {
				continue
			}
			old := previous[slot.Key]
			for _, candidate := range candidates {
				if candidate.attempt == "" || candidate.teamIssue != f.key || candidate.task != slot.Key ||
					candidate.locator.Incarnation == "" || binding.Claim != candidate.spec.Claim ||
					binding.TeamRun != candidate.teamRun || binding.ProcessGeneration != candidate.spec.Generation ||
					composedProcessOf(*binding.ProcessLocator) != composedProcessOf(candidate.locator) {
					continue
				}
				if candidate.attempt != slot.Attempt {
					if candidate.attempt != old.start.Attempt || binding.Session != old.start.Session {
						continue
					}
					retained = old
				}
				launched, saved = candidate, binding
				return true
			}
		}
		return false
	})
	physical, ok := launched.spec.Claim.Issue()
	if !ok || physical != launched.spec.Issue || physical != launched.teamIssue ||
		!claim.KeyOfProject(f.home.cfg.Project, physical) || launched.spec.BootToken == "" {
		f.t.Fatalf("process for %s has an invalid executing claim %s for issue %s", saved.Attempt, launched.spec.Claim, launched.spec.Issue)
	}
	if retained.start.Attempt != "" {
		worker := f.reconnectRetainedWorker(retained, saved.Attempt, saved.Launch, deadline)
		if worker.start.BindingID != saved.BindingID {
			f.t.Fatalf("the retained process received binding %s, want persisted binding %s", worker.start.BindingID, saved.BindingID)
		}
		return worker
	}
	worker := f.connectWorker(f.home, launched.spec, saved)
	f.starts = append(f.starts, worker.start)
	return worker
}

func (f *nativeJoinedOutage) submit(worker composedWorker, facts report.Facts, stopped bool) report.Receipt {
	f.t.Helper()
	return f.submitInput(worker, composedWorkerReportInput{Facts: facts, ExpectClosedStream: stopped})
}

func (f *nativeJoinedOutage) submitInput(worker composedWorker, input composedWorkerReportInput) report.Receipt {
	f.t.Helper()
	receipt := f.submitWorkerReport(worker, input)
	f.receipts = append(f.receipts, receipt)
	return receipt
}

func (f *nativeJoinedOutage) requireInputs(view dispatch.WorkflowSnapshot, worker composedWorker, attests bool, want ...string) {
	f.t.Helper()
	var got []string
	for _, in := range nativeJoinedAttempt(f.t, view, worker.start.Attempt).Inputs {
		if in.Attests == attests {
			got = append(got, in.Attempt)
		}
	}
	if !nativeJoinedIDs(got, want...) {
		f.t.Fatalf("%s/%s has inputs %v with attests=%t, want %v", f.key, worker.start.Task, got, attests, want)
	}
}

func (f *nativeJoinedOutage) requireChecker(view dispatch.WorkflowSnapshot, worker composedWorker, head string, attests ...string) {
	f.t.Helper()
	attempt := nativeJoinedAttempt(f.t, view, worker.start.Attempt)
	f.requireInputs(view, worker, true, attests...)
	start := worker.start
	built := f.streams[f.home]
	built.mu.Lock()
	local := built.store
	built.mu.Unlock()
	saved, found, err := local.LatestTaskLaunch(f.t.Context(), f.key, attempt.TaskKey, attempt.ID)
	if err != nil || !found || saved.EndedAt != nil || saved.Launch != start.Launch || saved.Session != start.Session ||
		saved.Claim != start.Claim || saved.ProcessGeneration != start.Generation || saved.TeamRun != attempt.TeamRun ||
		start.BindingID == "" || saved.BindingID != start.BindingID {
		f.t.Fatalf("seed: executing daemon did not hold checker %s's exact process, session and binding: found=%t error=%v",
			start.Task, found, err)
	}
	for _, launch := range attempt.Launches {
		if launch.Number != start.Launch {
			continue
		}
		if launch.Retired || launch.Session != start.Session || launch.BindingID != "" || launch.ReportWriteRoute != report.DurableWriteRoute ||
			launch.Placement == nil || launch.Placement.Repository != composedSourceRepo || launch.Placement.Revision != head ||
			!f.matchesBoundCheckPull(view, attempt.Task, launch.Placement) {
			f.t.Fatalf("behavior: checker %s's workflow launch does not show the held session, reports route and exact joined placement %s: %+v",
				start.Task, head, launch)
		}
		composedCapture(f.t, f.name+"-checker-binding-"+start.Attempt+".json", map[string]any{
			"task": start.Task, "attempt": start.Attempt, "launch": start.Launch, "session": start.Session,
			"daemon_binding_matches_worker": true, "workflow_launch": launch,
		})
		return
	}
	f.t.Fatalf("UNKNOWN: authenticated workflow omitted checker %s launch %d", start.Task, start.Launch)
}

func (f *nativeJoinedOutage) matchesBoundCheckPull(view dispatch.WorkflowSnapshot, task string, placement *report.Placement) bool {
	pull, bound := f.bound[task]
	if placement.PullRequest == 0 {
		return !bound
	}
	if !bound {
		pull = f.pull
	}
	want := f.providerPull(pull)
	return slices.ContainsFunc(view.PullRequests, func(current dispatch.WorkflowPull) bool {
		return current.Number == want.Number && current.Number == placement.PullRequest && current.Repository == want.Repository &&
			current.Head == want.Head && current.PullID == want.PullID && current.PullID == placement.PullID &&
			current.RepositoryID == want.RepositoryID && current.RepositoryID == placement.RepositoryID
	})
}

func (f *nativeJoinedOutage) requireAttempts(view dispatch.WorkflowSnapshot, workers ...composedWorker) {
	f.t.Helper()
	for _, worker := range workers {
		a := nativeJoinedAttempt(f.t, view, worker.start.Attempt)
		slot := nativeJoinedSlot(f.t, view, a.Task)
		if slot.Attempt != a.ID {
			f.t.Fatalf("behavior: %s current attempt was %s, want original %s", a.Task, slot.Attempt, a.ID)
		}
	}
}

func (f *nativeJoinedOutage) requireFailure(view dispatch.WorkflowSnapshot, worker composedWorker, receipt report.Receipt, test bool) {
	f.t.Helper()
	a := nativeJoinedAttempt(f.t, view, worker.start.Attempt)
	if a.Report == nil || a.Report.ID != receipt.ID || !a.Report.ForLaunch(f.key, worker.start.Attempt, worker.start.Launch, worker.start.Session) ||
		!a.Report.Facts.SameAs(receipt.Facts) || !slices.Equal(a.Report.FailedTasks, []string{"a"}) || a.Decision != "fail" || a.PassStands {
		f.t.Fatalf("behavior: Dispatch did not settle the exact authored failure %s: %+v", receipt.ID, a)
	}
	if test && (a.Report.Verdict != "" || a.CheckSerial <= 0) {
		f.t.Fatalf("behavior: T must have no authored verdict and settle on applicable checks with a serial: %+v", a)
	}
}

func (f *nativeJoinedOutage) requireRound(view dispatch.WorkflowSnapshot, a, t, r string, receipts ...string) {
	f.t.Helper()
	if len(view.FailureRounds) != 1 {
		f.t.Fatalf("behavior: expected one fixed group for A=%s, T=%s R=%s, got %+v", a, t, r, view.FailureRounds)
	}
	round := view.FailureRounds[0]
	if round.ID == "" || !nativeJoinedIDs(round.Members, t, r) || !nativeJoinedIDs(round.Failed, a) || !nativeJoinedIDs(round.Reports, receipts...) {
		f.t.Fatalf("behavior: the fixed group lost a confirmed checker, target or receipt: %+v, want A=%s T=%s R=%s reports=%v", round, a, t, r, receipts)
	}
}

func (f *nativeJoinedOutage) requireReplacement(view dispatch.WorkflowSnapshot, replacement, oldA, oldB string, findings ...string) {
	f.t.Helper()
	got := nativeJoinedAttempt(f.t, view, replacement)
	var aIDs, bIDs []string
	for _, attempt := range view.Attempts {
		switch attempt.Task {
		case "a":
			aIDs = append(aIDs, attempt.ID)
		case "b":
			bIDs = append(bIDs, attempt.ID)
		}
	}
	if !nativeJoinedIDs(aIDs, oldA, replacement) || !nativeJoinedIDs(bIDs, oldB) || got.Previous != oldA ||
		nativeJoinedSlot(f.t, view, "a").Attempt != replacement || nativeJoinedSlot(f.t, view, "b").Attempt != oldB ||
		!nativeJoinedIDs(got.Findings, findings...) {
		f.t.Fatalf("behavior: want exactly one transition of A with both findings and same B: A=%v B=%v replacement=%+v findings=%v", aIDs, bIDs, got, findings)
	}
}

func (f *nativeJoinedOutage) requirePass(view dispatch.WorkflowSnapshot, receipts ...report.Receipt) {
	f.t.Helper()
	for _, want := range receipts {
		a := nativeJoinedAttempt(f.t, view, want.Run)
		if a.Report == nil || a.Report.ID != want.ID || !a.Report.Facts.SameAs(want.Facts) || a.Decision != "pass" {
			f.t.Fatalf("behavior: the completed report %s did not pass: %+v", want.ID, a)
		}
	}
}

func (f *nativeJoinedOutage) reportWake(receipt report.Receipt) scratchEvent {
	f.t.Helper()
	return f.home.newestEvent(f.key, report.Event, func(event scratchEvent) bool {
		var fact report.Wake
		return json.Unmarshal(event.Payload, &fact) == nil && fact.Run == receipt.Run && fact.Receipt == receipt.ID
	})
}

type nativeJoinedWake struct {
	EventID, Subject string
	StreamSequence   uint64
}

func (f *nativeJoinedOutage) wakeCopies(event scratchEvent) []nativeJoinedWake {
	f.t.Helper()
	ctx := testwait.Context(f.t)
	stream, err := workflowJetStream(f.t, f.board.natsURL).Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		f.t.Fatal(err)
	}
	var copies []nativeJoinedWake
	for _, subject := range []string{dispatchSubject(f.key, event.Type), dispatchSubject(f.home.cfg.Project+"."+f.key, event.Type)} {
		testwait.WithinPolling(f.t, 30*time.Second, testwait.Poll, "observe "+event.factID()+" on "+subject, func() bool {
			message, err := stream.GetLastMsgForSubject(ctx, subject)
			if err != nil {
				return false
			}
			var envelope struct {
				EventID string `json:"event_id"`
			}
			if json.Unmarshal(message.Data, &envelope) != nil || envelope.EventID != event.factID() || message.Sequence == 0 {
				return false
			}
			copies = append(copies, nativeJoinedWake{envelope.EventID, subject, message.Sequence})
			return true
		})
	}
	return copies
}

func (f *nativeJoinedOutage) withholdReportWakes(first []nativeJoinedWake, receipt report.Receipt) []string {
	f.t.Helper()
	wake := f.reportWake(receipt)
	latest := map[string]scratchEvent{wake.Type: wake}
	for _, event := range f.home.issueEvents(f.key) {
		if event.Seq >= wake.Seq && event.Type == report.TaskChangedEvent {
			latest[event.Type] = event
		}
	}
	last := f.wakeCopies(wake)
	required := append(slices.Clone(first), last...)
	if change, found := latest[report.TaskChangedEvent]; found {
		required = append(required, f.wakeCopies(change)...)
	}
	ctx := testwait.Context(f.t)
	stream, err := workflowJetStream(f.t, f.board.natsURL).Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		f.t.Fatal(err)
	}
	logical := consumernames.DaemonConsumerName(f.home.cfg.Project, consumernames.DaemonDispatch)
	lister := stream.ListConsumers(ctx)
	var active []string
	for info := range lister.Info() {
		if consumernames.LogicalOf(info.Name) == logical {
			active = append(active, info.Name)
		}
	}
	if err := lister.Err(); err != nil || len(active) != 1 {
		f.t.Fatalf("UNKNOWN: the stopped daemon's Dispatch durable %s is not uniquely visible: %v (%v)", logical, active, err)
	}
	consumer, err := stream.Consumer(ctx, active[0])
	if err != nil {
		f.t.Fatal(err)
	}
	before, err := consumer.Info(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	// Pull from this fixture's daemon durable while its owner is stopped. Acknowledge
	// the issue's queued wakes without handing them to the new daemon. Their rows in
	// Dispatch are still available through the ordinary workflow read.
	var withheld []string
	acked := map[uint64]bool{}
	testwait.WithinPolling(f.t, 30*time.Second, testwait.Poll, "behavior: both original report wakes to be unavailable to the restarted daemon", func() bool {
		batch, err := consumer.FetchNoWait(32)
		if err != nil {
			f.t.Fatal(err)
		}
		for message := range batch.Messages() {
			if !strings.Contains(message.Subject(), "."+f.key+".") {
				if err := message.NakWithDelay(time.Second); err != nil {
					f.t.Fatal(err)
				}
				continue
			}
			var envelope struct {
				EventID string `json:"event_id"`
			}
			if err := json.Unmarshal(message.Data(), &envelope); err != nil || envelope.EventID == "" {
				f.t.Fatalf("UNKNOWN: could not identify a queued wake for %s: %v", f.key, err)
			}
			metadata, err := message.Metadata()
			if err != nil {
				f.t.Fatal(err)
			}
			if err := message.DoubleAck(ctx); err != nil {
				f.t.Fatal(err)
			}
			withheld = append(withheld, envelope.EventID)
			acked[metadata.Sequence.Stream] = true
		}
		if err := batch.Error(); err != nil && err != jetstream.ErrNoMessages {
			f.t.Fatal(err)
		}
		for _, copy := range required {
			if copy.StreamSequence > before.AckFloor.Stream && !acked[copy.StreamSequence] {
				return false
			}
		}
		for _, copy := range last {
			if !acked[copy.StreamSequence] {
				f.t.Fatalf("behavior: the second report wake reached the durable before the fixture could withhold it: %+v", copy)
			}
		}
		return true
	})
	composedCapture(f.t, f.name+"-withheld-wakes.json", map[string]any{
		"durable": active[0], "required": required, "prior_ack_floor": before.AckFloor.Stream,
		"fixture_acked_sequences": acked, "withheld": withheld,
	})
	return withheld
}

func (f *nativeJoinedOutage) rejectNamesA(reviewer, a composedWorker, head string) {
	f.t.Helper()
	if err := reviewer.input.Encode(composedWorkerReportInput{
		ExpectedReportStatus: http.StatusBadRequest,
		Facts:                report.Facts{Summary: "This launch attests only J but names A", Commit: head, Verdict: "fail", FailedTasks: []string{"a"}, Body: `{}`},
	}); err != nil {
		f.t.Fatal(err)
	}
	message := reviewer.read(f.t)
	refusal := message.Refusal
	if refusal == nil || refusal.Status != http.StatusBadRequest || refusal.Code != "RUN_REPORT_INPUT" ||
		!strings.Contains(refusal.Body, "the failing task must name the attested tasks it failed") {
		f.t.Fatalf("behavior: J-only checker naming A must receive HTTP 400 RUN_REPORT_INPUT for the unattested target: %+v", refusal)
	}
	view := f.read("j-only-refused-no-report")
	f.requireAttempts(view, a, reviewer)
	if nativeJoinedAttempt(f.t, view, reviewer.start.Attempt).Report != nil || len(view.FailureRounds) != 0 {
		f.t.Fatalf("behavior: refused J-only report wrote a receipt or failure group: %+v", view.FailureRounds)
	}
	composedCapture(f.t, f.name+"-j-only-refusal.json", refusal)
	f.t.Logf("behavior: the authenticated J-only report received HTTP %d %s and changed no workflow state", refusal.Status, refusal.Code)
}

func nativeJoinedTakeSeen(records []proxyRecord, issue, key string) bool {
	route := "/api/v2/issues/" + issue + "/tasks/" + url.PathEscape(key) + "/take"
	return slices.ContainsFunc(records, func(r proxyRecord) bool {
		return r.Method == http.MethodPost && r.Route == route && r.Status == http.StatusOK
	})
}

func nativeJoinedIDs(got []string, want ...string) bool {
	return slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want)))
}

const nativeJoinedManualReplay = "native-joined-manual-replay"

type nativeJoinedRetryExchange struct {
	Key, Echo, Replayed string
	Accept, ContentType string
	Contract            string
	Request, Response   string
	Status              int
	Authenticated       bool
	BodyWithheld        bool
	Manual              bool
}

type nativeJoinedRetryProbe struct {
	route string
	mu    sync.Mutex
	rows  []nativeJoinedRetryExchange
	lost  bool
}

func (p *nativeJoinedRetryProbe) captured() []nativeJoinedRetryExchange {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.rows)
}

func (f *nativeJoinedOutage) loseRetryAnswer(task string) *nativeJoinedRetryProbe {
	f.t.Helper()
	probe := &nativeJoinedRetryProbe{route: "/api/v2/issues/" + f.key + "/tasks/" + url.PathEscape(task) + "/take"}
	f.proxy.mu.Lock()
	f.proxy.intercept = probe.intercept
	f.proxy.mu.Unlock()
	return probe
}

func (p *nativeJoinedRetryProbe) intercept(w http.ResponseWriter, req *http.Request, forward http.Handler) bool {
	if req.Method != http.MethodPost || req.URL.RequestURI() != p.route || req.Body == nil {
		return false
	}
	request, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		http.Error(w, "read the fixture's retry request", http.StatusBadGateway)
		return true
	}
	req.Body = io.NopCloser(strings.NewReader(string(request)))
	var input struct {
		Retry json.RawMessage `json:"retry"`
	}
	if json.Unmarshal(request, &input) != nil || len(input.Retry) == 0 || string(input.Retry) == "null" {
		return false
	}

	upstream := httptest.NewRecorder()
	forward.ServeHTTP(upstream, req)
	exchange := nativeJoinedRetryExchange{
		Key: req.Header.Get(dispatch.IdempotencyKeyHeader), Echo: upstream.Header().Get(dispatch.IdempotencyKeyHeader),
		Replayed: upstream.Header().Get(dispatch.IdempotencyReplayedHeader), Status: upstream.Code,
		Accept: req.Header.Get("Accept"), ContentType: req.Header.Get("Content-Type"),
		Contract: req.Header.Get(dispatch.DaemonContractHeader), Request: string(request), Response: upstream.Body.String(),
		Authenticated: req.Header.Get("Authorization") != "", Manual: req.UserAgent() == nativeJoinedManualReplay,
	}
	for name, values := range upstream.Header() {
		w.Header()[name] = values
	}
	p.mu.Lock()
	if !p.lost && exchange.Status == http.StatusOK && !exchange.Manual && exchange.Key != "" &&
		exchange.Echo == exchange.Key && exchange.Replayed == "" && len(exchange.Response) > 0 {
		// Deliver the headers only, then close the connection. The client must
		// handle an incomplete response body after Dispatch has committed.
		w.Header().Set("Content-Length", strconv.Itoa(len(exchange.Response)))
		w.WriteHeader(upstream.Code)
		p.lost = true
		exchange.BodyWithheld = http.NewResponseController(w).Flush() == nil
		p.rows = append(p.rows, exchange)
		p.mu.Unlock()
		panic(http.ErrAbortHandler)
	}
	p.rows = append(p.rows, exchange)
	p.mu.Unlock()
	w.WriteHeader(upstream.Code)
	_, _ = io.WriteString(w, exchange.Response)
	return true
}

type nativeJoinedRetryRequest struct {
	RequestID string `json:"request_id"`
	Retry     *struct {
		Attempt          string   `json:"attempt"`
		Round            string   `json:"round"`
		Reports          []string `json:"reports"`
		ExpectedRevision int64    `json:"expected_revision"`
	} `json:"retry"`
}

func (f *nativeJoinedOutage) requireRetryReplay(probe *nativeJoinedRetryProbe, round, oldA, oldB string, findings ...string) string {
	f.t.Helper()
	automatic := testwait.Holds(15*time.Second, testwait.Poll, func() bool {
		rows := probe.captured()
		lost := slices.IndexFunc(rows, func(row nativeJoinedRetryExchange) bool { return row.BodyWithheld })
		return lost >= 0 && len(rows) > lost+1
	})
	rows := probe.captured()
	composedCapture(f.t, f.name+"-daemon-retry-http.json", rows)
	lost := slices.IndexFunc(rows, func(row nativeJoinedRetryExchange) bool { return row.BodyWithheld })
	if lost < 0 {
		f.t.Fatalf("behavior: no authenticated retry committed with its response body withheld: %+v", rows)
	}
	first := rows[lost]
	var input nativeJoinedRetryRequest
	var grant composedGrant
	if !first.BodyWithheld || first.Status != http.StatusOK || !first.Authenticated || first.Manual ||
		first.Key == "" || first.Key != first.Echo || first.Replayed != "" ||
		json.Unmarshal([]byte(first.Request), &input) != nil || input.RequestID != first.Key ||
		input.Retry == nil || input.Retry.Attempt != oldA || input.Retry.Round != round || !nativeJoinedIDs(input.Retry.Reports, findings...) ||
		json.Unmarshal([]byte(first.Response), &grant) != nil || grant.Attempt == "" || grant.Attempt == oldA {
		f.t.Fatalf("behavior: expected a committed, truncated first response to the daemon's exact retry: %+v", first)
	}
	for _, refused := range rows[:lost] {
		var prior nativeJoinedRetryRequest
		var refusal struct{ Code string }
		if !refused.Authenticated || refused.Manual || refused.Status != http.StatusConflict ||
			refused.Key == "" || refused.Key == first.Key || json.Unmarshal([]byte(refused.Request), &prior) != nil ||
			prior.Retry == nil || prior.RequestID != refused.Key || prior.Retry.Attempt != oldA || prior.Retry.Round != round ||
			!nativeJoinedIDs(prior.Retry.Reports, findings...) || prior.Retry.ExpectedRevision >= input.Retry.ExpectedRevision ||
			json.Unmarshal([]byte(refused.Response), &refusal) != nil || refusal.Code != "RUN_REPORT_CONFLICT" {
			f.t.Fatalf("behavior: before the committed grant, the daemon must use an older revision and be refused: %+v", refused)
		}
	}
	if !automatic {
		f.manualRetryDiagnostic(probe, first)
		f.requireReplacement(f.read("replacement-after-manual-diagnostic"), grant.Attempt, oldA, oldB, findings...)
		f.t.Fatal("behavior: no automatic daemon duplicate after the committed response was truncated; manual duplicate recorded separately")
	}
	if len(rows) != lost+2 || rows[lost+1].Manual || !nativeJoinedSameRetryAnswer(first, rows[lost+1]) {
		f.t.Fatalf("behavior: the daemon must send one authenticated, byte-identical keyed duplicate and receive the original grant: %+v", rows)
	}
	f.requireReplacement(f.read("replacement-after-automatic-replay"), grant.Attempt, oldA, oldB, findings...)
	f.t.Logf("behavior: the daemon replayed the exact keyed take after the response body was withheld and recovered original attempt %s", grant.Attempt)
	return grant.Attempt
}

func nativeJoinedSameRetryAnswer(first, replay nativeJoinedRetryExchange) bool {
	return replay.Authenticated && !replay.BodyWithheld && replay.Key == first.Key && replay.Echo == first.Key &&
		replay.Accept == first.Accept && replay.ContentType == first.ContentType && replay.Contract == first.Contract &&
		replay.Request == first.Request && replay.Status == first.Status && replay.Replayed == "?1" && replay.Response == first.Response
}

func (f *nativeJoinedOutage) manualRetryDiagnostic(probe *nativeJoinedRetryProbe, first nativeJoinedRetryExchange) {
	f.t.Helper()
	req, err := http.NewRequestWithContext(f.t.Context(), http.MethodPost, f.origin+probe.route, strings.NewReader(first.Request))
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header.Set(dispatch.IdempotencyKeyHeader, first.Key)
	req.Header.Set(dispatch.DaemonContractHeader, first.Contract)
	req.Header.Set("Accept", first.Accept)
	req.Header.Set("Content-Type", first.ContentType)
	req.Header.Set("User-Agent", nativeJoinedManualReplay)
	reply, err := f.clients[f.home].Do(req)
	if err != nil {
		f.t.Fatalf("manual diagnostic after missing daemon replay: %v", err)
	}
	_, err = io.Copy(io.Discard, reply.Body)
	_ = reply.Body.Close()
	rows := probe.captured()
	composedCapture(f.t, f.name+"-manual-retry-diagnostic.json", rows)
	if err != nil || len(rows) < 2 || !rows[len(rows)-1].Manual || !nativeJoinedSameRetryAnswer(first, rows[len(rows)-1]) {
		f.t.Fatalf("manual diagnostic did not replay the original retry response: status %d, body error %v, exchanges %+v", reply.StatusCode, err, rows)
	}
}
