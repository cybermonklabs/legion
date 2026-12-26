//go:build e2e

package daemon

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	identityWork      = "parser"
	identityReview    = "inspect-parser"
	identityReference = "parser-workflow"
)

type identityWorkflow struct {
	Issue string `json:"issue"`
	Open  bool   `json:"open"`
	Plan  struct {
		ID    string `json:"id"`
		Tasks []struct {
			ID         string `json:"id"`
			ChildIssue string `json:"child_issue"`
		} `json:"tasks"`
	} `json:"plan"`
	Tasks        []identitySlot          `json:"tasks"`
	Attempts     []identityAttempt       `json:"attempts"`
	PullRequests []identityProtectedPull `json:"pull_requests"`
	Children     []struct {
		TaskKey  string           `json:"task_key"`
		Workflow identityWorkflow `json:"workflow"`
	} `json:"children"`
}

type identitySlot struct {
	ID       string `json:"id"`
	Key      string `json:"key"`
	Attempt  string `json:"attempt"`
	Revision int64  `json:"readiness_revision"`
}

type identityAttempt struct {
	ID         string          `json:"id"`
	TaskKey    string          `json:"task_key"`
	Previous   string          `json:"previous_attempt"`
	Decision   string          `json:"decision"`
	Current    bool            `json:"current"`
	PassStands bool            `json:"pass_stands"`
	Delivered  bool            `json:"delivered"`
	Report     *report.Receipt `json:"report"`
	Launches   []struct {
		Number    int               `json:"number"`
		Session   string            `json:"session"`
		Placement *report.Placement `json:"placement"`
	} `json:"launches"`
}

type identityDispatch struct {
	rig    *personHandoverRig
	client *http.Client
	team   string
}

func newIdentityDispatch(t *testing.T) identityDispatch {
	t.Helper()
	board := startScratchDispatchOn(t, scratchDispatchOptions{root: liveCLICheckout(t),
		log: evidenceFile(t, filepath.Join(composedEvidence(t), "identity-dispatch.log"))})
	scratchProject(t, board.base, "ACME", "acme/widgets")
	rig := &personHandoverRig{t: t, baseURL: board.base, scratch: board}
	rig.cfg = config.Config{Project: "ACME", DispatchURL: board.base, DispatchTokenBroker: true}
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(t.Context(), rig.cfg, func(name string) string {
		value, _ := envValue(identity, name)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("authenticate the fixture daemon to scratch Dispatch: %v", err)
	}
	return identityDispatch{rig: rig, team: uuid.NewString(), client: &http.Client{Transport: transport}}
}

func identityRequest[T any](t *testing.T, client *http.Client, base, method, path string, input any, credential func(*http.Request), want int) T {
	t.Helper()
	status, body := dispatchAnswerWithClient(t, client, base, method, path, input, credential)
	if status != want {
		t.Fatalf("%s %s = %d %s, want %d", method, path, status, body, want)
	}
	var result T
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("read %s %s: %v (%s)", method, path, err, body)
	}
	return result
}

func identityIssuePath(issue string) string { return "/api/v2/issues/" + issue }

func (d identityDispatch) writePlan(issue, planID, markdown string, tasks ...map[string]any) identityWorkflow {
	t := d.rig.t
	t.Helper()
	doc := d.rig.uploadDocument(issue, "plan.md", markdown)
	path := identityIssuePath(issue) + "/plans/" + planID
	input := map[string]any{"source": "owner", "generation": 1, "artifact_id": doc, "version": 1, "tasks": tasks}
	for range 2 {
		identityRequest[json.RawMessage](t, d.client, d.rig.baseURL, http.MethodPut, path, input, func(*http.Request) {}, http.StatusOK)
	}
	answer := d.read(issue)
	if answer.Issue != issue || answer.Plan.ID != planID {
		t.Fatalf("plan write and replay selected %+v on %s, want plan %s on %s", answer.Plan, answer.Issue, planID, issue)
	}
	return answer
}

func (d identityDispatch) read(issue string) identityWorkflow {
	return identityRequest[identityWorkflow](d.rig.t, scratchDispatchClient, d.rig.baseURL, http.MethodGet,
		identityIssuePath(issue)+"/workflow", nil, signedInAsThePerson, http.StatusOK)
}

func (w identityWorkflow) slot(t *testing.T, id string) identitySlot {
	t.Helper()
	for _, slot := range w.Tasks {
		if slot.ID == id && slot.Key != "" && slot.Revision > 0 {
			return slot
		}
	}
	t.Fatalf("workflow %s did not read a canonical slot for %s: %+v", w.Issue, id, w.Tasks)
	return identitySlot{}
}

func (d identityDispatch) take(issue string, slot identitySlot) string {
	t := d.rig.t
	t.Helper()
	path := identityIssuePath(issue) + "/tasks/" + url.PathEscape(slot.Key) + "/take"
	input := map[string]any{"team_run": d.team, "request_id": uuid.NewString(), "readiness_revision": slot.Revision}
	type grant struct {
		Attempt string `json:"attempt"`
		Team    string `json:"team_run"`
	}
	first := identityRequest[grant](t, d.client, d.rig.baseURL, http.MethodPost, path, input, func(*http.Request) {}, http.StatusOK)
	replay := identityRequest[grant](t, d.client, d.rig.baseURL, http.MethodPost, path, input, func(*http.Request) {}, http.StatusOK)
	if first.Attempt == "" || first.Team != d.team || first != replay {
		t.Fatalf("take of %s and replay returned %+v and %+v", slot.Key, first, replay)
	}
	return first.Attempt
}

type identityWorker struct {
	session string
	client  *http.Client
	auth    func(*http.Request)
}

func (d identityDispatch) worker() identityWorker {
	t := d.rig.t
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	session := uuid.NewString()
	token := sharedScratchBroker().mint(session, d.rig.cfg.Project, false, keyThumbprint(t, key))
	return identityWorker{session, &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)},
		func(req *http.Request) { req.Header.Set("Authorization", "DPoP "+token) }}
}

func (d identityDispatch) report(issue string, slot identitySlot, worker, other identityWorker, checkout string, facts report.Facts) report.Receipt {
	t := d.rig.t
	t.Helper()
	run := identityIssuePath(issue) + "/runs/" + slot.Attempt
	launch := run + "/launches/1"
	input := report.Binding{Session: worker.session, BindingID: uuid.NewString(), TeamRun: d.team,
		Repository: "acme/widgets", Revision: checkout, ReadinessRevision: slot.Revision}
	for range 2 {
		answer := identityRequest[report.Confirmation](t, d.client, d.rig.baseURL, http.MethodPut, launch, input, func(*http.Request) {}, http.StatusOK)
		if answer.Placement == nil || answer.Placement.Repository != input.Repository || answer.Placement.Revision != checkout {
			t.Fatalf("confirmation for %s returned %+v, want %s at %s", slot.Attempt, answer.Placement, input.Repository, checkout)
		}
	}
	parallel := input
	parallel.Session, parallel.BindingID = other.session, uuid.NewString()
	refused := identityRequest[json.RawMessage](t, d.client, d.rig.baseURL, http.MethodPut, run+"/launches/2",
		parallel, func(*http.Request) {}, http.StatusConflict)
	eligibility := launch + "?task=" + url.QueryEscape(slot.Key)
	status, answer := dispatchAnswerWithClient(t, other.client, d.rig.baseURL, http.MethodGet, eligibility, nil, other.auth)
	if status != http.StatusForbidden {
		t.Fatalf("second worker was not refused at the first-work receipt for %s: %d %s", slot.Attempt, status, answer)
	}
	reply := identityRequest[struct {
		Eligible bool `json:"eligible"`
	}](t, worker.client, d.rig.baseURL, http.MethodGet, eligibility, nil, worker.auth, http.StatusOK)
	if !reply.Eligible {
		t.Fatalf("confirmed worker %s cannot receive attempt %s", worker.session, slot.Attempt)
	}
	request := report.Submission{Launch: 1, BindingID: input.BindingID, Facts: facts}
	receipt := identityRequest[report.Receipt](t, worker.client, d.rig.baseURL, http.MethodPut, run+"/report", request, worker.auth, http.StatusOK)
	if !receipt.ForLaunch(issue, slot.Attempt, 1, worker.session) || !receipt.Facts.SameAs(facts) || receipt.Status != report.Accepted {
		t.Fatalf("recorded worker report does not identify its authored run: %+v", receipt)
	}
	composedCapture(t, "identity-launch-"+slot.Attempt+".json", map[string]any{
		"issue": issue, "task_key": slot.Key, "attempt": slot.Attempt, "session": worker.session,
		"confirmed_launch_number": 1, "eligible": reply.Eligible,
		"repository": input.Repository, "checkout_revision": checkout,
		"other_session": other.session, "other_session_status": status, "other_session_refusal": json.RawMessage(answer),
		"parallel_launch_status": http.StatusConflict, "parallel_launch_refusal": refused,
	})
	return receipt
}

func identityAttemptOf(t *testing.T, workflow identityWorkflow, receipt report.Receipt) identityAttempt {
	t.Helper()
	for _, attempt := range workflow.Attempts {
		if attempt.ID == receipt.Run && attempt.Report != nil && attempt.Report.ID == receipt.ID && attempt.Report.Session == receipt.Session &&
			attempt.Report.Facts.SameAs(receipt.Facts) && len(attempt.Launches) == 1 && attempt.Launches[0].Number == 1 && attempt.Launches[0].Session == receipt.Session {
			return attempt
		}
	}
	t.Fatalf("workflow %s lacks the exact report and sole confirmed launch of attempt %s: %+v", workflow.Issue, receipt.Run, workflow.Attempts)
	return identityAttempt{}
}

func (d identityDispatch) exerciseChild(issue string) identityWorkflow {
	t := d.rig.t
	t.Helper()
	const plan = ":::plan_task{#parser}\nImplement the parser.\n:::\n\n:::plan_task{#inspect-parser}\nInspect the parser's output.\n:::\n"
	before := d.writePlan(issue, uuid.NewString(), plan,
		map[string]any{"id": identityWork, "role": "implementer", "merges": false},
		map[string]any{"id": identityReview, "role": "reviewer", "attests": []string{identityWork}, "needs": []string{identityWork}})
	first := before.slot(t, identityWork)
	repository := githubtest.GitRepository(t, "acme", "widgets", "main")
	base := repository.Head(t, "main")
	bad := repository.Commit(t, "parser", map[string]string{"parse.txt": "incorrect\n"}, "Produce parser output")
	firstID := d.take(issue, first)
	implementer, reviewer := d.worker(), d.worker()
	original := d.report(issue, d.read(issue).slot(t, identityWork), implementer, reviewer, base,
		report.Facts{Summary: "First parser revision", Commit: bad, Body: `{}`})
	if original.Run != firstID {
		t.Fatalf("take returned %s and report belongs to %s", firstID, original.Run)
	}

	d.take(issue, d.read(issue).slot(t, identityReview))
	output, err := exec.CommandContext(t.Context(), "git", "--git-dir", repository.Dir(), "show", bad+":parse.txt").Output()
	if err != nil || string(output) != "incorrect\n" {
		t.Fatalf("the review control did not read the intentionally incorrect output at %s: %q, %v", bad, output, err)
	}
	failed := d.report(issue, d.read(issue).slot(t, identityReview), reviewer, implementer, bad,
		report.Facts{Summary: "Parser produced incorrect output", Verdict: "fail", Commit: bad, Body: `{"file":"parse.txt","expected":"correct"}`})
	replacement := d.read(issue).slot(t, identityWork)
	if replacement.Attempt == "" || replacement.Attempt == firstID || replacement.Key != first.Key {
		t.Fatalf("failure did not reopen canonical work %s on a new attempt: %+v", first.Key, replacement)
	}
	fixed := repository.Commit(t, "parser", map[string]string{"parse.txt": "correct\n"}, "Correct parser output")
	output, err = exec.CommandContext(t.Context(), "git", "--git-dir", repository.Dir(), "show", fixed+":parse.txt").Output()
	if err != nil || string(output) != "correct\n" || fixed == bad {
		t.Fatalf("the replacement did not fix the reviewed output at a different revision %s: %q, %v", fixed, output, err)
	}
	finished := d.report(issue, replacement, implementer, reviewer, bad,
		report.Facts{Summary: "Corrected parser output", Commit: fixed, Body: `{"file":"parse.txt","actual":"correct"}`})
	after := d.read(issue)
	originalAttempt := identityAttemptOf(t, after, original)
	failedAttempt := identityAttemptOf(t, after, failed)
	replacementAttempt := identityAttemptOf(t, after, finished)
	for _, at := range []struct {
		attempt  identityAttempt
		revision string
	}{{originalAttempt, base}, {failedAttempt, bad}, {replacementAttempt, bad}} {
		if got := at.attempt.Launches[0].Placement; got == nil || got.Revision != at.revision {
			t.Fatalf("attempt %s lost checkout revision %s: %+v", at.attempt.ID, at.revision, got)
		}
	}
	if !after.Open || originalAttempt.Current || originalAttempt.PassStands || failedAttempt.Decision != "fail" ||
		!replacementAttempt.Current || !replacementAttempt.PassStands || replacementAttempt.Delivered || replacementAttempt.Previous != firstID ||
		originalAttempt.TaskKey != first.Key || replacementAttempt.TaskKey != first.Key || len(after.Attempts) != 3 {
		t.Fatalf("failure and replacement did not preserve the selected work, failure evidence and readiness: %+v", after)
	}
	composedCapture(t, "identity-child-workflow.json", after)
	composedCapture(t, "identity-reports.json", []report.Receipt{original, failed, finished})
	return after
}

func identitySurfaceError(expected, actual identityWorkflow) error {
	authoredSlots := func(workflow identityWorkflow) []identitySlot {
		slots := slices.DeleteFunc(slices.Clone(workflow.Tasks), func(slot identitySlot) bool {
			return slot.ID != identityWork && slot.ID != identityReview
		})
		slices.SortFunc(slots, func(a, b identitySlot) int { return strings.Compare(a.Key, b.Key) })
		return slots
	}
	expectedTasks, actualTasks := authoredSlots(expected), authoredSlots(actual)
	sameSlot := func(a, b identitySlot) bool {
		return a.ID == b.ID && a.Key == b.Key && (!expected.Open || a.Attempt == b.Attempt)
	}
	if expected.Issue == "" || expected.Issue != actual.Issue || expected.Open != actual.Open || expected.Plan.ID != actual.Plan.ID ||
		len(expectedTasks) != 2 || !slices.EqualFunc(expectedTasks, actualTasks, sameSlot) {
		return fmt.Errorf("%s did not expose the original plan and work slots: got %+v, want %+v", actual.Issue, actualTasks, expectedTasks)
	}
	keys := []string{expectedTasks[0].Key, expectedTasks[1].Key}
	expectedAttempts, actualAttempts := identityAttemptsFor(expected, keys...), identityAttemptsFor(actual, keys...)
	if len(expectedAttempts) == 0 || !slices.EqualFunc(expectedAttempts, actualAttempts, func(before, after identityAttempt) bool {
		return identitySameAttempt(before, after, !expected.Open)
	}) {
		return fmt.Errorf("%s did not expose the original canonical attempts: got %+v, want %+v", actual.Issue, actualAttempts, expectedAttempts)
	}
	return nil
}

func identityAttemptsFor(workflow identityWorkflow, keys ...string) []identityAttempt {
	return slices.DeleteFunc(slices.Clone(workflow.Attempts), func(attempt identityAttempt) bool {
		return !slices.Contains(keys, attempt.TaskKey)
	})
}

func identitySameAttempt(before, after identityAttempt, canRetire bool) bool {
	if canRetire && !after.Current {
		before.Current = false
	}
	return reflect.DeepEqual(before, after)
}

func (d identityDispatch) legacyControl(issue string, expected identityWorkflow) {
	t := d.rig.t
	t.Helper()
	path := "/api/v1/issues/" + issue + "/steps"
	raw := identityRequest[json.RawMessage](t, scratchDispatchClient, d.rig.baseURL, http.MethodGet, path, nil, signedInAsThePerson, http.StatusOK)
	type legacyTask struct {
		Task  string            `json:"task"`
		Steps []json.RawMessage `json:"steps"`
	}
	var response struct {
		Issue string       `json:"issue"`
		Tasks []legacyTask `json:"tasks"`
	}
	if err := json.Unmarshal(raw, &response); err != nil || response.Issue != issue ||
		!slices.ContainsFunc(response.Tasks, func(task legacyTask) bool { return task.Task == identityWork }) {
		t.Fatalf("the legacy control did not read the issue's own steps: %s (%v)", raw, err)
	}
	if err := identitySurfaceError(expected, identityWorkflow{Issue: response.Issue}); err == nil {
		t.Fatal("substituting the legacy steps response concealed the canonical attempts")
	}
	composedCapture(t, "identity-legacy-control.json", response)
}

func (d identityDispatch) createTree() (scratchIssue, scratchIssue) {
	t := d.rig.t
	t.Helper()
	parent := d.rig.create(asPerson, "Parser release", nil)
	child := d.rig.create(asPerson, "Parser", map[string]any{"parent": parent.Key})
	if child.Parent == nil || *child.Parent != parent.Key {
		t.Fatalf("created child %s does not belong to %s", child.Key, parent.Key)
	}
	return parent, child
}

func (d identityDispatch) cli() cliShell {
	t := d.rig.t
	t.Helper()
	return cliShell{t: t, dir: t.TempDir(), session: "identity-readback", base: d.rig.baseURL,
		token: d.rig.mintPersonalToken("identity readback", "person")}
}

func TestComposedIdentityReadback(t *testing.T) {
	t.Parallel()
	d := newIdentityDispatch(t)
	_, child := d.createTree()
	expected := d.exerciseChild(child.Key)
	t.Run("records", func(sub *testing.T) {
		d.rig.t = sub
		defer func() { d.rig.t = t }()
		d.legacyControl(child.Key, expected)
		if err := identitySurfaceError(expected, d.read(child.Key)); err != nil {
			sub.Fatal(err)
		}
	})
	t.Run("cli", func(sub *testing.T) {
		d.rig.t = sub
		defer func() { d.rig.t = t }()
		if err := identitySurfaceError(expected, d.readSteps(child.Key)); err != nil {
			sub.Fatal(err)
		}
		d.readStepsCLI(expected, child.Key)
	})
	t.Run("chromium", func(sub *testing.T) {
		d.runIdentityBrowser(sub, "--direct-child", map[string]any{
			"workflow": expected, "workTask": identityWork, "reviewTask": identityReview,
			"replacement": expected.slot(sub, identityWork).Attempt,
		})
	})
	t.Run("chromium-delivery", func(sub *testing.T) {
		d.readLegacyDeliveryInChromium(sub)
	})
}

func (d identityDispatch) readLegacyDeliveryInChromium(t *testing.T) {
	t.Helper()
	nats := os.Getenv(liveNATSURLEnv)
	if nats == "" {
		t.Fatalf("%s must name the Job's isolated NATS server for the legacy daemon", liveNATSURLEnv)
	}
	legacy := newStepRecordsRigWith(t, newLiveProofOn(t, nats), d.rig.scratch, 1, func(r *stepRecordsRig) {
		r.logTo = evidenceFile(t, filepath.Join(composedEvidence(t), "identity-legacy-daemon.log"))
	})
	legacy.walkToRetro()
	rating := stepRecordsRating
	legacy.rate(&rating)
	legacy.merge()
	legacy.waitClosed()
	var steps stepRecordsRead
	legacy.waitSteps("the legacy issue's seven finished records", func(read stepRecordsRead) error {
		steps = read
		return stepsHold(read, stepRecordsSeven)
	})
	legacy.waitPlans("the finished legacy issue's plan, time and rating", []ratedWant{{
		walkIssue: legacy.walkIssue, rating: &rating, steps: steps,
	}})
	started, ended := steps.span()
	d.runIdentityBrowser(t, "--legacy-delivery", map[string]any{
		"project": legacy.cfg.Project, "issue": legacy.key, "title": legacy.title,
		"durationSeconds": int64(ended.Sub(started).Seconds()), "attempts": len(steps.records()),
		"failures": 0, "fixes": 0, "rating": rating.Rating, "reason": rating.Reason,
	})
}

func (d identityDispatch) runIdentityBrowser(t *testing.T, mode string, fixture any) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(d.rig.scratch.webDist, "index.html")); err != nil {
		t.Fatalf("the running Dispatch needs its web build: %v", err)
	}
	body, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	root := liveCLICheckout(t)
	output := composedEvidence(t)
	command := exec.CommandContext(testwait.Context(t), "bun", filepath.Join(root, "packages", "dispatch", "e2e", "composed-identity.ts"),
		mode, d.rig.baseURL, output)
	command.Dir = root
	command.Stdin = bytes.NewReader(body)
	log, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("Chromium %s: %v\n%s", mode, err, log)
	}
	t.Logf("Chromium %s:\n%s", mode, log)
}

var composedIdentityRuntime func(*testing.T)

func composedIdentity(t *testing.T) {
	if composedIdentityRuntime != nil {
		composedIdentityRuntime(t)
		return
	}
	t.Helper()
	d := newIdentityDispatch(t)
	parent, child := d.createTree()
	reference := "dispatch://" + child.Key
	plan := fmt.Sprintf(":::plan_task{#%s issue=%q}\nBuild the parser in its existing issue.\n:::\n", identityReference, reference)
	selected := d.writePlan(parent.Key, uuid.NewString(), plan,
		map[string]any{"id": identityReference, "role": "implementer", "merges": false, "child_issue": child.Key})
	if len(selected.Plan.Tasks) != 1 || selected.Plan.Tasks[0].ID != identityReference || selected.Plan.Tasks[0].ChildIssue != child.Key {
		t.Fatalf("Plan Shapes writer did not read back the existing child %s on %s: %+v", child.Key, parent.Key, selected.Plan)
	}
	composedCapture(t, "identity-parent-binding.json", selected)

	expected := d.exerciseChild(child.Key)
	d.legacyControl(child.Key, expected)
	d.readComposedSteps(parent.Key, selected, expected)
	t.Fatal("identity requires a driver built with e2e,composed_identity_runtime on the combined scheduler, child writer and DEL-4 inputs")
}

func (d identityDispatch) readSteps(issue string) identityWorkflow {
	t := d.rig.t
	t.Helper()
	path := "/api/v1/issues/" + issue + "/steps"
	answer := identityRequest[struct {
		Issue    string           `json:"issue"`
		Workflow identityWorkflow `json:"task_workflow"`
	}](t, scratchDispatchClient, d.rig.baseURL, http.MethodGet, path, nil, signedInAsThePerson, http.StatusOK)
	if answer.Issue != issue || answer.Workflow.Issue != issue {
		t.Fatalf("%s did not return the canonical workflow of %s: %+v", path, issue, answer)
	}
	composedCapture(t, "identity-steps-"+issue+".json", answer)
	return answer.Workflow
}

func (d identityDispatch) readComposedSteps(parent string, selected, expected identityWorkflow) {
	t := d.rig.t
	t.Helper()
	parentSteps, childSteps := d.readSteps(parent), d.readSteps(expected.Issue)
	bound := selected.slot(t, identityReference).Key
	if len(parentSteps.Children) != 1 || parentSteps.Children[0].TaskKey != bound {
		t.Fatalf("parent %s has no unique child workflow for its bound task: %+v", parent, parentSteps.Children)
	}
	for _, observed := range []identityWorkflow{parentSteps.Children[0].Workflow, childSteps} {
		if err := identitySurfaceError(expected, observed); err != nil {
			t.Fatal(err)
		}
	}
	for _, attempt := range parentSteps.Attempts {
		if attempt.TaskKey == bound || slices.ContainsFunc(expected.Attempts, func(child identityAttempt) bool {
			return attempt.ID == child.ID
		}) {
			t.Fatalf("parent %s recorded an attempt of its own for the bound work: %+v", parent, attempt)
		}
	}
	d.readStepsCLI(expected, parent, expected.Issue)
}

func (d identityDispatch) readStepsCLI(expected identityWorkflow, issues ...string) {
	t := d.rig.t
	t.Helper()
	work, review := expected.slot(t, identityWork), expected.slot(t, identityReview)
	shell := d.cli()
	for _, issue := range issues {
		out, code := shell.bun(nil, dispatchCLI(liveCLICheckout(t)), "steps", "--issue", issue)
		composedCapture(t, "identity-cli-steps-"+issue+".json", map[string]any{"exit": code, "stdout": string(out.stdout), "stderr": string(out.stderr)},
			d.rig.baseURL, "http://dispatch.example")
		if code != 0 {
			t.Fatalf("dispatch steps --issue %s exited %d: %s %s", issue, code, out.stdout, out.stderr)
		}
		for _, attempt := range expected.Attempts {
			if attempt.TaskKey != work.Key && attempt.TaskKey != review.Key {
				continue
			}
			if attempt.Report == nil {
				t.Fatalf("expected authored report for %s canonical attempt %s", issue, attempt.ID)
			}
			for _, id := range []string{attempt.TaskKey, attempt.ID, attempt.Report.ID, attempt.Report.Session, attempt.Report.Summary, attempt.Report.Commit} {
				if id == "" || !strings.Contains(string(out.stdout), id) {
					t.Fatalf("dispatch steps --issue %s omitted %q from the canonical work read: %s", issue, id, out.stdout)
				}
			}
		}
	}
}
