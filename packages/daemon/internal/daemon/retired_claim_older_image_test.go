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
		BeforeBoot: func(r *idleWakeRig) {
			issue := r.issue("older")
			r.board.mu.Lock()
			status, revision := r.board.issues[issue.key].status, r.board.lastSeq(issue.key)
			r.board.mu.Unlock()
			if status != "in_progress" || revision < 1 {
				t.Fatalf("the seeded active issue %s holds status %q at revision %d", issue.key, status, revision)
			}
			changed, err := r.pool.Exec(t.Context(), `update issues set dispatch_status = $2, last_dispatch_seq = $3
				where key = $1 and status = $2 and last_dispatch_seq = 0`, issue.key, status, revision)
			if err != nil || changed.RowsAffected() != 1 {
				t.Fatalf("record the initial Dispatch observation for %s at revision %d: %v, %v", issue.key, revision, changed, err)
			}
		},
	}, idleRigSeed{name: "older", roles: []claim.Role{claim.RoleArchitect}})
	issue := rig.issue("older")
	token := rig.token(issue)
	defer func() {
		if t.Failed() {
			t.Log(rig.diagnose())
		}
	}()

	issue = rig.startArchitect(issue)
	deliver := func(task string) {
		t.Helper()
		if status, body := rig.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver",
			api.DeliverRequest{Task: task}, true); status != http.StatusOK {
			t.Fatalf("the operator's deliver to %s answered %d %s, want 200", token, status, body)
		}
	}
	deliver("Confirm the original architect can finish a turn.")
	var registered api.OperatorClaim
	idleRigEventually(t, "the architect of "+issue.key+" idle on this daemon's contract, holding no task", func() bool {
		registered = rig.api.claim(token)
		return claimHeldIn(registered, supervise.StateIdle, rig.api.stored(token)) && registered.Pending == nil &&
			registered.PluginContract == api.DaemonAPIVersion()
	})

	older := api.DaemonAPIVersion() - 1
	if !rig.kube.madeByAnOlderDaemon(issue.pod, moveOlderImage) || !rig.kube.recordMakerContract(issue.pod, older) {
		t.Fatalf("the API holds no Sandbox %s with a pod to make an older release's", issue.pod)
	}
	rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{ImageContract: older})
	deliver("Carry on with the plan.")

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
