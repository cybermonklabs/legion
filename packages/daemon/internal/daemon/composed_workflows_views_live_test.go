//go:build e2e

package daemon

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	composedViewsProject    = "VIEWS"
	composedViewsRepo       = "acme/widgets"
	composedViewsParentTask = "parser"
	composedViewsTask       = "original-build"
	composedViewsCheckID    = "views-production"
	composedViewsCheckText  = "The deployed parser answers the fixture request at the merged commit."
	composedViewsStanding   = "No result"
	composedViewsDriver     = "packages/dispatch/e2e/composed-work-views.ts"
)

const composedViewsSocketLimit = 100

const composedViewsVerification = "# Verification\n\n:::check{#" + composedViewsCheckID +
	` run="Send the fixture request to the deployed parser at the merged commit." when="after_merge"}` + "\n" +
	composedViewsCheckText + "\n:::\n"

var composedViewsPages = []string{
	"parent-plan-open.png", "child-steps-open.png", "parent-plan-retry.png", "child-steps-retry.png",
	"parent-plan-complete.png", "child-steps-complete.png",
}

func composedViews(t *testing.T) {
	chromium := os.Getenv("LEGION_E2E_COMPOSED_CHROMIUM")
	if chromium == "" {
		t.Fatal("the views case requires the Chromium executable scripts/e2e/composed-workflows.sh names (COMPOSED_WORKFLOWS_CHROMIUM)")
	}
	root := liveCLICheckout(t)
	r := composedRigFor(t, nil, composedViewsProject, "views-")
	daemonSocket := filepath.Join(r.cfg.StateDir, streamSocket)
	if filepath.Dir(r.cfg.StateDir) != filepath.Clean(os.TempDir()) {
		t.Fatalf("daemon socket fell back outside the driver temporary directory %s: %s", os.TempDir(), daemonSocket)
	}
	composedSocketLength(t, "daemon", daemonSocket)

	operator := cliShell{t: t, dir: t.TempDir(), session: "composed-views", base: r.baseURL,
		token: r.mintPersonalToken("composed-views", "person")}
	out, code := operator.bun(nil, dispatchCLI(root), "project-update", "--project", composedViewsProject, "--default-mode", "a2")
	if code != 0 {
		t.Fatalf("dispatch project-update --default-mode a2 exited %d: %s %s", code, out.stdout, out.stderr)
	}
	composedCapture(t, "views-project-mode.json", map[string]any{"exit": code, "stdout": string(out.stdout), "stderr": string(out.stderr)})
	parent := r.create(asSession, "Service boundary", nil)
	child := r.create(asSession, "Parser implementation", nil)
	for _, key := range []string{parent.Key, child.Key} {
		if !strings.HasPrefix(key, composedViewsProject+"-") {
			t.Fatalf("Dispatch created %s outside the %s project the browser control selects", key, composedViewsProject)
		}
	}

	parentArchitect := composedAdmitA2(t, r, parent.Key)
	childArchitect := composedAdmitA2(t, r, child.Key)
	parentArchitect.claimIssue(t, r)
	parentArchitect.takeIn(t, child.Key)
	childArchitect.claimIssue(t, r)
	r.approve(r.uploadDocument(child.Key, "verification.md", composedViewsVerification))

	parentArchitect.decide(t, r, "the parent's plan with the child's sub-owned task", nil,
		composedViewsPlan(composedViewsParentTask, "The child issue builds the parser.", &engineevent.EnginePlanSubOwner{ChildIssue: child.Key}))
	childArchitect.decide(t, r, "the child's original plan", nil,
		composedViewsPlan(composedViewsTask, "Build the parser.", nil))
	requested, _ := childArchitect.decide(t, r, "the child's implementer request", nil, engineevent.EngineSessionRequestAction{
		ActionID: uuid.NewString(), Kind: "session_request", TaskID: composedViewsTask, Role: "implementer",
		Model: nil, AgentKey: nil, WorkLabel: "Build the parser", Brief: "Build the parser and report the fixture's document-only pass.",
		Checkout: engineevent.EngineCheckout{Repo: composedViewsRepo, Ref: "main"}, Inputs: []string{},
	})
	if len(requested.Actions) != 1 || requested.Actions[0].RequestID == nil {
		t.Fatalf("the implementer request answered no session request: %+v", requested)
	}
	request := *requested.Actions[0].RequestID
	work, body := composedRecord(t, r, parent.Key)
	if !slices.ContainsFunc(work.Tasks, func(task engineevent.EngineWorkTask) bool {
		return task.TaskID == composedViewsParentTask && task.SubOwner != nil && task.SubOwner.ChildIssue == child.Key
	}) {
		t.Fatalf("the parent's work record lost the child's sub-owned task: %s", body)
	}
	composedCapture(t, "views-parent-record.json", json.RawMessage(body), r.baseURL, "http://dispatch.example")

	worker := func(spec runtime.SpawnSpec) bool { return spec.Issue == child.Key && spec.Session.RequestID == request }
	first := composedLaunch(t, r, "the daemon to launch the implementer of request "+request, worker)
	if first.Session.Mode != "a2" || first.Session.Role != "implementer" || first.Session.AttemptID == "" {
		t.Fatalf("the daemon launched request %s as %+v; want an A2 implementer attempt", request, first.Session)
	}
	firstAttempt := first.Session.AttemptID
	composedRegister(t, r, first)
	composedFact(t, r, child.Key, request, firstAttempt, "running", "running")
	text := composedPending(t, r, child.Key, "views-results-before.json")

	pages := filepath.Join(composedEvidence(t), "views-pages")
	browser := startComposedBrowser(t, root, r.baseURL, parent.Key, child.Key, composedViewsTask, firstAttempt,
		composedViewsCheckID, text, composedViewsStanding, chromium, pages)
	browser.await("open")

	held := r.d.claim(first.Claim)
	if held.Locator == nil || held.Generation != first.Generation {
		t.Fatalf("the implementer's claim %s holds no process of generation %d: %+v", first.Claim, first.Generation, held)
	}
	r.rt.Emit(runtime.Observation{Locator: *held.Locator, Kind: runtime.Gone, At: time.Now(), Detail: "the views case ended the implementer's process"})
	replacement := composedLaunch(t, r, "the supervisor to launch request "+request+" again after its process ended", func(spec runtime.SpawnSpec) bool {
		return worker(spec) && spec.Session.AttemptID != firstAttempt
	})
	if replacement.Claim != first.Claim || replacement.Generation <= first.Generation {
		t.Fatalf("the relaunch of request %s is claim %s at generation %d; want claim %s past generation %d",
			request, replacement.Claim, replacement.Generation, first.Claim, first.Generation)
	}
	second := replacement.Session.AttemptID
	composedFact(t, r, child.Key, request, firstAttempt, "failed", "process_lost")
	composedRegister(t, r, replacement)
	composedFact(t, r, child.Key, request, second, "running", "running")
	browser.phase("retry", second)

	implementer := composedSessionOf(t, r, replacement.Session.SessionID)
	work, _ = composedRecord(t, r, child.Key)
	status, answer := implementer.send(http.MethodPost, "/api/v2/issues/"+child.Key+"/work-record/reports", engineevent.EngineWorkReportRequest{
		RequestID: uuid.NewString(), RunEpoch: work.RunEpoch, ModeEpoch: work.ModeEpoch, ExpectedRevision: r.issue(child.Key).LastSeq,
		AuthorityEpoch: nil, SessionRequestID: request, SessionAttempt: &second, Outcome: "pass", WorkRound: 1, RoundID: nil,
		Summary:  "The parser builds and the fixture's document-only check passes.",
		Evidence: engineevent.EngineReportEvidence{PullRequests: []engineevent.EnginePullRequestHead{}},
		Attests:  []string{}, FailedTasks: []string{}, Rating: nil,
	})
	var reported engineevent.EngineHTTPAnswer
	if err := json.Unmarshal(answer, &reported); err != nil || status != http.StatusOK || reported.Answer != "committed" {
		t.Fatalf("the replacement's report answered HTTP %d: %s", status, answer)
	}
	var credited engineevent.EngineRequestReportResult
	if err := json.Unmarshal(reported.Result, &credited); err != nil || credited.Late || credited.ObligationID == nil {
		t.Fatalf("the replacement's report was not credited to its attempt: %s", answer)
	}
	composedCapture(t, "views-report.json", json.RawMessage(answer), r.baseURL, "http://dispatch.example")
	composedFact(t, r, child.Key, request, second, "ended", "voluntary")
	childArchitect.decide(t, r, "the child's terminal task decision", []string{*credited.ObligationID}, engineevent.EngineTaskTerminalAction{
		ActionID: uuid.NewString(), Kind: "task_terminal", TaskID: composedViewsTask, Outcome: "done",
		Reason: "The replacement attempt passed its document-only check.",
	})

	work, body = composedRecord(t, r, child.Key)
	composedCapture(t, "views-child-record.json", json.RawMessage(body), r.baseURL, "http://dispatch.example")
	composedCanonical(t, work, request, firstAttempt, second, credited.ReportID, body)
	launches := composedExecutions(t, r, worker, firstAttempt, second)
	composedCapture(t, "views-launches.json", launches)
	writer := composedFactWriter(t, r, child.Key, len(work.SessionFacts))
	if pending := composedPending(t, r, child.Key, "views-results.json"); pending != text {
		t.Fatalf("the check's text changed from %q to %q during the run", text, pending)
	}
	browser.phase("complete", second)
	browser.finish()
	for _, page := range composedViewsPages {
		if info, err := os.Stat(filepath.Join(pages, page)); err != nil || info.Size() == 0 {
			t.Fatalf("the browser left no screenshot %s: %v", page, err)
		}
	}
	composedCapture(t, "views-complete.json", map[string]any{
		"case": "views", "complete": true, "project": composedViewsProject, "parent": parent.Key, "child": child.Key,
		"parent_task": composedViewsParentTask, "task": composedViewsTask, "request": request,
		"attempts": []string{firstAttempt, second}, "report": credited.ReportID,
		"check": composedViewsCheckID, "check_text": text, "standing": composedViewsStanding,
		"pages": composedViewsPages, "fact_writer": writer,
		"architects": map[string]string{parent.Key: parentArchitect.session.id, child.Key: childArchitect.session.id},
	})
}

type composedSession struct {
	t      *testing.T
	base   string
	id     string
	token  string
	client *http.Client
}

func composedSessionOf(t *testing.T, r *personHandoverRig, id string) composedSession {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return composedSession{
		t: t, base: r.baseURL, id: id,
		token:  sharedScratchBroker().mint(id, r.cfg.Project, false, keyThumbprint(t, key)),
		client: &http.Client{Timeout: 30 * time.Second, Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)},
	}
}

func (s composedSession) send(method, path string, body any) (int, []byte) {
	s.t.Helper()
	return dispatchAnswerWithClient(s.t, s.client, s.base, method, path, body, func(request *http.Request) {
		request.Header.Set("Authorization", "DPoP "+s.token)
	})
}

type composedArchitect struct {
	issue   string
	launch  runtime.SpawnSpec
	session composedSession
}

func composedAdmitA2(t *testing.T, r *personHandoverRig, key string) composedArchitect {
	t.Helper()
	r.addLabel(key, asSession, "legion")
	composedPoll(t, "the daemon to hold "+key+" as an A2 issue", func() bool {
		issue, found, err := record.ReadEngineIssue(t.Context(), r.pool, key)
		return err == nil && found && issue.Mode == "a2" && issue.Legion
	})
	setDispatchStatus(t, r.baseURL, key, "todo")
	settled(t, r.d, "admit "+key+" into a slot", func(s api.State) bool { return slices.Contains(s.Admission.Active, key) })
	token := r.architectToken(key)
	launch := composedLaunch(t, r, "the daemon to launch the A2 architect of "+key, func(spec runtime.SpawnSpec) bool {
		return spec.Claim == token && spec.Session.Mode == "a2" && spec.Session.Architect && spec.Session.AttemptID != ""
	})
	composedRegister(t, r, launch)
	awaitDispatchStatus(t, r.baseURL, key, "in_progress")
	session := launch.Session.SessionID
	composedPoll(t, "Dispatch to record the daemon's running fact of the architect of "+key, func() bool {
		work, _ := composedRecord(t, r, key)
		return work.Mode == "a2" && slices.ContainsFunc(work.SessionFacts, func(fact engineevent.EngineWorkSessionFact) bool {
			return fact.Role == "architect" && fact.State == "running" && fact.SessionAttempt == launch.Session.AttemptID &&
				fact.SessionID != nil && *fact.SessionID == session
		})
	})
	return composedArchitect{issue: key, launch: launch, session: composedSessionOf(t, r, session)}
}

func (a composedArchitect) claimIssue(t *testing.T, r *personHandoverRig) {
	t.Helper()
	status, body := a.session.send(http.MethodPut, "/api/v2/issues/"+a.issue+"/claim", map[string]any{
		"actor": map[string]string{"kind": "session", "id": a.session.id, "title": "Architect"},
	})
	if status != http.StatusOK {
		t.Fatalf("the architect of %s claimed it: HTTP %d %s", a.issue, status, body)
	}
	work, read := composedRecord(t, r, a.issue)
	if work.Custodian == nil || *work.Custodian != a.session.id {
		t.Fatalf("the claim left %s's custodian other than its architect %s: %s", a.issue, a.session.id, read)
	}
}

func (a composedArchitect) takeIn(t *testing.T, child string) {
	t.Helper()
	status, body := a.session.send(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"parent": a.issue})
	var moved struct {
		Parent *string          `json:"parent"`
		Claim  *json.RawMessage `json:"claim"`
	}
	if err := json.Unmarshal(body, &moved); err != nil || status != http.StatusOK || moved.Parent == nil || *moved.Parent != a.issue {
		t.Fatalf("the architect of %s took in %s: HTTP %d %s", a.issue, child, status, body)
	}
	if moved.Claim != nil && string(*moved.Claim) != "null" {
		t.Fatalf("taking in %s claimed it for the architect of %s: %s", child, a.issue, body)
	}
}

func (a composedArchitect) decide(t *testing.T, r *personHandoverRig, what string, obligations []string, actions ...any) (engineevent.EngineRequestWorkDecisionResult, []byte) {
	t.Helper()
	if obligations == nil {
		obligations = []string{}
	}
	wire := make([]json.RawMessage, len(actions))
	for i, action := range actions {
		encoded, err := json.Marshal(action)
		if err != nil {
			t.Fatal(err)
		}
		wire[i] = encoded
	}
	var answer engineevent.EngineHTTPAnswer
	var sent []byte
	composedPoll(t, what, func() bool {
		work, _ := composedRecord(t, r, a.issue)
		epoch := work.AuthorityEpoch
		status, body := a.session.send(http.MethodPost, "/api/v2/issues/"+a.issue+"/work-record/decisions", engineevent.EngineWorkDecisionRequest{
			RequestID: uuid.NewString(), RunEpoch: work.RunEpoch, ModeEpoch: work.ModeEpoch, ExpectedRevision: r.issue(a.issue).LastSeq,
			AuthorityEpoch: &epoch, ExpectedRecordRevision: work.RecordRevision, ObligationIDs: obligations,
			Defer: []engineevent.EngineObligationDeferral{}, Actions: wire,
		})
		sent = body
		answer = engineevent.EngineHTTPAnswer{}
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Fatalf("%s: HTTP %d %s", what, status, body)
		}
		if status == http.StatusConflict && answer.Reason != nil && *answer.Reason == "record_revision_moved" {
			return false
		}
		if status != http.StatusOK || answer.Answer != "committed" {
			t.Fatalf("%s: HTTP %d %s", what, status, body)
		}
		return true
	})
	var result engineevent.EngineRequestWorkDecisionResult
	if err := json.Unmarshal(answer.Result, &result); err != nil {
		t.Fatalf("%s: decode %s: %v", what, sent, err)
	}
	return result, sent
}

func composedViewsPlan(task, text string, owner *engineevent.EnginePlanSubOwner) engineevent.EnginePlanSelectAction {
	return engineevent.EnginePlanSelectAction{
		ActionID: uuid.NewString(), Kind: "plan_select", PlanRevision: 1, Source: "architect", DocumentRef: nil,
		Roles: []engineevent.EnginePlanRole{}, Dispositions: []engineevent.EnginePlanDisposition{},
		Tasks: []engineevent.EnginePlanSelectionTask{{
			TaskID: task, Text: text, Needs: []engineevent.EnginePlanNeed{}, Merges: false, SubOwner: owner, Checkout: nil,
			PullRequests: []engineevent.EngineEventPullRequest{}, Steps: []engineevent.EnginePlanSelectionStep{},
		}},
	}
}

func composedPoll(t *testing.T, what string, holds func() bool) {
	t.Helper()
	testwait.WithinPolling(t, testwait.Remaining(t), 200*time.Millisecond, what, holds)
}

func composedRecord(t *testing.T, r *personHandoverRig, key string) (engineevent.EngineWorkRecord, []byte) {
	t.Helper()
	status, body := dispatchAnswerAs(t, r.baseURL, http.MethodGet, "/api/v2/issues/"+key+"/work-record", nil, asPerson)
	if status != http.StatusOK {
		t.Fatalf("read the work record of %s: HTTP %d %s", key, status, body)
	}
	var work engineevent.EngineWorkRecord
	if err := json.Unmarshal(body, &work); err != nil {
		t.Fatalf("decode the work record of %s from %s: %v", key, body, err)
	}
	return work, body
}

func composedLaunch(t *testing.T, r *personHandoverRig, what string, match func(runtime.SpawnSpec) bool) runtime.SpawnSpec {
	t.Helper()
	var launch runtime.SpawnSpec
	composedPoll(t, what, func() bool {
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && match(call.Spec) {
				launch = call.Spec
				return true
			}
		}
		return false
	})
	return launch
}

func composedRegister(t *testing.T, r *personHandoverRig, launch runtime.SpawnSpec) {
	t.Helper()
	session := launch.Session.SessionID
	if session == "" {
		t.Fatalf("the daemon launched %s at generation %d with no reserved session: %+v", launch.Claim, launch.Generation, launch.Session)
	}
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: "agent", PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register the session %s of %s: HTTP %d %s", session, launch.Claim, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s from %s: %v", launch.Claim, body, err)
	}
	status, body = r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: launch.Claim, SessionID: session, Secret: registered.Secret, Generation: launch.Generation,
	}, false)
	if status != http.StatusNoContent {
		t.Fatalf("the ready of %s's session %s: HTTP %d %s", launch.Claim, session, status, body)
	}
}

func composedFact(t *testing.T, r *personHandoverRig, key, request, attempt, state, cause string) {
	t.Helper()
	composedPoll(t, fmt.Sprintf("Dispatch to record the daemon's %s (%s) fact of attempt %s of request %s", state, cause, attempt, request), func() bool {
		work, _ := composedRecord(t, r, key)
		return slices.ContainsFunc(work.SessionFacts, func(fact engineevent.EngineWorkSessionFact) bool {
			return fact.RequestID != nil && *fact.RequestID == request && fact.SessionAttempt == attempt &&
				fact.State == state && fact.Cause == cause
		})
	})
}

func composedPending(t *testing.T, r *personHandoverRig, key, name string) string {
	t.Helper()
	body := composedHTTP(t, r, name, http.MethodGet, "/api/v1/issues/"+key+"/results", nil, http.StatusOK)
	var read struct {
		Checks []struct {
			BlockID    string            `json:"block_id"`
			Text       string            `json:"text"`
			When       string            `json:"when"`
			Results    []json.RawMessage `json:"results"`
			PassStands struct {
				Answer string `json:"answer"`
				Reason string `json:"reason"`
			} `json:"pass_stands"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(body, &read); err != nil {
		t.Fatalf("decode the results of %s from %s: %v", key, body, err)
	}
	for _, check := range read.Checks {
		if check.BlockID != composedViewsCheckID {
			continue
		}
		if check.When != "after_merge" || strings.TrimSpace(check.Text) != composedViewsCheckText || len(check.Results) != 0 ||
			check.PassStands.Answer != "no" || check.PassStands.Reason != "no_result" {
			t.Fatalf("the results read answered check %s as %+v; want the approved after_merge check with no result (no_result): %s",
				composedViewsCheckID, check, body)
		}
		return check.Text
	}
	t.Fatalf("the results of %s name no check %s: %s", key, composedViewsCheckID, body)
	return ""
}

func composedCanonical(t *testing.T, work engineevent.EngineWorkRecord, request, first, second, report string, body []byte) {
	t.Helper()
	var requests []engineevent.EngineWorkSessionRequest
	for _, candidate := range work.SessionRequests {
		if candidate.TaskID == composedViewsTask {
			requests = append(requests, candidate)
		}
	}
	if len(requests) != 1 || requests[0].RequestID != request || requests[0].CurrentAttempt == nil || *requests[0].CurrentAttempt != second {
		t.Fatalf("task %s holds requests %+v; want request %s alone, at attempt %s: %s", composedViewsTask, requests, request, second, body)
	}
	states := map[string][]string{}
	for _, fact := range work.SessionFacts {
		if fact.RequestID != nil && *fact.RequestID == request {
			states[fact.SessionAttempt] = append(states[fact.SessionAttempt], fact.State+":"+fact.Cause)
		}
	}
	want := map[string][]string{
		first:  {"starting:starting", "running:running", "failed:process_lost"},
		second: {"starting:starting", "running:running", "ended:voluntary"},
	}
	if len(states) != len(want) || !slices.Equal(states[first], want[first]) || !slices.Equal(states[second], want[second]) {
		t.Fatalf("request %s's facts by attempt are %v; want %v: %s", request, states, want, body)
	}
	var reports []engineevent.EngineWorkReport
	for _, candidate := range work.Reports {
		if candidate.RequestID == request {
			reports = append(reports, candidate)
		}
	}
	if len(reports) != 1 || reports[0].ReportID != report || reports[0].Late || reports[0].Outcome != "pass" ||
		reports[0].SessionAttempt == nil || *reports[0].SessionAttempt != second {
		t.Fatalf("request %s holds reports %+v; want report %s alone, a pass credited to attempt %s: %s", request, reports, report, second, body)
	}
	if !slices.ContainsFunc(work.Tasks, func(task engineevent.EngineWorkTask) bool {
		return task.TaskID == composedViewsTask && task.State == "done"
	}) {
		t.Fatalf("task %s is not done in the child's work record: %s", composedViewsTask, body)
	}
	if slices.ContainsFunc(work.Checks, func(check engineevent.EngineWorkCheck) bool { return check.CheckID == composedViewsCheckID }) {
		t.Fatalf("the work record holds evidence of %s, which no result was recorded for: %s", composedViewsCheckID, body)
	}
}

func composedExecutions(t *testing.T, r *personHandoverRig, match func(runtime.SpawnSpec) bool, attempts ...string) []map[string]any {
	t.Helper()
	counts := map[string]int{}
	var launches []map[string]any
	for _, call := range r.rt.Calls() {
		if (call.Method != "Spawn" && call.Method != "Resume") || !match(call.Spec) {
			continue
		}
		counts[call.Spec.Session.AttemptID]++
		launches = append(launches, map[string]any{
			"method": call.Method, "claim": string(call.Spec.Claim), "generation": call.Spec.Generation,
			"request": call.Spec.Session.RequestID, "attempt": call.Spec.Session.AttemptID, "session": call.Spec.Session.SessionID,
		})
	}
	if len(counts) != len(attempts) {
		t.Fatalf("the runtime ran attempts %v; want exactly %v", counts, attempts)
	}
	for _, attempt := range attempts {
		if counts[attempt] != 1 {
			t.Fatalf("the runtime ran attempt %s %d times; want once: %v", attempt, counts[attempt], launches)
		}
	}
	return launches
}

func composedFactWriter(t *testing.T, r *personHandoverRig, key string, facts int) string {
	t.Helper()
	daemon := dispatch.DaemonSession(r.cfg.Project)
	written := 0
	for _, event := range r.issueEvents(key) {
		if event.Type != engineevent.EngineEventSessionFactRecorded {
			continue
		}
		written++
		if event.Actor.ID != daemon {
			t.Fatalf("%s's session fact event %d was written by %+v; want the daemon %s", key, event.ID, event.Actor, daemon)
		}
	}
	if written != facts {
		t.Fatalf("%s's log holds %d session fact events and its work record %d facts", key, written, facts)
	}
	return daemon
}

type composedBrowser struct {
	t      *testing.T
	stdin  io.WriteCloser
	lines  chan string
	waited chan struct{}
	err    error
	stderr *syncBuffer
}

func composedSocketLength(t *testing.T, name, path string) {
	t.Helper()
	t.Logf("%s Unix socket path: %d bytes (%s)", name, len(path), path)
	if len(path) > composedViewsSocketLimit {
		t.Fatalf("%s Unix socket path is %d bytes; want at most %d", name, len(path), composedViewsSocketLimit)
	}
}

func startComposedBrowser(t *testing.T, root string, args ...string) *composedBrowser {
	t.Helper()
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatalf("the browser driver runs under bun: %v", err)
	}
	home := filepath.Join(os.TempDir(), "b")
	composedSocketLength(t, "Chromium (including the profile suffix)",
		filepath.Join(home, "org.chromium.Chromium.XXXXXX", "SingletonSocket"))
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatalf("create the private browser directory: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	cmd := exec.Command(bun, append([]string{filepath.Join(root, composedViewsDriver)}, args...)...)
	cmd.Dir = filepath.Join(root, "packages", "dispatch")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	log := evidenceFile(t, filepath.Join(composedEvidence(t), "views-browser.log"))
	b := &composedBrowser{t: t, stdin: stdin, lines: make(chan string, 8), waited: make(chan struct{}), stderr: &syncBuffer{}}
	cmd.Stderr = io.MultiWriter(b.stderr, log)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the browser driver: %v", err)
	}
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			_, _ = fmt.Fprintln(log, scanner.Text())
			b.lines <- scanner.Text()
		}
		close(b.lines)
		b.err = cmd.Wait()
		close(b.waited)
	}()
	t.Cleanup(func() {
		_ = stdin.Close()
		select {
		case <-b.waited:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-b.waited
		}
	})
	return b
}

func (b *composedBrowser) phase(phase, replacement string) {
	b.t.Helper()
	line, err := json.Marshal(map[string]string{"phase": phase, "replacement": replacement})
	if err != nil {
		b.t.Fatal(err)
	}
	if _, err := b.stdin.Write(append(line, '\n')); err != nil {
		b.fail("could not tell the browser driver phase " + phase + ": " + err.Error())
	}
	b.await(phase)
}

func (b *composedBrowser) await(phase string) {
	b.t.Helper()
	bound := testwait.Context(b.t)
	for {
		select {
		case line, open := <-b.lines:
			if !open {
				b.fail("the browser driver ended before it observed " + phase)
			}
			var seen struct {
				Phase    string `json:"phase"`
				Observed bool   `json:"observed"`
			}
			if err := json.Unmarshal([]byte(line), &seen); err != nil {
				continue
			}
			if seen.Phase != phase || !seen.Observed {
				b.fail(fmt.Sprintf("the browser driver reported %s, want phase %s", line, phase))
			}
			return
		case <-bound.Done():
			b.fail("gave up waiting for the browser driver to observe " + phase)
		}
	}
}

func (b *composedBrowser) finish() {
	b.t.Helper()
	select {
	case <-b.waited:
	case <-testwait.Context(b.t).Done():
		b.fail("gave up waiting for the browser driver to exit")
	}
	if b.err != nil {
		b.fail("the browser driver exited with an error")
	}
}

func (b *composedBrowser) fail(what string) {
	b.t.Helper()
	select {
	case <-b.waited:
	case <-time.After(10 * time.Second):
	}
	select {
	case <-b.waited:
		b.t.Fatalf("%s; the driver exited: %v; its standard error:\n%s", what, b.err, b.stderr.String())
	default:
		b.t.Fatalf("%s; the driver still runs; its standard error:\n%s", what, b.stderr.String())
	}
}
