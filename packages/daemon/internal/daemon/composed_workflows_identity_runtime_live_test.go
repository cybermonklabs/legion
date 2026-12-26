//go:build e2e && composed_identity_runtime

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func init() {
	composedIdentityRuntime = composedIdentityOnScheduler
}

func composedIdentityOnScheduler(t *testing.T) {
	t.Helper()
	f := newComposedOutside(t, "identity")
	d := identityDispatch{rig: f.home, client: f.clients[f.home]}
	parent := f.issue(f.home, "Parser release", "backlog", "")
	child := f.issue(f.home, "Original parser work", "backlog", parent.Key)
	listener := f.deliveryListener()
	pull := f.openDeliveryPull(listener, child.Key, "original-parser", "main")
	bad := f.gitHome.Commit(t, pull.branch, map[string]string{"parse.txt": "incorrect\n"}, "Produce the incorrect parser output")
	pull = observeIdentityPullHead(t, f, listener, pull, bad)

	parentDoc := f.home.uploadDocument(parent.Key, "plan.md", fmt.Sprintf(
		":::plan_task{#%s issue=%q}\nBuild the parser in its existing issue.\n:::\n", identityReference, "dispatch://"+child.Key))
	parentPlan := uuid.NewString()
	selectParent := func(label string) {
		f.selectAs(label, composedTeam{rig: f.home}, parent.Key, parentPlan, composedPlanBody("owner", parentDoc, 1,
			map[string]any{"id": identityReference, "role": "implementer", "merges": false, "child_issue": child.Key}), http.StatusOK)
	}
	selectParent("parent-binding")
	selected := d.read(parent.Key)
	if selected.Plan.ID != parentPlan || len(selected.Plan.Tasks) != 1 || selected.Plan.Tasks[0].ChildIssue != child.Key {
		t.Fatalf("the parent plan did not bind the actual original child %s: %+v", child.Key, selected)
	}
	composedCapture(t, "identity-parent-binding.json", selected)

	const check, program = "parser-production", "parser"
	verification := f.home.uploadDocument(child.Key, "verification.md",
		":::check{#parser-production when=\"after_merge\" subject=\"production\" program=\"parser\"}\nThe deployed parser returns the corrected output.\n:::\n")
	f.home.approve(verification)
	const workPlan = ":::plan_task{#parser}\nImplement the parser.\n:::\n\n:::plan_task{#inspect-parser}\nCheck the actual parser output.\n:::\n"
	childDoc := f.home.uploadDocument(child.Key, "plan.md", workPlan)
	f.ownerPlan("child-plan", child.Key, childDoc, 1,
		map[string]any{"id": identityWork, "role": "implementer", "merges": true, "repository": composedSourceRepo, "pull_request": pull.number},
		map[string]any{"id": identityReview, "role": "reviewer", "attests": []string{identityWork}, "needs": []string{identityWork}})
	f.home.boot()
	f.admitWithApprovedSpec(f.home, parent)
	childApproval := f.home.approve(child.PrimaryArtifactID)
	composedCapture(t, "identity-approved-spec-"+child.Key+".json", childApproval)
	f.home.addLabel(child.Key, asPerson, "legion")
	setDispatchStatus(t, f.home.baseURL, child.Key, "todo")
	settled(t, f.home.d, "admit the selected child "+child.Key, func(state api.State) bool {
		return slices.Contains(state.Admission.Active, child.Key)
	})
	awaitDispatchStatus(t, f.home.baseURL, child.Key, "in_progress")
	custody := openOutboxStore(t, f.home.pool)
	workers := map[claim.Token]composedWorker{}
	start := func(role claim.Role, slug, previous string) composedWorker {
		t.Helper()
		worker := startIdentityWorker(t, f, d, custody, workers, child.Key, slug, role, previous)
		workers[worker.start.Claim] = worker
		return worker
	}
	original := start(claim.RoleImplementer, identityWork, "")
	browser := d.startIdentityCloseBrowser()
	browser.send(t, map[string]any{
		"parent": parent.Key, "child": child.Key, "parentTask": identityReference,
		"workTask": identityWork, "reviewTask": identityReview, "check": check, "original": original.start,
	})
	browser.await(t, "opened")
	originalReceipt := f.report(original, report.Facts{Summary: "First parser revision", Commit: bad, Body: `{}`, PullRequest: pull.result()})
	review := start(claim.RoleReviewer, identityReview, "")
	assertIdentityGitOutput(t, f, bad, "incorrect\n")
	f.call("identity-before-review-failure", http.MethodGet, identityIssuePath(child.Key)+"/workflow", nil, http.StatusOK)
	failure := f.report(review, report.Facts{Summary: "Parser produced incorrect output", Commit: bad, Verdict: "fail",
		Body: `{"file":"parse.txt","expected":"correct"}`})
	f.call("identity-after-review-failure", http.MethodGet, identityIssuePath(child.Key)+"/workflow", nil, http.StatusOK)
	browser.send(t, failure)
	browser.await(t, "failed")
	replacement := start(claim.RoleImplementer, identityWork, original.start.Attempt)
	assertIdentityRetry(t, original.start, replacement.start)
	browser.send(t, replacement.start)
	browser.await(t, "replacement")
	selectParent("parent-binding-replay")
	identityReplayTaskNotification(t, f, child.Key)
	if replay := d.read(parent.Key); replay.Plan.ID != selected.Plan.ID || replay.slot(t, identityReference).Key != selected.slot(t, identityReference).Key {
		t.Fatalf("repeating the parent binding changed its original task: %+v", replay)
	}
	starts := []composedWorkerStart{original.start, review.start, replacement.start}
	reports := []report.Receipt{originalReceipt, failure}
	assertIdentityStarts(t, f, custody, parent.Key, selected.slot(t, identityReference).Key, child.Key, "replayed", 2, 1, starts, reports)
	fixed := f.gitHome.Commit(t, pull.branch, map[string]string{"parse.txt": "correct\n"}, "Correct the parser output")
	pull = observeIdentityPullHead(t, f, listener, pull, fixed)
	assertIdentityGitOutput(t, f, fixed, "correct\n")
	wrong := f.registerRole(f.home, "identity-other-"+uuid.NewString(), 1)
	assertIdentityOtherProcess(t, f, child.Key, replacement.start, wrong)
	finished := f.submitWorkerReport(replacement, composedWorkerReportInput{
		Facts:  report.Facts{Summary: "Corrected parser output", Commit: fixed, Body: `{"file":"parse.txt","actual":"correct"}`, PullRequest: pull.result()},
		Replay: true, OtherSession: wrong.session, OtherSubject: wrong.subject, OtherKeyDir: wrong.keyDir,
	})
	secondReview := start(claim.RoleReviewer, identityReview, review.start.Attempt)
	assertIdentityRetry(t, review.start, secondReview.start)
	reviewPath := identityIssuePath(child.Key) + "/runs/" + failure.Run + "/reports/" + failure.ID
	wantReview := fmt.Sprintf("%s at revision %s.\n\n%s\n\n%s", reviewPath, failure.Commit, failure.Summary, failure.Body)
	if secondReview.precedingReview != wantReview {
		t.Fatalf("replacement review did not receive the prior report at its exact revision: got %q, want %q", secondReview.precedingReview, wantReview)
	}
	composedCapture(t, "identity-preceding-review.json", map[string]string{
		"attempt": secondReview.start.Attempt, "delivery": secondReview.start.Delivery, "preceding_review": secondReview.precedingReview,
	})
	passed := f.submitWorkerReport(secondReview, composedWorkerReportInput{
		Facts:  report.Facts{Summary: "Parser replacement passes review", Commit: fixed, Verdict: "pass", Body: `{}`},
		Replay: true,
	})
	starts = append(starts, secondReview.start)
	reports = append(reports, finished, passed)
	assertIdentityStarts(t, f, custody, parent.Key, selected.slot(t, identityReference).Key, child.Key, "reviewed", 2, 2, starts, reports)
	before := d.read(child.Key)
	old := identityAttemptOf(t, before, originalReceipt)
	failed := identityAttemptOf(t, before, failure)
	replaced := identityAttemptOf(t, before, finished)
	passing := identityAttemptOf(t, before, passed)
	if old.Current || failed.Current || failed.Decision != "fail" || passing.Previous != failed.ID || passing.Decision != "pass" ||
		replaced.Previous != old.ID || !replaced.Current || !replaced.PassStands || replaced.Delivered {
		t.Fatalf("the child's original work and its failed and replacement reports do not agree: %+v", before)
	}
	composedCapture(t, "identity-scheduler-starts.json", starts)
	composedCapture(t, "identity-scheduler-reports.json", reports)
	d.legacyControl(child.Key, before)
	d.readComposedSteps(parent.Key, selected, before)

	landed := f.landDeliveryPull(listener, "protected-containing-merge", pull, true)
	deployed := serveIdentityDeployment(t, f, landed.Merge)
	deployment := identityRequest[struct {
		Deploy struct {
			Commit  string `json:"commit"`
			Program string `json:"program"`
		} `json:"deploy"`
	}](t, scratchDispatchClient, f.board.base, http.MethodPost, "/api/v1/deploys",
		map[string]string{"repo": landed.Repository, "program": program, "commit": landed.Merge}, signedInAsThePerson, http.StatusCreated)
	if deployment.Deploy.Commit != landed.Merge || deployment.Deploy.Program != program {
		t.Fatalf("the recorded deployment did not name %s at %s: %+v", program, landed.Merge, deployment)
	}
	fixture := identityCloseFixture{
		Pull: identityProtectedPull{Repository: landed.Repository, Number: landed.Number, Head: landed.Head, Merge: landed.Merge,
			State: landed.State, Base: landed.Base, Protected: landed.Protected},
		Check: check, Program: program,
		ObservePass: func() string {
			response, err := deployed.Client().Get(deployed.URL + "/parse")
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil || response.StatusCode != http.StatusOK || response.Header.Get("X-Parser-Revision") != landed.Merge || string(body) != "correct\n" {
				t.Fatalf("production smoke read %s at %s: %q (%v)", response.Status, response.Header.Get("X-Parser-Revision"), body, err)
			}
			composedCapture(t, "identity-production-observation.json", map[string]any{
				"commit": landed.Merge, "program": program, "status": response.StatusCode, "output": string(body),
			})
			result := identityRequest[struct {
				Result identityProductionResult `json:"result"`
			}](t, scratchDispatchClient, f.board.base, http.MethodPost, "/api/v1/issues/"+child.Key+"/results",
				map[string]string{"check": check, "verdict": "pass", "commit": landed.Merge,
					"observed": "The deployed parser returned the corrected output from the containing merge"}, signedInAsThePerson, http.StatusCreated)
			return result.Result.ID
		},
	}
	d.verifyIdentityClose(parent.Key, selected, d.read(child.Key), fixture, browser)
	assertIdentityStarts(t, f, custody, parent.Key, selected.slot(t, identityReference).Key, child.Key, "verified", 2, 2, starts, reports)
	composedCapture(t, "identity-complete.json", map[string]any{"case": "identity", "complete": true,
		"parent": parent.Key, "child": child.Key, "original_attempt": original.start.Attempt,
		"replacement_attempt": replacement.start.Attempt, "recorded_revision": fixed, "delivered_revision": landed.Merge,
		"work_starts": 2, "review_starts": 2, "parent_starts": 0,
	})
}

func startIdentityWorker(t *testing.T, f *composedOutside, d identityDispatch, custody *store.Store, workers map[claim.Token]composedWorker,
	child, slug string, role claim.Role, previous string) composedWorker {
	t.Helper()
	var saved store.SavedTaskLaunch
	var spawn runtime.SpawnSpec
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "recorded "+string(role)+" launch for "+child+"/"+slug, func() bool {
		slot := d.read(child).slot(t, slug)
		if slot.Attempt == "" || slot.Attempt == previous {
			return false
		}
		launch, found, err := custody.LatestTaskLaunch(t.Context(), child, slot.Key, slot.Attempt)
		if err != nil {
			t.Fatal(err)
		}
		if !found || launch.ProcessGeneration == 0 {
			return false
		}
		if launch.Launch != 1 || launch.EndedAt != nil {
			t.Fatalf("canonical %s attempt %s did not keep its first live launch: %+v", slug, slot.Attempt, launch)
		}
		saved = launch
		if existing, ok := workers[saved.Claim]; ok {
			if saved.ProcessGeneration != existing.start.Generation || existing.start.Role != role {
				t.Fatalf("canonical launch changed the process of claim %s: %+v after %+v", saved.Claim, saved, existing.start)
			}
			return saved.Session != ""
		}
		if saved.Session != "" {
			t.Fatalf("canonical launch was assigned to an unobserved worker: %+v", saved)
		}
		for _, call := range f.home.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == saved.Claim &&
				call.Spec.Generation == saved.ProcessGeneration && call.Spec.Issue == child && call.Spec.Role == role {
				spawn = call.Spec
				return spawn.BootToken != ""
			}
		}
		return false
	})
	worker, reused := workers[saved.Claim]
	if reused {
		if saved.Session != worker.start.Session {
			t.Fatalf("canonical launch was assigned to %s, the observed process for %s is %s", saved.Session, saved.Claim, worker.start.Session)
		}
		worker = f.continueWorker(worker)
	} else {
		worker = f.connectWorker(f.home, spawn, saved, true)
	}
	start := worker.start
	bound, found, err := custody.LatestTaskLaunch(t.Context(), saved.Issue, saved.Task, saved.Attempt)
	if err != nil || !found || bound.EndedAt != nil || bound.Session != start.Session || bound.Claim != start.Claim ||
		bound.ProcessGeneration != start.Generation || bound.BindingID != start.Delivery || bound.BindingID != saved.BindingID ||
		bound.Issue != start.Issue || bound.Task != start.Task || bound.Attempt != start.Attempt || bound.Launch != start.Launch {
		t.Fatalf("authorized prompt %+v did not match the stored process and delivery for %+v: %+v (%v)", start, saved, bound, err)
	}
	var startedAt time.Time
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the daemon to record the shim start for "+start.Delivery, func() bool {
		current, found, err := custody.ReadClaim(t.Context(), start.Claim)
		if err != nil {
			t.Fatal(err)
		}
		pending := current.Pending
		if !found || current.State != supervise.StateWorking || current.Session != start.Session || current.Generation != start.Generation ||
			pending == nil || pending.ID != start.Delivery || pending.TaskLaunch == nil || *pending.TaskLaunch != bound.TaskLaunch {
			return false
		}
		startedAt = pending.ConfirmedAt
		return !startedAt.IsZero()
	})
	composedCapture(t, "identity-delivery-"+start.Attempt+".json", map[string]any{"start": start, "confirmed_at": startedAt})
	body := f.call("bound-"+start.Attempt, http.MethodGet, identityIssuePath(child)+"/workflow", nil, http.StatusOK)
	var workflow dispatch.WorkflowSnapshot
	if err := json.Unmarshal(body, &workflow); err != nil {
		t.Fatal(err)
	}
	if workflow.Issue != child {
		t.Fatalf("bound workflow identified %s, want %s", workflow.Issue, child)
	}
	if !slices.ContainsFunc(workflow.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.ID == slug && slot.Key == start.Task && slot.Attempt == start.Attempt && slot.Role == string(role)
	}) {
		t.Fatalf("Dispatch no longer selects %s attempt %s in %s", slug, start.Attempt, child)
	}
	attempt, found := taskAttemptOf(workflow, start.Attempt)
	if !found || !attempt.Current || attempt.Task != slug || attempt.TaskKey != start.Task || attempt.Previous != previous ||
		attempt.Definition.Role != string(role) || len(attempt.Launches) != 1 || attempt.Launches[0].Number != start.Launch ||
		attempt.Launches[0].Session != start.Session || attempt.Launches[0].Retired || attempt.Launches[0].Placement == nil {
		t.Fatalf("Dispatch did not bind the selected %s attempt to the process that received delivery %s: %+v", slug, start.Delivery, attempt)
	}
	return worker
}

func assertIdentityRetry(t *testing.T, previous, next composedWorkerStart) {
	t.Helper()
	if next.Task != previous.Task || next.Attempt == previous.Attempt || next.Delivery == previous.Delivery {
		t.Fatalf("replacement %+v did not keep the task and change its attempt and delivery from %+v", next, previous)
	}
	if next.Session == previous.Session && (next.PID != previous.PID || next.StartTicks != previous.StartTicks ||
		next.Claim != previous.Claim || next.Generation != previous.Generation) {
		t.Fatalf("the same worker session changed its process identity: %+v after %+v", next, previous)
	}
}

func serveIdentityDeployment(t *testing.T, f *composedOutside, merge string) *httptest.Server {
	t.Helper()
	output, err := exec.CommandContext(t.Context(), "git", "--git-dir", f.gitHome.Dir(), "show", merge+":parse.txt").Output()
	if err != nil {
		t.Fatalf("materialize deployed parser %s: %v", merge, err)
	}
	filename := filepath.Join(t.TempDir(), "parse.txt")
	if err := os.WriteFile(filename, output, 0o600); err != nil {
		t.Fatal(err)
	}
	routes := http.NewServeMux()
	routes.HandleFunc("GET /parse", func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("X-Parser-Revision", merge)
		http.ServeFile(w, request, filename)
	})
	server := httptest.NewServer(routes)
	t.Cleanup(server.Close)
	return server
}

type identityOtherStart struct {
	URL     string `json:"url"`
	Session string `json:"session"`
}

func assertIdentityOtherProcess(t *testing.T, f *composedOutside, child string, launch composedWorkerStart, other *rigRole) {
	t.Helper()
	route := fmt.Sprintf("%s%s/runs/%s/launches/%d?task=%s", f.origin, identityIssuePath(child), launch.Attempt, launch.Launch, url.QueryEscape(launch.Task))
	body, err := json.Marshal(identityOtherStart{URL: route, Session: other.session})
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(testwait.Context(t), binary, "-test.run=^TestComposedIdentityOtherProcess$", "-test.count=1")
	command.Dir = other.home
	command.Env = append(os.Environ(), "LEGION_E2E_IDENTITY_OTHER_PROCESS=1", "HOME="+other.home,
		cipherclient.BrokerURLVar+"="+f.broker.URL, cipherclient.IdentityVar+"="+cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar+"="+other.subject, cipherclient.KeyDirVar+"="+other.keyDir)
	command.Stdin = bytes.NewReader(body)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("another process was not refused eligibility for %s: %v\n%s", launch.Attempt, err, output)
	}
	if command.Process.Pid == launch.PID || other.session == launch.Session {
		t.Fatalf("the eligibility refusal did not use a distinct process and session from %+v", launch)
	}
	composedCapture(t, "identity-other-worker.json", map[string]any{
		"issue": child, "attempt": launch.Attempt, "launch": launch.Launch,
		"legitimate_pid": launch.PID, "legitimate_session": launch.Session,
		"other_pid": command.Process.Pid, "other_session": other.session, "output": string(output),
	}, f.origin, "http://dispatch.example")
}

func TestComposedIdentityOtherProcess(t *testing.T) {
	if os.Getenv("LEGION_E2E_IDENTITY_OTHER_PROCESS") == "" {
		t.Skip("the identity driver supplies a separate process credential")
	}
	var input identityOtherStart
	if err := json.NewDecoder(os.Stdin).Decode(&input); err != nil {
		t.Fatal(err)
	}
	transport, err := composedRoleTransport(os.Getenv(cipherclient.BrokerURLVar), input.Session, os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: transport, Timeout: 20 * time.Second}
	response, err := client.Get(input.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var refusal struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(response.Body).Decode(&refusal); err != nil || response.StatusCode != http.StatusForbidden || refusal.Code != "RUN_REPORT_FORBIDDEN" {
		t.Fatalf("worker %s received HTTP %d %s: %v", input.Session, response.StatusCode, refusal.Code, err)
	}
	fmt.Printf("Process %d, session %s: HTTP %d %s\n", os.Getpid(), input.Session, response.StatusCode, refusal.Code)
}

func observeIdentityPullHead(t *testing.T, f *composedOutside, listener *statesListener, pull composedPull, sha string) composedPull {
	t.Helper()
	if sha == "" || sha == pull.head || f.gitHome.Head(t, pull.branch) != sha {
		t.Fatalf("pull %d has no new Git head on %s: %s", pull.number, pull.branch, sha)
	}
	head, ok := pull.object["head"].(map[string]any)
	if !ok {
		t.Fatalf("pull %d has no source head: %+v", pull.number, pull.object)
	}
	pull.object = maps.Clone(pull.object)
	updated := maps.Clone(head)
	updated["sha"] = sha
	pull.object["head"] = updated
	pull.object["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	pull.head = sha
	f.deliveryObservation(listener, "synchronize", pull, pull.object)
	return pull
}

func assertIdentityGitOutput(t *testing.T, f *composedOutside, sha, want string) {
	t.Helper()
	output, err := exec.CommandContext(t.Context(), "git", "--git-dir", f.gitHome.Dir(), "show", sha+":parse.txt").Output()
	if err != nil || string(output) != want {
		t.Fatalf("parser output at %s = %q (%v), want %q", sha, output, err, want)
	}
}

func identityReplayTaskNotification(t *testing.T, f *composedOutside, issue string) {
	t.Helper()
	ctx := testwait.Context(t)
	connection, err := nats.Connect(f.board.natsURL)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	js, err := jetstream.New(connection)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	subject := "notifications.dispatch.issue." + f.home.cfg.Project + "." + issue + "." + report.TaskChangedEvent
	var original *jetstream.RawStreamMsg
	testwait.Eventually(t, "Dispatch's original task-change notification for "+issue, func() bool {
		var err error
		original, err = stream.GetLastMsgForSubject(ctx, subject)
		return err == nil && original != nil && original.Sequence > 0 && len(original.Data) > 0
	})
	dispatchHandled(t, js, f.home.cfg.Project, original.Sequence)
	replay, err := js.Publish(ctx, original.Subject, original.Data)
	if err != nil || replay.Sequence <= original.Sequence {
		t.Fatalf("replay of task notification %d was not stored: %+v (%v)", original.Sequence, replay, err)
	}
	dispatchHandled(t, js, f.home.cfg.Project, replay.Sequence)
	composedCapture(t, "identity-scheduler-replay.json", map[string]any{
		"issue": issue, "subject": subject, "first_stream_sequence": original.Sequence, "replay_stream_sequence": replay.Sequence,
	})
}

func assertIdentityStarts(t *testing.T, f *composedOutside, custody *store.Store, parent, bound, child, phase string,
	work, review int, starts []composedWorkerStart, receipts []report.Receipt) {
	t.Helper()
	if len(starts) != work+review {
		t.Fatalf("child %s delivered starts: %+v, want %d work and %d review", child, starts, work, review)
	}
	byClaim := map[claim.Token]composedWorkerStart{}
	attempts := map[string]composedWorkerStart{}
	deliveries := map[string]bool{}
	taskCounts := map[string]int{}
	delivered := map[claim.Role]int{}
	for _, start := range starts {
		if start.Issue != child || attempts[start.Attempt].Attempt != "" || deliveries[start.Delivery] {
			t.Fatalf("unexpected issue or duplicate attempt or delivery in starts: %+v", start)
		}
		if prior, ok := byClaim[start.Claim]; ok && (start.PID != prior.PID || start.StartTicks != prior.StartTicks ||
			start.Session != prior.Session || start.Generation != prior.Generation || start.Role != prior.Role) {
			t.Fatalf("claim %s started a second process: %+v after %+v", start.Claim, start, prior)
		}
		byClaim[start.Claim] = start
		attempts[start.Attempt] = start
		deliveries[start.Delivery] = true
		taskCounts[start.Task]++
		delivered[start.Role]++
	}
	if delivered[claim.RoleImplementer] != work || delivered[claim.RoleReviewer] != review {
		t.Fatalf("child %s delivered start counts: %+v, want %d work and %d review", child, delivered, work, review)
	}
	for task, count := range taskCounts {
		launches, err := custody.TaskLaunches(t.Context(), child, task)
		if err != nil {
			t.Fatalf("read child %s task %s launches: %v", child, task, err)
		}
		for _, launch := range launches {
			start, ok := attempts[launch.Attempt]
			if !ok || launch.Task != start.Task || launch.Launch != start.Launch || launch.BindingID != start.Delivery ||
				launch.Claim != start.Claim || launch.Session != start.Session || launch.ProcessGeneration != start.Generation {
				t.Fatalf("child %s has a launch with no matching delivered start: %+v", child, launch)
			}
		}
		if len(launches) != count {
			t.Fatalf("child %s task %s has %d stored launches, want %d", child, task, len(launches), count)
		}
	}
	wantReceipts := len(starts)
	if phase == "replayed" {
		wantReceipts--
	}
	if len(receipts) != wantReceipts {
		t.Fatalf("child %s had %d accepted receipts, want %d at %s", child, len(receipts), wantReceipts, phase)
	}
	receiptIDs := map[string]string{}
	for i, receipt := range receipts {
		start := starts[i]
		if receipt.Status != report.Accepted || !receipt.ForLaunch(child, start.Attempt, start.Launch, start.Session) || receiptIDs[receipt.ID] != "" {
			t.Fatalf("delivery %s had no unique accepted receipt for %+v: %+v", start.Delivery, start, receipt)
		}
		receiptIDs[receipt.ID] = start.Delivery
	}
	parentLaunches, err := custody.TaskLaunches(t.Context(), parent, bound)
	if err != nil || len(parentLaunches) != 0 {
		t.Fatalf("parent reference recorded a launch of its own for %s: %+v (%v)", bound, parentLaunches, err)
	}
	processes := map[string]map[claim.Role][]claim.Token{"Spawn": {}, "Resume": {}}
	launched := map[claim.Token]bool{}
	for _, call := range f.home.rt.Calls() {
		if (call.Method != "Spawn" && call.Method != "Resume") || call.Spec.Role == claim.RoleArchitect {
			continue
		}
		if call.Spec.Issue == parent {
			t.Fatalf("parent reference launched its own process: %s", call.Spec.Claim)
		}
		if call.Spec.Issue != child || (call.Spec.Role != claim.RoleImplementer && call.Spec.Role != claim.RoleReviewer) {
			continue
		}
		held, err := store.TaskClaimHeld(t.Context(), f.home.pool, call.Spec.Claim)
		if err != nil || !held {
			t.Fatalf("original child launch %s has no durable task custody: %v", call.Spec.Claim, err)
		}
		if launched[call.Spec.Claim] {
			t.Fatalf("the scheduler started the same task claim twice: %s", call.Spec.Claim)
		}
		start, ok := byClaim[call.Spec.Claim]
		if !ok || call.Spec.Generation != start.Generation || call.Spec.Role != start.Role {
			t.Fatalf("child %s launched an unobserved task process: %s %s generation %d (%s)", child,
				call.Method, call.Spec.Claim, call.Spec.Generation, call.Spec.Role)
		}
		launched[call.Spec.Claim] = true
		processes[call.Method][call.Spec.Role] = append(processes[call.Method][call.Spec.Role], call.Spec.Claim)
	}
	if len(launched) != len(byClaim) {
		t.Fatalf("child %s triggered %d process starts for %d distinct claims that delivered work", child, len(launched), len(byClaim))
	}
	composedCapture(t, "identity-scheduler-count-"+phase+".json", map[string]any{
		"delivered": delivered, "processes": processes, "delivery_by_receipt": receiptIDs,
	})
}
