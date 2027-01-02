package sandbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudebridge"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/supervise/supervisetest"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func steps(t *testing.T, writes []action, sandboxName string) []string {
	t.Helper()
	var out []string
	for _, w := range writes {
		if w.name != sandboxName && w.name != secretName(sandboxName) {
			continue
		}
		switch {
		case w.resource == "sandboxes" && w.verb == "patch" && modePatched(t, w.patch, modeRunning):
			out = append(out, "run")
		case w.resource == "sandboxes" && w.verb == "patch" && templatePatched(w.patch):
			out = append(out, "write template")
		case w.resource == "sandboxes" && w.verb == "patch" && markPatched(w.patch):
			out = append(out, "write mark")
		case w.resource == "sandboxes" && w.verb == "patch" && modePatched(t, w.patch, modeSuspended):
			out = append(out, "suspend")
		case w.resource == "sandboxes" && w.verb == "patch" && addressRecordPatch(w.patch):
			out = append(out, "record addresses")
		case w.resource == "pods" && w.subresource == "eviction":
			out = append(out, "evict pod")
		case w.resource == "sandboxes":
			out = append(out, w.verb+" sandbox")
		case w.resource == "secrets":
			out = append(out, w.verb+" secret")
		}
	}
	return out
}

func expectSteps(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, ", ") != strings.Join(want, ", ") {
		t.Fatalf("writes: %s\nwant:   %s", strings.Join(got, ", "), strings.Join(want, ", "))
	}
}

func TestTheSelectedClaudeReachesItsAdapterWithoutChangingAnUnselectedOrder(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := agentOrderSpec(t)
	l := launchOf(t, r, spec)
	plain := launcherCommand(l, r)
	legacy := rolestart.ClaudeCodeBinary(launcher.RoleStateHome(string(l.slot())), spec.Generation)
	if plain.Agent == nil || plain.Agent.Executable != legacy || plain.Validate() != nil {
		t.Fatal("the ordinary adapter lost its installed executable")
	}
	for _, tool := range []string{"omp", "claude"} {
		h := shimwire.HarnessIdentity{Tool: tool, Version: "2.1.1", SHA256: strings.Repeat("a", 64)}
		l.harnesses = nil
		for _, pair := range h.Environment() {
			name, value, _ := strings.Cut(pair, "=")
			l.harnesses = append(l.harnesses, corev1.EnvVar{Name: name, Value: value})
		}
		start := launcherCommand(l, r)
		if start.Agent == nil || start.Agent.Program != shimwire.AgentProgramClaudeCode {
			t.Fatal("the selected order bypassed the adapter")
		}
		if tool == "omp" {
			if start.Agent.Executable != plain.Agent.Executable || start.Validate() != nil {
				t.Fatal("an unrelated selection changed Claude")
			}
			continue
		}
		if !hasAgentAdapterSuffix(start.Argv) ||
			start.Agent.Model != plain.Agent.Model || !slices.Equal(start.Agent.PluginDirs, plain.Agent.PluginDirs) {
			t.Fatal("selected Claude changed the adapter, model or plugin paths")
		}
		if start.Agent.Executable != shimwire.ClaudeRuntimeExecutable || start.Validate() == nil {
			t.Fatal("an unprepared selected client was allowed")
		}
		start.PreparedHarness = "prepared"
		if err := start.Validate(); err != nil {
			t.Fatal(err)
		}
		start.Agent.Executable = plain.Agent.Executable
		if err := start.Validate(); err == nil {
			t.Fatal("an installed client replaced a selected client")
		}
	}
}

type preparedClaudeOrders struct{ want string }

func (o preparedClaudeOrders) Ordered(_ context.Context, _ claim.Token, _ string, _ uint64, conversation string) error {
	if conversation != o.want {
		return errors.New("unexpected ordered Claude conversation")
	}
	return nil
}
func (preparedClaudeOrders) TurnEnded(context.Context, claim.Token, string, shimwire.LauncherTurnEnded) error {
	return nil
}
func (preparedClaudeOrders) AgentStateTold(claim.Token, string, uint64, shimwire.LauncherChild) {}
func (preparedClaudeOrders) CallLimits() shimwire.LauncherCallLimits {
	return shimwire.LauncherCallLimits{}
}
func (preparedClaudeOrders) ReportsLate(claim.Token, []shimwire.LauncherLateReport) {}

func TestSelectedClaudeAgentReplacementAndRecovery(t *testing.T) {
	t.Parallel()
	t.Run("direct", func(t *testing.T) { runSelectedClaudeReplacement(t, true, true) })
	t.Run("bridge", func(t *testing.T) { runSelectedClaudeReplacement(t, false, true) })
}

func TestSelectedClaudeReplacementKeepsTheConversation(t *testing.T) {
	t.Parallel()
	t.Run("direct", func(t *testing.T) { runSelectedClaudeReplacement(t, true, false) })
	t.Run("bridge", func(t *testing.T) { runSelectedClaudeReplacement(t, false, false) })
}

func runSelectedClaudeReplacement(t *testing.T, direct, refuse bool) {
	t.Helper()
	prior := shimwire.HarnessIdentity{Tool: "claude", Version: "2.1.311", SHA256: strings.Repeat("a", 64)}
	next := shimwire.HarnessIdentity{Tool: "claude", Version: "2.1.312", SHA256: strings.Repeat("b", 64)}
	selection := func(h shimwire.HarnessIdentity, conversation string) func(*Options) {
		return func(o *Options) {
			o.AgentRuns = preparedClaudeOrders{want: conversation}
			o.Pod.Env = map[string]string{"LEGION_HARNESS_CLAUDE_VERSION": h.Version, "LEGION_HARNESS_CLAUDE_SHA256": h.SHA256}
		}
	}
	g := newRig(t, nil, withOptions(selection(prior, "")))
	spec := agentOrderSpec(t)
	if direct {
		g.agentPrograms = []string{shimwire.AgentProgramClaudeCode}
		g.preparedAgentClaude = true
	} else {
		spec.AgentProgram = ""
	}
	g.prepareHarness = func(_ string, command shimwire.LauncherPrepareHarness) shimwire.LauncherPrepareHarnessResult {
		return shimwire.LauncherPrepareHarnessResult{ID: command.ID, OK: true, Harness: command.Harness}
	}
	if refuse {
		g.refuseReplacement = &shimwire.LauncherHarnessRecovery{ID: "retained", StoppedGeneration: spec.Generation, Harness: prior}
	}
	old := g.spawn(spec)
	first := checkSelectedClaudeStart(t, g.sent(spec.Claim), spec, prior, "", "")
	var conversation string
	if direct {
		conversation = reportedClaudeConversation(t, g.r, old)
	} else {
		conversation = shimwire.EnvValue(first.Env, claudelaunch.SessionVariable)
		checkSelectedClaudeBridge(t, first, spec, g.r.tools.Legion, conversation)
	}
	r := restartedOver(t, g, old, selection(next, conversation))
	before := len(g.sent(spec.Claim))
	apply, release, err := r.PrepareHarnessStart(g.ctx, old, 2, func(context.Context) (runtime.Backend, error) { return runtime.BackendClaude, nil })
	if err != nil || release == nil {
		t.Fatalf("Claude replacement preparation failed: %v", err)
	}
	spec = nextGeneration(spec, 2)
	spec.ResumeSessionFile = claudeTranscriptFor(claim.RoleImplementer, conversation)
	replacement, err := r.Resume(apply(g.ctx), &old, spec)
	release()
	if !refuse {
		if err != nil || replacement.Sandbox == nil || replacement.Sandbox.PodUID != old.Sandbox.PodUID || replacement.Sandbox.Generation != spec.Generation {
			t.Fatalf("Claude replacement did not start on the serving pod: %v", err)
		}
		start := checkSelectedClaudeStart(t, g.sent(spec.Claim)[before:], spec, next, conversation, "")
		if direct {
			if reportedClaudeConversation(t, r, replacement) != conversation {
				t.Fatal("replacement changed the reported Claude conversation")
			}
		} else {
			checkSelectedClaudeBridge(t, start, spec, r.tools.Legion, conversation)
		}
		return
	}
	var recovery *runtime.HarnessStartRecovery
	if !errors.As(err, &recovery) || recovery.FailedGeneration != 2 || recovery.Receipt.Harness != prior {
		t.Fatalf("missing retained Claude after failed replacement: %v", err)
	}
	refused := checkSelectedClaudeStart(t, g.sent(spec.Claim)[before:], spec, next, conversation, "")
	if !direct {
		checkSelectedClaudeBridge(t, refused, spec, r.tools.Legion, conversation)
	}
	before = len(g.sent(spec.Claim))
	spec = nextGeneration(spec, 3)
	loc, err := r.Resume(runtime.WithHarnessRecovery(g.ctx, recovery), &old, spec)
	if err != nil || loc.Sandbox == nil || loc.Sandbox.PodUID != old.Sandbox.PodUID || loc.Sandbox.Generation != 3 {
		t.Fatalf("Claude recovery left the serving pod: %v", err)
	}
	recovered := checkSelectedClaudeStart(t, g.sent(spec.Claim)[before:], spec, prior, conversation, recovery.Receipt.ID)
	if direct {
		if reportedClaudeConversation(t, r, loc) != conversation {
			t.Fatal("recovery changed the reported Claude conversation")
		}
	} else {
		checkSelectedClaudeBridge(t, recovered, spec, r.tools.Legion, conversation)
	}
}

func reportedClaudeConversation(t *testing.T, r *Runtime, loc runtime.Locator) string {
	t.Helper()
	state, connected := r.launchers.State(loc.Claim, loc.Sandbox.PodUID)
	if !connected || state.Child == nil || state.Child.Generation != loc.Sandbox.Generation || state.Child.Agent == nil ||
		state.Child.Agent.Conversation == "" || state.Child.Agent.Session != state.Child.Agent.Conversation {
		t.Fatalf("missing Claude conversation at generation %d", loc.Sandbox.Generation)
	}
	return state.Child.Agent.Conversation
}

func checkSelectedClaudeStart(t *testing.T, frames []shimwire.Frame, spec runtime.SpawnSpec, want shimwire.HarnessIdentity, conversation, receipt string) shimwire.LauncherStart {
	t.Helper()
	var start shimwire.LauncherStart
	var granted bool
	id := receipt
	for _, frame := range frames {
		switch command := frame.(type) {
		case shimwire.LauncherPrepareHarness:
			if id != "" || command.Generation != spec.Generation || command.Harness != want {
				t.Fatalf("unexpected Claude preparation for generation %d", spec.Generation)
			}
			id = command.ID
		case shimwire.LauncherStart:
			if start.ID != "" || id == "" || command.PreparedHarness != id {
				t.Fatalf("wrong Claude preparation handle at generation %d", spec.Generation)
			}
			start = command
		case shimwire.LauncherCredentialReady:
			if granted || !command.Ready || command.ID != start.ID {
				t.Fatal("unexpected Claude credential grant")
			}
			granted = true
		case shimwire.LauncherStop:
			t.Fatal("selected Claude handoff issued a separate stop")
		}
	}
	if start.Generation != spec.Generation || start.Validate() != nil {
		t.Fatalf("invalid Claude start at generation %d", spec.Generation)
	}
	if spec.AgentProgram != "" {
		if start.Agent == nil ||
			start.Agent.Program != shimwire.AgentProgramClaudeCode || start.Agent.Executable != shimwire.ClaudeRuntimeExecutable {
			t.Fatalf("invalid selected Claude order at generation %d", spec.Generation)
		}
		if start.ResumeFile != "" || start.ResumeSession != "" || start.AgentExecutable != "" ||
			start.Agent.Model != spec.Model || start.Agent.Conversation != conversation ||
			!slices.Equal(start.Agent.PluginDirs, []string{claudePluginDir}) || !hasAgentAdapterSuffix(start.Argv) {
			t.Fatalf("wrong Claude adapter or conversation at generation %d", spec.Generation)
		}
	}
	if shimwire.EnvValue(start.Env, "LEGION_HARNESS_CLAUDE_SHA256") != want.SHA256 ||
		shimwire.EnvValue(start.Env, "LEGION_HARNESS_CLAUDE_VERSION") != want.Version || start.Files[bootTokenKey] != spec.BootToken {
		t.Fatalf("wrong client or boot token at generation %d", spec.Generation)
	}
	replacing := spec.Generation == 2
	if start.AwaitCredential != replacing || granted != replacing || (start.Replace != nil) != replacing ||
		start.Replace != nil && start.Replace.Generation != 1 {
		t.Fatalf("wrong Claude handoff at generation %d", spec.Generation)
	}
	return start
}

func checkSelectedClaudeBridge(t *testing.T, start shimwire.LauncherStart, spec runtime.SpawnSpec, legion, conversation string) {
	t.Helper()
	if start.Agent != nil || hasAgentAdapterSuffix(start.Argv) || start.ResumeFile != spec.ResumeSessionFile ||
		conversation == "" || shimwire.EnvValue(start.Env, claudelaunch.SessionVariable) != conversation {
		t.Fatalf("wrong Claude bridge or conversation at generation %d", spec.Generation)
	}
	// The selector receives two manifests, the current layout length, then both argument lists.
	selector := slices.Index(start.Argv, claudePluginSelector)
	if selector < 0 || len(start.Argv) < selector+6 || start.Argv[selector+2] != claudePluginDir {
		t.Fatal("missing Claude plugin selector")
	}
	count, err := strconv.Atoi(start.Argv[selector+5])
	layouts := start.Argv[selector+6:]
	if err != nil || count <= 0 || count >= len(layouts) {
		t.Fatal("invalid Claude plugin layout boundary")
	}
	// The current and legacy plugin inventories are independent of the shared layout builder.
	legacyDir := strings.TrimSuffix(claudePluginDir, "/") + "/legion"
	roleDir := legacyDir + "/roles/" + string(spec.Role)
	wantDirs := [2][]string{
		{claudePluginDir, roleDir + "/legion", roleDir + "/superpowers", roleDir + "/compound-engineering"},
		{claudePluginDir, legacyDir},
	}
	for i, argv := range [][]string{layouts[:count], layouts[count:]} {
		pos := slices.Index(argv, "claude-bridge")
		if pos < 1 || pos+3 >= len(argv) || argv[pos-1] != legion || argv[pos+1] != "--" || argv[pos+2] != shimwire.ClaudeRuntimeExecutable {
			t.Fatalf("invalid selected bridge executable in layout %d", i)
		}
		client := argv[pos+2:]
		if start.Argv[selector+3+i] != wantDirs[i][1]+"/.claude-plugin/plugin.json" {
			t.Fatalf("wrong Claude plugin manifest in layout %d", i)
		}
		var dirs []string
		for j := 1; j < len(client); j++ {
			flag, _, assigned := strings.Cut(client[j], "=")
			if flag != "--plugin-dir" {
				continue
			}
			if assigned || j+1 == len(client) {
				t.Fatalf("malformed Claude plugin directory in layout %d", i)
			}
			j++
			dirs = append(dirs, client[j])
		}
		if !slices.Equal(dirs, wantDirs[i]) {
			t.Fatalf("wrong Claude plugin directories in layout %d", i)
		}
		cfg, err := claudebridge.Configure(client, start.Env)
		if err != nil || cfg.Seed != (spec.Generation == 1) || cfg.SessionID != conversation {
			t.Fatalf("wrong Claude bridge mode or session in layout %d at generation %d", i, spec.Generation)
		}
	}
	// Also keep the full model, prompt, plugin and MCP arguments under test.
	paths := claudelaunch.Paths{Legion: legion, Claude: shimwire.ClaudeRuntimeExecutable, PluginDir: claudePluginDir}
	args := claudelaunch.Args{Role: spec.Role, MCPConfig: generationDir(spec.Generation) + "/" + claudeMCPFile,
		Session: conversation, Resume: spec.Generation != 1, PromptFile: systemPromptPath(spec.Generation), Model: spec.Model}
	current, legacy := claudelaunch.Layouts(paths, args)
	if !slices.Equal(layouts[:count], current.Argv) || !slices.Equal(layouts[count:], legacy.Argv) {
		t.Fatalf("wrong Claude bridge arguments at generation %d", spec.Generation)
	}
}

func hasAgentAdapterSuffix(argv []string) bool {
	n := len(agentAdapterArgv)
	return n > 0 && len(argv) >= n && slices.Equal(argv[len(argv)-n:], agentAdapterArgv)
}

func TestSpawnCreatesTheIssueSandboxAndRoleLocator(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	loc := g.spawn(spec)
	name := SandboxName(workerToken)
	expectSteps(t, steps(t, g.writes(), name), "create sandbox", "create secret", "write template", "run", "record addresses")
	for _, w := range g.writes() {
		if w.verb == "create" && w.resource == "sandboxes" {
			if mode, _, _ := unstructured.NestedString(w.object.(*unstructured.Unstructured).Object, "spec", "operatingMode"); mode != modeSuspended {
				t.Fatalf("created the sandbox %s, want Suspended", mode)
			}
		}
	}
	pod := g.pod(name)
	if err := loc.Validate(); err != nil || loc.Sandbox.PodUID != string(pod.UID) || loc.Runtime != runtime.RuntimeSandbox ||
		loc.Sandbox.Name != name || loc.Sandbox.Container != workerContainer || loc.Sandbox.Generation != spec.Generation ||
		loc.Incarnation != runtime.SandboxIncarnation(string(pod.UID), spec.Generation) || loc.Claim != workerToken {
		t.Fatalf("locator %+v (%v), want the tester process in issue pod uid %s", loc, err, pod.UID)
	}
	provision := g.secret(secretName(name))
	if string(provision.Data[provisionTokenKey]) != "ghs_provision_sjawhar" {
		t.Fatalf("provision secret data %v", provision.Data)
	}
	for _, role := range podKindFor(spec.Role).roles(g.r.issueRoles) {
		secret := g.secret(roleSecretName(name, role))
		wantKeys := []string{LauncherTokenFile, GitHubConfigKey("acme"), GitHubConfigKey("sjawhar"), GitHubDefaultKey,
			GitHubHostsKey("acme"), GitHubHostsKey("sjawhar"), GitHubPairsKey, earlierPodsPrepushRepositoriesKey}
		slices.Sort(wantKeys)
		if keys := slices.Sorted(maps.Keys(secret.Data)); !slices.Equal(keys, wantKeys) || len(secret.Data[LauncherTokenFile]) == 0 ||
			string(secret.Data[GitHubConfigKey("sjawhar")]) != ghconfig.Config || string(secret.Data[GitHubDefaultKey]) != "sjawhar" ||
			len(secret.Data[GitHubPairsKey]) != 0 {
			t.Fatalf("%s's role secret keys %v, want the launcher token, the default owner sjawhar, each owner's two gh files, an empty renames file and the key kept for earlier pods %v", role, keys, wantKeys)
		}
		if kept := secret.Data[earlierPodsPrepushRepositoriesKey]; len(kept) != 0 {
			t.Errorf("%s's Secret holds %s %q, want it empty: a pod made before the trusted list was retired projects the key, and a pod made now reads nothing from it", role, earlierPodsPrepushRepositoriesKey, kept)
		}
	}
	secret := g.secret(roleSecretName(name, spec.Role))
	for owner, want := range map[string]string{"sjawhar": staticCredentialToken(spec.Role), "acme": staticOwnerToken(spec.Role, "acme")} {
		if token, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey(owner)]); err != nil || token != want {
			t.Fatalf("the tester's %s hosts.yml holds token %q (%v), want %q", owner, token, err, want)
		}
	}
	var start shimwire.LauncherStart
	for _, frame := range g.sent(workerToken) {
		if s, ok := frame.(shimwire.LauncherStart); ok {
			start = s
		}
	}
	if start.Files["ENVOY_TOKEN"] != "envoy-bearer" || start.Files[bootTokenKey] != spec.BootToken {
		t.Fatalf("the tester's start command carries files %v", slices.Sorted(maps.Keys(start.Files)))
	}
	if owner := secret.OwnerReferences; len(owner) != 1 || owner[0].UID != g.sandbox(name).UID || owner[0].Kind != "Sandbox" {
		t.Fatalf("secret owners %+v, want the issue sandbox", owner)
	}
}

func TestTheControllersSecretHoldsTheReviewAppsGhFilesBesideTheLauncherToken(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.spawn(controllerSpec(t))
	name := SandboxName(controllerToken)
	secret := g.secret(roleSecretName(name, claim.RoleController))
	if secret == nil || len(secret.Data) != 8 || len(secret.Data[LauncherTokenFile]) == 0 || string(secret.Data[GitHubDefaultKey]) != "sjawhar" ||
		len(secret.Data[GitHubHostsKey("sjawhar")]) == 0 || len(secret.Data[GitHubConfigKey("acme")]) == 0 {
		t.Fatalf("the controller's Secret holds %v, want the launcher token, the default, the bundle's renames, the key kept for earlier pods and the review App's gh files of each owner", secret)
	}
	if kept, held := secret.Data[earlierPodsPrepushRepositoriesKey]; !held || len(kept) != 0 {
		t.Errorf("the controller's Secret holds %s %q (held: %t), want it held and empty for a controller pod made before the trusted list was retired", earlierPodsPrepushRepositoriesKey, kept, held)
	}
	found := false
	for _, volume := range g.pod(name).Spec.Volumes {
		if strings.HasPrefix(volume.Name, "gh-") {
			found = true
		}
	}
	if !found {
		t.Error("the controller's pod has no gh volume, want the review App's")
	}
}

func TestRoleStartsShareOneIssuePodAndDoNotReinitializeIt(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	root := g.spawn(rootSpec(t))
	writes := len(g.writes())
	worker := g.spawn(workerSpec(t))
	if root.Sandbox.Name != worker.Sandbox.Name || root.Sandbox.PodUID != worker.Sandbox.PodUID {
		t.Fatalf("role locators root=%+v worker=%+v, want one issue pod", root.Sandbox, worker.Sandbox)
	}
	if root.Sandbox.Container != workerContainer || worker.Sandbox.Container != workerContainer {
		t.Fatalf("containers root=%q worker=%q", root.Sandbox.Container, worker.Sandbox.Container)
	}
	for _, write := range g.writes()[writes:] {
		if (write.resource == "sandboxes" && !addressRecordPatch(write.patch)) || write.name == secretName(root.Sandbox.Name) {
			t.Fatalf("worker start rewrote issue pod initialization: %+v", write)
		}
	}
	rootSecret := g.secret(roleSecretName(root.Sandbox.Name, claim.RoleArchitect))
	workerSecret := g.secret(roleSecretName(worker.Sandbox.Name, claim.RoleTester))
	if string(rootSecret.Data[LauncherTokenFile]) == string(workerSecret.Data[LauncherTokenFile]) {
		t.Fatal("role-private launcher Secrets reuse one token")
	}
}

func TestASelectedClientWaitsForABusySiblingWithoutCharging(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	root := g.spawn(rootSpec(t))
	spec := workerSpec(t)
	r := secondRuntime(t, g, func(o *Options) {
		moveStream(o)
		o.Pod.Env = map[string]string{"LEGION_HARNESS_OMP_VERSION": "1.2.3", "LEGION_HARNESS_OMP_SHA256": strings.Repeat("a", 64)}
	})()
	g.connectRunning(root.Claim, root.Sandbox.Generation)
	g.eventually("the sibling to report its running generation", func() bool {
		state, connected := r.launchers.State(root.Claim, root.Sandbox.PodUID)
		return connected && state.Child != nil && state.Child.Generation == root.Sandbox.Generation
	})
	g.clearActions()
	c := supervise.Claim{Token: spec.Claim, Project: spec.Project, Issue: spec.Issue, Tree: spec.Tree, Role: spec.Role, State: supervise.StateQueued, Generation: 1}
	machine, clock := sandboxRelaunchMachine(t, g, r, spec, c, time.Minute)
	if err := machine.Handle(g.ctx, supervise.RequestAskedRetry{Claim: spec.Claim, By: supervise.AskedByOperator}); err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		got := machine.Claim()
		if got.Budgets.LaunchFailures != 0 || got.State != supervise.StateLaunching || got.Locator != nil || clock.fire == nil || clock.delay != time.Minute || !strings.Contains(got.LastStartFailure, "still has a running generation") {
			t.Fatalf("busy sibling wait %d: state=%s failures=%d refusal=%s", i, got.State, got.Budgets.LaunchFailures, got.LastStartFailure)
		}
		state, connected := r.launchers.State(root.Claim, root.Sandbox.PodUID)
		if !connected || state.Child == nil || state.Child.Generation != root.Sandbox.Generation || len(g.writes()) != 0 {
			t.Fatal("the wait displaced a live sibling")
		}
		clock.fire()
	}
}

func runtimeDefault(g *rig) {
	g.defaultOMP = &shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.4", SHA256: strings.Repeat("b", 64)}
	g.prepareHarness = func(_ string, cmd shimwire.LauncherPrepareHarness) shimwire.LauncherPrepareHarnessResult {
		return shimwire.LauncherPrepareHarnessResult{ID: cmd.ID, OK: true, Harness: cmd.Harness}
	}
}

func TestRuntimeDefaultKeepsServingClaudeWhenThePinDisappears(t *testing.T) {
	t.Parallel()
	for _, selection := range []string{"unchanged", "removed", "only omp"} {
		t.Run(selection, func(t *testing.T) {
			t.Parallel()
			pin := func(o *Options) {
				o.Pod.Env = map[string]string{"LEGION_HARNESS_CLAUDE_VERSION": "2.1.311", "LEGION_HARNESS_CLAUDE_SHA256": strings.Repeat("a", 64)}
			}
			g := newRig(t, nil, withTestBootTimeout(), withOptions(pin))
			runtimeDefault(g)
			spec := claudeWorkerSpec(t)
			machine, _, _ := supervisedSandboxMachine(t, g, spec)
			first := startSupervisedSandboxRole(t, g, machine, spec, claudeTranscript(spec.Role))
			if lastStart(t, g, spec.Claim).PreparedHarness == "" {
				t.Fatal("the incumbent Claude client was not prepared")
			}
			c := machine.Claim()
			c.Enrollment = &supervise.Enrollment{ID: "serving", Incarnation: first.Incarnation}
			r := secondRuntime(t, g, func(o *Options) {
				moveStream(o)
				switch selection {
				case "unchanged":
					pin(o)
				case "only omp":
					o.Pod.Env = map[string]string{"LEGION_HARNESS_OMP_VERSION": "1.2.3", "LEGION_HARNESS_OMP_SHA256": strings.Repeat("c", 64)}
				}
			})()
			g.connectRunning(spec.Claim, 1)
			machine, store, _ := restoredSandboxMachine(t, g, spec, c)
			commands := len(g.sent(spec.Claim))
			g.clearActions()
			apply, release, err := r.PrepareHarnessStart(g.ctx, *first, 2, func(context.Context) (runtime.Backend, error) { return spec.Backend, nil })
			if release != nil {
				release()
			}
			if selection == "unchanged" {
				if err != nil || apply == nil || release == nil {
					t.Fatalf("the unchanged selection was not held: %v", err)
				}
			} else if !errors.Is(err, runtime.ErrHarnessUnconfirmed) || release != nil || apply != nil {
				t.Errorf("missing Claude selection returned %v, apply %t, held %t", err, apply != nil, release != nil)
			}
			err = machine.Handle(g.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *first, Kind: runtime.StaleAddress, At: rigNow}})
			for _, got := range []supervise.Claim{machine.Claim(), store.claim} {
				if err == nil || got.LastStartFailure == "" || got.Generation != 1 || got.Locator == nil || got.Locator.Incarnation != first.Incarnation || got.Session != c.Session || got.SessionFile != c.SessionFile || got.Enrollment == nil || *got.Enrollment != *c.Enrollment {
					t.Errorf("relaunch returned %v, generation %d, locator %t, enrollment %t, failure %q", err, got.Generation, got.Locator != nil, got.Enrollment != nil, got.LastStartFailure)
				}
			}
			if state, connected := r.launchers.State(spec.Claim, first.Sandbox.PodUID); !connected || state.Child == nil || state.Child.Generation != 1 || len(g.writes()) != 0 {
				t.Errorf("the incumbent changed, connected %t, child %v, writes %v", connected, state.Child, g.writes())
			}
			for _, frame := range g.sent(spec.Claim)[commands:] {
				switch frame.(type) {
				case shimwire.LauncherPrepareHarness, shimwire.LauncherDiscardHarness:
					if selection == "unchanged" {
						continue
					}
				}
				t.Fatalf("unexpected command %T", frame)
			}
		})
	}
}

func TestRuntimeDefaultSurvivesLauncherLoss(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"no hello", "last reporter disconnected", "only sibling", "other pod", "default vanished"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withTestBootTimeout())
			runtimeDefault(g)
			spec := workerSpec(t)
			machine, _, _ := supervisedSandboxMachine(t, g, spec)
			first := startSupervisedSandboxRole(t, g, machine, spec, resumeSession)
			c := machine.Claim()
			c.Enrollment = &supervise.Enrollment{ID: "serving", Incarnation: first.Incarnation}
			r := secondRuntime(t, g, moveStream)()
			switch state {
			case "last reporter disconnected":
				g.connectRunning(spec.Claim, 1)
				launcherSessionOf(g, spec.Claim).Close()
			case "default vanished":
				g.defaultOMP = nil
				g.connectRunning(spec.Claim, 1)
			case "only sibling":
				g.connect(rootToken)
			case "other pod":
				other := r.launchers.Accept(spec.Claim, launcherIssue(spec.Claim), rigNow, shimwire.LauncherHello{PodUID: "another-pod", LauncherID: "other"})
				defer other.Close()
			}
			machine, store, _ := restoredSandboxMachine(t, g, spec, c)
			commands := len(g.sent(spec.Claim))
			g.clearActions()
			err := machine.Handle(g.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *first, Kind: runtime.StaleAddress, At: rigNow}})
			for _, got := range []supervise.Claim{machine.Claim(), store.claim} {
				if err == nil || got.LastStartFailure == "" || got.Generation != 1 || got.Locator == nil || got.Locator.Incarnation != first.Incarnation || got.Session != c.Session || got.Enrollment == nil || *got.Enrollment != *c.Enrollment || len(g.writes()) != 0 || len(g.sent(spec.Claim)) != commands {
					t.Fatalf("relaunch returned %v, generation %d, enrollment %v, failure %q, writes %v, commands %d", err, got.Generation, got.Enrollment, got.LastStartFailure, steps(t, g.writes(), first.Sandbox.Name), len(g.sent(spec.Claim))-commands)
				}
			}
		})
	}
}

func TestRuntimeDefaultProtectsUnreachablePodAtRestart(t *testing.T) {
	t.Parallel()
	for _, evidence := range []string{"recorded", "missing", "wrong UID", "tree moved"} {
		t.Run(evidence, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withTestBootTimeout())
			runtimeDefault(g)
			first := g.spawn(rootSpec(t))
			g.launcher(workerToken)
			spec := workerSpec(t)
			s := g.sandbox(first.Sandbox.Name)
			switch evidence {
			case "missing", "wrong UID":
				var mode *string
				if evidence == "wrong UID" {
					other := "installed/another-pod"
					mode = &other
				}
				if _, err := g.r.mergePatch(g.ctx, s, "", map[string]*string{"legion.dev/launcher-image": mode}, false); err != nil {
					t.Fatal(err)
				}
			case "tree moved":
				spec.Tree = "LEGION-209"
			}
			r := secondRuntime(t, g, moveStream)()
			g.clearActions()
			_, err := r.Spawn(g.ctx, spec)
			if !errors.Is(err, runtime.ErrSiblingInUse) || len(g.writes()) != 0 {
				t.Fatalf("fresh launch over an unreachable pod returned %v and wrote %v", err, steps(t, g.writes(), first.Sandbox.Name))
			}
		})
	}
}

func TestRetiredStreamPreflightChecksTheOtherRolesPriorSelection(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	old := g.spawn(rootSpec(t))
	secondRuntime(t, g, func(o *Options) {
		o.Pod.Env = map[string]string{"LEGION_HARNESS_OMP_VERSION": "1.2.3", "LEGION_HARNESS_OMP_SHA256": strings.Repeat("a", 64)}
	})()
	runtimeDefault(g)
	g.defaultOMP = nil
	sibling := g.spawn(workerSpec(t))
	if old.Sandbox.PodUID != sibling.Sandbox.PodUID || lastStart(t, g, workerToken).PreparedHarness == "" {
		t.Fatal("expected a selected role beside the installed role")
	}
	r := secondRuntime(t, g, moveStream)()
	g.clearActions()
	if _, _, err := r.PrepareHarnessStart(g.ctx, old, 2, func(context.Context) (runtime.Backend, error) { return runtime.BackendOmp, nil }); !errors.Is(err, runtime.ErrHarnessUnconfirmed) || len(g.writes()) != 0 {
		t.Fatalf("the installed role's preflight allowed retirement beside a selected role: %v", err)
	}
}

func TestPriorLaunchControlsRetiredStreamReplacement(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"worker", "controller", "no receipt", "wrong generation", "selected", "selected with peer", "removed pin", "installed record"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			selected := strings.HasPrefix(state, "removed") || strings.HasPrefix(state, "selected")
			g := newRig(t, nil, withTestBootTimeout(), withOptions(func(o *Options) {
				if selected {
					o.Pod.Env = map[string]string{"LEGION_HARNESS_OMP_VERSION": "1.2.3", "LEGION_HARNESS_OMP_SHA256": strings.Repeat("a", 64)}
				}
			}))
			runtimeDefault(g)
			g.defaultOMP = nil
			spec, resume := workerSpec(t), resumeSession
			if state == "controller" {
				spec, resume = controllerSpec(t), controllerSession
			}
			old := g.spawn(spec)
			start := lastStart(t, g, spec.Claim)
			if (start.PreparedHarness != "") != selected {
				t.Fatalf("unexpected preparation on the old daemon: %q", start.ID)
			}
			name := old.Sandbox.Name
			if !strings.HasPrefix(state, "removed") && state != "installed record" {
				record, err := g.r.launchRecord(spec.Role, addressRecord{Generation: spec.Generation}, false, spec.RoleProfile())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := g.r.mergePatch(g.ctx, g.sandbox(name), "", map[string]*string{launcherImageAnnotation: nil, addressesAnnotation(spec.Role): &record}, false); err != nil {
					t.Fatal(err)
				}
			}
			imageID := "sha256:" + strings.Repeat("a", 64)
			g.update(g.pod(name), func(p *corev1.Pod) { p.Status.ContainerStatuses[0].ImageID = imageID })
			r := secondRuntime(t, g, moveStream)()
			switch state {
			case "selected with peer":
				peer := g.spawn(childSpec(t))
				g.update(g.pod(peer.Sandbox.Name), func(p *corev1.Pod) { p.Status.ContainerStatuses[0].ImageID = imageID })
			case "removed pin", "installed record":
			default:
				initial := launcherFirstState(1)
				if state != "no receipt" {
					initial.LastStart = &shimwire.LauncherStartResult{ID: start.ID, OK: true, RunningGeneration: 1}
					if state == "wrong generation" {
						initial.LastStart.RunningGeneration++
					}
				}
				g.connectWithState(spec.Claim, initial)
			}
			g.clearActions()
			secret := roleSecretName(name, spec.Role)
			prior := g.secret(secret).DeepCopy()
			apply, release, err := r.PrepareHarnessStart(g.ctx, old, 2, func(context.Context) (runtime.Backend, error) { return runtime.BackendOmp, nil })
			if release != nil {
				release()
				t.Fatal("an unselected replacement requested preparation")
			}
			if state != "worker" && state != "controller" && state != "installed record" {
				if err == nil || len(g.writes()) != 0 {
					t.Errorf("unconfirmed prior start allowed preflight: %v", err)
				}
				if _, err := r.Spawn(g.ctx, rootSpec(t)); !errors.Is(err, runtime.ErrSiblingInUse) || len(g.writes()) != 0 {
					t.Fatalf("unconfirmed prior start allowed a launch: %v, %d writes", err, len(g.writes()))
				}
				if string(g.pod(name).UID) != old.Sandbox.PodUID || !maps.EqualFunc(prior.Data, g.secret(secret).Data, slices.Equal[[]byte]) {
					t.Fatal("refusal changed the incumbent pod or role Secret")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "next-boot", resume
			next, err := r.Resume(apply(g.ctx), &old, spec)
			if err != nil || next.Sandbox == nil || next.Sandbox.PodUID == old.Sandbox.PodUID || lastStart(t, g, spec.Claim).ResumeFile != resume || connectOf(t, g.pod(name), g.pod(name).Spec.Containers[0].Name) != movedStreamURL {
				t.Fatalf("the installed role did not resume on the new endpoint: %+v, %v", next, err)
			}
		})
	}
}

func TestEquivalentWorkerCommandsPrepareTheImageDefault(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/opt/omp/bin/./omp", "/opt//omp/bin/omp", "/opt/legion/lib/omp-runtime", "/opt/tools/another-agent"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(func(o *Options) { o.Agent = []string{path, "--custom-arg"} }))
			runtimeDefault(g)
			loc := g.spawn(workerSpec(t))
			start := lastStart(t, g, workerToken)
			custom := path == "/opt/tools/another-agent"
			if (start.PreparedHarness == "") != custom || !slices.Contains(start.Argv, "--custom-arg") || custom && start.AgentExecutable != path {
				t.Fatalf("start uses %q, prepared %t, expected custom %t and the original argument", start.AgentExecutable, start.PreparedHarness != "", custom)
			}
			if custom {
				apply, release, err := g.r.PrepareHarnessStart(g.ctx, loc, 2, func(context.Context) (runtime.Backend, error) { return runtime.BackendOmp, nil })
				if err != nil || apply == nil || release != nil {
					t.Fatalf("an unprepared custom executable could not relaunch: %v", err)
				}
			}
		})
	}
}

func restartWarmGuest(t *testing.T, g *rig, guest *sandbox, uid types.UID) {
	t.Helper()
	secondRuntime(t, g, func(o *Options) { o.Sandbox = g.opts.Sandbox })()
	g.connectPool(guest.Name, uid)
	g.eventually("the reconnected pool launcher to read requests", func() bool {
		p := g.r.pool.session(guest.Name, string(uid))
		if p == nil {
			return false
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.write != nil
	})
	if g.r.sandboxOf(rootToken) != guest.Name || launcherSessionOf(g, rootToken) != nil {
		t.Fatal("the new daemon must find the assigned guest before any role reconnects")
	}
}

func TestWarmAssignmentSurvivesAnAmbiguousLabelReply(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"sandbox", "pod"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			g := newWarmRig(t, 2, withTestBootTimeout())
			guests := g.awaitReadyGuests(2)
			first := guests[0]
			spec := rootSpec(t)
			g.launcher(spec.Claim)
			var fired atomic.Bool
			if fault == "sandbox" {
				apply := applySandboxPatches(generationTracker{g.dyn.Tracker()})
				g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					patch := a.(k8stesting.PatchAction)
					if patch.GetName() != first.Name || !strings.Contains(string(patch.GetPatch()), labelPatchPath(labelIssue)) || fired.Swap(true) {
						return false, nil, nil
					}
					if _, _, err := apply(a); err != nil {
						return true, nil, err
					}
					return true, nil, apierrors.NewTooManyRequests("assignment reply lost", 0)
				})
			} else {
				g.kube.PrependReactor("patch", "pods", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					if a.(k8stesting.PatchAction).GetName() != first.Name || fired.Swap(true) {
						return false, nil, nil
					}
					return true, nil, apierrors.NewConflict(corev1.Resource("pods"), first.Name, errors.New("pod label refused"))
				})
			}
			loc, err := g.r.Spawn(g.ctx, spec)
			if !fired.Load() || g.sandbox(first.Name).Labels[labelIssue] != testTree || g.sandbox(guests[1].Name).Labels[labelIssue] == testTree {
				t.Fatalf("expected one durable assignment to %s, fault %t, assignments %q and %q", first.Name, fired.Load(), g.sandbox(first.Name).Labels[labelIssue], g.sandbox(guests[1].Name).Labels[labelIssue])
			}
			if err != nil {
				loc, err = g.r.Spawn(g.ctx, spec)
			}
			if err != nil || loc.Sandbox == nil || loc.Sandbox.Name != first.Name || len(g.adoptionsOf(guests[1].Name)) != 0 {
				t.Fatalf("did not resume the original assignment: %+v, %v", loc, err)
			}
		})
	}
}

func TestWarmAssignmentSurvivesAnUnreadableLabelReply(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"disconnected", "restart", "not applied", "repository moved"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			hold, release := make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			defer resume()
			g := newWarmRig(t, 2, withTestBootTimeout(), withHeldSandboxInformer(hold, release))
			guests := g.awaitReadyGuests(2)
			first, spare := guests[0], guests[1]
			spec := rootSpec(t)
			g.launcher(spec.Claim)
			apply := applySandboxPatches(generationTracker{g.dyn.Tracker()})
			var lost, unreadable atomic.Bool
			g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				patch := a.(k8stesting.PatchAction)
				if patch.GetName() != first.Name || !strings.Contains(string(patch.GetPatch()), labelPatchPath(labelIssue)) || lost.Swap(true) {
					return false, nil, nil
				}
				if state != "not applied" {
					if _, _, err := apply(a); err != nil {
						return true, nil, err
					}
				}
				return true, nil, errors.New("assignment reply lost")
			})
			g.dyn.PrependReactor("get", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if a.(k8stesting.GetAction).GetName() == first.Name && lost.Load() && !unreadable.Swap(true) {
					return true, nil, errors.New("assignment read failed")
				}
				return false, nil, nil
			})
			close(hold)
			if _, err := g.r.Spawn(g.ctx, spec); err == nil || !lost.Load() || !unreadable.Load() {
				t.Fatalf("both the assignment reply and its read must fail: %v", err)
			}
			assigned := g.sandbox(first.Name).Labels[labelIssue] == testTree
			if assigned != (state != "not applied") || g.sandbox(spare.Name).Labels[labelIssue] != "" {
				t.Fatal("unexpected assignment before retry")
			}
			uid := g.pod(first.Name).UID
			if assigned {
				g.r.pool.session(first.Name, string(uid)).close()
				if state == "restart" {
					secondRuntime(t, g, func(o *Options) { o.Sandbox = g.opts.Sandbox })()
					g.connectPool(spare.Name, g.pod(spare.Name).UID)
				}
				if state == "repository moved" {
					spec.Repository = otherOfRecordedOwner
					if g.r.warmPoolSize(spec.Repository) != 0 {
						t.Fatal("the new repository must have no warm pool")
					}
					g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
						patch := a.(k8stesting.PatchAction)
						if patch.GetName() == first.Name && modePatched(t, string(patch.GetPatch()), modeSuspended) {
							resume()
						}
						return false, nil, nil
					})
					loc, err := g.r.Spawn(g.ctx, spec)
					if g.sandbox(SandboxName(spec.Claim)) != nil || g.sandbox(spare.Name).Labels[labelIssue] != "" || len(g.adoptionsOf(first.Name)) != 0 {
						t.Fatalf("the moved repository created a second Sandbox beside %s: %+v, %v", first.Name, loc, err)
					}
					if err != nil || loc.Sandbox == nil || loc.Sandbox.Name != first.Name || loc.Sandbox.PodUID == string(uid) || poolGuestSpec(g.pod(first.Name).Spec) {
						t.Fatalf("could not rebuild the original assignment for the new repository: %+v, %v", loc, err)
					}
					if repo := fetchRepositoryName(g.pod(first.Name)); repo != spec.Repository.String() {
						t.Fatalf("the rebuilt pod fetches %q, want %s", repo, spec.Repository)
					}
					return
				}
				if state == "disconnected" {
					if cached, err := g.r.storedSandbox(first.Name); err != nil || cached == nil || cached.Labels[labelIssue] != "" {
						t.Fatalf("expected stale informer: %v", err)
					}
					unavailable := errors.New("assignment list unavailable")
					var failed atomic.Bool
					g.dyn.PrependReactor("list", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
						selector := a.(k8stesting.ListAction).GetListRestrictions().Labels
						if strings.Contains(selector.String(), labelIssue+"=") && !failed.Swap(true) {
							return true, nil, unavailable
						}
						return false, nil, nil
					})
					if _, err := g.r.Spawn(g.ctx, spec); !errors.Is(err, unavailable) || g.sandbox(spare.Name).Labels[labelIssue] != "" || g.sandbox(SandboxName(spec.Claim)) != nil {
						t.Fatalf("an unreadable assignment permitted another pod: %v", err)
					}
				}
				if ready := g.awaitReadyGuests(1); ready[0].Name != spare.Name {
					t.Fatalf("expected %s to be the next eligible guest", spare.Name)
				}
				if _, err := g.r.Spawn(g.ctx, spec); !errors.Is(err, runtime.ErrSiblingInUse) || g.sandbox(spare.Name).Labels[labelIssue] != "" || len(g.adoptionsOf(spare.Name)) != 0 {
					t.Fatalf("disconnected retry returned %v, assignments %q and %q", err, g.sandbox(first.Name).Labels[labelIssue], g.sandbox(spare.Name).Labels[labelIssue])
				}
				g.connectPool(first.Name, uid)
			}
			resume()
			g.eventually("the assignment read to reach the informer", func() bool {
				s, err := g.r.storedSandbox(first.Name)
				return err == nil && s != nil && s.ResourceVersion == g.sandbox(first.Name).ResourceVersion
			})
			loc, err := g.r.Spawn(g.ctx, spec)
			if err != nil || loc.Sandbox == nil || loc.Sandbox.Name != first.Name || loc.Sandbox.PodUID != string(uid) || g.sandbox(spare.Name).Labels[labelIssue] != "" {
				t.Fatalf("original guest was not usable after retry: %+v, %v", loc, err)
			}
		})
	}
}

func TestDuplicateWarmAssignmentsRefuseEveryLaunch(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 2, withTestBootTimeout())
	guests := g.awaitReadyGuests(2)
	spec := rootSpec(t)
	for _, guest := range guests[:2] {
		if _, err := g.r.labelGuest(g.ctx, guest, spec.Issue); err != nil {
			t.Fatal(err)
		}
	}
	g.eventually("both assignments in the index", func() bool {
		found, err := g.r.sandboxes.GetIndexer().ByIndex(poolIssueIndex, labelValue(spec.Issue))
		return err == nil && len(found) == 2
	})
	if name, err := g.r.issueSandbox(spec.Issue); !errors.Is(err, runtime.ErrSiblingInUse) || name != "" || g.r.sandboxOf(spec.Claim) != "" {
		t.Errorf("ambiguous issue resolved to %q / %q: %v", name, g.r.sandboxOf(spec.Claim), err)
	}
	g.launcher(spec.Claim)
	g.clearActions()
	loc, err := g.r.Spawn(g.ctx, spec)
	if !errors.Is(err, runtime.ErrSiblingInUse) || loc.Sandbox != nil || len(g.adoptionsOf(guests[0].Name))+len(g.adoptionsOf(guests[1].Name)) != 0 || g.sandbox(SandboxName(spec.Claim)) != nil {
		t.Fatalf("launched into an ambiguous assignment: %+v, %v", loc, err)
	}
	for _, write := range g.writes() {
		if write.name == guests[0].Name || write.name == guests[1].Name || strings.HasPrefix(write.name, guests[0].Name+"-") || strings.HasPrefix(write.name, guests[1].Name+"-") {
			t.Fatalf("changed an ambiguous assignment: %v", write)
		}
	}
}

func TestOneIndexedAssignmentCannotHideAnother(t *testing.T) {
	t.Parallel()
	hold, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	g := newWarmRig(t, 2, withTestBootTimeout(), withHeldSandboxInformer(hold, release))
	guests := g.awaitReadyGuests(2)
	spec := rootSpec(t)
	if _, err := g.r.labelGuest(g.ctx, guests[0], spec.Issue); err != nil {
		t.Fatal(err)
	}
	g.eventually("the first assignment", func() bool { return g.r.sandboxOf(spec.Claim) == guests[0].Name })
	close(hold)
	if _, err := g.r.labelGuest(g.ctx, guests[1], spec.Issue); err != nil {
		t.Fatal(err)
	}
	g.clearActions()
	_, err := g.r.Spawn(g.ctx, spec)
	if !errors.Is(err, runtime.ErrSiblingInUse) || g.sandbox(guests[0].Name).Labels[labelTree] != "" || len(g.adoptionsOf(guests[0].Name)) != 0 {
		t.Fatalf("modified the first assignment even though the API had two: %v, writes %v", err, g.writes())
	}
}

func TestUnpooledRepositoryWithNoAssignmentUsesItsOwnSandbox(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	spare := g.awaitReadyGuests(1)[0]
	spec := rootSpec(t)
	spec.Repository = otherOfRecordedOwner
	loc := g.spawn(spec)
	if loc.Sandbox.Name != SandboxName(spec.Claim) || g.sandbox(spare.Name).Labels[labelIssue] != "" || len(g.adoptionsOf(spare.Name)) != 0 {
		t.Fatalf("an unpooled issue took a warm assignment: %+v", loc)
	}
}

func TestFirstWarmStartWaitsForTheLeakCheckBeforeRecordingAddresses(t *testing.T) {
	t.Parallel()
	source := &fakeLeakCheck{err: errors.New("leak check unavailable")}
	g := newWarmRig(t, 1, withTestBootTimeout(), withLeakCheckHello(testLeakCheckTag, false), withOptions(func(o *Options) { o.LeakCheck = source }))
	runtimeDefault(g)
	guest := g.awaitReadyGuests(1)[0]
	uid := g.pod(guest.Name).UID
	spec := rootSpec(t)
	g.launcher(spec.Claim)
	if _, err := g.r.Spawn(g.ctx, spec); err == nil || !strings.Contains(err.Error(), "serve the shared public leak check") || len(source.reads()) == 0 || startsTo(g, spec.Claim) != 0 || len(g.adoptionsOf(guest.Name)) != 1 {
		t.Fatalf("expected an adopted guest to fail its leak check before Start: %v, reads %v, frames %v", err, source.reads(), frameTypes(g.sent(spec.Claim)))
	}
	s := g.sandbox(guest.Name)
	if mode := s.Annotations[launcherImageAnnotation]; mode != boundGuest+string(uid) || s.Annotations[addressesAnnotation(spec.Role)] != "" {
		t.Errorf("the failed check lost the pending assignment: mode %q", mode)
	}
	secondRuntime(t, g, func(o *Options) {
		o.Sandbox = g.opts.Sandbox
		o.LeakCheck = servedLeakCheck()
		moveStream(o)
	})()
	if g.r.pool.session(guest.Name, string(uid)) != nil || launcherSessionOf(g, spec.Claim) != nil {
		t.Fatal("the retired launchers unexpectedly reconnected")
	}
	loc, err := g.r.Spawn(g.ctx, spec)
	if err != nil || loc.Sandbox == nil || loc.Sandbox.Name != guest.Name || loc.Sandbox.PodUID == string(uid) || poolGuestSpec(g.pod(guest.Name).Spec) || len(g.adoptionsOf(guest.Name)) != 1 || startsTo(g, spec.Claim) != 1 {
		t.Fatalf("cold retry of the original assignment: %+v, %v, frames %v", loc, err, frameTypes(g.sent(spec.Claim)))
	}
}

func TestOnlyAnUnstartedWarmAssignmentCanFallBackToAColdPod(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"provisioning", "bound", "changed roles", "wrong UID", "ambiguous", "address reply lost", "serving"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			g := newWarmRig(t, 1, withTestBootTimeout())
			runtimeDefault(g)
			guest := g.awaitReadyGuests(1)[0]
			pod := g.pod(guest.Name)
			spec := rootSpec(t)
			g.launcher(spec.Claim)
			var interrupted atomic.Bool
			apply := applySandboxPatches(generationTracker{g.dyn.Tracker()})
			g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				patch := a.(k8stesting.PatchAction)
				if patch.GetName() != guest.Name || !strings.Contains(string(patch.GetPatch()), "bound/"+string(pod.UID)) || interrupted.Swap(true) {
					return false, nil, nil
				}
				if state == "bound" {
					if _, _, err := apply(a); err != nil {
						return true, nil, err
					}
				}
				return true, nil, errors.New("lost adoption progress reply")
			})
			if _, err := g.r.Spawn(g.ctx, spec); err == nil || !interrupted.Load() || len(g.adoptionsOf(guest.Name)) != 0 {
				t.Fatalf("expected an interruption before delivery: %v", err)
			}
			refill := g.awaitReadyGuests(1, guest.UID)[0]
			switch state {
			case "wrong UID":
				g.update(pod, func(p *corev1.Pod) { p.UID = "replacement" })
			case "changed roles":
				g.store.plan(testTree, map[claim.Agent]claim.Role{"implementer-2": claim.RoleImplementer})
			case "ambiguous":
				if _, err := g.r.mergePatch(g.ctx, g.sandbox(guest.Name), "", map[string]*string{launcherImageAnnotation: nil}, false); err != nil {
					t.Fatal(err)
				}
			case "address reply lost":
				var recorded atomic.Bool
				g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					patch := a.(k8stesting.PatchAction)
					if patch.GetName() != guest.Name || !strings.Contains(string(patch.GetPatch()), labelPatchEscape.Replace(addressesAnnotation(spec.Role))) && !strings.Contains(string(patch.GetPatch()), addressesAnnotation(spec.Role)) || recorded.Swap(true) {
						return false, nil, nil
					}
					if _, _, err := apply(a); err != nil {
						return true, nil, err
					}
					return true, nil, errors.New("address record reply lost")
				})
				if _, err := g.r.Spawn(g.ctx, spec); err == nil || !recorded.Load() || startsTo(g, spec.Claim) != 0 || g.sandbox(guest.Name).Annotations[addressesAnnotation(spec.Role)] == "" {
					t.Fatalf("expected durable addresses but no Start: %v", err)
				}
			case "serving":
				if _, err := g.r.Spawn(g.ctx, spec); err != nil {
					t.Fatal(err)
				}
			}
			if state != "changed roles" {
				secondRuntime(t, g, func(o *Options) {
					o.Sandbox = g.opts.Sandbox
					moveStream(o)
				})()
				g.eventually("a refill on the new stream", func() bool {
					for _, fresh := range g.r.storedGuests() {
						if fresh.UID != refill.UID && fresh.UID != guest.UID && fresh.mode() == modeRunning {
							return true
						}
					}
					return false
				})
			}
			delivered := len(g.adoptionsOf(guest.Name))
			g.clearActions()
			loc, err := g.r.Spawn(g.ctx, spec)
			if state == "wrong UID" || state == "ambiguous" || state == "address reply lost" || state == "serving" {
				if !errors.Is(err, runtime.ErrSiblingInUse) || len(g.writes()) != 0 || len(g.adoptionsOf(guest.Name)) != delivered {
					t.Fatalf("unconfirmed guest changed: %v, writes %v", err, g.writes())
				}
				return
			}
			if err != nil || loc.Sandbox == nil || loc.Sandbox.Name != guest.Name || loc.Sandbox.PodUID == string(pod.UID) || poolGuestSpec(g.pod(guest.Name).Spec) || len(g.adoptionsOf(guest.Name)) != 0 {
				t.Fatalf("expected a cold replacement of %s, got %+v, %v, %d deliveries", pod.UID, loc, err, len(g.adoptionsOf(guest.Name)))
			}
			if state == "changed roles" && !slices.Contains(builtRoles(g.pod(guest.Name).Spec), "implementer-2") {
				t.Fatal("new pod lacks the planned role")
			}
		})
	}
}

func admitWarmPool(t *testing.T, g *rig, s *sandbox, displaced, uid string) *poolSession {
	t.Helper()
	pool := g.secret(poolSecretName(s.Name))
	if uid == "" || uid == displaced || pool == nil || len(pool.Data[LauncherTokenFile]) == 0 {
		t.Fatal("missing pool identity")
	}
	hello := shimwire.LauncherHello{Sandbox: s.Name, PodUID: displaced, Pool: true, Token: string(pool.Data[LauncherTokenFile]), LauncherID: "pool-" + uid}
	resolve := g.r.LauncherResolver()
	if h, _, why := resolve(hello); h != nil || why == "" {
		t.Fatal("admitted the displaced Pod")
	}
	hello.PodUID = uid
	h, _, why := resolve(hello)
	if h == nil {
		t.Fatal(why)
	}
	session := h.(*poolSession)
	g.servePool(s.Name, session)
	g.eventually("the admitted pool writer", func() bool { return g.r.pool.session(s.Name, uid) == session })
	return session
}

func recreateWarmPool(t *testing.T, g *rig, s *sandbox, original string, restart bool) string {
	t.Helper()
	uid := g.recreatePod(s.Name, original)
	g.eventually("the recreated pool writer", func() bool { return g.r.pool.session(s.Name, uid) != nil })
	if restart {
		secondRuntime(t, g, func(o *Options) { o.Sandbox = g.opts.Sandbox })()
	}
	p := g.r.storedPod(s.Name)
	if !ownedBy(p, s.UID) || string(p.UID) != uid || !poolGuestSpec(p.Spec) || p.Labels[labelIssue] != testTree || g.r.sandboxOf(rootToken) != s.Name {
		t.Fatal("the controller did not recreate the assigned pool Pod")
	}
	admitWarmPool(t, g, s, original, uid)
	return uid
}

func admitAssignedRole(t *testing.T, g *rig, name, uid string) *launcherconn.Session {
	t.Helper()
	hello := rigLauncherHello(g, name, uid, claim.RoleArchitect)
	hello.DefaultOMP = g.defaultOMP
	hello.PreparesHarnesses = true
	hello.CredentialWait = true
	hello.GitHubFileHandoff = true
	h, _, why := g.r.LauncherResolver()(hello)
	if h == nil {
		t.Fatalf("role on %s: %s", uid, why)
	}
	session := h.(*launcherconn.Session)
	if session.Token != rootToken || session.Issue != testTree || session.PodUID != uid {
		t.Fatal("unexpected role identity")
	}
	g.serveRole(session, shimwire.LauncherState{})
	return session
}

func TestWarmPoolReplacementCannotUseIssuedRoles(t *testing.T) {
	for _, started := range []bool{false, true} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("started=%t/restart=%t", started, restart), func(t *testing.T) {
				g := newWarmRig(t, 1, withTestBootTimeout())
				runtimeDefault(g)
				guest := g.awaitReadyGuests(1)[0]
				original := string(g.pod(guest.Name).UID)
				pool := admitWarmPool(t, g, guest, "displaced", original)
				if !started {
					g.prepareHarness = func(_ string, cmd shimwire.LauncherPrepareHarness) shimwire.LauncherPrepareHarnessResult {
						return shimwire.LauncherPrepareHarnessResult{ID: cmd.ID, Error: "interrupted after adoption"}
					}
				}
				spec := rootSpec(t)
				result := spawnAsync(g, spec)
				g.eventually("a committed adoption before role admission", func() bool {
					frames := g.adoptionsOf(guest.Name)
					if len(frames) != 1 {
						return false
					}
					digest, err := frameDigest(frames[0])
					return err == nil && pool.tookDigest(digest) && g.r.sandboxOf(rootToken) == guest.Name
				})
				first := g.adoptionsOf(guest.Name)[0]
				if err := adoptionSecretsHeld(g, g.sandbox(guest.Name), first); err != nil {
					t.Fatal(err)
				}
				role := admitAssignedRole(t, g, guest.Name, original)
				originalCredential := credentialFromSecret(g.secret(roleSecretName(guest.Name, spec.Role))).hash
				if !role.MatchesCredential(originalCredential) {
					t.Fatal("admitted launcher did not use the serving credential")
				}
				initial := awaitLaunch(t, result)
				owner := g.sandbox(guest.Name)
				launches := startsTo(g, rootToken)
				if started {
					if initial.err != nil || initial.loc.Sandbox == nil || initial.loc.Sandbox.PodUID != original || launches != 1 || owner.issuedGuest() || owner.Annotations[addressesAnnotation(spec.Role)] == "" {
						t.Fatalf("missing serving role: starts=%d err=%v", launches, initial.err)
					}
					g.eventually("the original running child", func() bool {
						state, ok := g.r.launchers.State(rootToken, original)
						return ok && state.Child != nil && state.Child.Generation == spec.Generation && state.Child.PID > 0
					})
				} else if initial.err == nil || !strings.Contains(initial.err.Error(), "interrupted after adoption") || launches != 0 || !owner.issuedGuest() || owner.Annotations[launcherImageAnnotation] != boundGuest+original || owner.Annotations[addressesAnnotation(spec.Role)] != "" {
					t.Fatalf("not interrupted after delivery: starts=%d err=%v", launches, initial.err)
				}
				g.awaitReadyGuests(1, guest.UID)
				frames := g.adoptionsOf(guest.Name)
				last := frames[len(frames)-1]
				digest, err := frameDigest(last)
				if err != nil || !pool.tookDigest(digest) || last.Issue != spec.Issue || last.Roles[string(spec.Role)].LauncherToken != first.Roles[string(spec.Role)].LauncherToken {
					t.Fatal("lost the last committed adoption")
				}
				replacement := recreateWarmPool(t, g, guest, original, restart)
				wantBound(t, g, guest.Name, original, claim.Roles...)
				g.clearActions()
				hello := rigLauncherHello(g, guest.Name, replacement, spec.Role)
				if hello.Token == "" || hello.Token != last.Roles[string(spec.Role)].LauncherToken {
					t.Fatal("the previously delivered credential changed")
				}
				h, _, reason := g.r.LauncherResolver()(hello)
				if h != nil || reason == "" || len(g.writes()) != 0 {
					t.Fatalf("original=%s admitted=%s previously delivered role accepted=%t writes=%d adoptions=%d starts=%d", original, replacement, h != nil, len(g.writes()), len(frames), launches)
				}
				if err := g.r.bindCurrentPod(guest.Name, guest.UID, types.UID(replacement), spec.Role, originalCredential); !errors.Is(err, errNotBindable) || len(g.writes()) != 0 {
					t.Fatalf("rebound the role under the Pod turn: %v, %d writes", err, len(g.writes()))
				}
				g.r.pushAdoptions(g.ctx)
				loc, err := g.r.Spawn(g.ctx, spec)
				t.Logf("original=%s admitted=%s prior adoptions=%d prior starts=%d writes=%d new adoptions=%d new starts=%d held=%t", original, replacement, len(frames), launches, len(g.writes()), len(g.adoptionsOf(guest.Name))-len(frames), startsTo(g, rootToken)-launches, errors.Is(err, runtime.ErrSiblingInUse))
				if !errors.Is(err, runtime.ErrSiblingInUse) || loc.Sandbox != nil || len(g.writes()) != 0 || len(g.adoptionsOf(guest.Name)) != len(frames) || startsTo(g, rootToken) != launches || g.sandbox(guest.Name).UID != guest.UID || string(g.pod(guest.Name).UID) != replacement {
					t.Fatalf("the retry changed an issued assignment: %v", err)
				}
				wantBound(t, g, guest.Name, original, claim.Roles...)
				if started {
					// A restart replaces the registry. The original session still owns the child.
					state, ok := role.CurrentState()
					if !ok || state.Child == nil || state.Child.Generation != spec.Generation || state.Child.PID <= 0 || commandsOf(g.sent(rootToken)) != "start 1" {
						t.Fatal("displaced the previously serving child")
					}
				}
			})
		}
	}
}

func retryRecreatedPool(t *testing.T, g *rig, guest *sandbox, original string, restart bool, fault string) runtime.Locator {
	t.Helper()
	spec := rootSpec(t)
	owner := g.sandbox(guest.Name)
	if !provisioningFor(owner.Annotations[launcherImageAnnotation], original, spec.Issue) || owner.issuedGuest() || owner.Annotations[addressesAnnotation(spec.Role)] != "" || g.secret(secretName(guest.Name)) != nil || startsTo(g, rootToken) != 0 || len(g.adoptionsOf(guest.Name)) != 0 {
		t.Fatal("expected an interruption before provisioning or delivery")
	}
	for _, role := range templateRoles(owner) {
		if g.secret(roleSecretName(guest.Name, role)) != nil {
			t.Fatal("found an earlier role credential")
		}
	}
	replacement := recreateWarmPool(t, g, guest, original, restart)
	switch fault {
	case "rival":
		if err := g.dyn.Tracker().Create(sandboxGVR, lateColdCreate(t), testNamespace); err != nil {
			t.Fatal(err)
		}
	case "release":
		g.r.projectReleaseHolds = func() bool { return true }
	}
	g.clearActions()
	if fault != "wrong UID" {
		want := runtime.ErrSiblingInUse
		if fault == "release" {
			want = runtime.ErrProjectReleased
		}
		loc, err := g.r.Spawn(g.ctx, spec)
		t.Logf("original=%s admitted=%s writes=%d adoptions=%d starts=%d held=%t", original, replacement, len(g.writes()), len(g.adoptionsOf(guest.Name)), startsTo(g, rootToken), errors.Is(err, want))
		if !errors.Is(err, want) || loc.Sandbox != nil || len(g.writes()) != 0 || len(g.adoptionsOf(guest.Name)) != 0 || startsTo(g, rootToken) != 0 || string(g.pod(guest.Name).UID) != replacement || g.sandbox(guest.Name).ResourceVersion != owner.ResourceVersion {
			t.Fatalf("a different pod reused the adoption: %v, %d writes", err, len(g.writes()))
		}
		if fault == "rival" {
			rival := g.sandbox(SandboxName(rootToken))
			if rival == nil || rival.UID != "late-cold" || rival.mode() != modeSuspended {
				t.Fatal("changed the competing owner")
			}
		}
		return loc
	}
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	g.commandsMu.Lock()
	g.holdStart = gate
	g.commandsMu.Unlock()
	result := spawnAsync(g, spec)
	var receiver string
	g.eventually("new bound issue Pod", func() bool {
		select {
		case done := <-result:
			t.Fatalf("launch returned before role admission: %v", done.err)
		default:
		}
		p := g.r.storedPod(guest.Name)
		if !ownedBy(p, guest.UID) || poolGuestSpec(p.Spec) || p.Labels[labelIssue] != spec.Issue {
			return false
		}
		secret := g.secret(roleSecretName(guest.Name, spec.Role))
		if secret == nil || secret.Annotations[launcherPodUIDAnnotation] != string(p.UID) {
			return false
		}
		receiver = string(p.UID)
		return receiver != "" && receiver != original && receiver != replacement && strings.HasPrefix(g.sandbox(guest.Name).Annotations[guestRebuild], issuedGuest+receiver+"/")
	})
	if launcherSessionOf(g, rootToken) != nil || startsTo(g, rootToken) != 0 {
		t.Fatal("an unauthenticated role took the launch")
	}
	if h, _, why := g.r.LauncherResolver()(rigLauncherHello(g, guest.Name, replacement, spec.Role)); h != nil || why == "" {
		t.Fatal("the suspended pool Pod acquired a new role")
	}
	role := admitAssignedRole(t, g, guest.Name, receiver)
	g.eventually("the admitted role to receive Start", func() bool {
		select {
		case done := <-result:
			t.Fatalf("launch returned before held Start: %v", done.err)
		default:
		}
		return startsTo(g, rootToken) > 0
	})
	if state, ok := g.r.launchers.State(rootToken, receiver); !ok || state.Child != nil || !g.r.launchers.Current(role) || commandsOf(g.sent(rootToken)) != "start 1" {
		t.Fatal("Start did not wait at the admitted receiver")
	}
	release()
	got := awaitLaunch(t, result)
	current := g.sandbox(guest.Name)
	if got.err != nil || got.loc.Sandbox == nil || got.loc.Sandbox.PodUID != receiver || got.loc.Sandbox.Name != guest.Name || current.UID != guest.UID || current.Labels[labelIssue] != spec.Issue || current.issuedGuest() || g.sandbox(SandboxName(rootToken)) != nil || len(g.adoptionsOf(guest.Name)) != 0 || commandsOf(g.sent(rootToken)) != "start 1" {
		t.Fatalf("recovery: receiver=%s starts=%d adoptions=%d err=%v", receiver, startsTo(g, rootToken), len(g.adoptionsOf(guest.Name)), got.err)
	}
	state, ok := g.r.launchers.State(rootToken, receiver)
	if !ok || state.Child == nil || state.Child.PID <= 0 || state.Child.Generation != spec.Generation || state.LastStart == nil || !state.LastStart.OK || state.LastStart.RunningGeneration != spec.Generation {
		t.Fatal("missing acknowledged running generation")
	}
	writes := g.writes()
	suspended := false
	bindings := map[string]bool{}
	for _, w := range writes {
		if w.name == guest.Name && w.verb == "patch" && strings.Contains(w.patch, suspendingGuest) && strings.Contains(w.patch, modeSuspended) {
			suspended = true
		}
		if secret, ok := w.object.(*corev1.Secret); ok && strings.HasPrefix(secret.Name, guest.Name+"-") {
			if !suspended {
				t.Fatal("wrote credentials before suspension")
			}
			if uid := secret.Annotations[launcherPodUIDAnnotation]; uid != "" {
				if uid != receiver {
					t.Fatalf("bound a role to %s", uid)
				}
				bindings[secret.Name] = true
			}
		}
	}
	t.Logf("original=%s admitted=%s receiver=%s writes=%d bound=%d adoptions=%d starts=%d held=1", original, replacement, receiver, len(writes), len(bindings), len(g.adoptionsOf(guest.Name)), startsTo(g, rootToken))
	if !suspended || len(bindings) != len(claim.Roles) || g.secret(secretName(guest.Name)).Annotations[adoptionRecordAnnotation] != "" {
		t.Fatal("missing suspension or independent issue credentials")
	}
	wantBound(t, g, guest.Name, receiver, claim.Roles...)
	return got.loc
}

func TestInterruptedWarmAdoptionRetriesOnlyOnItsPod(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"before provision", "create", "created without reply", "partial binding", "bound", "bound without reply", "wrong UID", "rival", "release"} {
		t.Run(fault, func(t *testing.T) {
			for _, restart := range []bool{false, true} {
				t.Run(fmt.Sprintf("restart=%t", restart), func(t *testing.T) {
					t.Parallel()
					g := newWarmRig(t, 1, withTestBootTimeout())
					runtimeDefault(g)
					guest := g.awaitReadyGuests(1)[0]
					pod := g.pod(guest.Name)
					spec := rootSpec(t)
					recreated := fault == "wrong UID" || fault == "rival" || fault == "release"
					if !recreated {
						g.launcher(spec.Claim)
					}
					var interrupted atomic.Bool
					if fault == "bound" || fault == "bound without reply" {
						apply := applySandboxPatches(generationTracker{g.dyn.Tracker()})
						g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
							patch := a.(k8stesting.PatchAction)
							if interrupted.Load() || patch.GetName() != guest.Name || !strings.Contains(string(patch.GetPatch()), "bound/"+string(pod.UID)) {
								return false, nil, nil
							}
							if fault == "bound without reply" {
								if _, _, err := apply(a); err != nil {
									return true, nil, err
								}
							}
							interrupted.Store(true)
							return true, nil, errors.New("interrupted adoption progress patch")
						})
					}
					var bindings atomic.Int32
					g.kube.PrependReactor("*", "*", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
						if interrupted.Load() {
							return false, nil, nil
						}
						switch fault {
						case "bound", "bound without reply":
							return false, nil, nil
						case "before provision":
							if !a.Matches("patch", "pods") || a.(k8stesting.PatchAction).GetName() != guest.Name {
								return false, nil, nil
							}
						case "partial binding":
							if !a.Matches("update", "secrets") {
								return false, nil, nil
							}
							secret := a.(k8stesting.UpdateAction).GetObject().(*corev1.Secret)
							if secret.Annotations[launcherPodUIDAnnotation] != string(pod.UID) || bindings.Add(1) != 2 {
								return false, nil, nil
							}
						default:
							if !a.Matches("create", "secrets") {
								return false, nil, nil
							}
							secret := a.(k8stesting.CreateAction).GetObject().(*corev1.Secret)
							if secret.Name != secretName(guest.Name) {
								return false, nil, nil
							}
							if fault == "created without reply" {
								if err := g.kube.Tracker().Add(secret.DeepCopy()); err != nil {
									return true, nil, err
								}
							}
						}
						interrupted.Store(true)
						return true, nil, errors.New("interrupted first adoption")
					})
					if _, err := g.r.Spawn(g.ctx, spec); err == nil || !interrupted.Load() || len(g.adoptionsOf(guest.Name)) != 0 {
						t.Fatalf("first adoption returned %v, fault reached %t, deliveries %d", err, interrupted.Load(), len(g.adoptionsOf(guest.Name)))
					}
					g.eventually("the assigned guest in the sandbox store", func() bool { return g.r.sandboxOf(spec.Claim) == guest.Name })
					g.r.pool.refill()
					g.awaitReadyGuests(1, guest.UID)
					if fault == "partial binding" {
						g.r.pushAdoptions(g.ctx)
						if len(g.adoptionsOf(guest.Name)) != 0 {
							t.Fatal("the credential refresh delivered a partially bound adoption")
						}
					}
					if got := g.pod(guest.Name); got == nil || got.UID != pod.UID {
						t.Fatal("the failure replaced the assigned guest")
					}
					if recreated {
						retryRecreatedPool(t, g, guest, string(pod.UID), restart, fault)
						return
					}
					if restart {
						restartWarmGuest(t, g, guest, pod.UID)
					}
					g.clearActions()
					loc, err := g.r.Spawn(g.ctx, spec)
					if err != nil || loc.Sandbox == nil || loc.Sandbox.Name != guest.Name || loc.Sandbox.PodUID != string(pod.UID) || len(g.adoptionsOf(guest.Name)) == 0 {
						t.Fatalf("the never-started guest did not resume its adoption on %s: %+v, %v", pod.UID, loc, err)
					}
					if err := adoptionSecretsHeld(g, g.sandbox(guest.Name), g.adoptionsOf(guest.Name)[0]); err != nil {
						t.Fatal(err)
					}
				})
			}
		})
	}
}

func TestDelayedWarmAdoptionDoesNotReopenProvisioning(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"reply lost", "served", "served without record", "served installed"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			g := newWarmRig(t, 1, withTestBootTimeout())
			if state != "served installed" {
				runtimeDefault(g)
			}
			guest := g.awaitReadyGuests(1)[0]
			uid := g.pod(guest.Name).UID
			spec := rootSpec(t)
			g.launcher(spec.Claim)
			ctx, cancel := context.WithCancel(g.ctx)
			defer cancel()
			token := string(g.secret(poolSecretName(guest.Name)).Data[LauncherTokenFile])
			session := g.r.pool.accept(guest.Name, shimwire.LauncherHello{LauncherID: "delayed", PodUID: string(uid), Pool: true, Token: token})
			server, peer := net.Pipe()
			defer peer.Close()
			go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
			g.awaitReadyGuests(1)
			failed := make(chan error, 1)
			go func() {
				_, err := g.r.Spawn(ctx, spec)
				failed <- err
			}()
			if err := peer.SetDeadline(time.Now().Add(testRigBootTimeout)); err != nil {
				t.Fatal(err)
			}
			line, err := bufio.NewReader(peer).ReadBytes('\n')
			if err != nil {
				t.Fatal(err)
			}
			wire, err := shimwire.Decode(line)
			adoption, ok := wire.(shimwire.LauncherAdopt)
			if err != nil || !ok || adoption.Issue != spec.Issue {
				t.Fatalf("expected the initial adoption, got %T, %v", wire, err)
			}
			cancel()
			if err := <-failed; err == nil || len(g.sent(spec.Claim)) != 0 {
				t.Fatal("a role started without the adoption answer")
			}
			if err := shimwire.NewWriter(peer).WriteFrame(shimwire.LauncherAdoptResult{ID: adoption.ID, Issue: adoption.Issue, OK: true}); err != nil {
				t.Fatal(err)
			}
			g.awaitReadyGuests(1, guest.UID)
			restartWarmGuest(t, g, guest, uid)
			if state == "reply lost" {
				loc, err := g.r.Spawn(g.ctx, spec)
				if err != nil || loc.Sandbox == nil || loc.Sandbox.PodUID != string(uid) {
					t.Fatalf("the pending delivery did not resume on the same pod: %+v, %v", loc, err)
				}
				if err := adoptionSecretsHeld(g, g.sandbox(guest.Name), adoption); err != nil {
					t.Fatalf("the delayed reply caused a credential rewrite: %v", err)
				}
				return
			}
			if _, err := g.r.Spawn(g.ctx, spec); err != nil {
				t.Fatal(err)
			}
			if state == "served without record" {
				if _, err := g.r.mergePatch(g.ctx, g.sandbox(guest.Name), "", map[string]*string{launcherImageAnnotation: nil}, false); err != nil {
					t.Fatal(err)
				}
			}
			restartWarmGuest(t, g, guest, uid)
			if err := g.kube.CoreV1().Secrets(testNamespace).Delete(g.ctx, roleSecretName(guest.Name, claim.RoleTester), metav1.DeleteOptions{}); err != nil {
				t.Fatal(err)
			}
			deliveries, commands := len(g.adoptionsOf(guest.Name)), len(g.sent(spec.Claim))
			g.clearActions()
			_, err = g.r.Spawn(g.ctx, workerSpec(t))
			if !errors.Is(err, runtime.ErrSiblingInUse) || len(g.writes()) != 0 || deliveries != len(g.adoptionsOf(guest.Name)) || commands != len(g.sent(spec.Claim)) {
				t.Fatalf("repaired an ambiguous served guest after restart: %v, %d writes", err, len(g.writes()))
			}
		})
	}
}

func TestRuntimeDefaultGuardsRepeatedWarmAdoption(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"unbound", "missing provision", "disconnected", "healthy"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			g := newWarmRig(t, 1, withTestBootTimeout())
			guest := g.awaitReadyGuests(1)[0]
			runtimeDefault(g)
			first := g.spawn(rootSpec(t))
			if first.Sandbox.Name != guest.Name || len(g.adoptionsOf(guest.Name)) == 0 {
				t.Fatal("the first launch did not adopt the ready warm pod")
			}
			g.awaitReadyGuests(1, guest.UID)
			g.launcher(workerToken)
			switch fault {
			case "unbound":
				if err := g.kube.CoreV1().Secrets(testNamespace).Delete(g.ctx, roleSecretName(guest.Name, claim.RoleTester), metav1.DeleteOptions{}); err != nil {
					t.Fatal(err)
				}
			case "missing provision":
				if err := g.kube.CoreV1().Secrets(testNamespace).Delete(g.ctx, secretName(guest.Name), metav1.DeleteOptions{}); err != nil {
					t.Fatal(err)
				}
			case "disconnected":
				g.r.pool.session(guest.Name, first.Sandbox.PodUID).close()
			}
			g.clearActions()
			next, err := g.r.Spawn(g.ctx, workerSpec(t))
			if fault == "healthy" {
				if err != nil || next.Sandbox == nil || next.Sandbox.PodUID != first.Sandbox.PodUID {
					t.Fatalf("a healthy adopted pod could not start its second role: %+v, %v", next, err)
				}
				return
			}
			if !errors.Is(err, runtime.ErrSiblingInUse) || len(g.writes()) != 0 {
				var writes []string
				for _, a := range g.writes() {
					writes = append(writes, a.verb+" "+a.resource)
				}
				t.Fatalf("reprovision over the serving role returned %v and wrote %v", err, writes)
			}
		})
	}
}

func TestASelectedLaunchWaitsForADisconnectedServingSibling(t *testing.T) {
	t.Parallel()
	t.Run("configured", func(t *testing.T) { checkDisconnectedSibling(t, nil) })
	t.Run("runtime default", func(t *testing.T) {
		checkDisconnectedSibling(t, &shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.4", SHA256: strings.Repeat("b", 64)})
	})
}

func checkDisconnectedSibling(t *testing.T, defaultOMP *shimwire.HarnessIdentity) {
	t.Helper()
	g := newRig(t, nil)
	g.defaultOMP = defaultOMP
	g.prepareHarness = func(_ string, command shimwire.LauncherPrepareHarness) shimwire.LauncherPrepareHarnessResult {
		return shimwire.LauncherPrepareHarnessResult{ID: command.ID, OK: true, Harness: command.Harness}
	}
	root := g.spawn(rootSpec(t))
	spec := workerSpec(t)
	process := exec.CommandContext(g.ctx, "/bin/sleep", "60")
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		_ = process.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = process.Process.Kill()
		<-exited
	})
	r := secondRuntime(t, g, func(o *Options) {
		moveStream(o)
		if defaultOMP == nil {
			o.Pod.Env = map[string]string{"LEGION_HARNESS_OMP_VERSION": "1.2.3", "LEGION_HARNESS_OMP_SHA256": strings.Repeat("a", 64)}
		}
	})()
	for _, role := range builtRoles(g.pod(root.Sandbox.Name).Spec) {
		token, err := claim.AgentToken(spec.Project, spec.Issue, claim.Agent(role))
		if err != nil {
			t.Fatal(err)
		}
		if token != root.Claim {
			g.launcher(token)
		}
	}
	serving := launcherFirstState(root.Sandbox.Generation)
	serving.Child.PID = process.Process.Pid
	g.connectWithState(root.Claim, serving)
	if got, connected := r.launchers.State(root.Claim, root.Sandbox.PodUID); !connected || got.Child == nil || *got.Child != *serving.Child {
		t.Fatalf("the serving sibling did not announce its generation: %+v", got)
	}
	sibling := r.launchers.SessionFor(root.Claim)
	sibling.Close()
	if _, connected := r.launchers.State(root.Claim, root.Sandbox.PodUID); connected {
		t.Fatal("the sibling's launcher is still connected")
	}
	g.clearActions()
	_, err := r.Spawn(g.ctx, spec)
	select {
	case <-exited:
		t.Fatal("the sibling's process died with its launcher connection")
	default:
	}
	if !errors.Is(err, runtime.ErrSiblingInUse) || len(g.writes()) != 0 {
		t.Fatalf("a launch over a disconnected serving sibling returned %v and wrote %v", err, steps(t, g.writes(), root.Sandbox.Name))
	}
	if pod := g.pod(root.Sandbox.Name); pod == nil || string(pod.UID) != root.Sandbox.PodUID {
		t.Fatal("the serving pod disappeared")
	}
	if err := process.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-exited
	g.connect(root.Claim)
	loc, err := r.Spawn(g.ctx, spec)
	if err != nil || loc.Sandbox == nil || loc.Sandbox.PodUID == root.Sandbox.PodUID {
		t.Fatalf("the same launch after the sibling reconnected idle returned %+v, %v", loc, err)
	}
	start := lastStart(t, g, spec.Claim)
	for _, frame := range g.sent(spec.Claim) {
		if prepare, ok := frame.(shimwire.LauncherPrepareHarness); ok && prepare.ID == start.PreparedHarness {
			if defaultOMP != nil && (prepare.Harness != *defaultOMP || shimwire.EnvValue(prepare.Env, "LEGION_HARNESS_OMP_VERSION") != "") {
				t.Fatalf("expected the advertised image default without an operator selection, got %+v", prepare)
			}
			return
		}
	}
	t.Fatal("the new pod did not start the executable its launcher prepared")
}

func TestASelectedHarnessForcedReplacementLeavesTheLivePodAndRole(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	old := g.spawn(spec)
	var coldPrepares atomic.Int32
	g.prepareHarness = func(uid string, command shimwire.LauncherPrepareHarness) shimwire.LauncherPrepareHarnessResult {
		if uid != old.Sandbox.PodUID {
			coldPrepares.Add(1)
			return shimwire.LauncherPrepareHarnessResult{ID: command.ID, Error: "cold destination cannot fetch the selected artifact"}
		}
		return shimwire.LauncherPrepareHarnessResult{ID: command.ID, OK: true, Harness: command.Harness}
	}
	r := restartedOver(t, g, old, func(o *Options) {
		moveStream(o)
		o.Pod.Env = map[string]string{
			"LEGION_HARNESS_OMP_VERSION": "1.2.3",
			"LEGION_HARNESS_OMP_SHA256":  strings.Repeat("a", 64),
		}
	})
	g.clearActions()
	apply, release, err := r.PrepareHarnessStart(g.ctx, old, spec.Generation+1, func(context.Context) (runtime.Backend, error) { return runtime.BackendOmp, nil })
	if err != nil || release == nil {
		t.Fatalf("the warm earlier pod did not prepare the executable: %v", err)
	}
	defer release()
	before := len(g.sent(spec.Claim))
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
	if _, err := r.Resume(apply(g.ctx), &old, spec); err == nil || !strings.Contains(err.Error(), "the live pod still has a running generation") {
		t.Fatalf("the launch that needs another pod answered %v", err)
	}
	if pod := g.pod(old.Sandbox.Name); pod == nil || string(pod.UID) != old.Sandbox.PodUID {
		t.Fatalf("the launch displaced pod %s: %+v", old.Sandbox.PodUID, pod)
	}
	if s := g.sandbox(old.Sandbox.Name); s == nil || s.mode() != modeRunning || len(g.writes()) != 0 {
		t.Fatalf("the launch changed the running Sandbox: %+v, writes %v", s, g.writes())
	}
	state, connected := r.launchers.State(spec.Claim, old.Sandbox.PodUID)
	for _, sent := range g.sent(spec.Claim)[before:] {
		if _, discarded := sent.(shimwire.LauncherDiscardHarness); !discarded {
			t.Fatalf("the refused replacement sent a command that can alter the live role: %T", sent)
		}
	}
	if !connected || state.Child == nil || state.Child.Generation != old.Sandbox.Generation {
		t.Fatalf("the live launcher no longer reports its old process: %+v", state)
	}
	if coldPrepares.Load() != 0 {
		t.Fatalf("the launch created a cold destination and tried its failing fetch %d times", coldPrepares.Load())
	}
	if got := g.prepareHarness("cold-destination-control", shimwire.LauncherPrepareHarness{ID: "control"}); got.OK || got.Error == "" {
		t.Fatal("the cold destination control did not refuse its fetch")
	}
}

func TestARefusedPreparedStartKeepsTheServingAddressAndTokenRecord(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	old := g.spawn(spec)
	rewriteRecord(t, g, old, func(record map[string]any) { record["dispatchToken"] = true })
	_, oldRecord := recordOf(t, g, old)
	g.preserveReplacement = true
	g.prepareHarness = func(_ string, command shimwire.LauncherPrepareHarness) shimwire.LauncherPrepareHarnessResult {
		return shimwire.LauncherPrepareHarnessResult{ID: command.ID, OK: true, Harness: command.Harness}
	}
	r := restartedOver(t, g, old, func(o *Options) {
		o.DaemonURL = movedDaemonURL
		o.Pod.Env = map[string]string{"LEGION_HARNESS_OMP_VERSION": "1.2.3", "LEGION_HARNESS_OMP_SHA256": strings.Repeat("a", 64)}
	})
	apply, release, err := r.PrepareHarnessStart(g.ctx, old, 2, func(context.Context) (runtime.Backend, error) { return runtime.BackendOmp, nil })
	if err != nil || release == nil {
		t.Fatalf("prepare selected client: %v", err)
	}
	defer release()
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "candidate-token", resumeSession
	published := false
	starting := runtime.WithHarnessCredential(apply(g.ctx), func(context.Context) error {
		published = true
		return nil
	})
	_, err = r.Resume(starting, &old, spec)
	var preserved *runtime.HarnessStartPreserved
	if !errors.As(err, &preserved) || preserved.Previous.Sandbox == nil || preserved.Previous.Sandbox.Generation != old.Sandbox.Generation || published {
		t.Fatalf("launcher refusal = %v, published credential = %t", err, published)
	}
	g.connectRunning(old.Claim, old.Sandbox.Generation)
	got, raw := recordOf(t, g, old)
	if raw != oldRecord || got.DispatchToken == nil || !*got.DispatchToken {
		t.Fatalf("the refused start changed the serving generation's address or token record: %s", raw)
	}
	_, carried, err := r.movedEnvironment(g.sandbox(old.Sandbox.Name), g.pod(old.Sandbox.Name), claim.RoleTester, old.Sandbox.Generation)
	if err != nil || !carried || r.recordedDispatchToken(nil) {
		t.Fatalf("the address consumer lost the recorded token mode on reconnect: %t, %v", carried, err)
	}
	obs := observationOf(t, readopt(t, g.ctx, r, old), old)
	if obs.Kind != runtime.StaleAddress || !strings.Contains(obs.Detail, "DAEMON_URL") {
		t.Fatalf("on reconnect the serving generation was reported as %v (%s), want the recorded address mismatch", obs.Kind, obs.Detail)
	}

	g.preserveReplacement = false
	g.connectRunning(old.Claim, old.Sandbox.Generation)
	next, err := r.Resume(starting, &old, spec)
	if err != nil || next.Sandbox == nil || next.Sandbox.PodUID != old.Sandbox.PodUID || !published {
		t.Fatalf("the confirmed handoff returned %+v, %v and published credential = %t", next, err, published)
	}
	got, raw = recordOf(t, g, next)
	if got.Generation != spec.Generation || raw == oldRecord || got.DispatchToken == nil || *got.DispatchToken {
		t.Fatalf("the confirmed handoff did not record the new generation and token mode: %s", raw)
	}
}

func TestAStalePreparedStartKeepsTheServingAddressRecord(t *testing.T) {
	t.Parallel()
	for _, generation := range []uint64{1, 2} {
		t.Run(strconv.FormatUint(generation, 10), func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			spec := workerSpec(t)
			spec.Generation = 2
			old := g.spawn(spec)
			_, oldRecord := recordOf(t, g, old)
			g.prepareHarness = func(_ string, command shimwire.LauncherPrepareHarness) shimwire.LauncherPrepareHarnessResult {
				return shimwire.LauncherPrepareHarnessResult{ID: command.ID, OK: true, Harness: command.Harness}
			}
			r := restartedOver(t, g, old, func(o *Options) {
				o.DaemonURL = movedDaemonURL
				o.Pod.Env = map[string]string{"LEGION_HARNESS_OMP_VERSION": "1.2.3", "LEGION_HARNESS_OMP_SHA256": strings.Repeat("a", 64)}
			})
			spec.Generation, spec.ResumeSessionFile = generation, resumeSession
			_, err := r.Resume(g.ctx, &old, spec)
			if err == nil {
				t.Fatal("the already-serving generation was replaced by an out-of-date launch")
			}
			if _, raw := recordOf(t, g, old); raw != oldRecord {
				t.Fatalf("an out-of-date launch changed the serving generation's record: %s", raw)
			}
			if !errors.Is(err, runtime.ErrHarnessUnconfirmed) {
				t.Fatalf("expected the daemon to refuse the out-of-date launch, got %v", err)
			}
		})
	}
}

type endDuringLauncherWait struct {
	clock.Clock
	budget time.Duration
	end    func()
}

func (c *endDuringLauncherWait) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d == c.budget && c.end != nil {
		end := c.end
		c.end = nil
		end()
	}
	return c.Clock.WithTimeout(ctx, d)
}

func TestLateReplacementFailureUsesOnlyTheServingLaunchersPreparedExecutable(t *testing.T) {
	t.Parallel()
	runPreparedRecovery(t, false)
}

func TestRecoveryCannotReportASuccessWhenTheServingPodHasEnded(t *testing.T) {
	t.Parallel()
	runPreparedRecovery(t, true)
}

func runPreparedRecovery(t *testing.T, ended bool) {
	t.Helper()
	g := newRig(t, nil)
	spec := workerSpec(t)
	old := g.spawn(spec)
	prior := shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.3", SHA256: strings.Repeat("a", 64)}
	g.refuseReplacement = &shimwire.LauncherHarnessRecovery{ID: "held", StoppedGeneration: spec.Generation, Harness: prior}
	g.prepareHarness = func(_ string, command shimwire.LauncherPrepareHarness) shimwire.LauncherPrepareHarnessResult {
		return shimwire.LauncherPrepareHarnessResult{ID: command.ID, OK: true, Harness: command.Harness}
	}
	r := restartedOver(t, g, old, func(o *Options) {
		o.Pod.Env = map[string]string{"LEGION_HARNESS_OMP_VERSION": "1.2.4", "LEGION_HARNESS_OMP_SHA256": strings.Repeat("b", 64)}
	})
	apply, release, err := r.PrepareHarnessStart(g.ctx, old, spec.Generation+1, func(context.Context) (runtime.Backend, error) { return runtime.BackendOmp, nil })
	if err != nil || release == nil {
		t.Fatalf("prepare: %v", err)
	}
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "candidate-token", resumeSession
	_, err = r.Resume(apply(g.ctx), &old, spec)
	release()
	var recovery *runtime.HarnessStartRecovery
	if !errors.As(err, &recovery) || recovery.FailedGeneration != 2 || recovery.PodUID != old.Sandbox.PodUID {
		t.Fatalf("missing recovery after the old generation stopped: %v", err)
	}
	spec.Generation, spec.BootToken = 3, "recovery-token"
	other := *recovery
	other.LauncherID += "-replaced"
	if _, err := r.Resume(runtime.WithHarnessRecovery(g.ctx, &other), &old, spec); err == nil {
		t.Fatal("a different launcher could use the recovery")
	}
	before := len(g.sent(spec.Claim))
	if ended {
		base := r.clock
		defer func() { r.clock = base }()
		s, err := r.storedSandbox(old.Sandbox.Name)
		if err != nil || s == nil {
			t.Fatalf("the serving sandbox is missing: %v", err)
		}
		trigger := &endDuringLauncherWait{Clock: base, budget: launcherBackstop(r.startBound(s), r.bootTimeout, r.ProvisionBound()), end: func() {
			g.editPod(old.Sandbox.Name, "the serving pod exits in awaitRoleLauncher", func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed })
		}}
		r.clock = trigger
		loc, err := r.Resume(runtime.WithHarnessRecovery(g.ctx, recovery), &old, spec)
		if trigger.end != nil || !errors.Is(err, runtime.ErrHarnessUnconfirmed) || loc.Sandbox != nil {
			t.Fatalf("lost the recorded session by accepting an ended pod without a start: %+v %v", loc, err)
		}
		for _, sent := range g.sent(spec.Claim)[before:] {
			if _, ok := sent.(shimwire.LauncherStart); ok {
				t.Fatal("the terminated pod received a recovery start")
			}
		}
		return
	}
	loc, err := r.Resume(runtime.WithHarnessRecovery(g.ctx, recovery), &old, spec)
	if err != nil || loc.Sandbox.PodUID != old.Sandbox.PodUID || loc.Sandbox.Generation != 3 {
		t.Fatalf("resume in the same pod: %+v, %v", loc, err)
	}
	starts := 0
	for _, sent := range g.sent(spec.Claim)[before:] {
		switch command := sent.(type) {
		case shimwire.LauncherPrepareHarness, shimwire.LauncherStop:
			t.Fatalf("recovery sent %T", command)
		case shimwire.LauncherStart:
			starts++
			if command.Replace != nil || command.PreparedHarness != recovery.Receipt.ID || command.ResumeFile != resumeSession ||
				command.Files[bootTokenKey] != spec.BootToken || shimwire.EnvValue(command.Env, "LEGION_HARNESS_OMP_SHA256") != prior.SHA256 ||
				shimwire.EnvValue(command.Env, "LEGION_HARNESS_OMP_VERSION") != prior.Version {
				t.Fatal("start lost the retained executable, transcript or fresh credentials")
			}
		}
	}
	if starts != 1 {
		t.Fatalf("got %d recovery commands", starts)
	}
}

func legacyIssueLauncher() corev1.Container {
	command := []string{"legion", "launcher"}
	for _, role := range claim.Roles {
		command = append(command, roleFlag, string(role))
	}
	return corev1.Container{Name: runtime.IssuePodContainer, Command: command}
}

func sandboxWithLegacySlots(t *testing.T, name, uid string, labels map[string]string) *unstructured.Unstructured {
	t.Helper()
	u := sandboxObject(t, name, uid, modeRunning, labels)
	s, err := decodeSandbox(u)
	if err != nil {
		t.Fatal(err)
	}
	s.Spec.PodTemplate.Spec.Containers = []corev1.Container{legacyIssueLauncher()}
	u, err = encodeSandbox(*s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func legacyIssuePod(name, uid, owner string, labels map[string]string) *corev1.Pod {
	pod := podObject(name, uid, owner, labels, runningStatus())
	pod.Spec.Containers = []corev1.Container{legacyIssueLauncher()}
	return pod
}

func TestSpawnOverAnExistingSandbox(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	labels := claimLabels(claim.RoleTester)
	t.Run("suspended", func(t *testing.T) {
		g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, "uid-sandbox-kept", modeSuspended, labels)})
		loc := g.spawn(workerSpec(t))
		expectSteps(t, steps(t, g.writes(), name), "create secret", "write template", "run", "record addresses")
		if g.sandbox(name).UID != "uid-sandbox-kept" || loc.Sandbox.PodUID != string(g.pod(name).UID) {
			t.Fatalf("locator %+v over sandbox %s", loc, g.sandbox(name).UID)
		}
	})
	t.Run("running a pod no launcher of this runtime is bound to", func(t *testing.T) {
		g := newRig(t, []k8sruntime.Object{
			sandboxObject(t, name, "uid-sandbox-kept", modeRunning, labels),
			legacyIssuePod(name, "uid-pod-old", "uid-sandbox-kept", labels),
		})
		g.suspendDelay.Store(int64(50 * time.Millisecond))
		loc := g.spawn(workerSpec(t))
		expectSteps(t, steps(t, g.writes(), name), "suspend", "create secret", "write template", "run", "record addresses")
		if loc.Sandbox.PodUID == "uid-pod-old" || loc.Sandbox.PodUID != string(g.pod(name).UID) {
			t.Fatalf("returned %s; the old pod was uid-pod-old, the pod now is %s", loc.Sandbox.PodUID, g.pod(name).UID)
		}
	})
	t.Run("being deleted", func(t *testing.T) {
		deleting := sandboxObject(t, name, "uid-sandbox-going", modeRunning, labels)
		now := metav1.NewTime(rigNow)
		deleting.SetDeletionTimestamp(&now)
		deleting.SetFinalizers([]string{"foregroundDeletion"})
		logs := &logBuffer{}
		g := newRig(t, []k8sruntime.Object{deleting}, withLog(logs))
		var answered atomic.Int32
		read := make(chan struct{})
		g.dyn.PrependReactor("get", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
			if a.(k8stesting.GetAction).GetName() != name {
				return false, nil, nil
			}
			object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
			if err == nil && answered.Add(1) == 2 {
				close(read)
			}
			return true, object, err
		})
		spec := workerSpec(t)
		g.launcher(spec.Claim)
		result := spawnAsync(g, spec)
		testwait.Eventually(t, "the spawn to wait out the Sandbox being deleted", func() bool {
			return len(result) > 0 || strings.Contains(logs.String(), "sandbox runtime: waiting out a sandbox being deleted")
		})
		select {
		case <-read:
		case done := <-result:
			t.Fatalf("Spawn = %+v, %v before it read the Sandbox being deleted a second time, want it waiting for that Sandbox to go", done.loc, done.err)
		case <-testwait.Context(t).Done():
			t.Fatal("the launch never read the Sandbox being deleted a second time")
		}
		if writes := steps(t, g.writes(), name); len(writes) != 0 {
			t.Fatalf("wrote %v over the Sandbox being deleted, want nothing written before it is gone", writes)
		}
		deleted := !testwait.Holds(150*time.Millisecond, testwait.Poll, func() bool { return len(result) > 0 })
		if deleted {
			if err := g.dyn.Tracker().Delete(sandboxGVR, testNamespace, name); err != nil {
				t.Fatal(err)
			}
		}
		done := testwait.Receive(t, "the spawn", result)
		if done.err != nil {
			t.Fatalf("spawn %s: %v", spec.Claim, done.err)
		}
		loc := done.loc
		expectSteps(t, steps(t, g.writes(), name), "create sandbox", "create secret", "write template", "run", "record addresses")
		if s := g.sandbox(name); s.UID == "uid-sandbox-going" || !deleted {
			t.Fatalf("spawned into sandbox %s, before the old one was deleted", s.UID)
		}
		if loc.Sandbox.PodUID != string(g.pod(name).UID) {
			t.Fatalf("locator %+v", loc)
		}
	})
}

func TestAnOrphanRootKeepsTheSandboxItsOldTreeLeft(t *testing.T) {
	t.Parallel()
	orphan := claim.Token("legion-legion-legion-209-architect")
	name := SandboxName(orphan)
	oldTree := map[string]string{labelProject: testProject, labelTree: labelValue(testTree), labelIssue: labelValue("LEGION-209")}
	orphanSpec := func(t *testing.T) runtime.SpawnSpec {
		spec := testSpec(t, orphan, claim.RoleArchitect, "LEGION-209")
		spec.Tree = "LEGION-209"
		return spec
	}
	t.Run("suspended by its old tree", func(t *testing.T) {
		g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, "uid-sandbox-old-tree", modeSuspended, oldTree)})
		loc := g.spawn(orphanSpec(t))
		if deleted := slices.ContainsFunc(g.writes(), func(a action) bool { return a.resource == "sandboxes" && a.verb == "delete" }); deleted {
			t.Fatalf("the orphan root's launch deleted a Sandbox: %v", g.writes())
		}
		s := g.sandbox(name)
		if s == nil || s.UID != "uid-sandbox-old-tree" || s.Labels[labelTree] != labelValue("LEGION-209") || s.Labels[labelIssue] != labelValue("LEGION-209") {
			t.Fatalf("orphan root's Sandbox = %+v, want the old tree's Sandbox kept and relabelled for tree LEGION-209", s)
		}
		if len(s.Spec.VolumeClaimTemplates) != 0 {
			t.Fatalf("orphan root's Sandbox claims %+v, want none: the launch patches its labels, mode and pod template alone", s.Spec.VolumeClaimTemplates)
		}
		if got := s.Spec.PodTemplate.Metadata.Labels[labelTree]; got != labelValue("LEGION-209") {
			t.Fatalf("the relabelled Sandbox's pod template carries tree %q, want LEGION-209", got)
		}
		pod := g.pod(name)
		if pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
			t.Fatalf("pod %+v, locator %+v; want the launch's pod", pod, loc)
		}
		if pod.Labels[labelTree] != labelValue("LEGION-209") {
			t.Fatalf("the new pod carries tree %q, want LEGION-209", pod.Labels[labelTree])
		}
		podDisk(t, pod.Spec)
	})
	t.Run("left running by its old tree, none of whose roles runs", func(t *testing.T) {
		g := newRig(t, nil)
		oldWorker := testSpec(t, claim.Token("legion-legion-legion-209-implementer"), claim.RoleImplementer, "LEGION-209")
		oldWorker.Tree = testTree
		g.spawn(oldWorker)
		made := g.sandbox(name)
		if made == nil || made.Labels[labelTree] != labelValue(testTree) {
			t.Fatalf("the old tree's launch made Sandbox %+v, want one of tree %s", made, testTree)
		}
		g.store.mu.Lock()
		g.store.homes["LEGION-209"] = "LEGION-209"
		g.store.running["LEGION-209"] = runningClaim{tree: "LEGION-209", claim: "legion-legion-legion-209-planner:launching"}
		g.store.mu.Unlock()
		old := g.pod(name).UID
		g.clearActions()
		loc := g.spawn(orphanSpec(t))
		s := g.sandbox(name)
		if s == nil || s.UID != made.UID || s.Labels[labelTree] != labelValue("LEGION-209") || s.mode() != modeRunning {
			t.Fatalf("the orphan root's Sandbox = %+v, want the old tree's Sandbox kept, relabelled for LEGION-209 and running its launch", s)
		}
		relabels := 0
		for _, w := range g.writes() {
			if w.resource != "sandboxes" || w.verb != "patch" || !strings.Contains(w.patch, labelPatchPath(labelTree)) {
				continue
			}
			if modePatched(t, w.patch, modeSuspended) {
				t.Fatalf("the relabel patch %s suspends the Sandbox, want the pod of the tree the issue is in kept", w.patch)
			}
			relabels++
			if !strings.Contains(w.patch, `{"op":"test","path":"/metadata/resourceVersion"`) {
				t.Errorf("the relabel patch %s tests no resourceVersion, want it fenced to the Sandbox it read", w.patch)
			}
		}
		if relabels != 1 {
			t.Fatalf("writes %v; want one patch that relabels the Sandbox for LEGION-209", g.writes())
		}
		pod := g.pod(name)
		if pod == nil || pod.UID != old || string(pod.UID) != loc.Sandbox.PodUID {
			t.Fatalf("pod %+v, locator %+v; want the old tree's pod %s kept for the launch in LEGION-209, the tree the issue is in", pod, loc, old)
		}
		podDisk(t, pod.Spec)
	})
	t.Run("left running by its old tree, in no tree its issue is in, none of whose roles runs", func(t *testing.T) {
		g := newRig(t, []k8sruntime.Object{sandboxWithLegacySlots(t, name, "uid-sandbox-old-tree", oldTree)})
		g.store.running["LEGION-209"] = runningClaim{tree: "LEGION-209", claim: "legion-legion-legion-209-planner:launching"}
		g.eventually("the old tree's pod", func() bool { return g.pod(name) != nil })
		old := g.pod(name).UID
		loc := g.spawn(orphanSpec(t))
		s := g.sandbox(name)
		if s == nil || s.UID != "uid-sandbox-old-tree" || s.Labels[labelTree] != labelValue("LEGION-209") || s.mode() != modeRunning {
			t.Fatalf("the orphan root's Sandbox = %+v, want the old tree's Sandbox kept, relabelled for LEGION-209 and running its launch", s)
		}
		relabels := 0
		for _, w := range g.writes() {
			if w.resource == "sandboxes" && w.verb == "patch" && modePatched(t, w.patch, modeSuspended) && strings.Contains(w.patch, labelValue("LEGION-209")) {
				relabels++
				if !strings.Contains(w.patch, `{"op":"test","path":"/metadata/resourceVersion"`) {
					t.Errorf("the relabel patch %s tests no resourceVersion, want it fenced to the Sandbox it read", w.patch)
				}
			}
		}
		if relabels != 1 {
			t.Fatalf("writes %v; want one patch that relabels the Sandbox for LEGION-209 and suspends it", g.writes())
		}
		pod := g.pod(name)
		if pod == nil || pod.UID == old || string(pod.UID) != loc.Sandbox.PodUID || pod.Labels[labelTree] != labelValue("LEGION-209") {
			t.Fatalf("pod %+v, locator %+v; want a new pod of tree LEGION-209 in place of the old tree's %s", pod, loc, old)
		}
		podDisk(t, pod.Spec)
	})
	t.Run("still running its old tree's roles", func(t *testing.T) {
		g := newRig(t, []k8sruntime.Object{sandboxWithLegacySlots(t, name, "uid-sandbox-old-tree", oldTree)})
		g.store.running["LEGION-209"] = runningClaim{tree: testTree, claim: "legion-legion-legion-209-implementer:working"}
		g.launcher(orphan)
		if _, err := g.r.Spawn(g.ctx, orphanSpec(t)); err == nil || !strings.Contains(err.Error(), "still runs roles (legion-legion-legion-209-implementer:working)") {
			t.Fatalf("orphan root's launch over a running Sandbox of its old tree = %v, want the refusal naming the running claim", err)
		}
		if s := g.sandbox(name); s == nil || s.UID != "uid-sandbox-old-tree" || s.Labels[labelTree] != labelValue(testTree) || s.mode() != modeRunning {
			t.Fatalf("the old tree's running Sandbox = %+v, want it left as it was", s)
		}
	})
}

func TestRetryWaitsForThePreviousTreesSandboxWithoutCharging(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	const reviewer = claim.Token("legion-legion-legion-209-reviewer")
	const probe = time.Minute
	name := SandboxName(reviewer)
	labels := map[string]string{labelProject: testProject, labelTree: labelValue(testTree), labelIssue: labelValue(issue)}
	g := newRig(t, []k8sruntime.Object{sandboxWithLegacySlots(t, name, "uid-sandbox-old-tree", labels)})
	g.store.mu.Lock()
	g.store.running[issue] = runningClaim{tree: testTree, claim: "legion-legion-legion-209-implementer:working"}
	g.store.homes[issue] = issue
	g.store.mu.Unlock()
	g.eventually("the previous tree's pod", func() bool { return g.pod(name) != nil })
	oldPod := g.pod(name).UID
	g.launcher(reviewer)
	spec := testSpec(t, reviewer, claim.RoleReviewer, issue)
	spec.Tree = issue
	c := supervise.Claim{Token: reviewer, Project: testProject, Issue: issue, Tree: issue,
		Role: claim.RoleReviewer, State: supervise.StateQueued, Generation: 1}
	machine, clock := sandboxRelaunchMachine(t, g, g.r, spec, c, probe)
	err := machine.Handle(g.ctx, supervise.RequestAskedRetry{Claim: reviewer, By: supervise.AskedByOperator})
	wantWaiting := func() {
		t.Helper()
		after := machine.Claim()
		if err != nil || after.State != supervise.StateLaunching || after.Budgets.LaunchFailures != 0 ||
			after.Locator != nil || !strings.Contains(after.LastStartFailure, "still runs roles") {
			t.Fatalf("retry = %v; state = %s, launch failures = %d, locator = %v, last start failure = %q; want an uncharged wait for the old role",
				err, after.State, after.Budgets.LaunchFailures, after.Locator, after.LastStartFailure)
		}
		if s := g.sandbox(name); s == nil || s.Labels[labelTree] != labelValue(testTree) || s.mode() != modeRunning ||
			g.pod(name) == nil || g.pod(name).UID != oldPod {
			t.Fatalf("the wait changed the previous tree's Sandbox or pod: sandbox = %+v, pod = %+v", s, g.pod(name))
		}
		if clock.fire == nil || clock.delay != probe {
			t.Fatalf("relaunch was not scheduled at the probe interval: delay = %s", clock.delay)
		}
	}
	wantWaiting()
	clock.fire()
	wantWaiting()

	g.store.mu.Lock()
	delete(g.store.running, issue)
	g.store.mu.Unlock()
	clock.fire()
	after := machine.Claim()
	if s := g.sandbox(name); s == nil || s.Labels[labelTree] != labelValue(issue) ||
		after.Locator == nil || after.Locator.Sandbox == nil || after.Locator.Sandbox.PodUID == string(oldPod) ||
		after.Budgets.LaunchFailures != 0 {
		t.Fatalf("retry after the old role ended: sandbox = %+v, locator = %v, launch failures = %d",
			s, after.Locator, after.Budgets.LaunchFailures)
	}
}

func TestStaleTreeStartDoesNotWaitToRelabelTheCurrentSandbox(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	const reviewer = claim.Token("legion-legion-legion-209-reviewer")
	name := SandboxName(reviewer)
	labels := map[string]string{labelProject: testProject, labelTree: labelValue(issue), labelIssue: labelValue(issue)}
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, "uid-sandbox-current-tree", modeRunning, labels)})
	g.store.mu.Lock()
	g.store.homes[issue] = issue
	g.store.running[issue] = runningClaim{tree: issue, claim: "legion-legion-legion-209-implementer:working"}
	g.store.mu.Unlock()
	g.eventually("the current tree's pod", func() bool { return g.pod(name) != nil })
	currentPod := g.pod(name).UID
	g.launcher(reviewer)
	spec := testSpec(t, reviewer, claim.RoleReviewer, issue)
	c := supervise.Claim{Token: reviewer, Project: testProject, Issue: issue, Tree: testTree,
		Role: claim.RoleReviewer, State: supervise.StateQueued}
	if c.Launched() || spec.Tree == issue {
		t.Fatalf("premise: the claim is launched (%t) or its launch is of the issue's current tree %s (%s): the store would not leave it on a stale tree",
			c.Launched(), issue, spec.Tree)
	}
	machine, clock := sandboxRelaunchMachine(t, g, g.r, spec, c, time.Minute)

	err := machine.Handle(g.ctx, supervise.RequestSpawn{Claim: reviewer, Exempt: true})
	after := machine.Claim()
	if err != nil || !strings.Contains(after.LastStartFailure, "does not take it back") ||
		after.State != supervise.StateLaunching || after.Budgets.LaunchFailures != 0 || clock.fire == nil {
		t.Errorf("stale start = %v; state = %s, launch failures = %d, probe armed = %t, last failure = %q; want the refusal charged nothing and the launch waiting for the probe",
			err, after.State, after.Budgets.LaunchFailures, clock.fire != nil, after.LastStartFailure)
	}

	g.store.mu.Lock()
	delete(g.store.running, issue)
	g.store.mu.Unlock()
	if clock.fire != nil {
		clock.fire()
	}
	s, pod := g.sandbox(name), g.pod(name)
	if s == nil || pod == nil {
		t.Fatalf("after stale start: Sandbox present = %t, pod present = %t", s != nil, pod != nil)
	}
	if s.Labels[labelTree] != labelValue(issue) || s.mode() != modeRunning || pod.UID != currentPod {
		t.Fatalf("after stale start: Sandbox tree = %s, mode = %s, pod = %s; want tree %s, running pod %s",
			s.Labels[labelTree], s.mode(), pod.UID, issue, currentPod)
	}
}

func sandboxRelaunchMachine(t *testing.T, g *rig, r *Runtime, spec runtime.SpawnSpec, c supervise.Claim, probe time.Duration) (*supervise.Machine, *sandboxRelaunchClock) {
	t.Helper()
	clock := &sandboxRelaunchClock{}
	machine, err := supervise.NewMachine(g.ctx, supervise.Deps{
		Runtime: r, Conns: g.conns, Store: &supervisedSandboxStore{claim: c}, Specs: &sandboxMachineSpecs{spec: spec},
		Clock: clock, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Limits: supervise.Limits{LaunchFailures: 3, PromptFailures: 1, PromptRetires: 1},
		Timeouts: supervise.Timeouts{Boot: time.Hour, RegistrationIntervals: 1, RPC: time.Hour,
			Probe: probe, Stop: time.Hour, LaunchBackoff: time.Millisecond},
		PluginContract: 24, RefreshGate: supervise.NewRefreshGate(0),
	}, c)
	if err != nil {
		t.Fatal(err)
	}
	return machine, clock
}

func TestALaunchReplacesTheIssueSandboxOfTheSupersededDiskShape(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	g := supersededIssue(t)
	loc := g.spawn(workerSpec(t))
	expectSteps(t, steps(t, g.writes(), name), "suspend", "delete sandbox", "create sandbox", "create secret", "write template", "run", "record addresses")
	s := g.sandbox(name)
	if s == nil || s.UID == "uid-sandbox-superseded" || len(s.Spec.VolumeClaimTemplates) != 0 {
		t.Fatalf("the issue's Sandbox = %+v, want one this launch created, owning no volume claim template", s)
	}
	writes := g.writes()
	at := func(what string, match func(action) bool) int {
		t.Helper()
		i := slices.IndexFunc(writes, match)
		if i < 0 {
			t.Fatalf("writes %v hold no %s", writes, what)
		}
		return i
	}
	deleted := at("delete of the superseded Sandbox", func(a action) bool {
		return a.resource == "sandboxes" && a.verb == "delete" && a.name == name
	})
	created := at("create of the replacement Sandbox", func(a action) bool {
		return a.resource == "sandboxes" && a.verb == "create" && a.name == name
	})
	role := at("write of the tester's launcher Secret", func(a action) bool {
		return a.resource == "secrets" && a.name == roleSecretName(name, claim.RoleTester)
	})
	if deleted > created || created > role {
		t.Fatalf("writes %v: the delete is write %d, the create %d, the tester's Secret %d; want the delete, then the create, then the role Secrets",
			writes, deleted, created, role)
	}
	secret := g.secret(roleSecretName(name, claim.RoleTester))
	if owner := secret.OwnerReferences; len(owner) != 1 || owner[0].UID != s.UID {
		t.Fatalf("the tester's launcher Secret is owned by %+v, want the Sandbox this launch created (%s): the foreground delete reaps every Secret the old one owned",
			owner, s.UID)
	}
	pod := g.pod(name)
	if pod == nil || pod.UID == "uid-pod-old" || string(pod.UID) != loc.Sandbox.PodUID {
		t.Fatalf("pod %+v, locator %+v; want the pod of the Sandbox this launch created", pod, loc)
	}
	podDisk(t, pod.Spec)
	if named := s.Annotations[displacedAnnotation]; named != "uid-pod-old" {
		t.Fatalf("the Sandbox this launch created names %q as the pod the daemon replaced, want uid-pod-old, as the suspension named it on its predecessor", named)
	}
	sibling := sandboxLocator(otherToken, "uid-pod-old")
	obs, err := g.r.Probe(g.ctx, sibling)
	if err != nil {
		t.Fatal(err)
	}
	if !obs.Displaced {
		t.Fatalf("the reviewer recorded in the replaced pod: %s, Displaced %t (%s); want the end read as the daemon's own, which the supervisor resumes uncharged",
			obs.Kind, obs.Displaced, obs.Detail)
	}
}

func supersededIssue(t *testing.T, options ...rigOption) *rig {
	t.Helper()
	name := SandboxName(workerToken)
	labels := claimLabels(claim.RoleTester)
	g := newRig(t, []k8sruntime.Object{
		withSupersededDisk(t, sandboxObject(t, name, "uid-sandbox-superseded", modeRunning, labels)),
		legacyIssuePod(name, "uid-pod-old", "uid-sandbox-superseded", labels),
	}, options...)
	g.suspendDelay.Store(int64(50 * time.Millisecond))
	return g
}

func TestALaunchReplacesASandboxOfTheOtherDiskShape(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	labels := claimLabels(claim.RoleTester)
	logged := func(log *logBuffer, edits ...func(*Options)) func(*Options) {
		return func(o *Options) {
			for _, edit := range edits {
				edit(o)
			}
			o.Log = slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelInfo}))
		}
	}
	mountsKept := func(t *testing.T, g *rig) {
		t.Helper()
		if source := podDiskSource(t, g.pod(name).Spec).PersistentVolumeClaim; source == nil || source.ClaimName != IssueClaimName(workerToken) {
			t.Fatalf("the issue's pod mounts its disk from %+v, want the claim %s of its kept volume", source, IssueClaimName(workerToken))
		}
	}
	remade := func(t *testing.T, g *rig, next runtime.Locator, old types.UID, oldPod string, kept bool, log *logBuffer, reason sandboxReplacement) {
		t.Helper()
		if made := sandboxRemakes(g, name); !slices.Equal(made, []string{"delete", "create"}) {
			t.Fatalf("the launch wrote %v of the issue's Sandbox, want it deleted and then created", made)
		}
		s := g.sandbox(name)
		if s == nil || s.UID == old {
			t.Fatalf("the issue's Sandbox = %+v, want one the launch created in place of %s", s, old)
		}
		pod := g.pod(name)
		if pod == nil || string(pod.UID) != next.Sandbox.PodUID || next.Sandbox.PodUID == oldPod {
			t.Fatalf("pod %+v, locator %+v; want the new pod of the Sandbox the launch created, not %s", pod, next, oldPod)
		}
		if kept {
			templates := s.Spec.VolumeClaimTemplates
			if !ownsKeptVolume(s) || len(templates) != 1 || templates[0].Spec.StorageClassName == nil || *templates[0].Spec.StorageClassName != testMicroVMStorageClass {
				t.Fatalf("the Sandbox the launch created owns %+v, want the one kept `issue` template on %s", templates, testMicroVMStorageClass)
			}
			mountsKept(t, g)
		} else {
			if len(s.Spec.VolumeClaimTemplates) != 0 {
				t.Fatalf("the Sandbox the launch created owns %+v, want no claim template", s.Spec.VolumeClaimTemplates)
			}
			podDisk(t, pod.Spec)
		}
		if named := s.Annotations[displacedAnnotation]; named != oldPod {
			t.Fatalf("the Sandbox the launch created names %q as the pod the daemon replaced, want %s", named, oldPod)
		}
		lines := linesHolding(log.String(), "replacing the issue's Sandbox")
		if len(lines) != 1 {
			t.Fatalf("the launch logged %d replacements of the issue's Sandbox, want one: %q", len(lines), log.String())
		}
		for _, want := range []string{"issue=" + testTree, "sandbox=" + name, "uid=" + string(old), "claim=" + IssueClaimName(workerToken), fmt.Sprintf("reason=%q", reason)} {
			if !strings.Contains(lines[0], want) {
				t.Errorf("the replacement logged %q, want it to name %s", lines[0], want)
			}
		}
	}
	roundOver := func(t *testing.T, g *rig, r *Runtime, loc runtime.Locator) {
		t.Helper()
		was := r.clock
		r.clock = clocktest.New(rigNow)
		defer func() { r.clock = was }()
		if err := r.ReplacePod(g.ctx, runtime.Known{Claim: workerToken, Locator: &loc}, stillDue); err != nil {
			t.Fatalf("ReplacePod: %v", err)
		}
	}

	keeps := map[string]func(*Options){"": keptVolumes(SandboxMicroVM), ", under a limit of 1 with no kept volume": keptLimit(1)}
	for under, keeping := range keeps {
		t.Run("a: the round took the pod, and the launch now keeps a volume"+under, func(t *testing.T) {
			log := &logBuffer{}
			g := newRig(t, nil, withOptions(sandboxBlock(SandboxMicroVM)))
			loc := g.spawn(workerSpec(t))
			s := g.sandbox(name)
			if len(s.Spec.VolumeClaimTemplates) != 0 {
				t.Fatalf("the Sandbox built with keep_volume off owns %+v, or this case proves nothing", s.Spec.VolumeClaimTemplates)
			}
			r2 := restartedOver(t, g, loc, logged(log, keeping))
			roundOver(t, g, r2, loc)
			g.clearActions()
			remade(t, g, resumeTester(t, g, r2, loc), s.UID, loc.Sandbox.PodUID, true, log, replacedToKeepVolume)
		})
	}

	t.Run("b: the round took the pod, and the launch now keeps none", func(t *testing.T) {
		log := &logBuffer{}
		g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)))
		loc := g.spawn(workerSpec(t))
		s := g.sandbox(name)
		if !ownsKeptVolume(s) {
			t.Fatalf("the Sandbox built with keep_volume on owns %+v, or this case proves nothing", s.Spec.VolumeClaimTemplates)
		}
		r2 := restartedOver(t, g, loc, logged(log, sandboxBlock(SandboxMicroVM)))
		roundOver(t, g, r2, loc)
		g.clearActions()
		remade(t, g, resumeTester(t, g, r2, loc), s.UID, loc.Sandbox.PodUID, false, log, replacedToKeepNone)
	})

	for row, tc := range map[string]struct {
		template func(*testing.T, *unstructured.Unstructured) *unstructured.Unstructured
		reason   sandboxReplacement
	}{
		"c: the round took the pod, and its template is the release's before the pod-owned disk on the same class": {
			func(t *testing.T, u *unstructured.Unstructured) *unstructured.Unstructured {
				return withKeptTemplate(t, u, false)
			},
			replacedFromPreviousRelease,
		},
		"c: the round took the pod, and its kept template names another class": {
			func(t *testing.T, u *unstructured.Unstructured) *unstructured.Unstructured {
				return withKeptTemplate(t, u, true, func(spec *corev1.PersistentVolumeClaimSpec) {
					class := "example-other-rwo"
					spec.StorageClassName = &class
				})
			},
			replacedForVolumeChange,
		},
	} {
		for under, keeping := range keeps {
			t.Run(row+under, func(t *testing.T) {
				log := &logBuffer{}
				g := newRig(t, []k8sruntime.Object{
					tc.template(t, sandboxObject(t, name, "uid-sandbox-other", modeRunning, labels)),
					podObject(name, "uid-pod-old", "uid-sandbox-other", labels, runningStatus()),
				}, withOptions(logged(log, keeping)))
				g.suspendDelay.Store(int64(50 * time.Millisecond))
				roundOver(t, g, g.r, sandboxLocator(workerToken, "uid-pod-old"))
				g.clearActions()
				remade(t, g, g.spawn(workerSpec(t)), "uid-sandbox-other", "uid-pod-old", true, log, tc.reason)
			})
		}
	}

	for row, tc := range map[string]struct{ built, now func(*Options) }{
		"d: a live pod of its own disk whose shape drifted, and the launch now keeps a volume": {
			sandboxBlock(SandboxMicroVM), keptVolumes(SandboxMicroVM),
		},
		"d: a live pod of a kept volume whose shape drifted, and the launch now keeps none": {
			keptVolumes(SandboxMicroVM), sandboxBlock(SandboxMicroVM),
		},
	} {
		t.Run(row, func(t *testing.T) {
			g := newRig(t, nil, withOptions(tc.built))
			loc := g.spawn(workerSpec(t))
			old := g.sandbox(name).UID
			r2 := restartedOver(t, g, loc, tc.now)
			if drifted := driftOf(t, g, r2, loc); len(drifted) == 0 {
				t.Fatal("PodDrift of the issue pod is empty, so this case proves nothing: the pod keeps working on its own disk until a release ends it")
			}
			g.clearActions()
			next := resumeTester(t, g, r2, loc)
			if next.Sandbox.PodUID != loc.Sandbox.PodUID {
				t.Fatalf("the launch replaced the live pod %s with %s, want it kept", loc.Sandbox.PodUID, next.Sandbox.PodUID)
			}
			if made := sandboxRemakes(g, name); len(made) > 0 {
				t.Fatalf("the launch wrote %v of the issue's Sandbox, want it kept with its live pod", made)
			}
			if s := g.sandbox(name); s == nil || s.UID != old {
				t.Fatalf("the issue's Sandbox = %+v, want %s kept", s, old)
			}
			startSent(t, g, 2)
		})
	}

	for under, keeping := range keeps {
		t.Run("e: a live pod of the other disk shape, replaced for a moved address"+under, func(t *testing.T) {
			log := &logBuffer{}
			g := newRig(t, nil, withOptions(sandboxBlock(SandboxMicroVM)))
			loc := g.spawn(workerSpec(t))
			old := g.sandbox(name).UID
			r2 := restartedOver(t, g, loc, logged(log, keeping, moveStream))
			g.clearActions()
			remade(t, g, resumeTester(t, g, r2, loc), old, loc.Sandbox.PodUID, true, log, replacedToKeepVolume)
		})
	}

	for row, config := range map[string]func(*Options){
		"f: a Sandbox of a microVM project that already has the kept shape":         keptVolumes(SandboxMicroVM),
		"f: a Sandbox of a gVisor project's canary that already has the kept shape": keptVolumes(SandboxGVisor, testTree),
	} {
		t.Run(row, func(t *testing.T) {
			g := newRig(t, []k8sruntime.Object{
				withKeptTemplate(t, sandboxObject(t, name, "uid-sandbox-kept", modeSuspended, labels), true),
			}, withOptions(config))
			g.spawn(workerSpec(t))
			if made := sandboxRemakes(g, name); len(made) > 0 {
				t.Fatalf("the launch wrote %v of the issue's Sandbox, want it kept: it has the shape the launch renders", made)
			}
			if s := g.sandbox(name); s == nil || s.UID != "uid-sandbox-kept" || !ownsKeptVolume(s) {
				t.Fatalf("the issue's Sandbox = %+v, want uid-sandbox-kept kept with its kept volume", s)
			}
			mountsKept(t, g)
		})
	}

	t.Run("g: a live pod of a kept volume of the wanted shape, replaced for a moved address", func(t *testing.T) {
		g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)))
		loc := g.spawn(workerSpec(t))
		old := g.sandbox(name).UID
		mountsKept(t, g)
		r2 := restartedOver(t, g, loc, func(o *Options) {
			keptVolumes(SandboxMicroVM)(o)
			moveStream(o)
		})
		g.clearActions()
		next := resumeTester(t, g, r2, loc)
		if next.Sandbox.PodUID == loc.Sandbox.PodUID {
			t.Fatalf("the launch kept the pod %s, whose launchers dial a stream this daemon does not serve", loc.Sandbox.PodUID)
		}
		if made := sandboxRemakes(g, name); len(made) > 0 {
			t.Fatalf("the launch wrote %v of the issue's Sandbox, want it kept with its kept volume", made)
		}
		s := g.sandbox(name)
		if s == nil || s.UID != old {
			t.Fatalf("the issue's Sandbox = %+v, want %s kept", s, old)
		}
		if pod := g.pod(name); pod == nil || string(pod.UID) != next.Sandbox.PodUID {
			t.Fatalf("pod %+v, locator %+v; want the launch's new pod", pod, next)
		}
		mountsKept(t, g)
		if named := s.Annotations[displacedAnnotation]; named != loc.Sandbox.PodUID {
			t.Fatalf("the Sandbox names %q as the pod the daemon replaced, want %s", named, loc.Sandbox.PodUID)
		}
	})
}

func TestASiblingReadBetweenAMigratingLaunchsDeleteAndCreateIsDisplaced(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	sibling := sandboxLocator(otherToken, "uid-pod-old")
	var deleting, probed atomic.Bool
	var g *rig
	var inGap runtime.Observation
	var gapErr error
	storeHeldIt := true
	hooks := &sandboxHooks{
		beforeDelete: func(n string) {
			if n == name {
				deleting.Store(true)
			}
		},
		afterGet: func(n string) {
			if n != name || !deleting.Load() || probed.Load() {
				return
			}
			if _, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name); !apierrors.IsNotFound(err) {
				return
			}
			probed.Store(true)
			storeHeldIt = !testwait.Holds(testwait.Remaining(t), testwait.Poll, func() bool {
				s, _ := g.r.storedSandbox(name)
				return s == nil
			})
			inGap, gapErr = g.r.Probe(g.ctx, sibling)
		},
	}
	g = supersededIssue(t, withSandboxHooks(hooks))
	g.spawn(workerSpec(t))
	if !probed.Load() {
		t.Fatal("the launch never reached the gap between deleting the superseded Sandbox and creating its replacement")
	}
	if storeHeldIt {
		t.Fatal("the Sandbox store still held the deleted Sandbox when the sibling was probed, so the probe proves nothing about the gap")
	}
	if gapErr != nil {
		t.Fatal(gapErr)
	}
	if inGap.Kind != runtime.Gone || !inGap.Displaced {
		t.Fatalf("the reviewer recorded in the replaced pod, read while no Sandbox of the issue exists: %s, Displaced %t (%s); want Gone and Displaced, the daemon's own replacement, which the supervisor resumes uncharged",
			inGap.Kind, inGap.Displaced, inGap.Detail)
	}
}

func TestAGapReadOfARoleOfAnotherPodThanTheReplacementEndedIsNotDisplaced(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	older := sandboxLocator(otherToken, "uid-pod-older")
	var deleting, probed atomic.Bool
	var g *rig
	var inGap runtime.Observation
	var gapErr error
	storeHeldIt := true
	hooks := &sandboxHooks{
		beforeDelete: func(n string) {
			if n == name {
				deleting.Store(true)
			}
		},
		afterGet: func(n string) {
			if n != name || !deleting.Load() || probed.Load() {
				return
			}
			if _, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name); !apierrors.IsNotFound(err) {
				return
			}
			probed.Store(true)
			storeHeldIt = !testwait.Holds(testwait.Remaining(t), testwait.Poll, func() bool {
				s, _ := g.r.storedSandbox(name)
				return s == nil
			})
			inGap, gapErr = g.r.Probe(g.ctx, older)
		},
	}
	g = supersededIssue(t, withSandboxHooks(hooks))
	g.spawn(workerSpec(t))
	if !probed.Load() {
		t.Fatal("the launch never reached the gap between deleting the superseded Sandbox and creating its replacement")
	}
	if storeHeldIt {
		t.Fatal("the Sandbox store still held the deleted Sandbox when the older pod's role was probed, so the probe proves nothing about the gap")
	}
	if gapErr != nil {
		t.Fatal(gapErr)
	}
	if inGap.Kind != runtime.Gone || inGap.Displaced {
		t.Fatalf("a role recorded in pod uid-pod-older, read in the gap the replacement of pod uid-pod-old opened: %s, Displaced %t (%s); want Gone and not Displaced — the kept name answers for the pod the suspension ended and for no other",
			inGap.Kind, inGap.Displaced, inGap.Detail)
	}
}

func TestAConfirmingReadTheReplacementsDeleteOvertakesIsUncertain(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	sibling := sandboxLocator(otherToken, "uid-pod-old")
	g := newRig(t, []k8sruntime.Object{
		withSupersededDisk(t, sandboxObject(t, name, "uid-sandbox-superseded", modeSuspended, claimLabels(claim.RoleTester))),
	}, withoutController())
	var armed, overtaken atomic.Bool
	g.dyn.PrependReactor("get", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if a.(k8stesting.GetAction).GetName() != name || !armed.CompareAndSwap(true, false) {
			return false, nil, nil
		}
		g.r.strand(name, "uid-pod-old")
		if err := g.dyn.Tracker().Delete(sandboxGVR, testNamespace, name); err != nil {
			return true, nil, err
		}
		overtaken.Store(true)
		return true, nil, apierrors.NewNotFound(sandboxGVR.GroupResource(), name)
	})
	armed.Store(true)
	obs, err := g.r.Probe(g.ctx, sibling)
	if err != nil {
		t.Fatal(err)
	}
	if !overtaken.Load() {
		t.Fatalf("the probe never sent the read that confirms the Sandbox's absence (%s: %s), so it proves nothing about that read", obs.Kind, obs.Detail)
	}
	if obs.Kind != runtime.Uncertain {
		t.Fatalf("the reviewer recorded in the replaced pod, read by a confirming GET the replacement's delete overtook: %s, Displaced %t (%s); want Uncertain — the record taken before the read is not the one its absence belongs to, and a final verdict would charge a death the daemon made",
			obs.Kind, obs.Displaced, obs.Detail)
	}
	g.eventually("the Sandbox store to lose the deleted Sandbox", func() bool {
		s, _ := g.r.storedSandbox(name)
		return s == nil
	})
	obs, err = g.r.Probe(g.ctx, sibling)
	if err != nil {
		t.Fatal(err)
	}
	if obs.Kind != runtime.Gone || !obs.Displaced {
		t.Fatalf("the reviewer recorded in the replaced pod, read again once the record settled: %s, Displaced %t (%s); want Gone and Displaced",
			obs.Kind, obs.Displaced, obs.Detail)
	}
}

func TestAReplacementWhoseCreateFailsKeepsTheReplacedPodsRolesDisplaced(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	sibling := sandboxLocator(otherToken, "uid-pod-old")
	g := supersededIssue(t)
	var refused atomic.Bool
	g.dyn.PrependReactor("create", "sandboxes", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		if !refused.CompareAndSwap(false, true) {
			return false, nil, nil
		}
		return true, nil, apierrors.NewForbidden(sandboxGVR.GroupResource(), name, errors.New("exceeded quota"))
	})
	g.launcher(workerToken)
	if err := failedLaunch(t, g, workerSpec(t)); !errors.Is(err, runtime.ErrNoProcessStarted) || !strings.Contains(err.Error(), "create sandbox") {
		t.Fatalf("a launch whose replacement's Create is refused = %v, want its create's refusal with proof that no process started", err)
	}
	if g.sandbox(name) != nil {
		t.Fatal("the issue holds a Sandbox after its replacement's Create was refused")
	}
	g.eventually("the Sandbox store to lose the deleted Sandbox", func() bool {
		s, _ := g.r.storedSandbox(name)
		return s == nil
	})
	obs, err := g.r.Probe(g.ctx, sibling)
	if err != nil {
		t.Fatal(err)
	}
	if obs.Kind != runtime.Gone || !obs.Displaced {
		t.Fatalf("the reviewer recorded in the replaced pod, read after the replacement's Create failed: %s, Displaced %t (%s); want Gone and Displaced",
			obs.Kind, obs.Displaced, obs.Detail)
	}
	g.spawn(workerSpec(t))
	if named := g.sandbox(name).Annotations[displacedAnnotation]; named != "uid-pod-old" {
		t.Fatalf("the Sandbox the next launch created names %q as the pod the daemon replaced, want uid-pod-old, which the failed replacement left with no Sandbox to carry it", named)
	}
	if obs, err := g.r.Probe(g.ctx, sibling); err != nil || !obs.Displaced {
		t.Fatalf("the reviewer recorded in the replaced pod, once a Sandbox carries the name again: %+v, %v; want Displaced", obs, err)
	}
}

func TestTheNameAReplacementKeptForItsGapGoesOnceTheReplacementCarriesIt(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	g := supersededIssue(t)
	loc := g.spawn(workerSpec(t))
	if s := g.sandbox(name); s == nil || s.UID == "uid-sandbox-superseded" {
		t.Fatal("the launch left the issue no Sandbox or kept uid-sandbox-superseded, want the replacement it created in its place")
	}
	if named := g.sandbox(name).Annotations[displacedAnnotation]; named != "uid-pod-old" {
		t.Fatalf("the replacement names %q as the pod the daemon replaced, want uid-pod-old", named)
	}
	g.update(g.pod(name), func(p *corev1.Pod) {
		p.Status.Phase = corev1.PodFailed
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{
			Name: string(claim.RoleTester), State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled"}},
		}}
	})
	g.eventually("the pod store to see the replacement's pod fail", func() bool { return phaseOf(g.r.storedPod(name)) == corev1.PodFailed })
	obs, err := g.r.Probe(g.ctx, loc)
	if err != nil {
		t.Fatal(err)
	}
	if obs.Kind != runtime.Gone || obs.Displaced {
		t.Fatalf("the tester, whose pod in the replacement failed on its own: %s, Displaced %t (%s); want Gone and not Displaced, a death the supervisor charges",
			obs.Kind, obs.Displaced, obs.Detail)
	}
	if err := g.r.SuspendIssue(g.ctx, testTree, testTree, func(context.Context) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	if g.sandbox(name) != nil {
		t.Fatal("the closed issue still holds a Sandbox")
	}
	g.spawn(workerSpec(t))
	if named, ok := g.sandbox(name).Annotations[displacedAnnotation]; ok {
		t.Fatalf("the Sandbox the re-admitted issue's launch made afresh names %q as a pod the daemon replaced, want none: that pod was never this Sandbox's", named)
	}
}

func TestResumeAfterAFailedPod(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	labels := claimLabels(claim.RoleTester)
	oldSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: secretName(name), Namespace: testNamespace, OwnerReferences: []metav1.OwnerReference{{
			APIVersion: "agents.x-k8s.io/v1beta1", Kind: "Sandbox", Name: name, UID: "uid-sandbox-kept",
		}}},
		Data: map[string][]byte{provisionTokenKey: []byte("ghs_old")},
	}
	g := newRig(t, []k8sruntime.Object{
		sandboxObject(t, name, "uid-sandbox-kept", modeRunning, labels),
		podObject(name, "uid-pod-dead", "uid-sandbox-kept", labels, corev1.PodStatus{
			Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{terminated(workerContainer, 137, "Error")},
		}),
		oldSecret,
	})
	g.suspendDelay.Store(int64(50 * time.Millisecond))
	g.launcher(workerToken)
	spec := workerSpec(t)
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-g2", resumeSession
	dead := sandboxLocator(workerToken, "uid-pod-dead")
	loc, err := g.r.Resume(g.ctx, &dead, spec)
	if err != nil {
		t.Fatal(err)
	}
	expectSteps(t, steps(t, g.writes(), name), "suspend", "update secret", "write template", "run", "record addresses")
	if loc.Sandbox.PodUID == "uid-pod-dead" || loc.Sandbox.PodUID != string(g.pod(name).UID) || loc.Sandbox.Generation != 2 {
		t.Fatalf("resumed at %+v; the pod now is %s", loc.Sandbox, g.pod(name).UID)
	}
	var start shimwire.LauncherStart
	for _, frame := range g.sent(workerToken) {
		if s, ok := frame.(shimwire.LauncherStart); ok {
			start = s
		}
	}
	if start.Generation != 2 || start.Files[bootTokenKey] != "boot-g2" || start.ResumeFile != resumeSession ||
		!slices.Contains(start.Argv, "--resume="+resumeSession) {
		t.Fatalf("the relaunched role's start is generation %d resuming %q with argv %q, want generation 2 resuming the session", start.Generation, start.ResumeFile, start.Argv)
	}
}

const nextImage = "ghcr.io/cybermonklabs/legion-worker@sha256:2e2e2e2e0000000000000000000000000000000000000000000000000000cafe"

func TestRelaunchKeepsADriftedPodAndReplacesASuspendedSandboxs(t *testing.T) {
	t.Parallel()
	olderInit := func(pod *corev1.Pod) {
		for i := range pod.Spec.InitContainers {
			if pod.Spec.InitContainers[i].Name == initContainer {
				pod.Spec.InitContainers[i].Image = nextImage
			}
		}
	}
	plugins := &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: 24}
	for name, tc := range map[string]struct {
		spec      func(*testing.T) runtime.SpawnSpec
		session   string
		pinned    string
		stored    func(*corev1.Pod)
		plugins   *runtime.PluginInstall
		suspended bool
		replaced  bool
		drifted   bool
	}{
		"an issue pod on the configured image":                       {workerSpec, resumeSession, testImage, nil, nil, false, false, false},
		"an issue pod under a release pinning another image":         {workerSpec, resumeSession, nextImage, nil, nil, false, false, true},
		"an issue pod whose init container alone runs another image": {workerSpec, resumeSession, testImage, olderInit, nil, false, false, true},
		"the controller's pod under a release pinning another image": {controllerSpec, controllerSession, nextImage, nil, nil, false, true, false},
		"an installing Resume keeps a drifted pod":                   {workerSpec, resumeSession, nextImage, nil, plugins, false, false, true},
		"a suspended sandbox under a release pinning another image":  {workerSpec, resumeSession, nextImage, nil, nil, true, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			spec := tc.spec(t)
			loc := g.spawn(spec)
			if tc.stored != nil {
				g.update(g.pod(loc.Sandbox.Name), tc.stored)
			}
			r2 := secondRuntime(t, g, func(o *Options) { o.Image = tc.pinned })()
			g.connectRunning(spec.Claim, loc.Sandbox.Generation)
			g.eventually("the role's launcher to report its child to the restarted daemon", func() bool {
				state, connected := r2.launchers.State(spec.Claim, loc.Sandbox.PodUID)
				return connected && state.Child != nil
			})
			if tc.suspended {
				suspendSandbox(t, g, r2, loc.Sandbox.Name)
			}
			spec.Generation, spec.BootToken, spec.ResumeSessionFile, spec.Plugins = 2, "boot-g2", tc.session, tc.plugins
			newLoc, err := r2.Resume(g.ctx, &loc, spec)
			if err != nil {
				t.Fatalf("Resume: %v", err)
			}
			if replaced := newLoc.Sandbox.PodUID != loc.Sandbox.PodUID; replaced != tc.replaced {
				t.Fatalf("Resume replaced the pod: %t, want %t (pod %s, then %s)", replaced, tc.replaced, loc.Sandbox.PodUID, newLoc.Sandbox.PodUID)
			}
			if newLoc.Sandbox.Generation != 2 {
				t.Fatalf("resumed at %+v, want generation 2", newLoc.Sandbox)
			}
			if other, drifted := imageDrift(g.pod(loc.Sandbox.Name), tc.pinned); drifted != tc.drifted {
				t.Fatalf("the pod the role runs in has a container on image %s (drifted %t), want drifted %t against the configured %s",
					other, drifted, tc.drifted, tc.pinned)
			}
			if tc.plugins != nil && !tc.replaced {
				var start shimwire.LauncherStart
				for _, frame := range g.sent(spec.Claim) {
					if s, ok := frame.(shimwire.LauncherStart); ok {
						start = s
					}
				}
				i := slices.Index(start.Argv, "--")
				if i < 0 || i+1 >= len(start.Argv) || start.Argv[i+1] != "/bin/sh" {
					t.Fatalf("a kept drifted pod's installing Resume argv %q carries no install wrapper", start.Argv)
				}
			}
		})
	}
}

func suspendSandbox(t *testing.T, g *rig, r *Runtime, name string) {
	t.Helper()
	s, err := r.storedSandbox(name)
	if err != nil || s == nil {
		t.Fatalf("read sandbox %s: %+v, %v", name, s, err)
	}
	if _, err := r.suspend(g.ctx, s); err != nil {
		t.Fatalf("suspend sandbox %s: %v", name, err)
	}
	g.eventually("the sandbox store to see "+name+" suspended", func() bool {
		s, err := r.storedSandbox(name)
		return err == nil && s != nil && s.mode() == modeSuspended
	})
}

func TestASuspendedSandboxsInstallingResumeReplacesAndInstallsNothing(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	labels := claimLabels(claim.RoleTester)
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, "uid-sandbox-kept", modeSuspended, labels)})
	g.launcher(workerToken)
	spec := workerSpec(t)
	spec.ResumeSessionFile, spec.Plugins = resumeSession, &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: 24}
	loc, err := g.r.Resume(g.ctx, nil, spec)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	expectSteps(t, steps(t, g.writes(), name), "create secret", "write template", "run", "record addresses")
	if g.sandbox(name).UID != "uid-sandbox-kept" || loc.Sandbox.PodUID != string(g.pod(name).UID) {
		t.Fatalf("locator %+v over sandbox %s", loc, g.sandbox(name).UID)
	}
	var start shimwire.LauncherStart
	for _, frame := range g.sent(workerToken) {
		if s, ok := frame.(shimwire.LauncherStart); ok {
			start = s
		}
	}
	i := slices.Index(start.Argv, "--")
	if i < 0 || i+1 >= len(start.Argv) || start.Argv[i+1] == "/bin/sh" {
		t.Fatalf("a suspended Sandbox's installing Resume started %q, want a plain agent command", start.Argv)
	}
	if !slices.Contains(start.Argv, envoyPlugin) || !slices.Contains(start.Argv, legionPlugin) {
		t.Fatalf("a replaced pod's Resume argv %q names no image root", start.Argv)
	}
}

func TestAResumeIntoAKeptPodRecordedAtAnotherContractInstallsThePinnedPair(t *testing.T) {
	t.Parallel()
	pinned := &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: testContracts.Daemon}
	own := &runtime.PluginInstall{PiLegion: "9.7.1", PiEnvoy: "9.6.2", Contract: testContracts.Daemon}
	daemons, older, newer := strconv.Itoa(testContracts.Daemon), strconv.Itoa(testContracts.Daemon-1), strconv.Itoa(testContracts.Daemon+1)
	for name, tc := range map[string]struct {
		spec               func(*testing.T) runtime.SpawnSpec
		session            string
		image              string
		contract           string
		resumeInCWDUnnamed bool
		known, plugins     *runtime.PluginInstall
		suspended          bool
		refused, replaced  bool
		installs           *runtime.PluginInstall
	}{
		"another image, an older record at or above the resume-in-cwd entry": {spec: workerSpec, session: resumeSession,
			image: nextImage, contract: older, known: pinned, installs: pinned},
		"the configured image, an older record": {spec: workerSpec, session: resumeSession,
			image: testImage, contract: older, known: pinned, installs: pinned},
		"another image, a newer record a pin moved back leaves": {spec: workerSpec, session: resumeSession,
			image: nextImage, contract: newer, known: pinned, installs: pinned},
		"the configured image, a record that is no number": {spec: workerSpec, session: resumeSession,
			image: testImage, contract: "v300", known: pinned, installs: pinned},
		"another image, the daemon's record": {spec: workerSpec, session: resumeSession,
			image: nextImage, contract: daemons, known: pinned},
		"the configured image, the daemon's record": {spec: workerSpec, session: resumeSession,
			image: testImage, contract: daemons, known: pinned},
		"the configured image, no record": {spec: workerSpec, session: resumeSession,
			image: testImage, known: pinned},
		"another image, no record, contracts naming no resume-in-cwd entry": {spec: workerSpec, session: resumeSession,
			image: nextImage, resumeInCWDUnnamed: true, known: pinned, installs: pinned},
		"another image, no record, refused as a resume whose directory is unknown": {spec: workerSpec, session: resumeSession,
			image: nextImage, known: pinned, refused: true},
		"a stale claim's own pair": {spec: workerSpec, session: resumeSession,
			image: nextImage, contract: older, known: pinned, plugins: own, installs: own},
		"a replaced pod": {spec: workerSpec, session: resumeSession,
			image: nextImage, contract: older, known: pinned, suspended: true, replaced: true},
		"a Spawn": {spec: workerSpec,
			image: nextImage, contract: older, known: pinned},
		"a daemon that pins no pair": {spec: workerSpec, session: resumeSession,
			image: nextImage, contract: older},
		"a Claude Code resume": {spec: claudeWorkerSpec, session: claudeTranscript(claim.RoleTester),
			image: nextImage, contract: older, known: pinned},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			spec := tc.spec(t)
			loc := g.spawn(spec)
			r2 := secondRuntime(t, g, func(o *Options) {
				o.Image, o.Plugins = tc.image, tc.known
				if !tc.resumeInCWDUnnamed {
					o.Contracts.ResumeInCWD = api.DaemonAPITaskBranchAdoption()
				}
			})()
			g.connectRunning(spec.Claim, loc.Sandbox.Generation)
			g.eventually("the role's launcher to report its child to the restarted daemon", func() bool {
				state, connected := r2.launchers.State(spec.Claim, loc.Sandbox.PodUID)
				return connected && state.Child != nil
			})
			holdContract(t, g, r2, loc.Sandbox.Name, tc.contract)
			if tc.suspended {
				suspendSandbox(t, g, r2, loc.Sandbox.Name)
			}
			before := startsTo(g, spec.Claim)
			spec.Generation, spec.BootToken, spec.ResumeSessionFile, spec.Plugins = 2, "boot-g2", tc.session, tc.plugins
			var newLoc runtime.Locator
			var err error
			if tc.session == "" {
				newLoc, err = r2.Spawn(g.ctx, spec)
			} else {
				newLoc, err = r2.Resume(g.ctx, &loc, spec)
			}
			if tc.refused {
				if !errors.Is(err, runtime.ErrResumeDirectoryUnknown) {
					t.Fatalf("the launch = %v, want runtime.ErrResumeDirectoryUnknown", err)
				}
				if after := startsTo(g, spec.Claim); after != before {
					t.Fatalf("the refused launch sent %d start commands, want none", after-before)
				}
				return
			}
			if err != nil {
				t.Fatalf("the launch: %v", err)
			}
			if replaced := newLoc.Sandbox.PodUID != loc.Sandbox.PodUID; replaced != tc.replaced {
				t.Fatalf("the launch replaced the pod: %t, want %t (pod %s, then %s)", replaced, tc.replaced, loc.Sandbox.PodUID, newLoc.Sandbox.PodUID)
			}
			start := lastStart(t, g, spec.Claim)
			if start.Generation != 2 {
				t.Fatalf("the last start sent is generation %d's, want the launch's generation 2", start.Generation)
			}
			at := slices.Index(start.Argv, "--")
			if at < 0 {
				t.Fatalf("the start %q carries no -- before the agent's command", start.Argv)
			}
			agent := start.Argv[at+1:]
			script := ""
			if len(agent) > 2 && agent[0] == "/bin/sh" && agent[1] == "-c" {
				script = agent[2]
			}
			slot, _ := spec.Claim.Slot()
			_, installed := pluginRoots(rolestart.PluginGenDir(launcher.RoleStateHome(string(slot)), spec.Generation))
			if tc.installs == nil {
				if strings.Contains(script, runtime.PiLegionPackage+"@") || slices.Contains(agent, installed) {
					t.Fatalf("the start %q installs a plugin pair, want none", agent)
				}
				if runtime.Of(spec.Backend) != runtime.BackendClaude && !slices.Contains(agent, legionPlugin) {
					t.Fatalf("the start %q loads no pi-legion of the image at %s", agent, legionPlugin)
				}
				return
			}
			for _, source := range []string{runtime.PiLegionPackage + "@" + tc.installs.PiLegion, runtime.PiEnvoyPackage + "@" + tc.installs.PiEnvoy} {
				if !strings.Contains(script, source) {
					t.Errorf("the start's install names no %s, want the pair %+v installed:\n%s", source, *tc.installs, script)
				}
			}
			if !slices.Contains(agent, installed) {
				t.Errorf("the start's agent command %q loads no installed pi-legion at %s", agent, installed)
			}
		})
	}
}

func TestAReplacementGenerationOutlivesTheKilledInstancesTerminatedStatus(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	name := SandboxName(workerToken)
	killed := g.spawn(workerSpec(t))

	session := launcherSessionOf(g, workerToken)
	session.Close()
	g.update(g.pod(name), func(p *corev1.Pod) {
		for i := range p.Status.ContainerStatuses {
			if p.Status.ContainerStatuses[i].Name == workerContainer {
				p.Status.ContainerStatuses[i] = terminated(workerContainer, 0, "Completed")
			}
		}
	})
	g.eventually("the store to see the killed roles container", func() bool {
		status := containerStatus(g.r.storedPod(name), workerContainer)
		return status != nil && status.State.Terminated != nil
	})
	if obs, err := g.r.Probe(g.ctx, killed); err != nil || obs.Kind != runtime.Gone {
		t.Fatalf("the killed generation is %s, want gone: %v", obs.Kind, err)
	}

	g.connect(workerToken)
	spec := workerSpec(t)
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-g2", resumeSession
	fresh, err := g.r.Resume(g.ctx, &killed, spec)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Sandbox.PodUID != killed.Sandbox.PodUID || fresh.Sandbox.Generation != 2 {
		t.Fatalf("the replacement is %+v, want generation 2 in the issue pod %s", fresh.Sandbox, killed.Sandbox.PodUID)
	}
	obs, err := g.r.Probe(g.ctx, fresh)
	if err != nil || obs.Kind != runtime.Alive {
		t.Fatalf("the replacement generation is %s (%s), want alive: %v", obs.Kind, obs.Detail, err)
	}
}

func TestTheSecretsHoldTheLaunchsCredentialsWhenRunningIsPatched(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	var mu sync.Mutex
	var atRunning []string
	name := SandboxName(workerToken)
	g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if a.(k8stesting.PatchAction).GetName() == name && modePatched(t, string(a.(k8stesting.PatchAction).GetPatch()), modeRunning) {
			mu.Lock()
			defer mu.Unlock()
			provision, role := g.secret(secretName(name)), g.secret(roleSecretName(name, claim.RoleTester))
			switch {
			case provision == nil || role == nil:
				atRunning = append(atRunning, "missing secret")
			case len(provision.Data[provisionTokenKey]) == 0 || len(provision.Data[cacheTokenKey]) == 0 || len(role.Data[LauncherTokenFile]) == 0:
				atRunning = append(atRunning, "incomplete secrets")
			default:
				atRunning = append(atRunning, "ok")
			}
		}
		return false, nil, nil
	})
	spec := workerSpec(t)
	firstToken := spec.BootToken
	first := g.spawn(spec)
	if err := g.r.Stop(g.ctx, first); err != nil {
		t.Fatal(err)
	}
	spec.Generation, spec.BootToken = 2, "boot-g2"
	second := g.spawn(spec)
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(atRunning, ", ") != "ok" {
		t.Fatalf("the secrets at each Running patch: %v, want one complete patch", atRunning)
	}
	if first.Sandbox.PodUID != second.Sandbox.PodUID || first.Incarnation == second.Incarnation {
		t.Fatalf("the second generation ran at %s after %s, want a new generation in the same pod", second.Incarnation, first.Incarnation)
	}
	var tokens []string
	for _, frame := range g.sent(workerToken) {
		if s, ok := frame.(shimwire.LauncherStart); ok {
			tokens = append(tokens, s.Files[bootTokenKey])
		}
	}
	if strings.Join(tokens, ", ") != firstToken+", boot-g2" {
		t.Fatalf("the launcher was started with %v", tokens)
	}
	for _, secret := range []string{secretName(name), roleSecretName(name, claim.RoleTester)} {
		for key, value := range g.secret(secret).Data {
			if string(value) == firstToken || string(value) == "boot-g2" {
				t.Fatalf("Secret %s carries a boot token as %s", secret, key)
			}
		}
	}
}

func TestASecretOwnedByAnEarlierSandboxIsReplaced(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	g := newRig(t, []k8sruntime.Object{&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: secretName(name), Namespace: testNamespace, UID: "uid-secret-old", OwnerReferences: []metav1.OwnerReference{{
			APIVersion: "agents.x-k8s.io/v1beta1", Kind: "Sandbox", Name: name, UID: "uid-sandbox-released",
		}}},
	}})
	g.spawn(workerSpec(t))
	expectSteps(t, steps(t, g.writes(), name), "create sandbox", "delete secret", "create secret", "write template", "run", "record addresses")
	if secret := g.secret(secretName(name)); secret.UID == "uid-secret-old" || secret.OwnerReferences[0].UID != g.sandbox(name).UID {
		t.Fatalf("secret %s owned by %+v", secret.UID, secret.OwnerReferences)
	}
}

func TestAPodOfATreeLaunchesWhileAnotherIsStillInitializing(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.autoStart.Store(false)
	g.spawn(rootSpec(t))
	root := SandboxName(rootToken)
	g.launcher(childToken)
	done := make(chan error, 1)
	go func() {
		_, err := g.r.Spawn(g.ctx, childSpec(t))
		done <- err
	}()
	if err := testwait.Receive(t, "the child issue's launch", done); err != nil {
		t.Fatalf("the child issue's launch: %v; it may have waited on the root's workspace-init", err)
	}
	if pod := g.pod(root); pod == nil || pod.Status.Phase != corev1.PodPending {
		t.Fatalf("the root's pod is %+v, want it still Pending in workspace-init", pod)
	}
	if got := steps(t, g.writes(), SandboxName(childToken)); !slices.Contains(got, "run") {
		t.Fatalf("the child issue's writes are %v, want its pod set Running", got)
	}
}

func TestAPatchIsFencedToTheSandboxItRead(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.spawn(workerSpec(t))
	name := SandboxName(workerToken)
	read := g.sandbox(name)
	replacement := *read
	replacement.UID = types.UID("uid-sandbox-replacement")
	u, err := encodeSandbox(replacement)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.dyn.Tracker().Update(sandboxGVR, u, testNamespace); err != nil {
		t.Fatal(err)
	}
	if _, err := g.r.suspend(g.ctx, read); err == nil {
		t.Fatal("a patch fenced to another uid was applied")
	}
	if g.sandbox(name).mode() != modeRunning {
		t.Fatal("the replaced sandbox was written")
	}
}

func TestALaunchReturnsOnlyOnceTheSandboxStoreHoldsItsRunningPatch(t *testing.T) {
	t.Parallel()
	for _, launches := range []int{1, 2} {
		t.Run(fmt.Sprintf("launch %d", launches), func(t *testing.T) {
			t.Parallel()
			hold, release := make(chan struct{}), make(chan struct{})
			var from int64
			g := newRig(t, nil, withHeldSandboxEvents(release, func(event watch.Event) bool {
				select {
				case <-hold:
				default:
					return false
				}
				u, ok := event.Object.(*unstructured.Unstructured)
				if !ok {
					return false
				}
				mode, _, _ := unstructured.NestedString(u.Object, "spec", "operatingMode")
				return mode == modeRunning && u.GetGeneration() > from
			}))
			name := SandboxName(workerToken)
			var loc runtime.Locator
			for launch := range launches {
				spec := workerSpec(t)
				if launch > 0 {
					g.update(g.pod(name), func(p *corev1.Pod) {
						p.Status = corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{terminated(workerContainer, 137, "Error")}}
					})
					g.eventually("the store to see the pod fail", func() bool { return terminal(g.r.storedPod(name)) })
					spec.Generation = uint64(launch + 1)
				}
				if launch < launches-1 {
					loc = g.spawn(spec)
					continue
				}
				fc := clocktest.New(rigNow)
				g.r.clock = fc
				if s := g.sandbox(name); s != nil {
					from = s.Generation
				}
				close(hold)
				old := g.pod(name)
				g.launcher(spec.Claim)
				result := spawnAsync(g, spec)
				ended := func() bool { return len(result) > 0 }
				fresh := testwait.Until(t, "the launch's new pod in the pod store", func() (*corev1.Pod, bool) {
					pod := g.r.storedPod(name)
					if pod == nil || pod.DeletionTimestamp != nil || (old != nil && pod.UID == old.UID) {
						return nil, ended()
					}
					return pod, true
				})
				g.step(fc, ended)
				if fresh != nil && !ended() && g.secret(roleSecretName(name, claim.RoleTester)).Annotations[launcherPodUIDAnnotation] != string(fresh.UID) {
					close(release)
				}
				g.stepTo(fc, fc.Now().Add(time.Minute), ended)
				if !ended() {
					t.Fatalf("the launch still waits %s of the rig's fake clock after its new pod reached the pod store", fc.Now().Sub(rigNow))
				}
				done := testwait.Receive(t, "the launch", result)
				if done.err != nil {
					t.Fatalf("spawn %s: %v", spec.Claim, done.err)
				}
				loc = done.loc
			}
			stored, err := g.r.storedSandbox(name)
			if err != nil || stored == nil {
				t.Fatalf("the Sandbox store right after Spawn holds no Sandbox (%v)", err)
			}
			api := g.sandbox(name)
			if api.Generation == 0 {
				t.Fatal("the rig's Sandbox patches bumped no generation, so this table cannot tell the Running patch from an earlier copy")
			}
			if stored.Generation != api.Generation || stored.mode() != modeRunning {
				t.Fatalf("the Sandbox store right after Spawn shows it %s at generation %d; the API holds generation %d, Running",
					stored.mode(), stored.Generation, api.Generation)
			}
			if obs, err := g.r.Probe(g.ctx, loc); err != nil || obs.Kind != runtime.Alive {
				t.Fatalf("Probe right after Spawn: %s %q, %v; want Alive", obs.Kind, obs.Detail, err)
			}
		})
	}
}

func TestALaunchThatFailsAfterRunningLeavesItsSandboxSuspended(t *testing.T) {
	t.Parallel()
	fc := clocktest.New(rigNow)
	g := newRig(t, nil, withOptions(func(o *Options) { o.BootTimeout = 300 * time.Millisecond }))
	g.r.clock = fc
	g.setHold(true)
	result := make(chan error, 1)
	go func() { _, err := g.r.Spawn(g.ctx, workerSpec(t)); result <- err }()
	name := SandboxName(workerToken)
	g.eventually("the store to hold the Running Sandbox", func() bool {
		s, err := g.r.storedSandbox(name)
		return err == nil && s != nil && s.mode() == modeRunning
	})
	awaitArmedAt(t, fc, "the launch's new pod recheck", fc.Now().Add(recheckInterval), nil)
	fc.Advance(g.r.bootTimeout)
	if err := testwait.Receive(t, "the launch", result); err == nil || !strings.Contains(err.Error(), "wait for its new pod") {
		t.Fatalf("Spawn: %v, want the new pod's timeout", err)
	}
	expectSteps(t, steps(t, g.writes(), name), "create sandbox", "create secret", "write template", "run", "suspend")
	if mode := g.sandbox(name).mode(); mode != modeSuspended {
		t.Fatalf("the failed launch left its sandbox %s", mode)
	}
}

func TestFailedNativeLaunchOnlySuspendsItsOwnRunningSandbox(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		newVersion bool
		wantMode   string
	}{
		{name: "unchanged Sandbox", wantMode: modeSuspended},
		{name: "newer Sandbox", newVersion: true, wantMode: modeRunning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fc := clocktest.New(rigNow)
			spec := workerSpec(t)
			spec.TaskScope = true
			spec.PrepareTaskPodStart = func(context.Context, runtime.Locator) error {
				return errors.New("the fixture holds creation of the Pod")
			}
			name := SandboxName(spec.Claim)
			suspended := sandboxObject(t, name, "uid-sandbox-suspended", modeSuspended, claimLabels(spec.Role),
				metav1.Condition{Type: conditionSuspended, Status: metav1.ConditionTrue, ObservedGeneration: 2,
					LastTransitionTime: metav1.NewTime(rigNow), Reason: "PodTerminated"})
			g := newRig(t, []k8sruntime.Object{suspended}, withOptions(func(o *Options) { o.BootTimeout = 300 * time.Millisecond }))
			g.r.clock = fc
			g.setHold(true)
			g.dyn.PrependReactor("patch", "sandboxes", fenceSandboxMergePatches(g))
			result := make(chan error, 1)
			go func() { _, err := g.r.Spawn(g.ctx, spec); result <- err }()
			g.eventually("the store to hold the Running Sandbox", func() bool {
				select {
				case err := <-result:
					t.Fatalf("native launch returned before its Sandbox was Running: %v", err)
				default:
				}
				s, err := g.r.storedSandbox(name)
				return err == nil && s != nil && s.mode() == modeRunning
			})
			awaitArmedAt(t, fc, "the native launch's new Pod recheck", fc.Now().Add(recheckInterval), nil)
			running := g.sandbox(name)
			if running.mode() != modeRunning || running.ResourceVersion == "" {
				t.Fatalf("the native launch did not write a versioned Running Sandbox: %+v", running)
			}
			version := running.ResourceVersion
			if tc.newVersion {
				version = nextRigVersion()
				setResourceVersion(g, name, version)
			}
			fc.Advance(g.r.bootTimeout)
			if err := testwait.Receive(t, "the native launch", result); err == nil || !strings.Contains(err.Error(), "wait for its new pod") {
				t.Fatalf("Spawn: %v, want the new Pod's timeout", err)
			}
			current := g.sandbox(name)
			if current.UID != running.UID || current.mode() != tc.wantMode || tc.newVersion && current.ResourceVersion != version {
				t.Fatalf("failed native launch left Sandbox %s at version %s in mode %s, want %s and a newer version untouched",
					current.UID, current.ResourceVersion, current.mode(), tc.wantMode)
			}
		})
	}
}

func TestALaunchThatWaitsOutItsPodSaysWhatTheSandboxReports(t *testing.T) {
	t.Parallel()
	blocked := metav1.Condition{
		Type: conditionReady, Status: metav1.ConditionFalse, Reason: "PodSchedulingBlocked",
		Message: "0/3 nodes are available: 3 Insufficient cpu.",
	}
	fc := clocktest.New(rigNow)
	g := newRig(t, nil, withOptions(func(o *Options) { o.BootTimeout = 300 * time.Millisecond }))
	g.r.clock = fc
	g.setHold(true)
	apply := applySandboxPatches(g.dyn.Tracker())
	g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		handled, object, err := apply(a)
		if !handled || err != nil || !modePatched(t, string(a.(k8stesting.PatchAction).GetPatch()), modeRunning) {
			return handled, object, err
		}
		patched := object.(*unstructured.Unstructured)
		s, err := decodeSandbox(patched)
		if err != nil {
			return true, object, err
		}
		blocked.ObservedGeneration = s.Generation
		status := map[string]any{"conditions": []any{map[string]any{
			"type": blocked.Type, "status": string(blocked.Status), "reason": blocked.Reason,
			"message": blocked.Message, "observedGeneration": blocked.ObservedGeneration,
			"lastTransitionTime": metav1.NewTime(rigNow).Format(time.RFC3339),
		}}}
		if err := unstructured.SetNestedMap(patched.Object, status, "status"); err != nil {
			return true, object, err
		}
		return true, patched, g.dyn.Tracker().Update(sandboxGVR, patched, testNamespace)
	})

	result := make(chan error, 1)
	go func() { _, err := g.r.Spawn(g.ctx, workerSpec(t)); result <- err }()
	name := SandboxName(workerToken)
	g.eventually("the store to hold the Running Sandbox with Ready=False PodSchedulingBlocked", func() bool {
		s, err := g.r.storedSandbox(name)
		if err != nil || s == nil || s.mode() != modeRunning {
			return false
		}
		ready := s.condition(conditionReady)
		return ready != nil && ready.Status == blocked.Status && ready.Reason == blocked.Reason
	})
	awaitArmedAt(t, fc, "the launch's new pod recheck", fc.Now().Add(recheckInterval), nil)
	fc.Advance(g.r.bootTimeout)

	err := testwait.Receive(t, "the launch", result)

	if err == nil {
		t.Fatal("Spawn returned no error though its pod never came")
	}
	for _, want := range []string{"wait for its new pod", "PodSchedulingBlocked", "0/3 nodes are available: 3 Insufficient cpu."} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Spawn error = %q, want it to name %q", err, want)
		}
	}
}

func TestBootRefusesWhenTheAPIServerRefusesTheConnection(t *testing.T) {
	t.Parallel()
	address := "http://" + testport.Refused(t)
	boot, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_, err := New(boot, &rest.Config{Host: address}, testOptions())

	if err == nil {
		t.Fatal("New returned a runtime though every list its informers made was refused")
	}
	for _, want := range []string{"sandbox runtime", "store may be stale", "connection refused"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("New = %q, want it to name %q", err, want)
		}
	}
}

type deadlineTokens struct{ bounded []bool }

func (d *deadlineTokens) Token(ctx context.Context, repo ghrepo.Repository) (string, error) {
	_, ok := ctx.Deadline()
	d.bounded = append(d.bounded, ok)
	return "ghs_provision_" + repo.Owner(), nil
}

func TestTheProvisioningTokenMintIsBounded(t *testing.T) {
	t.Parallel()
	tokens := &deadlineTokens{}
	g := newRig(t, nil, withOptions(func(o *Options) { o.Tokens = tokens }))
	g.spawn(workerSpec(t))
	if len(tokens.bounded) != 2 || slices.Contains(tokens.bounded, false) {
		t.Fatalf("mints bounded: %v, want the provisioning token's and the cache's, each with a deadline", tokens.bounded)
	}
}

func TestAFailedStepOfAnIssuePodsProvisioningReleasesThePodsTurn(t *testing.T) {
	t.Parallel()
	failure := errors.New("the step failed")
	for name, tc := range map[string]struct {
		fail func(t *testing.T, failed *atomic.Bool) (rigOption, func(g *rig) runtime.SpawnSpec)
		want string
	}{
		"the provisioning-token mint": {
			fail: func(t *testing.T, failed *atomic.Bool) (rigOption, func(g *rig) runtime.SpawnSpec) {
				tokens := &outageTokens{failed: failed}
				return withOptions(func(o *Options) { o.Tokens = tokens }), func(*rig) runtime.SpawnSpec { return rootSpec(t) }
			},
			want: "mint the provisioning token for sjawhar",
		},
		"the provisioning Secret's write": {
			fail: func(t *testing.T, failed *atomic.Bool) (rigOption, func(g *rig) runtime.SpawnSpec) {
				return withOptions(func(*Options) {}), func(g *rig) runtime.SpawnSpec {
					provisioning := secretName(SandboxName(rootToken))
					g.kube.PrependReactor("create", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
						if a.(k8stesting.CreateAction).GetObject().(*corev1.Secret).Name == provisioning && failed.CompareAndSwap(false, true) {
							return true, nil, failure
						}
						return false, nil, nil
					})
					return rootSpec(t)
				}
			},
			want: "write its provisioning secret",
		},
		"a role's github credential mint": {
			fail: func(t *testing.T, failed *atomic.Bool) (rigOption, func(g *rig) runtime.SpawnSpec) {
				credential := func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
					if failed.CompareAndSwap(false, true) {
						return ghconfig.Bundle{}, errors.New("no installation token: GitHub is down")
					}
					return staticCredential(ctx, issue, role, repo)
				}
				return withOptions(func(o *Options) { o.GitHubBundles = appauth.BundlesOf(credential) }), func(*rig) runtime.SpawnSpec { return rootSpec(t) }
			},
			want: "write its launcher secrets: write the github credential for " + string(claim.Roles[0]) + ": no installation token",
		},
	} {
		t.Run(name, func(t *testing.T) {
			var failed atomic.Bool
			option, arm := tc.fail(t, &failed)
			g := newRig(t, nil, option)
			spec := arm(g)
			g.launcher(spec.Claim)
			if err := failedLaunch(t, g, spec); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Spawn = %v, want the failure of %s", err, name)
			}
			taking, cancel := context.WithTimeout(g.ctx, time.Second)
			defer cancel()
			unlock, err := g.r.lockPod(taking, SandboxName(spec.Claim))
			if err != nil {
				t.Fatalf("the pod's launch turn is still held after the failed launch: %v", err)
			}
			unlock()
			g.spawn(spec)
		})
	}
}

func failedLaunch(t *testing.T, g *rig, spec runtime.SpawnSpec) error {
	t.Helper()
	return failedLaunchOn(t, g, testwait.Context(t), spec)
}

func failedLaunchOn(t *testing.T, g *rig, launching context.Context, spec runtime.SpawnSpec) error {
	t.Helper()
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("Spawn panicked: %v", p)
		}
	}()
	_, err := g.r.Spawn(launching, spec)
	return err
}

type outageTokens struct{ failed *atomic.Bool }

func (o *outageTokens) Token(ctx context.Context, repo ghrepo.Repository) (string, error) {
	if o.failed.CompareAndSwap(false, true) {
		return "", errors.New("no installation token: GitHub is down")
	}
	return staticTokens{}.Token(ctx, repo)
}

func TestOnlyAPodsUnboundLaunchersReplaceItNotAFailedRead(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		unbind   func(g *rig, secret string, fail *atomic.Bool)
		failure  error
		fails    bool
		replaced bool
	}{
		"a read the client gives up on": {
			unbind:  func(_ *rig, _ string, fail *atomic.Bool) { fail.Store(true) },
			failure: fmt.Errorf("the client gave up waiting for the answer: %w", context.DeadlineExceeded),
			fails:   true,
		},
		"a read the server answers overloaded": {
			unbind:  func(_ *rig, _ string, fail *atomic.Bool) { fail.Store(true) },
			failure: apierrors.NewInternalError(errors.New("etcdserver: request timed out")),
		},
		"a Secret that is gone": {
			unbind: func(g *rig, secret string, _ *atomic.Bool) {
				if err := g.kube.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("secrets"), testNamespace, secret); err != nil {
					g.t.Fatal(err)
				}
			},
			replaced: true,
		},
		"a Secret that is not the Sandbox's": {
			unbind: func(g *rig, secret string, _ *atomic.Bool) {
				editSecret(g, secret, func(s *corev1.Secret) { s.OwnerReferences = nil })
			},
			replaced: true,
		},
		"a Secret that binds another pod": {
			unbind: func(g *rig, secret string, _ *atomic.Bool) {
				editSecret(g, secret, func(s *corev1.Secret) { s.Annotations[launcherPodUIDAnnotation] = "uid-another-pod" })
			},
			replaced: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			testerLoc := g.spawn(workerSpec(t))
			sandboxName := testerLoc.Sandbox.Name
			reviewerSecret := roleSecretName(sandboxName, claim.RoleReviewer)
			var fail atomic.Bool
			g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if a.(k8stesting.GetAction).GetName() == reviewerSecret && fail.CompareAndSwap(true, false) {
					return true, nil, tc.failure
				}
				return false, nil, nil
			})
			tc.unbind(g, reviewerSecret, &fail)

			reviewer := testSpec(t, otherToken, claim.RoleReviewer, testTree)
			if tc.fails {
				g.launcher(reviewer.Claim)
				err := failedLaunch(t, g, reviewer)
				if err == nil || !strings.Contains(err.Error(), "read its pod's launcher bindings") || !strings.Contains(err.Error(), tc.failure.Error()) {
					t.Fatalf("Spawn = %v, want the failed read of %s", err, reviewerSecret)
				}
				if pod := g.pod(sandboxName); pod == nil || string(pod.UID) != testerLoc.Sandbox.PodUID {
					t.Fatalf("a failed read replaced the pod the tester runs in (%s), want it kept", testerLoc.Sandbox.PodUID)
				}
				if mode := g.sandbox(sandboxName).mode(); mode != modeRunning {
					t.Fatalf("a failed read left the Sandbox %s, want it running", mode)
				}
				if obs, err := g.r.Probe(g.ctx, testerLoc); err != nil || obs.Kind != runtime.Alive {
					t.Fatalf("the tester after its sibling's failed start: %s (%v), want alive", obs.Kind, err)
				}
			}
			reviewerLoc := g.spawn(reviewer)
			if replaced := reviewerLoc.Sandbox.PodUID != testerLoc.Sandbox.PodUID; replaced != tc.replaced {
				t.Fatalf("the reviewer's start replaced the pod: %t, want %t", replaced, tc.replaced)
			}
			if fail.Load() {
				t.Fatalf("the reviewer's start never read %s, want its binding read", reviewerSecret)
			}
		})
	}
}

func editSecret(g *rig, name string, edit func(*corev1.Secret)) {
	g.t.Helper()
	secret := g.secret(name)
	if secret == nil {
		g.t.Fatalf("no Secret %s", name)
	}
	next := secret.DeepCopy()
	edit(next)
	if err := g.kube.Tracker().Update(corev1.SchemeGroupVersion.WithResource("secrets"), next, testNamespace); err != nil {
		g.t.Fatal(err)
	}
}

func TestAFailedLauncherBindingReadNeverLeavesASupervisedRoleChildRunning(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	machine, store, _ := supervisedSandboxMachine(t, g, spec)
	first := startSupervisedSandboxRole(t, g, machine, spec, resumeSession)

	secret := roleSecretName(first.Sandbox.Name, claim.RoleTester)
	g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if a.(k8stesting.GetAction).GetName() == secret {
			return true, nil, fmt.Errorf("the client gave up waiting for the answer: %w", context.DeadlineExceeded)
		}
		return false, nil, nil
	})
	err := machine.Handle(g.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *first, Kind: runtime.StaleAddress, At: rigNow,
	}})
	if err == nil || !strings.Contains(err.Error(), "read its pod's launcher bindings") {
		t.Fatalf("StaleAddress = %v, want the binding-read failure", err)
	}
	if got := machine.Claim(); got.State != supervise.StateExhausted || got.Budgets.LaunchFailures != 3 || got.Locator != nil {
		t.Fatalf("claim after the persistent failures = %+v, want exhausted with three launch failures and no locator", got)
	}
	if recorded, found := g.r.recorded(spec.Claim); found {
		t.Errorf("runtime still records %s after the failed claim", recorded.Incarnation)
	}
	state, connected := g.r.launchers.State(spec.Claim, first.Sandbox.PodUID)
	if !connected || state.Child != nil {
		t.Fatalf("the failed claim left launcher connected=%t child=%+v, want no child", connected, state.Child)
	}
	if stored := store.claim; stored.State != supervise.StateExhausted || stored.Locator != nil {
		t.Errorf("stored claim after failure = %+v, want exhausted with no locator", stored)
	}
}

func TestAnAPIServerThrottleOnTheAddressRecordSpendsNoLaunchBudget(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		answer  func(refused int32) error
		err     string
		refused func(int32) bool
		want    string
	}{
		"no refusal (the control)": {
			answer:  func(int32) error { return nil },
			refused: func(n int32) bool { return n == 0 }, want: "none",
		},
		"five refusals": {
			answer: func(refused int32) error {
				if refused >= 5 {
					return nil
				}
				return etcdThrottled()
			},
			refused: func(n int32) bool { return n == 5 }, want: "5",
		},
		"a refusal of the record, charged once per try": {
			answer: func(int32) error {
				return apierrors.NewForbidden(sandboxGVR.GroupResource(), SandboxName(workerToken), errors.New("the daemon's identity may not patch it"))
			},
			err:     "record the addresses its generation is handed",
			refused: func(n int32) bool { return n == 3 }, want: "3, once per charged try",
		},
		"a throttle past the launch's deadline, charged once per try": {
			answer:  func(int32) error { return apierrors.NewInternalError(errors.New(etcdThrottle)) },
			err:     "etcdserver: throttle: too many requests",
			refused: func(n int32) bool { return n > 3 }, want: "more than 3, each try sending it again while the throttle lasted",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withTestBootTimeout())
			spec := workerSpec(t)
			machine, _, _ := supervisedSandboxMachine(t, g, spec)
			first := startSupervisedSandboxRole(t, g, machine, spec, resumeSession)
			var refused atomic.Int32
			g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if !strings.Contains(string(a.(k8stesting.PatchAction).GetPatch()), addressesAnnotation(claim.RoleTester)) {
					return false, nil, nil
				}
				answer := tc.answer(refused.Load())
				if answer == nil {
					return false, nil, nil
				}
				refused.Add(1)
				return true, nil, answer
			})
			start := time.Now()
			err := machine.Handle(g.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *first, Kind: runtime.StaleAddress, At: rigNow}})
			if elapsed := time.Since(start); elapsed > time.Minute {
				t.Fatalf("the relaunch took %s, want its tries bounded by the two-second boot timeout", elapsed)
			}
			got := machine.Claim()
			if tc.err == "" {
				if err != nil {
					t.Fatalf("relaunch: %v", err)
				}
				if got.State == supervise.StateFailed || got.State == supervise.StateExhausted || got.Budgets.LaunchFailures != 0 || got.Locator == nil {
					t.Fatalf("claim after the relaunch = %+v, want launched with no launch failure", got)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("relaunch = %v, want %q", err, tc.err)
				}
				if got.State != supervise.StateExhausted || got.Budgets.LaunchFailures != 3 || got.Locator != nil {
					t.Fatalf("claim after the relaunch = %+v, want exhausted with three launch failures", got)
				}
			}
			if n := refused.Load(); !tc.refused(n) {
				t.Fatalf("the server refused %d address records, want %s", n, tc.want)
			}
		})
	}
}

func TestAPrepareRefusalOnResumeNeverLeavesASupervisedRoleChildRunning(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		sessionFile string
		mutate      func(*runtime.SpawnSpec)
		want        string
	}{
		"a missing prompt file": {
			sessionFile: resumeSession,
			mutate: func(spec *runtime.SpawnSpec) {
				spec.Prompt.RolePromptPaths = []string{"/missing/role-prompt.md"}
			},
			want: "prompt file",
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			spec := workerSpec(t)
			machine, store, specs := supervisedSandboxMachine(t, g, spec)
			first := startSupervisedSandboxRole(t, g, machine, spec, tc.sessionFile)
			next := spec
			if tc.mutate != nil {
				tc.mutate(&next)
			}
			specs.next = &next
			err := machine.Handle(g.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
				Locator: *first, Kind: runtime.StaleAddress, At: rigNow,
			}})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("StaleAddress = %v, want the prepare refusal %q", err, tc.want)
			}
			if got := machine.Claim(); got.State != supervise.StateExhausted || got.Budgets.LaunchFailures != 3 || got.Locator != nil {
				t.Fatalf("claim after the persistent prepare refusal = %+v, want exhausted with three launch failures and no locator", got)
			}
			if recorded, found := g.r.recorded(spec.Claim); found {
				t.Errorf("runtime still records %s after the failed claim", recorded.Incarnation)
			}
			state, connected := g.r.launchers.State(spec.Claim, first.Sandbox.PodUID)
			if !connected || state.Child != nil {
				t.Fatalf("the failed claim left launcher connected=%t child=%+v, want no child", connected, state.Child)
			}
			if stored := store.claim; stored.State != supervise.StateExhausted || stored.Locator != nil {
				t.Errorf("stored claim after failure = %+v, want exhausted with no locator", stored)
			}
		})
	}
}

func TestASpecBuilderRefusalOnResumeNeverLeavesASupervisedRoleChildRunning(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	machine, store, specs := supervisedSandboxMachine(t, g, spec)
	first := startSupervisedSandboxRole(t, g, machine, spec, resumeSession)
	specs.err = errors.New("the deployment instructions could not be read")
	err := machine.Handle(g.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *first, Kind: runtime.StaleAddress, At: rigNow,
	}})
	if err == nil || !strings.Contains(err.Error(), "build the launch") {
		t.Fatalf("StaleAddress = %v, want the Spec-builder refusal", err)
	}
	if got := machine.Claim(); got.State != supervise.StateExhausted || got.Budgets.LaunchFailures != 3 || got.Locator != nil {
		t.Fatalf("claim after the persistent Spec refusal = %+v, want exhausted with three launch failures and no locator", got)
	}
	if recorded, found := g.r.recorded(spec.Claim); found {
		t.Errorf("runtime still records %s after the failed claim", recorded.Incarnation)
	}
	state, connected := g.r.launchers.State(spec.Claim, first.Sandbox.PodUID)
	if !connected || state.Child != nil {
		t.Fatalf("the failed claim left launcher connected=%t child=%+v, want no child", connected, state.Child)
	}
	if stored := store.claim; stored.State != supervise.StateExhausted || stored.Locator != nil {
		t.Errorf("stored claim after failure = %+v, want exhausted with no locator", stored)
	}
}

func TestASpawnRefusalForAnUnregisteredClaimNeverLeavesItsChildRunning(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	machine, store, _ := supervisedSandboxMachine(t, g, spec)
	g.launcher(spec.Claim)
	if err := machine.Handle(g.ctx, supervise.RequestSpawn{Claim: spec.Claim}); err != nil {
		t.Fatalf("initial Spawn: %v", err)
	}
	first := machine.Claim().Locator
	if first == nil {
		t.Fatal("initial Spawn left the Machine without a locator")
	}
	if err := machine.Handle(g.ctx, supervise.StreamHello{Claim: spec.Claim, Generation: 1}); err != nil {
		t.Fatalf("hello for generation 1: %v", err)
	}
	if got := machine.Claim().State; got != supervise.StateShimConnected {
		t.Fatalf("role state = %s, want shim_connected and unregistered", got)
	}
	secret := roleSecretName(first.Sandbox.Name, claim.RoleTester)
	g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if a.(k8stesting.GetAction).GetName() == secret {
			return true, nil, fmt.Errorf("the client gave up waiting for the answer: %w", context.DeadlineExceeded)
		}
		return false, nil, nil
	})
	err := machine.Handle(g.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *first, Kind: runtime.StaleAddress, At: rigNow,
	}})
	if err == nil || !strings.Contains(err.Error(), "read its pod's launcher bindings") {
		t.Fatalf("StaleAddress = %v, want the binding-read failure", err)
	}
	if got := machine.Claim(); got.State != supervise.StateExhausted || got.Budgets.LaunchFailures != 3 || got.Locator != nil {
		t.Fatalf("claim after the persistent Spawn refusal = %+v, want exhausted with three launch failures and no locator", got)
	}
	if recorded, found := g.r.recorded(spec.Claim); found {
		t.Errorf("runtime still records %s after the failed claim", recorded.Incarnation)
	}
	state, connected := g.r.launchers.State(spec.Claim, first.Sandbox.PodUID)
	if !connected || state.Child != nil {
		t.Fatalf("the failed claim left launcher connected=%t child=%+v, want no child", connected, state.Child)
	}
	if stored := store.claim; stored.State != supervise.StateExhausted || stored.Locator != nil {
		t.Errorf("stored claim after failure = %+v, want exhausted with no locator", stored)
	}
}

func startSupervisedSandboxRole(
	t *testing.T, g *rig, machine *supervise.Machine, spec runtime.SpawnSpec, sessionFile string,
) *runtime.Locator {
	t.Helper()

	g.launcher(spec.Claim)
	if err := machine.Handle(g.ctx, supervise.RequestSpawn{Claim: spec.Claim}); err != nil {
		t.Fatalf("initial Spawn: %v", err)
	}
	first := machine.Claim().Locator
	if first == nil {
		t.Fatal("initial Spawn left the Machine without a locator")
	}
	for _, event := range []supervise.Event{
		supervise.StreamHello{Claim: spec.Claim, Generation: 1},
		supervise.RequestRegister{Claim: spec.Claim, Generation: 1, Session: "ses-tester", SessionFile: sessionFile, PluginContract: 24},
		supervise.RequestReady{Claim: spec.Claim, Generation: 1, Session: "ses-tester"},
	} {
		if err := machine.Handle(g.ctx, event); err != nil {
			t.Fatalf("%T for generation 1: %v", event, err)
		}
	}
	if got := machine.Claim().State; got != supervise.StateReady {
		t.Fatalf("initial role state = %s, want ready", got)
	}
	return first
}

func TestAStartWhoseAnswerIsDelayedPastItsDeadlineIsStoppedBeforeResumeReturns(t *testing.T) {
	t.Parallel()
	for name, previous := range map[string]bool{
		"without a previous locator":              false,
		"on the same pod as its previous locator": true,
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			spec := workerSpec(t)
			first := g.spawn(spec)
			delayed := g.scriptedStartLauncher(spec.Claim, 1, func(shimwire.LauncherStart) *shimwire.LauncherStartResult { return nil })
			spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-g2", resumeSession
			var prev *runtime.Locator
			if previous {
				prev = &first
			}
			g.eventually("the runtime to hold the scripted launcher's first state", func() bool {
				_, ready := g.r.launchers.State(spec.Claim, first.Sandbox.PodUID)
				return ready
			})
			fc := clocktest.New(rigNow)
			g.r.clock = fc
			resumed := make(chan error, 1)
			go func() { _, err := g.r.Resume(g.ctx, prev, spec); resumed <- err }()
			if start := delayed.start(t, 2); start.Generation != 2 {
				t.Fatalf("Start = generation %d, want generation 2", start.Generation)
			}
			fc.Advance(g.opts.BootTimeout + g.opts.TerminationGrace)
			if err := testwait.Receive(t, "the Resume", resumed); err == nil || !strings.Contains(err.Error(), "start through its authenticated launcher") {
				t.Fatalf("Resume = %v, want the delayed Start's deadline", err)
			}
			if stop := delayed.stop(t, 2); stop.Generation != 2 {
				t.Fatalf("Stop = generation %d, want the Start's generation 2", stop.Generation)
			}
			if recorded, found := g.r.recorded(spec.Claim); found {
				t.Errorf("runtime still records %s after the failed Resume", recorded.Incarnation)
			}
			g.eventually("the launcher to report generation 2 ended", func() bool {
				state, connected := g.r.launchers.State(spec.Claim, first.Sandbox.PodUID)
				return connected && state.LastExit != nil && state.LastExit.Generation == 2
			})
			state, connected := g.r.launchers.State(spec.Claim, first.Sandbox.PodUID)
			if !connected || state.Child != nil || state.LastExit == nil || state.LastExit.Generation != 2 {
				t.Fatalf("launcher after the delayed Start = connected=%t state=%+v, want generation 2 ended", connected, state)
			}
		})
	}
}

func TestAnOKStartAnswerNamingAnotherGenerationIsStoppedNotTakenAsARefusal(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	first := g.spawn(spec)
	misanswering := g.scriptedStartLauncher(spec.Claim, 1, func(start shimwire.LauncherStart) *shimwire.LauncherStartResult {
		return &shimwire.LauncherStartResult{ID: start.ID, OK: true, RunningGeneration: start.Generation - 1}
	})
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-g2", resumeSession
	_, err := g.r.Resume(g.ctx, &first, spec)
	if start := misanswering.start(t, 2); start.Generation != 2 {
		t.Fatalf("Start = generation %d, want generation 2", start.Generation)
	}
	if stop := misanswering.stop(t, 2); stop.Generation != 2 {
		t.Fatalf("Stop = generation %d, want the Start's generation 2", stop.Generation)
	}
	var refused launcherconn.StartRefusal
	if err == nil || errors.As(err, &refused) || !strings.Contains(err.Error(), "answered OK naming generation 1") {
		t.Fatalf("Resume = %v, want the mismatched answer as an unknown outcome, not a refusal", err)
	}
	if recorded, found := g.r.recorded(spec.Claim); found {
		t.Errorf("runtime still records %s after the failed Resume", recorded.Incarnation)
	}
	g.eventually("the launcher to report generation 2 ended", func() bool {
		state, connected := g.r.launchers.State(spec.Claim, first.Sandbox.PodUID)
		return connected && state.LastExit != nil && state.LastExit.Generation == 2
	})
	if state, connected := g.r.launchers.State(spec.Claim, first.Sandbox.PodUID); !connected || state.Child != nil {
		t.Fatalf("launcher after the mismatched answer = connected=%t state=%+v, want no child", connected, state)
	}
}

func TestAGenerationThatMayStillRunHoldsTheNextStart(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	first := g.spawn(spec)
	const refusal = "generation 1 of role tester has exited, and the launcher cannot yet tell that nothing of it still runs"
	launcher := g.scriptedStartLauncher(spec.Claim, 1, func(start shimwire.LauncherStart) *shimwire.LauncherStartResult {
		return &shimwire.LauncherStartResult{ID: start.ID, OK: true, RunningGeneration: start.Generation}
	})
	launcher.stopRefusal.Store(refusal)
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-g2", resumeSession
	if _, err := g.r.Resume(g.ctx, &first, spec); err == nil || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("Resume = %v, want the launcher's refusal to call generation 1 ended", err)
	}
	select {
	case start := <-launcher.starts:
		t.Fatalf("generation %d was started while generation 1 may still run", start.Generation)
	default:
	}
	launcher.stopRefusal.Store("")
	if _, err := g.r.Resume(g.ctx, &first, spec); err != nil {
		t.Fatalf("Resume once generation 1 has ended = %v", err)
	}
	launcher.start(t, 2)
}

func TestAReleaseEndsWithoutTheLaunchersProofOnlyOnceTheGenerationHasExited(t *testing.T) {
	t.Parallel()
	for name, exited := range map[string]bool{"exited": true, "running": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			spec := workerSpec(t)
			first := g.spawn(spec)
			launcher := g.scriptedStartLauncher(spec.Claim, 1, func(start shimwire.LauncherStart) *shimwire.LauncherStartResult {
				return &shimwire.LauncherStartResult{ID: start.ID, OK: true, RunningGeneration: start.Generation}
			})
			launcher.stopRefusal.Store("the launcher's refusal")
			launcher.exited.Store(exited)
			g.eventually("the runtime to hold the scripted launcher's first state", func() bool {
				state, connected := g.r.launchers.State(spec.Claim, first.Sandbox.PodUID)
				return connected && state.Child != nil
			})
			if err := g.r.Release(g.ctx, runtime.Known{Claim: spec.Claim, Locator: &first}); (err == nil) != exited {
				t.Fatalf("Release = %v with the generation %s, want it to end only once the generation has exited", err, name)
			}
			spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-g2", resumeSession
			if _, err := g.r.Resume(g.ctx, &first, spec); err == nil || !strings.Contains(err.Error(), "the launcher's refusal") {
				t.Fatalf("Resume after the Release = %v, want the launcher's refusal: generation 1 may still run", err)
			}
		})
	}
}

type scriptedStartLauncher struct {
	stopRefusal atomic.Value
	exited      atomic.Bool
	session     *launcherconn.Session
	starts      chan shimwire.LauncherStart
	stops       chan shimwire.LauncherStop
}

func (g *rig) scriptedStartLauncher(
	token claim.Token, running uint64, answer func(shimwire.LauncherStart) *shimwire.LauncherStartResult,
	agentPrograms ...string,
) *scriptedStartLauncher {
	g.t.Helper()
	return g.scriptedStartLauncherOver(token, running, answer, nil, agentPrograms...)
}

func (g *rig) scriptedStartLauncherOver(
	token claim.Token, running uint64, answer func(shimwire.LauncherStart) *shimwire.LauncherStartResult, wrap func(net.Conn) net.Conn,
	agentPrograms ...string,
) *scriptedStartLauncher {
	g.t.Helper()
	old := launcherSessionOf(g, token)
	if old != nil {
		old.Close()
	}
	server, client := net.Pipe()
	if wrap != nil {
		server = wrap(server)
	}
	pod := g.pod(SandboxName(token))
	slot, _ := token.Slot()
	hello := rigLauncherHello(g, pod.Name, string(pod.UID), launcherOf(slot))
	hello.LauncherID = "scripted-" + string(token)
	hello.ResumesBySession = g.resumesBySession
	hello.AgentPrograms, hello.SendsReports, hello.DispatchTaskStart = agentPrograms, !g.givesReports, !g.lacksTaskStart
	session := g.r.launchers.Accept(token, launcherIssue(token), g.keptSince(token), hello)
	g.t.Cleanup(func() { _ = client.Close() })
	scripted := &scriptedStartLauncher{
		session: session,
		starts:  make(chan shimwire.LauncherStart, 2),
		stops:   make(chan shimwire.LauncherStop, 4),
	}
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	go func() {
		writer := shimwire.NewWriter(client)
		_ = writer.WriteFrame(shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: running, PID: 42}})
		reader := shimwire.NewReader(bufio.NewReader(client))
		for {
			line, err := reader.ReadLine()
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				return
			}
			switch command := frame.(type) {
			case shimwire.LauncherStart:
				running = command.Generation
				scripted.starts <- command
				if result := answer(command); result != nil {
					_ = writer.WriteFrame(*result)
				}
			case shimwire.LauncherStop:
				scripted.stops <- command
				if refusal, _ := scripted.stopRefusal.Load().(string); refusal != "" {
					if scripted.exited.Load() {
						_ = writer.WriteFrame(shimwire.LauncherState{
							Child:    &shimwire.LauncherChild{Generation: running, PID: 42},
							LastExit: &shimwire.LauncherExit{Generation: running, Code: -1, Signal: "killed"},
						})
					}
					_ = writer.WriteFrame(shimwire.LauncherStopResult{ID: command.ID, Error: refusal})
					continue
				}
				if running != command.Generation {
					_ = writer.WriteFrame(shimwire.LauncherStopResult{ID: command.ID, Error: fmt.Sprintf("generation %d is running, not %d", running, command.Generation)})
					continue
				}
				running = 0
				_ = writer.WriteFrame(shimwire.LauncherStopResult{ID: command.ID, OK: true})
				_ = writer.WriteFrame(shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: command.Generation, Code: 143, Signal: "terminated"}})
			case shimwire.LauncherRefreshGitHub:
				answers, _ := answerGeneration(frame, &running)
				for _, answer := range answers {
					_ = writer.WriteFrame(answer)
				}
			}
		}
	}()
	return scripted
}

func (d *scriptedStartLauncher) start(t *testing.T, generation uint64) shimwire.LauncherStart {
	t.Helper()
	ended := testwait.Context(t)
	for {
		select {
		case command := <-d.starts:
			if command.Generation == generation {
				return command
			}
		case <-ended.Done():
			t.Fatalf("no generation-%d Start before its testwait bound expired", generation)
		}
	}
}

func (d *scriptedStartLauncher) stop(t *testing.T, generation uint64) shimwire.LauncherStop {
	t.Helper()
	ended := testwait.Context(t)
	for {
		select {
		case command := <-d.stops:
			if command.Generation == generation {
				return command
			}
		case <-ended.Done():
			t.Fatalf("no generation-%d Stop before its testwait bound expired", generation)
		}
	}
}

func supervisedSandboxMachine(
	t *testing.T, g *rig, spec runtime.SpawnSpec,
) (*supervise.Machine, *supervisedSandboxStore, *sandboxMachineSpecs) {
	t.Helper()
	return restoredSandboxMachine(t, g, spec, supervise.Claim{
		Token: spec.Claim, Project: spec.Project, Tree: spec.Tree, Issue: spec.Issue, Role: spec.Role, State: supervise.StateQueued,
	})
}

func restoredSandboxMachine(
	t *testing.T, g *rig, spec runtime.SpawnSpec, c supervise.Claim,
) (*supervise.Machine, *supervisedSandboxStore, *sandboxMachineSpecs) {
	t.Helper()
	return loggedSandboxMachine(t, g, spec, c, io.Discard)
}

func loggedSandboxMachine(
	t *testing.T, g *rig, spec runtime.SpawnSpec, c supervise.Claim, w io.Writer,
) (*supervise.Machine, *supervisedSandboxStore, *sandboxMachineSpecs) {
	t.Helper()
	store := &supervisedSandboxStore{claim: c}
	specs := &sandboxMachineSpecs{spec: spec}
	machine, err := supervise.NewMachine(g.ctx, supervise.Deps{
		Runtime: g.r, Conns: g.conns, Store: store, Specs: specs, Clock: sandboxMachineClock{},
		Log:    slog.New(slog.NewTextHandler(w, nil)),
		Limits: supervise.Limits{LaunchFailures: 3, PromptFailures: 1, PromptRetires: 1},
		Timeouts: supervise.Timeouts{
			Boot: time.Hour, RegistrationIntervals: 1, RPC: time.Hour, Probe: time.Hour, Stop: time.Hour, LaunchBackoff: time.Millisecond,
		},
		PluginContract: 24,
		RefreshGate:    supervise.NewRefreshGate(0),
	}, c)
	if err != nil {
		t.Fatalf("new Machine: %v", err)
	}
	return machine, store, specs
}

type sandboxMachineSpecs struct {
	spec runtime.SpawnSpec
	next *runtime.SpawnSpec
	err  error
}

func (s *sandboxMachineSpecs) SpawnSpec(context.Context, supervise.Claim) (runtime.SpawnSpec, error) {
	if s.err != nil {
		return runtime.SpawnSpec{}, s.err
	}
	if s.next != nil {
		return *s.next, nil
	}
	return s.spec, nil
}

type sandboxMachineClock struct{}

func (sandboxMachineClock) Now() time.Time { return rigNow }

func (sandboxMachineClock) AfterFunc(time.Duration, func()) supervise.Cancel {
	return sandboxMachineCancel{}
}

func (sandboxMachineClock) At(time.Time, func()) supervise.Cancel {
	return sandboxMachineCancel{}
}

func (sandboxMachineClock) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

type sandboxMachineCancel struct{}

func (sandboxMachineCancel) Stop() bool { return true }

type sandboxRelaunchClock struct {
	sandboxMachineClock
	delay time.Duration
	fire  func()
}

func (c *sandboxRelaunchClock) AfterFuncKind(kind supervise.TimerKind, delay time.Duration, f func()) supervise.Cancel {
	if kind == supervise.TimerRelaunch {
		c.delay, c.fire = delay, f
	}
	return sandboxMachineCancel{}
}

func (*sandboxRelaunchClock) AtKind(supervise.TimerKind, time.Time, func()) supervise.Cancel {
	return sandboxMachineCancel{}
}

type supervisedSandboxStore struct {
	claim              supervise.Claim
	beforeConfirmation func(context.Context) error
	beforeLaunchWrite  func(context.Context) error
	afterHeldWrite     func(supervise.Claim) error
	supervisetest.Holds
	supervisetest.AnsweredMarks
}

func (s *supervisedSandboxStore) AdmitClaim(_ context.Context, c supervise.Claim) (supervise.Claim, error) {
	s.claim = c
	return c, nil
}

func (*supervisedSandboxStore) CheckLaunch(context.Context, supervise.Claim) error { return nil }

func (s *supervisedSandboxStore) HoldPodReplacement(_ context.Context, token claim.Token, round string, opened time.Time, hold supervise.PodReplacementHold) (bool, error) {
	c := &s.claim
	if c.Token != token || !hold.Matches(c.Locator) ||
		(!opened.IsZero() && (c.UpdateRound != round || c.UpdateOpenedAt == nil || !c.UpdateOpenedAt.Equal(opened))) ||
		(c.PodReplacement != (supervise.PodReplacementHold{}) && c.PodReplacement != hold) {
		return false, nil
	}
	c.PodReplacement = hold
	return true, nil
}

func (s *supervisedSandboxStore) ReleasePodReplacement(_ context.Context, token claim.Token, hold supervise.PodReplacementHold) error {
	if c := &s.claim; c.Token == token && c.PodReplacement == hold && hold.Matches(c.Locator) {
		c.PodReplacement = supervise.PodReplacementHold{}
	}
	return nil
}

func (s *supervisedSandboxStore) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	if s.beforeConfirmation != nil && c.Locator != nil {
		if err := s.beforeConfirmation(ctx); err != nil {
			return false, err
		}
	}
	if s.beforeLaunchWrite != nil && c.State == supervise.StateLaunching && c.Locator == nil {
		if err := s.beforeLaunchWrite(ctx); err != nil {
			return false, err
		}
	}
	held := s.claim.PodReplacement
	c.PodReplacement = supervise.PodReplacementHold{}
	if held.Matches(c.Locator) {
		c.PodReplacement = held
	}
	s.claim = c
	if s.afterHeldWrite != nil && c.Handoff != nil && c.Handoff.Held {
		return c.Over, s.afterHeldWrite(s.claim)
	}
	return c.Over, nil
}

func (s *supervisedSandboxStore) ReleaseHolds(ctx context.Context, c supervise.Claim, holds []supervise.Hold) ([]supervise.Hold, bool, error) {
	return s.Holds.ReleaseWith(ctx, s.PutClaim, c, holds)
}

func (*supervisedSandboxStore) PutDelivery(context.Context, claim.Token, supervise.Delivery) error {
	return nil
}

func (s *supervisedSandboxStore) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, _ supervise.Delivery) (bool, error) {
	return s.PutClaim(ctx, c)
}

func (s *supervisedSandboxStore) RetireDelivery(_ context.Context, c supervise.Claim, _ string) (bool, error) {
	return s.PutClaim(context.Background(), c)
}

func (*supervisedSandboxStore) MarkDeliveryRan(context.Context, claim.Token, string) error {
	return nil
}

func (s *supervisedSandboxStore) PutClaimStep(_ context.Context, token claim.Token, step supervise.StepRecord) (bool, error) {
	if s.claim.Token != token {
		return false, nil
	}
	s.claim.Step = step
	return true, nil
}

func (s *supervisedSandboxStore) ReadClaim(_ context.Context, token claim.Token) (supervise.Claim, bool, error) {
	if s.claim.Token != token {
		return supervise.Claim{}, false, nil
	}
	return s.claim, true, nil
}

func TestALaunchWhoseRunningPatchTimesOutAfterApplyingLeavesItsSandboxSuspended(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.setHold(true)
	applyThenTimeOut := applySandboxPatches(g.dyn.Tracker())
	g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		patch := a.(k8stesting.PatchAction)
		if patch.GetName() != SandboxName(workerToken) || !modePatched(t, string(patch.GetPatch()), modeRunning) {
			return false, nil, nil
		}
		if _, _, err := applyThenTimeOut(a); err != nil {
			t.Errorf("apply the Running patch: %v", err)
		}
		return true, nil, fmt.Errorf("the client gave up waiting for the answer: %w", context.DeadlineExceeded)
	})
	if _, err := g.r.Spawn(g.ctx, workerSpec(t)); err == nil || !strings.Contains(err.Error(), "set its sandbox running") {
		t.Fatalf("Spawn: %v, want the Running patch's timeout", err)
	}
	if mode := g.sandbox(SandboxName(workerToken)).mode(); mode != modeSuspended {
		t.Fatalf("the launch left its sandbox %s after an ambiguous Running patch", mode)
	}
}

func TestALaunchThatWaitedOutAPendingPodReportsItsEvents(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name := loc.Sandbox.Name
	pod := g.pod(name)
	if _, err := g.kube.CoreV1().Events(testNamespace).Create(g.ctx, &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: name + ".1", Namespace: testNamespace},
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: name, UID: pod.UID},
		Type:           "Warning", Reason: "FailedBinding",
		Message: "volume issue is still bound to the previous pod",
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if detail := g.r.waitedOut(g.ctx, g.sandbox(name)); strings.Contains(detail, "events:") {
		t.Errorf("waitedOut over a running pod = %q, want no events: its phase is the answer", detail)
	}
	g.update(pod, func(p *corev1.Pod) { p.Status.Phase = corev1.PodPending })
	g.eventually("the informer to see the pending pod", func() bool {
		p := g.r.storedPod(name)
		return p != nil && p.Status.Phase == corev1.PodPending
	})
	detail := g.r.waitedOut(g.ctx, g.sandbox(name))
	for _, want := range []string{"sandbox " + name + " is Running", "Pending", "events: Warning FailedBinding: volume issue is still bound to the previous pod"} {
		if !strings.Contains(detail, want) {
			t.Errorf("waitedOut over a pending pod = %q, want it to carry %q", detail, want)
		}
	}
}

func TestAPendingPodsEventsNameTheSettingOfAMissingProvidersKey(t *testing.T) {
	t.Parallel()
	const pasted = "MadeUpProviderKey0123456789abcdefXYZ"
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.ProviderKeys = map[string]string{"ANTHROPIC_API_KEY": "ANTHROPIC", "OPENAI_API_KEY": pasted, "GEMINI_API_KEY": "token"}
	}))
	loc := g.spawn(workerSpec(t))
	name := loc.Sandbox.Name
	pod := g.pod(name)
	for i, message := range []string{
		`MountVolume.SetUp failed for volume "providers" : references non-existent secret key: ` + pasted,
		`MountVolume.SetUp failed for volume "operator-token" : references non-existent secret key: token`,
	} {
		if _, err := g.kube.CoreV1().Events(testNamespace).Create(g.ctx, &corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: fmt.Sprintf("%s.%d", name, i), Namespace: testNamespace},
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: name, UID: pod.UID},
			Type:           "Warning", Reason: "FailedMount", Message: message,
		}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	g.update(pod, func(p *corev1.Pod) { p.Status.Phase = corev1.PodPending })
	g.eventually("the informer to see the pending pod", func() bool {
		p := g.r.storedPod(name)
		return p != nil && p.Status.Phase == corev1.PodPending
	})
	detail := g.r.waitedOut(g.ctx, g.sandbox(name))
	if strings.Contains(detail, pasted) {
		t.Fatalf("waitedOut = %q, prints the made-up key of the providers Secret", detail)
	}
	for _, want := range []string{
		`Warning FailedMount: MountVolume.SetUp failed for volume "providers" : references a key the Secret does not hold: the key of provider_keys.OPENAI_API_KEY`,
		`Warning FailedMount: MountVolume.SetUp failed for volume "operator-token" : references non-existent secret key: token`,
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("waitedOut = %q, want it to carry %q", detail, want)
		}
	}
}

func TestLateIssueLabelCannotDuplicateAnAssignment(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"after spare label", "after spare start", "after restart", "delayed cancellation", "before cancellation", "unreadable cancellation"} {
		t.Run(when, func(t *testing.T) {
			hold, release := make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			defer resume()
			g := newWarmRig(t, 2, withTestBootTimeout(), withHeldSandboxInformer(hold, release))
			guests := g.awaitReadyGuests(2)
			first, spare := guests[0], guests[1]
			spec := rootSpec(t)
			g.launcher(spec.Claim)
			apply := applySandboxPatches(generationTracker{g.dyn.Tracker()})
			var pending k8stesting.Action
			var released bool
			var result error
			commit := func() {
				_, _, result = apply(pending)
				released = true
			}
			g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				p := a.(k8stesting.PatchAction)
				label := strings.Contains(string(p.GetPatch()), labelPatchPath(labelIssue))
				switch {
				case p.GetName() == first.Name && label && pending == nil:
					pending = a.DeepCopy()
					return true, nil, errors.New("issue label reply lost")
				case label && when == "delayed cancellation":
					resume()
				case p.GetName() == spare.Name && label && when == "after spare label":
					handled, obj, err := apply(a)
					commit()
					return handled, obj, err
				case pending != nil && p.GetName() == first.Name && strings.Contains(string(p.GetPatch()), guestProgressPath()):
					switch when {
					case "before cancellation":
						commit()
					case "unreadable cancellation":
						return true, nil, errors.New("cancellation unavailable")
					}
				}
				return false, nil, nil
			})
			if _, err := g.r.Spawn(g.ctx, spec); err == nil || pending == nil || g.sandbox(first.Name).Labels[labelIssue] != "" {
				t.Fatalf("expected pending assignment without a label: %v", err)
			}
			if when == "delayed cancellation" {
				version := g.sandbox(first.Name).ResourceVersion
				g.eventually("the first reservation", func() bool {
					s, _ := g.r.storedSandbox(first.Name)
					return s != nil && s.ResourceVersion == version
				})
				close(hold)
				loc, err := g.r.Spawn(g.ctx, spec)
				commit()
				if err != nil || loc.Sandbox == nil || loc.Sandbox.Name != first.Name || !apierrors.IsInvalid(result) || g.sandbox(spare.Name).Labels[labelIssue] != "" {
					t.Fatalf("the old reservation displaced the available guest: patch %v, retry %v", result, err)
				}
				return
			}
			g.r.pool.session(first.Name, string(g.pod(first.Name).UID)).close()
			if when == "after restart" {
				secondRuntime(t, g, func(o *Options) { o.Sandbox = g.opts.Sandbox })()
				g.connectPool(spare.Name, g.pod(spare.Name).UID)
			}
			if ready := g.awaitReadyGuests(1); ready[0].Name != spare.Name {
				t.Fatalf("expected %s to be the next eligible guest", spare.Name)
			}
			loc, err := g.r.Spawn(g.ctx, spec)
			if !released {
				commit()
			}
			a, b := g.sandbox(first.Name).Labels[labelIssue], g.sandbox(spare.Name).Labels[labelIssue]
			starts := startsTo(g, spec.Claim)
			if when == "before cancellation" || when == "unreadable cancellation" {
				if err == nil || result != nil || a != testTree || b != "" || starts != 0 || g.sandbox(SandboxName(spec.Claim)) != nil {
					t.Fatalf("uncertain cancellation allowed another assignment: %q, %q, %d starts, patch %v, retry %v", a, b, starts, result, err)
				}
				return
			}
			if err != nil || loc.Sandbox == nil || loc.Sandbox.Name != spare.Name || !apierrors.IsInvalid(result) || a != "" || b != testTree || starts != 1 {
				t.Fatalf("wanted one start on the spare and the old patch refused: %q, %q, %d starts, patch %v, retry %v", a, b, starts, result, err)
			}
		})
	}
}

func TestAmbiguousIssueCannotRebindSecrets(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"unique", "duplicate", "delayed duplicate", "pool unique", "pool duplicate", "pool delayed duplicate"} {
		t.Run(scenario, func(t *testing.T) {
			state, pool := strings.CutPrefix(scenario, "pool ")
			hold, release := make(chan struct{}), make(chan struct{})
			defer close(release)
			g := newWarmRig(t, 2, withTestBootTimeout(), withHeldSandboxInformer(hold, release))
			warm := g.awaitReadyGuests(2)
			spec := rootSpec(t)
			var served runtime.Locator
			if pool {
				served = g.spawn(spec)
			} else {
				runtimeDefault(g)
				original := string(g.pod(warm[0].Name).UID)
				if _, err := g.r.labelGuest(g.ctx, warm[0], spec.Issue); err != nil {
					t.Fatal(err)
				}
				g.eventually("the committed assignment", func() bool { return g.r.sandboxOf(spec.Claim) == warm[0].Name })
				g.r.pool.refill()
				served = retryRecreatedPool(t, g, warm[0], original, false, "wrong UID")
			}
			name, uid := served.Sandbox.Name, served.Sandbox.PodUID
			if name != warm[0].Name {
				t.Fatal("expected the first guest to serve the issue")
			}
			g.commandsMu.Lock()
			delete(g.wanted, spec.Claim)
			g.commandsMu.Unlock()
			g.awaitReadyGuests(2, warm[0].UID)
			g.eventually("the assigned template after the first Start", func() bool {
				s, err := g.r.storedSandbox(name)
				return err == nil && s != nil && s.UID == warm[0].UID && s.Labels[labelPool] == poolGuest && s.Annotations[guestRebuild] == "" && s.Annotations[addressesAnnotation(spec.Role)] != "" && poolGuestSpec(s.Spec.PodTemplate.Spec) == pool
			})
			previous := launcherSessionOf(g, spec.Claim)
			frames := g.adoptionsOf(name)
			before := len(frames)
			if previous == nil || previous.PodUID != uid || !matchesRoleSecret(previous, g.secret(roleSecretName(name, spec.Role))) || commandsOf(g.sent(spec.Claim)) != "start 1" || (before > 0) != pool {
				t.Fatal("missing the first role or its delivery history")
			}
			var recreated string
			if pool {
				recreated = recreateWarmPool(t, g, warm[0], uid, false)
			} else {
				recreated = g.recreatePod(name, uid)
			}
			p := g.r.storedPod(name)
			if !ownedBy(p, warm[0].UID) || string(p.UID) != recreated || recreated == "" || recreated == uid || p.Labels[labelIssue] != spec.Issue || poolGuestSpec(p.Spec) != pool {
				t.Fatal("wrong replacement Pod or owner")
			}
			var expected []string
			for _, role := range claim.Roles {
				expected = append(expected, roleSecretName(name, role))
				projection := slotSecretProjection(p, role)
				if pool && projection != nil || !pool && (projection == nil || !slices.ContainsFunc(projection.Items, func(item corev1.KeyToPath) bool { return item.Key == LauncherTokenFile })) {
					t.Fatalf("wrong launcher token projection for %s", role)
				}
			}
			if state == "delayed duplicate" {
				close(hold)
			}
			if state != "unique" {
				if _, err := g.r.labelGuest(g.ctx, warm[1], spec.Issue); err != nil {
					t.Fatal(err)
				}
				if _, err := g.r.assignedGuest(g.ctx, spec.Issue); !errors.Is(err, runtime.ErrSiblingInUse) {
					t.Fatalf("the API must show competing assignments: %v", err)
				}
			}
			if state == "duplicate" {
				g.eventually("both assignments in the index", func() bool { return g.r.sandboxOf(spec.Claim) == "" })
			} else if g.r.sandboxOf(spec.Claim) != name {
				t.Fatal("expected only the original assignment in the index")
			}
			wantBound(t, g, name, uid, claim.Roles...)
			hello := rigLauncherHello(g, name, recreated, spec.Role)
			if hello.Token == "" || pool && hello.Token != frames[before-1].Roles[string(spec.Role)].LauncherToken {
				t.Fatal("the previously delivered role token changed")
			}
			hello.DefaultOMP = g.defaultOMP
			hello.PreparesHarnesses = g.prepareHarness != nil
			hello.CredentialWait = true
			hello.GitHubFileHandoff = hello.PreparesHarnesses
			g.clearActions()
			handler, _, reason := g.r.LauncherResolver()(hello)
			writes := g.writes()
			updates := secretUpdates(writes)
			t.Logf("prior=%s recipient=%s pool=%t accepted=%t writes=%d updates=%d starts=%d new adoptions=%d", uid, recreated, pool, handler != nil, len(writes), len(updates), startsTo(g, spec.Claim), len(g.adoptionsOf(name))-before)
			if commandsOf(g.sent(spec.Claim)) != "start 1" || len(g.adoptionsOf(name)) != before {
				t.Fatal("hello started a role or delivered another adoption")
			}
			if state == "unique" && !pool {
				if handler == nil || len(updates) == 0 {
					t.Fatalf("the only assigned launcher could not bind: %s", reason)
				}
				wantBound(t, g, name, recreated, claim.Roles...)
				slices.Sort(updates)
				slices.Sort(expected)
				if len(writes) != len(expected) || !slices.Equal(updates, expected) {
					t.Fatalf("got %d writes, updated %v, want exactly %v", len(writes), updates, expected)
				}
				session := handler.(*launcherconn.Session)
				if session.PodUID != recreated || session.Token != spec.Claim || session.Issue != spec.Issue {
					t.Fatal("the unique launcher belongs to another Pod or role")
				}
				g.serveRole(session, shimwire.LauncherState{})
				next := g.resumeNext(served, &spec)
				current, ok := g.r.launchers.State(spec.Claim, recreated)
				if next.Sandbox == nil || next.Sandbox.PodUID != recreated || next.Sandbox.Name != name || !g.r.launchers.Current(session) || commandsOf(g.sent(spec.Claim)) != "start 1, start 2" || len(g.adoptionsOf(name)) != 0 {
					t.Fatal("the retry did not keep the admitted launcher")
				}
				if !ok || current.Child == nil || current.Child.Generation != 2 || current.Child.PID <= 0 || current.LastStart == nil || !current.LastStart.OK || current.LastStart.RunningGeneration != 2 {
					t.Fatal("the rebound role did not start generation two on its own Pod")
				}
				t.Logf("receiver=%s generation=%d starts=%d", next.Sandbox.PodUID, current.Child.Generation, startsTo(g, spec.Claim))
				return
			}
			if handler != nil || reason == "" || len(writes) != 0 || !g.r.launchers.Current(previous) {
				t.Fatalf("refused role: accepted %t, writes %d, updated %v", handler != nil, len(writes), updates)
			}
			wantBound(t, g, name, uid, claim.Roles...)
		})
	}
}

func TestSelectedClaudeWaitsForSupportBesideServingOMP(t *testing.T) {
	t.Parallel()
	for _, selected := range []bool{false, true} {
		t.Run(fmt.Sprintf("selected=%t", selected), func(t *testing.T) {
			g := newRig(t, nil, withTestBootTimeout(), withOptions(func(o *Options) {
				if selected {
					o.Pod.Env = map[string]string{"LEGION_HARNESS_CLAUDE_VERSION": "2.1.311", "LEGION_HARNESS_CLAUDE_SHA256": strings.Repeat("a", 64)}
				}
			}))
			root := g.spawn(rootSpec(t))
			name, uid := root.Sandbox.Name, root.Sandbox.PodUID
			incumbent := launcherSessionOf(g, root.Claim)
			g.eventually("the architect's first running generation", func() bool {
				state, ok := g.r.launchers.State(root.Claim, uid)
				return ok && state.Child != nil && state.Child.Generation == 1 && state.Child.PID > 0
			})
			spec := claudeWorkerSpec(t)
			g.launcher(spec.Claim)
			g.clearActions()
			loc, err := g.r.Spawn(g.ctx, spec)
			pod := g.pod(name)
			state, ok := g.r.launchers.State(root.Claim, uid)
			starts := startsTo(g, spec.Claim)
			t.Logf("serving=%s selected=%t writes=%d sibling starts=%d", uid, selected, len(g.writes()), starts)
			if pod == nil || string(pod.UID) != uid || !ok || state.Child == nil || state.Child.Generation != 1 || state.Child.PID <= 0 || !g.r.launchers.Current(incumbent) || commandsOf(g.sent(root.Claim)) != "start 1" {
				t.Fatal("the new role disturbed the serving architect")
			}
			if selected {
				if err == nil || !strings.Contains(err.Error(), "did not advertise harness preparation") || loc.Sandbox != nil || starts != 0 || len(g.writes()) != 0 {
					t.Fatalf("selected client reached an incompatible launcher: starts=%d writes=%d err=%v", starts, len(g.writes()), err)
				}
			} else if err != nil || loc.Sandbox == nil || loc.Sandbox.PodUID != uid || starts != 1 {
				t.Fatalf("default Claude launch: starts=%d err=%v", starts, err)
			}
		})
	}
}
