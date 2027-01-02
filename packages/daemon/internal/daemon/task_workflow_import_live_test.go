//go:build e2e

package daemon

import (
	"bytes"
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
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTaskWorkflowImportContinuesAReleasedWriterLive imports the work the legion-v34.1.0 writer left.
func TestTaskWorkflowImportContinuesAReleasedWriterLive(t *testing.T) {
	runTaskWorkflowImport(t, taskWorkflowImportInput(t, "legion-v34.1.0"), taskImportAnyTurn)
}

// TestTaskWorkflowImportContinuesAnOpenTurnLive imports the work the legion-v35.2.2 writer left
// while its implementer's turn is still open.
func TestTaskWorkflowImportContinuesAnOpenTurnLive(t *testing.T) {
	runTaskWorkflowImport(t, taskWorkflowImportInput(t, "legion-v35.2.2"), taskImportOpenTurn)
}

// TestTaskWorkflowImportContinuesAnIdleImplementerLive imports the work the legion-v35.2.2 writer
// left while its implementer is idle between two turns.
func TestTaskWorkflowImportContinuesAnIdleImplementerLive(t *testing.T) {
	runTaskWorkflowImport(t, taskWorkflowImportInput(t, "legion-v35.2.2"), taskImportIdleTurn)
}

type taskImportTurn int

const (
	taskImportAnyTurn taskImportTurn = iota
	taskImportOpenTurn
	taskImportIdleTurn
)

func taskWorkflowImportInput(t *testing.T, release string) *twoTreeInputs {
	t.Helper()
	const setup = "scripts/e2e/composed-workflows.sh --cases upgrade --seed writers"
	if os.Getenv("LEGION_E2E_TASK_UPGRADE") != "1" {
		t.Skip(setup + " supplies exact earlier writer binaries and live services")
	}
	fixtureenv.Live(t)
	requireHandoffReportInputs(t, setup, "LEGION_E2E_TWO_TREE_INPUT", liveOmpPathEnv, liveNATSURLEnv, "LEGION_TEST_PG_DSN",
		"LEGION_E2E_PREBUILT_ENVOY", "LEGION_E2E_TASK_UPGRADE_DISPATCH", coveredMigrationsDispatchEnv)
	input := loadTwoTreeInputs(t)
	if input.Server.Ref != release {
		t.Fatalf("this import needs the %s writer, and the driver run supplies %s", release, input.Server.Ref)
	}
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
	return input
}

func readRateLaneLive(t *testing.T, js jetstream.JetStream) {
	t.Helper()
	if _, err := js.CreateConsumer(t.Context(), githubrateevents.Stream, jetstream.ConsumerConfig{
		Durable: githubrateevents.ClickHouseDurable, FilterSubjects: []string{rateLane}, AckPolicy: jetstream.AckExplicitPolicy,
	}); err != nil {
		t.Fatalf("declare ClickHouse's durable on %s: %v", githubrateevents.Stream, err)
	}
}

const coveredMigrationsDispatchEnv = "LEGION_E2E_COVERED_MIGRATIONS_DISPATCH"

// runCoveredRelease runs the last Dispatch release that holds the migrations the newest baseline covers on d's database,
// until that release has copied the delivery state of the older events and removed the older search upkeep. The
// candidate refuses a database that lacks any of these, and one where the release has begun a key fill and not ended it,
// so the fill is paused before the release's server starts. That server tries the removal as it starts and then once a
// minute, so it starts again once all that the removal waits for is there. It leaves d stopped, with its own executable.
func runCoveredRelease(t *testing.T, d *scratchDispatch) {
	t.Helper()
	candidate := d.binary
	d.binary = os.Getenv(coveredMigrationsDispatchEnv)
	if output, err := d.subcommand("migrate").CombinedOutput(); err != nil {
		t.Fatalf("migrate with the last release that holds the covered migrations: %v\n%s", err, output)
	}
	conn, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		t.Fatalf("connect to the database of the last release that holds the covered migrations: %v", err)
	}
	defer conn.Close(context.Background())
	if paused, err := conn.Exec(t.Context(), `update key_fill_control set paused = true`); err != nil || paused.RowsAffected() != 1 {
		t.Fatalf("pause the key fill of the last release that holds the covered migrations: %d rows, %v", paused.RowsAffected(), err)
	}
	runUntil := func(work, query string) {
		t.Helper()
		d.start()
		testwait.Until(t, "the last release that holds the covered migrations to "+work, func() (struct{}, bool) {
			var done bool
			if err := conn.QueryRow(t.Context(), query).Scan(&done); err != nil {
				t.Fatalf("read whether that release did %s: %v", work, err)
			}
			return struct{}{}, done
		})
		if !d.stop() {
			t.Fatal("the last release that holds the covered migrations did not stop")
		}
	}
	runUntil("copy the delivery state, activate search upkeep and build its indexes", `select r.seeded and u.activated_at is not null and not exists (
		select from index_build_declarations d where d.version > 0 and not exists (
			select from pg_index i join pg_class c on c.oid = i.indexrelid
			 where i.indrelid = to_regclass(format('%I.%I', d.schema, d.table_name)) and c.relname = d.index_name
			   and i.indisvalid and i.indisready and i.indislive))
		from event_delivery_rollout r, search_upkeep_state u`)
	runUntil("remove the older search upkeep", `select to_regclass('public.embedding_issue_sources') is null`)
	d.binary = candidate
}

func runTaskWorkflowImport(t *testing.T, input *twoTreeInputs, turn taskImportTurn) {
	t.Helper()
	writerInput := *input
	writerInput.Old = &writerInput.Server
	// This process starts one writer, so the writer boots on a database of its own: a template would boot it twice.
	t.Setenv(lateCompletionDispatchBinary, testbuild.EnvoyBinary(t, "./cmd/dispatch"))
	r := newLateCompletionLive(t, runtime.BackendOmp, &writerInput, "task-import", "")
	readRateLaneLive(t, r.js)
	worker := r.token(claim.RoleImplementer)
	tester := r.token(claim.RoleTester)
	keepTurnOpen, idleBetweenTurns := turn == taskImportOpenTurn, turn == taskImportIdleTurn
	const originalLaunch = 1
	assertUnchangedLaunch := func(at string, current api.OperatorClaim) {
		t.Helper()
		if current.Generation != originalLaunch {
			t.Fatalf("%s: original implementer relaunched at generation %d in state %s (in turn %t), want launch %d",
				at, current.Generation, current.State, current.InTurn, originalLaunch)
		}
	}
	var continuation *paneCall
	if keepTurnOpen {
		// Hold the model's next response so staging the report does not end the worker's turn.
		continuation = r.implementerCall.then(map[string]any{"op": "look"}, true)
	}
	r.heldTurn(claim.RoleImplementer, phase.Implementing, r.implementerCall)
	original := r.twoTree.pane(worker)
	if original.Claim.PluginContract != input.Server.Contract {
		t.Fatalf("the original implementer uses contract %d, want the released writer's %d", original.Claim.PluginContract, input.Server.Contract)
	}
	if original.Claim.Generation != 1 {
		t.Fatalf("the released writer started implementation at launch %d, want 1", original.Claim.Generation)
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
	if idleBetweenTurns {
		out = filepath.Join(out, "idle_between_turns")
		if err := os.MkdirAll(out, 0o700); err != nil {
			t.Fatal(err)
		}
	}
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
	hasPullHead := func(snapshot dispatch.WorkflowSnapshot, head string) bool {
		return slices.ContainsFunc(snapshot.PullRequests, func(pull dispatch.WorkflowPull) bool {
			return strings.EqualFold(pull.Repository, liveRepo) && pull.Number == r.number && pull.Head == head
		})
	}
	proxy := httputil.NewSingleHostReverseProxy(origin)
	workflowPath := "/api/v2/issues/" + r.key + "/workflow"
	reportPath := "/api/v2/issues/" + r.key + "/runs/" + run + "/reports"
	direct := proxy.Director
	proxy.Director = func(req *http.Request) {
		direct(req)
		// The relay inspects these replies before the daemon's HTTP client can decode them.
		if req.URL.Path == workflowPath || req.URL.Path == reportPath {
			req.Header.Set("Accept-Encoding", "identity")
		}
	}
	isImport := func(req *http.Request) bool {
		return req.Method == http.MethodPut && req.URL.Path == "/api/v2/issues/"+r.key+"/workflow/import"
	}
	proxy.ModifyResponse = func(reply *http.Response) error {
		if reply.Request.Method == http.MethodGet && reply.Request.URL.Path == workflowPath && reply.StatusCode == http.StatusOK {
			body, err := io.ReadAll(reply.Body)
			_ = reply.Body.Close()
			if err != nil {
				return err
			}
			reply.Body = io.NopCloser(bytes.NewReader(body))
			var snapshot dispatch.WorkflowSnapshot
			if err := json.Unmarshal(body, &snapshot); err != nil {
				return err
			}
			attempt, found := taskAttemptOf(snapshot, run)
			if found && attempt.Report != nil && attempt.Report.ForLaunch(r.key, run, original.Claim.Generation, original.Session) &&
				hasPullHead(snapshot, r.head) {
				readRetainedHead.Store(true)
			}
			return nil
		}
		if reply.Request.URL.Path == reportPath && reply.Request.Method == http.MethodPut && reply.StatusCode >= http.StatusBadRequest {
			body, err := io.ReadAll(reply.Body)
			_ = reply.Body.Close()
			if err != nil {
				return err
			}
			t.Logf("Dispatch refused the retained report with HTTP %d: %s", reply.StatusCode, body)
			reply.Body = io.NopCloser(bytes.NewReader(body))
		}
		if reply.Request.Method != http.MethodPut || reply.StatusCode != http.StatusOK {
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
	if oldDigest == newDigest {
		t.Fatal("the old and new Dispatch binaries are identical")
	}
	earlierHead := strings.Repeat("a", len(r.head))
	if earlierHead == r.head {
		t.Fatal("the recorded earlier head must differ from the synchronized head")
	}
	earlierAt := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	provider, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = provider.Close(testwait.Context(t)) })
	// Reproduce the release's fresh pull-head insert before the newer schema adds identity columns.
	if _, err := provider.Exec(t.Context(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at, head_before_sha,
			attribution_complete, read_via)
		values ($1, $2, $3, $4, 'main', 'open', $5, 'title_body', $6, $7, $8, $8, 18, '', null, null, true, null)`,
		liveRepo, r.number, earlierHead, claim.IssueBranch(r.key), r.key, r.key+" "+r.title,
		fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, r.number), earlierAt); err != nil {
		t.Fatal(err)
	}
	if input.Server.Ref == "legion-v35.2.2" {
		if _, err := provider.Exec(t.Context(), `
			update pull_request_heads set facts_at = checked_at where repo = $1 and number = $2`, liveRepo, r.number); err != nil {
			t.Fatal(err)
		}
	}
	readPull := make(chan struct{})
	const repositoryID = int64(81)
	pullID := int64(810000 + r.number)
	github := taskImportGitHub(t, r, checkoutHead, earlierAt, repositoryID, pullID, readPull)
	if !r.dispatch.stop() {
		t.Fatal("the earlier Dispatch writer did not stop before changing to the candidate binary")
	}
	runCoveredRelease(t, r.dispatch.scratchDispatch)
	r.dispatch.binary = candidateDispatch
	r.dispatch.env = append(r.dispatch.env,
		"DISPATCH_GITHUB_API_BASE="+github,
		"DISPATCH_APP_CLIENT_ID=Iv1.scratch",
		"DISPATCH_APP_PEM_B64="+scratchAppKey(t),
		"DISPATCH_TEST_HOOKS=1",
		"DISPATCH_TEST_RECONCILE_AT_START=1",
	)
	r.dispatch.acceptProofsAt(relay.URL)
	h.cfg.DispatchURL = relay.URL
	boot := func() { r.d = h.boot(input.Client, input.Client, nil) }
	read := func() dispatch.WorkflowSnapshot {
		var snapshot dispatch.WorkflowSnapshot
		r.dispatch.user(http.MethodGet, "/api/v2/issues/"+r.key+"/workflow", nil, http.StatusOK, &snapshot)
		return snapshot
	}
	hasNativeAttempts := func(snapshot dispatch.WorkflowSnapshot) bool {
		return slices.ContainsFunc(snapshot.Attempts, func(attempt dispatch.WorkflowAttempt) bool { return attempt.TaskKey != "" })
	}
	startedTester := func() bool {
		return slices.ContainsFunc(r.d.claims(), func(c api.OperatorClaim) bool { return c.Token == tester && c.Session != "" })
	}
	dispatchTxnBlocked, releaseDispatchTxn := holdTaskImportAtCommit(t, r.dispatch.database, r.key)
	boot()
	r.await("Dispatch to reach the import transaction's commit", time.Minute, func() bool { return dispatchTxnBlocked() })
	if got := read(); hasNativeAttempts(got) || startedTester() || !sameRollbackPane(original, h.pane(worker)) {
		t.Fatalf("candidate made native work or replaced the original process before import: %+v", got.Attempts)
	}
	if got := read(); !hasPullHead(got, earlierHead) {
		t.Fatalf("Dispatch did not read the earlier head %s before synchronization: %+v", earlierHead, got.PullRequests)
	}
	if got := taskImportWorkspace(t, h.pane(worker)); got != originalWorkspace {
		t.Fatalf("before Dispatch commit the original workspace was %q, now %q", originalWorkspace, got)
	}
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
	close(readPull)
	r.await("the delivery reconcile to store the current pull head and its GitHub IDs", time.Minute, func() bool {
		var observed bool
		if err := provider.QueryRow(t.Context(), `select exists (
			select from pull_request_heads where repo = $1 and number = $2 and head_sha = $3
				and pull_repository_id = $4 and pull_request_id = $5
		)`, liveRepo, r.number, r.head, repositoryID, pullID).Scan(&observed); err != nil {
			t.Fatal(err)
		}
		return observed
	})
	if got := read(); !hasPullHead(got, r.head) || hasNativeAttempts(got) {
		t.Fatalf("Dispatch did not read the synchronized head %s during the blocked import: pulls %+v, attempts %+v", r.head, got.PullRequests, got.Attempts)
	}
	assertLocalHeadStaysStale()
	var positionalStarts int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from step_starts
		where issue = $1 and kind = 'step' and role = 'tester'`, r.key).Scan(&positionalStarts); err != nil || positionalStarts != 0 {
		t.Fatalf("the changed Dispatch head caused %d positional tester starts during the blocked import: %v", positionalStarts, err)
	}
	turnEnds := func() int {
		count := 0
		for _, record := range daemonMessages(t, h.logs.String(), "supervise: a turn ended") {
			_, reported := record["sequence"]
			if record["claim"] == string(worker) && !reported && record["endRead"] != false {
				count++
			}
		}
		return count
	}
	var endedBeforeReport int
	if idleBetweenTurns {
		endedBeforeReport = turnEnds()
	}
	r.implementerCall.release()
	if result := r.implementerCall.awaitResult(t, time.Minute); result.isError {
		t.Fatalf("the original worker could not retain its report: %s", result.text)
	}
	if continuation != nil {
		continuation.awaitReached(t, time.Minute)
		r.await("the original implementer's turn to stay open after staging the report", time.Minute, func() bool {
			return r.claim(worker).InTurn
		})
	} else if idleBetweenTurns {
		r.await("the supervisor to observe the original implementer's turn end and retire its prompt", time.Minute, func() bool {
			current := r.claim(worker)
			assertUnchangedLaunch("while waiting for the turn to end", current)
			return turnEnds() > endedBeforeReport && current.Pending == nil && claimHeldIn(current, supervise.StateIdle, nil)
		})
		t.Log("the original implementer is idle before the daemon restarts")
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
	if got := read(); hasNativeAttempts(got) {
		t.Fatalf("the interrupted Dispatch transaction left native attempts: %+v", got.Attempts)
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
	current := r.claim(worker)
	assertUnchangedLaunch("after committing the import", current)
	if keepTurnOpen && !current.InTurn {
		t.Fatal("the original implementer's turn ended before import committed")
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
	r.await("the daemon to read the original attempt and the synchronized head from Dispatch", time.Minute, readRetainedHead.Load)
	assertLocalHeadStaysStale()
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
	for _, current := range r.d.claims() {
		if current.Token == worker {
			assertUnchangedLaunch("after recovering the report receipt", current)
		}
	}
	heldWorkspace, err := os.Stat(originalWorkspace)
	if err != nil || !os.SameFile(workspaceIdentity, heldWorkspace) {
		t.Fatalf("the recovered daemon replaced workspace %q: %v", originalWorkspace, err)
	}
	wantPlacement.RepositoryID, wantPlacement.PullID = repositoryID, pullID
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
	evidence["staleLocalHead"], evidence["synchronizeHead"] = earlierHead, r.head
	writeTaskImportEvidence(t, out, "task-import-retained.json", evidence)
	evidence["complete"] = true
	writeTaskImportEvidence(t, out, "task-import-complete.json", evidence)
}

func taskImportGitHub(t *testing.T, r *lateCompletionLive, base string, opened time.Time, repositoryID, pullID int64, readPull <-chan struct{}) string {
	t.Helper()
	repoPath := "/repos/" + liveRepo
	pullPath := fmt.Sprintf("%s/pulls/%d", repoPath, r.number)
	routes := http.NewServeMux()
	github := newRigGitHubCore(t, base)
	github.registerRoutes(routes, repoPath)
	repository := map[string]any{"id": repositoryID, "full_name": liveRepo, "default_branch": "main"}
	routes.HandleFunc("GET "+repoPath, func(w http.ResponseWriter, _ *http.Request) {
		github.write(w, http.StatusOK, repository)
	})
	routes.HandleFunc("GET "+pullPath, func(w http.ResponseWriter, req *http.Request) {
		select {
		case <-readPull:
		case <-req.Context().Done():
			return
		case <-t.Context().Done():
			return
		}
		pull := rigGitHubPull{number: r.number, branch: claim.IssueBranch(r.key), head: r.head, base: "main",
			openedAt: opened, updatedAt: time.Now().UTC(), repository: liveRepo}
		answer := pull.answer(r.key+" "+r.title, nil)
		answer["id"] = pullID
		answer["base"] = map[string]any{"ref": "main", "sha": base, "repo": repository}
		answer["head"].(map[string]any)["repo"] = repository
		github.write(w, http.StatusOK, answer)
	})
	routes.HandleFunc("GET "+pullPath+"/commits", func(w http.ResponseWriter, _ *http.Request) {
		github.write(w, http.StatusOK, []any{})
	})
	server := httptest.NewServer(routes)
	t.Cleanup(server.Close)
	return server.URL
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
	if len(attempt.Launches) != 1 {
		t.Fatalf("the original attempt %s has %d launches, want one: %+v", run, len(attempt.Launches), attempt.Launches)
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
