//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	standaloneOriginalRepoID    int64 = 81
	standaloneReplacementRepoID int64 = 82
)

func (p composedPull) withProviderIdentity(repositoryID int64) composedPull {
	if repositoryID == 0 && p.repositoryID == 0 {
		return p
	}
	p.repositoryID = repositoryID
	p.object = maps.Clone(p.object)
	delete(p.object, "id")
	p.pullID = 0
	if repositoryID > 0 {
		p.pullID = repositoryID*10000 + int64(p.number)
		p.object["id"] = p.pullID
	}
	for _, side := range []string{"head", "base"} {
		ref := maps.Clone(p.object[side].(map[string]any))
		repo := maps.Clone(ref["repo"].(map[string]any))
		delete(repo, "id")
		if repositoryID > 0 {
			repo["id"] = repositoryID
		}
		ref["repo"] = repo
		p.object[side] = ref
	}
	return p
}

func (f *composedOutside) serveDeliveryRepository(repositoryID int64) {
	f.pullObservations.Store("/repos/"+composedSourceRepo, map[string]any{
		"id": repositoryID, "full_name": composedSourceRepo, "default_branch": "main",
	})
}

func (f *composedOutside) deliveryBoard() *pgx.Conn {
	f.t.Helper()
	if f.deliveryConn != nil {
		return f.deliveryConn
	}
	conn, err := pgx.Connect(f.t.Context(), f.board.database)
	if err != nil {
		f.t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	f.deliveryConn = conn
	f.t.Cleanup(func() { _ = conn.Close(context.WithoutCancel(f.t.Context())) })
	return conn
}

func (f *composedOutside) deliveryReportRequest(label string, w composedWorker, facts report.Facts, status int) []byte {
	t := f.t
	t.Helper()
	if w.role == nil || w.role.session != w.start.Session {
		t.Fatal("the receipt check needs the original authenticated worker")
	}
	conn := f.deliveryBoard()
	var binding string
	if err := conn.QueryRow(t.Context(), `select binding_id::text from workflow_run_launches
		where issue_key = $1 and run_id = $2 and launch = $3 and session = $4`,
		w.start.Issue, w.start.Attempt, int64(w.start.Launch), w.start.Session).Scan(&binding); err != nil || uuid.Validate(binding) != nil {
		t.Fatalf("read the original bound launch for %s: %q (%v)", w.start.Attempt, binding, err)
	}
	transport, err := composedRoleTransport(f.broker.URL, w.role.session, getenvOf(map[string]string{
		cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: w.role.subject,
		cipherclient.KeyDirVar:           w.role.keyDir,
	}))
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v2/issues/" + w.start.Issue + "/runs/" + w.start.Attempt + "/report"
	return f.callWith(&http.Client{Transport: transport, Timeout: 30 * time.Second}, label, http.MethodPut, path,
		report.Submission{Launch: w.start.Launch, BindingID: binding, Facts: facts}, status)
}

func (f *composedOutside) requireIdentityReportPending(label string, w composedWorker, facts report.Facts) {
	t := f.t
	t.Helper()
	t.Log("CAPACITY_NOTICE_ASSERT requireIdentityReportPending")
	body := f.deliveryReportRequest(label, w, facts, http.StatusServiceUnavailable)
	var failure struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(body, &failure); err != nil || failure.Code != "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE" {
		t.Fatalf("%s returned %s (%v), want a retryable identity response", label, body, err)
	}
	count := 0
	if err := f.deliveryBoard().QueryRow(t.Context(), `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2`,
		w.start.Issue, w.start.Attempt).Scan(&count); err != nil || count != 0 {
		t.Fatalf("%s left %d receipts for %s (%v)", label, count, w.start.Attempt, err)
	}
	t.Logf("STANDALONE_DELIVERY_PENDING case=%s issue=%s attempt=%s status=503 receipts=%d", label, w.start.Issue, w.start.Attempt, count)
}

func (f *composedOutside) proveDeliveryReportPending(pull composedPull, w composedWorker, facts report.Facts) {
	t := f.t
	t.Helper()
	var observed bool
	if err := f.deliveryBoard().QueryRow(t.Context(), `select exists(select 1 from pull_request_heads
		where lower(repo) = $1 and number = $2)`, composedSourceRepo, pull.number).Scan(&observed); err != nil || observed {
		t.Fatalf("the missing-identity control requires an unobserved pull, got observed=%t (%v)", observed, err)
	}
	f.pullObservations.Store(pull.path(), pull.withProviderIdentity(0).object)
	f.requireIdentityReportPending("provider-omits-identity", w, facts)
}

func (f *composedOutside) ensureDeliveryUnattributed(pull composedPull) {
	t := f.t
	t.Helper()
	count := 0
	if err := f.deliveryBoard().QueryRow(t.Context(), `select count(*) from pull_request_heads
		where lower(repo) = $1 and number = $2 and attribution_complete and issue_key is not null`,
		composedSourceRepo, pull.number).Scan(&count); err != nil || count != 0 {
		t.Fatalf("found %d attributed observations for %s#%d before the receipt (%v)", count, composedSourceRepo, pull.number, err)
	}
}

func (f *composedOutside) requirePendingDeliveryReceipt(label string, receipt report.Receipt, pull composedPull) {
	t := f.t
	t.Helper()
	t.Log("CAPACITY_NOTICE_ASSERT requirePendingDeliveryReceipt")
	if label == "before-finalization" {
		f.ensureDeliveryUnattributed(pull)
		if receipt.Status != report.Accepted {
			t.Fatalf("the worker returned a %s receipt before attribution, want accepted", receipt.Status)
		}
	}
	var repositoryID, pullID int64
	var attributed bool
	err := f.deliveryBoard().QueryRow(t.Context(), `select pull_repository_id, pull_request_id, pull_identity_checked
		from workflow_run_reports where issue_key = $1 and run_id = $2 and id = $3`, receipt.Issue, receipt.Run, receipt.ID).
		Scan(&repositoryID, &pullID, &attributed)
	if err != nil || repositoryID != pull.repositoryID || pullID != pull.pullID || attributed {
		t.Fatalf("%s receipt %s stored the pair (%d, %d) and checked=%t, want (%d, %d) pending attribution (%v)",
			label, receipt.ID, repositoryID, pullID, attributed, pull.repositoryID, pull.pullID, err)
	}
	composedCapture(t, f.name+"-"+label+"-bound-receipt.json", map[string]any{
		"issue": receipt.Issue, "attempt": receipt.Run, "receipt": receipt.ID,
		"repository_id": repositoryID, "pull_id": pullID, "identity_checked": attributed,
	})
}

func (f *composedOutside) requireAttributedDeliveryPull(pull composedPull) {
	t := f.t
	t.Helper()
	conn := f.deliveryBoard()
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "Dispatch to store the exact attributed pull identity and head proof", func() bool {
		var found bool
		err := conn.QueryRow(t.Context(), `select exists(select 1 from pull_request_heads where lower(repo) = $1
			and number = $2 and issue_key = $3 and attribution_complete and pull_repository_id = $4 and pull_request_id = $5
			and head_sha = $6 and lower(verified_head_repository) = $1
			and verified_repository_head_sha = head_sha and verified_repository_event_at = event_at)`,
			pull.repository, pull.number, pull.issue, pull.repositoryID, pull.pullID, pull.head).Scan(&found)
		if err != nil {
			t.Fatal(err)
		}
		return found
	})
}

func (f *composedOutside) requireOriginalDeliveryTake(label string, dependent composedWorker) {
	t := f.t
	t.Helper()
	t.Log("CAPACITY_NOTICE_ASSERT requireOriginalDeliveryTake")
	var count, matching int
	err := f.deliveryBoard().QueryRow(t.Context(), `select count(*), count(*) filter (where attempt = $2)
			from workflow_task_take_requests where issue_key = $1 and task_key = (select task_key
			from workflow_task_attempts where issue_key = $1 and id = $2)`, dependent.start.Issue, dependent.start.Attempt).
		Scan(&count, &matching)
	if err != nil || count != 1 || matching != 1 {
		t.Fatalf("%s: %s recorded %d takes, %d for the original attempt %s (%v)",
			label, dependent.start.Issue, count, matching, dependent.start.Attempt, err)
	}
	starts := 0
	for _, launch := range f.workerRuntimes[f.other].launchesFor(dependent.start.Issue) {
		if launch.spec.Role == claim.RoleImplementer {
			starts++
		}
	}
	if starts != 1 {
		t.Fatalf("%s: %s recorded %d implementer starts, want the original one", label, dependent.start.Issue, starts)
	}
	if !r36FoldWorkerAlive(t, dependent) {
		t.Fatalf("%s: the original implementer for %s is no longer running", label, dependent.start.Issue)
	}
}

func (f *composedOutside) requireDeliverySurvivesReplay(source string, pull composedPull, receipt report.Receipt,
	facts report.Facts, producer composedWorker, dependents ...composedWorker,
) {
	t := f.t
	t.Helper()
	t.Log("CAPACITY_NOTICE_ASSERT requireDeliverySurvivesReplay")
	t.Logf("CAPACITY_NOTICE_SUBJECT claim=replay-dependent-takes size=%d source=%s", len(dependents), source)
	if len(dependents) == 0 {
		t.Fatalf("CAPACITY_NOTICE_INCOMPLETE empty-subject claim=replay-dependent-takes source=%s", source)
	}
	f.requireAttributedDeliveryPull(pull)
	f.completed("delivered-before-restart", source, producer, receipt)
	for _, dependent := range dependents {
		f.requireOriginalDeliveryTake("before-restart", dependent)
	}
	old := f.other.d
	old.stop()
	logMark := len(f.other.logs.String())
	rebindHeldPorts(t, &f.other.cfg)
	f.other.boot()
	if old == f.other.d {
		t.Fatal("the dependent daemon did not restart")
	}
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the replacement consumer's startup reads to catch up", func() bool {
		log := f.other.logs.String()
		return slices.ContainsFunc(loggedMessages(t, log[logMark:], "boot_read_summary"), func(line map[string]any) bool {
			return line["msg"] == "boot_read_summary" && line["backlog_caught_up"] == true && line["failed"] == float64(0)
		})
	})
	for _, dependent := range dependents {
		f.requireOriginalDeliveryTake("after-restart-before-report-replay", dependent)
	}
	status, _ := dispatchAnswerWith(t, f.home.github, http.MethodGet, pull.path(), nil, func(*http.Request) {})
	if status != http.StatusOK {
		t.Fatalf("the restart/count fixture needs an available provider, got HTTP %d", status)
	}
	replay := f.replayDeliveryReport("report-replay-after-restart", producer, facts, receipt)
	f.requirePendingDeliveryReceipt("after-restart-and-report-replay", replay, pull)
	for _, dependent := range dependents {
		f.requireOriginalDeliveryTake("after-restart-and-report-replay", dependent)
	}
	f.completed("delivered-after-restart-and-replay", source, producer, receipt)
	t.Logf("STANDALONE_DELIVERY_REPLAY receipt=%s dependents=%d takes_per_dependent=1 starts_per_dependent=1", receipt.ID, len(dependents))
}

func (f *composedOutside) replayDeliveryReport(label string, worker composedWorker, facts report.Facts, receipt report.Receipt) report.Receipt {
	t := f.t
	t.Helper()
	t.Log("CAPACITY_NOTICE_ASSERT replayDeliveryReport")
	body := f.deliveryReportRequest(label, worker, facts, http.StatusOK)
	var replay report.Receipt
	if err := json.Unmarshal(body, &replay); err != nil || replay.ID != receipt.ID ||
		!replay.ForLaunch(receipt.Issue, receipt.Run, receipt.Launch, receipt.Session) || !replay.Facts.SameAs(receipt.Facts) {
		t.Fatalf("%s returned %s (%v), want stored receipt %s", label, body, err, receipt.ID)
	}
	return replay
}

//nolint:paralleltest // Each invocation owns a live daemon fixture.
func TestComposedStandaloneContradictoryPullIdentityLeavesLaunchUnanchored(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	proveStandaloneIdentityFence(t, true)
}

//nolint:paralleltest // Each invocation owns a live daemon fixture.
func TestComposedStandaloneSameNameReplacementDoesNotDeliver(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	proveStandaloneIdentityFence(t, false)
}

func proveStandaloneIdentityFence(t *testing.T, contradictory bool) {
	t.Helper()
	name := "standalone-same-name-replacement"
	if contradictory {
		name = "standalone-contradictory-launch"
	}
	f := newComposedOutside(t, name)
	f.serveDeliveryRepository(standaloneOriginalRepoID)
	producer := f.issue(f.home, "Original result in the protected repository", "backlog", "")
	dependent := f.issue(f.other, "A task awaiting the original protected delivery", "backlog", "")
	listener := f.deliveryListener()
	original := f.prepareDeliveryPull(producer.Key, "original-delivery", "main").withProviderIdentity(standaloneOriginalRepoID)
	replacement := original.withProviderIdentity(standaloneReplacementRepoID)
	f.deliveryObservation(listener, "opened", original, original.object)
	f.requireAttributedDeliveryPull(original)

	produce := composedOutsideTask("produce")
	produce["merges"], produce["repository"], produce["pull_request"] = true, composedSourceRepo, original.number
	f.selectAs("original-producer-plan", composedTeam{rig: f.home}, producer.Key, uuid.NewString(),
		composedPlanBody("owner", f.document(producer.Key, "produce"), 1, produce), http.StatusOK)
	f.selectAs("replacement-dependent-plan", composedTeam{rig: f.other}, dependent.Key, uuid.NewString(),
		composedPlanBody("owner", f.document(dependent.Key, "dependent", "independent"), 1,
			composedOutsideTask("dependent", "dispatch://"+producer.Key), composedTaskAs("independent", "tester")), http.StatusOK)
	if contradictory {
		// The metadata endpoint still identifies the original repository. Pull GET identifies the replacement.
		f.pullObservations.Store(original.path(), replacement.object)
	}
	f.home.boot()
	f.other.boot()
	f.admitWithApprovedSpec(f.home, producer)
	f.admitWithApprovedSpec(f.other, dependent)
	worker := f.worker(f.home, producer.Key, claim.RoleImplementer)
	independent := f.worker(f.other, dependent.Key, claim.RoleTester)
	f.assertStart(independent, dependent.Key, f.workflow("identity-independent-task-started", dependent.Key).slot(t, "independent"))
	requireStandaloneDependentHeld(f, dependent.Key, producer.Key, "before-identity-fence")

	var placement report.Placement
	err := f.deliveryBoard().QueryRow(t.Context(), `select placement from workflow_run_launches
		where issue_key = $1 and run_id = $2 and launch = $3`, producer.Key, worker.start.Attempt, int64(worker.start.Launch)).Scan(&placement)
	if err != nil || placement.Repository != composedSourceRepo || placement.PullRequest != original.number {
		t.Fatalf("read the original launch placement: %+v (%v)", placement, err)
	}
	facts := report.Facts{Summary: "Report the original pull and commit", Commit: original.head, Body: `{}`, PullRequest: original.result()}
	if contradictory {
		if placement.RepositoryID != 0 || placement.PullID != 0 {
			t.Fatalf("contradictory provider responses anchored launch %+v", placement)
		}
		facts.PullRequest.RepositoryID, facts.PullRequest.PullID = 0, 0
	} else {
		if placement.RepositoryID != original.repositoryID || placement.PullID != original.pullID {
			t.Fatalf("the launch did not bind the original pull identity: %+v", placement)
		}
		f.serveDeliveryRepository(replacement.repositoryID)
		if replacement.repositoryID == original.repositoryID || replacement.pullID == original.pullID ||
			replacement.number != original.number || replacement.head != original.head {
			t.Fatal("the replacement control requires identical names, numbers and commits with different provider IDs")
		}
		f.landDeliveryPull(listener, "same-name-replacement-protected", replacement, true)
		f.requireAttributedDeliveryPull(replacement)
	}
	f.requireIdentityReportPending(name, worker, facts)
	requireStandaloneDependentHeld(f, dependent.Key, producer.Key, "after-identity-fence")
	f.requireNoDeliveryTake(dependent.Key)
	view := r36FoldSnapshot(f, "identity-fence-source", producer.Key)
	fenced := slices.IndexFunc(view.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == worker.start.Attempt })
	size := 0
	if fenced >= 0 {
		size = 1
	}
	t.Logf("CAPACITY_NOTICE_SUBJECT claim=identity-fence-attempt case=%s size=%d attempts=%d attempt=%s", name, size, len(view.Attempts), worker.start.Attempt)
	if fenced < 0 {
		t.Fatalf("CAPACITY_NOTICE_INCOMPLETE empty-subject claim=identity-fence-attempt case=%s: %s lost attempt %s", name, producer.Key, worker.start.Attempt)
	}
	if a := view.Attempts[fenced]; a.Delivered || a.Report != nil {
		t.Fatalf("%s earned receipt or delivery for %s", name, worker.start.Attempt)
	}
	t.Logf("STANDALONE_DELIVERY_IDENTITY_FENCE case=%s source=%s dependent=%s placed_repository=%d placed_pull=%d replacement_repository=%d",
		name, producer.Key, dependent.Key, placement.RepositoryID, placement.PullID, replacement.repositoryID)
}
