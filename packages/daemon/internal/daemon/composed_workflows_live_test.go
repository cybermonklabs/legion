//go:build e2e

package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const composedPreviousReaderOverlay = "packages/daemon/internal/dispatch/composed_previous_reader_test.go"

//nolint:paralleltest // a live proof on the one NATS server LEGION_E2E_NATS_URL names: it writes Dispatch's and the daemon's logs and its captures into the one directory LEGION_E2E_COMPOSED_EVIDENCE names, which a proof beside it would share.
func TestComposedWorkflowsLive(t *testing.T) {
	cases := os.Getenv("LEGION_E2E_COMPOSED_CASES")
	if cases == "" {
		if os.Getenv(liveNATSURLEnv) == "" {
			t.Skip("select the composed workflow cases or run scripts/e2e/composed-workflows.sh")
		}
		cases = "readers"
	}
	if os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE") == "" {
		t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"))
	}
	available := map[string]func(*testing.T){
		"readers":                       composedReaders,
		"child-wait-defaults":           func(t *testing.T) { composedChildWaitDefaults(t, true) },
		"needs":                         composedNeeds,
		"unplanned-takeover":            composedUnplannedTakeover,
		"handover":                      composedHandover,
		"subset":                        composedSubset,
		"outside-verified-close":        composedOutsideGrantDeliversVerifiedClose,
		"outside-backlog":               composedOutsideBacklog,
		"launch-identity":               composedLaunchIdentity,
		"review-pass-first":             composedReviewPassFirst,
		"review-pass-merge-only":        composedReviewPassMergeOnly,
		"review-pass-ci-ok":             composedReviewPassCIOK,
		"review-pass-ci-ok-after-merge": composedReviewPassCIOKAfterMerge,
		"cancel-last-task":              TestComposedCancelLastTaskLive,
		"nested-join":                   composedNestedJoin,
		"pod-plan-to-close":             composedPodPlanToClose,
		"views":                         composedViews,
	}
	seen := map[string]bool{}
	for _, name := range strings.Split(cases, ",") {
		if available[name] == nil || seen[name] {
			t.Fatalf("unknown, unavailable or duplicate composed-workflows case %q", name)
		}
		seen[name] = true
	}
	for _, name := range strings.Split(cases, ",") {
		t.Run(name, func(t *testing.T) {
			available[name](t)
			if _, err := os.Stat(filepath.Join(composedEvidence(t), name+"-complete.json")); err != nil {
				t.Fatalf("the composed workflow case did not write its completion record: %v", err)
			}
		})
	}
}

func composedViews(t *testing.T) {
	t.Log("workflow views: fixture entered")
	const work, review, delegated = "parser", "inspect-parser", "parser-workflow"
	const check = "parser-production"
	github := new(swapPullGitHub)
	f := newComposedOutsideWithGitHub(t, "views", github.serve)
	parent := f.issue(f.home, "Parser release", "backlog", "")
	child := f.issue(f.home, "Original parser work", "backlog", parent.Key)
	r := &returnLifecycle{composedOutside: f, issue: child.Key, main: f.gitHome.Head(t, "main"), listener: f.deliveryListener()}
	r.snapshots = observeSwapPullSnapshot(t, f, child.Key)
	pull := r.openPull()
	f.home.approve(f.home.uploadDocument(child.Key, "verification.md", `:::check{#parser-production when="after_merge" subject="production" program="parser" surface="browser" run="Read the deployed parser output." negative_control="The incorrect parser output fails this check."}
The deployed parser returns the corrected output.
:::
`))
	parentPlan := f.home.uploadDocument(parent.Key, "plan.md", fmt.Sprintf(`:::plan_task{#parser-workflow issue="dispatch://%s"}
Build the parser in its existing issue.
:::
`, child.Key))
	f.ownerPlan("parent-plan", parent.Key, parentPlan, 1,
		map[string]any{"id": delegated, "role": "implementer", "child_issue": child.Key, "merges": false})
	childPlan := f.home.uploadDocument(child.Key, "plan.md", `:::plan_task{#parser}
Implement the parser.
:::

:::plan_task{#inspect-parser}
Check the actual parser output.
:::
`)
	implementation := composedOutsideTask(work)
	implementation["merges"], implementation["repository"], implementation["pull_request"] = true, composedSourceRepo, pull.number
	f.ownerPlan("child-plan", child.Key, childPlan, 1, implementation, returnLifecycleAttester(review, "reviewer", work))
	f.home.boot()
	r.prompts = tapReturnLifecyclePrompts(t, f.streams[f.home])
	f.admitWithApprovedSpec(f.home, parent)
	f.admitPlannedChild(f.home, child)
	first := r.startSelected(work, claim.RoleImplementer, false)
	t.Log("workflow views: original child worker started")

	type browserRequest struct {
		phase  string
		answer chan map[string][]time.Time
	}
	requests := make(chan browserRequest)
	serve := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		request := browserRequest{phase: req.URL.Path, answer: make(chan map[string][]time.Time, 1)}
		select {
		case requests <- request:
		case <-req.Context().Done():
			return
		}
		select {
		case times := <-request.answer:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(times)
		case <-req.Context().Done():
		}
	}))
	defer serve.Close()
	launch, err := json.Marshal(map[string]string{
		"parent": parent.Key, "child": child.Key, "parentTask": delegated,
		"work": work, "review": review, "check": check, "advance": serve.URL + "/",
	})
	if err != nil {
		t.Fatal(err)
	}
	browserCtx, cancelBrowser := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancelBrowser()
	evidence := filepath.Join(composedEvidence(t), "chromium")
	cmd := exec.CommandContext(browserCtx, "bunx", "playwright", "test", "--config=e2e/playwright.config.ts",
		"--project=chromium", "--workers=1", "--retries=0", "--reporter=list", "--output="+evidence,
		"--grep", "^.*parent and child show the same live attempt and pending verification$", "e2e/steps.e2e.ts")
	cmd.Dir = filepath.Join(liveCLICheckout(t), "packages", "dispatch")
	cmd.Env = append(os.Environ(), "DISPATCH_E2E_REUSE_SERVERS=1", "PLAYWRIGHT_BASE_URL="+f.board.base,
		"LEGION_E2E_WORKFLOW_VIEWS="+string(launch))
	output := &syncBuffer{}
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start Chromium through Dispatch's Playwright suite: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	stage := func(want string) chan map[string][]time.Time {
		select {
		case request := <-requests:
			if request.phase != "/"+want {
				t.Fatalf("Chromium requested %s; want phase %s", request.phase, want)
			}
			return request.answer
		case err := <-done:
			t.Fatalf("Chromium exited before observing %s: %v\n%s", want, err, output.String())
		case <-browserCtx.Done():
			t.Fatalf("Chromium did not reach %s: %v\n%s", want, browserCtx.Err(), output.String())
		}
		return nil
	}
	stage("initial") <- composedViewStarts(t, r, parent.Key, "initial", first.start)
	failedStage := stage("failed")
	firstReport := r.workReport(first, pull, "First parser revision", true)
	reviewer := r.startSelected(review, claim.RoleReviewer, false)
	r.requireChecker(reviewer, firstReport, pull)
	failure := r.submit(reviewer, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "Parser produced incorrect output", Verdict: "fail", Commit: pull.head, Body: `{"file":"parse.txt","expected":"correct"}`}})
	r.requireDecision(failure, "fail", 0)
	failedStage <- composedViewStarts(t, r, parent.Key, "failed", first.start, reviewer.start)
	retryStage := stage("retry")
	retry := r.firstReturn(work, first, failure, 1)
	retryStage <- composedViewStarts(t, r, parent.Key, "retry", first.start, reviewer.start, retry.start)
	completeStage := stage("complete")
	pull = r.correctPull(pull, 1)
	corrected := r.workReport(retry, pull, "Corrected parser output", false)
	secondReview := f.nextWorkerDelivery(reviewer)
	r.observeStart(review, secondReview.start)
	r.requireChecker(secondReview, corrected, pull)
	checks := testwait.Until(t, "the pre-merge check set at "+pull.head, func() (dispatch.WorkflowCheckSet, bool) {
		for _, set := range r.snapshot("views-pre-merge-checks").Checks {
			if set.Repository == composedSourceRepo && set.Head == pull.head {
				return set, set.Current && set.Serial > 0
			}
		}
		return dispatch.WorkflowCheckSet{}, false
	}, testwait.Span(30*time.Second))
	if len(checks.Checks) != 0 {
		t.Fatalf("the corrected head %s has unexpected pre-merge checks: %+v", pull.head, checks.Checks)
	}
	pass := r.submit(secondReview, composedWorkerReportInput{
		Facts: report.Facts{Summary: "Parser replacement passes review", Verdict: "pass", Commit: pull.head, Body: `{}`}})
	view := r.requireDecision(pass, "pass", checks.Serial)
	r.requireReturnCount(view, work, 1)
	landed := f.landDeliveryPull(r.listener, "protected-containing-merge", pull, true)
	composedHTTP(t, f.home, "views-parser-deployment.json", http.MethodPost, "/api/v2/deploys",
		map[string]string{"repo": landed.Repository, "program": "parser", "commit": landed.Merge}, http.StatusCreated)
	close := f.readClose("pending-parser-production", child.Key)
	if close.State != "open" || !slices.ContainsFunc(close.Blockers, func(blocker composedCloseBlocker) bool {
		return blocker.Rule == "CLOSE_CHECK_PENDING" && slices.Contains(blocker.Keys, check)
	}) {
		t.Fatalf("verified close does not name the pending production check: %+v", close)
	}
	if slot := f.workflow("parent-after-child-work", parent.Key).slot(t, delegated); slot.Attempt != "" {
		t.Fatalf("the parent executed a second copy of the child's work: %+v", slot)
	}
	t.Log("workflow views: pending production check observed")
	completeStage <- composedViewStarts(t, r, parent.Key, "complete", first.start, reviewer.start, retry.start, secondReview.start)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Chromium workflow views: %v\n%s", err, output.String())
		}
	case <-browserCtx.Done():
		t.Fatalf("Chromium did not finish: %v\n%s", browserCtx.Err(), output.String())
	}
	r.finish(r.starts, r.reports)
}

func composedViewStarts(t *testing.T, r *returnLifecycle, parent, phase string, starts ...composedWorkerStart) map[string][]time.Time {
	t.Helper()
	view := r.snapshot("views-" + phase)
	times := make(map[string][]time.Time)
	for _, start := range starts {
		a := attestationAttempt(t, view, start.Attempt)
		if view.Issue != start.Issue || a.TaskKey != start.Task || a.StartedAt == nil ||
			!slices.ContainsFunc(a.Launches, func(launch dispatch.WorkflowLaunch) bool {
				return launch.Number == start.Launch && launch.Session == start.Session
			}) {
			t.Fatalf("%s: canonical attempt %+v does not identify the actual launch %+v", phase, a, start)
		}
		times[a.Task] = append(times[a.Task], *a.StartedAt)
	}
	composedHTTP(t, r.home, "views-parent-steps-"+phase+".json", http.MethodGet, "/api/v1/issues/"+parent+"/steps", nil, http.StatusOK)
	composedHTTP(t, r.home, "views-steps-"+phase+".json", http.MethodGet, "/api/v1/issues/"+r.issue+"/steps", nil, http.StatusOK)
	return times
}

func composedReaders(t *testing.T) {
	previous := os.Getenv("LEGION_E2E_COMPOSED_PREVIOUS_DISPATCH")
	previousRoot := os.Getenv("LEGION_E2E_COMPOSED_PREVIOUS_ROOT")
	if previous == "" || previousRoot == "" {
		t.Fatal("reader proof requires a real previous Dispatch build and CLI")
	}
	previousReader := os.Getenv("LEGION_E2E_COMPOSED_PREVIOUS_PLAN_READER")
	if previousReader == "" {
		t.Fatal("reader proof requires the previous daemon client's reader, built from the previous archive")
	}
	if os.Getenv(coveredMigrationsDispatchEnv) == "" {
		t.Fatal("reader proof requires the last Dispatch release that holds the covered migrations")
	}
	root := liveCLICheckout(t)
	previousCLI := filepath.Join(previousRoot, "packages", "envoy-client", "bin", "dispatch.ts")
	board := startScratchDispatchOn(t, scratchDispatchOptions{
		root: previousRoot, binary: previous, natsURL: os.Getenv(liveNATSURLEnv),
		log: evidenceFile(t, filepath.Join(composedEvidence(t), "dispatch.log")),
	})
	previousServer := composedReaderProcessDigest(t, board.command)
	previousDatabase := composedReaderDatabase(t, board.database)
	if !board.stop() {
		t.Fatal("previous Dispatch did not stop before starting current Dispatch")
	}
	runCoveredRelease(t, board)
	board.binary = testbuild.EnvoyBinary(t, "./cmd/dispatch")
	board.dir = filepath.Join(root, "packages", "envoy")
	board.webDist = filepath.Join(root, "packages", "dispatch", "web", "dist")
	board.start()
	currentServer := composedReaderProcessDigest(t, board.command)
	currentDatabase := composedReaderDatabase(t, board.database)
	if previousServer == currentServer || previousDatabase != currentDatabase {
		t.Fatalf("Dispatch switch did not change executable on the same database: %s %s, %s %s",
			previousServer, currentServer, previousDatabase, currentDatabase)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	currentCLIDigest, previousCLIDigest := composedReaderDigest(t, dispatchCLI(root)), composedReaderDigest(t, previousCLI)
	if dispatchCLI(root) == previousCLI {
		t.Fatal("current and previous reads chose the same CLI file")
	}
	composedCapture(t, "readers-identities.json", map[string]any{
		"previous_server": previousServer, "current_server": currentServer,
		"database_before": previousDatabase, "database_after": currentDatabase,
		"current_cli": currentCLIDigest, "previous_cli": previousCLIDigest,
		"previous_daemon_reader": composedReaderDigest(t, previousReader), "current_daemon_reader_driver": composedReaderDigest(t, executable),
	})
	r := composedRig(t, board)
	parent := r.create(asPerson, "Service boundary", nil)
	child := r.create(asPerson, "Parser implementation", nil)
	if parent.Key != "ACME-1" || child.Key != "ACME-2" {
		t.Fatal("the neutral fixture's issue keys changed")
	}
	documentRef := dispatch.DocumentRef(parent.Key, false, "binding-md")
	reference := "dispatch://" + child.Key
	markdown := ":::plan_task{#child steps=\"implementer\" issue=\"" + reference + "\"}\nBuild the parser.\n:::\n"
	schemaBody := composedHTTP(t, r, "readers-schema.json", http.MethodGet, "/api/v2/schema", nil, http.StatusOK)
	var schema struct {
		Version int `json:"version"`
		Types   []struct {
			Name       string `json:"name"`
			Attributes map[string]struct {
				Kind           string `json:"kind"`
				Since          int    `json:"since"`
				CreatableSince int    `json:"creatable_since"`
			} `json:"attributes"`
		} `json:"types"`
	}
	if err := json.Unmarshal(schemaBody, &schema); err != nil {
		t.Fatal(err)
	}
	found := false
	issueCreatableSince := 0
	for _, typ := range schema.Types {
		if typ.Name == "plan_task" {
			issue, ok := typ.Attributes["issue"]
			issueCreatableSince = issue.CreatableSince
			found = ok && issue.Kind == "issue" && issue.Since == 17 && schema.Version >= issue.Since && issueCreatableSince <= schema.Version
		}
	}
	if !found {
		t.Fatalf("installed reader schema lost the issue kind or its writer: want since 17 and creatable_since at most the served %d: %s", schema.Version, schemaBody)
	}
	token := r.mintPersonalToken("composed-reader", "person")
	shell := cliShell{t: t, dir: t.TempDir(), session: "composed-reader", base: r.baseURL, token: token}
	out, code := shell.bun(nil, dispatchCLI(root), "artifact", "--issue", parent.Key, "--name", "binding.md", "--content", markdown)
	if code != 0 {
		t.Fatalf("actual writer CLI exited %d: %s %s", code, out.stdout, out.stderr)
	}
	composedCapture(t, "readers-writer-cli.json", map[string]any{"exit": code, "stdout": string(out.stdout), "stderr": string(out.stderr)})
	var listed struct {
		Documents []struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"documents"`
	}
	dispatchCallAs(t, r.baseURL, http.MethodGet, "/api/v1/issues/"+parent.Key+"/summary", nil, &listed, asPerson)
	artifact := ""
	for _, document := range listed.Documents {
		if document.Slug == "binding-md" {
			artifact = document.ID
		}
	}
	if artifact == "" {
		t.Fatal("writer created no binding document")
	}

	versionPath := "/api/v1/artifacts/" + artifact + "/versions/1?blocks=true"
	body := composedHTTP(t, r, "readers-version-blocks.json", http.MethodGet, versionPath, nil, http.StatusOK)
	var version struct {
		Markdown string `json:"markdown"`
		Blocks   []struct {
			ID         string                               `json:"id"`
			From       int                                  `json:"from"`
			To         int                                  `json:"to"`
			Attributes []struct{ Name, Kind, Value string } `json:"attributes"`
		} `json:"blocks"`
	}
	if err := json.Unmarshal(body, &version); err != nil {
		t.Fatal(err)
	}
	issueFound, stepsFound := false, false
	for _, block := range version.Blocks {
		for _, attribute := range block.Attributes {
			issueFound = issueFound || block.ID == "child" && attribute.Name == "issue" && attribute.Kind == "issue" && attribute.Value == reference
			stepsFound = stepsFound || block.ID == "child" && attribute.Name == "steps" && attribute.Kind == "string" && attribute.Value == "implementer"
		}
	}
	if !issueFound || !stepsFound {
		t.Fatalf("actual version lost issue or older attributes: %s", body)
	}
	read, err := dispatch.New(r.baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(r.scratch.token, nil)).PlanDocument(context.Background(), artifact, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := composedReaderBinding(read, documentRef, reference); err != nil {
		t.Fatal(err)
	}
	lost := read
	lost.Blocks = slices.Clone(read.Blocks)
	for i := range lost.Blocks {
		lost.Blocks[i].Attributes = maps.Clone(lost.Blocks[i].Attributes)
		delete(lost.Blocks[i].Attributes, "issue")
	}
	if err := composedReaderBinding(lost, documentRef, reference); err == nil || !strings.Contains(err.Error(), "client dropped qualified workflow binding") {
		t.Fatalf("lost-reference control: %v", err)
	}
	t.Log("control lost-client-reference: detected the removed issue in the daemon client's actual read")
	composedCapture(t, "readers-current-daemon-client.json", read, r.baseURL, "http://dispatch.example")
	out, code = shell.bun(nil, dispatchCLI(root), "doc-read", "--ref", documentRef, "--blocks")
	if code != 0 || !strings.Contains(string(out.stdout), "  issue: "+reference) {
		t.Fatalf("reader CLI lost issue: exit %d %s %s", code, out.stdout, out.stderr)
	}
	composedCapture(t, "readers-cli.json", map[string]any{"exit": code, "stdout": string(out.stdout), "stderr": string(out.stderr)})
	before := r.d.state()
	if _, exists := before.Issues[child.Key]; exists {
		t.Fatal("writing a document assigned child execution")
	}

	r.addLabel(parent.Key, asSession, "legion")
	grant := r.admit(parent.Key)
	r.ready(parent.Key)
	settled(t, r.d, "the default native planner to acquire its process before the refusal", func(s api.State) bool {
		return s.Issues[parent.Key].Workers[claim.RolePlanner].Claim.Locator != nil
	})
	positive := composedReadRefusalObservation(t, r, "default-planner", parent.Key, child.Key)
	if positive.ParentState.Phase != phase.Admitted || positive.ChildState != nil ||
		positive.Parent.Plan == nil || positive.Parent.Plan.Source != "default" || positive.Parent.Plan.ArtifactID != nil ||
		!slices.ContainsFunc(positive.Parent.Attempts, func(attempt dispatch.WorkflowAttempt) bool {
			return attempt.TaskKey == "default/planner" && len(attempt.Launches) == 1 && !attempt.Launches[0].Retired
		}) {
		t.Fatal("the positive control has no current launch of the selected default planner in Dispatch")
	}
	grantID := grant()
	beforeRefusal := composedReadRefusalObservation(t, r, "before", parent.Key, child.Key)
	status, answer := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: grantID, Issue: parent.Key, ArtifactID: artifact, Version: 1,
	}, false)
	composedCapture(t, "readers-registration-refused.json", map[string]any{
		"status": status, "body": json.RawMessage(answer), "issue": parent.Key, "artifact": artifact, "version": 1,
	})
	var refused composedReaderRefusal
	if err := json.Unmarshal(answer, &refused); err != nil {
		t.Fatalf("decode refusal: %v: %s", err, answer)
	}
	if err := refused.check(status, reference); err != nil {
		t.Fatalf("unsupported declaration executed or disappeared: %v: %s", err, answer)
	}
	afterRefusal := composedReadRefusalObservation(t, r, "after", parent.Key, child.Key)
	if !beforeRefusal.sameState(afterRefusal) {
		t.Fatal("refusal changed the parent workflow, child bindings, daemon state or journal; see readers-observation-{before,after}.json")
	}

	if err := checkComposedReaderLaunches(beforeRefusal.Launches, afterRefusal.Launches, positive.Launches, parent.Key, child.Key); err != nil {
		t.Fatal(err)
	}
	composedReaderControls(t, status, refused, reference, beforeRefusal.Launches, afterRefusal.Launches, positive.Launches, parent.Key, child.Key)

	served, rendering := map[string]string{}, ""
	for _, block := range version.Blocks {
		if block.ID != "child" {
			continue
		}
		if block.From < 0 || block.To < block.From || block.To > len(version.Markdown) {
			t.Fatalf("actual version answered a block range outside its markdown: %s", body)
		}
		rendering = version.Markdown[block.From:block.To]
		for _, attribute := range block.Attributes {
			served[attribute.Name] = attribute.Value
		}
	}
	if !strings.HasPrefix(rendering, ":::plan_task{#child ") || !strings.Contains(rendering, ` steps="implementer"`) ||
		!strings.Contains(rendering, ` issue="`+reference+`"`) || !strings.HasSuffix(rendering, "\nBuild the parser.\n:::") {
		t.Fatalf("actual version rendered the task block without its id, text or attributes: %q", rendering)
	}
	previousShell := shell
	previousShell.dir = t.TempDir()
	out, code = previousShell.bun(nil, previousCLI, "doc-read", "--ref", documentRef)
	if code != 0 || !strings.Contains(string(out.stdout), rendering) {
		t.Fatalf("previous CLI did not read the current server's task block %q: exit %d %s %s", rendering, code, out.stdout, out.stderr)
	}
	composedCapture(t, "readers-previous-cli-current-server.json", map[string]any{"exit": code, "stdout": string(out.stdout), "stderr": string(out.stderr)})
	out, code = previousShell.bun(nil, previousCLI, "doc-read", "--ref", documentRef, "--blocks")
	if code != 0 || !strings.Contains(string(out.stdout), "\nchild plan_task (") || !strings.Contains(string(out.stdout), "\nDocument version: 1") {
		t.Fatalf("previous CLI did not list the current server's typed blocks: exit %d %s %s", code, out.stdout, out.stderr)
	}
	composedCapture(t, "readers-previous-cli-blocks-current-server.json", map[string]any{"exit": code, "stdout": string(out.stdout), "stderr": string(out.stderr)})

	decoded := filepath.Join(t.TempDir(), "previous-plan-document.json")
	reader := exec.CommandContext(testwait.Context(t), previousReader, "-test.run", "^TestComposedWorkflowsPreviousPlanDocument$", "-test.count", "1", "-test.v")
	reader.Dir = filepath.Join(previousRoot, "packages", "daemon", "internal", "dispatch")
	reader.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(),
		"LEGION_E2E_COMPOSED_READ_URL=" + r.baseURL, "LEGION_E2E_COMPOSED_READ_TOKEN=" + r.scratch.token,
		"LEGION_E2E_COMPOSED_READ_ARTIFACT=" + artifact, "LEGION_E2E_COMPOSED_READ_VERSION=1",
		"LEGION_E2E_COMPOSED_READ_OUT=" + decoded,
	}
	readerLog, err := reader.CombinedOutput()
	if err != nil || !strings.Contains(string(readerLog), "--- PASS: TestComposedWorkflowsPreviousPlanDocument") {
		t.Fatalf("previous daemon client did not read the current version: %v\n%s", err, readerLog)
	}
	written, err := os.ReadFile(decoded)
	if err != nil {
		t.Fatal(err)
	}
	var previousRead dispatch.DocumentVersion
	if err := json.Unmarshal(written, &previousRead); err != nil {
		t.Fatal(err)
	}
	var previousTask dispatch.DocumentBlock
	for _, block := range previousRead.Blocks {
		if block.ID == "child" {
			previousTask = block
		}
	}
	for i := range read.Blocks {
		block := &read.Blocks[i]
		if want := parent.Key + "/binding-md#" + block.ID + "@1"; block.BlockID != want {
			t.Fatalf("current client read block ID %q, want %q", block.BlockID, want)
		}
		block.BlockID = ""
	}
	if previousRead.ArtifactID != artifact || previousRead.IssueKey != parent.Key || previousRead.Version != 1 ||
		previousTask.Type != "plan_task" || previousTask.Text != "Build the parser." ||
		previousTask.Attributes["issue"] != reference || previousTask.Attributes["steps"] != "implementer" ||
		!maps.Equal(previousTask.Attributes, served) || !reflect.DeepEqual(previousRead, read) {
		t.Fatalf("previous daemon client changed the current version's data: read %s, served %v, current client %+v", written, served, read)
	}
	composedCapture(t, "readers-previous-daemon-client-current-server.json", map[string]any{
		"producer": composedPinnedWriter, "overlay": composedPreviousReaderOverlay,
		"read": json.RawMessage(written), "log": string(readerLog),
	}, r.baseURL, "http://dispatch.example")

	composedPreviousDispatchRefusesNewerContent(t, board, artifact, previousRoot, previous, previousCLI)
	settledRefusal := composedReadRefusalObservation(t, r, "settled", parent.Key, child.Key)
	if !beforeRefusal.sameState(settledRefusal) {
		t.Fatal("refused work changed while the readers settled; see readers-observation-{before,settled}.json")
	}

	composedCapture(t, "readers-complete.json", map[string]any{
		"case": "readers", "complete": true, "reader_schema": schema.Version, "creatable_since": issueCreatableSince,
		"writer":            "the testhooks server binary, which creates the issue scalar without a test hook",
		"previous_producer": composedPinnedWriter, "execution_writers": false,
		"database_created_by":                composedPinnedWriter,
		"previous_readers_on_current_server": []string{"dispatch doc-read", "dispatch doc-read --blocks", "daemon dispatch.PlanDocument"},
		"previous_reader_overlay":            composedPreviousReaderOverlay,
	})
}

func composedPreviousDispatchRefusesNewerContent(t *testing.T, current *scratchDispatch, artifact, previousRoot, previous, previousCLI string) {
	t.Helper()
	ctx := t.Context()
	currentDB, err := pgx.Connect(ctx, current.database)
	if err != nil {
		t.Fatalf("open the current Dispatch fixture database: %v", err)
	}
	defer currentDB.Close(context.Background())
	var markdown string
	var update []byte
	if err := currentDB.QueryRow(ctx, `
		select v.markdown, u.update
		from artifact_versions v join doc_updates u on u.artifact_id = v.artifact_id and u.version = v.doc_update_version
		where v.artifact_id = $1 and v.number = 1 and u.version = 1 and u.content_changed
		  and not exists (select 1 from doc_checkpoints where artifact_id = $1)
		  and (select count(*) from doc_updates where artifact_id = $1) = 1`, artifact).Scan(&markdown, &update); err != nil {
		t.Fatalf("read the current document's written version and single initial live update: %v", err)
	}
	compatible := strings.Replace(markdown, ` issue="dispatch://ACME-2"`, "", 1)
	if compatible == markdown || len(update) == 0 {
		t.Fatal("the current fixture did not store the newer issue attribute and its live update")
	}

	old := startScratchDispatchOn(t, scratchDispatchOptions{
		root: previousRoot, binary: previous,
		log: evidenceFile(t, filepath.Join(composedEvidence(t), "dispatch-previous-refusal.log")),
	})
	scratchProject(t, old.base, "ACME", "acme/widgets")
	for _, title := range []string{"Service boundary", "Parser implementation"} {
		dispatchCallAs(t, old.base, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": "ACME", "title": title, "spec": "The reader fixture.\n",
		}, nil, asPerson)
	}
	var uploaded struct {
		Artifact struct{ ID string }
		Version  struct{ Number int }
	}
	dispatchCallAs(t, old.base, http.MethodPost, "/api/v1/issues/ACME-1/artifacts", map[string]string{
		"name": "binding.md", "content": compatible,
	}, &uploaded, asPerson)
	if uploaded.Artifact.ID == "" || uploaded.Version.Number != 1 {
		t.Fatalf("the previous Dispatch did not create version 1 of the compatible document: %+v", uploaded)
	}
	ref := dispatch.DocumentRef("ACME-1", false, "binding-md")
	path := "/api/v1/artifacts/" + uploaded.Artifact.ID + "/versions/1?blocks=true"
	reader := &personHandoverRig{t: t, baseURL: old.base}
	shell := cliShell{t: t, dir: t.TempDir(), session: "composed-previous-refusal", base: old.base,
		token: reader.mintPersonalToken("composed-previous-refusal", "person")}
	status, answer := dispatchAnswerAs(t, old.base, http.MethodGet, path, nil, asPerson)
	if status != http.StatusOK || !strings.Contains(string(answer), "Build the parser.") {
		t.Fatalf("previous Dispatch could not read the compatible fixture: HTTP %d %s", status, answer)
	}
	compatibleDatabase := composedReaderDatabase(t, old.database)
	compatibleExecutable := composedReaderProcessDigest(t, old.command)
	composedCapture(t, "readers-previous-compatible.json", map[string]any{
		"path": path, "status": status, "body": json.RawMessage(answer), "database": compatibleDatabase,
		"executable": compatibleExecutable, "artifact": uploaded.Artifact.ID, "version": uploaded.Version.Number,
	})
	out, code := shell.bun(nil, previousCLI, "doc-read", "--ref", ref)
	if code != 0 || !strings.Contains(string(out.stdout), "Build the parser.") {
		t.Fatalf("previous CLI could not read the compatible fixture: %d %s %s", code, out.stdout, out.stderr)
	}
	if !old.stop() {
		t.Fatal("previous Dispatch did not stop before replacing its fixture's stored content")
	}

	oldDB, err := pgx.Connect(ctx, old.database)
	if err != nil {
		t.Fatalf("open the previous Dispatch fixture database: %v", err)
	}
	defer oldDB.Close(context.Background())
	var copied int
	if err := oldDB.QueryRow(ctx, `
		with stored as (
			update artifact_versions set markdown = $2
			where artifact_id = $1 and number = 1 returning doc_update_version
		), live as (
			update doc_updates u set update = $3 from stored
			where u.artifact_id = $1 and u.version = stored.doc_update_version and u.content_changed
			returning 1
		)
		select count(*)::int from live`, uploaded.Artifact.ID, markdown, update).Scan(&copied); err != nil || copied != 1 {
		t.Fatalf("copy the newer document into the previous schema: %d live rows, error %v", copied, err)
	}
	old.start()
	refusedDatabase := composedReaderDatabase(t, old.database)
	refusedExecutable := composedReaderProcessDigest(t, old.command)
	if refusedDatabase != compatibleDatabase || refusedExecutable != compatibleExecutable {
		t.Fatal("the earlier Dispatch changed database or executable between its two reads")
	}

	status, answer = dispatchAnswerAs(t, old.base, http.MethodGet, path, nil, asPerson)
	var refusal struct{ Code string }
	if err := json.Unmarshal(answer, &refusal); err != nil || status != http.StatusConflict || refusal.Code != "DOC_NEWER_CONTENT" {
		t.Fatalf("previous Dispatch version read returned HTTP %d %s (%v), want 409 DOC_NEWER_CONTENT", status, answer, err)
	}
	composedCapture(t, "readers-previous-refusal.json", map[string]any{
		"method": http.MethodGet, "path": path, "status": status, "body": json.RawMessage(answer),
		"database": refusedDatabase, "executable": refusedExecutable, "artifact": uploaded.Artifact.ID, "version": uploaded.Version.Number,
	})
	out, code = shell.bun(nil, previousCLI, "doc-read", "--ref", ref)
	if code == 0 || !strings.Contains(string(out.stdout)+string(out.stderr), "DOC_NEWER_CONTENT") {
		t.Fatalf("previous CLI lost refusal: %d %s %s", code, out.stdout, out.stderr)
	}
	composedCapture(t, "readers-previous-cli.json", map[string]any{"exit": code, "stdout": string(out.stdout), "stderr": string(out.stderr)})
}

func composedReaderBinding(read dispatch.DocumentVersion, ref, child string) error {
	blocks := make([]planwords.Block, len(read.Blocks))
	for i, block := range read.Blocks {
		blocks[i] = planwords.Block(block)
	}
	qualified, err := planwords.FromBlocks(read.ArtifactID, ref, read.Version, blocks)
	if err != nil {
		return err
	}
	if len(qualified.Tasks) != 1 || qualified.Tasks[0].IssueRef != child {
		return fmt.Errorf("client dropped qualified workflow binding: %+v", qualified)
	}
	return nil
}

type composedReaderRefusal struct {
	Code    string
	Error   string
	Reasons []api.PlanReason
}

func (r composedReaderRefusal) check(status int, child string) error {
	if status != http.StatusConflict || r.Code != "PLAN_REFUSED" {
		return fmt.Errorf("refusal status/code = %d %s", status, r.Code)
	}
	want := "task child binds workflow " + child + ","
	if !strings.Contains(r.Error, want) {
		return fmt.Errorf("refusal error lost the exact child %s", child)
	}
	if len(r.Reasons) != 1 || r.Reasons[0].Task != "child" ||
		!strings.Contains(r.Reasons[0].Reason, want) || !strings.Contains(r.Reasons[0].Reason, "names one role, not steps") {
		return fmt.Errorf("the child reason lost the task, reference or cause for %s", child)
	}
	return nil
}

type composedReaderLaunch struct {
	Issue      string
	Role       claim.Role
	Claim      claim.Token
	Generation uint64
	Method     string
}

type composedReaderObservation struct {
	Parent      dispatch.WorkflowSnapshot
	Child       dispatch.WorkflowSnapshot
	ParentState api.Issue
	ChildState  *api.Issue
	Launches    []composedReaderLaunch
	ParentLog   []scratchEvent
	ChildLog    []scratchEvent
}

func (before composedReaderObservation) sameState(after composedReaderObservation) bool {
	before.ParentState.QuietHours, after.ParentState.QuietHours = nil, nil
	return reflect.DeepEqual(before, after)
}

func composedReadRefusalObservation(t *testing.T, r *personHandoverRig, stage, parent, child string) composedReaderObservation {
	t.Helper()
	state := r.d.state()
	observation := composedReaderObservation{
		Parent: r.basisWorkflow(parent), Child: r.basisWorkflow(child), ParentState: state.Issues[parent],
		ParentLog: r.issueEvents(parent), ChildLog: r.issueEvents(child),
	}
	if issue, ok := state.Issues[child]; ok {
		observation.ChildState = &issue
	}
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && (call.Spec.Issue == parent || call.Spec.Issue == child) {
			observation.Launches = append(observation.Launches, composedReaderLaunch{
				Issue: call.Spec.Issue, Role: call.Spec.Role, Claim: call.Spec.Claim, Generation: call.Spec.Generation, Method: call.Method,
			})
		}
	}
	if observation.Parent.Issue != parent || observation.Child.Issue != child || observation.ParentState.Key != parent ||
		len(observation.Launches) == 0 || len(observation.ParentLog) == 0 || len(observation.ChildLog) == 0 {
		t.Fatalf("incomplete reader workflow, daemon state or journal at %s", stage)
	}
	composedCapture(t, "readers-observation-"+stage+".json", observation, r.baseURL, "http://dispatch.example")
	return observation
}

func checkComposedReaderLaunches(before, after, positive []composedReaderLaunch, parent, child string) error {
	if !slices.Equal(before, after) {
		return fmt.Errorf("refused plan or child acquired a launch: before %v after %v", before, after)
	}
	if len(positive) != 2 || !slices.Equal(positive, before) ||
		!slices.ContainsFunc(positive, func(l composedReaderLaunch) bool {
			return l.Issue == parent && l.Role == claim.RolePlanner && l.Generation > 0
		}) ||
		!slices.ContainsFunc(positive, func(l composedReaderLaunch) bool {
			return l.Issue == parent && l.Role == claim.RoleArchitect && l.Generation > 0
		}) ||
		slices.ContainsFunc(positive, func(l composedReaderLaunch) bool { return l.Issue == child }) {
		return fmt.Errorf("missing exact default planner observation: %v", positive)
	}
	return nil
}

func composedReaderControls(t *testing.T, status int, refusal composedReaderRefusal, reference string, before, after, positive []composedReaderLaunch, parent, child string) {
	t.Helper()
	badError, badReason := refusal, refusal
	badError.Error = strings.ReplaceAll(badError.Error, reference, "dispatch://ACME-3")
	badReason.Reasons = slices.Clone(refusal.Reasons)
	badReason.Reasons[0].Reason = strings.ReplaceAll(badReason.Reasons[0].Reason, reference, "dispatch://ACME-3")
	planted := append(slices.Clone(after), composedReaderLaunch{Issue: child, Role: claim.RoleImplementer, Generation: 1, Method: "Spawn"})
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"wrong-child-error", badError.check(status, reference), "refusal error lost the exact child"},
		{"wrong-child-reason", badReason.check(status, reference), "the child reason lost the task"},
		{"planted-child-launch", checkComposedReaderLaunches(before, planted, positive, parent, child), "refused plan or child acquired a launch"},
		{"missing-default-planner", checkComposedReaderLaunches(before, after, slices.DeleteFunc(slices.Clone(positive), func(l composedReaderLaunch) bool {
			return l.Role == claim.RolePlanner
		}), parent, child), "missing exact default planner observation"},
	}
	recorded := map[string]string{}
	for _, test := range tests {
		if test.err == nil || !strings.Contains(test.err.Error(), test.want) {
			t.Fatalf("control %s did not detect its fault: %v", test.name, test.err)
		}
		recorded[test.name] = test.err.Error()
		t.Logf("control %s: %v", test.name, test.err)
	}
	composedCapture(t, "readers-controls.json", recorded)
}

func composedReaderProcessDigest(t *testing.T, cmd *exec.Cmd) string {
	t.Helper()
	return composedReaderDigest(t, fmt.Sprintf("/proc/%d/exe", cmd.Process.Pid))
}

func composedReaderDigest(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", hash.Sum(nil))
}

func composedReaderDatabase(t *testing.T, database string) string {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), database)
	if err != nil {
		t.Fatalf("connect to the reader fixture database: %v", err)
	}
	defer conn.Close(context.Background())
	var id string
	if err := conn.QueryRow(t.Context(), `
		select concat_ws('/', current_database(), oid, pg_postmaster_start_time(), inet_server_port())
		from pg_database where datname = current_database()`).Scan(&id); err != nil || id == "" {
		t.Fatalf("read the reader fixture database identity: %q, %v", id, err)
	}
	return id
}
