//go:build e2e

package daemon

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // The composed driver owns the scratch services and evidence directory.
func TestR72ChildReplacements(t *testing.T) {
	mode := os.Getenv(r72SuppressEnv)
	switch mode {
	case "", "child-start", "child-close", "child-close-reconcile", "protected-delivery", "controller-copy":
	default:
		t.Fatalf("unknown %s value %q", r72SuppressEnv, mode)
	}
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	t.Run("child-start", func(t *testing.T) { r72Child(t, "child-start", mode) })
	t.Run("child-close", func(t *testing.T) { r72Child(t, "child-close", mode) })
	t.Run("child-close-recovery", func(t *testing.T) { r72Child(t, "child-close-recovery", mode) })
	t.Run("protected-delivery-with-open-producer", func(t *testing.T) { r72OpenProducer(t, mode) })
}

func r72ChildStartGitHub(t *testing.T, w http.ResponseWriter, req *http.Request) bool {
	if req.Method != http.MethodGet {
		return false
	}
	switch req.URL.Path {
	case "/installation/repositories":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"total_count":2,"repositories":[{"id":81,"full_name":"example-org/source","default_branch":"main"},{"id":82,"full_name":"example-org/contributor","default_branch":"main"}]}`)
	case "/repos/example-org/source/actions/workflows/.github/workflows/ci-results.yaml",
		"/repos/example-org/source/actions/workflows/.github/workflows/ci-results-push.yaml",
		"/repos/example-org/contributor/actions/workflows/.github/workflows/ci-results.yaml",
		"/repos/example-org/contributor/actions/workflows/.github/workflows/ci-results-push.yaml":
		http.NotFound(w, req)
	default:
		return false
	}
	t.Logf("child-start GitHub stand-in served %s %s", req.Method, req.URL.Path)
	return true
}

func r72Child(t *testing.T, name, mode string) {
	var github func(http.ResponseWriter, *http.Request) bool
	if name == "child-start" {
		github = func(w http.ResponseWriter, req *http.Request) bool { return r72ChildStartGitHub(t, w, req) }
	}
	f := newComposedOutsideWithGitHub(t, name, github)
	silence := r72Controller(t, f.home)
	parent := f.issue(f.home, "Parent waiting on the original child", "backlog", "")
	child := f.issue(f.home, "Original child with selected work", "triage", parent.Key)
	delegated := map[string]any{"id": "delegated", "role": "implementer", "child_issue": child.Key, "merges": false}
	waiting := composedTaskAs("waiting", "tester", "delegated")
	f.selectAs("default-with-child", composedTeam{rig: f.home}, parent.Key, uuid.NewString(),
		composedPlanBody("default", "", 0, delegated, waiting), http.StatusOK)
	const work, check = "original", "child-check"
	var listener *statesListener
	var pull composedPull
	if name == "child-start" {
		f.ownerPlan("original-child-plan", child.Key, f.document(child.Key, work), 1, composedOutsideTask(work))
	} else {
		listener = f.deliveryListener()
		pull = f.openDeliveryPull(listener, child.Key, "original-child", "main")
		f.ownerPlan("original-child-plan", child.Key, f.document(child.Key, work, check), 1, composedDeliveryTasks(pull, work, check)...)
	}
	var cut atomic.Int64
	if mode == "child-start" || mode == "child-close" || mode == "child-close-reconcile" {
		var method, path, suffix string
		switch mode {
		case "child-start":
			method, path, suffix = http.MethodPost, "/api/v2/issues/"+child.Key+"/tasks/", "/take"
		case "child-close":
			method, path, suffix = http.MethodPost, "/api/v2/issues/"+child.Key+"/close", "/close"
		case "child-close-reconcile":
			method, path = http.MethodGet, "/api/v2/issues/"+child.Key+"/workflow"
		}
		var armed atomic.Bool
		if mode != "child-close-reconcile" {
			armed.Store(true)
		}
		forward := f.proxy.at("r72-" + mode)
		front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if armed.Load() && req.Method == method && strings.HasPrefix(req.URL.Path, path) && strings.HasSuffix(req.URL.Path, suffix) {
				cut.Add(1)
				http.Error(w, "R72 suppressed "+mode, http.StatusServiceUnavailable)
				return
			}
			forward.ServeHTTP(w, req)
		}))
		t.Cleanup(front.Close)
		f.board.proofOrigins = append(f.board.proofOrigins, f.origin)
		f.board.acceptProofsAt(front.URL)
		f.home.cfg.DispatchURL = front.URL
		if mode == "child-close-reconcile" {
			defer armed.Store(false)
			f.home.tune = r72ArmOnSecondBoot(f.home.tune, &armed)
		}
	}
	f.home.boot()
	f.admitWithApprovedSpec(f.home, parent)
	f.home.approve(child.PrimaryArtifactID)
	f.home.addLabel(child.Key, asPerson, "legion")
	client, actor := f.architectClient(composedTeam{rig: f.home, issue: parent.Key})
	f.callWith(client, "architect-starts-child", http.MethodPatch, "/api/v2/issues/"+child.Key,
		map[string]any{"status": "todo", "actor": map[string]string{"kind": "session", "id": actor}}, http.StatusOK)
	r72StartedBy(t, f, child.Key, actor)
	if !testwait.Holds(r72Wait, testwait.Poll, func() bool {
		return slices.ContainsFunc(f.workerRuntimes[f.home].launchesFor(child.Key), func(launch composedLaunch) bool {
			return launch.spec.Role == claim.RoleImplementer && launch.locator.Incarnation != ""
		})
	}) {
		if mode == "child-start" && cut.Load() == 0 {
			t.Fatal("UNKNOWN: the child-start control intercepted no take")
		}
		t.Fatalf("R72 child-start: %s did not launch original work (takes cut: %d)", child.Key, cut.Load())
	}
	original := f.worker(f.home, child.Key, claim.RoleImplementer)
	f.assertStart(original, child.Key, f.workflow("original-child-start", child.Key).slot(t, work))
	if name == "child-start" {
		composedCapture(t, name+"-worker.json", original.start)
		silence()
		return
	}
	receipt := f.report(original, report.Facts{Summary: "Original child delivery", Commit: pull.head, Body: `{}`, PullRequest: pull.result()})
	f.completed("original-child-report", child.Key, original, receipt)
	checker, checkReceipt := f.passDeliveryCheck(pull, check)
	if current := f.workflow("before-child-close", parent.Key).slot(t, "waiting"); current.Ready || current.Attempt != "" {
		t.Fatalf("the parent released its consumer before verified child close: %+v", current)
	}
	var omitted func() []int64
	if name == "child-close-recovery" {
		omitted = r72WithholdPublication(t, f.board, child.Key, "issue.closed")
	}
	f.landDeliveryPull(listener, "original-child-protected", pull, true)
	var closed composedCloseState
	if !testwait.Holds(r72Wait, testwait.Poll, func() bool {
		closed = f.readClose("child-close-state", child.Key)
		return closed.State == "closed"
	}) {
		if mode == "child-close" && cut.Load() == 0 {
			t.Fatal("UNKNOWN: the child-close control intercepted no verified close request")
		}
		t.Fatalf("R72 child-close: %s did not reach its verified close (requests cut: %d): %+v", child.Key, cut.Load(), closed)
	}
	writer := scratchActor{Kind: "session", ID: dispatch.DaemonSession(f.home.cfg.Project)}
	if closed.Disposition == nil || *closed.Disposition != "verified" || closed.Request == nil ||
		closed.Request.RequestID == "" || closed.Request.Outcome != "closed" || closed.Request.Actor != writer {
		t.Fatalf("the running daemon did not verify the original child %s: %+v", child.Key, closed)
	}
	evidence := f.verifiedCloseEvent(child.Key, closed.Request.RequestID, writer)
	eventID, err := strconv.ParseInt(evidence, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	appliedClose := func() bool {
		var applied bool
		if err := f.home.pool.QueryRow(t.Context(), `select exists(select 1 from processed_events where source='dispatch' and event_id=$1)`,
			intake.DispatchEventID(eventID)).Scan(&applied); err != nil {
			t.Fatal(err)
		}
		return applied
	}
	if omitted != nil {
		omitted()
		f.home.d.stop()
		if appliedClose() {
			t.Fatalf("UNKNOWN: the first boot observed %s's withheld close event %s", child.Key, evidence)
		}
		rebindHeldPorts(t, &f.home.cfg)
		f.home.boot()
	}
	if !testwait.Holds(r72Wait, testwait.Poll, appliedClose) {
		if mode == "child-close-reconcile" && cut.Load() == 0 {
			t.Fatal("UNKNOWN: the child-close reconciliation control intercepted no current workflow read")
		}
		t.Fatalf("R72 child-close-reconcile: the daemon did not apply %s's verified event %s (reads cut: %d)", child.Key, evidence, cut.Load())
	}
	consumer := f.worker(f.home, parent.Key, claim.RoleTester)
	view := f.workflow("parent-consumer-after-child-close", parent.Key)
	f.assertStart(consumer, parent.Key, view.slot(t, "waiting"))
	assertComposedChildInput(t, view, consumer, child.Key, evidence)
	f.finish([]composedWorkerStart{original.start, checker, consumer.start}, []report.Receipt{receipt, checkReceipt})
	silence()
}

func r72ArmOnSecondBoot(tune func(*overrides), armed *atomic.Bool) func(*overrides) {
	boots := 0
	return func(o *overrides) {
		tune(o)
		boots++
		armed.Store(boots > 1)
	}
}

func r72StartedBy(t *testing.T, f *composedOutside, child, session string) {
	t.Helper()
	for _, event := range scratchEventsOf(t, f.board.base, child) {
		if event.Type == "issue.updated" && event.status() == "todo" && event.Actor == (scratchActor{Kind: "session", ID: session}) {
			composedCapture(t, f.name+"-architect-start-event.json", event)
			return
		}
	}
	t.Fatalf("%s has no status event from the parent architect %s", child, session)
}

func r72OpenProducer(t *testing.T, mode string) {
	f := newComposedOutside(t, "open-producer")
	homeSilence := r72Controller(t, f.home)
	otherSilence := r72Controller(t, f.other)
	enableComposedPlannedBlockerDelivery(t, f.board)
	listener := f.deliveryListener()
	producer := f.issue(f.home, "Producer that stays open after delivery", "backlog", "")
	dependent := f.issue(f.other, "Dependent held only by the open producer", "backlog", "")
	guard := f.issue(f.home, "Separate issue holding the producer open", "backlog", "")
	base := "main"
	if mode == "protected-delivery" {
		base = "integration"
		f.gitHome.Commit(t, base, map[string]string{"integration.txt": "intermediate branch\n"}, "Create integration branch")
	}
	pull := f.openDeliveryPull(listener, producer.Key, "work-of-open-producer", base)
	work := composedOutsideTask("work")
	work["merges"], work["repository"], work["pull_request"] = true, composedSourceRepo, pull.number
	check := composedTaskAs("verification", "reviewer", "dispatch://"+guard.Key)
	f.ownerPlan("producer-plan", producer.Key, f.document(producer.Key, "work", "verification"), 1, work, check)
	f.selectAs("dependent-plan", composedTeam{rig: f.other}, dependent.Key, uuid.NewString(),
		composedPlanBody("default", "", 0, composedOutsideTask("dependent")), http.StatusOK)
	f.other.patch(dependent.Key, asPerson, map[string]any{"blocked_by": []string{producer.Key}})
	f.home.boot()
	f.other.boot()
	f.other.approve(dependent.PrimaryArtifactID)
	f.other.addLabel(dependent.Key, asPerson, "legion")
	f.other.setStatus(dependent.Key, "todo")
	f.admitWithApprovedSpec(f.home, producer)
	original := f.worker(f.home, producer.Key, claim.RoleImplementer)
	f.assertStart(original, producer.Key, f.workflow("producer-start", producer.Key).slot(t, "work"))
	receipt := f.report(original, report.Facts{Summary: "Work delivered by the open producer", Commit: pull.head, Body: `{}`, PullRequest: pull.result()})
	if slot := f.workflow("dependent-before-protected-delivery", dependent.Key).slot(t, "dependent"); slot.Attempt != "" {
		t.Fatalf("dependent %s already had an attempt before protected delivery: %+v", dependent.Key, slot)
	}
	landed := f.landDeliveryPull(listener, "producer-delivery", pull, base == "main")
	if status := f.home.issue(producer.Key).Status; status != "in_progress" {
		t.Fatalf("producer %s was %s at finalization %s, want in_progress", producer.Key, status, landed.Evidence)
	}
	if !testwait.Holds(r72Wait, testwait.Poll, func() bool {
		return slices.ContainsFunc(f.workerRuntimes[f.other].launchesFor(dependent.Key), func(launch composedLaunch) bool {
			return launch.spec.Role == claim.RoleImplementer && launch.locator.Incarnation != ""
		})
	}) {
		if slot := f.workflow("dependent-after-delivery-without-start", dependent.Key).slot(t, "dependent"); slot.Attempt != "" {
			t.Fatalf("dependent %s had an attempt without a recorded launch: %+v", dependent.Key, slot)
		}
		t.Fatalf("R72 protected-delivery: dependent %s did not start after %s's %s merge %s (protected=%t)",
			dependent.Key, producer.Key, base, landed.Merge, landed.Protected)
	}
	consumer := f.worker(f.other, dependent.Key, claim.RoleImplementer)
	view := f.workflow("dependent-after-protected-delivery", dependent.Key)
	f.assertStart(consumer, dependent.Key, view.slot(t, "dependent"))
	assertWholeIssueFinalizations(t, view, consumer.start.Attempt, producer.Key, landed)
	if status := f.home.issue(producer.Key).Status; status != "in_progress" {
		t.Fatalf("producer %s was %s when %s started, want in_progress", producer.Key, status, dependent.Key)
	}
	t.Logf("%s started from protected finalization %s while %s was still open", dependent.Key, landed.Evidence, producer.Key)
	f.finish([]composedWorkerStart{original.start, consumer.start}, []report.Receipt{receipt})
	homeSilence()
	otherSilence()
}
