package daemon

import (
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAClaimRetiredForPromptFailuresInAPodOnAnOlderImageComesBackInThatPod(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRigWith(t, idleRigOptions{
		configure: func(cfg *config.Config) {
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

	older := api.DaemonAPIVersion - 1
	if !rig.kube.madeByAnOlderDaemon(issue.pod, moveOlderImage) || !rig.kube.recordMakerContract(issue.pod, older) {
		t.Fatalf("the API holds no Sandbox %s with a pod to make an older release's", issue.pod)
	}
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
