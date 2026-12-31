package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/podsafety"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testbin"
)

//nolint:paralleltest // testbin.OMPDir sets the process TMPDIR for the fixture.
func TestPodLaunchSettingsReachOhMyPiThroughTheWorkerShim(t *testing.T) {
	for _, tc := range []struct {
		name string
		spec func(*testing.T) runtime.SpawnSpec
		want bool
		kept bool
	}{
		{"worker", workerSpec, true, false},
		{"kept worker", workerSpec, true, true},
		{"root architect", rootSpec, true, false},
		{"controller", controllerSpec, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := testbin.NewOMPSettingsProbe(t, "LEGION_TEST_SANDBOX_LEGION", podsafety.ScratchVariables...)
			spec := tc.spec(t)
			if tc.want {
				if err := os.WriteFile(probe.Role, []byte("eval:\n  autoBackground:\n    enabled: false\nbash:\n  autoBackground:\n    enabled: false\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			g := newRig(t, nil, withOptions(func(o *Options) {
				o.Pod.Env = map[string]string{"PI_CONFIG_FILES": probe.Operator}
				o.RoleConfigFiles = map[claim.Role][]string{spec.Role: {probe.Role}}
			}))
			loc := g.spawn(spec)
			if tc.kept {
				next := resumeTester(t, g, g.r, loc)
				if next.Sandbox.PodUID != loc.Sandbox.PodUID || next.Sandbox.Generation != 2 {
					t.Fatalf("resume changed pod %s to %s at generation %d, want the same pod at generation 2",
						loc.Sandbox.PodUID, next.Sandbox.PodUID, next.Sandbox.Generation)
				}
			}
			start := lastStart(t, g, spec.Claim)
			argv, env := replaySandboxRole(t, start, probe.Dir, probe.Legion, probe.Addr, probe.Script)
			configured := []string{probe.Operator, probe.Role}
			t.Run("launch", func(t *testing.T) { probe.Check(t, argv, env, tc.want, true, configured...) })
			t.Run("without runtime overlay", func(t *testing.T) {
				probe.Check(t, argv, probe.WithoutRuntimeOverlay(env, configured...), false, !tc.want, configured...)
			})
		})
	}
}

func TestPodLaunchedWorkerRoutesPathGhThroughItsGitHubSession(t *testing.T) {
	t.Parallel()
	probe := testbin.NewGitHubLaunchProbe(t, testbin.BuiltLegion(t, "LEGION_TEST_SANDBOX_LEGION"))
	if err := workerbin.Install(probe.Dir, probe.Legion, "/usr/bin:/bin", paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	legion := filepath.Join(workerbin.LauncherDir(probe.Dir), "legion")
	gh := testbin.GH(t)
	spec := workerSpec(t)
	mounted := filepath.Join(probe.Dir, "mounts")
	scratch := filepath.Join(mounted, "scratch")
	checkDir := filepath.Join(scratch, "leak-check")
	if err := os.MkdirAll(checkDir, 0o700); err != nil {
		t.Fatal(err)
	}
	leakguardtest.Write(t, checkDir, leakguardtest.Passes)
	leakguardtest.Companions(t, checkDir, leakguardtest.Program)
	digest, err := leakguard.Manifest("", func(name string) ([]byte, error) {
		return os.ReadFile(filepath.Join(checkDir, name))
	})
	if err != nil {
		t.Fatal(err)
	}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Pod.ServiceAccount = "fixture-worker"
		o.AgentSecrets = &AgentSecrets{URL: testbin.GitHubLaunchBroker, Audience: "agent-secrets", TokenExpiry: time.Hour, GitHubRoleSessions: true}
		o.LeakCheckSetting.ManifestSHA256 = digest
		o.Tools.Legion, o.Tools.GH, o.Tools.AgentSecrets = legion, gh, probe.AgentSecrets
	}))
	loc := g.spawn(spec)
	if !loc.GitHubRoleSessions {
		t.Fatal("the launched role's locator does not record its configured Cipher route")
	}
	start := lastStart(t, g, spec.Claim)
	keys, tokens, owners := filepath.Join(mounted, "keys"), filepath.Join(mounted, "tokens"), filepath.Join(mounted, "owners")
	for _, dir := range []string{keys, tokens, owners} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(tokens, AgentSecretsTokenFile), []byte(testbin.GitHubLaunchPodToken), 0o600); err != nil {
		t.Fatal(err)
	}
	secret := g.secret(roleSecretName(loc.Sandbox.Name, spec.Role))
	if secret == nil {
		t.Fatal("the launch did not create its role credential Secret")
	}
	for key, data := range secret.Data {
		owner, ok := GitHubHostsDir(key)
		if !ok {
			continue
		}
		ownerDir := filepath.Join(owners, owner)
		if err := os.MkdirAll(ownerDir, 0o700); err != nil {
			t.Fatal(err)
		}
		for file, body := range map[string][]byte{ghconfig.HostsFile: data, ghconfig.ConfigFile: secret.Data[GitHubConfigKey(owner)]} {
			if err := os.WriteFile(filepath.Join(ownerDir, file), body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	argv, env := replaySandboxRole(t, start, probe.Dir, start.Argv[0], probe.Addr, probe.Script,
		AgentSecretsTokenDir, tokens, AgentSecretsKeyDir, keys, GHConfigDir, owners,
		StateDir, filepath.Join(mounted, "state"),
		scratchRoot, scratch,
		goBuildCache, filepath.Join(mounted, "go", "build"), goModCache, filepath.Join(mounted, "go", "mod"))
	probe.Check(t, argv, env, spec.BootToken, "", shimwire.GitHubCipherEnabled)
}

func replaySandboxRole(t *testing.T, start shimwire.LauncherStart, dir, legion, connectTo, script string, mounts ...string) ([]string, []string) {
	t.Helper()
	mounted := filepath.Join(dir, "generation")
	if err := os.Mkdir(mounted, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range start.Files {
		if err := os.WriteFile(filepath.Join(mounted, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	providers := filepath.Join(dir, "providers")
	if err := os.Mkdir(providers, 0o700); err != nil {
		t.Fatal(err)
	}
	mapping := strings.NewReplacer(append([]string{generationDir(start.Generation) + "/", mounted + "/", ProvidersDir, providers}, mounts...)...)
	env := slices.Clone(start.Env)
	for i, entry := range env {
		env[i] = mapping.Replace(entry)
	}
	env = append(env, "LEGION_WORKSPACE="+dir)
	at := slices.Index(start.Argv, "--")
	if at < 2 || start.Argv[1] != "worker-shim" {
		t.Fatalf("the pod launch does not run worker-shim: %q", start.Argv)
	}
	argv := slices.Clone(start.Argv[:at])
	connect := slices.Index(argv, "--connect")
	if connect < 0 || connect+1 == len(argv) {
		t.Fatalf("the pod shim names no daemon endpoint: %q", argv)
	}
	argv[0], argv[connect+1] = legion, connectTo
	for i, arg := range argv {
		argv[i] = mapping.Replace(arg)
	}
	return append(argv, "--", script), env
}
