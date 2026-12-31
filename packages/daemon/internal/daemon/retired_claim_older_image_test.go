package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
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

// TestATaskClaimRetiredForPromptFailuresInAPodOnAnOlderImageComesBackOnALaterLaunchOfItsTask starts the implementer
// on a task, as native custody does, and marks its pod as an older release's once the first process registers.
// Dispatch then gives the task a new attempt. The process on the older image fails its prompts and is retired, which
// retires the attempt's first launch. Task reconciliation starts a later process in the same pod and binds a later
// launch of the same attempt to it, and that process registers on this daemon's contract and receives the launch's
// prompt.
func TestATaskClaimRetiredForPromptFailuresInAPodOnAnOlderImageComesBackOnALaterLaunchOfItsTask(t *testing.T) {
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

	original := rig.tasks.currentAttempt(issue.key, issue.role)
	var registered api.OperatorClaim
	idleRigEventually(t, "the implementer of "+issue.key+" idle on this daemon's contract, with the launch of its task's attempt "+original+" bound to its session", func() bool {
		registered = rig.api.claim(token)
		if !claimHeldIn(registered, supervise.StateIdle, rig.api.stored(token)) || !rig.tookItsDelivery()(registered) ||
			registered.PluginContract != api.DaemonAPIVersion() || registered.Session == "" {
			return false
		}
		return slices.ContainsFunc(rig.tasks.launchesOf(issue.key, original), func(launch dispatch.WorkflowLaunch) bool {
			return !launch.Retired && launch.Session == registered.Session
		})
	})

	older := api.DaemonAPIVersion() - 1
	if !rig.kube.madeByAnOlderDaemon(issue.pod, moveOlderImage) || !rig.kube.recordMakerContract(issue.pod, older) {
		t.Fatalf("the API holds no Sandbox %s with a pod to make an older release's", issue.pod)
	}
	rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{ImageContract: older})
	renewed := renewIdleRigTask(t, rig, issue, "Implement "+issue.key+" once more, on the plan as it stands.")

	var launches []dispatch.WorkflowLaunch
	defer func() {
		if t.Failed() {
			t.Logf("the renewed attempt %s of %s holds the launches %+v", renewed, issue.key, launches)
		}
	}()
	var later dispatch.WorkflowLaunch
	var prompted idleRigMessage
	idleRigEventually(t, "a process of "+string(token)+" after generation "+strconv.FormatUint(registered.Generation, 10)+
		" to receive the prompt of a later launch of the renewed attempt "+renewed+" than the one the retired process took", func() bool {
		launches = rig.tasks.launchesOf(issue.key, renewed)
		if len(launches) < 2 || !launches[0].Retired {
			return false
		}
		prompts := rig.agents.role(issue.key, string(issue.role)).Prompts
		for _, launch := range launches[1:] {
			if launch.Session == "" {
				continue
			}
			for _, prompt := range prompts {
				if prompt.Delivery == launch.BindingID && prompt.ProcessSession == launch.Session && prompt.Generation > registered.Generation {
					later, prompted = launch, prompt
					return true
				}
			}
		}
		return false
	})
	first := launches[0]
	var tookFirst idleRigMessage
	for _, prompt := range rig.agents.role(issue.key, string(issue.role)).Prompts {
		if prompt.Delivery == first.BindingID && prompt.ProcessSession == first.Session {
			tookFirst = prompt
			break
		}
	}
	if tookFirst.Generation != registered.Generation || tookFirst.ProcessSession != registered.Session {
		t.Fatalf("the prompt of launch %d of the renewed attempt %s reached generation %d in session %q, want the original process: generation %d in session %s",
			first.Number, renewed, tookFirst.Generation, tookFirst.ProcessSession, registered.Generation, registered.Session)
	}
	loggedAt := func(entry map[string]any) time.Time {
		at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(entry["time"]))
		if err != nil {
			t.Fatalf("read the time of the daemon's log entry %v: %v", entry, err)
		}
		return at
	}
	var registeredAt, nextAt time.Time
	for _, entry := range rig.loggedEntries("api: claim registered") {
		generation, err := strconv.ParseUint(fmt.Sprint(entry["generation"]), 10, 64)
		if err != nil || fmt.Sprint(entry["claim"]) != string(token) {
			continue
		}
		switch at := loggedAt(entry); {
		case generation == registered.Generation && fmt.Sprint(entry["session"]) == registered.Session:
			registeredAt = at
		case generation > registered.Generation && (nextAt.IsZero() || at.Before(nextAt)):
			nextAt = at
		}
	}
	if registeredAt.IsZero() || nextAt.IsZero() {
		t.Fatalf("the daemon's log holds no registration of %s as generation %d in session %s (%s) or of a later generation (%s)",
			token, registered.Generation, registered.Session, registeredAt, nextAt)
	}
	if retired := rig.loggedWhere("supervise: retired after prompt failures", func(entry map[string]any) bool {
		at := loggedAt(entry)
		return fmt.Sprint(entry["claim"]) == string(token) && at.After(registeredAt) && at.Before(nextAt)
	}); retired == 0 {
		t.Fatalf("the daemon logged no retirement of %s after prompt failures between the registration of generation %d (%s), which took launch %d's prompt, and the first registration of a later generation (%s)",
			token, registered.Generation, registeredAt, first.Number, nextAt)
	}
	if starts := rig.pods.starts(issue.pod); starts != 1 {
		t.Fatalf("%s's pod was started %d times, want once: the relaunch keeps the pod an older release made", issue.key, starts)
	}
	var relaunched idleRigRegistration
	for _, registration := range rig.agents.role(issue.key, string(issue.role)).Registrations {
		if registration.Generation == prompted.Generation && registration.Session == prompted.ProcessSession {
			relaunched = registration
		}
	}
	if relaunched.Generation == 0 {
		t.Fatalf("no process of %s registered as generation %d in session %s, which received the prompt of launch %d",
			token, prompted.Generation, prompted.ProcessSession, later.Number)
	}
	if relaunched.Contract != api.DaemonAPIVersion() {
		t.Fatalf("the relaunched process (generation %d) registered on contract %d, want this daemon's %d: its agent command %q loads the older image's pi-legion, which declares %d",
			relaunched.Generation, relaunched.Contract, api.DaemonAPIVersion(), relaunched.Agent, older)
	}
	if accepted := rig.logged("api: claim registered", map[string]string{"claim": string(token),
		"generation": strconv.FormatUint(relaunched.Generation, 10), "session": relaunched.Session,
		"pluginContract": strconv.Itoa(api.DaemonAPIVersion())}); accepted == 0 {
		t.Fatalf("the daemon accepted no registration of %s as generation %d in session %s on contract %d",
			token, relaunched.Generation, relaunched.Session, api.DaemonAPIVersion())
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

func renewIdleRigTask(t *testing.T, r *idleWakeRig, issue idleRigIssue, text string) string {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, r.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	attempt := r.tasks.renew(ctx, st, issue.key, issue.role, text)
	var revision int64
	r.tasks.mu.Lock()
	for _, given := range r.tasks.held[issue.key] {
		if given.attempt == attempt {
			revision = given.revision
		}
	}
	r.tasks.mu.Unlock()
	var eventID int64
	var stored []byte
	r.board.mu.Lock()
	for id, event := range r.board.events[issue.key] {
		if liveEventSeq(t, issue.key, event) == revision {
			eventID, stored = id, event
		}
	}
	r.board.mu.Unlock()
	if stored == nil {
		t.Fatalf("the board holds no event of %s at revision %d, where the rig renewed its %s task", issue.key, revision, issue.role)
	}
	r.publish("notifications.dispatch.issue."+issue.key+"."+report.TaskChangedEvent, "dispatch", fmt.Sprintf("dispatch-%d", eventID), string(stored))
	return attempt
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
