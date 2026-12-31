package daemon

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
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
	}, map[string]idleRigPlan{"older": {}}, "older")
	issue := rig.issue("older")
	token := rig.token(issue)
	defer func() {
		if t.Failed() {
			t.Log(rig.diagnose())
		}
	}()

	var registered api.OperatorClaim
	idleRigEventually(t, "the implementer of "+issue.key+" registered on this daemon's contract, its process handed the prompt of its task launch's delivery, which starts no turn", func() bool {
		registered = rig.api.claim(token)
		if registered.PluginContract != api.DaemonAPIVersion() || registered.Pending == nil {
			return false
		}
		var launch bool
		err := rig.pool.QueryRow(t.Context(), `select task_launch is not null from pending_task_deliveries where claim_token = $1 and delivery_id = $2`,
			string(token), registered.Pending.ID).Scan(&launch)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read whether the pending delivery %s of %s is a task launch's: %v", registered.Pending.ID, token, err)
		}
		return launch && slices.ContainsFunc(rig.agents.prompts(issue.key, string(issue.role)), func(prompt idleRigMessage) bool {
			return prompt.Delivery == registered.Pending.ID
		})
	})

	older := api.DaemonAPIVersion() - 1
	if !rig.kube.madeByAnOlderDaemon(issue.pod, moveOlderImage) || !rig.kube.recordMakerContract(issue.pod, older) {
		t.Fatalf("the API holds no Sandbox %s with a pod to make an older release's", issue.pod)
	}
	rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{ImageContract: older})
	if retired, now := rig.logged("supervise: retired after prompt failures", map[string]string{"claim": string(token)}), rig.api.claim(token); retired != 0 || now.Generation != registered.Generation {
		t.Fatalf("%s had logged %d retirements and stood at generation %d (registered at %d) when its pod became an older release's: its relaunch may have read the pod as this release's",
			token, retired, now.Generation, registered.Generation)
	}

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
