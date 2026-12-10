package daemon

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
	"github.com/sjawhar/legion/daemon/internal/testbin"

	"github.com/sjawhar/envoy/testcheckout"
)

// The load probe resolves every task agent and skill Legion's prompts name through the real Oh My
// Pi's own agent and skill discovery, on the lane the probed Oh My Pi loads the plugins by: a pod's
// two explicit roots beside its discovery, or a pane's installed plugins. Only the real binary shows
// that the probe's imports of that discovery work and see what the launch sees, the profile's skill
// settings included, since a session drops a skill they disable or ignore. The profile's one model
// is an operator's provider nothing listens on, so no credential the machine carries decides the
// run (no probe here makes a model call). The Envoy plugin is the test fixture's, publishing the
// interface as the real one does; the real one loads in TestTheRealPluginsOnTheRealOhMyPi.
func TestThePromptReferenceProbeOnTheRealOhMyPi(t *testing.T) {
	t.Parallel()
	omp := testbin.OMP(t)
	noAgent := "finds no task agent thermonuclear-deep-review (dispatched by dist/skills/legion-worker/SKILL.md)"
	noRubric := "finds no skill thermonuclear-deep-review (loaded by agents/thermonuclear-deep-review.md)"
	for _, testCase := range []struct {
		name                 string
		agent, rubric, onPod bool
		// settings is appended to the profile's config.yml, the settings the launch reads.
		settings string
		refusal  string
	}{
		{name: "a pod, the plugin shipping the agent and its rubric", agent: true, rubric: true, onPod: true},
		{name: "a pod, the plugin without the agent", rubric: true, onPod: true, refusal: noAgent},
		{name: "a pod, the plugin without the rubric", agent: true, onPod: true, refusal: noRubric},
		{name: "a pane, the installed plugin shipping the agent and its rubric", agent: true, rubric: true},
		{name: "a pane, the installed plugin without the agent", rubric: true, refusal: noAgent},
		{name: "a pane, the installed plugin without the rubric", agent: true, refusal: noRubric},
		{name: "a pod, a profile that disables the rubric", agent: true, rubric: true, onPod: true,
			settings: "disabledExtensions:\n  - skill:thermonuclear-deep-review\n", refusal: noRubric},
		{name: "a pane, a profile that ignores the rubric", agent: true, rubric: true,
			settings: "skills:\n  ignoredSkills:\n    - thermonuclear-deep-review\n", refusal: noRubric},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			dir := t.TempDir()
			home := filepath.Join(dir, "home")
			testbin.OMPHome(t, omp, home)
			root, envoyRoot := referencePlugin(t, dir, testCase.agent, testCase.rubric), testEnvoyPlugin(t, dir, nil)
			agentDir := filepath.Join(home, ".omp", "profiles", "legion", "agent")
			mkdir(t, agentDir)
			for name, content := range map[string]string{
				"models.yml": "providers:\n  operator:\n    baseUrl: http://127.0.0.1:9\n    auth: apiKey\n    api: anthropic-messages\n" +
					"    apiKey: unused\n    models:\n      - id: probe-test\n        name: Probe test\n",
				"config.yml": "modelRoles:\n  default: operator/probe-test\n",
			} {
				if err := os.WriteFile(filepath.Join(agentDir, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			environ := []string{"HOME=" + home, "OMP_PROFILE=legion", "PATH=/usr/local/bin:/usr/bin:/bin", "AWS_EC2_METADATA_DISABLED=true"}
			if testCase.settings != "" {
				config, err := os.OpenFile(filepath.Join(agentDir, "config.yml"), os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := config.WriteString(testCase.settings); err != nil {
					t.Fatal(err)
				}
				if err := config.Close(); err != nil {
					t.Fatal(err)
				}
			}
			env := map[string]string{}
			for _, pair := range environ {
				name, value, _ := strings.Cut(pair, "=")
				env[name] = value
			}
			log := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
			var err error
			if testCase.onPod {
				err = ProbeImage(context.Background(), ImageProbe{Omp: omp, Contract: 3, Env: env, WorkDir: dir, PluginRoot: root, EnvoyPluginRoot: envoyRoot, RoleReferences: promptrefs.New(), Log: log})
			} else {
				installPlugins(t, omp, environ, envoyRoot, root)
				// A pane loads the plugins through discovery, as the daemon's boot gate on tmux
				// probes it.
				err = pluginGate{env: env, workDir: dir, invocation: omp, timeout: defaultProbeTimeout, retry: bootprobe.Image,
					contract: 3, log: log}.verify(context.Background())
			}

			switch {
			case testCase.refusal == "" && err != nil:
				t.Fatalf("ProbeImage = %v, want every probe to pass", err)
			case testCase.refusal != "" && (err == nil || !strings.Contains(err.Error(), testCase.refusal)):
				t.Fatalf("ProbeImage = %v, want the refusal to say %q", err, testCase.refusal)
			case testCase.refusal != "" && strings.Contains(err.Error(), "scout"):
				t.Errorf("ProbeImage = %v, which names scout, a bundled agent Oh My Pi finds", err)
			case testCase.refusal != "" && strings.Contains(err.Error(), "legion-worker (loaded by"):
				t.Errorf("ProbeImage = %v, which names legion-worker, a skill the plugin ships", err)
			}
		})
	}
}

// installPlugins installs each of roots into the profile environ names, as an operator installs a
// release: `omp plugin install <dir>` links the directory into the profile's plugins.
func installPlugins(t *testing.T, omp string, environ []string, roots ...string) {
	t.Helper()
	for _, root := range roots {
		install := exec.Command(omp, "plugin", "install", root)
		install.Env = environ
		if out, err := install.CombinedOutput(); err != nil {
			t.Fatalf("omp plugin install %s: %v\n%s", root, err, out)
		}
	}
}

// The plugins this checkout releases, packed as the release packs them and installed into a
// pane's profile on the real Oh My Pi. With pi-envoy alone — every session that is not a Legion
// pane — the probe reads no Legion marker and the Envoy interface at version 10, and the gate
// refuses, naming the pi-legion release to install; with both, it reads pi-legion loaded,
// speaking the interface version pi-envoy publishes, and the gate passes on the skills and agents
// the two packages ship between them. Only the real bundles show that the symbol strings the probe
// reads are the ones the entries write.
func TestTheRealPluginsOnTheRealOhMyPi(t *testing.T) {
	t.Parallel()
	omp := testbin.OMP(t)
	envoy, legion := packedPlugin(t, "pi-envoy"), packedPlugin(t, "pi-legion")
	for _, testCase := range []struct {
		name      string
		installed []string
		// answer is on the probe's own output; refusal, on the gate's, or "" for a pass.
		answer  []string
		refusal string
	}{
		{"pi-envoy alone", []string{envoy}, []string{"LEGION_PLUGIN_LOADED=no\n", "LEGION_ENVOY_INTERFACE=10\n"},
			"pi-legion manifest at @MANIFEST could not be read"},
		{"both", []string{envoy, legion}, []string{"LEGION_PLUGIN_LOADED=yes\n", "LEGION_PLUGIN_ENVOY_INTERFACE=10\n", "LEGION_ENVOY_INTERFACE=10\n"}, ""},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			dir := t.TempDir()
			home := filepath.Join(dir, "home")
			testbin.OMPHome(t, omp, home)
			agentDir := filepath.Join(home, ".omp", "profiles", "legion", "agent")
			writeTree(t, agentDir, map[string]string{
				"models.yml": "providers:\n  operator:\n    baseUrl: http://127.0.0.1:9\n    auth: apiKey\n    api: anthropic-messages\n" +
					"    apiKey: unused\n    models:\n      - id: probe-test\n        name: Probe test\n",
				"config.yml": "modelRoles:\n  default: operator/probe-test\n",
			})
			environ := []string{"HOME=" + home, "OMP_PROFILE=legion", "PATH=/usr/local/bin:/usr/bin:/bin", "AWS_EC2_METADATA_DISABLED=true"}
			installPlugins(t, omp, environ, testCase.installed...)
			env := map[string]string{}
			for _, pair := range environ {
				name, value, _ := strings.Cut(pair, "=")
				env[name] = value
			}

			// The probe's own answer, read as the gate reads it: `omp models` with the probe as an
			// extension beside the installed plugins, under the pane's environment.
			probe := filepath.Join(dir, "probe.mjs")
			if err := os.WriteFile(probe, pluginLoadProbe, 0o600); err != nil {
				t.Fatal(err)
			}
			models := exec.Command(omp, "models", "--extension", probe, "--json")
			models.Env, models.Dir = environ, dir
			var stderr bytes.Buffer
			models.Stderr = &stderr
			if err := models.Run(); err != nil {
				t.Fatalf("omp models with the probe: %v\n%s", err, stderr.String())
			}
			for _, want := range testCase.answer {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("the probe answered without %q:\n%s", strings.TrimSpace(want), stderr.String())
				}
			}

			// The gate, in a pane's lane, against the contract the packed pi-legion declares: this
			// daemon's. The image build's probe skips the agents' models, and so does this, since
			// the profile configures none of the roles the shipped agents name.
			gate := pluginGate{env: env, workDir: dir, invocation: omp, timeout: defaultProbeTimeout, retry: bootprobe.Image,
				contract: api.DaemonAPIVersion(), skipAgentModels: true, log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))}
			err := gate.verify(context.Background())
			switch {
			case testCase.refusal == "" && err != nil:
				t.Fatalf("the gate = %v, want a pass on both packed plugins", err)
			case testCase.refusal != "":
				want := strings.ReplaceAll(testCase.refusal, "@MANIFEST", manifestAt(filepath.Join(home, ".omp", "profiles", "legion")))
				if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "Install the @sjawhar/pi-legion release") {
					t.Fatalf("the gate = %v, want the refusal saying %q and naming the @sjawhar/pi-legion release", err, want)
				}
			}
		})
	}
}

// packedPlugin is the plugin under packages/<name>, packed as the release packs it
// (packedRelease) and unpacked into a directory of the test's own, which it answers. Every caller
// gets its own unpack, so a test may take a file out of the release it was handed and reach no
// other test's copy of it.
func packedPlugin(t *testing.T, name string) string {
	t.Helper()
	tarball := packedRelease(t, name)
	unpacked := filepath.Join(t.TempDir(), name)
	mkdir(t, unpacked)
	if output, err := exec.Command("tar", "xzf", tarball, "-C", unpacked, "--strip-components=1").CombinedOutput(); err != nil {
		t.Fatalf("unpack %s: %v\n%s", tarball, err, output)
	}
	return unpacked
}

// packedRelease is the tarball of packages/<name>, packed as the release packs it:
// scripts/e2e/lib/pack-plugin.sh, the one pack step every branch-built install shares — the
// committed manifest's `omp.extensions` rewritten to the one built bundle, pi-legion's
// `legion.daemonApiVersion` written to this tree's contract, then `bun pm pack`, whose prepack
// builds the bundle, writes the notices and stages the skills, and whose tarball carries whole
// the community packages the manifest bundles. That script packs in a staged copy of the
// checkout, so parallel pack calls never modify the source manifest.
//
// A pack is shared while at least one test holds it, since packing builds Bun bundles and
// tarballs. The last holder removes the pack's directory, which lies outside every test's own
// and would otherwise outlive the run.
func packedRelease(t *testing.T, name string) string {
	t.Helper()
	repository := testcheckout.In(t, filepath.Join("..", "..", "..", ".."))
	packs.Lock()
	held := packs.byName[name]
	if held == nil {
		held = &packedTarball{done: make(chan struct{})}
		packs.byName[name] = held
		go func() {
			held.dir, held.tarball, held.err = packRelease(name, repository)
			close(held.done)
		}()
	}
	held.holders++
	packs.Unlock()
	t.Cleanup(func() {
		packs.Lock()
		defer packs.Unlock()
		if held.holders--; held.holders > 0 {
			return
		}
		delete(packs.byName, name)
		<-held.done
		if held.dir == "" {
			return
		}
		if err := os.RemoveAll(held.dir); err != nil {
			t.Errorf("remove the pack of %s: %v", name, err)
		}
	})
	<-held.done
	if held.err != nil {
		t.Fatalf("pack %s: %v", name, held.err)
	}
	return held.tarball
}

// packs are the packs this test process has made, by package name (packedRelease).
var packs = struct {
	sync.Mutex
	byName map[string]*packedTarball
}{byName: map[string]*packedTarball{}}

// packedTarball is one package's pack: the directory it was packed into, the tarball in it, and
// how many tests still hold it. done is closed once the pack has answered, so a second test
// waits for the first test's pack rather than making one of its own.
type packedTarball struct {
	done         chan struct{}
	dir, tarball string
	err          error
	holders      int
}

// packRelease packs packages/<name> into a directory of its own below the system's temporary
// directory, which is where the script requires it: a tarball inside the checkout is one jj would
// snapshot. It answers that directory and the tarball in it. It takes no *testing.T, since it
// runs on a goroutine of its own, where a t.Fatal would end a test that is not waiting on it.
func packRelease(name, repository string) (dir, tarball string, err error) {
	dir, err = os.MkdirTemp("", "legion-pack-"+name+"-")
	if err != nil {
		return "", "", err
	}
	pack := exec.Command("bash", filepath.Join(repository, "scripts", "e2e", "lib", "pack-plugin.sh"), name, dir)
	var stderr bytes.Buffer
	pack.Stderr = &stderr
	// The script's one line of standard output is the tarball's path; every step's own output is
	// on its standard error, which a failed pack is reported with.
	out, err := pack.Output()
	if err != nil {
		return dir, "", fmt.Errorf("%s: %w\n%s", strings.Join(pack.Args, " "), err, stderr.String())
	}
	tarball = strings.TrimSpace(string(out))
	if _, err := os.Stat(tarball); err != nil {
		return dir, "", fmt.Errorf("%s answered %q, which is no tarball: %w", strings.Join(pack.Args, " "), tarball, err)
	}
	return dir, tarball, nil
}
