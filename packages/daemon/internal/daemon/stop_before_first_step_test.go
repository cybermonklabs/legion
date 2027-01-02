package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/roundtrip"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheFormerStopLeavesTheSelectedDispatchTaskUnchangedBeforeLaunch(t *testing.T) {
	t.Parallel()
	r, client := newTypedPlanRig(t)
	const task = "document"
	artifact := r.document("plan.md", ":::plan_task{#document role=\"implementer\" merges=\"false\"}\nDocument the widget.\n:::\n")
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the typed plan = %d %s, want 200", status, body)
	}
	view := func() dispatch.WorkflowSnapshot { return readTypedPlan(t, client, r.key) }
	before := view()
	tasks := slices.DeleteFunc(slices.Clone(before.Tasks), func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.Cancelled
	})
	if before.Plan == nil || before.Plan.ArtifactID == nil || *before.Plan.ArtifactID != artifact ||
		before.Plan.Version == nil || *before.Plan.Version != 1 || len(tasks) != 1 ||
		tasks[0].ID != task || tasks[0].Attempt != "" || tasks[0].ClosedAt != nil {
		t.Fatalf("the selected workflow = %+v, want the document task selected with no attempt", before)
	}
	stop := func(id string) (int, []byte) {
		t.Helper()
		return r.d.request(http.MethodPost, "/legion/v1/tasks/stop", api.TaskStopRequest{
			GrantID: r.worker(claim.RoleArchitect).grant(), Issue: r.key, Task: id,
		}, false)
	}
	for _, id := range []string{"obsolete", task, task} {
		status, body := stop(id)
		var refusal api.Failure
		if err := json.Unmarshal(body, &refusal); err != nil || status != http.StatusGone || refusal.Code != "ROUTE_REMOVED" {
			t.Errorf("stop of %s = %d %s, %v, want 410 ROUTE_REMOVED", id, status, body, err)
		}
		after := view()
		if !reflect.DeepEqual(before.Plan, after.Plan) || !reflect.DeepEqual(before.Tasks, after.Tasks) {
			t.Fatalf("stop of %s changed the plan or its selected tasks: before %+v, after %+v", id, before, after)
		}
	}

	t.Run("a Dispatch Backlog move holds the selected task before launch", func(t *testing.T) {
		sameSelectedPlan := func(plan *dispatch.WorkflowPlan) bool {
			return plan != nil && plan.ID == before.Plan.ID && plan.Generation == before.Plan.Generation &&
				reflect.DeepEqual(plan.ArtifactID, before.Plan.ArtifactID) && reflect.DeepEqual(plan.Version, before.Plan.Version)
		}
		architect := r.worker(claim.RoleArchitect)
		architectStarts := len(launchesOf(r.rt, architect.token))
		var move createdIssue
		r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]string{"status": "backlog"}, http.StatusOK, &move)
		if move.Key != r.key || move.LastSeq <= before.Revision {
			t.Fatalf("the Dispatch Backlog move = %+v, want a new revision of %s after %d", move, r.key, before.Revision)
		}
		testwait.Eventually(t, "the committed Backlog stop to reach the daemon", func() bool {
			issue := readIssue(t, r.st.Pool(), r.key)
			return issue != nil && issue.DispatchStatus == "backlog" && issue.StoppedBy == r.key && issue.LastDispatchSeq >= move.LastSeq
		})
		approveTypedPlan(r)
		stopped := view()
		slot := typedPlanSlot(t, stopped, task)
		if stopped.Status != "backlog" || stopped.Revision < move.LastSeq || !stopped.Approval.Approved ||
			!sameSelectedPlan(stopped.Plan) || slot.Key != tasks[0].Key ||
			slot.Attempt != "" || slot.LaunchReady || slot.Cancelled || slot.ClosedAt != nil || slot.ReleaseID != tasks[0].ReleaseID ||
			slices.ContainsFunc(stopped.Attempts, func(attempt dispatch.WorkflowAttempt) bool { return attempt.TaskKey == slot.Key }) {
			t.Fatalf("the selected task at Dispatch revision %d is %+v (status %s, approval %+v), want unstarted and retained on the original approved plan: %+v",
				stopped.Revision, slot, stopped.Status, stopped.Approval, stopped.Plan)
		}
		implementerLaunches := func() []fake.Call {
			return slices.DeleteFunc(r.rt.Calls(), func(call fake.Call) bool {
				return (call.Method != "Spawn" && call.Method != "Resume") || call.Spec.Issue != r.key || call.Spec.Role != claim.RoleImplementer
			})
		}
		if launches := implementerLaunches(); len(launches) != 0 {
			t.Fatalf("the selected task launched while Backlog held it: %+v", launches)
		}
		testwait.Eventually(t, "Backlog to stop the original architect", func() bool {
			return r.d.claim(architect.token).Locator == nil
		})
		if starts := launchesOf(r.rt, architect.token); len(starts) != architectStarts {
			t.Fatalf("while Backlog held the issue, the architect had %d launch calls, want the original %d: %+v", len(starts), architectStarts, starts)
		}
		architect.closeConn()
		r.ended[architect.token] = true

		var resume createdIssue
		r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]string{"status": "todo"}, http.StatusOK, &resume)
		worker, start := takeTypedPlanTask(r, task)
		after := view()
		selected := typedPlanSlot(t, after, task)
		attempt, found := taskAttemptOf(after, start.Run)
		_, agent, named := worker.token.Cut()
		confirmed := named && slices.ContainsFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
			return launch.Number == start.Launch && launch.Session == worker.session && launch.Agent == string(agent)
		})
		launches := implementerLaunches()
		if resume.Key != r.key || resume.LastSeq <= move.LastSeq || after.Revision < resume.LastSeq ||
			!sameSelectedPlan(after.Plan) || selected.Key != slot.Key || selected.Attempt != start.Run ||
			!found || attempt.TaskKey != slot.Key || start.Launch != 1 || !confirmed || len(launches) != 1 || launches[0].Spec.Claim != worker.token {
			t.Fatalf("after the person's Todo at revision %d, Dispatch names task %+v and attempt %+v, with brief %+v and launches %+v; want the original task %s to get one first launch",
				resume.LastSeq, selected, attempt, start, launches, slot.Key)
		}
	})
}

func TestTheAuthorizedBacklogMoveEndsTheOriginalTaskLaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		want runtime.ObservationKind
	}{
		{name: "launcher stop is unavailable", want: runtime.Alive},
		{name: "launcher stops the exact worker", want: runtime.Gone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var confirmed func(path, binding, session string) bool
			r, client := newTypedPlanRig(t, func(r *tasksRig) {
				confirmed = observeBacklogLaunchConfirmations(t, r)
			})
			const task = "document"
			artifact := r.document("plan.md", ":::plan_task{#document role=\"implementer\" merges=\"false\"}\nDocument the widget.\n:::\n")
			if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
				t.Fatalf("register the typed plan = %d %s, want 200", status, body)
			}
			approveTypedPlan(r)
			worker, start := takeTypedPlanTask(r, task)
			before := readTypedPlan(t, client, r.key)
			if got := typedPlanSlot(t, before, task).Attempt; got != start.Run {
				t.Fatalf("the delivered brief names attempt %s, but Dispatch names %s for task %s", start.Run, got, task)
			}
			attempt, ok := taskAttemptOf(before, start.Run)
			_, agent, named := worker.token.Cut()
			if !ok || !named || !slices.ContainsFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
				return launch.Number == start.Launch && launch.Session == worker.session && launch.Agent == string(agent)
			}) {
				t.Fatalf("the Dispatch workflow lacks the original launch, session and agent: %+v", attempt)
			}
			path := fmt.Sprintf("/api/v2/issues/%s/runs/%s/launches/%d", r.key, start.Run, start.Launch)
			if !confirmed(path, start.BindingID, worker.session) {
				t.Fatalf("Dispatch did not confirm launch %s with brief binding %s and session %s", path, start.BindingID, worker.session)
			}
			saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, attempt.TaskKey, start.Run)
			if err != nil || !found || saved.Launch != start.Launch || saved.BindingID != start.BindingID ||
				saved.Session != worker.session || saved.Claim != worker.token || saved.TeamRun != attempt.TeamRun {
				t.Fatalf("read the launch matching the Dispatch confirmation and task brief: %+v, found %t, error %v", saved, found, err)
			}
			original, found, err := r.st.ReadClaim(t.Context(), worker.token)
			if err != nil || !found || original.Locator == nil || original.Session != worker.session ||
				saved.ProcessGeneration != original.Generation || !reflect.DeepEqual(saved.ProcessLocator, original.Locator) {
				t.Fatalf("read the original worker claim: %+v, found %t, error %v", original, found, err)
			}
			originalLocator := *original.Locator
			probe := func() runtime.ObservationKind {
				got, err := r.rt.Probe(t.Context(), originalLocator)
				if err != nil || !reflect.DeepEqual(got.Locator, originalLocator) {
					t.Fatalf("probe the original runtime locator %+v: %+v, %v", originalLocator, got, err)
				}
				return got.Kind
			}
			if got := probe(); got != runtime.Alive {
				t.Fatalf("original worker before Backlog = %v, want Alive", got)
			}
			launches := len(launchesOf(r.rt, worker.token))
			if tc.want == runtime.Alive {
				unavailable := errors.New("worker launcher is unreachable")
				r.rt.FailStop(unavailable)
				r.rt.FailReleaseOf(worker.token, unavailable)
				t.Cleanup(func() {
					r.rt.FailStop(nil)
					r.rt.FailReleaseOf(worker.token, nil)
				})
			}
			r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]string{"status": "backlog"}, http.StatusOK, nil)
			testwait.Eventually(t, "the exact worker shutdown of "+r.key, func() bool {
				return slices.ContainsFunc(r.rt.CallsOf("Stop"), func(call fake.Call) bool {
					return reflect.DeepEqual(call.Locator, originalLocator)
				}) || slices.ContainsFunc(r.rt.CallsOf("Release"), func(call fake.Call) bool {
					return call.Released.Claim == worker.token && reflect.DeepEqual(call.Released.Locator, &originalLocator)
				})
			})
			testwait.Eventually(t, "the original worker's observed state after Backlog", func() bool {
				return probe() == tc.want
			})
			after := readTypedPlan(t, client, r.key)
			if typedPlanSlot(t, after, task).Attempt != start.Run || len(launchesOf(r.rt, worker.token)) != launches {
				t.Fatalf("Backlog changed the original task attempt or launched a replacement: before %+v, after %+v", attempt, after.Attempts)
			}
		})
	}
}

func observeBacklogLaunchConfirmations(t *testing.T, r *tasksRig) func(path, binding, session string) bool {
	t.Helper()
	target, err := url.Parse(r.cfg.DispatchURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	type confirmation struct{ path, binding, session string }
	var mu sync.Mutex
	accepted := map[confirmation]bool{}
	prefix := "/api/v2/issues/" + r.key + "/runs/"
	proxy.Transport = roundtrip.Func(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPut || !strings.HasPrefix(req.URL.Path, prefix) ||
			req.URL.Query().Get("report_write_route") != "reports" {
			return http.DefaultTransport.RoundTrip(req)
		}
		body, err := io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			return nil, err
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		var launch struct {
			BindingID string `json:"binding_id"`
			Session   string `json:"session"`
		}
		if err := json.Unmarshal(body, &launch); err != nil {
			return nil, err
		}
		res, err := http.DefaultTransport.RoundTrip(req)
		if err == nil && res.StatusCode == http.StatusOK {
			mu.Lock()
			accepted[confirmation{req.URL.Path, launch.BindingID, launch.Session}] = true
			mu.Unlock()
		}
		return res, err
	})
	front := httptest.NewServer(proxy)
	t.Cleanup(front.Close)
	r.dispatch.acceptProofsAt(front.URL)
	r.cfg.DispatchURL = front.URL
	return func(path, binding, session string) bool {
		mu.Lock()
		defer mu.Unlock()
		return accepted[confirmation{path, binding, session}]
	}
}
