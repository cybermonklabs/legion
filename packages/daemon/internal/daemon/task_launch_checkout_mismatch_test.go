package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const checkoutMismatchHead = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"

func TestTaskLaunchReportsCheckoutMismatchWithoutStartingAProcess(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Specs = missingTaskCheckoutSpecs{}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "review", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	var mismatchEnds atomic.Int32
	var confirmedBinding atomic.Value
	const repo = "acme/widgets"
	const launchPath = "/api/v2/issues/" + custodyTestIssue + "/runs/" + custodyTestAttempt + "/launches/1"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == "/api/v2/openapi" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"paths":{"/api/v2/issues/{key}/runs/{run}/reports":{"put":{}}}}`))
			return
		}
		if req.URL.Path != launchPath {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case http.MethodPut:
			if req.URL.RawQuery != "report_write_route=reports" {
				http.Error(w, "confirmation lacked the durable report route", http.StatusBadRequest)
				return
			}
			var binding report.Binding
			if err := json.NewDecoder(req.Body).Decode(&binding); err != nil || binding.TeamRun != take.TeamRun ||
				binding.Repository != repo || binding.PullRequest != 41 || binding.Revision != checkoutMismatchHead {
				http.Error(w, "confirmation lacked the exact checkout", http.StatusConflict)
				return
			}
			confirmedBinding.Store(binding.BindingID)
			_ = json.NewEncoder(w).Encode(report.Confirmation{
				Placement: &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue,
					Repository: binding.Repository, Revision: binding.Revision, PullRequest: binding.PullRequest},
				ReportWriteRoute: "reports",
			})
		case http.MethodDelete:
			binding, _ := confirmedBinding.Load().(string)
			if req.URL.Query().Get("result") != "checkout_mismatch" || binding == "" || req.Header.Get("X-Dispatch-Task-Binding") != binding {
				http.Error(w, "launch end lacked the checkout mismatch result", http.StatusConflict)
				return
			}
			mismatchEnds.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]string{"result": "checkout_mismatch"})
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}, log: quietLogger()}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		PullRequests: []dispatch.WorkflowPull{{Repository: repo, Number: 41, Head: checkoutMismatchHead}},
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "review", TeamRun: take.TeamRun,
			Definition: dispatch.WorkflowTask{ID: "review", Role: "reviewer", Repository: repo, PullRequest: 41}, Current: true}},
	}
	slot := dispatch.WorkflowTaskSlot{Key: "review", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	startErr := w.launchSelectedTask(ctx, snapshot, slot)
	if reported := mismatchEnds.Load(); reported != 1 || startErr != nil {
		t.Fatalf("missing exact checkout reported %d launch ends, launch returned %v", reported, startErr)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 0 {
		t.Fatalf("the missing checkout started %d processes", len(calls))
	}
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "review", custodyTestAttempt)
	if err != nil || !found || launch.EndedAt == nil || launch.ProcessGeneration != 0 || launch.ProcessLocator != nil {
		t.Fatalf("local custody has no durable no-process end: %+v, %t, %v", launch, found, err)
	}
}

type missingTaskCheckoutSpecs struct{}

func (missingTaskCheckoutSpecs) SpawnSpec(ctx context.Context, _ supervise.Claim) (runtime.SpawnSpec, error) {
	launch, found := taskLaunchFrom(ctx)
	if !found || launch.Placement.Revision != checkoutMismatchHead {
		return runtime.SpawnSpec{}, errors.New("preparation did not receive the confirmed checkout")
	}
	return runtime.SpawnSpec{}, missingCheckoutRevision(checkoutMismatchHead)
}

type missingCheckoutRevision string

func (e missingCheckoutRevision) Error() string {
	return "requested revision is unavailable: " + string(e)
}
func (e missingCheckoutRevision) CheckoutMismatchRevision() string { return string(e) }

// TestAStartOnAReportedCommitThatOriginLacksTellsTheArchitectOnceAndStartsOnceOriginHasIt starts a
// task that needs one input on the commit that the input reported. While origin lacks that commit,
// each try ends as a checkout mismatch, and the architect hears of it once: which task waits, on which
// commit, which task reported it, and what to do. Once origin has the commit, the next try starts on it.
func TestAStartOnAReportedCommitThatOriginLacksTellsTheArchitectOnceAndStartsOnceOriginHasIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	specs := &unpushedCommitSpecs{}
	r.sup.deps.Specs, r.sup.deps.Limits.LaunchFailures = specs, 5
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "follow", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	const repo = "acme/widgets"
	const needed = "5a0d6c1e-3f3b-4c61-9a4e-0c2f9b1d7e21"
	client := &unpushedCommitClient{}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client, dispatchProject: "LEGION",
		projectID: "legion", outbox: &outbox{supervisor: r.sup}, log: quietLogger()}
	repository := repo
	work := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: "follow", TeamRun: take.TeamRun, Current: true,
		Definition: dispatch.WorkflowTask{ID: "follow", Role: "implementer"}, Inputs: []dispatch.WorkflowInput{{Attempt: needed}}}
	snapshot := func() dispatch.WorkflowSnapshot {
		work := work
		for _, number := range client.endedLaunches() {
			work.Launches = append(work.Launches, dispatch.WorkflowLaunch{Number: number, Retired: true, EndResult: report.CheckoutMismatch,
				Placement: &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repo, Revision: checkoutMismatchHead}})
		}
		return dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Repository: &repository,
			Attempts: []dispatch.WorkflowAttempt{{ID: needed, TaskKey: "prepare", TeamRun: take.TeamRun,
				Definition: dispatch.WorkflowTask{ID: "prepare", Role: "implementer"}, Launches: []dispatch.WorkflowLaunch{{Number: 1}},
				Report: &report.Receipt{Launch: 1, Facts: report.Facts{Commit: checkoutMismatchHead}}}, work}}
	}
	slot := dispatch.WorkflowTaskSlot{Key: "follow", Role: "implementer", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	for try := 1; try <= 2; try++ {
		if err := w.launchSelectedTask(ctx, snapshot(), slot); err != nil {
			t.Fatalf("try %d while origin lacks the commit: %v", try, err)
		}
		if ended, spawns := client.endedLaunches(), len(r.rt.CallsOf("Spawn")); len(ended) < try || spawns != 0 {
			t.Fatalf("after try %d, the launches %v ended as a checkout mismatch and %d processes started, want at least %d and none", try, ended, spawns, try)
		}
	}
	notices := noticesOfKind(t, st.Pool(), custodyTestIssue, "")
	if len(notices) != 1 || notices[0].Role != claim.RoleImplementer || !strings.Contains(notices[0].Reason, "follow") ||
		!strings.Contains(notices[0].Reason, checkoutMismatchHead) || !strings.Contains(notices[0].Reason, "prepare") {
		t.Fatalf("two tries on commit %s, which origin lacks, gave the notices %+v, want one that names follow, the commit and prepare",
			checkoutMismatchHead, notices)
	}

	specs.pushed.Store(true)
	if err := w.launchSelectedTask(ctx, snapshot(), slot); err != nil {
		t.Fatalf("the try after origin has the commit: %v", err)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 1 || calls[0].Spec.ReviewHead != checkoutMismatchHead {
		t.Fatalf("once origin has commit %s, the try after the ended launches %v started %+v, want one process on that commit",
			checkoutMismatchHead, client.endedLaunches(), calls)
	}
	if got := noticesOfKind(t, st.Pool(), custodyTestIssue, ""); len(got) != 1 {
		t.Fatalf("the start on the pushed commit left the notices %+v, want the one notice", got)
	}
	if revisions := client.confirmed(); len(revisions) < 3 || slices.ContainsFunc(revisions, func(revision string) bool { return revision != checkoutMismatchHead }) {
		t.Fatalf("the launches were confirmed at %v, want three or more, each at %s", revisions, checkoutMismatchHead)
	}
}

type unpushedCommitSpecs struct{ pushed atomic.Bool }

func (s *unpushedCommitSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	launch, found := taskLaunchFrom(ctx)
	if !found || launch.Placement.Revision != checkoutMismatchHead {
		return runtime.SpawnSpec{}, errors.New("preparation did not receive the reported commit")
	}
	if !s.pushed.Load() {
		return runtime.SpawnSpec{}, missingCheckoutRevision(checkoutMismatchHead)
	}
	return custodyPlacementSpecs{}.SpawnSpec(ctx, c)
}

type unpushedCommitClient struct {
	taskConfirmationTestClient
	dispatch.RunReports
	mu        sync.Mutex
	revisions []string
	ended     []uint64
}

func (c *unpushedCommitClient) ConfirmTaskLaunch(_ context.Context, _, _ string, _ uint64, binding report.Binding) (report.Confirmation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.revisions = append(c.revisions, binding.Revision)
	return report.Confirmation{ReportWriteRoute: "reports", Placement: &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue,
		Repository: binding.Repository, Revision: binding.Revision}}, nil
}

func (c *unpushedCommitClient) EndTaskCheckoutMismatch(_ context.Context, launch claim.TaskLaunch, _ claim.TaskLaunchProof) (report.Retirement, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.Contains(c.ended, launch.Launch) {
		c.ended = append(c.ended, launch.Launch)
	}
	return report.Retirement{}, nil
}

func (c *unpushedCommitClient) confirmed() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.revisions)
}

func (c *unpushedCommitClient) endedLaunches() []uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Sorted(slices.Values(c.ended))
}
