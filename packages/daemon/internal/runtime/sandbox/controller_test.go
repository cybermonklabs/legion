package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var controllerToken = claim.ControllerToken(testProject)

// controllerSession is a session the controller saved, as the supervisor records it: the path Oh
// My Pi wrote it at in the pod it ran in.
const controllerSession = ompSessionsDir + "/--legion--/2026-10-06T12-00-00-000Z_0001.jsonl"

// controllerSpec is the project controller's launch under `controller: daemon`: its role, its
// token, and no issue, tree, repository or git identity.
func controllerSpec(t *testing.T) runtime.SpawnSpec {
	t.Helper()
	spec := testSpec(t, controllerToken, claim.RoleController, "")
	spec.Tree, spec.Env, spec.Repository, spec.DefaultBranch = "", map[string]string{runtime.RoleProfileVariable: runtime.RebuiltRoleProfile}, ghrepo.Repository{}, ""
	return spec
}

// The controller's pod is the runtime's other kind of pod: the controller's launcher alone, on a
// volume of its own the Sandbox owns, so a relaunch finds its workspace where it left it. It
// provisions no workspace but holds the review App's GitHub credential like any workflow role's:
// it runs no init container, since nothing on its volume needs preparing before the launcher
// starts, and its labels name the controller and no tree or issue, so no tree's cleanup takes it
// for one of the tree's issue pods. Where the runtime enrolls pods with the secrets broker it is
// enrolled as every workflow role's launcher is, so its agent can be granted the secrets the
// Legion daemon's service owns.
func TestTheControllersPodIsOneLauncherOnAVolumeOfItsOwn(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	opts.AgentSecrets = &AgentSecrets{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpiry: time.Hour}
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	spec := controllerSpec(t)
	spec.Generation, spec.ResumeSessionFile = 2, controllerSession
	l := launchOf(t, r, spec)
	s := r.sandboxManifest(l)
	if s.Name != "legion-legion-controller" {
		t.Errorf("the controller's Sandbox is %s, want legion-legion-controller", s.Name)
	}
	if len(s.Spec.VolumeClaimTemplates) != 1 || s.Spec.VolumeClaimTemplates[0].Metadata.Name != issueVolume {
		t.Fatalf("the controller's Sandbox claims %+v, want its own %s volume", s.Spec.VolumeClaimTemplates, issueVolume)
	}
	for _, labels := range []map[string]string{s.Labels, r.podTemplate(l).Metadata.Labels} {
		if labels[labelProject] != testProject || labels[labelRole] != string(claim.RoleController) {
			t.Errorf("labels %v, want the project and the controller role", labels)
		}
		for _, key := range []string{labelTree, labelIssue} {
			if _, ok := labels[key]; ok {
				t.Errorf("labels carry %s (%v): a tree's cleanup would take the controller for one of its issue pods", key, labels)
			}
		}
		if kind, err := podKindOf(labels); err != nil || kind != (controllerPod{}) {
			t.Errorf("labels %v name the pod kind %T (%v), want the controller's", labels, kind, err)
		}
	}

	pod := r.podTemplate(l).Spec
	if len(pod.InitContainers) != 0 {
		t.Fatalf("init containers %v, want none", pod.InitContainers)
	}

	if len(pod.Containers) != 1 || pod.Containers[0].Name != string(claim.RoleController) {
		t.Fatalf("containers %v, want the controller's launcher alone", pod.Containers)
	}
	launcher := pod.Containers[0]
	if launcher.WorkingDir != TreeRoot {
		t.Errorf("working directory %s, want its volume's root %s", launcher.WorkingDir, TreeRoot)
	}
	if want := []string{
		opts.Tools.Legion, "launcher", connectFlag, opts.StreamURL, "--token-file", LauncherDir + "/" + LauncherTokenFile,
		"--sandbox", s.Name, "--role", string(claim.RoleController),
	}; !slices.Equal(launcher.Command[:len(want)], want) {
		t.Errorf("launcher command %q, want it to begin %q", launcher.Command, want)
	}
	mounted := map[string]string{}
	for _, m := range launcher.VolumeMounts {
		mounted[m.Name] = m.MountPath
	}
	if mounted[agentSecretsTokenVolume] != AgentSecretsTokenDir || mounted[roleVolume(claim.SlotVolumeAgentSecretsKey, claim.RoleController)] != AgentSecretsKeyDir {
		t.Errorf("the controller's launcher mounts %v, want the broker's token at %s and its own key directory at %s", mounted, AgentSecretsTokenDir, AgentSecretsKeyDir)
	}

	volumes := map[string]corev1.Volume{}
	for _, v := range pod.Volumes {
		volumes[v.Name] = v
	}
	for _, name := range []string{provisionVolume, tempVolume} {
		if _, ok := volumes[name]; ok {
			t.Errorf("the controller's pod has the %s volume, which only provisioning a workspace needs", name)
		}
	}
	if token := volumes[agentSecretsTokenVolume].Projected; token == nil || len(token.Sources) != 1 || token.Sources[0].ServiceAccountToken == nil ||
		token.Sources[0].ServiceAccountToken.Audience != opts.AgentSecrets.Audience {
		t.Errorf("the controller's pod projects %+v for the broker, want one token for %s", token, opts.AgentSecrets.Audience)
	}
	if key := volumes[roleVolume(claim.SlotVolumeAgentSecretsKey, claim.RoleController)].EmptyDir; key == nil || key.Medium != corev1.StorageMediumMemory {
		t.Errorf("the controller's key directory is %+v, want a memory volume of its own", key)
	}
	gh := volumes[roleVolume(claim.SlotVolumeGH, claim.RoleController)].Secret
	want := []corev1.KeyToPath{
		{Key: GitHubHostsKey("acme"), Path: "acme/" + ghconfig.HostsFile}, {Key: GitHubConfigKey("acme"), Path: "acme/" + ghconfig.ConfigFile},
		{Key: GitHubHostsKey("sjawhar"), Path: "sjawhar/" + ghconfig.HostsFile}, {Key: GitHubConfigKey("sjawhar"), Path: "sjawhar/" + ghconfig.ConfigFile},
		{Key: GitHubPairsKey, Path: ghconfig.PairsFile}, {Key: PrepushRepositoriesKey, Path: ghconfig.PrepushRepositoriesFile},
	}
	if gh == nil || gh.SecretName != roleSecretName(s.Name, claim.RoleController) || !slices.Equal(gh.Items, want) || gh.DefaultMode == nil || *gh.DefaultMode != 0o440 {
		t.Errorf("the controller's gh volume projects %+v, want %s's two gh files of each owner as <owner>/hosts.yml and <owner>/config.yml, the bundle's pairs file and the trusted list in the root, read-only",
			gh, roleSecretName(s.Name, claim.RoleController))
	}
	if mount := mountHolding(launcher, GHConfigDir); mount == nil || mount.Name != roleVolume(claim.SlotVolumeGH, claim.RoleController) || mount.MountPath != GHConfigDir || !mount.ReadOnly {
		t.Errorf("the controller's container mounts %+v at %s, want its gh volume read-only", mount, GHConfigDir)
	}
	for _, role := range claim.Roles {
		for _, prefix := range []string{claim.SlotVolumeLauncher, claim.SlotVolumePrivate, claim.SlotVolumeState} {
			if _, ok := volumes[roleVolume(prefix, role)]; ok {
				t.Errorf("the controller's pod has %s's %s volume", role, prefix)
			}
		}
	}
	for _, prefix := range []string{claim.SlotVolumeLauncher, claim.SlotVolumePrivate, claim.SlotVolumeState} {
		if _, ok := volumes[roleVolume(prefix, claim.RoleController)]; !ok {
			t.Errorf("the controller's pod lacks its launcher's %s volume", prefix)
		}
	}
	if v := volumes[issueVolume]; v.PersistentVolumeClaim == nil || v.PersistentVolumeClaim.ClaimName != IssueClaimName(controllerToken) {
		t.Errorf("its volume %+v, want the claim of its own Sandbox, %s", v.VolumeSource, IssueClaimName(controllerToken))
	}
	if secret := volumes[roleVolume(claim.SlotVolumeLauncher, claim.RoleController)].Secret; secret == nil || secret.SecretName != roleSecretName(s.Name, claim.RoleController) {
		t.Errorf("its launcher's token volume %+v, want the role Secret %s", secret, roleSecretName(s.Name, claim.RoleController))
	}
}

// The controller's agent runs the way every role's does — its launcher starts the shim on the pod
// baseline, and the shim Oh My Pi in RPC mode with its prompt — and is told it is the controller,
// where its gh reads its own credential, how it reaches the secrets broker, like a workflow role's,
// and the project's Slack channels, and nothing of a tree, an issue or a workspace: of the variables
// the runtime owns (runtimeOwned), it is told exactly those every agent is told, its own marker, its
// gh files, the broker's and its channels, and, since it resumes its recorded session, what holds
// it to that session (OMP_SESSION_EXCLUSIVE), so a variable the runtime comes to tell any agent
// fails here until it is decided for the controller.
func TestTheControllersAgentIsToldItIsTheControllerAndNothingOfATree(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	opts.AgentSecrets = &AgentSecrets{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpiry: time.Hour, ExchangeAudience: testExchangeAudience}
	opts.DispatchURL, opts.Dispatch = brokerDispatchFor(opts.AgentSecrets)
	opts.ControllerSlackChannels = []string{"C00000000", "G00000001"}
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	spec := controllerSpec(t)
	spec.Generation, spec.ResumeSessionFile = 2, controllerSession
	worker := workerOf(t, r, spec)
	env := envOf(worker)
	for name, want := range map[string]string{
		"LEGION_CONTROLLER": "1", "LEGION_ROLE": string(claim.RoleController), "LEGION_PROJECT": testProject,
		"LEGION_DAEMON_URL": opts.DaemonURL, "LEGION_STATE_DIR": StateDir, "ENVOY_URL": opts.EnvoyURL,
		"ENVOY_NATS_URL": opts.NATSURLs[0], "LEGION_BOOT_TOKEN_FILE": generationDir(2) + "/" + bootTokenKey,
		"ENVOY_TOKEN_FILE": generationDir(2) + "/ENVOY_TOKEN", "LEGION_GENERATION": "2",
		"GH_CONFIG_DIR": GHConfigDir + "/sjawhar", "GH_TOKEN": "", "GITHUB_TOKEN": "", "GH_HOST": "",
		"LEGION_GH_OWNERS_DIR": GHConfigDir, "LEGION_GH_PATH": opts.Tools.GH,
		"AGENT_SECRETS_URL": opts.AgentSecrets.URL, "AGENT_SECRETS_KEY_DIR": AgentSecretsKeyDir,
		"LEGION_SLACK_CHANNELS": "C00000000,G00000001", "OMP_SESSION_EXCLUSIVE": "1",
	} {
		if env[name] != want {
			t.Errorf("%s = %q, want %q", name, env[name], want)
		}
	}
	var told []string
	for name := range env {
		if runtimeOwned[name] {
			told = append(told, name)
		}
	}
	slices.Sort(told)
	if want := []string{
		"AGENT_SECRETS_KEY_DIR", "AGENT_SECRETS_URL", "BUN_INSTALL_CACHE_DIR", "DISPATCH_URL",
		"ENVOY_NATS_URL", "ENVOY_URL", "GH_CONFIG_DIR", "GH_HOST", "GH_TOKEN",
		"GITHUB_TOKEN", "GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_KEY_1", "GIT_CONFIG_KEY_2", "GIT_CONFIG_KEY_3", "GIT_CONFIG_KEY_4",
		"GIT_CONFIG_KEY_5", "GIT_CONFIG_KEY_6", "GIT_CONFIG_KEY_7", "GIT_CONFIG_KEY_8",
		"GIT_CONFIG_VALUE_0", "GIT_CONFIG_VALUE_1", "GIT_CONFIG_VALUE_2", "GIT_CONFIG_VALUE_3", "GIT_CONFIG_VALUE_4",
		"GIT_CONFIG_VALUE_5", "GIT_CONFIG_VALUE_6", "GIT_CONFIG_VALUE_7", "GIT_CONFIG_VALUE_8", "GIT_TERMINAL_PROMPT", "GOCACHE", "GOMODCACHE",
		"LEGION_BOOT_TOKEN_FILE", "LEGION_CONTROLLER", "LEGION_DAEMON_URL",
		"LEGION_GENERATION", "LEGION_GH_OWNERS_DIR", "LEGION_GH_PATH", "LEGION_LEAK_CHECKER_MANIFEST_SHA256", "LEGION_PROJECT", "LEGION_ROLE", "LEGION_SLACK_CHANNELS", "LEGION_STATE_DIR",
		"OMP_SESSION_EXCLUSIVE", "OMP_SESSION_SQL_DSN_FILE", "OMP_SESSION_STORAGE", "PATH", "PI_SHELL_PREFIX", "POD_UID", "PUBLIC_LEAK_CHECK", "TMPDIR",
		"XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME",
	}; !slices.Equal(told, want) {
		t.Errorf("the controller is told the runtime's variables %v, want exactly %v", told, want)
	}
	command := strings.Join(worker.Command, " ")
	for _, want := range []string{" worker-shim --connect " + opts.StreamURL, " --pod-safety ", " --mode rpc --append-system-prompt "} {
		if !strings.Contains(command, want) {
			t.Errorf("command %q, want %q", command, want)
		}
	}
	if want := " --agent-secrets-key-dir " + AgentSecretsKeyDir + " --pod-token-file " + AgentSecretsTokenDir + "/" + AgentSecretsTokenFile +
		" --agent-secrets-bin " + opts.Tools.AgentSecrets + " "; !strings.Contains(command, want) {
		t.Errorf("command %q, want the shim told to enroll with the secrets broker: %q", command, want)
	}
	if strings.Contains(command, "--warm-codegraph") {
		t.Errorf("command %q tells the controller's shim to warm a CodeGraph index; its pod has no workspace", command)
	}
	l, err := r.prepare(spec)
	if err != nil {
		t.Fatal(err)
	}
	if start := launcherCommand(l, r); start.ResumeFile != controllerSession || start.Files[bootTokenKey] != spec.BootToken {
		t.Errorf("start command resumes %q with boot token %q, want %q and the launch's own", start.ResumeFile, start.Files[bootTokenKey], controllerSession)
	}
}

// A controller launch mints no provisioning token: it has no repository, so a GitHub token source
// that would refuse every mint leaves it running. It writes no provisioning Secret, only its one
// launcher's role Secret, which holds the review App's gh bundle (each owner's two files and the
// default owner) beside the launcher token but no provisioning token, and its boot token reaches
// its launcher in the start command, as every role's does.
func TestAControllerLaunchMintsNoProvisioningToken(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(o *Options) { o.Tokens = refusingTokens{} }))
	spec := controllerSpec(t)
	g.spawn(spec)
	name := SandboxName(controllerToken)
	if secret := g.secret(secretName(name)); secret != nil {
		t.Errorf("the controller's launch wrote the provisioning Secret %s: %v", secretName(name), secret.Data)
	}
	if secret := g.secret(roleSecretName(name, claim.RoleController)); secret == nil || len(secret.Data) != 4+2*len(staticDirs) || len(secret.Data[LauncherTokenFile]) == 0 {
		t.Fatalf("the controller's role Secret holds %+v, want the launcher token, the default, the bundle's renames, the trusted list and the review App's gh files of each owner, and nothing else", secret)
	}
	for _, role := range claim.Roles {
		if g.secret(roleSecretName(name, role)) != nil {
			t.Errorf("the controller's launch wrote %s's role Secret", role)
		}
	}
	var started *shimwire.LauncherStart
	for _, frame := range g.sent(controllerToken) {
		if start, ok := frame.(shimwire.LauncherStart); ok {
			started = &start
		}
	}
	if started == nil || started.Files[bootTokenKey] != spec.BootToken || started.Files["ENVOY_TOKEN"] != "envoy-bearer" {
		t.Fatalf("the controller's launcher was started with %+v, want its boot token and launch secrets", started)
	}
}

// A controller launch mints the review App's GitHub credential as a workflow role's does
// (writeLauncherSecrets), from the controller's own function (Options.ControllerCredential): a
// credential source that refuses every mint fails the launch naming the controller role, exactly
// as a refusing bundle source (Options.GitHubBundles) would an issue pod's role.
func TestAControllerLaunchFailsWhenItsCredentialMintRefuses(t *testing.T) {
	t.Parallel()
	credential := func(context.Context, string) (ghconfig.Bundle, error) {
		return ghconfig.Bundle{}, errors.New("no installation token: GitHub is down")
	}
	g := newRig(t, nil, withOptions(func(o *Options) { o.ControllerCredential = credential }))
	spec := controllerSpec(t)
	if err := failedLaunch(t, g, spec); err == nil || !strings.Contains(err.Error(), "write the github credential for "+string(claim.RoleController)) {
		t.Fatalf("the controller's launch = %v, want the refusal naming its role", err)
	}
}

// A project whose repositories have no GitHub owner to mint for (runtime.ErrNoGitHubOwner: its
// App installed on no account) still runs its controller, with gh acting as nobody, as `legion
// controller start` does there: the launch succeeds, its role Secret holds the launcher token and
// an empty default owner and no gh files, its gh volume is an empty directory rather than a
// projection of the Secret (a projection with no items would project every key, the launcher
// token among them), its agent's GH_CONFIG_DIR and LEGION_GH_OWNERS_DIR both name that empty
// directory, a kept pod with that Secret is bound rather than replaced, and the refresher has
// nothing to refresh and logs nothing.
func TestAControllerWithNoOwnerRunsWithAnEmptyGhDirectory(t *testing.T) {
	t.Parallel()
	logs := &lockedLog{}
	options := withOptions(func(o *Options) {
		o.ControllerCredential = noOwnerControllerCredential
		o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	})
	g := newRig(t, nil, options)
	spec := controllerSpec(t)
	loc := g.spawn(spec)
	name := SandboxName(controllerToken)
	secret := g.secret(roleSecretName(name, claim.RoleController))
	if secret == nil || len(secret.Data) != 4 || len(secret.Data[LauncherTokenFile]) == 0 {
		t.Fatalf("the controller's role Secret holds %+v, want the launcher token, the empty default, the empty renames and the trusted list alone", secret)
	}
	if def, ok := secret.Data[GitHubDefaultKey]; !ok || len(def) != 0 {
		t.Fatalf("the controller's Secret records default %q (present: %t), want an empty one", def, ok)
	}
	pod := g.r.storedPod(name)
	volumes := map[string]corev1.Volume{}
	for _, v := range pod.Spec.Volumes {
		volumes[v.Name] = v
	}
	if gh := volumes[roleVolume(claim.SlotVolumeGH, claim.RoleController)]; gh.Secret != nil || gh.EmptyDir == nil {
		t.Errorf("the controller's gh volume is %+v, want an empty directory and no projection of its Secret", gh.VolumeSource)
	}
	l := launch{spec: spec, roles: []claim.Role{claim.RoleController}, kind: controllerPod{}, gh: g.r.tools.GH}
	start := map[string]string{}
	for _, entry := range launcherCommand(l, g.r).Env {
		key, value, _ := strings.Cut(entry, "=")
		start[key] = value
	}
	if start["GH_CONFIG_DIR"] != GHConfigDir || start["LEGION_GH_OWNERS_DIR"] != GHConfigDir {
		t.Errorf("the controller's agent is told GH_CONFIG_DIR=%q LEGION_GH_OWNERS_DIR=%q, want both %s", start["GH_CONFIG_DIR"], start["LEGION_GH_OWNERS_DIR"], GHConfigDir)
	}
	s, err := g.r.storedSandbox(loc.Sandbox.Name)
	if err != nil || s == nil {
		t.Fatalf("the store holds Sandbox %v (%v)", s, err)
	}
	kept := launch{roles: []claim.Role{claim.RoleController}}
	if unbound, err := g.r.launcherBound(g.ctx, s, pod, &kept); err != nil || unbound != "" || kept.gitHubDefault != "" {
		t.Errorf("launcherBound = %q, %v, default %q; want the kept pod bound with no default", unbound, err, kept.gitHubDefault)
	}
	g.clearActions()
	before := len(logs.String())
	g.r.refreshGitHubCredentials(g.ctx)
	if updated := secretUpdates(g.writes()); len(updated) != 0 {
		t.Errorf("the refresher updated %v, want nothing", updated)
	}
	if logged := logs.String()[before:]; strings.Contains(logged, "github credential refresh failed") {
		t.Errorf("the refresher logged %q, want nothing", logged)
	}
}

// A launch with no owner directory, the controller's of a project with no GitHub owner to mint
// for, projects no trusted list, whatever the deployment trusts: its gh volume is an empty
// directory, since a Secret projection with no items would project every key of the Secret, the
// launcher token among them, and no volume of its pod projects the list's key. So nothing is at
// the fixed path the push step reads, and the controller trusts no repository.
func TestAnOwnerlessLaunchProjectsNoPrepushList(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.ControllerCredential = noOwnerControllerCredential
		o.PrepushRepositories = []string{"https://github.com/cybermonklabs/legion.git"}
	}))
	g.spawn(controllerSpec(t))
	pod := g.r.storedPod(SandboxName(controllerToken))
	found := false
	for _, volume := range pod.Spec.Volumes {
		if volume.Name == roleVolume(claim.SlotVolumeGH, claim.RoleController) {
			found = true
			if volume.Secret != nil || volume.EmptyDir == nil {
				t.Errorf("the controller's gh volume is %+v, want an empty directory", volume.VolumeSource)
			}
		}
		if volume.Secret != nil && slices.ContainsFunc(volume.Secret.Items, func(item corev1.KeyToPath) bool { return item.Key == PrepushRepositoriesKey }) {
			t.Errorf("the pod's %s volume projects %s, want no volume to project the trusted list", volume.Name, PrepushRepositoriesKey)
		}
	}
	if !found {
		t.Errorf("the controller's pod has no %s volume, want an empty one", roleVolume(claim.SlotVolumeGH, claim.RoleController))
	}
}

// The controller's pod is sized by its own entry under runtime.kubernetes.resources, as a workflow
// role's pod is by that role's: its one container, the launcher, carries it, so a controller the
// operator sized larger than the default runs at that size.
func TestTheControllersPodTakesItsOwnResources(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	sized := corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("8Gi"), corev1.ResourceEphemeralStorage: resource.MustParse("2Gi")},
		Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("8Gi"), corev1.ResourceEphemeralStorage: resource.MustParse("40Gi")},
	}
	opts.Resources.Controller = sized
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	pod := podOf(t, r, controllerSpec(t))
	if containers := slices.Concat(pod.InitContainers, pod.Containers); len(containers) != 1 {
		t.Fatalf("the controller's pod runs %d containers, want its launcher alone", len(containers))
	}
	for _, c := range pod.Containers {
		if !reflect.DeepEqual(c.Resources, sized) {
			t.Errorf("container %s carries resources %+v, want the controller's %+v", c.Name, c.Resources, sized)
		}
	}
}

// A controller pod is enrolled with the secrets broker as every workflow role is, so it carries the
// broker's AGENT_SECRETS_URL, which is exactly what a controller launched now is handed: the same
// address is no address that moved. It probes Alive while the daemon's addresses stay put, and a
// daemon restarted at the same addresses re-adopts it as it is, rather than replacing it at every
// observation.
func TestAControllerPodIsNotStaleWhileTheBrokersAddressHolds(t *testing.T) {
	t.Parallel()
	broker := func(o *Options) {
		o.AgentSecrets = &AgentSecrets{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpiry: time.Hour}
	}
	g := newRig(t, nil, withOptions(broker))
	loc := g.spawn(controllerSpec(t))
	if obs, err := g.r.Probe(g.ctx, loc); err != nil || obs.Kind != runtime.Alive {
		t.Fatalf("Probe the controller right after its launch: %+v, %v; want Alive", obs, err)
	}
	r2 := secondRuntime(t, g, broker)()
	g.connectRunning(controllerToken, loc.Sandbox.Generation)
	g.eventually("the controller's launcher to report its child to the restarted daemon", func() bool {
		state, connected := r2.launchers.state(controllerToken, loc.Sandbox.PodUID)
		return connected && state.Child != nil
	})
	if obs := readopt(t, g.ctx, r2, loc)[0]; obs.Kind != runtime.Alive || obs.Locator != loc {
		t.Fatalf("a daemon restarted at the same addresses re-adopts the controller as %s (%s), want Alive", obs.Kind, obs.Detail)
	}
}

// The project's Slack channels are one of the controller's handed addresses: a daemon restarted with
// another list re-adopts the controller as StaleAddress, naming LEGION_SLACK_CHANNELS with the list
// it was launched with and the one it would be handed now, so the supervisor relaunches it, resuming
// its session, as it does a role whose envoy_url moved. The list is the controller's alone: an issue
// pod's role under the same two daemons moved nothing, and is re-adopted as it is.
func TestAChangedSlackChannelListMakesOnlyTheControllerStale(t *testing.T) {
	t.Parallel()
	channels := func(list ...string) func(*Options) {
		return func(o *Options) { o.ControllerSlackChannels = list }
	}
	g := newRig(t, nil, withOptions(channels()))
	loc := g.spawn(controllerSpec(t))
	issue := g.spawn(workerSpec(t))
	r2 := secondRuntime(t, g, channels("C00000000"))()
	g.connectRunning(controllerToken, loc.Sandbox.Generation)
	g.connectRunning(workerToken, issue.Sandbox.Generation)
	g.eventually("both launchers to report their children to the restarted daemon", func() bool {
		controller, connected := r2.launchers.state(controllerToken, loc.Sandbox.PodUID)
		worker, workerConnected := r2.launchers.state(workerToken, issue.Sandbox.PodUID)
		return connected && controller.Child != nil && workerConnected && worker.Child != nil
	})
	observed := map[runtime.Locator]runtime.Observation{}
	for _, obs := range readopt(t, g.ctx, r2, loc, issue) {
		observed[obs.Locator] = obs
	}
	if obs, want := observed[loc], "LEGION_SLACK_CHANNELS (none), now C00000000"; obs.Kind != runtime.StaleAddress || !strings.Contains(obs.Detail, want) {
		t.Fatalf("a daemon restarted with another channel list re-adopts the controller as %s (%s), want StaleAddress naming %q", obs.Kind, obs.Detail, want)
	}
	if worker := observed[issue]; worker.Kind != runtime.Alive {
		t.Fatalf("the issue pod's role, whose addresses did not move, is re-adopted as %s (%s), want Alive", worker.Kind, worker.Detail)
	}
}

// A controller's address record that holds a `watched_workflows` entry beside its addresses, as
// an earlier daemon recorded the project's list, moves nothing: this runtime hands the controller
// no such entry, so a restarted daemon compares the record's other addresses alone and re-adopts
// the controller as it is, rather than relaunching it for a list no controller is told.
func TestARecordedWatchedWorkflowsEntryMovesNoController(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(controllerSpec(t))
	const list = "acme/gadgets/y.yml@schedule acme/widgets/x.yaml@push,schedule"
	rewriteRecord(t, g, loc, func(record map[string]any) {
		addresses, _ := record["addresses"].([]any)
		record["addresses"] = append(addresses, map[string]any{"variable": "watched_workflows", "name": list, "sha256": addressDigest(list)})
	})
	r2 := secondRuntime(t, g, func(*Options) {})()
	g.connectRunning(controllerToken, loc.Sandbox.Generation)
	g.eventually("the controller's launcher to report its child to the restarted daemon", func() bool {
		state, connected := r2.launchers.state(controllerToken, loc.Sandbox.PodUID)
		return connected && state.Child != nil
	})
	if obs := readopt(t, g.ctx, r2, loc)[0]; obs.Kind != runtime.Alive || obs.Locator != loc {
		t.Fatalf("a daemon restarted over a record holding watched_workflows re-adopts the controller as %s (%s), want Alive", obs.Kind, obs.Detail)
	}
}

// recordOf is loc's address record as its Sandbox holds it in the cluster now, decoded, and the
// raw annotation beside it.
func recordOf(t *testing.T, g *rig, loc runtime.Locator) (addressRecord, string) {
	t.Helper()
	slot, _ := loc.Claim.Slot()
	s := g.sandbox(loc.Sandbox.Name)
	if s == nil {
		t.Fatalf("sandbox %s is absent", loc.Sandbox.Name)
	}
	raw := s.Annotations[addressesAnnotation(launcherOf(slot))]
	var record addressRecord
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		t.Fatalf("read %s's address record %q: %v", loc.Claim, raw, err)
	}
	return record, raw
}

// profileEntry is the LEGION_ROLE_PROFILE entry of record, false where it holds none.
func profileEntry(record addressRecord) (recordedAddress, bool) {
	i := slices.IndexFunc(record.Addresses, func(a recordedAddress) bool { return a.Variable == runtime.RoleProfileVariable })
	if i < 0 {
		return recordedAddress{}, false
	}
	return record.Addresses[i], true
}

// withProfile overrides a test launch's recorded catalog to exercise historical rows.
func withProfile(spec runtime.SpawnSpec, profile string) runtime.SpawnSpec {
	if profile != "" {
		spec.Env = map[string]string{runtime.RoleProfileVariable: profile}
	}
	return spec
}

// The controller's address record holds the role profile its own launch carried, as the entry
// `{"variable": "LEGION_ROLE_PROFILE", "name": <profile>, "sha256": <sha256 of the word>}`, and no
// confirmation. New launches record rebuilt; fixtures can still describe historical legacy
// launches. An issue pod's role records no profile.
func TestTheControllersAddressRecordNamesTheProfileOfItsOwnLaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		row, launched, want string
	}{
		{row: "a rebuilt launch", launched: "rebuilt", want: "rebuilt"},
		{row: "a legacy launch", launched: "legacy", want: "legacy"},
		{row: "a launch with the default profile", launched: "", want: "rebuilt"},
	} {
		t.Run(tc.row, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			loc := g.spawn(withProfile(controllerSpec(t), tc.launched))
			issue := g.spawn(workerSpec(t))
			record, _ := recordOf(t, g, loc)
			entry, ok := profileEntry(record)
			if !ok || entry.Name != tc.want || entry.SHA256 != addressDigest(tc.want) {
				t.Fatalf("the controller's record %+v names the profile %+v (held %v), want %q with its sha256", record, entry, ok, tc.want)
			}
			if record.Confirmed != nil {
				t.Errorf("the record written at the start holds a confirmation %+v, want none", *record.Confirmed)
			}
			worker, _ := recordOf(t, g, issue)
			if _, held := profileEntry(worker); held {
				t.Errorf("the issue pod's role records a profile: %+v", worker)
			}
		})
	}
}

// A controller whose address record names legacy is re-adopted as stale until it runs rebuilt.
// The relaunch waits for its turn unless another moved address requires an immediate restart.
// Re-adoption never rewrites the old generation's record.
func TestAChangedRoleProfileMakesOnlyTheControllerStaleAfterItsTurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		row string
		// launched is the profile the controller was launched on, and beforeTheProfile whether
		// its record is then written as a daemon before the profile wrote it, with no entry.
		launched         string
		beforeTheProfile bool
		daemonMoved      bool
		stale            string
		afterTurn        bool
	}{
		{row: "a record from before the profile", launched: "legacy", beforeTheProfile: true,
			stale: "LEGION_ROLE_PROFILE legacy, now rebuilt", afterTurn: true},
		{row: "legacy, and rebuilt now", launched: "legacy", stale: "LEGION_ROLE_PROFILE legacy, now rebuilt", afterTurn: true},
		{row: "rebuilt, and rebuilt now", launched: "rebuilt"},
		{row: "legacy, and rebuilt now beside a moved daemon URL", launched: "legacy", daemonMoved: true,
			stale: "LEGION_ROLE_PROFILE legacy, now rebuilt"},
	} {
		t.Run(tc.row, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			loc := g.spawn(withProfile(controllerSpec(t), tc.launched))
			issue := g.spawn(workerSpec(t))
			if tc.beforeTheProfile {
				rewriteRecord(t, g, loc, func(record map[string]any) {
					addresses, _ := record["addresses"].([]any)
					kept := slices.DeleteFunc(slices.Clone(addresses), func(address any) bool {
						held, _ := address.(map[string]any)
						return held["variable"] == runtime.RoleProfileVariable
					})
					if len(kept) == len(addresses) {
						t.Fatalf("the controller's record %v holds no %s, so this row proves nothing", record, runtime.RoleProfileVariable)
					}
					record["addresses"] = kept
				})
			}
			_, written := recordOf(t, g, loc)
			r2 := secondRuntime(t, g, func(o *Options) {
				if tc.daemonMoved {
					o.DaemonURL = movedDaemonURL
				}
			})()
			g.connectRunning(controllerToken, loc.Sandbox.Generation)
			g.connectRunning(workerToken, issue.Sandbox.Generation)
			g.eventually("both launchers to report their children to the restarted daemon", func() bool {
				controller, connected := r2.launchers.state(controllerToken, loc.Sandbox.PodUID)
				worker, workerConnected := r2.launchers.state(workerToken, issue.Sandbox.PodUID)
				return connected && controller.Child != nil && workerConnected && worker.Child != nil
			})
			observed := map[runtime.Locator]runtime.Observation{}
			for _, obs := range readopt(t, g.ctx, r2, loc, issue) {
				observed[obs.Locator] = obs
			}
			switch obs := observed[loc]; {
			case tc.stale == "" && obs.Kind != runtime.Alive:
				t.Errorf("the controller is re-adopted as %s (%s), want Alive", obs.Kind, obs.Detail)
			case tc.stale != "" && (obs.Kind != runtime.StaleAddress || !strings.Contains(obs.Detail, tc.stale)):
				t.Errorf("the controller is re-adopted as %s (%s), want StaleAddress naming %q", obs.Kind, obs.Detail, tc.stale)
			case obs.AfterTurn != tc.afterTurn:
				t.Errorf("the controller's %s (%s) waits for its turn: %v, want %v", obs.Kind, obs.Detail, obs.AfterTurn, tc.afterTurn)
			}
			if worker := observed[issue]; worker.Kind != runtime.Alive && !tc.daemonMoved {
				t.Errorf("the issue pod's role, whose addresses did not move, is re-adopted as %s (%s), want Alive", worker.Kind, worker.Detail)
			}
			if _, kept := recordOf(t, g, loc); kept != written {
				t.Errorf("the re-adoption rewrote the controller's record\n%s\nwant the one its launch wrote\n%s", kept, written)
			}
		})
	}
}

// After the daemon accepts a generation's ready, ConfirmLaunch adds `"confirmed": {"generation":
// <g>}` to that generation's record and keeps every other field of it, and a confirmation of the
// same generation again changes nothing. A confirmation of an earlier generation, a late ready,
// writes nothing and answers ErrLaunchRecordMovedOn. The write is a merge patch that carries the
// read's resourceVersion, which the rig's API server checks as a real one does
// (fenceSandboxMergePatches): the patch of a Sandbox nothing wrote since the read is applied, and
// where a later generation's launch writes its record between the read and the patch, the API
// server refuses the patch (409), the confirmation reads again, finds the later generation and
// confirms nothing, so the newer record stays unconfirmed. A confirmation over a Sandbox that is
// gone writes nothing either.
func TestConfirmLaunchConfirmsOnlyTheGenerationTheRecordStillNames(t *testing.T) {
	t.Parallel()
	laterOf := func(loc runtime.Locator) runtime.Locator {
		in := *loc.Sandbox
		in.Generation++
		loc.Sandbox = &in
		return loc
	}
	t.Run("its own generation", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil)
		earlier := g.spawn(withProfile(controllerSpec(t), "rebuilt"))
		// The next generation's launch wrote its record over the earlier one's.
		loc := laterOf(earlier)
		rewriteRecord(t, g, earlier, func(record map[string]any) { record["generation"] = loc.Sandbox.Generation })
		before, _ := recordOf(t, g, loc)
		// The fake's tracker keeps whatever version an object carries: the Sandbox is given one, so
		// the fence compares the version the confirmation's read returns with the stored one.
		setResourceVersion(g, loc.Sandbox.Name, "rv-read")
		g.dyn.PrependReactor("patch", "sandboxes", fenceSandboxMergePatches(g))

		if err := g.r.ConfirmLaunch(g.ctx, earlier); !errors.Is(err, runtime.ErrLaunchRecordMovedOn) {
			t.Fatalf("the late ready of generation %d confirms: %v, want ErrLaunchRecordMovedOn", earlier.Sandbox.Generation, err)
		}
		if held, raw := recordOf(t, g, loc); held.Confirmed != nil {
			t.Fatalf("the late ready confirmed %s", raw)
		}
		for range 2 {
			if err := g.r.ConfirmLaunch(g.ctx, loc); err != nil {
				t.Fatalf("confirm generation %d: %v", loc.Sandbox.Generation, err)
			}
		}
		after, raw := recordOf(t, g, loc)
		if after.Confirmed == nil || after.Confirmed.Generation != loc.Sandbox.Generation {
			t.Fatalf("the record after its own generation's ready is %s, want it confirmed at generation %d", raw, loc.Sandbox.Generation)
		}
		after.Confirmed = nil
		if !reflect.DeepEqual(after, before) {
			t.Errorf("the confirmation changed the record's other fields: %+v, want %+v", after, before)
		}
		if entry, _ := profileEntry(after); entry.Name != "rebuilt" {
			t.Errorf("the confirmed record names the profile %+v, want rebuilt", entry)
		}
	})
	t.Run("a later launch's record written between the read and the patch", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil)
		loc := g.spawn(withProfile(controllerSpec(t), "legacy"))
		name := loc.Sandbox.Name
		setResourceVersion(g, name, "rv-read")
		g.dyn.PrependReactor("patch", "sandboxes", fenceSandboxMergePatches(g))
		// The later launch's write lands after the confirmation's read and before the API server
		// takes its patch, and leaves the Sandbox a new resourceVersion, as an API server's write
		// does.
		var sent atomic.Int32
		g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
			patch := a.(k8stesting.PatchAction)
			if patch.GetName() != name || !strings.Contains(string(patch.GetPatch()), "confirmed") || sent.Add(1) > 1 {
				return false, nil, nil
			}
			rewriteRecord(t, g, loc, func(record map[string]any) { record["generation"] = loc.Sandbox.Generation + 1 })
			setResourceVersion(g, name, "rv-later")
			return false, nil, nil
		})

		if err := g.r.ConfirmLaunch(g.ctx, loc); !errors.Is(err, runtime.ErrLaunchRecordMovedOn) {
			t.Fatalf("the confirmation over a record a later launch wrote meanwhile = %v, want ErrLaunchRecordMovedOn", err)
		}
		if sent.Load() != 1 {
			t.Errorf("the API server was sent %d confirming patches, want the one it refused", sent.Load())
		}
		if held, raw := recordOf(t, g, loc); held.Confirmed != nil || held.Generation != loc.Sandbox.Generation+1 {
			t.Fatalf("the record is %s, want the later generation's, unconfirmed", raw)
		}
	})
	t.Run("a Sandbox that is gone", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil)
		loc := g.spawn(withProfile(controllerSpec(t), "legacy"))
		if err := g.dyn.Tracker().Delete(sandboxGVR, testNamespace, loc.Sandbox.Name); err != nil {
			t.Fatal(err)
		}
		if err := g.r.ConfirmLaunch(g.ctx, loc); !errors.Is(err, runtime.ErrLaunchRecordMovedOn) {
			t.Fatalf("the confirmation over a Sandbox that is gone = %v, want ErrLaunchRecordMovedOn", err)
		}
	})
}

// The controller's Sandbox is its claim's alone, so its Release deletes it, with its Secrets and
// volume through their owner references. Releasing a workflow claim still leaves its issue pod to
// the tree's cleanup (TestReleaseNeverDeletesTheIssueSandbox).
func TestReleasingTheControllerDeletesItsSandbox(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(controllerSpec(t))
	issue := g.spawn(workerSpec(t))
	if err := g.r.Release(g.ctx, runtime.Known{Claim: controllerToken, Locator: &loc}); err != nil {
		t.Fatal(err)
	}
	if s := g.sandbox(loc.Sandbox.Name); s != nil {
		t.Fatalf("the released controller's Sandbox %s is still there (%s)", s.Name, s.mode())
	}
	if g.sandbox(issue.Sandbox.Name) == nil {
		t.Fatal("releasing the controller deleted an issue's Sandbox")
	}
	if err := g.r.Release(g.ctx, runtime.Known{Claim: controllerToken}); err != nil {
		t.Fatalf("releasing the controller again: %v", err)
	}
}

// A launcher on the controller's pod is accepted only as the controller, with its pod's current
// token: a workflow role is no role of that pod, and the controller is no role of an issue pod.
func TestTheLauncherResolverAcceptsTheControllersLauncherOnItsOwnPodOnly(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(controllerSpec(t))
	issue := g.spawn(workerSpec(t))
	name := loc.Sandbox.Name
	token := string(g.secret(roleSecretName(name, claim.RoleController)).Data[LauncherTokenFile])
	accept := g.r.LauncherResolver()
	valid := shimwire.LauncherHello{Token: token, Sandbox: name, Role: string(claim.RoleController), PodUID: loc.Sandbox.PodUID, LauncherID: "l-1"}
	if handler, _, reason := accept(valid); handler == nil {
		t.Fatalf("the controller's own launcher was refused: %s", reason)
	}
	for label, edit := range map[string]func(*shimwire.LauncherHello){
		"a workflow role on the controller's pod": func(h *shimwire.LauncherHello) { h.Role = string(claim.RoleArchitect) },
		"a pod the binding does not name":         func(h *shimwire.LauncherHello) { h.PodUID = "uid-pod-elsewhere" },
		"a token of no launcher":                  func(h *shimwire.LauncherHello) { h.Token = "not-the-token" },
		"the controller on an issue's pod": func(h *shimwire.LauncherHello) {
			h.Sandbox, h.PodUID = issue.Sandbox.Name, issue.Sandbox.PodUID
		},
	} {
		t.Run(label, func(t *testing.T) {
			hello := valid
			edit(&hello)
			if handler, _, reason := accept(hello); handler != nil || reason == "" {
				t.Fatalf("accepted %+v (reason %q)", hello, reason)
			}
		})
	}
}

// The controller's pod takes no cache trimmer, however the deployment configured one: its
// launcher's single-role form returns before the background block that would run one, and the
// volume it works on is its own Sandbox's, no issue's cache (Options.VolumeTrim).
func TestTheControllersAcceptedLauncherIsHandedNoTrimmerSettings(t *testing.T) {
	t.Parallel()
	for label, configured := range map[string]*shimwire.LauncherVolumeTrim{
		"a deployment that runs a trimmer": {HighPercent: 85, LowPercent: 70, MinAgeMinutes: 120, IntervalSeconds: 60},
		"a deployment that runs none":      nil,
	} {
		t.Run(label, func(t *testing.T) {
			g := newRig(t, nil, withOptions(func(o *Options) { o.VolumeTrim = configured }))
			loc := g.spawn(controllerSpec(t))
			name := loc.Sandbox.Name
			hello := shimwire.LauncherHello{
				Token:   string(g.secret(roleSecretName(name, claim.RoleController)).Data[LauncherTokenFile]),
				Sandbox: name, Role: string(claim.RoleController), PodUID: loc.Sandbox.PodUID, LauncherID: "l-1",
			}
			handler, ack, reason := g.r.LauncherResolver()(hello)
			if handler == nil {
				t.Fatalf("the controller's own launcher was refused: %s", reason)
			}
			if ack.VolumeTrim != nil {
				t.Fatalf("the controller's launcher was handed %+v, want none", *ack.VolumeTrim)
			}
		})
	}
}

// The daemon tells the orphan sweep of every claim it has not retired (internal/daemon's
// knownClaims), a suspended one with no locator. The controller's Sandbox holds its saved session,
// so a known controller claim keeps it, running or suspended; once the claim is retired, and so
// unknown, the sweep deletes it. A known claim of another Sandbox or role keeps nothing of the
// controller's.
func TestTheOrphanSweepKeepsAKnownControllersSandboxAndDeletesAnUnknownOnes(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(controllerSpec(t))
	worker := g.spawn(workerSpec(t))
	name := loc.Sandbox.Name

	if err := g.r.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: controllerToken, Locator: &loc}, {Claim: workerToken, Locator: &worker}}, 0); err != nil {
		t.Fatal(err)
	}
	if g.sandbox(name) == nil {
		t.Fatal("the sweep deleted the Sandbox of a running controller")
	}
	if err := g.r.Suspend(g.ctx, loc); err != nil {
		t.Fatal(err)
	}
	if err := g.r.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: controllerToken}, {Claim: workerToken, Locator: &worker}}, 0); err != nil {
		t.Fatal(err)
	}
	if g.sandbox(name) == nil {
		t.Fatal("the sweep deleted the Sandbox of a suspended controller, known with no locator: its saved session went with it")
	}

	if err := g.r.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: workerToken, Locator: &worker}}, 0); err != nil {
		t.Fatal(err)
	}
	g.eventually("the retired controller's Sandbox to be deleted", func() bool { return g.sandbox(name) == nil })
	if g.sandbox(worker.Sandbox.Name) == nil {
		t.Fatal("the sweep deleted the live tree's issue Sandbox")
	}
}

func TestReconcileOrphansRetiresProjectRulesFromTheHeldControllerTemplate(t *testing.T) {
	t.Parallel()
	const configMap = "example-config"

	r, err := configure(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	s := r.sandboxManifest(launchOf(t, r, controllerSpec(t)))
	s.UID = "uid-sandbox-held-controller"
	s.ResourceVersion = "1"
	s.Generation = 2
	s.CreationTimestamp = metav1.NewTime(rigNow)
	s.Spec.OperatingMode = modeRunning
	encode := func(s sandbox) *unstructured.Unstructured {
		t.Helper()
		u, err := encodeSandbox(s)
		if err != nil {
			t.Fatal(err)
		}
		if err := unstructured.SetNestedField(u.Object, "Retain", "spec", "shutdownPolicy"); err != nil {
			t.Fatal(err)
		}
		return u
	}
	want := encode(s)
	spec := &s.Spec.PodTemplate.Spec
	spec.Volumes = slices.Insert(spec.Volumes, 0, corev1.Volume{
		Name: "project-rules",
		VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: configMap},
			Items:                []corev1.KeyToPath{{Key: "rules.md", Path: "rules.md"}},
			DefaultMode:          new(int32(0o644)),
		}},
	})
	launcher := &spec.Containers[0]
	launcher.VolumeMounts = slices.Insert(launcher.VolumeMounts, 0, corev1.VolumeMount{
		Name: "project-rules", MountPath: "/home/legion/.omp/profiles/legion/agent/RULES.md",
		SubPath: "rules.md", ReadOnly: true,
	})
	held := encode(s)
	pod := podObject(s.Name, "uid-pod-held-controller", string(s.UID), s.Labels, runningStatusOf(*spec))
	pod.Spec = *spec.DeepCopy()
	g := newRig(t, []k8sruntime.Object{held, pod}, withoutController(), withOptions(func(o *Options) {
		o.RetireProjectRulesConfigMap = configMap
		o.RetireProjectRulesApply = true
	}))
	if stored, err := g.r.storedObject(s.Name); err != nil || stored == nil || !reflect.DeepEqual(stored.Object, held.Object) {
		t.Fatalf("the informer did not see the held controller template: %v", err)
	}

	g.clearActions()
	if err := g.r.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: controllerToken}}, 0); err != nil {
		t.Fatal(err)
	}
	for _, w := range g.writes() {
		if w.verb != "patch" || w.resource != "sandboxes" || w.name != s.Name || w.subresource != "" {
			t.Errorf("reconciliation sent %v; only the held Sandbox's template may be patched", w)
		}
	}
	if got := g.pod(s.Name); !reflect.DeepEqual(got, pod) {
		t.Error("reconciliation changed the existing Pod")
	}
	object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, s.Name)
	if err != nil {
		t.Fatal(err)
	}
	got := object.(*unstructured.Unstructured).DeepCopy()
	if reflect.DeepEqual(got.Object, held.Object) {
		t.Fatal("the stored controller template still has the project-rules volume and RULES.md mount")
	}
	got.SetGeneration(want.GetGeneration())
	got.SetResourceVersion(want.GetResourceVersion())
	if !reflect.DeepEqual(got.Object, want.Object) {
		t.Errorf("the stored Sandbox differs from the template with only the retired projection removed:\n got %v\nwant %v", got.Object, want.Object)
	}
}

// The daemon reads its claims before it sweeps, and a boot reconciliation it retries sweeps at a
// grace of 0 while its keeper launches the controller, so a controller launched after that read is
// missing from known, every write of its launch to the Sandbox done and the pod's launch turn given
// back. The store holds the claim unretired from before that launch began (the supervisor writes it
// launching first), and the sweep reads it again under the turn: the Sandbox, its volume and saved
// session with it, stays. Once the claim is retired, the next sweep deletes it.
func TestTheOrphanSweepKeepsTheSandboxOfAControllerLaunchedSinceItsClaimsWereRead(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.dyn.PrependReactor("delete", "sandboxes", fenceSandboxDeletes(g))
	var known []runtime.Known
	g.store.admit(controllerToken)
	name := g.spawn(controllerSpec(t)).Sandbox.Name
	launched := g.sandbox(name)
	if launched == nil {
		t.Fatal("the controller's launch made no Sandbox")
	}
	g.eventually("the runtime's store to hold the launched Sandbox as written", func() bool {
		return storedVersion(g, name) == launched.ResourceVersion
	})

	if err := g.r.ReconcileOrphans(g.ctx, known, 0); err != nil {
		t.Fatal(err)
	}
	if s := g.sandbox(name); s == nil || s.UID != launched.UID {
		t.Fatalf("the Sandbox of a controller launched after the claims were read is %+v; want its launch's Sandbox %s kept, its volume and session with it", s, launched.UID)
	}

	g.store.retire(controllerToken)
	if err := g.r.ReconcileOrphans(g.ctx, known, 0); err != nil {
		t.Fatal(err)
	}
	g.eventually("the retired controller's Sandbox to be deleted", func() bool { return g.sandbox(name) == nil })
}

// The sweep's read of the controller's claim before the pod's launch turn is only its fast path, as
// the issue path's first TreeLive is: a claim stored unretired while the sweep waits for the turn —
// the keeper's retry of a retired controller, written launching before its launch begins — is read
// again under the turn, and the Sandbox stays though nothing has written it since the listing.
func TestTheOrphanSweepReadsTheControllersClaimAgainUnderThePodsLaunchTurn(t *testing.T) {
	t.Parallel()
	store := &answeringStore{fakeStore: newFakeStore(), answered: make(chan struct{})}
	g := newRig(t, nil, withOptions(func(o *Options) { o.Store = store }))
	g.dyn.PrependReactor("delete", "sandboxes", fenceSandboxDeletes(g))
	name := g.spawn(controllerSpec(t)).Sandbox.Name
	launched := g.sandbox(name)
	if launched == nil {
		t.Fatal("the controller's launch made no Sandbox")
	}
	g.eventually("the runtime's store to hold the launched Sandbox as written", func() bool {
		return storedVersion(g, name) == launched.ResourceVersion
	})
	held, err := g.r.lockPod(g.ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	swept := make(chan error, 1)
	go func() { swept <- g.r.ReconcileOrphans(g.ctx, nil, 0) }()
	select {
	case <-store.answered:
	case <-time.After(10 * time.Second):
		t.Fatal("the sweep never read the controller's claim")
	}
	store.admit(controllerToken)
	held()
	if err := testwait.Receive(t, "the orphan sweep", swept); err != nil {
		t.Fatal(err)
	}
	if s := g.sandbox(name); s == nil || s.UID != launched.UID {
		t.Fatalf("the Sandbox of a controller claim stored while the sweep waited for its pod's turn is %+v; want %s kept", s, launched.UID)
	}
}

// answeringStore is the rig's store whose first ClaimUnretired closes answered once that read has
// its answer.
type answeringStore struct {
	*fakeStore
	answered chan struct{}
	once     sync.Once
}

func (s *answeringStore) ClaimUnretired(ctx context.Context, token claim.Token) (bool, error) {
	unretired, err := s.fakeStore.ClaimUnretired(ctx, token)
	s.once.Do(func() { close(s.answered) })
	return unretired, err
}

// Releasing the controller deletes its Sandbox under the pod's launch turn, as every relaunch, issue
// suspension and orphan delete of a pod runs under it: while a relaunch holds the turn, the release
// waits, and the Sandbox is deleted once the turn is given back.
func TestReleasingTheControllerWaitsForItsPodsLaunchTurn(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(controllerSpec(t))
	name := loc.Sandbox.Name
	held, err := g.r.lockPod(g.ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan error, 1)
	go func() { released <- g.r.Release(g.ctx, runtime.Known{Claim: controllerToken, Locator: &loc}) }()
	select {
	case err := <-released:
		t.Fatalf("Release returned (%v) while the pod's launch turn was held", err)
	case <-time.After(200 * time.Millisecond):
	}
	if g.sandbox(name) == nil {
		t.Fatal("the controller's Sandbox was deleted while its pod's launch turn was held")
	}
	held()
	if err := testwait.Receive(t, "Release once the turn was given back", released); err != nil {
		t.Fatalf("Release once the turn was given back: %v", err)
	}
	if s := g.sandbox(name); s != nil {
		t.Fatalf("the released controller's Sandbox %s is still there", s.Name)
	}
}

// The controller's Sandbox is deleted only as the decision to delete it read it: the orphan sweep
// decides on the claims it was told before it began, and a release on the store's copy. A
// controller relaunched into the Sandbox since writes it (every start records its addresses), so a
// delete fenced to the read conflicts and the Sandbox, volume and session included, stays for the
// next decision, which deletes it once nothing has written it since. The Sandbox kept is logged,
// named, so an operator who released the controller can see why its Sandbox is still there.
func TestAControllerSandboxWrittenSinceItsDeleteWasDecidedStays(t *testing.T) {
	t.Parallel()
	for name, deleteIt := range map[string]func(g *rig) error{
		"the orphan sweep": func(g *rig) error { return g.r.ReconcileOrphans(g.ctx, nil, 0) },
		"its release":      func(g *rig) error { return g.r.Release(g.ctx, runtime.Known{Claim: controllerToken}) },
	} {
		t.Run(name, func(t *testing.T) {
			var written atomic.Bool
			var g *rig
			sandboxName := SandboxName(controllerToken)
			hooks := &sandboxHooks{
				beforeDelete: func(name string) {
					if name == sandboxName && written.CompareAndSwap(true, false) {
						setResourceVersion(g, name, "rv-relaunched")
					}
				},
				afterGet: func(string) {},
			}
			logs := &lockedLog{}
			g = newRig(t, nil, withSandboxHooks(hooks), withOptions(func(o *Options) {
				o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
			}))
			g.dyn.PrependReactor("delete", "sandboxes", fenceSandboxDeletes(g))
			g.spawn(controllerSpec(t))
			setResourceVersion(g, sandboxName, "rv-read")
			g.eventually("the store to hold the Sandbox as read", func() bool { return storedVersion(g, sandboxName) == "rv-read" })

			written.Store(true)
			if err := deleteIt(g); err != nil {
				t.Fatal(err)
			}
			if written.Load() {
				t.Fatal("the controller's Sandbox was never asked to be deleted")
			}
			if g.sandbox(sandboxName) == nil {
				t.Fatal("a controller Sandbox written since the delete was decided was deleted")
			}
			if kept := logs.String(); !strings.Contains(kept, "kept a sandbox written since its delete was decided") || !strings.Contains(kept, "sandbox="+sandboxName) {
				t.Errorf("the runtime logged %q, want the kept Sandbox %s named", kept, sandboxName)
			}

			g.eventually("the store to hold the Sandbox as written", func() bool { return storedVersion(g, sandboxName) == "rv-relaunched" })
			if err := deleteIt(g); err != nil {
				t.Fatal(err)
			}
			if s := g.sandbox(sandboxName); s != nil {
				t.Fatalf("the controller's Sandbox %s, unwritten since the second decision, is still there", s.Name)
			}
		})
	}
}

// lockedLog is a log the runtime's goroutines write to while a test reads it.
type lockedLog = testlog.Buffer

// setResourceVersion stamps the Sandbox name in the tracker with version, as a write to it would:
// the fake tracker keeps whatever version an object carries.
func setResourceVersion(g *rig, name, version string) {
	g.t.Helper()
	object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
	if err != nil {
		g.t.Fatal(err)
	}
	stamped := object.(*unstructured.Unstructured).DeepCopy()
	stamped.SetResourceVersion(version)
	if err := g.dyn.Tracker().Update(sandboxGVR, stamped, testNamespace); err != nil {
		g.t.Fatal(err)
	}
}

// storedVersion is the resourceVersion of the Sandbox name in the runtime's store, "" when absent.
func storedVersion(g *rig, name string) string {
	s, err := g.r.storedSandbox(name)
	if err != nil || s == nil {
		return ""
	}
	return s.ResourceVersion
}

// fenceSandboxDeletes refuses a Sandbox delete whose preconditions the tracker's object does not
// meet, as the API server does: the fake applies none.
func fenceSandboxDeletes(g *rig) k8stesting.ReactionFunc {
	return func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		deleting := action.(k8stesting.DeleteAction)
		fence := deleting.GetDeleteOptions().Preconditions
		object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, deleting.GetName())
		if fence == nil || err != nil {
			return false, nil, nil
		}
		current := object.(*unstructured.Unstructured)
		if (fence.UID != nil && *fence.UID != current.GetUID()) || (fence.ResourceVersion != nil && *fence.ResourceVersion != current.GetResourceVersion()) {
			return true, nil, apierrors.NewConflict(sandboxGVR.GroupResource(), deleting.GetName(), errors.New("the object has been modified"))
		}
		return false, nil, nil
	}
}

// fenceSandboxMergePatches refuses a Sandbox JSON merge patch that carries a
// metadata.resourceVersion other than the tracker's object's, 409 Conflict, as the API server
// does: it reads a resourceVersion in a patch as a precondition, where the fake applies the patch,
// stale version and all. A patch that carries no version, and one of a Sandbox the tracker does
// not hold, go on to the reactions after it. The uid such a patch carries is not compared: a
// Sandbox recreated under the name holds another resourceVersion too, which refuses the patch
// first. The fake gives a write no new version, so a test stamps the version a write leaves
// (setResourceVersion).
func fenceSandboxMergePatches(g *rig) k8stesting.ReactionFunc {
	return func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		patching := action.(k8stesting.PatchAction)
		var fence struct {
			Metadata struct {
				ResourceVersion string `json:"resourceVersion"`
			} `json:"metadata"`
		}
		if patching.GetPatchType() != types.MergePatchType || json.Unmarshal(patching.GetPatch(), &fence) != nil || fence.Metadata.ResourceVersion == "" {
			return false, nil, nil
		}
		object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, patching.GetName())
		if err != nil {
			return false, nil, nil
		}
		if object.(*unstructured.Unstructured).GetResourceVersion() != fence.Metadata.ResourceVersion {
			return true, nil, apierrors.NewConflict(sandboxGVR.GroupResource(), patching.GetName(), errors.New("the object has been modified"))
		}
		return false, nil, nil
	}
}

// refusingTokens refuses every installation token, as a GitHub outage would.
type refusingTokens struct{}

func (refusingTokens) Token(context.Context, ghrepo.Repository) (string, error) {
	return "", errors.New("no installation token: GitHub is down")
}
