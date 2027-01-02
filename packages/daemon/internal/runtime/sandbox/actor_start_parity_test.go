package sandbox

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/actorstart"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	actorParityUID     = "5b1f3c9e-7a42-4d1e-9c0b-2e8f6a4d1c37"
	actorParityOverlay = "/etc/legion-operator/role-implementer.yml"
)

var actorStartDifferences = map[string]string{
	"env POD_UID":                                 "a pod's role reads its pod's UID from the downward API, outside the frame; an actor's start names the actor's UID",
	"order directory":                             "a pod's runtime names the worktree of a task once it knows the pod (relaunch.go); an actor's frame names it at once",
	"env AGENT_SECRETS_URL":                       "a pod's enrolled role reaches the secrets broker; an actor's role has no enrollment",
	"env AGENT_SECRETS_KEY_DIR":                   "a pod's enrolled role keeps its broker key there; an actor's role has no enrollment",
	"env AGENT_SECRETS_MACHINE_IDENTITY":          "a pod's role trades its projected identity with the broker; an actor's role has no such identity",
	"env AGENT_SECRETS_MACHINE_TOKEN_FILE":        "a pod's role trades its projected token with the broker; an actor's role has no such token",
	"env " + shimwire.DispatchTokenBrokerVariable: "a pod's role gets its Dispatch credential from the broker; an agent in an actor has no Dispatch login yet",
}

// TestAnActorsStartIsAPodsStartButForTheNamedDifferences builds, from one spawn spec and one set of
// settings, the start frame that a pod's launcher runs and the one that an actor's launcher runs,
// for Claude Code, which is the program that an actor runs: the controller, an implementer and a tester,
// a role with its own overlays and an experiment's arms, a task with a worktree of its own, and a
// deployment with a secrets broker.
// actorStartDifferences holds each way in which the two frames may differ, with its reason; the
// test fails on any other difference, and on a difference named there that no start shows. The
// goldens of each runtime hold what its own code writes, so they cannot show a rule that one
// runtime lost. A pod's GitHub credential is not in the frame that its spec builds: the runtime
// adds it to the start when it writes the credential for the running pod.
func TestAnActorsStartIsAPodsStartButForTheNamedDifferences(t *testing.T) {
	t.Parallel()
	settings := func(opts *Options) {
		operatorTells(opts, sharedOverlay)
		opts.Pod.Env[runtime.SpendAttributesVariable] = "deployment.environment=staging"
		mountOverlay(opts, "operator-overlay", sharedOverlay, "overlay.yml")
		mountOverlay(opts, "tester-overlay", testerOverlay, "role-tester.yml")
		mountOverlay(opts, "implementer-overlay", actorParityOverlay, "role-implementer.yml")
		mountOverlay(opts, "experiment-overlay", armOverlay, "alpha.yml")
		opts.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {testerOverlay}, claim.RoleImplementer: {actorParityOverlay}}
		opts.ExperimentVariants = alphaArms()
		opts.NativeNATSURLs = []string{"wss://native-nats.legion.example:443"}
	}
	podOpts := goldenOptions()
	settings(&podOpts)
	pods, err := configure(podOpts)
	if err != nil {
		t.Fatal(err)
	}
	brokerOpts := goldenOptions()
	dispatchBroker("")(&brokerOpts)
	settings(&brokerOpts)
	brokers, err := configure(brokerOpts)
	if err != nil {
		t.Fatal(err)
	}
	implementer := func(t *testing.T) runtime.SpawnSpec {
		token, err := claim.AgentToken(testProject, testTree, "implementer")
		if err != nil {
			t.Fatal(err)
		}
		return testSpec(t, token, claim.RoleImplementer, testTree)
	}
	withArms := func(spec runtime.SpawnSpec) runtime.SpawnSpec {
		spec.Variants = alphaArms()
		return spec
	}
	onClaude := func(build func(*testing.T) runtime.SpawnSpec) func(*testing.T) runtime.SpawnSpec {
		return func(t *testing.T) runtime.SpawnSpec {
			spec := build(t)
			spec.Backend, spec.AgentProgram = runtime.BackendClaude, shimwire.AgentProgramClaudeCode
			return spec
		}
	}
	seen := map[string]bool{}
	for _, shape := range []struct {
		name string
		r    *Runtime
		spec func(*testing.T) runtime.SpawnSpec
	}{
		{"an architect", pods, onClaude(rootSpec)},
		{"a tester that stamps its commits", pods, onClaude(trailerSpec)},
		{"the controller", pods, onClaude(controllerSpec)},
		{"a tester", pods, claudeWorkerSpec},
		{"a tester that resumes", pods, claudeResumeSpec},
		{"a tester of a deployment with a secrets broker", brokers, claudeWorkerSpec},
		{"an implementer whose spec names a model", pods, agentOrderSpec},
		{"a tester with its overlays and an experiment's arms", pods, func(t *testing.T) runtime.SpawnSpec { return withArms(claudeWorkerSpec(t)) }},
		{"an implementer with its overlays and an experiment's arms", pods, onClaude(func(t *testing.T) runtime.SpawnSpec { return withArms(implementer(t)) })},
		{"an implementer with a task worktree", pods, onClaude(func(t *testing.T) runtime.SpawnSpec {
			spec := implementer(t)
			spec.TaskWorktree = &runtime.TaskWorktree{Name: workspace.NativeTaskWorktree(spec.Issue, "plan/step-1"), Revision: "0123456789abcdef0123456789abcdef01234567"}
			return spec
		})},
	} {
		t.Run(shape.name, func(t *testing.T) {
			spec := shape.spec(t)
			l := launchOf(t, shape.r, spec)
			pod := launcherCommand(l, shape.r)
			actor, err := actorstart.Frame(actorInputOf(shape.r, l, spec))
			if err != nil {
				t.Fatalf("actorstart.Frame = %v", err)
			}
			for _, difference := range startDifferences(pod, actor) {
				seen[difference.name] = true
				if _, named := actorStartDifferences[difference.name]; !named {
					t.Errorf("%s: %s", difference.name, difference.detail)
				}
			}
		})
	}
	for _, name := range slices.Sorted(maps.Keys(actorStartDifferences)) {
		if !seen[name] {
			t.Errorf("actorStartDifferences names %q, which no start shows: drop it", name)
		}
	}
}

func actorInputOf(r *Runtime, l launch, spec runtime.SpawnSpec) actorstart.Input {
	in := actorstart.Input{
		Spec: spec, Project: spec.Project, ActorUID: actorParityUID,
		Workspace: l.workspace,
		Legion:    r.tools.Legion, GH: r.tools.GH, Setup: r.setup,
		BootTimeout: r.bootTimeout, RegistrationIntervals: r.registrationIntervals,
		DaemonURL: r.daemonURL, EnvoyURL: r.envoyURL, NATSURLs: r.natsURLs, NativeNATSURLs: r.nativeNATSURLs, DispatchURL: r.dispatchURL,
		GitHubOwner: l.gitHubDefault, LeakCheck: r.leakCheck, SessionDSNFile: r.sessionDSNFile(l),
		RoleConfigFiles: r.roleConfigFiles,
	}
	for _, entry := range r.operatorEnv() {
		in.Operator = append(in.Operator, entry.Name+"="+entry.Value)
	}
	if r.mountsProviders() {
		in.ProviderEnvDir, in.ProviderSecrets = ProvidersDir, r.providersSecrets
	}
	switch {
	case l.runsClaude():
		in.Session = l.claude.session
	case l.runsCodex():
	default:
		in.Session = l.omp.session
	}
	return in
}

type startDifference struct{ name, detail string }

func startDifferences(pod, actor shimwire.LauncherStart) []startDifference {
	var found []startDifference
	differ := func(name, format string, args ...any) {
		found = append(found, startDifference{name: name, detail: fmt.Sprintf(format, args...)})
	}
	if !slices.Equal(pod.Argv, actor.Argv) {
		differ("argv", "pod %q\nactor %q", pod.Argv, actor.Argv)
	}
	podEnv, actorEnv := startEnv(pod), startEnv(actor)
	names := maps.Clone(podEnv)
	maps.Copy(names, actorEnv)
	for _, name := range slices.Sorted(maps.Keys(names)) {
		podValue, inPod := podEnv[name]
		actorValue, inActor := actorEnv[name]
		if inPod != inActor || podValue != actorValue {
			differ("env "+name, "pod %q (%t), actor %q (%t)", podValue, inPod, actorValue, inActor)
		}
	}
	if !maps.Equal(pod.Files, actor.Files) {
		differ("files", "pod %q, actor %q", slices.Sorted(maps.Keys(pod.Files)), slices.Sorted(maps.Keys(actor.Files)))
	}
	podOrder, actorOrder := *pod.Agent, *actor.Agent
	if podOrder.Directory != actorOrder.Directory {
		differ("order directory", "pod %s, actor %s", podOrder.Directory, actorOrder.Directory)
		podOrder.Directory = actorOrder.Directory
	}
	if !reflect.DeepEqual(podOrder, actorOrder) {
		differ("order", "pod %+v\nactor %+v", podOrder, actorOrder)
	}
	pod.Argv, actor.Argv, pod.Env, actor.Env, pod.Files, actor.Files = nil, nil, nil, nil, nil, nil
	pod.Agent, actor.Agent = nil, nil
	if !reflect.DeepEqual(pod, actor) {
		differ("frame", "pod %+v\nactor %+v", pod, actor)
	}
	return found
}
