package daemon

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAClaimRetiredForPromptFailuresInAPodOnAnOlderImageComesBackOnTheDaemonsContract(t *testing.T) {
	t.Parallel()
	pinned := config.PluginsConfig{PiLegion: "9.7.0", PiEnvoy: "9.6.1"}
	rig := newIdleWakeRigWith(t, idleRigOptions{
		configure: func(cfg *config.Config) {
			cfg.Runtime.Kubernetes.Plugins = &pinned
			cfg.ProbeInterval = time.Second
		},
		Clock:       supervise.RealClock{},
		orphanSweep: time.Hour,
	}, nil, "older")
	issue := rig.issue("older")
	token := rig.token(issue)
	defer func() {
		if t.Failed() {
			t.Log(rig.diagnose())
		}
	}()

	var registered api.OperatorClaim
	idleRigEventually(t, "the implementer of "+issue.key+" idle on this daemon's contract, holding nothing but the task launch it took", func() bool {
		registered = rig.api.claim(token)
		return claimHeldIn(registered, supervise.StateIdle, rig.api.stored(token)) && rig.tookItsDelivery()(registered) &&
			registered.PluginContract == api.DaemonAPIVersion()
	})

	older := api.DaemonAPIVersion() - 1
	if !rig.kube.madeByAnOlderDaemon(issue.pod, moveOlderImage) || !rig.kube.recordMakerContract(issue.pod, older) {
		t.Fatalf("the API holds no Sandbox %s with a pod to make an older release's", issue.pod)
	}
	rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{ImageContract: older})
	// Under native custody the claim's work is its task: Dispatch gives the task a new attempt, the daemon delivers
	// its launch to the process on the older image, and the turns that never start retire the process.
	renewed := rig.renewTask(t, issue, "Implement "+issue.key+" once more, on the plan as it stands.")

	var relaunched idleRigRegistration
	idleRigEventually(t, "a process of "+string(token)+" after generation "+strconv.FormatUint(registered.Generation, 10)+" to register", func() bool {
		for _, registration := range rig.agents.role(issue.key, string(issue.role)).Registrations {
			if registration.Generation > registered.Generation {
				relaunched = registration
				return true
			}
		}
		return false
	})
	if retired := rig.logged("supervise: retired after prompt failures", map[string]string{"claim": string(token)}); retired == 0 {
		t.Fatalf("the daemon logged no retirement of %s after prompt failures, so generation %d is no retirement's relaunch",
			token, relaunched.Generation)
	}
	if starts := rig.pods.starts(issue.pod); starts != 1 {
		t.Fatalf("%s's pod was started %d times, want once: the relaunch keeps the pod an older release made", issue.key, starts)
	}
	if relaunched.Contract != api.DaemonAPIVersion() {
		t.Fatalf("the relaunched process (generation %d) registered on contract %d, want this daemon's %d: its agent command %q loads the older image's pi-legion, which declares %d",
			relaunched.Generation, relaunched.Contract, api.DaemonAPIVersion(), relaunched.Agent, older)
	}
	// The task launch path brings the work back: the launch the retired process took is retired, and the daemon binds
	// a later launch of the same attempt and prompts it. That launch exists only after the retirement, so its prompt
	// reaches the relaunched process. The role's plan takes no turn (that is how the turns fail), so the test reads
	// the prompt, not a turn.
	var launches []dispatch.WorkflowLaunch
	defer func() {
		if t.Failed() {
			t.Logf("the renewed attempt %s of %s holds the launches %+v", renewed, issue.key, launches)
		}
	}()
	idleRigEventually(t, "the renewed attempt "+renewed+" of "+issue.key+" to prompt a later launch than the one the retired process took", func() bool {
		launches = rig.tasks.launchesOf(issue.key, renewed)
		if len(launches) < 2 || !launches[0].Retired {
			return false
		}
		latest := launches[len(launches)-1]
		if latest.Retired || latest.Session == "" {
			return false
		}
		return slices.ContainsFunc(rig.agents.role(issue.key, string(issue.role)).Prompts, func(prompt idleRigMessage) bool {
			return prompt.Delivery == latest.BindingID
		})
	})
	agent := relaunched.Agent
	if len(agent) < 3 || agent[0] != "/bin/sh" || agent[1] != "-c" {
		t.Fatalf("the relaunched process's agent command is %q, want the start wrapper that installs the pinned pair", agent)
	}
	for _, source := range []string{runtime.PiLegionPackage + "@" + pinned.PiLegion, runtime.PiEnvoyPackage + "@" + pinned.PiEnvoy} {
		if !strings.Contains(agent[2], source) {
			t.Errorf("the relaunched process's start wrapper installs no %s:\n%s", source, agent[2])
		}
	}
}

func (a *issueSandboxAPI) recordMakerContract(name string, contract int) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	held, ok := a.objects["sandboxes"][name]
	if !ok {
		return false
	}
	object := kubeClone(held)
	spec, _ := object["spec"].(map[string]any)
	template, _ := spec["podTemplate"].(map[string]any)
	meta, _ := template["metadata"].(map[string]any)
	annotations, _ := meta["annotations"].(map[string]any)
	if annotations == nil {
		return false
	}
	annotations[olderDaemonContractAnnotation] = strconv.Itoa(contract)
	a.putLocked("sandboxes", name, object)
	return true
}
