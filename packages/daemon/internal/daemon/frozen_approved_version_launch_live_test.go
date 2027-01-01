//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// Use the real Dispatch, broker, daemon, and controlled worker process from
// the composed workflow harness. A citation lives in the selected owner plan.
func TestFrozenApprovedVersionAuthoredSpecLaunchLive(t *testing.T) {
	frozenSpecLaunchLive(t, false)
}

func TestFrozenApprovedVersionRequestedSpecLaunchLive(t *testing.T) {
	frozenSpecLaunchLive(t, true)
}

const frozenV3RecoveryInstructions = "Include the new archived detail fields in the index."

func TestFrozenApprovedVersionLostBoundConfirmationCannotDeliverChangedScopeLive(t *testing.T) {
	f := newComposedOutside(t, "frozen-approval-lost-bound-confirmation")
	r := f.home
	f.sourceApp(r)
	issue := r.create(asPerson, "Recover the authorized archive task", map[string]any{
		"force": true, "assignee": "smoke",
		"spec": ":::requirement{#limit}\nThe reader accepts one record in a request.\n:::\n",
	})
	r.setStatus(issue.Key, "backlog")
	if version := r.revise(issue.PrimaryArtifactID, "one record", "two records"); version != 2 {
		t.Fatalf("initial authorized requirements are Spec v%d, want v2", version)
	}
	if review := r.approve(issue.PrimaryArtifactID); review.Version != 2 {
		t.Fatalf("initial personal approval = %+v, want Spec v2", review)
	}
	if version := r.revise(issue.PrimaryArtifactID, "two records", "three records and their archived detail fields"); version != 3 {
		t.Fatalf("changed requirement is Spec v%d, want v3", version)
	}
	const oldInstructions = "Return the two existing entries."
	markdown := func(pin int, instructions string) string {
		return fmt.Sprintf(":::plan_task{#work role=\"implementer\" serves=\"dispatch://%s/spec#b-limit@v%d\"}\n%s\n:::\n",
			issue.Key, pin, instructions)
	}
	plan := r.uploadDocument(issue.Key, "plan.md", markdown(2, oldInstructions))
	planID := f.ownerPlan("select-v2-scope-before-boot", issue.Key, plan, 1, composedOutsideTask("work"))

	type observation struct {
		path    string
		binding report.Binding
		status  int
		reason  string
	}
	first, retries := make(chan observation, 1), make(chan observation, 16)
	released := make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	var lost atomic.Bool
	type bindingKey struct{}
	prefix := "/api/v2/issues/" + issue.Key + "/runs/"
	origin, err := url.Parse(f.board.base)
	if err != nil {
		t.Fatal(err)
	}
	proxy := &httputil.ReverseProxy{Rewrite: func(request *httputil.ProxyRequest) { request.SetURL(origin) }}
	proxy.ModifyResponse = func(response *http.Response) error {
		request := response.Request
		binding, ok := request.Context().Value(bindingKey{}).(report.Binding)
		if !ok {
			return nil
		}
		entry := observation{path: request.URL.Path, binding: binding, status: response.StatusCode}
		if entry.status == http.StatusConflict {
			body, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil {
				return err
			}
			response.Body = io.NopCloser(bytes.NewReader(body))
			entry.reason = string(body)
		}
		if entry.status == http.StatusOK && lost.CompareAndSwap(false, true) {
			first <- entry
			select {
			case <-released:
				return errors.New("fixture lost the successful initial session binding response")
			case <-request.Context().Done():
				return request.Context().Err()
			}
		}
		select {
		case retries <- entry:
		default:
		}
		return nil
	}
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodPut && strings.HasPrefix(request.URL.Path, prefix) &&
			strings.HasSuffix(request.URL.Path, "/launches/1") {
			var binding report.Binding
			if err := readReportProxyBody(request, &binding); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if binding.Session != "" {
				request = request.WithContext(context.WithValue(request.Context(), bindingKey{}, binding))
			}
		}
		proxy.ServeHTTP(w, request)
	}))
	t.Cleanup(relay.Close)
	defer release()
	f.proxy.forward(relay.URL)

	r.cfg.Gates.Design = []record.DesignStep{record.DesignStepCriteria}
	dispatchCallAs(t, r.baseURL, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/gated-steps",
		map[string]any{"steps": []string{"criteria"}}, nil, asSession)
	verification := r.uploadDocument(issue.Key, "verification.md",
		":::check{#read-limit surface=\"api\" run=\"Read a request.\"}\nThe read includes every record.\n:::\n")
	r.boot()
	r.addLabel(issue.Key, asPerson, "legion")
	r.admit(issue.Key)
	r.ready(issue.Key)
	r.dispatchRowsDone(issue.Key)
	dispatchCallAs(t, r.baseURL, http.MethodPatch, "/api/v2/issues/"+issue.Key,
		map[string]any{"design_gates": []map[string]any{{"step": "spec", "artifact_id": issue.PrimaryArtifactID, "holds": true}}},
		nil, asPerson)
	if review := r.approve(verification); review.Version != 1 {
		t.Fatalf("independent Verification approval = %+v, want v1", review)
	}
	workerReady := make(chan composedWorker, 1)
	go func() { workerReady <- f.worker(r, issue.Key, claim.RoleImplementer) }()
	var committed observation
	select {
	case committed = <-first:
	case <-time.After(35 * time.Second):
		t.Fatal("the proxy never committed and then held an initial session-bound confirmation")
	}
	before := f.workflow("v2-session-committed-before-lost-reply", issue.Key).slot(t, "work")
	if before.Attempt == "" || committed.binding.BindingID == "" ||
		committed.path != prefix+before.Attempt+"/launches/1" {
		t.Fatalf("the held response did not carry the original task launch: %+v, slot %+v", committed, before)
	}
	if changed := r.uploadDocument(issue.Key, "plan.md", markdown(3, frozenV3RecoveryInstructions)); changed != plan {
		t.Fatalf("new plan text created a different artifact: %s, want %s", changed, plan)
	}
	readGroup := func(label string, version int) string {
		t.Helper()
		var snapshot dispatch.WorkflowSnapshot
		answer := f.call(label, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, http.StatusOK)
		if err := json.Unmarshal(answer, &snapshot); err != nil {
			t.Fatal(err)
		}
		if snapshot.Plan == nil || snapshot.Plan.ID != planID || snapshot.Plan.Version == nil || *snapshot.Plan.Version != version {
			t.Fatalf("selected plan group read has the wrong plan or version: %+v", snapshot.Plan)
		}
		return snapshot.Plan.Group
	}
	group := readGroup("selected-v2-group", 1)
	newPlan := composedPlanBody("owner", plan, 2, composedOutsideTask("work"))
	if group == "" {
		delete(newPlan, "plan_group")
	} else {
		newPlan["plan_group"] = group
	}
	f.selectPlan("select-new-v3-scope-before-recovery", issue.Key, planID, newPlan)
	if selectedGroup := readGroup("selected-v3-group", 2); selectedGroup != group {
		t.Fatalf("plan selection changed the group from %q to %q", group, selectedGroup)
	} else {
		t.Logf("V_APPROVAL_PLAN_GROUP_REPLAY v2=%q v3=%q", group, selectedGroup)
	}
	selected := f.workflow("selected-v3-before-recovery", issue.Key)
	slot := selected.slot(t, "work")
	if selected.Plan == nil || selected.Plan.Version != 2 || slot.Attempt != before.Attempt ||
		slot.ReadinessRevision <= committed.binding.ReadinessRevision {
		t.Fatalf("changed instructions did not retain and advance the original launch: %+v, committed %+v", selected, committed)
	}
	if reviews := r.reviews(issue.PrimaryArtifactID); len(reviews) != 1 || reviews[0].Version != 2 {
		t.Fatalf("recovery must run before Spec v3 approval: %+v", reviews)
	}
	release()
	var retried observation
	select {
	case retried = <-retries:
	case <-time.After(25 * time.Second):
		t.Fatal("the daemon did not retry the committed confirmation after the lost response")
	}
	if retried.path != committed.path || retried.binding.BindingID != committed.binding.BindingID ||
		retried.binding.Session != committed.binding.Session || retried.binding.ReadinessRevision != slot.ReadinessRevision {
		t.Fatalf("the daemon did not retry the same worker binding with the changed plan revision: committed %+v, retry %+v", committed, retried)
	}
	waitWorker := func() composedWorker {
		t.Helper()
		select {
		case worker := <-workerReady:
			return worker
		case <-time.After(35 * time.Second):
			t.Fatal("the exact worker did not receive the authorized brief")
			return composedWorker{}
		}
	}
	if retried.status == http.StatusOK {
		worker := waitWorker()
		if worker.start.ChangedArchiveScope {
			t.Fatalf("bound-recovery-live: worker PID %d session %s received unapproved v3 scope in attempt %s launch %d",
				worker.start.PID, worker.start.Session, worker.start.Attempt, worker.start.Launch)
		}
		t.Fatal("the retry unexpectedly succeeded before approval with a brief other than the new v3 text")
	}
	if retried.status != http.StatusConflict || !strings.Contains(retried.reason, "still needs its spec approval") {
		t.Fatalf("retry HTTP %d %s, want the Spec approval refusal", retried.status, retried.reason)
	}
	select {
	case worker := <-workerReady:
		t.Fatalf("worker session %s received work after the denied retry and before approval", worker.start.Session)
	default:
	}
	if review := r.approve(issue.PrimaryArtifactID); review.Version != 3 {
		t.Fatalf("release the exact pending scope, got %+v", review)
	}
	worker := waitWorker()
	f.assertStart(worker, issue.Key, f.workflow("same-bound-worker-after-v3-approval", issue.Key).slot(t, "work"))
	if worker.start.Session != committed.binding.Session || !worker.start.ChangedArchiveScope {
		t.Fatalf("the exact worker did not receive the new approved brief: %+v", worker.start)
	}
}

func frozenSpecLaunchLive(t *testing.T, requestV3 bool) {
	t.Helper()
	f := newComposedOutside(t, "frozen-approved-spec-v3")
	f.sourceApp(f.home)
	r := f.home
	issue := r.create(asPerson, "U: Implement the third Spec version", map[string]any{
		"force": true, "spec": ":::requirement{#limit}\nThe reader accepts one record in a request.\n:::\n",
		"assignee": "smoke",
	})
	r.setStatus(issue.Key, "backlog")
	if version := r.revise(issue.PrimaryArtifactID, "one record", "two records"); version != 2 {
		t.Fatalf("first Spec edit produced v%d, want v2", version)
	}
	if review := r.approve(issue.PrimaryArtifactID); review.Version != 2 {
		t.Fatalf("U needs a person's prior approval of Spec v2: %+v", review)
	}
	if version := r.revise(issue.PrimaryArtifactID, "two records", "three records"); version != 3 {
		t.Fatalf("second Spec edit produced v%d, want v3", version)
	}
	if requestV3 {
		status, answer := dispatchAnswerAs(t, r.baseURL, http.MethodPost,
			"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
			withSessionActor(t, map[string]any{"summary": "Review the requirement to read three records."}), asSession)
		if status != http.StatusCreated {
			t.Fatalf("open the explicit Spec v3 request: HTTP %d %s", status, answer)
		}
		var opened struct {
			Ask struct {
				ID       string `json:"id"`
				Approval struct {
					Documents []struct {
						ArtifactID       string `json:"artifact_id"`
						RequestedVersion int    `json:"requested_version"`
					} `json:"documents"`
				} `json:"approval"`
			} `json:"ask"`
		}
		if err := json.Unmarshal(answer, &opened); err != nil || opened.Ask.ID == "" ||
			len(opened.Ask.Approval.Documents) != 1 ||
			opened.Ask.Approval.Documents[0].ArtifactID != issue.PrimaryArtifactID ||
			opened.Ask.Approval.Documents[0].RequestedVersion != 3 {
			t.Fatalf("the explicit review request did not pin U's Spec v3: %s (%v)", answer, err)
		}
	}
	citation := "dispatch://" + issue.Key + "/spec#b-limit@v3"
	plan := r.uploadDocument(issue.Key, "plan.md", fmt.Sprintf(
		":::plan_task{#work role=\"implementer\" serves=%q}\nImplement %s.\n:::\n", citation, citation))
	planID := f.ownerPlan("select-authored-citation-before-boot", issue.Key, plan, 1, composedOutsideTask("work"))
	if selected := f.workflow("selected-before-boot", issue.Key); selected.Plan == nil ||
		selected.Plan.ID != planID || selected.Plan.Version != 1 || len(selected.Attempts) != 0 {
		t.Fatalf("before boot Dispatch must hold only the authored plan and no attempt: %+v", selected)
	}

	// The issue-level scheduler reads the approved Verification requirement.
	// The task take independently reads U's published Spec hold.
	r.cfg.Gates.Design = []record.DesignStep{record.DesignStepCriteria}
	dispatchCallAs(t, r.baseURL, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/gated-steps",
		map[string]any{"steps": []string{"criteria"}}, nil, asSession)
	verification := r.uploadDocument(issue.Key, "verification.md",
		":::check{#read-limit surface=\"api\" run=\"Read a request.\"}\nThe read includes every record.\n:::\n")
	r.boot()
	r.addLabel(issue.Key, asPerson, "legion")
	r.admit(issue.Key)
	r.ready(issue.Key)
	r.dispatchRowsDone(issue.Key)

	dispatchCallAs(t, r.baseURL, http.MethodPatch, "/api/v2/issues/"+issue.Key,
		map[string]any{"design_gates": []map[string]any{{"step": "spec", "artifact_id": issue.PrimaryArtifactID, "holds": true}}},
		nil, asPerson)
	requireSpecHold := func() {
		t.Helper()
		var listed struct {
			DesignGates []dispatch.DesignGateDocument `json:"design_gates"`
		}
		dispatchCallAs(t, r.baseURL, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, &listed, asPerson)
		if len(listed.DesignGates) != 1 || listed.DesignGates[0].Step != "spec" ||
			listed.DesignGates[0].ArtifactID != issue.PrimaryArtifactID ||
			listed.DesignGates[0].Holds == nil || !*listed.DesignGates[0].Holds {
			t.Fatalf("U's stored Spec gate = %+v, want a hold on %s", listed.DesignGates, issue.PrimaryArtifactID)
		}
	}
	requireSpecHold()
	if reviews := r.reviews(issue.PrimaryArtifactID); len(reviews) != 1 || reviews[0].Version != 2 {
		t.Fatalf("before the holder check the only Spec approval must still be v2: %+v", reviews)
	}
	if reviewed := r.approve(verification); reviewed.Version != 1 {
		t.Fatalf("the independent Verification prerequisite needs a person's v1 approval: %+v", reviewed)
	}

	answer := f.call("readiness-with-spec-v3-unapproved", http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, http.StatusOK)
	var current dispatch.WorkflowSnapshot
	if err := json.Unmarshal(answer, &current); err != nil || current.Plan == nil || current.Plan.ID != planID ||
		!current.Approval.Required || !current.Approval.Approved || len(current.Approval.Cited) != 1 ||
		current.Approval.Cited[0].ArtifactID != verification || current.Approval.Cited[0].Version != 1 {
		t.Fatalf("expected the selected owner plan and approved project Verification input: %s (%v)", answer, err)
	}
	requireSpecHold()
	if slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
		return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue.Key && call.Spec.Role == claim.RolePlanner
	}) {
		t.Fatal("fixture started a default planner despite selecting the authored plan before boot")
	}
	index := slices.IndexFunc(current.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == "work" })
	if index < 0 || current.Tasks[index].Key == "" {
		t.Fatalf("workflow read omitted the selected work slot: %+v", current.Tasks)
	}
	before := current.Tasks[index]
	t.Logf("early-U-live-readiness: %s Spec v3 unapproved, task %s ready=%t attempt=%q", issue.Key, before.Key, before.Ready, before.Attempt)
	if !requestV3 && (before.Ready || before.Attempt != "") {
		worker := f.worker(r, issue.Key, claim.RoleImplementer)
		started := f.workflow("u-started-with-spec-v3-unapproved", issue.Key).slot(t, "work")
		f.assertStart(worker, issue.Key, started)
		requireSpecHold()
		if reviews := r.reviews(issue.PrimaryArtifactID); len(reviews) != 1 || reviews[0].Version != 2 {
			t.Fatalf("the premature launch must precede an approval of Spec v3: %+v", reviews)
		}
		t.Fatalf("early-U-live: daemon actually started %s for %s before approval of cited Spec v3 (attempt %s, launch %d, worker pid %d)",
			worker.start.Claim, issue.Key, worker.start.Attempt, worker.start.Launch, worker.start.PID)
	}
	frozenRequireNoImplementer(t, f, issue.Key, "early-U-live", "the task's cited Spec v3 still lacks personal approval")
	requireSpecHold()
	if reviewed := r.approve(issue.PrimaryArtifactID); reviewed.Version != 3 {
		t.Fatalf("personal approval = %+v, want Spec v3", reviewed)
	}
	worker := f.worker(r, issue.Key, claim.RoleImplementer)
	f.assertStart(worker, issue.Key, f.workflow("after-person-approved-v3", issue.Key).slot(t, "work"))
}

func frozenRequireNoImplementer(t *testing.T, f *composedOutside, issue, marker, reason string) {
	t.Helper()
	var started claim.Token
	testwait.Holds(liveSettle, 100*time.Millisecond, func() bool {
		for _, call := range f.home.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue && call.Spec.Role == claim.RoleImplementer {
				started = call.Spec.Claim
				return true
			}
		}
		return false
	})
	if started != "" {
		t.Fatalf("%s: daemon actually started %s for %s before approval (%s)", marker, started, issue, reason)
	}
	if slot := f.workflow(marker, issue).slot(t, "work"); slot.Ready || slot.Attempt != "" {
		t.Fatalf("%s-readiness: Dispatch released %s before approval (%s): %+v", marker, issue, reason, slot)
	}
	t.Logf("%s: no implementer launch for %s; no ready slot or persisted attempt", marker, issue)
}

func readReportProxyBody(r *http.Request, into any) error {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	return json.Unmarshal(body, into)
}
