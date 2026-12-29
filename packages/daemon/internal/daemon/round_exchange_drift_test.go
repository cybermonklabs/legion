package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const exchangeVolume = "agent-secrets-exchange"

const exchangeAudience = "legion-broker-exchange"

func enrolledPods(o *sandbox.Options) {
	o.AgentSecrets = &sandbox.AgentSecrets{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpiry: time.Hour}
}

func exchangingPods(o *sandbox.Options) {
	enrolledPods(o)
	o.AgentSecrets.ExchangeAudience = exchangeAudience
}

func brokeredPods(transition string) func(*sandbox.Options) {
	return func(o *sandbox.Options) {
		exchangingPods(o)
		o.DispatchURL, o.Dispatch = "https://dispatch.internal.example", sandbox.DispatchCredential{Broker: true, Transition: transition}
	}
}

func (a *issueSandboxAPI) runSandboxAgain(t *testing.T, name string, edit func(podSpec map[string]any)) string {
	t.Helper()
	held := a.sandbox(name)
	if held == nil {
		t.Fatalf("the API holds no Sandbox %s to run again", name)
	}
	object := kubeClone(held)
	spec, _ := object["spec"].(map[string]any)
	template, _ := spec["podTemplate"].(map[string]any)
	podSpec, _ := template["spec"].(map[string]any)
	if podSpec == nil {
		t.Fatalf("the Sandbox %s holds no pod template, so no launch wrote one", name)
	}
	edit(podSpec)
	spec["operatingMode"] = "Running"
	a.mu.Lock()
	a.putLocked("sandboxes", name, object)
	a.mu.Unlock()
	a.reconcile()
	a.mu.Lock()
	pod := a.objects["pods"][name]
	a.mu.Unlock()
	if pod == nil {
		t.Fatalf("the controller stand-in made no pod of the Sandbox %s", name)
	}
	uid, _ := pod["metadata"].(map[string]any)["uid"].(string)
	return uid
}

func exchangeTokenLives(t *testing.T, seconds int) func(map[string]any) {
	return func(podSpec map[string]any) {
		t.Helper()
		volumes, _ := podSpec["volumes"].([]any)
		for _, v := range volumes {
			volume, _ := v.(map[string]any)
			if volume["name"] != exchangeVolume {
				continue
			}
			projected, _ := volume["projected"].(map[string]any)
			sources, _ := projected["sources"].([]any)
			for _, s := range sources {
				if token, _ := s.(map[string]any)["serviceAccountToken"].(map[string]any); token != nil {
					token["expirationSeconds"] = float64(seconds)
					return
				}
			}
		}
		t.Fatalf("the pod template's volumes %v hold no %s token, so the pod carries no exchange identity and the case proves nothing", volumes, exchangeVolume)
	}
}

func exchangeDriftOf(t *testing.T, built, now func(*sandbox.Options), lifetime int) runtime.DriftReasons {
	t.Helper()
	api := newIssueSandboxAPI()
	url := api.serve(t)
	stopController := api.runSuspensionOnly(t)
	token := mustClaimToken(t, podUpdateIssue, claim.RoleImplementer)
	name := sandbox.SandboxName(token)
	prompt := filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(prompt, []byte("You are the role.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	buildCtx, stopBuild := context.WithCancel(context.Background())
	t.Cleanup(stopBuild)
	opts := issueSandboxOptions(t, firstLaunchStore{}, quietLogger())
	opts.BootTimeout, opts.TerminationGrace = 300*time.Millisecond, 100*time.Millisecond
	built(&opts)
	builder, err := sandbox.New(buildCtx, sandboxRESTConfig(url), opts)
	if err != nil {
		t.Fatal(err)
	}
	spec := runtime.SpawnSpec{
		Claim: token, Project: podUpdateProject, Tree: podUpdateIssue, Issue: podUpdateIssue, Role: claim.RoleImplementer,
		Generation: 1, BootToken: "boot-implementer", Prompt: runtime.PromptParts{RolePromptPaths: []string{prompt}},
		Repository: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main", PhaseCommits: builtinCommits(claim.RoleImplementer),
	}
	if _, err := builder.Spawn(buildCtx, spec); err == nil || !strings.Contains(err.Error(), "wait for its new pod") {
		t.Fatalf("the launch that builds the pod = %v, want it to set the Sandbox Running and wait out a pod the stand-in never made", err)
	}
	stopBuild()
	stopController()
	if mode := api.mode(name); mode != "Suspended" {
		t.Fatalf("the Sandbox %s after the failed launch is %s, want it Suspended with the template that launch wrote", name, mode)
	}
	edit := func(map[string]any) {}
	if lifetime != 0 {
		edit = exchangeTokenLives(t, lifetime)
	}
	podUID := api.runSandboxAgain(t, name, edit)

	readCtx, stopRead := context.WithCancel(context.Background())
	t.Cleanup(stopRead)
	opts = issueSandboxOptions(t, firstLaunchStore{}, quietLogger())
	now(&opts)
	reader, err := sandbox.New(readCtx, sandboxRESTConfig(url), opts)
	if err != nil {
		t.Fatal(err)
	}
	loc := runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: runtime.SandboxIncarnation(podUID, 1),
		Sandbox: &runtime.SandboxLocator{Namespace: sandboxNamespace, Name: name, PodUID: podUID, Container: runtime.IssuePodContainer, Generation: 1},
	}
	var reasons runtime.DriftReasons
	if !testwait.Holds(testwait.Bounded(t, time.Minute, time.Second), testwait.Poll, func() bool {
		reasons, err = reader.PodDrift(readCtx, runtime.Known{Claim: token, Locator: &loc})
		return err == nil
	}) {
		t.Fatalf("PodDrift of pod %s: %v", podUID, err)
	}
	api.requireServed(t)
	return reasons
}

func exchangeReason(reasons runtime.DriftReasons) (runtime.DriftReason, bool) {
	for _, reason := range reasons {
		if strings.HasPrefix(reason.Text, exchangeVolume+" ") {
			return reason, true
		}
	}
	return runtime.DriftReason{}, false
}

func TestAnExchangeIdentityDriftBreaksThePodOnlyWhereALaunchIntoItIsRefused(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	for _, tc := range []struct {
		name     string
		built    func(*sandbox.Options)
		lifetime int
		now      func(*sandbox.Options)
		names    string
		replaces bool
	}{
		{name: "the_broker_with_no_transition_file_and_a_pod_with_no_identity", built: enrolledPods, now: brokeredPods(""),
			names: exchangeVolume + " (unset), now", replaces: true},
		{name: "the_same_pod_with_a_transition_file_named", built: enrolledPods, now: brokeredPods("shared-transition-token"),
			names: exchangeVolume + " (unset), now"},
		{name: "the_same_pod_without_the_broker", built: enrolledPods, now: exchangingPods,
			names: exchangeVolume + " (unset), now"},
		{name: "a_pod_whose_exchange_token_has_another_lifetime", built: exchangingPods, lifetime: 7200, now: brokeredPods(""),
			names: exchangeVolume + " audience=" + exchangeAudience + " expiry=7200s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reasons := exchangeDriftOf(t, tc.built, tc.now, tc.lifetime)
			t.Logf("PodDrift under the row's settings: %+v", reasons)
			reason, ok := exchangeReason(reasons)
			if !ok || !strings.HasPrefix(reason.Text, tc.names) {
				t.Fatalf("PodDrift = %+v, want the exchange identity's reason, saying %q: without it the case proves nothing", reasons, tc.names)
			}
			want := runtime.DriftExchangeIdentityServed
			if tc.replaces {
				want = runtime.DriftExchangeIdentity
			}
			if reason.Kind != want {
				t.Fatalf("the exchange identity's reason is of kind %q, want %q", reason.Kind, want)
			}

			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
			if tc.replaces {
				rig.driftsBy(reasons...)
				rig.tick()
				for _, role := range roles {
					rig.awaitAsked(role, podUpdateRound)
				}
				for _, role := range roles {
					rig.signal(role, "a1b2c3d")
				}
				rig.settleAll()
				for _, role := range roles {
					rig.awaitSwept(role, "the round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
				}
				if calls := rig.replacements(); len(calls) != 1 {
					reason, _ := rig.keptReason()
					t.Fatalf("the round ended with %d replacements through a process (%+v) and the keep %q, want the pod replaced once: the drift breaks the pod",
						len(calls), calls, reason)
				}
				rig.wantToldOnce("of a round over a drift that breaks the pod")
				if reason, _ := rig.keptReason(); reason != "" {
					t.Fatalf("the round recorded a keep %q, want none: it replaced the pod", reason)
				}
				return
			}
			rig.driftsBy(reasons...)
			for range 3 {
				rig.tick()
				rig.settleAll()
			}
			for _, role := range roles {
				if c := rig.claimOf(role); c.UpdateRound != "" {
					t.Fatalf("%s records round %q over drift its roles keep working under, want none", role, c.UpdateRound)
				}
			}
			if calls := rig.replacements(); len(calls) != 0 {
				t.Fatalf("the pod was replaced %d times (%+v), want never", len(calls), calls)
			}
			if reason, pod := rig.keptReason(); reason != "" {
				t.Fatalf("the decline row reads %q of pod %q, want none: no round read the workspace", reason, pod)
			}
			if told := rig.architectNotices(record.WorkspaceTakenNotice); len(told) != 0 {
				t.Fatalf("the architect was told a replacement took the pod %+v, want nothing", told)
			}
		})
	}
}
