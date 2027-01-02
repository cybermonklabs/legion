package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestTheLauncherResolverAcceptsOnlyTheBoundRoleOfTheCurrentPod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name := loc.Sandbox.Name
	token := func(role claim.Role) string {
		return string(g.secret(roleSecretName(name, role)).Data[LauncherTokenFile])
	}
	accept := g.r.LauncherResolver()
	valid := shimwire.LauncherHello{Token: token(claim.RoleTester), Sandbox: name, Role: string(claim.RoleTester), PodUID: loc.Sandbox.PodUID, LauncherID: "l-1"}
	if handler, _, reason := accept(valid); handler == nil {
		t.Fatalf("the tester's own launcher was refused: %s", reason)
	}
	for label, edit := range map[string]func(*shimwire.LauncherHello){
		"another role's token":            func(h *shimwire.LauncherHello) { h.Token = token(claim.RoleArchitect) },
		"another role with this token":    func(h *shimwire.LauncherHello) { h.Role = string(claim.RoleArchitect) },
		"a pod the binding does not name": func(h *shimwire.LauncherHello) { h.PodUID = "uid-pod-elsewhere" },
		"another issue's Sandbox":         func(h *shimwire.LauncherHello) { h.Sandbox = "legion-legion-legion-209" },
		"a role Legion does not have":     func(h *shimwire.LauncherHello) { h.Role = "operator" },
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

func TestAnAcceptedIssueLaunchersResolverHandsItTheDeploymentsTrimmerSettings(t *testing.T) {
	t.Parallel()
	for label, configured := range map[string]*shimwire.LauncherVolumeTrim{
		"a deployment that runs a trimmer": {HighPercent: 85, LowPercent: 70, MinAgeMinutes: 120, IntervalSeconds: 60},
		"a deployment that runs none":      nil,
	} {
		t.Run(label, func(t *testing.T) {
			g := newRig(t, nil, withOptions(func(o *Options) { o.VolumeTrim = configured }))
			loc := g.spawn(workerSpec(t))
			name := loc.Sandbox.Name
			hello := shimwire.LauncherHello{
				Token:   string(g.secret(roleSecretName(name, claim.RoleTester)).Data[LauncherTokenFile]),
				Sandbox: name, Role: string(claim.RoleTester), PodUID: loc.Sandbox.PodUID, LauncherID: "l-1",
			}
			handler, ack, reason := g.r.LauncherResolver()(hello)
			if handler == nil {
				t.Fatalf("the tester's own launcher was refused: %s", reason)
			}
			trim := ack.VolumeTrim
			switch {
			case configured == nil && trim != nil:
				t.Fatalf("the launcher was handed %+v, want none: this deployment configured none", *trim)
			case configured != nil && trim == nil:
				t.Fatal("the launcher was handed no settings, want the deployment's own")
			case configured != nil && *trim != *configured:
				t.Fatalf("the launcher was handed %+v, want %+v", *trim, *configured)
			}
		})
	}
}

func TestAnAcceptedLaunchersAcknowledgementCarriesTheGuardsAndTheTrimmersSettingsTogether(t *testing.T) {
	t.Parallel()
	guard := shimwire.LauncherMemoryGuard{ActPercent: 70, FloorPercent: 20, WaitSeconds: 9, IntervalMilliseconds: 250}
	trim := shimwire.LauncherVolumeTrim{HighPercent: 85, LowPercent: 70, MinAgeMinutes: 120, IntervalSeconds: 60}
	g := newRig(t, nil, withOptions(func(o *Options) { o.MemoryGuard, o.VolumeTrim = &guard, &trim }))
	controller := g.spawn(controllerSpec(t))
	issue := g.spawn(workerSpec(t))
	accept := g.r.LauncherResolver()
	handler, ack, reason := accept(rigLauncherHello(g, issue.Sandbox.Name, issue.Sandbox.PodUID, claim.RoleTester))
	if handler == nil {
		t.Fatalf("the issue pod's tester launcher was refused: %s", reason)
	}
	if ack.MemoryGuard == nil || *ack.MemoryGuard != guard || ack.VolumeTrim == nil || *ack.VolumeTrim != trim {
		t.Fatalf("the issue pod's launcher was answered memory guard %+v and trimmer %+v, want %+v and %+v", ack.MemoryGuard, ack.VolumeTrim, guard, trim)
	}
	handler, ack, reason = accept(rigLauncherHello(g, controller.Sandbox.Name, controller.Sandbox.PodUID, claim.RoleController))
	if handler == nil {
		t.Fatalf("the controller's launcher was refused: %s", reason)
	}
	if want := (shimwire.LauncherHelloAck{KernelKills: true}); ack != want {
		t.Fatalf("the controller's launcher was answered memory guard %+v, trimmer %+v and kernelKills %t, want neither and kernelKills",
			ack.MemoryGuard, ack.VolumeTrim, ack.KernelKills)
	}
}

func conflictSecretUpdates(g *rig, name string, times int32, between func(*corev1.Secret)) *atomic.Int32 {
	var served atomic.Int32
	g.kube.PrependReactor("update", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if a.(k8stesting.UpdateAction).GetObject().(*corev1.Secret).Name != name || served.Load() >= times {
			return false, nil, nil
		}
		served.Add(1)
		editSecret(g, name, between)
		return true, nil, apierrors.NewConflict(corev1.Resource("secrets"), name, errors.New("the object has been modified"))
	})
	return &served
}

func TestABindingWriteRefusedAsAConflictIsRetriedOnceOverAFreshRead(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	secret := roleSecretName(SandboxName(spec.Claim), claim.RoleTester)
	refreshed := ghconfig.Hosts("ghs_refreshed_lease")
	served := conflictSecretUpdates(g, secret, 1, func(s *corev1.Secret) { s.Data[GitHubHostsKey("sjawhar")] = []byte(refreshed) })

	loc := g.spawn(spec)

	if served.Load() != 1 {
		t.Fatalf("the conflict reactor served %d conflicts, want the one", served.Load())
	}
	after := g.secret(secret)
	if after.Annotations[launcherPodUIDAnnotation] != loc.Sandbox.PodUID {
		t.Errorf("the Secret binds pod %q, want the new pod %q", after.Annotations[launcherPodUIDAnnotation], loc.Sandbox.PodUID)
	}
	if string(after.Data[GitHubHostsKey("sjawhar")]) != refreshed {
		t.Errorf("the retry wrote over the gh files written between read and write: %q", after.Data[GitHubHostsKey("sjawhar")])
	}
	hello := shimwire.LauncherHello{Token: string(after.Data[LauncherTokenFile]), Sandbox: loc.Sandbox.Name, Role: string(claim.RoleTester), PodUID: loc.Sandbox.PodUID, LauncherID: "l-1"}
	if handler, _, reason := g.r.LauncherResolver()(hello); handler == nil {
		t.Errorf("the bound pod's launcher was refused: %s", reason)
	}
}

func TestABindingWriteConflictedTwiceFailsTheLaunch(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	secret := roleSecretName(SandboxName(spec.Claim), claim.RoleTester)
	launching, cutShort := context.WithCancel(g.ctx)
	defer cutShort()
	var conflicts atomic.Int32
	served := conflictSecretUpdates(g, secret, 2, func(s *corev1.Secret) {
		s.Data[GitHubHostsKey("sjawhar")] = []byte(ghconfig.Hosts("ghs_refreshed_lease"))
		if conflicts.Add(1) == 2 {
			cutShort()
		}
	})
	g.launcher(spec.Claim)

	err := failedLaunchOn(t, g, launching, spec)

	if err == nil || !strings.Contains(err.Error(), "bind its role launchers to the new pod") || !apierrors.IsConflict(err) {
		t.Fatalf("Spawn = %v, want the launch failed on the binding's conflict", err)
	}
	if served.Load() != 2 {
		t.Fatalf("the conflict reactor served %d conflicts, want the write and its one retry", served.Load())
	}
}

func TestALauncherHelloIsAcceptedWhenTheConfiguredProjectCarriesCharactersAClaimTokenDrops(t *testing.T) {
	t.Parallel()
	dashed := "s4a-dashed-project"
	normalized, err := claim.ProjectToken(dashed)
	if err != nil {
		t.Fatal(err)
	}
	g := newRig(t, nil, withOptions(func(o *Options) { o.Project = dashed }))
	token, err := claim.NewToken(normalized, testTree, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	spec := testSpec(t, token, claim.RoleArchitect, testTree)
	spec.Project = normalized
	loc := g.spawn(spec)
	name := loc.Sandbox.Name
	hello := shimwire.LauncherHello{
		Token:      string(g.secret(roleSecretName(name, claim.RoleArchitect)).Data[LauncherTokenFile]),
		Sandbox:    name,
		Role:       string(claim.RoleArchitect),
		PodUID:     loc.Sandbox.PodUID,
		LauncherID: "l-1",
	}
	stale := hello
	stale.Token += "-stale"
	if handler, _, reason := g.r.LauncherResolver()(stale); handler != nil || reason != "launcher token is not current" {
		t.Fatalf("the stale credential got handler=%t and reason %q", handler != nil, reason)
	}
	g.eventually("the architect serving generation 1", func() bool {
		state, ready := g.r.launchers.State(token, loc.Sandbox.PodUID)
		return ready && state.Child != nil && state.Child.Generation == 1
	})
	next := g.resumeNext(loc, &spec)
	if got := commandsOf(g.sent(token)); got != "start 1, stop 1, start 2" || next.Sandbox.PodUID != loc.Sandbox.PodUID || next.Sandbox.Generation != 2 {
		t.Fatalf("restart on pod %s got %q and locator %+v", loc.Sandbox.PodUID, got, next.Sandbox)
	}
	if handler, _, reason := g.r.LauncherResolver()(hello); handler == nil {
		t.Fatalf("the architect's own launcher, of a project whose label carries characters its claim token drops, was refused: %s", reason)
	}
}

func TestANewGenerationStopsTheEarlierOneFirst(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.spawn(workerSpec(t))
	spec := workerSpec(t)
	spec.Generation, spec.BootToken = 2, "boot-g2"
	g.spawn(spec)
	var got []string
	for _, frame := range g.sent(workerToken) {
		switch command := frame.(type) {
		case shimwire.LauncherStart:
			got = append(got, fmt.Sprintf("start %d", command.Generation))
		case shimwire.LauncherStop:
			got = append(got, fmt.Sprintf("stop %d", command.Generation))
		}
	}
	if strings.Join(got, ", ") != "start 1, stop 1, start 2" {
		t.Fatalf("the tester's launcher was sent %v, want generation 1 stopped before 2 starts", got)
	}
}

func TestOnlyTheRolesContainerMountsTheSlotStorageAndCredentialProjection(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	opts.AgentSecrets = &AgentSecrets{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpiry: time.Hour}
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	l := launchOf(t, r, rootSpec(t))
	pod := r.podTemplate(l).Spec
	for _, c := range append(slices.Clone(pod.InitContainers), pod.Containers...) {
		for _, mount := range c.VolumeMounts {
			switch mount.Name {
			case roleSecretsVolume:
				if c.Name != workerContainer || mount.MountPath != RolesDir+"/.credentials" || !mount.ReadOnly || mount.SubPath != "" {
					t.Errorf("credential mount in %s is %+v, want one read-only volume in the roles container", c.Name, mount)
				}
			case roleRuntimeVolume:
				if c.Name != workerContainer || mount.MountPath != RolesDir || mount.ReadOnly {
					t.Errorf("runtime mount in %s is %+v, want one writable volume in the roles container", c.Name, mount)
				}
			}
		}
	}
	volumes := map[string]corev1.Volume{}
	for _, v := range pod.Volumes {
		volumes[v.Name] = v
	}
	projection := volumes[roleSecretsVolume].Projected
	if projection == nil || projection.DefaultMode == nil || *projection.DefaultMode != 0o440 || len(projection.Sources) != len(claim.Roles) {
		t.Fatalf("role credential volume is %+v, want one read-only projection of all slot Secrets", projection)
	}
	if memory := volumes[roleRuntimeVolume].EmptyDir; memory == nil || memory.Medium != corev1.StorageMediumMemory {
		t.Fatalf("role runtime volume is %+v, want a memory volume", memory)
	}
	for i, role := range claim.Roles {
		prefix := string(role) + "/gh/"
		want := []corev1.KeyToPath{{Key: LauncherTokenFile, Path: string(role) + "/launcher/LAUNCHER_TOKEN"}}
		for _, owner := range staticDirs {
			want = append(want, corev1.KeyToPath{Key: GitHubHostsKey(owner), Path: prefix + owner + "/" + ghconfig.HostsFile},
				corev1.KeyToPath{Key: GitHubConfigKey(owner), Path: prefix + owner + "/" + ghconfig.ConfigFile})
		}
		want = append(want, corev1.KeyToPath{Key: GitHubPairsKey, Path: prefix + ghconfig.PairsFile})
		if source := projection.Sources[i].Secret; source == nil || source.Name != roleSecretName(l.name, role) || !slices.Equal(source.Items, want) {
			t.Errorf("%s's projection is %+v, want %s's items %+v", role, source, roleSecretName(l.name, role), want)
		}
	}
	start := map[string]string{}
	for _, entry := range launcherCommand(l, r).Env {
		name, value, _ := strings.Cut(entry, "=")
		start[name] = value
	}
	for name, want := range map[string]string{
		"GH_CONFIG_DIR": GHConfigDir + "/sjawhar", "LEGION_GH_OWNERS_DIR": GHConfigDir, "LEGION_GH_PATH": opts.Tools.GH,
	} {
		if start[name] != want {
			t.Errorf("the launching role's agent is told %s=%q, want %q", name, start[name], want)
		}
	}
}

func TestRejectedLauncherHellosDoNotSpendKubernetesRequests(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	accept := g.r.LauncherResolver()
	g.kube.ClearActions()
	for range 20 {
		for _, name := range []string{loc.Sandbox.Name, "unknown-sandbox"} {
			if handler, _, reason := accept(shimwire.LauncherHello{
				Token: "wrong-token", Sandbox: name, Role: "tester", PodUID: loc.Sandbox.PodUID, LauncherID: "attacker",
			}); handler != nil || reason == "" {
				t.Fatal("unauthenticated launcher was accepted")
			}
		}
	}
	for _, action := range g.kube.Actions() {
		if action.GetVerb() == "get" && action.GetResource().Resource == "secrets" {
			t.Fatal("unauthenticated launcher hello issued a Kubernetes Secret GET")
		}
	}
}

func TestAStartKeepsItsHarnessSelectionAcrossAConfigChange(t *testing.T) {
	t.Parallel()
	const version = "LEGION_HARNESS_OMP_VERSION"
	const digest = "LEGION_HARNESS_OMP_SHA256"
	file := filepath.Join(t.TempDir(), "harness.json")
	writeSelection := func(release, hash string) {
		t.Helper()
		body, err := json.Marshal(map[string]string{version: release, digest: hash})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oldHash, newHash := strings.Repeat("a", 64), strings.Repeat("b", 64)
	writeSelection("1.2.3", oldHash)
	opts := goldenOptions()
	opts.Pod.Env = map[string]string{harnessConfigFile: file}
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	spec := workerSpec(t)
	old := launchOf(t, r, spec)
	writeSelection("1.2.4", newHash)
	next := launchOf(t, r, spec)
	for _, item := range []struct {
		l       launch
		release string
		hash    string
	}{{old, "1.2.3", oldHash}, {next, "1.2.4", newHash}} {
		command := launcherCommand(item.l, r)
		if shimwire.EnvValue(command.Env, version) != item.release || shimwire.EnvValue(command.Env, digest) != item.hash ||
			shimwire.EnvValue(command.Env, harnessConfigFile) != "" {
			t.Fatalf("launch environment lost or mixed the pinned selection: %v", command.Env)
		}
	}
}

func TestDirectHarnessSelectionIsSnapshottedAndCannotMixWithTheFile(t *testing.T) {
	t.Parallel()
	const version = "LEGION_HARNESS_OMP_VERSION"
	const digest = "LEGION_HARNESS_OMP_SHA256"
	want := strings.Repeat("a", 64)
	opts := goldenOptions()
	opts.Pod.Env = map[string]string{version: "1.2.3", digest: want}
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	l := launchOf(t, r, workerSpec(t))
	if selected := l.harnesses; len(selected) != 2 || envOf(corev1.Container{Env: selected})[digest] != want {
		t.Fatalf("direct settings did not reach the image probe input: %v", selected)
	}
	projection := filepath.Join(t.TempDir(), "selection.json")
	opts.Pod.Env[harnessConfigFile] = projection
	if _, err := configure(opts); err == nil || !strings.Contains(err.Error(), "cannot be combined") {
		t.Fatalf("expected a mixed selection error before opening the projection, got %v", err)
	}
	delete(opts.Pod.Env, harnessConfigFile)
	delete(opts.Pod.Env, digest)
	if _, err := configure(opts); err == nil {
		t.Fatal("configuration accepted an incomplete harness selection")
	}
	opts.Pod.Env[digest] = want
	opts.Pod.Env[version] = "latest"
	if _, err := configure(opts); err == nil || !strings.Contains(err.Error(), "not an exact supported release") {
		t.Fatalf("expected a malformed direct release to fail at configuration, got %v", err)
	}
	delete(opts.Pod.Env, version)
	delete(opts.Pod.Env, digest)
	opts.Pod.Env[harnessConfigFile] = projection
	if _, err := configure(opts); err != nil {
		t.Fatalf("a file-only selection must not be opened until launch: %v", err)
	}
}

func TestProjectedHarnessSelectionRequiresUniqueStringFields(t *testing.T) {
	t.Parallel()
	digest := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name, content string
		backend       runtime.Backend
		wantClient    string
		refuse        bool
	}{
		{name: "explicit empty", content: "{}", backend: runtime.BackendOmp},
		{name: "null object", content: "null", backend: runtime.BackendOmp, refuse: true},
		{name: "repeated key", content: `{"LEGION_HARNESS_OMP_VERSION":"1.2.2","LEGION_HARNESS_OMP_VERSION":"1.2.3","LEGION_HARNESS_OMP_SHA256":"` + digest + `"}`, backend: runtime.BackendOmp, refuse: true},
		{name: "escaped repeated key", content: `{"LEGION_HARNESS_OMP_VERSION":"1.2.3","LEGION_HARNESS_OMP_VERSIO\u004e":"1.2.3","LEGION_HARNESS_OMP_SHA256":"` + digest + `"}`, backend: runtime.BackendOmp, refuse: true},
		{name: "null value", content: `{"LEGION_HARNESS_OMP_VERSION":null,"LEGION_HARNESS_OMP_SHA256":"` + digest + `"}`, backend: runtime.BackendOmp, refuse: true},
		{name: "oh my pi", content: `{"LEGION_HARNESS_OMP_VERSION":"1.2.3","LEGION_HARNESS_OMP_SHA256":"` + digest + `"}`, backend: runtime.BackendOmp, wantClient: "omp"},
		{name: "claude code", content: `{"LEGION_HARNESS_CLAUDE_VERSION":"2.1.311","LEGION_HARNESS_CLAUDE_SHA256":"` + digest + `"}`, backend: runtime.BackendClaude, wantClient: "claude"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "selection.json")
			g := newRig(t, nil, withOptions(func(o *Options) { o.Pod.Env = map[string]string{harnessConfigFile: path} }))
			g.prepareHarness = func(_ string, command shimwire.LauncherPrepareHarness) shimwire.LauncherPrepareHarnessResult {
				return shimwire.LauncherPrepareHarnessResult{ID: command.ID, OK: true, Harness: command.Harness}
			}
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			spec := workerSpec(t)
			if tc.backend == runtime.BackendClaude {
				spec = claudeWorkerSpec(t)
			}
			g.launcher(spec.Claim)
			g.clearActions()
			loc, err := g.r.Spawn(g.ctx, spec)
			if tc.refuse {
				if err == nil || len(g.writes()) != 0 || len(g.sent(spec.Claim)) != 0 {
					t.Fatalf("invalid projection: locator %v, refusal %v, %d writes, %d launcher frames", loc, err, len(g.writes()), len(g.sent(spec.Claim)))
				}
				return
			}
			if err != nil || loc.Sandbox == nil {
				t.Fatalf("valid selection did not start: %v", err)
			}
			var tool string
			for _, frame := range g.sent(spec.Claim) {
				if prepare, ok := frame.(shimwire.LauncherPrepareHarness); ok {
					if prepare.Harness.SHA256 != digest || tool != "" {
						t.Fatalf("unexpected preparation %v with previous selection %q", prepare.Harness, tool)
					}
					tool = prepare.Harness.Tool
				}
			}
			if tool != tc.wantClient {
				t.Fatalf("prepared %q, want %q", tool, tc.wantClient)
			}
		})
	}
}

func TestAnOlderLauncherGetsNeitherPrepareNorStopForASelectedHarness(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "selected.json")
	if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	g := newRig(t, nil, withOptions(func(o *Options) { o.Pod.Env = map[string]string{harnessConfigFile: file} }))
	spec := workerSpec(t)
	previous := g.spawn(spec)
	if err := os.WriteFile(file, []byte(`{"LEGION_HARNESS_OMP_VERSION":"1.2.3","LEGION_HARNESS_OMP_SHA256":"`+strings.Repeat("a", 64)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before := len(g.sent(spec.Claim))
	_, release, err := g.r.PrepareHarnessStart(g.ctx, previous, spec.Generation+1, func(context.Context) (runtime.Backend, error) {
		return runtime.BackendOmp, nil
	})
	if release != nil || err == nil || !strings.Contains(err.Error(), "did not advertise harness preparation") {
		t.Fatalf("attempt to prepare with an earlier launcher answered %v", err)
	}
	if sent := g.sent(spec.Claim); len(sent) != before {
		t.Fatalf("the unsupported launcher received frames %v", sent[before:])
	}
	state, connected := g.r.launchers.State(spec.Claim, previous.Sandbox.PodUID)
	if !connected || state.Child == nil || state.Child.Generation != spec.Generation {
		t.Fatalf("the earlier launcher no longer reports generation %d running: %+v", spec.Generation, state)
	}
}

func TestAClaudeLaunchCarriesItsMCPDocumentAsALauncherFile(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := claudeWorkerSpec(t)
	start := launcherCommand(launchOf(t, r, spec), r)
	if settings, carried := start.Files[runtime.OMPWorkerSettingsFile]; carried {
		t.Errorf("the Claude launch carries Oh My Pi's settings: %q", settings)
	}
	raw, carried := start.Files[claudeMCPFile]
	if !carried {
		t.Fatalf("the start command carries the files %v, want %s among them", slices.Sorted(maps.Keys(start.Files)), claudeMCPFile)
	}
	var document struct {
		MCPServers map[string]struct {
			Command string
			Args    []string
			Env     map[string]string
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(raw), &document); err != nil {
		t.Fatalf("the MCP document %q: %v", raw, err)
	}
	server, named := document.MCPServers[claudelaunch.MCPServer]
	slot, _ := spec.Claim.Slot()
	if !named || server.Command != "/usr/local/bin/bun" ||
		!slices.Equal(server.Args, []string{"/opt/legion/claude-envoy/dist/envoy-channel.js"}) ||
		server.Env["CLAUDE_PLUGIN_DATA"] != rolestart.ClaudeConfigDir(slot)+"/envoy-plugin-data" {
		t.Errorf("the MCP document is %q, want the image's bun running the claude-envoy server with its data under %s", raw, rolestart.ClaudeConfigDir(slot))
	}
	if got := slices.Index(start.Argv, "--mcp-config"); got < 0 || start.Argv[got+1] != generationDir(spec.Generation)+"/"+claudeMCPFile {
		t.Errorf("the start command's argv %q does not read the document where the launcher writes it", start.Argv)
	}
	for _, pair := range start.Env {
		if name, value, _ := strings.Cut(pair, "="); value == generationDir(spec.Generation)+"/"+claudeMCPFile {
			t.Errorf("the worker is told %s=%s, the pointer every launch secret gets", name, value)
		}
	}
	omp := launcherCommand(launchOf(t, r, workerSpec(t)), r)
	if _, carried := omp.Files[claudeMCPFile]; carried {
		t.Errorf("an Oh My Pi launch carries %s: %v", claudeMCPFile, slices.Sorted(maps.Keys(omp.Files)))
	}
}

func TestModelKeyCommandFilesArePrivateToClaudeLaunches(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	const key = "LEGION_CLAUDE_MODEL_KEY_COMMAND"
	command := "cat " + filepath.Join(t.TempDir(), "model-key")
	for _, tc := range []struct {
		name        string
		spec        runtime.SpawnSpec
		withCommand bool
	}{
		{"Claude launch", claudeWorkerSpec(t), true},
		{"Claude resume without a command", claudeResumeSpec(t), false},
		{"Claude resume", claudeResumeSpec(t), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.withCommand {
				tc.spec.Secrets[key] = command
			}
			start := launcherCommand(launchOf(t, r, tc.spec), r)
			env := startEnv(start)
			file, carriesFile := start.Files[key]
			pointer, setsPointer := env[key+"_FILE"]
			if tc.withCommand {
				if !carriesFile || file != command || !setsPointer {
					t.Error("the Claude start frame lacks the configured command file or its pointer")
				}
			} else if carriesFile || setsPointer {
				t.Error("the unconfigured Claude resume inherited a command file or pointer")
			}
			if !slices.Contains(start.Argv, "claude-bridge") {
				t.Error("the start frame does not run the Claude bridge")
			}
			configs := 0
			for i, arg := range start.Argv {
				if arg != "--mcp-config" {
					continue
				}
				configs++
				if i+1 == len(start.Argv) {
					t.Fatal("the Claude launch's --mcp-config has no argument")
				}
				config := start.Argv[i+1]
				if !filepath.IsAbs(config) || filepath.Base(config) != claudeMCPFile || start.Files[filepath.Base(config)] == "" {
					t.Fatal("the Claude launch does not name its staged MCP document")
				}
				if tc.withCommand && (filepath.Base(pointer) != key || filepath.Dir(pointer) != filepath.Dir(config)) {
					t.Error("the command pointer does not name the command file beside the launch's MCP document")
				}
			}
			if configs == 0 {
				t.Error("the Claude launch does not read an MCP document")
			}
			containsCommand := func(value string) bool { return strings.Contains(value, command) }
			if _, set := env[key]; set || slices.ContainsFunc(start.Env, containsCommand) || slices.ContainsFunc(start.Argv, containsCommand) {
				t.Error("the command text is carried in the sandbox environment or arguments")
			}
			for name, content := range start.Files {
				if name != key && containsCommand(content) {
					t.Error("the command text is carried in another sandbox launch file")
				}
			}
			if start.ResumeFile != tc.spec.ResumeSessionFile {
				t.Error("the start frame did not preserve the requested Claude resume")
			}
		})
	}
}

func TestAPromptWhoseStartFrameNoLauncherReadsIsRefused(t *testing.T) {
	t.Parallel()
	r, err := configure(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := workerSpec(t)
	small, err := r.prepare(spec)
	if err != nil {
		t.Fatal(err)
	}
	frame, err := shimwire.FrameLen(launcherCommand(small, r))
	if err != nil {
		t.Fatal(err)
	}
	spec.Prompt.Addressing += strings.Repeat("x", shimwire.MaxFrameBytes-frame)
	fits, err := r.prepare(spec)
	if err != nil {
		t.Fatalf("prepare of a launch whose start frame is %d bytes: %v, want it launched", shimwire.MaxFrameBytes, err)
	}
	var line bytes.Buffer
	if err := shimwire.NewWriter(&line).WriteFrame(launcherCommand(fits, r)); err != nil || line.Len() != shimwire.MaxFrameBytes {
		t.Fatalf("the writer sends that start frame as %d bytes, %v; want the %d prepare measured", line.Len(), err, shimwire.MaxFrameBytes)
	}
	over := fits
	over.prompt += "x"
	if err := shimwire.NewWriter(io.Discard).WriteFrame(launcherCommand(over, r)); !errors.Is(err, shimwire.ErrLineTooLong) {
		t.Fatalf("the writer sends a start frame one byte past the bound: %v, want %v", err, shimwire.ErrLineTooLong)
	}

	spec.Prompt.Addressing += "x"
	_, err = r.prepare(spec)
	var refused *runtime.PromptTooLarge
	if !errors.As(err, &refused) {
		t.Fatalf("prepare of a launch whose start frame is one byte past the bound: %v, want a PromptTooLarge", err)
	}
	if want := (runtime.PromptTooLarge{Role: spec.Role, Bytes: len(over.prompt), Frame: shimwire.MaxFrameBytes + 1}); *refused != want {
		t.Errorf("prepare refused the launch as %+v, want %+v", *refused, want)
	}
}
