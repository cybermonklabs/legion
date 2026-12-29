//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // fixtureenv.Live restores the test process environment.
func TestOwnerStepsClientLive(t *testing.T) {
	fixtureenv.Live(t)
	natsURL := os.Getenv(liveNATSURLEnv)
	if natsURL == "" {
		t.Skip("scripts/e2e/owner-steps-client.sh supplies the live proof inputs")
	}
	clients := ownerStepsClients(t)
	r, client := newTypedPlanRigOn(t, natsURL)
	architect := r.worker(claim.RoleArchitect)
	readWorkflow := func() dispatch.WorkflowSnapshot {
		t.Helper()
		return readTypedPlan(t, client, r.key)
	}
	requireUnchanged := func(operation string, before dispatch.WorkflowSnapshot) {
		t.Helper()
		after := readWorkflow()
		if !reflect.DeepEqual(after, before) {
			t.Fatalf("%s changed the Dispatch workflow of %s (revision %d to %d, plan changed %t, custody changed %t, slots changed %t, attempts or launches changed %t)",
				operation, r.key, before.Revision, after.Revision, !reflect.DeepEqual(after.Plan, before.Plan),
				!reflect.DeepEqual(after.PlanTask, before.PlanTask), !reflect.DeepEqual(after.Tasks, before.Tasks),
				!reflect.DeepEqual(after.Attempts, before.Attempts))
		}
	}
	refuseWrite := func(operation, tree string, caller *stepClaimant, method string, input map[string]any, status int, code, explanation string) {
		t.Helper()
		before := readWorkflow()
		clients.call(r.d.base, tree, caller, method, input, nil).requireRefusal(t, status, code, explanation)
		requireUnchanged(operation, before)
	}

	const plan = `:::plan_task{#control role="implementer" merges="false"}
Complete this work while its sibling is open.
:::

:::plan_task{#build role="implementer" merges="false"}
Hold this work until its owner stops it.
:::

:::plan_task{#active role="implementer" merges="false"}
Keep working while the owner stops build.
:::
`
	artifact := r.document("plan.md", plan)
	args := map[string]any{"issue": r.key, "artifactId": artifact, "version": 1}
	previous := clients.previous
	current := clients.root
	registered := clients.call(r.d.base, previous, architect, "register_plan", args, nil)
	var selected api.PlanRegisterResponse
	if !registered.OK || json.Unmarshal(registered.Answer, &selected) != nil || selected.Plan.Version != 1 ||
		len(selected.Plan.Tasks) != 3 || selected.Plan.Tasks[0].ID != "control" ||
		selected.Plan.Tasks[1].ID != "build" || selected.Plan.Tasks[2].ID != "active" {
		t.Fatalf("the earlier plugin could not select the native plan: %s", registered)
	}
	approveTypedPlan(r)
	control := takeAttestationTask(r, client, "control", claim.RoleImplementer, "", 0)
	work := takeAttestationTask(r, client, "build", claim.RoleImplementer, "", 0)
	active := takeAttestationTask(r, client, "active", claim.RoleImplementer, "", 0)
	if control.saved.Session == work.saved.Session || active.saved.Session == work.saved.Session ||
		active.saved.Session == control.saved.Session || active.saved.Claim == work.saved.Claim {
		t.Fatal("the completed sibling, stopped task and active sibling must have distinct workers")
	}
	head := r.repo.Commit(t, claim.IssueBranch(r.key), map[string]string{"owner-client.txt": "owner client fixture\n"}, "Write the fixture result")
	facts := report.Facts{Summary: "Implemented the fixture change", Commit: head, Body: `{"change":"owner client fixture"}`}
	accepted := control.submit(t, client, facts)
	if accepted.Status != report.Accepted {
		t.Fatalf("the unclosed task's matching report = %+v, want an accepted receipt", accepted)
	}
	control.worker.endTurn()

	readArgs := map[string]any{"issue": r.key}
	clients.checkRefusedReads(r.d.base, work.worker, architect)
	clients.checkReads(r.d.base, work.worker, readArgs)

	legacy := r.document("positional-plan.md", planOf("implementer", "tester"))
	revised := r.upload("plan.md", strings.Replace(plan, "Hold this work", "Keep this work open", 1), r.live(artifact).Token)
	if revised.id != artifact || revised.version != 2 {
		t.Fatalf("publish plan version 2 on %s: got artifact %s, version %d", artifact, revised.id, revised.version)
	}
	newVersion := map[string]any{"issue": r.key, "artifactId": artifact, "version": revised.version}
	stop := map[string]any{"issue": r.key, "task": "build"}
	refuseWrite("worker registration of the newer plan", current, work.worker, "register_plan", newVersion,
		http.StatusForbidden, "ARCHITECT_REQUIRED", "architect grant required")
	refuseWrite("worker stop", previous, work.worker, "stop_task", stop,
		http.StatusForbidden, "ARCHITECT_REQUIRED", "architect grant required")
	refuseWrite("new positional plan", previous, architect, "register_plan", map[string]any{"issue": r.key, "artifactId": legacy, "version": 1},
		http.StatusConflict, "PLAN_REFUSED", "Give each runnable task one role and name its prerequisites in needs")
	refuseWrite("retired child rerun", previous, architect, "rerun_child", readArgs, http.StatusGone, "ROUTE_REMOVED", "escalate")
	refuseWrite("stop of an unknown task", current, architect, "stop_task", map[string]any{"issue": r.key, "task": "absent"},
		http.StatusNotFound, "TASK_NOT_FOUND", "absent")

	before := readWorkflow()
	beforeSlot := typedPlanSlot(t, before, "build")
	if before.Plan == nil || before.Plan.ArtifactID == nil || *before.Plan.ArtifactID != artifact ||
		before.Plan.Version == nil || *before.Plan.Version != 1 ||
		beforeSlot.ClosedAt != nil || beforeSlot.Attempt != work.saved.Attempt || beforeSlot.TeamRun != work.saved.TeamRun ||
		attestationAttempt(t, before, work.saved.Attempt).Report != nil {
		t.Fatalf("the older architect's plan did not launch the intended current work: plan %+v, task %+v", before.Plan, beforeSlot)
	}
	controlSlot := typedPlanSlot(t, before, "control")
	controlReport := attestationAttempt(t, before, accepted.Run).Report
	requireSiblingStanding := func(stage string, view dispatch.WorkflowSnapshot) {
		t.Helper()
		slot := typedPlanSlot(t, view, "control")
		if slot.Attempt != accepted.Run || !reflect.DeepEqual(slot, controlSlot) {
			t.Fatalf("%s: the sibling's current slot changed (attempt %s → %s)", stage, accepted.Run, slot.Attempt)
		}
		attempt := attestationAttempt(t, view, slot.Attempt)
		if !attempt.Current || !attempt.PassStands || attempt.Report == nil ||
			attempt.Report.Status != report.Accepted ||
			!attempt.Report.ForLaunch(r.key, accepted.Run, control.saved.Launch, control.saved.Session) ||
			attempt.Report.ID != accepted.ID || !attempt.Report.Facts.SameAs(accepted.Facts) ||
			!reflect.DeepEqual(attempt.Report, controlReport) {
			t.Fatalf("%s: the sibling lost its current standing result %s (current %t, stands %t, original receipt %t)",
				stage, accepted.ID, attempt.Current, attempt.PassStands, reflect.DeepEqual(attempt.Report, controlReport))
		}
	}
	requireSiblingStanding("before stopping build", before)
	activeSlot := typedPlanSlot(t, before, "active")
	activeLaunches := attestationAttempt(t, before, active.saved.Attempt).Launches
	activeTurn := r.d.claim(active.saved.Claim).LastTurnStart
	requireActiveSibling := func(stage string, view dispatch.WorkflowSnapshot) {
		t.Helper()
		slot := typedPlanSlot(t, view, "active")
		attempt := attestationAttempt(t, view, active.saved.Attempt)
		if !reflect.DeepEqual(slot, activeSlot) || slot.Attempt != active.saved.Attempt ||
			slot.TeamRun != active.saved.TeamRun || slot.ClosedAt != nil || slot.Cancelled ||
			!attempt.Current || attempt.Report != nil || !reflect.DeepEqual(attempt.Launches, activeLaunches) {
			t.Fatalf("%s: the active sibling lost its original task custody or launch", stage)
		}
		saved := readOwnerClientLaunch(t, r, active.saved)
		c := r.d.claim(active.saved.Claim)
		observed, err := r.rt.Probe(t.Context(), *saved.ProcessLocator)
		if err != nil || observed.Kind != runtime.Alive || saved.EndedAt != nil ||
			!c.InTurn || activeTurn == nil || c.LastTurnStart == nil || !c.LastTurnStart.Equal(*activeTurn) ||
			c.Generation != active.saved.ProcessGeneration || c.Session != active.saved.Session ||
			!reflect.DeepEqual(c.Locator, active.saved.ProcessLocator) {
			t.Fatalf("%s: the active sibling lost its original running process or turn (probe %v, error %v)", stage, observed.Kind, err)
		}
	}

	db, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatal("connect to the isolated Dispatch database to read exact-launch receipts")
	}
	t.Cleanup(func() { _ = db.Close(testwait.Context(t)) })
	requireTargetReceipts := func(stage string, want ...string) {
		t.Helper()
		var ids []string
		err := db.QueryRow(t.Context(), `
			select coalesce(array_agg(id::text order by seq), '{}'::text[])
			from workflow_run_reports where issue_key = $1 and run_id = $2::uuid and launch = $3`,
			r.key, work.saved.Attempt, int64(work.saved.Launch)).Scan(&ids)
		if err != nil || !slices.Equal(ids, want) {
			t.Fatalf("%s: stopped attempt %s launch %d has receipts %v, want %v (read error %v)",
				stage, work.saved.Attempt, work.saved.Launch, ids, want, err)
		}
	}

	missing := map[string]any{"issue": r.key, "artifactId": artifact, "version": revised.version + 1}
	refuseWrite("missing plan version", previous, architect, "register_plan", missing, http.StatusConflict,
		"VERSION_NOT_IN_DISPATCH", "give register_plan a version that Dispatch has")
	requireActiveSibling("before stopping build", readWorkflow())
	target := readOwnerClientLaunch(t, r, work.saved)
	observed, err := r.rt.Probe(t.Context(), *target.ProcessLocator)
	if err != nil || observed.Kind != runtime.Alive || target.EndedAt != nil {
		t.Fatalf("before stopping build: its original process was not running (probe %v, error %v)", observed.Kind, err)
	}

	grant := work.worker.grant()
	stopped := clients.call(r.d.base, current, architect, "stop_task", stop, nil)
	if !stopped.OK || string(stopped.Answer) != "{}" {
		t.Fatalf("the current architect's task stop: %s", stopped)
	}
	afterStop := readWorkflow()
	stoppedSlot := typedPlanSlot(t, afterStop, "build")
	if !reflect.DeepEqual(afterStop.Plan, before.Plan) || stoppedSlot.ClosedAt == nil || stoppedSlot.ReleaseID == "" ||
		stoppedSlot.Key != beforeSlot.Key || stoppedSlot.Attempt != beforeSlot.Attempt || stoppedSlot.TeamRun != beforeSlot.TeamRun ||
		stoppedSlot.Ready || stoppedSlot.LaunchReady || stoppedSlot.Cancelled {
		t.Fatalf("stop did not close the running task %s without changing its plan or attempt: %+v", beforeSlot.Key, stoppedSlot)
	}
	t.Logf("Dispatch closed task %s attempt %s release %s", stoppedSlot.Key, stoppedSlot.Attempt, stoppedSlot.ReleaseID)
	requireSiblingStanding("after stopping build", afterStop)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the stopped build launch to record its process end", func() bool {
		return readOwnerClientLaunch(t, r, work.saved).EndedAt != nil
	})
	observed, err = r.rt.Probe(t.Context(), *target.ProcessLocator)
	if err != nil || observed.Kind != runtime.Gone {
		t.Fatalf("stop did not end the original build process (probe %v, error %v)", observed.Kind, err)
	}
	requireActiveSibling("after the build process ended", readWorkflow())
	t.Logf("the build process for attempt %s launch %d ended while the active sibling remained in its turn", work.saved.Attempt, work.saved.Launch)

	beforeLegacy := readWorkflow()
	requireTargetReceipts("before the refused legacy completion")
	late := clients.call(r.d.base, previous, work.worker, "complete", map[string]any{"summary": facts.Summary, "grantId": grant},
		map[string]any{"commit": facts.Commit, "report": facts.Body})
	late.requireRefusal(t, http.StatusForbidden, "GRANT_REVOKED", "grant no longer belongs to an authenticated claim")
	requireTargetReceipts("after the refused legacy completion")
	requireUnchanged("refused legacy completion", beforeLegacy)

	wrongFacts := facts
	wrongFacts.Summary = "Report from the wrong worker session"
	wrongFacts.Body = `{"change":"wrong worker session fixture"}`
	wrong := report.Submission{Launch: work.saved.Launch, BindingID: work.saved.BindingID, Session: control.saved.Session, Facts: wrongFacts}
	beforeWrongSession := readWorkflow()
	requireTargetReceipts("before the refused native report")
	_, err = client.SubmitRunReport(t.Context(), r.key, work.saved.Attempt, wrong)
	requireAttestationRefusal(t, err, http.StatusForbidden, "RUN_REPORT_FORBIDDEN", "exact worker session")
	requireTargetReceipts("after the refused native report")
	requireUnchanged("refused native report from a different worker session", beforeWrongSession)
	receipt, err := work.send(t, client, facts)
	if err != nil || receipt.ID == "" || receipt.Status != report.Historical ||
		!receipt.ForLaunch(r.key, work.saved.Attempt, work.saved.Launch, work.saved.Session) || !receipt.Facts.SameAs(facts) {
		t.Fatalf("signed report on the stopped attempt = %+v, %v, want its own historical receipt only", receipt, err)
	}
	requireTargetReceipts("after the authorized native report", receipt.ID)
	kept, err := client.RunReportReceipt(t.Context(), r.key, work.saved.Attempt, receipt.ID)
	if err != nil || !reflect.DeepEqual(kept, receipt) {
		t.Fatalf("read-back of the stopped attempt's historical receipt = %+v, %v, want %+v", kept, err, receipt)
	}
	final := readWorkflow()
	if !reflect.DeepEqual(final.Plan, afterStop.Plan) {
		t.Fatalf("the late reports changed the selected plan: before %+v, after %+v", afterStop.Plan, final.Plan)
	}
	if slot := typedPlanSlot(t, final, "build"); slot.ClosedAt == nil ||
		!slot.ClosedAt.Equal(*stoppedSlot.ClosedAt) || slot.ReleaseID != stoppedSlot.ReleaseID ||
		slot.Key != stoppedSlot.Key || slot.Attempt != stoppedSlot.Attempt || slot.TeamRun != stoppedSlot.TeamRun ||
		slot.Ready || slot.LaunchReady || slot.Cancelled || slot.CompletedWithoutCommit {
		t.Fatalf("the late reports changed the stopped task: before %+v, after %+v", stoppedSlot, slot)
	}
	if standing := attestationAttempt(t, final, work.saved.Attempt); standing.Report != nil {
		t.Fatalf("the late reports became standing work on %s: %+v", work.saved.Attempt, standing.Report)
	}
	requireSiblingStanding("after the late reports", final)
	requireActiveSibling("after the late reports", final)
	activeFacts := facts
	activeFacts.Summary = "Completed the active sibling's original turn"
	activeReceipt := active.submit(t, client, activeFacts)
	if activeReceipt.Status != report.Accepted {
		t.Fatalf("the active sibling's original launch returned %s, want an accepted receipt", activeReceipt.Status)
	}
	requireAttestationResult(t, readWorkflow(), "active", activeReceipt)
	active.worker.endTurn()
	t.Logf("the active sibling's original launch accepted receipt %s", activeReceipt.ID)
	clients.checkReads(r.d.base, architect, readArgs)
	t.Logf("kept accepted receipt %s and historical receipt %s for distinct signed launches", accepted.ID, receipt.ID)
}

func readOwnerClientLaunch(t *testing.T, r *tasksRig, want store.SavedTaskLaunch) store.SavedTaskLaunch {
	t.Helper()
	got, err := r.st.ReadTaskLaunch(t.Context(), want.TaskLaunch, want.TeamRun)
	if err != nil || got.TaskLaunch != want.TaskLaunch || got.TaskLaunchProof != want.TaskLaunchProof || got.Claim != want.Claim ||
		got.Session != want.Session || got.ProcessGeneration != want.ProcessGeneration ||
		got.ProcessLocator == nil || !reflect.DeepEqual(got.ProcessLocator, want.ProcessLocator) {
		t.Fatalf("attempt %s launch %d lost its original saved binding or process (read error %v)", want.Attempt, want.Launch, err)
	}
	return got
}

type ownerStepsClient struct {
	t          *testing.T
	root       string
	previous   string
	bun        string
	contract   int
	fixtureEnv []string
}

func ownerStepsClients(t *testing.T) ownerStepsClient {
	t.Helper()
	const pinnedFloorEntry = 20261218082828
	const pinnedContract = 371
	if !api.ContractOrderStamped() {
		t.Fatal("the older client requires the daemon's merge-order stamp")
	}
	floor, current := api.DaemonAPIFloor(), api.DaemonAPIVersion()
	if pinnedFloor, ok := api.ContractNumber(pinnedFloorEntry); !ok || floor != pinnedFloor {
		t.Fatalf("daemon API floor is contract %d, want entry %d; update the dispatch_owner_source pin and fixture together", floor, pinnedFloorEntry)
	}
	tree := os.Getenv("LEGION_E2E_PREVIOUS_CLIENT")
	if !filepath.IsAbs(tree) {
		t.Fatal("LEGION_E2E_PREVIOUS_CLIENT must name the installed plugin's checkout")
	}
	environment := fixtureenv.Isolated(t.TempDir())
	printed := ownerClientCommand(t, tree, environment, nil, "bash", "scripts/daemon-contract.sh")
	contract, err := strconv.Atoi(strings.TrimSpace(string(printed)))
	if err != nil || contract != pinnedContract || contract < floor || contract >= current {
		t.Fatalf("pinned client reported %q, want contract %d at or above floor %d and below current %d", printed, pinnedContract, floor, current)
	}
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("installed plugin contract %d, daemon contract %d, pod floor %d", contract, current, floor)
	return ownerStepsClient{t: t, root: liveCLICheckout(t), previous: tree, bun: bun, contract: contract, fixtureEnv: environment}
}

func ownerClientCommand(t *testing.T, dir string, env []string, scrub *strings.Replacer, name string, args ...string) []byte {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), name, args...)
	cmd.WaitDelay = time.Second
	cmd.Dir, cmd.Env = dir, env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if scrub != nil {
		out = []byte(scrub.Replace(string(out)))
	}
	if err != nil {
		message := stderr.String()
		if scrub != nil {
			message = scrub.Replace(message)
		}
		t.Fatalf("%s %v in %s: %v; stdout %q; stderr %q", name, args, dir, err, out, message)
	}
	return out
}

type clientOutcome struct {
	OK       bool            `json:"ok"`
	Answer   json.RawMessage `json:"answer"`
	Error    string          `json:"error"`
	Status   int             `json:"status"`
	Code     string          `json:"code"`
	Message  string          `json:"message"`
	Contract int             `json:"contract"`
	Paths    []string        `json:"paths"`
}

func (o clientOutcome) String() string {
	if o.OK {
		return "answered " + string(o.Answer)
	}
	return fmt.Sprintf("threw %s %d %s: %s", o.Error, o.Status, o.Code, o.Message)
}

func (o clientOutcome) requireRefusal(t *testing.T, status int, code, words string) {
	t.Helper()
	if o.OK || o.Error != "LegionDaemonApiError" || o.Status != status || o.Code != code || !strings.Contains(o.Message, words) {
		t.Fatalf("client %s, want HTTP %d %q with %q", o, status, code, words)
	}
	t.Log(o)
}

func (l ownerStepsClient) call(daemon, tree string, c *stepClaimant, call string, args, body map[string]any) clientOutcome {
	t := l.t
	t.Helper()
	request := map[string]any{
		"daemon": daemon, "call": call, "args": args, "report": body,
		"claim": map[string]any{"sessionID": c.session, "tree": c.tree, "issue": c.issue, "role": c.role,
			"secret": c.secret, "claimToken": c.token},
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	env := append([]string{}, l.fixtureEnv...)
	env = append(env, "OWNER_STEPS_CLIENT_REQUEST="+string(encoded), "OWNER_STEPS_CLIENT_ROOT="+tree)
	credentials := []string{c.secret, string(c.token)}
	for _, key := range []string{"readSecret", "readClaimToken", "grantId"} {
		if value, ok := args[key].(string); ok {
			credentials = append(credentials, value)
		}
	}
	var replacements []string
	for _, credential := range credentials {
		if credential != "" {
			replacements = append(replacements, credential, "[redacted]")
		}
	}
	out := ownerClientCommand(t, l.root, env, strings.NewReplacer(replacements...), l.bun, filepath.Join(l.root, "scripts/e2e/owner-steps-client.ts"))
	var outcome clientOutcome
	if err := json.Unmarshal(out, &outcome); err != nil {
		t.Fatalf("decode %s from the client at %s: %v (%q)", call, tree, err, out)
	}
	want := api.DaemonAPIVersion()
	if tree == l.previous {
		want = l.contract
	}
	paths := map[string]string{
		"state": "/legion/v1/state", "record": "/legion/v1/issues/" + c.issue + "/record",
		"register_plan": "/legion/v1/plans/register", "rerun_child": "/legion/v1/children/rerun",
		"stop_task": "/legion/v1/tasks/stop", "complete": "/legion/v1/handoff/complete",
	}
	wantPaths := []string{paths[call]}
	switch call {
	case "register_plan", "stop_task", "rerun_child":
		wantPaths = append([]string{"/legion/v1/grants"}, wantPaths...)
	}
	if outcome.Contract != want || !slices.Equal(outcome.Paths, wantPaths) {
		t.Fatalf("%s used contract %d and paths %v, want contract %d and paths %v: %s", call, outcome.Contract, outcome.Paths, want, wantPaths, outcome)
	}
	return outcome
}

func (l ownerStepsClient) checkRefusedReads(daemon string, worker, architect *stepClaimant) {
	t := l.t
	t.Helper()
	if worker.token == "" || worker.secret == "" || architect.token == "" || architect.secret == "" ||
		worker.token == architect.token || worker.secret == architect.secret {
		t.Fatal("the worker and architect must have distinct registered read credentials")
	}
	reads := []struct {
		name string
		args map[string]any
	}{
		{"missing credential", map[string]any{"issue": worker.issue, "bare": true}},
		{"invalid secret", map[string]any{"issue": worker.issue, "readSecret": "unissued-" + randomSuffix(t)}},
		{"unknown claim", map[string]any{"issue": worker.issue, "readClaimToken": string(worker.token) + "-unissued"}},
		{"mismatched claim and secret", map[string]any{"issue": worker.issue, "readSecret": architect.secret}},
	}
	for _, tree := range []string{l.previous, l.root} {
		for _, method := range []string{"state", "record"} {
			for _, read := range reads {
				outcome := l.call(daemon, tree, worker, method, read.args, nil)
				t.Logf("contract %d: %s with %s", outcome.Contract, method, read.name)
				outcome.requireRefusal(t, http.StatusForbidden, "", "Invalid state read credential")
			}
		}
	}
}

func (l ownerStepsClient) checkReads(daemon string, reader *stepClaimant, args map[string]any) {
	t := l.t
	t.Helper()
	for _, tree := range []string{l.previous, l.root} {
		for _, method := range []string{"state", "record"} {
			answer := l.call(daemon, tree, reader, method, args, nil)
			var issue struct {
				Key        string `json:"key"`
				Generation uint64 `json:"generation"`
				Phase      string `json:"phase"`
			}
			if !answer.OK || json.Unmarshal(answer.Answer, &issue) != nil || issue.Key != reader.issue || issue.Generation != 1 || issue.Phase == "" {
				t.Fatalf("%s at contract %d did not parse the native issue %s: %s", method, answer.Contract, reader.issue, answer)
			}
			t.Logf("contract %d read %s generation %d (%s) using %s", answer.Contract, issue.Key, issue.Generation, issue.Phase, method)
		}
	}
}
