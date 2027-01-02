package daemon

import (
	"bytes"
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
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/mergebottest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTheArchitectStartsTheNextChangeWithAnOutsideMergesDefectOnceThePlanIsDone runs the daemon with
// the fake runtime, a GitHub stand-in, an Envoy listener and a scratch Dispatch (R22). Task k has one
// implementer and no merge task; task f has one implementer and one merge task; f's tester needs and
// attests both. k passes and merges outside the plan on the protected base through the repository's
// webhook, and Dispatch delivers it. f's tester then fails and names only k. The architect's session
// must receive the defect through Envoy, and the architect selects the next change with the defect
// reference it received, through its own grant and session. The daemon must hold the fix while f's
// merge task runs and start it on the same issue only after f's protected merge, with the selected
// plan and the started attempt both naming f's failed report, k's attempt and launches unchanged.
func TestTheArchitectStartsTheNextChangeWithAnOutsideMergesDefectOnceThePlanIsDone(t *testing.T) {
	t.Parallel()
	socket, port := heldSocket(t)
	issuer, identity := outsideMergeDispatchIdentity(t)
	bearer := uuid.NewString()
	bearerFile := filepath.Join(t.TempDir(), "envoy-token")
	if err := os.WriteFile(bearerFile, []byte(bearer), 0o600); err != nil {
		t.Fatal(err)
	}
	var listener *idleRigListener
	var protected outsideMergeWrites
	r, client := newAttestationRigWithGitHub(t, workflowNATS(t), func(r *tasksRig) {
		listener = startIdleRigListenerOn(t, r.cfg.NatsURLs[0], "outside-merge", socket, port, "ENVOY_WEBHOOKS=github",
			"ENVOY_GITHUB_WEBHOOK_SECRET="+findingWebhookSecret, "ENVOY_REVIEWER_APP_ID=1", "ENVOY_API_TOKEN="+bearer,
			"ENVOY_OIDC_ISSUER="+issuer, "ENVOY_OIDC_AUDIENCE="+outsideMergeAudience,
			"ENVOY_OIDC_ACCOUNTS="+outsideMergeDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL="+outsideMergeDispatchPrincipal)
		listener.bearer = bearer
		r.cfg.EnvoyURL, r.cfg.EnvoyTokenFile = listener.url, bearerFile
	}, nil, protected.handle, fmt.Sprintf("ENVOY_URL=http://127.0.0.1:%d", port), "ENVOY_ACCOUNT_TOKEN_FILE="+identity)
	bus, err := nats.Connect(r.cfg.NatsURLs[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bus.Close)
	issue := r.key
	architect := r.worker(claim.RoleArchitect)
	inbox := architectDeliveryInbox(t, listener, bus, architect)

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

:::plan_task{#f role="implementer" workspace="worktree"}
Implement F.
:::

:::plan_task{#f-test role="tester" needs=%[1]q attests=%[1]q pull_request=%[2]q}
Test F with K integrated. If the test fails, name only the failed task.
:::

:::plan_task{#f-merge role="merger" needs=%[3]q}
Deliver F on protected main.
:::
`, block+"k "+block+"f", fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, fPull), block+"f")
	write := refusalPlanWriter(r)
	artifact := publishRefusalPlan(r, write, "", 1, form)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("the architect's registration of the first plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	k := takeAttestationTask(r, client, "k", claim.RoleImplementer, base, 0)
	f := takeAttestationTask(r, client, "f", claim.RoleImplementer, base, 0)
	fReport := f.submit(t, client, report.Facts{Summary: "Implemented F.", Commit: fHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: fPull}})
	f.worker.endTurn()
	requireTaskNotStarted(r, readTypedPlan(t, client, issue), "f-test")
	kReport := k.submit(t, client, report.Facts{Summary: "Implemented K.", Commit: kHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: kPull}})
	k.worker.endTurn()
	requireAttestationResult(t, readTypedPlan(t, client, issue), "k", kReport)

	kMerge, _ := mergeThroughRepositoryWebhook(r, listener, kBranch, kHead, kPull)
	var integrated dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to confirm K's integration on its protected base", func() bool {
		integrated = readTypedPlan(t, client, issue)
		return attestationAttempt(t, integrated, k.start.Run).Delivered
	})
	requireAttestationResult(t, integrated, "k", kReport)
	kStarts := launchesOfToken(r.rt, k.worker.token)
	kLaunches := attestationAttempt(t, integrated, k.start.Run).Launches
	t.Logf("K attempt %s merged outside the plan at %s of #%d; %d runtime starts, Dispatch launches %+v",
		k.start.Run, kMerge, kPull, kStarts, kLaunches)

	tester := takeAttestationTask(r, client, "f-test", claim.RoleTester, fHead, fPull)
	requireAttestationInputs(t, readTypedPlan(t, client, issue), tester.start.Run, []dispatch.WorkflowInput{
		{Attempt: k.start.Run, Attests: true}, {Attempt: f.start.Run, Attests: true},
	})
	failed := report.Facts{Summary: "K's integrated work fails F's tests.", Verdict: "fail", Commit: fHead,
		FailedTasks: []string{"k"}, Body: "{}"}
	failure := submitTypedPlanReport(t, client, tester.worker, tester.start, failed)
	kept, err := client.RunReportReceipt(t.Context(), issue, tester.start.Run, failure.ID)
	if err != nil || kept.ID != failure.ID || !kept.ForLaunch(issue, tester.start.Run, tester.start.Launch, tester.saved.Session) ||
		!kept.Facts.SameAs(failed) {
		t.Fatalf("Dispatch did not keep F's failed report %s with verdict fail at %s naming only k: %+v (%v)", failure.ID, fHead, kept, err)
	}
	tester.worker.endTurn()
	recordAttestationCheck(r, fHead, "fail")
	awaitAttestationCheck(r, client, fHead, "no", "fail")
	defect := dispatch.WorkflowDefect{Attempt: k.start.Run, Receipt: failure.ID}
	var recorded dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to decide F's failed test report", func() bool {
		recorded = readTypedPlan(t, client, issue)
		attempt := attestationAttempt(t, recorded, tester.start.Run)
		return attempt.Report != nil && attempt.Report.ID == failure.ID && attempt.Decision != "" && attempt.Decision != "waiting"
	})
	if slices.ContainsFunc(recorded.FailureRounds, func(round dispatch.WorkflowFailureRound) bool {
		return slices.Contains(round.Failed, k.start.Run)
	}) {
		var retry dispatch.WorkflowAttempt
		if testwait.Holds(stepRecordsWait, testwait.Poll, func() bool {
			snapshot := readTypedPlan(t, client, issue)
			slot := typedPlanSlot(t, snapshot, "k")
			if slot.Attempt == "" || slot.Attempt == k.start.Run {
				return false
			}
			retry = attestationAttempt(t, snapshot, slot.Attempt)
			return len(retry.Launches) != 0 && retry.Launches[0].Session != ""
		}) {
			t.Fatalf("K ran again after its qualifying outside integration: new attempt %s launched in session %s", retry.ID, retry.Launches[0].Session)
		}
		t.Fatal("Dispatch put integrated K in a failure round but no retry launched")
	}
	requireOutsideMergeKStays(r, recorded, k, kStarts, kLaunches, "after F's tester failed")
	if !slices.Equal(recorded.Defects, []dispatch.WorkflowDefect{defect}) {
		t.Fatalf("the failure against integrated K recorded defects %+v, want only %+v", recorded.Defects, defect)
	}

	notice := receiveDefectNotice(t, inbox, failure.ID)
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
		relayed.Event.IssueKey != issue || relayed.Delivery.Mode != "aside" || relayed.Delivery.Target != "session:"+architect.session {
		t.Fatalf("the architect's session received %q, want an aside delivery of a comment on %s to %s (%v)",
			notice.text(), issue, architect.session, err)
	}
	body := relayed.Event.Payload.Body
	if !strings.Contains(body, k.start.Run) || !strings.Contains(body, kMerge) {
		t.Fatalf("the defect the architect's session received does not name both K's attempt %s and its merge %s: %q", k.start.Run, kMerge, body)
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
	const mergerID = "f-merge"
	retro := takeAttestationTask(r, client, retroID, claim.RoleRetro, fHead, fPull)
	retro.submit(t, client, report.Facts{Summary: "Reviewed how F's plan ran.", Rating: new(4),
		RatingReason: new("The tester traced the failure to K's integrated work.")})
	retro.worker.endTurn()
	var mergeable dispatch.WorkflowSnapshot
	if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
		mergeable = readTypedPlan(t, client, issue)
		i := slices.IndexFunc(mergeable.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == mergerID })
		if i < 0 {
			return false
		}
		slot := mergeable.Tasks[i]
		return slot.Ready || slot.Attempt != ""
	}) {
		t.Fatalf("F's merge task %s neither became ready nor was taken after F's retro and the failure against integrated K: checks %+v, tasks %+v",
			mergerID, mergeable.Checks, mergeable.Tasks)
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
		t.Fatalf("the architect's own selection of the next change = %d %s, want 200", status, body)
	}
	selected := readTypedPlan(t, client, issue)
	requireNextChangeFixes(t, selected, artifact, failure.ID, "after the architect recorded the next change")
	implementers := taskRoleRuntimeStarts(r, claim.RoleImplementer)
	requireFixHeld(r, client, implementers, defect, "before F's merge task reports")

	merger := takeAttestationTask(r, client, mergerID, claim.RoleMerger, fHead, fPull)
	requireFixHeld(r, client, implementers, defect, "while F's merge task runs")
	target := mergebottest.ProtectedPull{Issue: issue, Repo: liveRepo, Head: fHead, HeadRef: fBranch, Base: "main", BaseSHA: kMerge, Number: fPull}
	protected.setTarget(target)
	fMerge, err := mergebottest.LandProtected(t, r.dispatch.database, r.githubURL, target)
	checks, merges := protected.counts()
	if err != nil {
		t.Fatalf("F did not land through the protected pull request merge route (%d check posts, %d squash requests): %v", checks, merges, err)
	}
	if checks != 1 || merges != 1 {
		t.Fatalf("protected gate authorized %d check posts and observed %d squash requests for %s#%d at %s, want one each",
			checks, merges, target.Repo, target.Number, target.Head)
	}
	var finishedPull map[string]any
	r.hub("merge", http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, fPull), nil, http.StatusOK, &finishedPull)
	if finishedPull["merged"] != true || finishedPull["merge_commit_sha"] != fMerge || r.repo.Head(t, "main") != fMerge {
		t.Fatalf("the protected pull write returned %s without delivering F on main: %+v", fMerge, finishedPull)
	}
	t.Logf("merge-bot authorized and squash merged %s#%d at %s into main at %s", target.Repo, target.Number, target.Head, fMerge)
	finalized := outsideMergeFinalization(r, listener, finishedPull, fHead, fMerge, fPull)
	beforeReport := requireFixHeld(r, client, implementers, defect, "after F's protected merge while its current merger has no report")
	activeMerger := attestationAttempt(t, beforeReport, merger.start.Run)
	deliveredF := attestationAttempt(t, beforeReport, f.start.Run)
	if !deliveredF.Delivered || !activeMerger.Current || activeMerger.Report != nil {
		t.Fatalf("after protected merge %s, F is delivered %t and its merger is current %t with report %+v, want a current merger with no report for delivered F",
			fMerge, deliveredF.Delivered, activeMerger.Current, activeMerger.Report)
	}
	merged := merger.submit(t, client, report.Facts{Summary: "Merged F.", Commit: fHead,
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: fPull, MergeCommit: fMerge}})
	merger.worker.endTurn()
	done := readTypedPlan(t, client, issue)
	if !attestationAttempt(t, done, f.start.Run).Delivered {
		t.Fatalf("F's merge task did not deliver F at its protected merge %s: %+v", fMerge, attestationAttempt(t, done, f.start.Run))
	}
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

	if !testwait.Holds(stepRecordsWait, testwait.Poll, func() bool {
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
	var grantSeq int64
	if err := provider.QueryRow(t.Context(), `select (task->>'team_seq')::bigint from workflow_task_attempts
		where issue_key = $1 and id = $2::uuid`, issue, fix.start.Run).Scan(&grantSeq); err != nil {
		t.Fatalf("read the stored grant sequence of fix attempt %s: %v", fix.start.Run, err)
	}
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

func receiveDefectNotice(t *testing.T, inbox <-chan idleRigEnvelope, receipt string) idleRigEnvelope {
	t.Helper()
	timer := time.NewTimer(stepRecordsWait)
	defer timer.Stop()
	for {
		select {
		case envelope := <-inbox:
			if strings.Contains(envelope.text(), receipt) {
				if envelope.EventID == "" {
					t.Fatalf("the Envoy relay of defect report %s has no event ID", receipt)
				}
				return envelope
			}
		case <-timer.C:
			t.Fatalf("the architect's session received no Envoy relay naming defect report %s", receipt)
		}
	}
}

func requireOutsideMergeKStays(r *tasksRig, view dispatch.WorkflowSnapshot, k attestationTask, starts int, launches []dispatch.WorkflowLaunch, stage string) {
	t := r.t
	t.Helper()
	slot, kept := typedPlanSlot(t, view, "k"), attestationAttempt(t, view, k.start.Run)
	if slot.Attempt != k.start.Run || slot.Ready || slot.LaunchReady || len(taskAttempts(view, "k")) != 1 || !kept.Delivered ||
		len(view.FailureRounds) != 0 {
		t.Fatalf("K returned or started again %s: slot %+v, %d attempts of K, delivered %t, rounds %+v",
			stage, slot, len(taskAttempts(view, "k")), kept.Delivered, view.FailureRounds)
	}
	if got := launchesOfToken(r.rt, k.worker.token); got != starts || !reflect.DeepEqual(kept.Launches, launches) {
		t.Fatalf("K's launch history changed %s: %d runtime starts, want %d; Dispatch launches %+v, want %+v",
			stage, got, starts, kept.Launches, launches)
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
		if slot.ID == "f-merge" && slot.Serves != nil && *slot.Serves == fKey {
			forF++
		}
		if slot.Serves != nil && *slot.Serves == kKey {
			forK++
		}
	}
	if forF != 1 || forK != 0 || all != 1 {
		t.Fatalf("the workflow holds %d merge tasks, %d for F and %d for K, want exactly one for F and none for K: %+v", all, forF, forK, view.Tasks)
	}
	if !slices.ContainsFunc(view.Plan.Tasks, func(task dispatch.WorkflowTask) bool {
		return task.ID == "f-merge" && task.Role == string(claim.RoleMerger)
	}) {
		t.Fatalf("F's merger does not have its own task in the selected plan: %+v", view.Plan)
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

func requireFixHeld(r *tasksRig, client *dispatch.HTTPClient, implementers int, defect dispatch.WorkflowDefect, stage string) dispatch.WorkflowSnapshot {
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
	return after
}

type outsideMergeWrites struct {
	mu             sync.Mutex
	target         mergebottest.ProtectedPull
	checks, merges int
}

func (g *outsideMergeWrites) setTarget(target mergebottest.ProtectedPull) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.target = target
}

func (g *outsideMergeWrites) handle(w http.ResponseWriter, req *http.Request) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	target := g.target
	switch {
	case req.Method == http.MethodPost && req.URL.Path == "/repos/"+liveRepo+"/check-runs":
		var post struct {
			Head       string `json:"head_sha"`
			Conclusion string `json:"conclusion"`
			Name       string `json:"name"`
			ExternalID string `json:"external_id"`
		}
		if err := json.NewDecoder(req.Body).Decode(&post); err != nil || target.Head == "" || post.Head != target.Head ||
			post.Conclusion != "success" || post.Name != "merge-bot" || req.Header.Get("Authorization") != mergebottest.CheckBearer ||
			post.ExternalID != fmt.Sprintf("%s#%d@%s", target.Repo, target.Number, target.Head) {
			http.Error(w, "merge-bot success did not authorize the expected pull and head", http.StatusForbidden)
			return true
		}
		g.checks++
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":501}`)
		return true
	case req.Method == http.MethodPut && strings.HasSuffix(req.URL.Path, "/merge"):
		g.merges++
		body, err := io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(body))
		var merge struct {
			Head string `json:"sha"`
		}
		if err != nil || json.Unmarshal(body, &merge) != nil || merge.Head != target.Head || g.checks != 1 ||
			req.URL.Path != fmt.Sprintf("/repos/%s/pulls/%d/merge", target.Repo, target.Number) ||
			req.Header.Get("Authorization") != mergebottest.LandBearer {
			http.Error(w, "merge write has no matching protected gate authorization", http.StatusForbidden)
			return true
		}
	}
	return false
}

func (g *outsideMergeWrites) counts() (int, int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.checks, g.merges
}

func mergeThroughRepositoryWebhook(r *tasksRig, listener *idleRigListener, branch, head string, number int) (string, int64) {
	t := r.t
	t.Helper()
	pullPath := fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number)
	var pull map[string]any
	r.hub("merge", http.MethodGet, pullPath, nil, http.StatusOK, &pull)
	merged := mergeAttestationInput(r, "main", branch)
	r.hub("merge", http.MethodPatch, pullPath, map[string]string{"state": "closed"}, http.StatusOK, nil)
	r.githubMu.Lock()
	r.merged[number] = merged
	r.githubMu.Unlock()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	pull["state"], pull["merged"], pull["merge_commit_sha"] = "closed", true, merged
	pull["merged_at"], pull["closed_at"], pull["updated_at"] = now, now, now
	return merged, outsideMergeFinalization(r, listener, pull, head, merged, number)
}

func outsideMergeFinalization(r *tasksRig, listener *idleRigListener, pull map[string]any, head, merged string, number int) int64 {
	t := r.t
	t.Helper()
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
