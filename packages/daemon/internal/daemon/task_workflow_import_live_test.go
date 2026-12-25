//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTaskWorkflowImportContinuesAReleasedWriterLive(t *testing.T) {
	const setup = "scripts/e2e/composed-workflows.sh --cases upgrade --seed writers"
	if os.Getenv("LEGION_E2E_TASK_UPGRADE") != "1" {
		t.Skip(setup + " supplies exact earlier writer binaries and live services")
	}
	fixtureenv.Live(t)
	requireHandoffReportInputs(t, setup, "LEGION_E2E_TWO_TREE_INPUT", liveOmpPathEnv, liveNATSURLEnv, "LEGION_TEST_PG_DSN",
		"LEGION_E2E_PREBUILT_ENVOY", "LEGION_E2E_TASK_UPGRADE_DISPATCH")
	input := loadTwoTreeInputs(t)
	switch input.Server.Ref {
	case "legion-v34.1.0":
		if input.Server.Commit != "6ca8f1c4c98f4547a9dddac43fe78d7b6ea19865" || input.Server.Tree != "60d69bceeb87b719c7974917acf60bf62518b3a8" {
			t.Fatal("the v34.1.0 writer has another source identity")
		}
	case "legion-v35.2.2":
		if input.Server.Commit != "a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7" || input.Server.Tree != "e63783ddd43d83223ac2a7487d637cf1d54175dd" {
			t.Fatal("the v35.2.2 writer has another source identity")
		}
	default:
		t.Fatalf("unsupported task import witness %s", input.Server.Ref)
	}
	if input.Server.Commit == input.Client.Commit || input.Old != nil || input.ViaSupport || input.Controls["twoTree"] != "" || input.Controls["rollback"] != "" {
		t.Fatal("this case needs the pinned earlier writer and a separate candidate")
	}
	writerInput := *input
	writerInput.Old = &writerInput.Server
	r := newLateCompletionLive(t, runtime.BackendOmp, &writerInput, "task-import", "")
	worker := r.token(claim.RoleImplementer)
	tester := r.token(claim.RoleTester)
	r.heldTurn(claim.RoleImplementer, phase.Implementing, r.implementerCall)
	original := r.twoTree.pane(worker)
	if original.Claim.PluginContract != input.Server.Contract {
		t.Fatalf("the original implementer uses contract %d, want the released writer's %d", original.Claim.PluginContract, input.Server.Contract)
	}
	originalWorkspace := taskImportWorkspace(t, original)
	workspaceIdentity, err := os.Stat(originalWorkspace)
	if err != nil {
		t.Fatal(err)
	}
	previous := legacyImplementationBefore(r)
	var run string
	for id, open := range previous {
		if open {
			if run != "" {
				t.Fatal("the earlier writer has two open implementation attempts")
			}
			run = id
		}
	}
	if run == "" || original.Session == "" {
		t.Fatal("the earlier writer did not leave a live, published implementation attempt")
	}
	wantPlacement, checkoutHead := retainedWriterPlacement(t, r, run, originalWorkspace)
	out := filepath.Dir(os.Getenv("LEGION_E2E_TWO_TREE_INPUT"))
	writeTaskImportEvidence(t, out, "task-import-original-open-launch.json", map[string]any{
		"issue": r.key, "writer": input.Server.Commit, "attempt": run, "session": original.Session,
		"launch": original.Claim.Generation, "workerPID": original.HostPID, "workspace": originalWorkspace,
		"checkoutHead": checkoutHead, "placement": wantPlacement,
	})
	origin, err := url.Parse(r.dispatch.base)
	if err != nil {
		t.Fatal(err)
	}
	afterCommit := make(chan struct{}, 1)
	afterReport := make(chan struct{}, 1)
	var holdImportReply atomic.Bool
	var holdReportReply atomic.Bool
	proxy := httputil.NewSingleHostReverseProxy(origin)
	isImport := func(req *http.Request) bool {
		return req.Method == http.MethodPut && req.URL.Path == "/api/v2/issues/"+r.key+"/workflow/import"
	}
	proxy.ModifyResponse = func(reply *http.Response) error {
		if reply.Request.Method != http.MethodPut || reply.StatusCode != http.StatusOK {
			return nil
		}
		var held chan struct{}
		switch {
		case isImport(reply.Request) && holdImportReply.Load():
			held = afterCommit
		case reply.Request.URL.Path == "/api/v2/issues/"+r.key+"/runs/"+run+"/report" && holdReportReply.Load():
			held = afterReport
		default:
			return nil
		}
		select {
		case held <- struct{}{}:
		default:
		}
		<-reply.Request.Context().Done()
		return reply.Request.Context().Err()
	}
	relay := httptest.NewServer(proxy)
	t.Cleanup(relay.Close)
	h := r.twoTree
	t.Cleanup(h.stop)
	h.stop()
	previousDispatch := r.dispatch.binary
	candidateDispatch := os.Getenv("LEGION_E2E_TASK_UPGRADE_DISPATCH")
	oldDigest, newDigest := twoTreeDigest(t, previousDispatch), twoTreeDigest(t, candidateDispatch)
	if oldDigest == newDigest || !r.dispatch.stop() {
		t.Fatal("the earlier Dispatch writer did not stop before changing to the candidate binary")
	}
	r.dispatch.binary = candidateDispatch
	r.dispatch.start()
	h.cfg.DispatchURL = relay.URL
	boot := func() { r.d = h.boot(input.Client, input.Client, nil) }
	read := func() dispatch.WorkflowSnapshot {
		var snapshot dispatch.WorkflowSnapshot
		r.dispatch.user(http.MethodGet, "/api/v2/issues/"+r.key+"/workflow", nil, http.StatusOK, &snapshot)
		return snapshot
	}
	startedTester := func() bool {
		return slices.ContainsFunc(r.d.claims(), func(c api.OperatorClaim) bool { return c.Token == tester && c.Session != "" })
	}
	dispatchTxnBlocked, releaseDispatchTxn := holdTaskImportAtCommit(t, r.dispatch.database, r.key)
	boot()
	r.await("Dispatch to reach the import transaction's commit", time.Minute, func() bool { return dispatchTxnBlocked() })
	if got := read(); len(got.Attempts) != 0 || startedTester() || !sameRollbackPane(original, h.pane(worker)) {
		t.Fatalf("candidate made work or replaced the original process before import: %+v", got.Attempts)
	}
	if got := taskImportWorkspace(t, h.pane(worker)); got != originalWorkspace {
		t.Fatalf("before Dispatch commit the original workspace was %q, now %q", originalWorkspace, got)
	}
	r.implementerCall.release()
	if result := r.implementerCall.awaitResult(t, time.Minute); result.isError {
		t.Fatalf("the original worker could not retain its report: %s", result.text)
	}
	staged, err := store.ReadTaskWorkflowReports(t.Context(), r.st.Pool(), r.key)
	if err != nil || len(staged) != 1 || staged[0].Attempt != run || staged[0].Session != original.Session || staged[0].Launch != original.Claim.Generation {
		t.Fatalf("report staged under another attempt or session: %+v, error %v", staged, err)
	}
	if len(r.dispatch.handoffs(r.key)) != 0 || startedTester() {
		t.Fatal("the report or a successor appeared before the issue import committed")
	}
	firstDaemon := killTaskImportDaemon(t, h)
	r.await("the killed daemon's Dispatch transaction to roll back", time.Minute, func() bool { return !dispatchTxnBlocked() })
	if got := read(); len(got.Attempts) != 0 {
		t.Fatalf("the interrupted Dispatch transaction left attempts: %+v", got.Attempts)
	}
	releaseDispatchTxn()
	holdImportReply.Store(true)
	boot()
	testwait.ReceiveWithin(t, time.Minute, "the reply of the committed import", "Dispatch must commit before the reply is interrupted", afterCommit)
	committed := read()
	attempt := assertImportedWriterPlacement(t, committed, run, original, wantPlacement)
	if attempt.Report != nil || startedTester() {
		t.Fatalf("the committed import did work before applying the original writer's report: %+v", committed.Attempts)
	}
	if current := h.pane(worker); !sameRollbackPane(original, current) || taskImportWorkspace(t, current) != originalWorkspace {
		t.Fatal("the first daemon crash changed the original worker or its workspace")
	}
	localStage, err := store.ReadTaskWorkflowImport(t.Context(), r.st.Pool(), r.key)
	if err != nil || localStage.Imported {
		t.Fatalf("the daemon marked an unreceived import as complete: %+v, error %v", localStage, err)
	}
	secondDaemon := killTaskImportDaemon(t, h)
	paused, _, err := r.st.Pause(t.Context(), store.PauseRequest{
		Project: r.cfg.Project, By: store.PauseActor{Kind: store.PauseByOperator},
		At: time.Now(), Reason: "Keep new starts held during import recovery", StopRow: pause.StopRow,
	})
	if err != nil {
		t.Fatal(err)
	}
	holdImportReply.Store(false)
	holdReportReply.Store(true)
	boot()
	testwait.ReceiveWithin(t, time.Minute, "the accepted report's reply", "Dispatch must commit the report before the reply is interrupted", afterReport)
	var kept *report.Receipt
	r.await("Dispatch to accept the retained report of the original worker", time.Minute, func() bool {
		for _, a := range read().Attempts {
			if a.ID == run && a.Report != nil {
				kept = a.Report
				return true
			}
		}
		return false
	})
	if !kept.ForLaunch(r.key, run, original.Claim.Generation, original.Session) || kept.Commit != r.head || len(r.dispatch.handoffs(r.key)) != 1 {
		t.Fatalf("Dispatch did not keep one result for the original attempt: %+v", kept)
	}
	pending, err := store.ReadTaskWorkflowReports(t.Context(), r.st.Pool(), r.key)
	if err != nil || len(pending) != 1 || pending[0].Attempt != run {
		t.Fatalf("the daemon did not keep the report awaiting its reply: %+v, %v", pending, err)
	}
	reportDaemon := killTaskImportDaemon(t, h)
	holdReportReply.Store(false)
	boot()
	r.await("the daemon to persist the recovered report receipt", time.Minute, func() bool {
		pending, err := store.ReadTaskWorkflowReports(t.Context(), r.st.Pool(), r.key)
		if err != nil {
			t.Fatal(err)
		}
		return len(pending) == 0
	})
	h.stop()
	boot()
	pending, err = store.ReadTaskWorkflowReports(t.Context(), r.st.Pool(), r.key)
	if err != nil || len(pending) != 0 {
		t.Fatalf("the next boot reported unsettled legacy work: %+v, %v", pending, err)
	}
	standing, open, err := r.st.OpenPause(t.Context(), r.cfg.Project)
	if err != nil || !open || standing.ID != paused.ID || startedTester() {
		t.Fatalf("the original project pause did not hold across the two candidate boots: %+v, %t, %v", standing, open, err)
	}
	heldWorkspace, err := os.Stat(originalWorkspace)
	if err != nil || !os.SameFile(workspaceIdentity, heldWorkspace) {
		t.Fatalf("the recovered daemon replaced workspace %q: %v", originalWorkspace, err)
	}
	recoveredAttempt := assertImportedWriterPlacement(t, read(), run, original, wantPlacement)
	if got := taskImportCheckoutHead(r, originalWorkspace); got != checkoutHead {
		t.Fatalf("importing the report moved the original checkout from %s to %s", checkoutHead, got)
	}
	if recoveredAttempt.Report == nil || recoveredAttempt.Report.ID != kept.ID || len(r.dispatch.handoffs(r.key)) != 1 {
		t.Fatal("the next boot lost or replaced the original report")
	}
	evidence := map[string]any{"writer": input.Server.Commit, "candidate": input.Client.Commit,
		"attempt": run, "session": original.Session, "launch": kept.Launch, "receipt": kept.ID, "commit": kept.Commit,
		"boots": h.bootCount, "pause": standing.ID, "workspace": originalWorkspace, "checkoutHead": checkoutHead,
		"launchPlacement": wantPlacement, "killedDaemons": []int{firstDaemon, secondDaemon, reportDaemon},
		"writerDispatch": oldDigest, "candidateDispatch": newDigest}
	writeTaskImportEvidence(t, out, "task-import-retained.json", evidence)
	if input.Server.Ref == "legion-v35.2.2" {
		verifyTaskImportRollback(t, r, input.Client, input.Server, worker, run, kept)
	}
	evidence["complete"] = true
	writeTaskImportEvidence(t, out, "task-import-complete.json", evidence)
}

func writeTaskImportEvidence(t *testing.T, out, name string, evidence map[string]any) {
	t.Helper()
	body, err := json.MarshalIndent(evidence, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, filepath.Join(out, name), string(body)+"\n")
}

func taskImportWorkspace(t *testing.T, pane twoTreePane) string {
	t.Helper()
	workspace, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pane.HostPID))
	if err != nil || !filepath.IsAbs(workspace) {
		t.Fatalf("read the workspace of the original worker PID %d: %q, %v", pane.HostPID, workspace, err)
	}
	return workspace
}

func retainedWriterPlacement(t *testing.T, r *lateCompletionLive, attempt, workspace string) (report.Placement, string) {
	t.Helper()
	want := report.Placement{Workspace: "issue"}
	if err := r.st.Pool().QueryRow(t.Context(), `
		select branch, coalesce(nullif(pr_repo, ''), $3), start_commit, coalesce(pr_number, 0)
		from step_starts where issue = $1 and record->>'id' = $2 and run = 'open'`,
		r.key, attempt, liveRepo).Scan(&want.PlaceKey, &want.Repository, &want.Revision, &want.PullRequest); err != nil {
		t.Fatalf("read the earlier writer's open attempt %s: %v", attempt, err)
	}
	branch := claim.IssueBranch(r.key)
	head := taskImportCheckoutHead(r, workspace)
	if want.PlaceKey != branch || want.Repository != liveRepo || head != r.head || r.pushedHead() != r.head {
		t.Fatalf("the earlier writer did not hold %s in %s at %s: placement %+v, checkout %s", branch, liveRepo, r.head, want, head)
	}
	if want.Revision != "" {
		if _, err := r.run.Try(workspace, "git", "merge-base", "--is-ancestor", want.Revision, head); err != nil {
			t.Fatalf("the earlier writer's recorded start %s is absent from its checkout at %s: %v", want.Revision, head, err)
		}
	}
	return want, head
}

func taskImportCheckoutHead(r *lateCompletionLive, workspace string) string {
	return strings.TrimSpace(r.run.Out(workspace, "jj", "--ignore-working-copy", "log", "-r", "@-", "--no-graph", "-T", "commit_id"))
}

func assertImportedWriterPlacement(t *testing.T, snapshot dispatch.WorkflowSnapshot, run string, original twoTreePane, want report.Placement) dispatch.WorkflowAttempt {
	t.Helper()
	attempt, found := taskAttemptOf(snapshot, run)
	if !found {
		t.Fatalf("Dispatch did not retain the original attempt %s", run)
	}
	if !slices.ContainsFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
		return launch.Number == original.Claim.Generation && launch.Session == original.Session &&
			launch.Placement != nil && *launch.Placement == want
	}) {
		t.Fatalf("Dispatch launches of the original attempt %s = %+v, want launch %d, session %s, and placement %+v",
			run, attempt.Launches, original.Claim.Generation, original.Session, want)
	}
	return attempt
}

func holdTaskImportAtCommit(t *testing.T, database, issue string) (blocked func() bool, release func()) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatalf("open the isolated Dispatch database to hold the import transaction: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(testwait.Context(t)) })
	var issueSQL string
	if err := conn.QueryRow(ctx, `select quote_literal($1::text)`, issue).Scan(&issueSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `
		create function test_hold_task_import() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(7201, 4187);
			return new;
		end $$;
		create constraint trigger test_hold_task_import after insert on workflow_task_imports
		deferrable initially deferred for each row when (new.issue_key = `+issueSQL+`) execute function test_hold_task_import();
		select pg_advisory_lock(7201, 4187);`); err != nil {
		t.Fatal(err)
	}
	blocked = func() bool {
		var waiting bool
		err := conn.QueryRow(ctx, `select exists (select 1 from pg_locks
			where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database())
			and classid = 7201 and objid = 4187 and objsubid = 2 and not granted)`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		return waiting
	}
	release = func() {
		if _, err := conn.Exec(ctx, `drop trigger test_hold_task_import on workflow_task_imports;
			drop function test_hold_task_import();
			select pg_advisory_unlock(7201, 4187);`); err != nil {
			t.Fatal(err)
		}
	}
	return blocked, release
}

func killTaskImportDaemon(t *testing.T, harness *twoTreeHarness) int {
	t.Helper()
	process := harness.process
	pid := process.Process.Pid
	if err := process.Process.Kill(); err != nil {
		t.Fatalf("kill the candidate daemon PID %d at the held import: %v", pid, err)
	}
	select {
	case <-harness.exited:
	case <-time.After(time.Minute):
		t.Fatalf("the candidate daemon PID %d did not exit", pid)
	}
	wait, ok := process.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !wait.Signaled() || wait.Signal() != syscall.SIGKILL {
		t.Fatalf("the candidate daemon PID %d exited without SIGKILL: %v", pid, process.ProcessState)
	}
	harness.captureServerObservations()
	harness.process = nil
	return pid
}

func verifyTaskImportRollback(t *testing.T, r *lateCompletionLive, candidate, target twoTreeBuild, worker claim.Token, run string, kept *report.Receipt) {
	t.Helper()
	t.Setenv("COMPLETION_ROLLBACK_EVIDENCE_DIR", filepath.Join(filepath.Dir(os.Getenv("LEGION_E2E_TWO_TREE_INPUT")), "way-back"))
	r.stopHeadForCompletionRollback()
	for _, name := range []string{"project-exact-report", "repeat-exact-report"} {
		output, err := taskImportRollbackCommand(t, r, candidate)
		writeProofFile(t, filepath.Join(os.Getenv("COMPLETION_ROLLBACK_EVIDENCE_DIR"), name+".log"), string(output))
		if err != nil {
			t.Fatalf("project the original Dispatch report with the daemon stopped: %v\n%s", err, output)
		}
	}
	r.applyDocumentedCompletionRollback(target, false)
	r.twoTree.cfg.DispatchURL = r.dispatch.base
	r.d = r.twoTree.boot(target, target, nil)
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
	if status != http.StatusOK {
		t.Fatalf("resume the rolled-back project: %d %s", status, body)
	}
	status, body = r.d.request(http.MethodGet, "/legion/v1/issues/"+r.key+"/record?claim="+url.QueryEscape(string(worker)), nil, true)
	var issue api.Issue
	if err := json.Unmarshal(body, &issue); err != nil || status != http.StatusOK {
		t.Fatalf("read the rolled-back issue record: %d %s, %v", status, body, err)
	}
	implementation := issue.Workers[claim.RoleImplementer]
	if issue.Phase == phase.Implementing || implementation.HandoffRecord == nil || implementation.HandoffRecord.ID != kept.HandoffID ||
		implementation.HandoffCommit != kept.Commit {
		t.Fatalf("the earlier daemon still owes implementation after Dispatch accepted %s for run %s: phase %s, implementation %+v",
			kept.ID, run, issue.Phase, implementation)
	}
	r.heldTurn(claim.RoleTester, phase.Testing, r.testerCall)
	for _, event := range daemonMessages(t, r.twoTree.logs.String(), "supervise: launched") {
		if event["claim"] == string(worker) {
			t.Fatalf("rollback relaunched the original implementation after receipt %s: %+v", kept.ID, event)
		}
	}
	if reports := r.dispatch.handoffs(r.key); len(reports) != 1 || reports[0].ID != kept.HandoffID {
		t.Fatalf("rollback replaced or duplicated handoff %s: %+v", kept.HandoffID, reports)
	}
	r.twoTree.stop()
	if _, _, err := r.st.Pause(t.Context(), store.PauseRequest{
		Project: r.cfg.Project, By: store.PauseActor{Kind: store.PauseByOperator}, At: time.Now(),
		Reason: "Keep the earlier daemon stopped during the new plan control", StopRow: pause.StopRow,
	}); err != nil {
		t.Fatal(err)
	}
	client := dispatch.New(r.dispatch.base, api.DaemonAPIVersion(), dispatch.BearerTransport(r.dispatch.token, nil))
	snapshot, err := client.WorkflowSnapshot(t.Context(), r.key)
	if err != nil || snapshot.Plan == nil {
		t.Fatalf("read the selected task plan before replacing it: %+v, %v", snapshot.Plan, err)
	}
	newID := uuid.NewString()
	selected, err := client.PutTaskPlan(t.Context(), r.key, newID, dispatch.TaskPlanWrite{
		Source: "default", Generation: uint64(snapshot.Plan.Generation + 1),
		Tasks: []dispatch.WorkflowTask{
			{ID: "first", Role: "implementer", Merges: new(false)},
			{ID: "second", Role: "implementer", Merges: new(false)},
			{ID: "check", Role: "reviewer", Needs: []string{"second"}, Attests: []string{"first"}},
		},
	})
	if err != nil || selected.ID != newID {
		t.Fatalf("select a new graph with distinct dependency and attestation inputs: %+v, %v", selected, err)
	}
	output, err := taskImportRollbackCommand(t, r, candidate)
	writeProofFile(t, filepath.Join(os.Getenv("COMPLETION_ROLLBACK_EVIDENCE_DIR"), "refuse-new-graph.log"), string(output))
	if err == nil || !strings.Contains(string(output), newID) || !strings.Contains(string(output), "remains in Dispatch") {
		t.Fatalf("rolling back a new plan should identify its unavailable disposition: %v\n%s", err, output)
	}
	snapshot, err = client.WorkflowSnapshot(t.Context(), r.key)
	if err != nil || snapshot.Plan == nil || snapshot.Plan.ID != newID {
		t.Fatalf("unavailable rollback changed the selected plan: %+v, %v", snapshot.Plan, err)
	}
}

func taskImportRollbackCommand(t *testing.T, r *lateCompletionLive, candidate twoTreeBuild) ([]byte, error) {
	t.Helper()
	h := r.twoTree
	cmd := exec.CommandContext(t.Context(), filepath.Join(filepath.Dir(candidate.Legion), "legiond"),
		"rollback-task-workflow", "--config", filepath.Join(h.work, "legion.yaml"))
	cmd.Dir = h.home
	cmd.Env = append(fixtureenv.Isolated(h.home), "HOME="+h.home, "HTTPS_PROXY="+h.proxy, "HTTP_PROXY="+h.proxy,
		"NO_PROXY=127.0.0.0/8,localhost,::1", "SSL_CERT_FILE="+h.ca)
	cmd.Env = append(cmd.Env, h.environment...)
	return cmd.CombinedOutput()
}
