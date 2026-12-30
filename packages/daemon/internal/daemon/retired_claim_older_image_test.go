package daemon

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAClaimRetiredForPromptFailuresInAPodOnAnOlderImageComesBackOnTheDaemonsContract(t *testing.T) {
	t.Parallel()
	pinned := config.PluginsConfig{PiLegion: "9.7.0", PiEnvoy: "9.6.1"}
	rig := newIdleRigWith(t, idleRigOptions{
		configure: func(cfg *config.Config) {
			cfg.Runtime.Kubernetes.Plugins = &pinned
			cfg.ProbeInterval = time.Second
		},
		Clock:       supervise.RealClock{},
		orphanSweep: time.Hour,
	}, idleRigSeed{name: "older", roles: []claim.Role{claim.RoleImplementer}, withoutTask: true})
	issue := rig.issue("older")
	token := rig.token(issue)
	defer func() {
		if t.Failed() {
			t.Log(rig.diagnose())
		}
	}()

	start := api.SpawnRequest{Tree: issue.tree, Issue: issue.key, Role: issue.role, Task: "Stand by for further instructions."}
	if status, body := rig.api.request(http.MethodPost, "/legion/v1/operator/claims", start, true); status != http.StatusOK {
		t.Fatalf("the operator's spawn of %s answered %d %s, want 200", token, status, body)
	}

	var registered api.OperatorClaim
	idleRigEventually(t, "the implementer of "+issue.key+" idle on this daemon's contract, holding no task", func() bool {
		registered = rig.api.claim(token)
		return claimHeldIn(registered, supervise.StateIdle, rig.api.stored(token)) && registered.Pending == nil &&
			registered.PluginContract == api.DaemonAPIVersion()
	})

	older := api.DaemonAPIVersion() - 1
	if !rig.kube.madeByAnOlderDaemon(issue.pod, moveOlderImage) || !rig.kube.recordMakerContract(issue.pod, older) {
		t.Fatalf("the API holds no Sandbox %s with a pod to make an older release's", issue.pod)
	}
	rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{ImageContract: older})
	if status, body := rig.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver",
		api.DeliverRequest{Task: "Carry on with the plan."}, true); status != http.StatusOK {
		t.Fatalf("the operator's deliver to %s answered %d %s, want 200", token, status, body)
	}

	var relaunched idleRigRegistration
	var accepted api.OperatorClaim
	idleRigEventually(t, "a process of "+string(token)+" after generation "+strconv.FormatUint(registered.Generation, 10)+" to register", func() bool {
		current := rig.api.claim(token)
		if current.Generation <= registered.Generation || !idleRigWorking(current) {
			return false
		}
		for _, registration := range rig.agents.role(issue.key, string(issue.role)).Registrations {
			if registration.Generation == current.Generation {
				relaunched = registration
				accepted = current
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
	if relaunched.Contract != api.DaemonAPIVersion() || accepted.PluginContract != api.DaemonAPIVersion() {
		t.Fatalf("the relaunched process (generation %d) sent contract %d and the daemon recorded %d, want both %d: its agent command was %q, and the older image declares %d",
			relaunched.Generation, relaunched.Contract, accepted.PluginContract, api.DaemonAPIVersion(), relaunched.Agent, older)
	}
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
