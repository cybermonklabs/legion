//go:build e2e

package daemon

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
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
	"github.com/sjawhar/legion/daemon/internal/treelock"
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
	var readRetainedHead atomic.Bool
	var holdReportReply atomic.Bool
	pendingReports := make(chan string, 1)
	reportPath := "/api/v2/issues/" + r.key + "/runs/" + run + "/reports"
	hasPullHead := func(snapshot dispatch.WorkflowSnapshot, head string) bool {
		return slices.ContainsFunc(snapshot.PullRequests, func(pull dispatch.WorkflowPull) bool {
			return strings.EqualFold(pull.Repository, liveRepo) && pull.Number == r.number && pull.Head == head
		})
	}
	proxy := httputil.NewSingleHostReverseProxy(origin)
	isImport := func(req *http.Request) bool {
		return req.Method == http.MethodPut && req.URL.Path == "/api/v2/issues/"+r.key+"/workflow/import"
	}
	proxy.ModifyResponse = func(reply *http.Response) error {
		if reply.Request.Method == http.MethodGet && reply.Request.URL.Path == "/api/v2/issues/"+r.key+"/workflow" && reply.StatusCode == http.StatusOK {
			body, err := io.ReadAll(reply.Body)
			_ = reply.Body.Close()
			if err != nil {
				return err
			}
			reply.Body = io.NopCloser(bytes.NewReader(body))
			var snapshot dispatch.WorkflowSnapshot
			switch encoding := reply.Header.Get("Content-Encoding"); encoding {
			case "", "identity":
				err = json.Unmarshal(body, &snapshot)
			case "gzip":
				reader, openErr := gzip.NewReader(bytes.NewReader(body))
				if openErr != nil {
					return openErr
				}
				defer reader.Close()
				err = json.NewDecoder(reader).Decode(&snapshot)
			default:
				return fmt.Errorf("workflow snapshot uses unsupported content encoding %q", encoding)
			}
			if err != nil {
				return err
			}
			attempt, found := taskAttemptOf(snapshot, run)
			if found && attempt.Report != nil && attempt.Report.ForLaunch(r.key, run, original.Claim.Generation, original.Session) &&
				hasPullHead(snapshot, r.head) {
				readRetainedHead.Store(true)
			}
			return nil
		}
		if reply.Request.Method != http.MethodPut {
			return nil
		}
		if reply.StatusCode == http.StatusServiceUnavailable && reply.Request.URL.Path == reportPath {
			body, err := io.ReadAll(reply.Body)
			_ = reply.Body.Close()
			if err != nil {
				return err
			}
			reply.Body = io.NopCloser(bytes.NewReader(body))
			select {
			case pendingReports <- string(body):
			default:
			}
			return nil
		}
		if reply.StatusCode != http.StatusOK {
			return nil
		}
		var held chan struct{}
		switch {
		case isImport(reply.Request) && holdImportReply.Load():
			held = afterCommit
		case reply.Request.URL.Path == reportPath && holdReportReply.Load():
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
	if wantPlacement.PullRequest != r.number {
		if _, err := r.st.Pool().Exec(t.Context(), `update step_starts set pr_repo = $3, pr_number = $4
			where issue = $1 and record->>'id' = $2 and run = 'open'`, r.key, run, liveRepo, r.number); err != nil {
			t.Fatal(err)
		}
		wantPlacement, _ = retainedWriterPlacement(t, r, run, originalWorkspace)
	}
	if wantPlacement.PullRequest != r.number || wantPlacement.Repository != liveRepo {
		t.Fatalf("the earlier attempt must name pull request %s#%d: %+v", liveRepo, r.number, wantPlacement)
	}
	previousDispatch := r.dispatch.binary
	candidateDispatch := os.Getenv("LEGION_E2E_TASK_UPGRADE_DISPATCH")
	oldDigest, newDigest := twoTreeDigest(t, previousDispatch), twoTreeDigest(t, candidateDispatch)
	if oldDigest == newDigest || !r.dispatch.stop() {
		t.Fatal("the earlier Dispatch writer did not stop before changing to the candidate binary")
	}
	r.dispatch.binary = candidateDispatch
	r.dispatch.acceptProofsAt(relay.URL)
	earlierHead := strings.Repeat("a", len(r.head))
	if earlierHead == r.head {
		t.Fatal("the recorded earlier head must differ from the synchronized head")
	}
	earlierAt := time.Now().UTC().Truncate(time.Microsecond)
	provider, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = provider.Close(testwait.Context(t)) })
	// The release harness runs Dispatch without a delivery consumer.
	if _, err := provider.Exec(t.Context(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
			attribution_source, attribution_complete, title, url, event_at, checked_at,
			verified_head_repository, verified_repository_head_sha, verified_repository_event_at)
		values ($1, $2, $3, $4, 'main', 'open', $5, 'title_body', true, $6, $7, $8, $8, $1, $3, $8)`,
		liveRepo, r.number, earlierHead, claim.IssueBranch(r.key), r.key, r.title,
		fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, r.number), earlierAt); err != nil {
		t.Fatal(err)
	}
	h.cfg.DispatchURL = relay.URL
	boot := func() { r.d = h.boot(input.Client, input.Client, nil) }
	read := func() dispatch.WorkflowSnapshot {
		var snapshot dispatch.WorkflowSnapshot
		r.dispatch.user(http.MethodGet, "/api/v2/issues/"+r.key+"/workflow", nil, http.StatusOK, &snapshot)
		return snapshot
	}
	startedTester := func() bool {
		return slices.ContainsFunc(r.d.claims(), func(c api.OperatorClaim) bool {
			return c.Issue == r.key && c.Role == claim.RoleTester && c.Session != ""
		})
	}
	readAttempts := func() []map[string]any {
		var snapshot struct {
			Attempts []map[string]any `json:"attempts"`
		}
		r.dispatch.user(http.MethodGet, "/api/v2/issues/"+r.key+"/workflow", nil, http.StatusOK, &snapshot)
		return snapshot.Attempts
	}
	readLaunches := func(q interface {
		QueryRow(context.Context, string, ...any) pgx.Row
	}) string {
		t.Helper()
		var launches string
		if err := q.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(l) order by run_id, launch), '[]')::text
			from workflow_run_launches l where issue_key = $1`, r.key).Scan(&launches); err != nil {
			t.Fatal(err)
		}
		return launches
	}
	baselineAttempts := readAttempts()
	if _, found := taskAttemptOf(read(), run); !found {
		t.Fatal("the original writer's attempt is missing from the pre-boot workflow")
	}
	baselineLaunches := readLaunches(provider)
	control, err := provider.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	controlID := uuid.NewString()
	if _, err := control.Exec(t.Context(), `insert into workflow_run_launches
		(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
		values ($1, $2, 1, 'early-tester-control', 'step', 3, 1, $3, $2)`,
		r.key, controlID, string(tester)); err != nil {
		_ = control.Rollback(t.Context())
		t.Fatal(err)
	}
	plantedLaunches := readLaunches(control)
	if err := control.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if plantedLaunches == baselineLaunches || !strings.Contains(plantedLaunches, controlID) || readLaunches(provider) != baselineLaunches {
		t.Fatal("early-start control did not expose one planted launch and restore the baseline")
	}
	t.Log("early-start control detected a planted launch binding and rolled it back")
	assertNoImport := func(stage string) {
		t.Helper()
		if !reflect.DeepEqual(readAttempts(), baselineAttempts) || readLaunches(provider) != baselineLaunches {
			t.Fatalf("%s: workflow attempts or stored launch bindings changed before import committed", stage)
		}
		var starts int
		if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from step_starts
			where issue = $1 and kind = 'step' and role = 'tester'`, r.key).Scan(&starts); err != nil {
			t.Fatal(err)
		}
		if starts != 0 {
			t.Fatalf("%s: observed %d tester start records", stage, starts)
		}
		for _, event := range daemonMessages(t, h.logs.String(), "supervise: launched") {
			token, ok := event["claim"].(string)
			if !ok {
				t.Fatal("process launch log contains no claim token")
			}
			c, found, err := r.st.ReadClaim(t.Context(), claim.Token(token))
			if err != nil {
				t.Fatal(err)
			}
			if found && c.Issue == r.key && c.Role == claim.RoleTester {
				t.Fatalf("%s: launched tester %s before import committed", stage, token)
			}
		}
	}
	heldImportTxn, releaseDispatchTxn := holdTaskImportAtCommit(t, r.dispatch.database, r.key)
	boot()
	var importTxn string
	r.await("Dispatch to reach the import transaction's commit", time.Minute, func() bool {
		importTxn = heldImportTxn()
		return importTxn != ""
	})
	assertNoImport("held import")
	if startedTester() || !sameRollbackPane(original, h.pane(worker)) {
		t.Fatal("candidate started a tester or replaced the original process before import")
	}
	if got := read(); !hasPullHead(got, earlierHead) {
		t.Fatalf("Dispatch did not read the earlier head %s before synchronization: %+v", earlierHead, got.PullRequests)
	}
	if got := taskImportWorkspace(t, h.pane(worker)); got != originalWorkspace {
		t.Fatalf("before Dispatch commit the original workspace was %q, now %q", originalWorkspace, got)
	}
	sourceAt := time.Now().UTC().Truncate(time.Microsecond)
	changed, err := r.st.Pool().Exec(t.Context(), `update pull_requests set head_sha = $4, head_updated_at = $5
		where issue = $1 and repo = $2 and number = $3 and head_sha = $6`,
		r.key, liveRepo, r.number, earlierHead, earlierAt, r.head)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("seed the earlier pull head: rows %d, error %v", changed.RowsAffected(), err)
	}
	assertLocalHeadStaysStale := func() {
		t.Helper()
		var head string
		var at time.Time
		err := r.st.Pool().QueryRow(t.Context(), `select head_sha, head_updated_at from pull_requests
			where issue = $1 and repo = $2 and number = $3`, r.key, liveRepo, r.number).Scan(&head, &at)
		if err != nil || head != earlierHead || !at.Equal(earlierAt) {
			t.Fatalf("local pull head is %s at %s, want the earlier head %s at %s: %v", head, at, earlierHead, earlierAt, err)
		}
	}
	observed, err := provider.Exec(t.Context(), `update pull_request_heads
		set head_sha = $4, event_at = $5, checked_at = $5, verified_repository_head_sha = $4, verified_repository_event_at = $5
		where repo = $1 and number = $2 and issue_key = $3 and head_sha = $6 and event_at = $7`,
		liveRepo, r.number, r.key, r.head, sourceAt, earlierHead, earlierAt)
	if err != nil || observed.RowsAffected() != 1 {
		t.Fatalf("record the synchronized head in Dispatch: rows %d, error %v", observed.RowsAffected(), err)
	}
	if got := read(); !hasPullHead(got, r.head) {
		t.Fatalf("Dispatch did not read the synchronized head %s during the blocked import: pulls %+v", r.head, got.PullRequests)
	}
	assertLocalHeadStaysStale()
	assertNoImport("synchronized head during the blocked import")
	if current := h.pane(worker); !sameRollbackPane(original, current) || taskImportWorkspace(t, current) != originalWorkspace {
		t.Fatal("the original pane or its workspace changed during the import boot before the worker's turn was released")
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
	if current := heldImportTxn(); current != importTxn {
		t.Fatalf("the import transaction changed before the crash: held %q, want %q", current, importTxn)
	}
	firstDaemon := killTaskImportDaemon(t, h)
	r.await("the killed daemon's Dispatch transaction to roll back", time.Minute, func() bool { return heldImportTxn() == "" })
	assertNoImport("interrupted import")
	releaseDispatchTxn()
	holdImportReply.Store(true)
	bootStart := time.Now()
	boot()
	testwait.ReceiveWithin(t, time.Minute, "the reply of the committed import", "Dispatch must commit before the reply is interrupted", afterCommit)
	committed := read()
	attempt := assertImportedWriterPlacement(t, committed, run, original, wantPlacement)
	if len(attempt.Launches) != 1 || attempt.Report != nil || startedTester() {
		t.Fatalf("the committed import added a launch, applied a report or started a tester: %+v", committed.Attempts)
	}
	workerClaim := func() api.OperatorClaim {
		for _, c := range r.d.claims() {
			if c.Token == worker {
				return c
			}
		}
		t.Fatalf("the daemon serves no claim %s", worker)
		return api.OperatorClaim{}
	}
	r.await("the worker's turn end to reach the boot after the crash", 2*time.Minute, func() bool {
		c := workerClaim()
		return !c.InTurn && c.LastTurnEnd != nil && c.LastTurnEnd.After(bootStart)
	})
	r.await("the worker to relaunch once onto the candidate plugin", time.Minute, func() bool {
		c := workerClaim()
		return c.Generation == original.Claim.Generation+1 && c.PluginContract == input.Client.Contract &&
			c.State == string(api.ClaimRunning) && c.Locator != nil && c.Locator.Tmux != nil
	})
	current := h.pane(worker)
	if current.Claim.Token != original.Claim.Token ||
		current.Claim.Issue != original.Claim.Issue || current.Claim.Role != original.Claim.Role ||
		current.Claim.Generation != original.Claim.Generation+1 || current.Claim.PluginContract != input.Client.Contract ||
		current.Session != original.Session || current.Claim.SessionFile != original.Claim.SessionFile ||
		taskImportWorkspace(t, current) != originalWorkspace {
		t.Fatal("the plugin refresh after the first daemon crash changed the original worker or its workspace")
	}
	const (
		refreshHeld    = "supervise: the process speaks another plugin contract; its relaunch waits for the agent's turn to end"
		refreshStarted = "supervise: the process speaks another plugin contract; relaunching it onto the current plugin"
		workerLaunched = "supervise: launched"
	)
	var lifecycle []string
	for _, event := range daemonMessages(t, h.logs.String(), "") {
		if event["claim"] != string(worker) {
			continue
		}
		switch event["msg"] {
		case refreshHeld, refreshStarted:
			if event["incarnation"] != original.Claim.Locator.Incarnation ||
				event["pluginContract"] != float64(original.Claim.PluginContract) ||
				event["daemonApiVersion"] != float64(input.Client.Contract) {
				t.Fatalf("stale-plugin handling did not refer to the original worker: %v", event)
			}
		case workerLaunched:
			if event["generation"] != float64(current.Claim.Generation) ||
				event["incarnation"] != current.Claim.Locator.Incarnation || event["resumed"] != true {
				t.Fatalf("the worker launch did not resume the original session: %v", event)
			}
		default:
			continue
		}
		lifecycle = append(lifecycle, fmt.Sprint(event["msg"]))
	}
	if !slices.Equal(lifecycle, []string{refreshHeld, refreshStarted, workerLaunched}) {
		t.Fatalf("the import replay did not keep the original process until its normal stale-plugin refresh: %v", lifecycle)
	}
	t.Logf("the original worker %s stayed on launch %d through the held import and resumed the same session on launch %d after its stale-plugin wait",
		worker, original.Claim.Generation, current.Claim.Generation)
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
	boot()
	var refusal string
	r.await("Dispatch to keep the retained report pending until it holds the repository ID", time.Minute, func() bool {
		select {
		case refusal = <-pendingReports:
			return true
		default:
			return false
		}
	})
	if !strings.Contains(refusal, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE") ||
		!strings.Contains(refusal, "holds no repository ID for "+liveRepo) || !strings.Contains(refusal, "/webhook/github") {
		t.Fatalf("the pending report's refusal does not name the missing evidence and its recovery record: %s", refusal)
	}
	t.Logf("PUT %s = %d %s", reportPath, http.StatusServiceUnavailable, refusal)
	if waiting, found := taskAttemptOf(read(), run); !found || waiting.Report != nil || startedTester() {
		t.Fatalf("the pending report left a receipt, lost the original attempt, or started work: %+v, found %t", waiting, found)
	}
	if staged, err := store.ReadTaskWorkflowReports(t.Context(), r.st.Pool(), r.key); err != nil || len(staged) != 1 || staged[0].Attempt != run {
		t.Fatalf("the daemon did not keep the pending report: %+v, %v", staged, err)
	}
	pendingDaemon := killTaskImportDaemon(t, h)
	const repositoryID, pullID = int64(1_000_001), int64(1_000_001_000_001)
	recovered, err := provider.Exec(t.Context(), `update pull_request_heads set pull_repository_id = $4, pull_request_id = $5
		where repo = $1 and number = $2 and issue_key = $3 and attribution_complete`,
		liveRepo, r.number, r.key, repositoryID, pullID)
	if err != nil || recovered.RowsAffected() != 1 {
		t.Fatalf("seed the pull's repository and pull IDs in Dispatch's attributed row: rows %d, error %v", recovered.RowsAffected(), err)
	}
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
	readLocalReceipt := func(stage string) *report.Receipt {
		t.Helper()
		var raw []byte
		if err := r.st.Pool().QueryRow(t.Context(), `select receipt from task_workflow_import_reports
			where issue = $1 and attempt = $2::uuid and launch = $3 and session = $4`,
			r.key, run, int64(original.Claim.Generation), original.Session).Scan(&raw); err != nil {
			t.Fatalf("%s: read the local report receipt for attempt %s launch %d session %s: %v",
				stage, run, original.Claim.Generation, original.Session, err)
		}
		if raw == nil {
			return nil
		}
		var stored report.Receipt
		if err := json.Unmarshal(raw, &stored); err != nil {
			t.Fatalf("%s: decode the local report receipt: %v", stage, err)
		}
		if stored.ID != kept.ID || !stored.ForLaunch(r.key, run, original.Claim.Generation, original.Session) ||
			!stored.Facts.SameAs(kept.Facts) {
			t.Fatalf("%s: local report receipt %+v does not match Dispatch receipt %+v", stage, stored, *kept)
		}
		return &stored
	}
	reportDaemon := killTaskImportDaemon(t, h)
	holdReportReply.Store(false)
	boot()
	var localBeforeRestart *report.Receipt
	r.await("the daemon to persist the recovered report receipt", time.Minute, func() bool {
		localBeforeRestart = readLocalReceipt("after report acknowledgment")
		return localBeforeRestart != nil
	})
	writeTaskImportEvidence(t, out, "task-import-local-receipt-before-restart.json", map[string]any{
		"local": localBeforeRestart, "dispatch": kept,
	})
	r.await("the daemon to read the original attempt and the synchronized head from Dispatch", time.Minute, readRetainedHead.Load)
	assertLocalHeadStaysStale()
	h.stop()
	const wrongLocalReceipt = "00000000-0000-0000-0000-000000000000"
	if err := store.TransactScoped(t.Context(), r.st.Pool(), "change the acknowledged local test receipt", treelock.ForIssues(r.key), func(ctx context.Context, tx pgx.Tx) error {
		changed, err := tx.Exec(ctx, `update task_workflow_import_reports
			set receipt = jsonb_set(receipt, '{id}', to_jsonb($6::text))
			where issue = $1 and attempt = $2::uuid and launch = $3 and session = $4 and receipt->>'id' = $5`,
			r.key, run, int64(original.Claim.Generation), original.Session, kept.ID, wrongLocalReceipt)
		if err != nil {
			return err
		}
		if changed.RowsAffected() != 1 {
			return fmt.Errorf("changed %d retained report rows, want one", changed.RowsAffected())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("persistence control changed the daemon's acknowledged local receipt from %s to %s for attempt %s", kept.ID, wrongLocalReceipt, run)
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
	recoveredPlacement := wantPlacement
	recoveredPlacement.RepositoryID, recoveredPlacement.PullID = repositoryID, pullID
	recoveredAttempt := assertImportedWriterPlacement(t, read(), run, original, recoveredPlacement)
	if got := taskImportCheckoutHead(r, originalWorkspace); got != checkoutHead {
		t.Fatalf("importing the report moved the original checkout from %s to %s", checkoutHead, got)
	}
	if recoveredAttempt.Report == nil || recoveredAttempt.Report.ID != kept.ID ||
		!recoveredAttempt.Report.ForLaunch(r.key, run, original.Claim.Generation, original.Session) ||
		!recoveredAttempt.Report.Facts.SameAs(kept.Facts) || len(r.dispatch.handoffs(r.key)) != 1 {
		t.Fatal("the next boot lost or replaced the original Dispatch report")
	}
	writeTaskImportEvidence(t, out, "task-import-dispatch-receipt-after-restart.json", map[string]any{
		"dispatch": recoveredAttempt.Report,
	})
	localAfterRestart := readLocalReceipt("after the final boot")
	if localAfterRestart == nil {
		t.Fatalf("after the final boot: the daemon's local report receipt %s is null", kept.ID)
	}
	writeTaskImportEvidence(t, out, "task-import-local-receipt-after-restart.json", map[string]any{
		"local": localAfterRestart, "dispatch": recoveredAttempt.Report,
	})
	evidence := map[string]any{"writer": input.Server.Commit, "candidate": input.Client.Commit,
		"attempt": run, "session": original.Session, "launch": kept.Launch, "receipt": kept.ID, "commit": kept.Commit,
		"boots": h.bootCount, "pause": standing.ID, "workspace": originalWorkspace, "checkoutHead": checkoutHead,
		"launchPlacement": wantPlacement, "killedDaemons": []int{firstDaemon, secondDaemon, pendingDaemon, reportDaemon},
		"writerDispatch": oldDigest, "candidateDispatch": newDigest}
	evidence["staleLocalHead"], evidence["synchronizeHead"] = earlierHead, r.head
	writeTaskImportEvidence(t, out, "task-import-retained.json", evidence)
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

func holdTaskImportAtCommit(t *testing.T, database, issue string) (held func() string, release func()) {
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
	held = func() string {
		var waiting []string
		err := conn.QueryRow(ctx, `select coalesce(array_agg(concat_ws(':', l.pid, a.backend_start, a.xact_start)), '{}')
			from pg_locks l join pg_stat_activity a on a.pid = l.pid
			where l.locktype = 'advisory' and l.database = (select oid from pg_database where datname = current_database())
			and l.classid = 7201 and l.objid = 4187 and l.objsubid = 2 and not l.granted`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		switch len(waiting) {
		case 0:
			return ""
		case 1:
			return waiting[0]
		default:
			t.Fatalf("more than one Dispatch transaction reached the held import: %v", waiting)
			return ""
		}
	}
	release = func() {
		if _, err := conn.Exec(ctx, `drop trigger test_hold_task_import on workflow_task_imports;
			drop function test_hold_task_import();
			select pg_advisory_unlock(7201, 4187);`); err != nil {
			t.Fatal(err)
		}
	}
	return held, release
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
