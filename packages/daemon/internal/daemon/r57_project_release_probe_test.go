package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestR57TodoDoesNotReopenProjectRelease(t *testing.T) {
	t.Parallel()
	const task = "a"
	var opens atomic.Int32
	var selectedTask atomic.Pointer[string]
	var firstOpen atomic.Pointer[dispatch.TaskReleaseOpen]
	var forwardedOpen atomic.Pointer[dispatch.TaskReleaseOpen]
	natsURL := workflowNATS(t)
	proof := newLiveProofOn(t, natsURL)
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL})
	r := newOwnerStepsRig(t, proof, scratch, 1, config.Project{}, func(r *ownerStepsRig) {
		proxy := r57ReverseProxy(t, scratch.base)
		front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if key := selectedTask.Load(); key != nil && req.Method == http.MethodPost &&
				req.URL.Path == "/api/v2/issues/"+r.key+"/tasks/"+*key+"/release/open" {
				number := opens.Add(1)
				var opening dispatch.TaskReleaseOpen
				if err := r57ReadProxyBody(req, &opening); err != nil {
					t.Errorf("decode task release Open %d: %v", number, err)
				} else if number == 1 {
					firstOpen.Store(&opening)
				} else {
					forwardedOpen.Store(&opening)
				}
				if number == 1 {
					http.Error(w, "refused the project release's first Open", http.StatusServiceUnavailable)
					return
				}
			}
			proxy.ServeHTTP(w, req)
		}))
		t.Cleanup(front.Close)
		r.cfg.DispatchURL = front.URL
		r.tune = func(o *overrides) {
			o.runtime = fakeRuntime(releasePodRuntime{Runtime: r.rt, releasePods: &releasePods{}}, r.built).runtime
		}
	})
	root := r.key
	t.Cleanup(func() {
		for line := range strings.Lines(r.logs.String()) {
			if strings.Contains(line, "project release:") || strings.Contains(line, "the boot ended the project releases") ||
				strings.Contains(line, root) && strings.Contains(line, "the issue worker could not settle the notification") {
				t.Log(line)
			}
		}
	})
	if status, body := r.registerPlan(r.document("plan.md", implementedThenReviewed(root)), 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s = %d %s, want 200", root, status, body)
	}
	r.openTaskGate()
	worker := r.launched(r.taskLaunchOf(root, claim.RoleImplementer, 0), root, claim.RoleImplementer, false)
	worker.take()
	readSlot := func(stage string) dispatch.WorkflowTaskSlot {
		t.Helper()
		slot := r.taskSlotOf(root, task)
		t.Logf("%s Dispatch issue=%s task=%s attempt=%s team=%s release=%s closedAt=%v", stage, root, slot.Key,
			slot.Attempt, slot.TeamRun, slot.ReleaseID, slot.ClosedAt)
		return slot
	}
	logCalls := func(stage string) (launches, stops, releases int) {
		t.Helper()
		methods := r.launchesOfRole(claim.RoleImplementer)
		stops, releases = processEnds(r.rt, worker.token)
		t.Logf("%s runtime claim=%s launches=%v stops=%d releases=%d", stage, worker.token, methods, stops, releases)
		return len(methods), stops, releases
	}
	before := readSlot("before project release")
	selectedTask.Store(&before.Key)
	launchesBefore, stopsBefore, releasesBefore := logCalls("before project release")
	if before.Attempt == "" || before.TeamRun == "" || before.ClosedAt != nil || launchesBefore == 0 {
		t.Fatalf("want a launched implementer holding an open Dispatch attempt, got task %+v and %d launches", before, launchesBefore)
	}
	readRelease := func(method string, want int) api.ProjectReleaseResponse {
		t.Helper()
		status, body := r.d.request(method, api.ProjectReleaseRoute, nil, true)
		var release api.ProjectReleaseResponse
		if err := json.Unmarshal(body, &release); status != want || err != nil {
			t.Fatalf("%s %s = %d %s (%v), want %d with the release record", method, api.ProjectReleaseRoute, status, body, err, want)
		}
		return release
	}
	started := readRelease(http.MethodPost, http.StatusAccepted)
	var finished api.ProjectReleaseResponse
	testwait.Eventually(t, "the operator's project release to finish", func() bool {
		finished = readRelease(http.MethodGet, http.StatusOK)
		return finished.FinishedAt != nil
	})
	t.Logf("project release id=%d finishedAt=%v claims=%+v", finished.ID, finished.FinishedAt, finished.Result.Claims)
	if started.ID == 0 || started.DryRun || finished.ID != started.ID || finished.EndedAt != nil || finished.Result.Failure != "" ||
		!slices.ContainsFunc(finished.Result.Claims, func(c api.ReleasedClaim) bool {
			return c.Token == worker.token && c.Ended == api.ReleasedClaimStopped
		}) {
		t.Fatalf("release %+v did not finish on this boot with %s stopped by the project release", finished, worker.token)
	}

	closed := readSlot("after project release, before Todo")
	launchesClosed, stopsClosed, releasesClosed := logCalls("after project release, before Todo")
	opening := firstOpen.Load()
	if launchesClosed != launchesBefore || stopsClosed+releasesClosed <= stopsBefore+releasesBefore ||
		closed.ClosedAt == nil || closed.Cancelled || closed.ReleaseID == "" || closed.Attempt != before.Attempt || closed.TeamRun != before.TeamRun ||
		opening == nil || opening.ReleaseID != closed.ReleaseID || opening.TeamRun != closed.TeamRun || opens.Load() != 1 {
		t.Fatalf("want original custody held by the project close after its process stopped and its first Open was refused, got slot %+v and %d Open requests (first %+v)", closed, opens.Load(), opening)
	}
	ended, found, err := r.st.LatestTaskLaunch(t.Context(), root, closed.Key, closed.Attempt)
	if err != nil || !found || ended.EndedAt == nil || ended.BindingID == "" || ended.Claim != worker.token ||
		!slices.ContainsFunc(opening.Ended, func(proof dispatch.TaskLaunchEnd) bool {
			return proof.Attempt == ended.Attempt && proof.Number == ended.Launch && proof.BindingID == ended.BindingID
		}) {
		t.Fatalf("the refused project Open carried no proof of the exact recorded process end: open=%+v launch=%+v found=%t error=%v", opening, ended, found, err)
	}
	t.Logf("project release %d tried Open of Dispatch release %s after the end of attempt %s launch %d at %v", finished.ID,
		opening.ReleaseID, ended.Attempt, ended.Launch, ended.EndedAt)

	awaitR57ProjectReleaseTodo(r)
	after := readSlot("after acknowledged Todo, before reboot")
	launchesTodo, stopsTodo, releasesTodo := logCalls("after acknowledged Todo, before reboot")
	local := readIssue(t, r.st.Pool(), root)
	team, err := r.st.TaskTeamRun(t.Context(), root)
	if err != nil || local == nil || local.StoppedBy != "" || !holdsSlot(r.d.state(), root) || team != closed.TeamRun {
		t.Fatalf("Todo must leave %s admitted, without a stop source, under the original team %s: issue=%+v team=%s error=%v", root, closed.TeamRun, local, team, err)
	}
	if after.ClosedAt == nil || !after.ClosedAt.Equal(*closed.ClosedAt) || after.ReleaseID != closed.ReleaseID ||
		after.Attempt != closed.Attempt || after.TeamRun != closed.TeamRun || after.Cancelled || opens.Load() != 1 ||
		launchesTodo != launchesClosed || stopsTodo != stopsClosed || releasesTodo != releasesClosed {
		t.Fatalf("Todo changed the project release's slot or process: before=%+v after=%+v Open requests=%d", closed, after, opens.Load())
	}

	r.d.stop()
	r.reboot()
	boot := readRelease(http.MethodGet, http.StatusOK)
	if boot.ID != finished.ID || boot.EndedBy != store.ProjectReleaseEndedByBoot || boot.EndedAt == nil {
		t.Fatalf("reboot recorded %+v, want project release %d ended by boot", boot, finished.ID)
	}
	testwait.Eventually(t, "the next boot to resume the genuine project release in Dispatch", func() bool {
		slot := r.taskSlotOf(root, task)
		return slot.ClosedAt == nil && slot.Attempt != closed.Attempt
	})
	recovered := forwardedOpen.Load()
	if recovered == nil || recovered.ReleaseID != closed.ReleaseID || recovered.TeamRun != closed.TeamRun ||
		!slices.Equal(recovered.Ended, opening.Ended) {
		t.Fatalf("boot reopened the task with Open %+v, want the original release and process end proof %+v", recovered, opening)
	}
	t.Logf("boot ended project release %d at %v and retried Open of Dispatch release %s; Open requests across both boots=%d",
		boot.ID, boot.EndedAt, recovered.ReleaseID, opens.Load())
	readSlot("after boot resumed the project release")
	logCalls("after boot resumed the project release")
}

func awaitR57ProjectReleaseTodo(r *ownerStepsRig) {
	t := r.t
	t.Helper()
	ctx := testwait.Context(t)
	stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var before dispatch.WorkflowSnapshot
	if err := r.personRead("/api/v2/issues/"+r.key+"/workflow", &before); err != nil {
		t.Fatal(err)
	}
	if !before.Open || !before.Labeled || before.Status != "in_progress" {
		t.Fatalf("issue %s before Todo is open=%t labeled=%t status=%s, want an open Legion issue in progress",
			r.key, before.Open, before.Labeled, before.Status)
	}
	var moved createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]any{"status": "todo"}, http.StatusOK, &moved)
	var events []scratchEvent
	if err := r.personRead(fmt.Sprintf("/api/v1/issues/%s/events?after=%d", r.key, moved.LastSeq-1), &events); err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(events, func(e scratchEvent) bool {
		return e.Seq == moved.LastSeq && e.Type == "issue.updated" && e.status() == "todo"
	})
	if at < 0 {
		t.Fatalf("Dispatch recorded no Todo for %s at revision %d: %+v", r.key, moved.LastSeq, events)
	}
	event := events[at]
	subject := dispatchSubject(r.cfg.Project+"."+r.key, event.Type)
	var sequence uint64
	next := info.State.LastSeq + 1
	testwait.Eventually(t, "the stored Todo event "+event.factID()+" on "+subject, func() bool {
		msg, err := stream.GetMsg(ctx, next, jetstream.WithGetMsgSubject(subject))
		if err != nil {
			return false
		}
		var envelope struct {
			ID string `json:"event_id"`
		}
		next = msg.Sequence + 1
		if json.Unmarshal(msg.Data, &envelope) != nil || envelope.ID != event.factID() {
			return false
		}
		sequence = msg.Sequence
		return true
	})
	dispatchHandled(t, r.js, r.cfg.Project, sequence)
	var applied bool
	if err := r.st.Pool().QueryRow(ctx, `select exists
		(select 1 from processed_events where source = 'dispatch' and event_id = $1)`, event.factID()).Scan(&applied); err != nil || !applied {
		t.Fatalf("the acknowledged Todo %s has no applied Dispatch event record: %v", event.factID(), err)
	}
	t.Logf("the daemon acknowledged Todo %s at Dispatch revision %d and stream sequence %d", event.factID(), event.Seq, sequence)
}
