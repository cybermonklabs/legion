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
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheFormerStopLeavesTheSelectedDispatchTaskUnchangedBeforeLaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		task     string
		requests int
	}{
		{name: "unknown task", task: "obsolete", requests: 1},
		{name: "selected task", task: "document", requests: 1},
		{name: "replay of the selected task", task: "document", requests: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, client, before, selected := selectedDispatchTaskBeforeLaunch(t)
			worker := r.worker(claim.RoleArchitect)
			architect, found, err := r.st.ReadClaim(t.Context(), worker.token)
			if err != nil || !found || architect.Locator == nil {
				t.Fatalf("read the original architect claim: %+v, found %t, error %v", architect, found, err)
			}
			custody, err := r.st.TaskLaunches(t.Context(), r.key, selected.Key)
			if err != nil || len(custody) != 0 {
				t.Fatalf("launch custody before the former Stop = %+v, %v, want no launch", custody, err)
			}
			issue := readIssue(t, r.st.Pool(), r.key)
			if issue == nil || issue.StoppedBy != "" {
				t.Fatalf("the issue before the former Stop = %+v, want an unstopped issue", issue)
			}
			request := api.TaskStopRequest{GrantID: worker.grant(), Issue: r.key, Task: tc.task}
			for n := 1; n <= tc.requests; n++ {
				status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/stop", request, false)
				var refusal api.Failure
				if err := json.Unmarshal(body, &refusal); err != nil || status != http.StatusGone || refusal.Code != "ROUTE_REMOVED" {
					t.Errorf("stop of %s, request %d = %d %s, %v, want 410 ROUTE_REMOVED", tc.task, n, status, body, err)
				}
				after := readTypedPlan(t, client, r.key)
				if !reflect.DeepEqual(before, after) {
					t.Fatalf("stop of %s, request %d changed the Dispatch workflow: before %+v, after %+v", tc.task, n, before, after)
				}
				if got, err := r.st.TaskLaunches(t.Context(), r.key, selected.Key); err != nil || !reflect.DeepEqual(custody, got) {
					t.Fatalf("stop of %s, request %d changed launch custody from %+v to %+v, error %v", tc.task, n, custody, got, err)
				}
				if got, found, err := r.st.ReadClaim(t.Context(), worker.token); err != nil || !found ||
					got.Session != architect.Session || got.Generation != architect.Generation ||
					got.StoppedStartRow != architect.StoppedStartRow || !reflect.DeepEqual(got.Locator, architect.Locator) {
					t.Fatalf("stop of %s, request %d changed the architect claim: before %+v, after %+v, found %t, error %v",
						tc.task, n, architect, got, found, err)
				}
				if got := readIssue(t, r.st.Pool(), r.key); got == nil || got.Generation != issue.Generation ||
					got.StoppedBy != issue.StoppedBy || got.StopSeq != issue.StopSeq {
					t.Fatalf("stop of %s, request %d changed the local stop or generation: before %+v, after %+v", tc.task, n, issue, got)
				}
			}
		})
	}

	t.Run("a Dispatch Backlog move holds the selected task before launch", func(t *testing.T) {
		r, client, before, selected := selectedDispatchTaskBeforeLaunch(t)
		backlogSelectedDispatchTask(t, r, client, before, selected)
	})

	t.Run("a Dispatch Todo move releases the selected task for its first launch", func(t *testing.T) {
		r, client, before, original := selectedDispatchTaskBeforeLaunch(t)
		backlog := backlogSelectedDispatchTask(t, r, client, before, original)
		todo := moveSelectedTaskIssue(t, r, client, "todo", backlog)
		testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the committed Todo release to clear the daemon's Backlog stop", func() bool {
			issue := readIssue(t, r.st.Pool(), r.key)
			return issue != nil && issue.StoppedBy == "" && issue.LastDispatchSeq >= todo
		})
		if issue := readIssue(t, r.st.Pool(), r.key); issue.ReadmittedSeq != todo || issue.ReadmittedGeneration != issue.Generation {
			t.Fatalf("after the person's Todo at revision %d the daemon records %s re-admitted in generation %d at %d, at generation %d; want the generation that Todo opened",
				todo, r.key, issue.ReadmittedGeneration, issue.ReadmittedSeq, issue.Generation)
		}
		worker, start := takeTypedPlanTask(r, original.ID)
		after := readTypedPlan(t, client, r.key)
		selected := typedPlanSlot(t, after, original.ID)
		attempt, found := taskAttemptOf(after, start.Run)
		_, agent, named := worker.token.Cut()
		confirmed := named && slices.ContainsFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
			return launch.Number == start.Launch && launch.Session == worker.session && launch.Agent == string(agent)
		})
		launches := selectedTaskImplementerLaunches(r)
		if after.Revision < todo || !sameSelectedTaskPlan(before.Plan, after.Plan) ||
			selected.Key != original.Key || selected.Attempt != start.Run || selected.ClosedAt != nil ||
			!found || attempt.TaskKey != original.Key || start.Launch != 1 || !confirmed || len(launches) != 1 || launches[0].Spec.Claim != worker.token {
			t.Fatalf("after the person's Todo at revision %d, Dispatch names task %+v and attempt %+v, with brief %+v and launches %+v; want the original task %s to get one first launch",
				todo, selected, attempt, start, launches, original.Key)
		}
	})
}

func selectedDispatchTaskBeforeLaunch(t *testing.T) (*tasksRig, *dispatch.HTTPClient, dispatch.WorkflowSnapshot, dispatch.WorkflowTaskSlot) {
	t.Helper()
	r, client := newTypedPlanRig(t)
	artifact := r.document("plan.md", ":::plan_task{#document role=\"implementer\" merges=\"false\"}\nDocument the widget.\n:::\n")
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the typed plan = %d %s, want 200", status, body)
	}
	before := readTypedPlan(t, client, r.key)
	tasks := slices.DeleteFunc(slices.Clone(before.Tasks), func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.Cancelled
	})
	if before.Plan == nil || before.Plan.ArtifactID == nil || *before.Plan.ArtifactID != artifact ||
		before.Plan.Version == nil || *before.Plan.Version != 1 || len(tasks) != 1 ||
		tasks[0].ID != "document" || tasks[0].Attempt != "" || tasks[0].ClosedAt != nil {
		t.Fatalf("the selected workflow = %+v, want the document task selected with no attempt", before)
	}
	return r, client, before, tasks[0]
}

func moveSelectedTaskIssue(t *testing.T, r *tasksRig, client *dispatch.HTTPClient, status string, after int64) int64 {
	t.Helper()
	var move createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]string{"status": status}, http.StatusOK, &move)
	if move.Key != r.key || move.LastSeq <= after {
		t.Fatalf("the Dispatch move to %s = %+v, want a new revision of %s after %d", status, move, r.key, after)
	}
	events, err := client.EventsAfter(t.Context(), r.key, after)
	if err != nil {
		t.Fatalf("read %s's Dispatch events after revision %d: %v", r.key, after, err)
	}
	change, err := intake.NewestStatusChangeUpTo(events, move.LastSeq)
	if err != nil || change == nil || change.Status != status || change.Person() == "" {
		t.Fatalf("the Dispatch status event through revision %d = %+v, %v, want a person's move to %s", move.LastSeq, change, err, status)
	}
	return change.Seq
}

func backlogSelectedDispatchTask(t *testing.T, r *tasksRig, client *dispatch.HTTPClient, before dispatch.WorkflowSnapshot, selected dispatch.WorkflowTaskSlot) int64 {
	t.Helper()
	architect := r.worker(claim.RoleArchitect)
	architectStarts := len(launchesOf(r.rt, architect.token))
	move := moveSelectedTaskIssue(t, r, client, "backlog", before.Revision)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the committed Backlog stop to reach the daemon", func() bool {
		issue := readIssue(t, r.st.Pool(), r.key)
		return issue != nil && issue.DispatchStatus == "backlog" && issue.StoppedBy == r.key && issue.LastDispatchSeq >= move
	})
	if issue := readIssue(t, r.st.Pool(), r.key); issue.StopSeq != move {
		t.Fatalf("the daemon records the Backlog stop of %s at revision %d, want the person's Backlog event at %d", r.key, issue.StopSeq, move)
	}
	approveTypedPlan(r)
	stopped := readTypedPlan(t, client, r.key)
	slot := typedPlanSlot(t, stopped, selected.ID)
	if stopped.Status != "backlog" || stopped.Revision < move || !stopped.Approval.Approved ||
		!sameSelectedTaskPlan(before.Plan, stopped.Plan) || slot.Key != selected.Key ||
		slot.Attempt != "" || slot.LaunchReady || slot.Cancelled || slot.ClosedAt != nil || slot.ReleaseID != selected.ReleaseID ||
		slices.ContainsFunc(stopped.Attempts, func(attempt dispatch.WorkflowAttempt) bool { return attempt.TaskKey == slot.Key }) {
		t.Fatalf("the selected task at Dispatch revision %d is %+v (status %s, approval %+v), want unstarted and retained on the original approved plan: %+v",
			stopped.Revision, slot, stopped.Status, stopped.Approval, stopped.Plan)
	}
	testwait.Eventually(t, "Backlog to stop the original architect", func() bool {
		return r.d.claim(architect.token).Locator == nil
	})
	if launches := selectedTaskImplementerLaunches(r); len(launches) != 0 {
		t.Fatalf("the selected task launched while Backlog held it: %+v", launches)
	}
	if starts := launchesOf(r.rt, architect.token); len(starts) != architectStarts {
		t.Fatalf("while Backlog held the issue, the architect had %d launch calls, want the original %d: %+v", len(starts), architectStarts, starts)
	}
	architect.closeConn()
	r.ended[architect.token] = true
	return stopped.Revision
}

func sameSelectedTaskPlan(before, after *dispatch.WorkflowPlan) bool {
	return after != nil && after.ID == before.ID && after.Generation == before.Generation &&
		reflect.DeepEqual(after.ArtifactID, before.ArtifactID) && reflect.DeepEqual(after.Version, before.Version)
}

func selectedTaskImplementerLaunches(r *tasksRig) []fake.Call {
	return slices.DeleteFunc(r.rt.Calls(), func(call fake.Call) bool {
		return (call.Method != "Spawn" && call.Method != "Resume") || call.Spec.Issue != r.key || call.Spec.Role != claim.RoleImplementer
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
