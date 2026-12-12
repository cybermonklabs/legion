package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
)

const gatewayClassKey = "legion.dev/gateway-class"

// This case replaces only the runtime factory, with the idle-wake rig's real Sandbox factory.
// It observes production-rendered Sandbox templates and the pods the controller stand-in makes
// from those templates. No pod manifest is assembled by this proof and no invented priority is
// passed to either runtime. Every priority edit below is an ordinary Dispatch HTTP write.
//
// Each issue pod's architect runs the idle-wake rig's real `legion launcher` (idleRigPods), which
// starts the rig's role process. The pacer's turn runs the launch on the turn's own goroutine, and
// a Sandbox launch returns only once the pod's role launcher has taken the start
// (sandbox.Runtime.awaitRoleLauncher), so without a launcher no second turn could come. The role
// process registers with the daemon and then holds before Envoy (idleRigPlan.HoldsBeforeEnvoy):
// this proof's Envoy is the notice listener, and no agent turn is needed to read a template.
func admissionLevelPods(t *testing.T, board *scratchDispatch, broker string, trace *admissionEvidence) {
	r := newAdmissionProject(t, board, broker, 4, trace, nil)
	kube := newIssueSandboxAPI()
	kube.serve(t)
	r.cfg.Runtime = kubernetesConfig(t, kube.url).Runtime
	k := r.cfg.Runtime.Kubernetes
	k.Scheduling.PriorityClass = "legion"
	pool := r.st.Pool()
	k.SessionStore = ompsessions.Store{Kind: ompsessions.StoreCloudSQLIAM, Database: ompsessions.Database{
		Instance: "fixture:us-central1:sessions", Name: idleRigDatabase(t, pool), User: idleRigUser(t, pool)}}
	r.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = 6, 1
	// The launchers' session proxies reach this database with the login the rig's other launchers
	// use, and the role stand-in records its session there as Oh My Pi does (idleRigAgents.registered).
	idleRigSessionPassword(t, pool)
	if _, err := pool.Exec(t.Context(), idleRigSessionTable()); err != nil {
		t.Fatalf("make the session table the launchers look a resume up in: %v", err)
	}
	clock := newWaveClock()
	// Reuse the existing option builder, credentials, tools, launcher resolver and pod launchers.
	pods := &idleWakeRig{t: t, cfg: r.cfg, project: r.project, logs: &syncBuffer{}, built: &built{},
		kube: kube, agents: newIdleRigAgents(t, pool)}
	pods.pods = newIdleRigPods(t, func(string, string) (string, bool, bool) { return pods.address(), false, true },
		k.SessionStore.Database, func(context.Context, sessionproxy.Signer) (sessionproxy.Dialer, error) {
			return idleRigDialer{address: idleRigHostPort(t, pool)}, nil
		})
	// The role stand-in names its pod by LEGION_ISSUE, the root issue the Sandbox runtime gives
	// it, so each launcher's private directory and plan are filed under that issue's key.
	var podMu sync.Mutex
	issueOfPod := map[string]string{}
	launches := func(issue scratchIssue) string {
		pod := sandbox.SandboxName(r.tokenOf(issue.Key, claim.RoleArchitect))
		pods.agents.setPlan(issue.Key, string(claim.RoleArchitect), idleRigPlan{HoldsBeforeEnvoy: true})
		podMu.Lock()
		issueOfPod[pod] = issue.Key
		podMu.Unlock()
		return pod
	}
	kube.onPodReady = func(pod, uid string, roles map[string]string) {
		podMu.Lock()
		key, filed := issueOfPod[pod]
		podMu.Unlock()
		token, architect := roles[string(claim.RoleArchitect)]
		if !filed || !architect {
			return
		}
		pods.pods.podReady(pod, uid, map[string]string{string(claim.RoleArchitect): token},
			func(role, dir string, _ *idleRigPodProcesses) { pods.agents.setPrivate(key, role, dir) })
	}
	kube.onPodGone = pods.pods.podGone
	kube.onSecret = pods.pods.project
	kube.run(t)
	baseTune := r.tune
	r.tune = func(o *overrides) {
		baseTune(o)
		o.runtime, o.clock = pods.newRuntime, clock
	}
	readSandboxPod := func(name string) (corev1.PodTemplateSpec, corev1.Pod, map[string]any) {
		seen, found := kube.controllerSandboxPodOf(name)
		if !found || seen.pod.Name == "" {
			t.Fatalf("no actual rendered pod %s", name)
		}
		// Keep the actual Sandbox template too: pod annotations are the controller's concern,
		// whereas scheduling metadata is first written by the runtime on this template.
		kube.mu.Lock()
		object := kubeClone(kube.objects["sandboxes"][name])
		kube.mu.Unlock()
		templateBytes, err := json.Marshal(object["spec"].(map[string]any)["podTemplate"])
		if err != nil {
			t.Fatal(err)
		}
		var template corev1.PodTemplateSpec
		if err := json.Unmarshal(templateBytes, &template); err != nil {
			t.Fatal(err)
		}
		return template, seen.pod, object
	}
	type gatewayClassMark struct {
		present bool
		value   string
	}
	gatewayClassesOf := func(template corev1.PodTemplateSpec, pod corev1.Pod) [4]gatewayClassMark {
		var marks [4]gatewayClassMark
		for i, metadata := range []map[string]string{template.Labels, pod.Labels, template.Annotations, pod.Annotations} {
			marks[i].value, marks[i].present = metadata[gatewayClassKey]
		}
		return marks
	}
	metadataNames := [...]string{"Sandbox template labels", "rendered pod labels", "Sandbox template annotations", "rendered pod annotations"}
	r.bootProof()
	defer r.d.stop()
	controller := sandbox.SandboxName(claim.ControllerToken(r.project))
	admissionWait(t, "the real controller Sandbox", func() bool { return kube.pod(controller) })
	controllerTemplate, controllerPod, _ := readSandboxPod(controller)
	controllerMarks := gatewayClassesOf(controllerTemplate, controllerPod)

	// Controllers are unpaced. Exhaust the ordinary burst with a real P3 issue before
	// queueing the three contenders, so none can launch before their FIFO order is read.
	warmup := r.file("First ordinary burst consumer", "")
	r.patch(warmup.Key, map[string]any{"priority": 3})
	warmupPod := launches(warmup)
	r.todo(warmup)
	admissionWait(t, "the ordinary burst consumer's rendered pod", func() bool { return kube.pod(warmupPod) })
	admissionWait(t, "the ordinary burst consumer's architect launcher and role process", func() bool {
		return pods.pods.starts(warmupPod) == 1 && pods.agents.role(warmup.Key, string(claim.RoleArchitect)).Registered > 0
	})
	warmupTemplate, renderedWarmup, _ := readSandboxPod(warmupPod)
	issueMarks := gatewayClassesOf(warmupTemplate, renderedWarmup)

	older, lower, urgent := r.file("Older ordinary wake", ""), r.file("Lower level queued wake", ""), r.file("Urgent classification queued wake", "")
	r.patch(older.Key, map[string]any{"priority": 3})
	r.patch(lower.Key, map[string]any{"priority": 3})
	r.patch(urgent.Key, map[string]any{"priority": 0})
	for _, issue := range []scratchIssue{older, lower, urgent} {
		launches(issue)
		r.todo(issue)
		token := r.tokenOf(issue.Key, claim.RoleArchitect)
		admissionWait(t, "ordinary paced launch of "+issue.Key, func() bool {
			return slices.ContainsFunc(r.d.state().WakesWaiting, func(w api.WakeWaiting) bool { return w.Claim == token })
		})
	}
	state := r.d.state()
	for key, want := range map[string]int{older.Key: 3, lower.Key: 3, urgent.Key: 0} {
		p := state.Issues[key].Priority
		if p == nil || record.Priority(*p).Level() == nil || *record.Priority(*p).Level() != want {
			t.Fatalf("Dispatch priority of %s did not reach the daemon: %+v, want P%d", key, p, want)
		}
	}
	trace.put("dispatch-level-wakes", state)
	// The clock is held while every request joins. Move it on one armed event at a time
	// (waveClock.advanceUntil) and stop at the first new Sandbox: the pacer's turn runs its launch
	// inside the turn, so each step ends after exactly one released wake, whichever other timer of
	// the daemon fell due before it. A P0 First-queue jump fails at the assertion below.
	for _, issue := range []scratchIssue{older, lower, urgent} {
		before := admissionSandboxCreations(kube)
		clock.advanceUntil(func() bool { return len(admissionSandboxCreations(kube)) > len(before) })
		if len(admissionSandboxCreations(kube)) == len(before) {
			t.Fatalf("the ordinary wake queue released no launch of %s: no armed timer is left; creations %v", issue.Key, before)
		}
		after := admissionSandboxCreations(kube)
		want := sandbox.SandboxName(r.tokenOf(issue.Key, claim.RoleArchitect))
		if after[len(before)] != want {
			t.Fatalf("level-weighted wake jump: next actual Sandbox %s, want FIFO %s; creations %v", after[len(before)], want, after)
		}
		admissionWait(t, "the controller's pod for "+issue.Key, func() bool { return kube.pod(want) })
		admissionWait(t, "the actual architect launcher and role process of "+issue.Key, func() bool {
			return pods.pods.starts(want) == 1 && pods.agents.role(issue.Key, string(claim.RoleArchitect)).Registered > 0
		})
		trace.put("pod-role-registered", map[string]any{"issue": issue.Key, "sandbox": want,
			"registered": pods.agents.role(issue.Key, string(claim.RoleArchitect)).Registered})
	}

	for _, name := range admissionSandboxCreations(kube) {
		template, pod, object := readSandboxPod(name)
		if pod.Spec.PriorityClassName != "legion" || pod.Spec.Priority != nil {
			t.Fatalf("priority-only pod exception: %s has class %q, priority %v; want the configured class legion and no numeric override", name, pod.Spec.PriorityClassName, pod.Spec.Priority)
		}
		for key, value := range pod.Labels {
			if strings.Contains(strings.ToLower(key+"="+value), "priority") || value == "p0" || value == "P0" {
				t.Fatalf("priority-bearing pod metadata: %s %s=%s", name, key, value)
			}
		}
		marks := gatewayClassesOf(template, pod)
		if name == controller {
			for i, mark := range marks {
				if mark != controllerMarks[i] {
					t.Fatalf("controller gateway-class mismatch on %s: %s is %+v, want its own captured mark %+v", metadataNames[i], gatewayClassKey, mark, controllerMarks[i])
				}
			}
		} else {
			if marks[0] != marks[1] {
				t.Fatalf("issue gateway-class mismatch: %s has %s in Sandbox template labels %+v, rendered pod labels %+v", name, gatewayClassKey, marks[0], marks[1])
			}
			for i, mark := range marks {
				if mark != issueMarks[i] {
					t.Fatalf("P0-vs-P3 gateway-class mismatch: %s has %s on %s %+v, want P3 issue baseline %+v from %s", name, gatewayClassKey, metadataNames[i], mark, issueMarks[i], warmupPod)
				}
			}
		}
		for _, metadata := range []map[string]string{template.Labels, template.Annotations} {
			for key, value := range metadata {
				if strings.Contains(strings.ToLower(key), "priority") || strings.EqualFold(value, "p0") {
					t.Fatalf("priority-bearing Sandbox template metadata: %s %s=%s", name, key, value)
				}
			}
		}
		trace.put("sandbox-rendered", map[string]any{"name": name, "sandbox": object, "pod": pod})
	}
	trace.put("ordinary-wake-order", admissionSandboxCreations(kube))
	fmt.Println("   real Dispatch P3/P0 edits reached ordinary FIFO launches and production Sandbox-rendered pods; controller class retained")
}

func admissionSandboxCreations(kube *issueSandboxAPI) []string {
	kube.mu.Lock()
	defer kube.mu.Unlock()
	return slices.Clone(kube.created)
}
