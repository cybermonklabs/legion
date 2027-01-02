package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const startupIssue = "LEGION-485"

func startupSandbox(name, issue, uid string, slots int) map[string]any {
	obj := issueSandbox(name, uid, issue, issue)
	command := []any{"legion", "role-launcher", "--role", "architect"}
	for i := 1; i < slots; i++ {
		command = append(command, "--role", fmt.Sprintf("old-%d", i))
	}
	obj["spec"].(map[string]any)["podTemplate"] = map[string]any{
		"metadata": map[string]any{"labels": obj["metadata"].(map[string]any)["labels"]},
		"spec": map[string]any{
			"initContainers": []any{map[string]any{
				"name": "workspace-init", "image": "example.com/worker:1",
				"command": []any{"legion", "workspace-init", "--repo", podUpdateRepo, "--issue", issue, "--default-branch", "main"},
			}},
			"containers": []any{map[string]any{
				"name": runtime.IssuePodContainer, "image": "example.com/worker:1", "command": command,
			}},
		},
	}
	return obj
}

func recordStartupFailure(t *testing.T, rig *podUpdateRig, token claim.Token, waitedIn string) {
	t.Helper()
	w := podUpdateWorkflow(rig.pool, rig.records, rig.clock, rig.log)
	w.limits.LaunchFailures = 2
	err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.recordPodFailure(ctx, tx, runtime.PodFailure{
			Issue: startupIssue, Claim: token, WaitedIn: waitedIn, PodUID: podUpdatePreviousPod, At: rig.clock.Now(),
		})
	})
	if err != nil {
		t.Fatal(err)
	}
}

func failedStartup(t *testing.T, rig *podUpdateRig, waitedIn, registered string) (*issueSandboxAPI, claim.Token) {
	t.Helper()
	token := mustClaimToken(t, startupIssue, claim.RoleArchitect)
	seedWorkflowTreeIn(t, rig.st, podUpdateProject, record.Issue{
		Key: startupIssue, Tree: startupIssue, Project: "LEGION", Title: "Revised plan", Repo: podUpdateRepo, DefaultBranch: "main",
		GitHubRepo: podUpdateRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U",
	}, supervise.Claim{Token: token, Project: podUpdateProject, Issue: startupIssue, Tree: startupIssue,
		Role: claim.RoleArchitect, State: supervise.StateQueued, Generation: 1, PodSessionRegistered: registered})
	_, unpin, found, err := rig.sup.MachineOf(rig.ctx, token)
	if err != nil || !found {
		t.Fatalf("load queued claim: found=%t err=%v", found, err)
	}
	t.Cleanup(unpin)
	recordStartupFailure(t, rig, token, waitedIn)
	name := sandbox.SandboxName(token)
	cluster := scopedReviewPodAPI(t, startupSandbox(name, startupIssue, "failed-sandbox", 47), podUpdatePreviousPod, "")
	pod := kubeClone(cluster.objects["pods"][name])
	pod["status"] = map[string]any{"phase": "Running", "containerStatuses": []any{map[string]any{
		"name": runtime.IssuePodContainer, "ready": false, "restartCount": 46,
		"state":     map[string]any{"waiting": map[string]any{"reason": "CrashLoopBackOff"}},
		"lastState": map[string]any{"terminated": map[string]any{"reason": "StartError", "exitCode": 128, "message": "too many files"}},
	}}}
	cluster.putLocked("pods", name, pod)
	return cluster, token
}

func openStartupRound(t *testing.T, rig *podUpdateRig, cluster *issueSandboxAPI, evict func(http.ResponseWriter, string) bool) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if pod, ok := kubeEviction(r.URL.Path); ok && evict != nil && evict(w, pod) {
			return
		}
		cluster.ServeHTTP(w, r)
		if r.Method == http.MethodPatch {
			cluster.reconcile()
		}
	}))
	t.Cleanup(server.Close)
	actual, err := sandbox.New(t.Context(), sandboxRESTConfig(server.URL), issueSandboxOptions(t, rig.st, rig.log))
	if err != nil {
		t.Fatal(err)
	}
	rig.s.runtime = actual
	stop := cluster.loop(t, cluster.reconcile)
	repo := ghrepo.MustParse(podUpdateRepo)
	if err := actual.EnsureRepositoryCache(rig.ctx, repo); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "ready repository cache", func() bool {
		return actual.CheckIssueRepositoryCache(rig.ctx, startupIssue, repo) == nil
	})
	stop()
	route := newPodUpdateRoute(t, rig.s, rig.sup, rig.log)
	status, body := route.ask(startupIssue)
	var answer api.PodUpdateResponse
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || !answer.Opened || answer.Round != supervise.PodRound(podUpdatePreviousPod) {
		t.Fatalf("controller must open a round over the recorded failed UID, got %d %s", status, body)
	}
}

func TestControllerReplacesOnlyTheRecordedPodThatFailedBeforeRegistration(t *testing.T) {
	rig, _ := aWorkerWithItsLaunchedTask(t)
	worker := claim.RoleImplementer
	first := rig.latest()
	rig.handle(worker, supervise.StreamTurnStart{Claim: first.Claim, DeliveryID: first.BindingID})
	rig.awaitClaim(worker, "the other issue to begin its task", func(c supervise.Claim) bool {
		return c.Pending != nil && c.Pending.Begun()
	})
	cluster, token := failedStartup(t, rig.podUpdateRig, podUpdatePreviousPod, "")
	other := sandbox.SandboxName(first.Claim)
	second := startupSandbox(other, podUpdateIssue, "working-sandbox", 1)
	cluster.objects["sandboxes"][other] = second
	cluster.createPodLocked(other, second)
	pod := kubeClone(cluster.objects["pods"][other])
	pod["metadata"].(map[string]any)["uid"] = podUpdatePod
	cluster.putLocked("pods", other, pod)
	planned := map[claim.Agent]claim.Role{}
	for i := len(claim.Roles); i < 30; i++ {
		planned[claim.Agent(fmt.Sprintf("revised-%d", i))] = claim.RoleImplementer
	}
	rig.st.ExpectPlanAgents(startupIssue, planned)
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	openStartupRound(t, rig.podUpdateRig, cluster, nil)
	newPodUpdateRoute(t, rig.s, rig.sup, rig.log).refused(podUpdateIssue, http.StatusConflict, "POD_UPDATE_LIMITED")
	rig.tick()
	if rounds := rig.s.podUpdateRoundsView(); !slices.Equal(rounds.InRound, []string{startupIssue}) {
		t.Fatalf("the failed startup must hold one round: %+v", rounds)
	}
	untouched, found := cluster.controllerSandboxPodOf(other)
	c := rig.claimOf(worker)
	latest := rig.latest()
	if !found || untouched.uid != podUpdatePod || podOf(c.Locator) != untouched.uid || c.Locator.Sandbox.Name != other ||
		c.Pending == nil || !c.Pending.Begun() || c.Pending.ID != first.BindingID || c.UpdateRound != "" ||
		latest.Launch != first.Launch || latest.BindingID != first.BindingID || latest.EndedAt != nil {
		t.Fatalf("the other issue lost its pod or unfinished task: found=%t uid=%q claim=%+v", found, untouched.uid, c)
	}
	seen, found := cluster.controllerSandboxPodOf(sandbox.SandboxName(token))
	if !found || seen.uid == podUpdatePreviousPod || len(seen.pod.Spec.Containers) != 1 {
		t.Fatalf("the other pod %s kept its unfinished task, but the failed pod was not replaced: found=%t uid=%q logs=%s", untouched.uid, found, seen.uid, rig.logs.String())
	}
	args := seen.pod.Spec.Containers[0].Command
	roles := 0
	for _, arg := range args {
		if arg == "--role" {
			roles++
		}
	}
	if roles != 30 || !slices.Contains(args, "revised-29") || slices.Contains(args, "old-46") {
		t.Fatalf("successor did not use the revised plan: %q", args)
	}
	cluster.requireServed(t)
}

func TestControllerNeedsRecordedStartupFailureOnTheCurrentPod(t *testing.T) {
	for _, tc := range []struct {
		name, waitedIn, registered string
		recovered, foreign, issued bool
	}{
		{name: "no UID was waited in"},
		{name: "same name new UID", waitedIn: podUpdatePod},
		{name: "launcher is merely disconnected", waitedIn: podUpdatePreviousPod, recovered: true},
		{name: "different issue", waitedIn: podUpdatePreviousPod, foreign: true},
		{name: "unlocated issued start", waitedIn: podUpdatePreviousPod, issued: true},
		{name: "registered in this pod", waitedIn: podUpdatePreviousPod, registered: runtime.SandboxIncarnation(podUpdatePreviousPod, 1)},
		{name: "prepared scope", waitedIn: podUpdatePreviousPod},
		{name: "different unresolved pod", waitedIn: podUpdatePreviousPod},
		{name: "unlocated reservation", waitedIn: podUpdatePreviousPod},
		{name: "non-startup exit", waitedIn: podUpdatePreviousPod},
		{name: "different exit code", waitedIn: podUpdatePreviousPod},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPodUpdateRig(t)
			cluster, token := failedStartup(t, rig, tc.waitedIn, tc.registered)
			name := sandbox.SandboxName(token)
			if tc.recovered {
				pod := cluster.objects["pods"][name]
				pod["status"] = sandboxPodStatus(pod["spec"].(map[string]any))
			}
			if tc.foreign {
				meta := cluster.objects["sandboxes"][name]["metadata"].(map[string]any)
				meta["labels"].(map[string]any)["legion.dev/issue"] = podUpdateIssue
			}
			switch tc.name {
			case "prepared scope", "different unresolved pod", "unlocated reservation":
				scope := runtime.ExecutionScope{Claim: token, Generation: 1, Project: podUpdateProject, Issue: startupIssue, Tree: startupIssue}
				if tc.name != "unlocated reservation" {
					uid := podUpdatePreviousPod
					if tc.name == "different unresolved pod" {
						uid = podUpdatePod
					}
					scope.Locator = podUpdateLocator(token, startupIssue, uid)
					scope.StartBinding = "prepared"
				}
				if err := rig.st.OpenExecutionScope(rig.ctx, scope); err != nil {
					t.Fatal(err)
				}
			case "non-startup exit", "different exit code":
				status := cluster.objects["pods"][name]["status"].(map[string]any)["containerStatuses"].([]any)[0].(map[string]any)
				last := status["lastState"].(map[string]any)["terminated"].(map[string]any)
				if tc.name == "non-startup exit" {
					last["reason"] = "Error"
				} else {
					last["exitCode"] = 1
				}
			}
			if tc.issued {
				if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
					scope := runtime.ExecutionScope{Claim: token, Generation: 1, Project: podUpdateProject, Issue: startupIssue, Tree: startupIssue, StartBinding: "unresolved"}
					if err := store.OpenExecutionScope(ctx, tx, scope); err != nil {
						return err
					}
					issued, err := store.MarkExecutionScopeIssued(ctx, tx, token, 1, scope.StartBinding)
					if err == nil && !issued {
						return fmt.Errorf("the start permit was not consumed")
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			rig.s.runtime = issueSandboxRuntime(t, cluster, rig.st)
			newPodUpdateRoute(t, rig.s, rig.sup, rig.log).refused(startupIssue, http.StatusNotFound, "NO_POD")
			rig.tick()
			current, found := cluster.controllerSandboxPodOf(name)
			if !found || current.uid != podUpdatePreviousPod {
				t.Fatalf("a refused request displaced the pod: found=%t uid=%q", found, current.uid)
			}
		})
	}
}

func TestStartupReplacementNeedsAnAvailableRound(t *testing.T) {
	worker := readyWorker(claim.RoleImplementer)
	worker.round, worker.reasons = podUpdateRound, requestedPodUpdateReasons
	rig := newPodUpdateRig(t, worker)
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	cluster, _ := failedStartup(t, rig, podUpdatePreviousPod, "")
	rig.s.runtime = issueSandboxRuntime(t, cluster, rig.st)
	newPodUpdateRoute(t, rig.s, rig.sup, rig.log).refused(startupIssue, http.StatusConflict, "POD_UPDATE_LIMITED")
}

func TestStartupReplacementRechecksThePodAndHonorsEvictionRefusal(t *testing.T) {
	for _, scenario := range []string{
		"refused", "successor", "container recovered", "stop requested",
		"scope bound after opening", "pause after opening", "admission changed after opening",
	} {
		t.Run(scenario, func(t *testing.T) {
			rig := newPodUpdateRig(t)
			cluster, token := failedStartup(t, rig, podUpdatePreviousPod, "")
			name := sandbox.SandboxName(token)
			var evictions atomic.Int32
			openStartupRound(t, rig, cluster, func(w http.ResponseWriter, target string) bool {
				evictions.Add(1)
				if target != name {
					t.Errorf("eviction targeted %q instead of %q", target, name)
				}
				if scenario == "successor" {
					cluster.mu.Lock()
					next := kubeClone(cluster.objects["pods"][name])
					next["metadata"].(map[string]any)["uid"] = podUpdateReplacementPod
					next["status"] = sandboxPodStatus(next["spec"].(map[string]any))
					cluster.putLocked("pods", name, next)
					cluster.mu.Unlock()
					return false
				}
				kubeStatus(w, http.StatusTooManyRequests, metav1.StatusReasonTooManyRequests)
				return true
			})
			wantUID, wantRequests := podUpdatePreviousPod, int32(1)
			switch scenario {
			case "successor":
				wantUID = podUpdateReplacementPod
			case "container recovered":
				wantRequests = 0
				cluster.mu.Lock()
				pod := kubeClone(cluster.objects["pods"][name])
				pod["status"] = sandboxPodStatus(pod["spec"].(map[string]any))
				cluster.putLocked("pods", name, pod)
				cluster.mu.Unlock()
			case "admission changed after opening":
				wantRequests = 0
				setPodUpdateCodexIssues(t, rig.s, startupIssue)
			case "pause after opening":
				wantRequests = 0
				rig.sup.deps.Paused = func() (int64, bool) { return 1, true }
			case "scope bound after opening":
				wantRequests = 0
				if err := rig.st.OpenExecutionScope(rig.ctx, runtime.ExecutionScope{
					Claim: token, Generation: 1, Project: podUpdateProject, Issue: startupIssue, Tree: startupIssue,
					Locator: podUpdateLocator(token, startupIssue, podUpdatePreviousPod), StartBinding: "prepared",
				}); err != nil {
					t.Fatal(err)
				}
			case "stop requested":
				wantRequests = 0
				if err := rig.st.RequestExecutionScopeStop(rig.ctx, runtime.ExecutionScope{
					Claim: token, Generation: 1, Project: podUpdateProject, Issue: startupIssue, Tree: startupIssue,
				}); err != nil {
					t.Fatal(err)
				}
			}
			rig.tick()
			current, found := cluster.controllerSandboxPodOf(name)
			if !found || current.uid != wantUID || evictions.Load() != wantRequests {
				t.Fatalf("found=%t pod=%q evictions=%d, want %q and %d: %s", found, current.uid, evictions.Load(), wantUID, wantRequests, rig.logs.String())
			}
			cluster.requireServed(t)
		})
	}
}

func TestStartupReplacementStaysPendingWhileTheClusterIsFull(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t)
	cluster, token := failedStartup(t, rig, podUpdatePreviousPod, "")
	rig.tokens[claim.RoleArchitect] = token
	capacityPod, _ := seedCapacitySandbox(t, cluster, podUpdateIssue)
	openStartupRound(t, rig, cluster, nil)
	pods := rig.s.runtime.(*sandbox.Runtime)
	setCapacityWait(t, cluster, pods, capacityPod, true)

	sweepCapacityRound(rig)
	m, _ := rig.sup.Machine(token)
	requests, err := rig.st.PodUpdateRoomRequests(rig.ctx, podUpdateProject)
	if err != nil || !slices.Equal(requests[startupIssue], []string{podUpdatePreviousPod}) || m.Claim().UpdateRound != "" {
		t.Errorf("after capacity withdrawal: requests %v, round %q, error %v; want the startup replacement pending without a round",
			requests, m.Claim().UpdateRound, err)
	}
	name := sandbox.SandboxName(token)
	if got := cluster.podUIDOf(name); got != podUpdatePreviousPod {
		t.Fatalf("while the cluster is full the original startup pod was displaced: %s", got)
	}

	setCapacityWait(t, cluster, pods, capacityPod, false)
	sweepCapacityRound(rig)
	if got := m.Claim(); got.UpdateReasons != startupPodUpdateReasons || got.UpdateWireRound() != supervise.PodRoundAfter(podUpdatePreviousPod, 1) {
		t.Errorf("after capacity returned: round %q, reasons %q; want a new round for the startup replacement",
			got.UpdateWireRound(), got.UpdateReasons)
	}
	rig.tick()
	if got := cluster.podUIDOf(name); got == "" || got == podUpdatePreviousPod {
		t.Fatalf("after capacity returned the startup pod was not replaced: %s", got)
	}
}

func TestRecoveredStartupPodReleasesTheUpdateSlot(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t)
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	cluster, token := failedStartup(t, rig, podUpdatePreviousPod, "")
	rig.tokens[claim.RoleArchitect] = token
	openStartupRound(t, rig, cluster, nil)
	slotHeld := func() bool {
		_, byIssue := rig.sup.podUpdateGroups(rig.sweptClaims())
		sweep := rig.s.readPodUpdateSweep(rig.clock.Now(), byIssue)
		_, _, held := sweep.holds(podUpdateIssue)
		return held
	}
	if !slotHeld() {
		t.Fatal("the open startup round did not take the update slot")
	}

	name := sandbox.SandboxName(token)
	cluster.mu.Lock()
	pod := kubeClone(cluster.objects["pods"][name])
	pod["status"] = sandboxPodStatus(pod["spec"].(map[string]any))
	cluster.putLocked("pods", name, pod)
	cluster.mu.Unlock()
	sweepCapacityRound(rig)
	m, _ := rig.sup.Machine(token)
	if got := cluster.podUIDOf(name); got != podUpdatePreviousPod {
		t.Fatalf("the recovered pod was displaced: %s", got)
	}
	if update := m.Claim().UpdateRound; update != "" {
		t.Errorf("the recovered pod still holds round %q", update)
	}
	if slotHeld() {
		t.Error("the recovered startup still prevents another issue from opening a round")
	}
}
