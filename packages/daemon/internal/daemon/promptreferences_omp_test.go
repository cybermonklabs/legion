package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testtmp"

	"github.com/sjawhar/envoy/testcheckout"
)

// The load probe resolves every task agent and skill Legion's prompts name through the real Oh My
// Pi's own agent and skill discovery, on the lane the probed Oh My Pi loads the plugins by: a pod's
// two explicit roots beside its discovery, or a pane's installed plugins. Only the real binary shows
// that the probe's imports of that discovery work and see what the launch sees, the profile's skill
// settings included, since a session drops a skill they disable or ignore. The profile's one model
// is an operator's provider nothing listens on, so no credential the machine carries decides the
// run (no probe here makes a model call). The Envoy plugin is the test fixture's, publishing the
// interface as the real one does; the real one loads in TestTheRealPluginsOnTheRealOhMyPi. Every
// path the test hands Oh My Pi sits under testbin.OMPDir, so Bun can load modules when the caller's
// TMPDIR holds a '?' or a backslash.
func TestThePromptReferenceProbeOnTheRealOhMyPi(t *testing.T) {
	// Not parallel: testbin.OMPDir sets TMPDIR for the whole process.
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
			dir := testbin.OMPDir(t)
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
				err = ProbeImage(context.Background(), ImageProbe{Omp: shellprefix.Word(omp), Contract: 3, Env: env, WorkDir: dir, PluginRoot: root, EnvoyPluginRoot: envoyRoot, RoleReferences: promptrefs.New(), Log: log})
			} else {
				installPlugins(t, omp, environ, envoyRoot, root)
				// A pane loads the plugins through discovery, as the daemon's boot gate on tmux
				// probes it.
				err = pluginGate{env: env, workDir: dir, invocation: shellprefix.Word(omp), timeout: defaultProbeTimeout, retry: bootprobe.Image,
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
// pane — the probe reads no Legion marker and the Envoy interface at version 8, and the gate
// refuses, naming the pi-legion release to install; with both, it reads pi-legion loaded,
// speaking the interface version pi-envoy publishes, and the gate passes on the skills and agents
// the two packages ship between them. Only the real bundles show that the symbol strings the probe
// reads are the ones the entries write.
func TestTheRealPluginsOnTheRealOhMyPi(t *testing.T) {
	// Not parallel: testbin.OMPDir sets TMPDIR for the whole process.
	omp := testbin.OMP(t)
	// The packed plugins sit outside the checkout as well as off a '?' or backslash path, so Oh
	// My Pi resolves none of their imports from the repository's node_modules: a bundle missing a
	// dependency fails here as it would where it is installed.
	checkout := testcheckout.In(t, filepath.Join("..", "..", "..", ".."))
	plugins := testtmp.WithoutAccepting(t, "", "?\\", func(dir string) error { return outsideCheckout(checkout, dir) })
	envoy, legion := packedPlugin(t, plugins, "pi-envoy", "envoy"), packedPlugin(t, plugins, "pi-legion", "legion")
	for _, testCase := range []struct {
		name      string
		installed []string
		// answer is on the probe's own output; refusal, on the gate's, or "" for a pass.
		answer  []string
		refusal string
	}{
		{"pi-envoy alone", []string{envoy}, []string{"LEGION_PLUGIN_LOADED=no\n", "LEGION_ENVOY_INTERFACE=8\n"},
			"pi-legion manifest at @MANIFEST could not be read"},
		{"both", []string{envoy, legion}, []string{"LEGION_PLUGIN_LOADED=yes\n", "LEGION_PLUGIN_ENVOY_INTERFACE=8\n", "LEGION_ENVOY_INTERFACE=8\n"}, ""},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			dir := testbin.OMPDir(t)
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
			gate := pluginGate{env: env, workDir: dir, invocation: shellprefix.Word(omp), timeout: defaultProbeTimeout, retry: bootprobe.Image,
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

// outsideCheckout answers why dir will not do for a module that must resolve nothing from
// checkout's node_modules: it is the checkout or below it, or one of the two has no real absolute
// path to compare by, which refuses it as well. Each is resolved as the kernel resolves it, its
// symlinks first and then what is left of a relative path against the real working directory, so
// a relative checkout, a symlink into the checkout, or a checkout reached through one, counts.
// Relative checkout paths are unit-level hardening: TestTheRealPluginsOnTheRealOhMyPi gets an
// absolute checkout path from testcheckout.In.
func outsideCheckout(checkout, dir string) error {
	wd, err := os.Getwd()
	if err == nil {
		wd, err = filepath.EvalSymlinks(wd)
	}
	if err != nil {
		return fmt.Errorf("the working directory, which a relative path is resolved against, has no real path: %w", err)
	}
	// The symlinks resolve before the working directory joins: filepath.Join cancels a ".." after
	// a symlink against the link's own name, where the kernel climbs from the link's target. What
	// EvalSymlinks leaves of a relative path holds no symlink and no ".." but its leading ones, so
	// it joins the real working directory by text.
	realPath := func(path string) (string, error) {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || filepath.IsAbs(resolved) {
			return resolved, err
		}
		return filepath.Join(wd, resolved), nil
	}
	root, err := realPath(checkout)
	if err != nil {
		return fmt.Errorf("the checkout %s has no real path: %w", checkout, err)
	}
	candidate, err := realPath(dir)
	if err != nil {
		return fmt.Errorf("%s has no real path: %w", dir, err)
	}
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return fmt.Errorf("%s cannot be compared with the checkout %s: %w", candidate, root, err)
	}
	if filepath.IsLocal(rel) {
		return fmt.Errorf("it is inside the checkout %s, whose node_modules would resolve what the plugins must carry", root)
	}
	return nil
}

// A directory inside the checkout, the checkout itself included, is refused whether it is named by
// its own path, relative to the working directory or through a symlink from outside, and whether
// the checkout is named in any of those ways; a directory outside it is taken, a symlink in the
// checkout that leads out included; a path with no real path is refused. The real checkout, named
// relatively as unit-level hardening, refuses itself and the absolute paths inside it, the kind
// testtmp.WithoutAccepting answers, named directly or through a symlink.
func TestOutsideCheckoutComparesRealPaths(t *testing.T) {
	t.Parallel()
	// The relative names are written from real paths, which the kernel resolves them against.
	wd, err := os.Getwd()
	if err == nil {
		wd, err = filepath.EvalSymlinks(wd)
	}
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	relative := func(path string) string {
		rel, err := filepath.Rel(wd, path)
		if err != nil {
			t.Fatal(err)
		}
		return rel
	}
	checkout, outside := filepath.Join(root, "checkout"), filepath.Join(root, "outside")
	for _, dir := range []string{filepath.Join(checkout, ".cache", "x"), outside} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	alias, linked, exit := filepath.Join(root, "alias"), filepath.Join(root, "linked"), filepath.Join(checkout, "exit")
	for link, target := range map[string]string{alias: filepath.Join(checkout, ".cache"), linked: checkout, exit: outside} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	missing := filepath.Join(root, "missing")
	for _, named := range []string{checkout, relative(checkout), linked, relative(linked)} {
		for dir, refused := range map[string]bool{
			checkout:                               true,
			filepath.Join(checkout, ".cache", "x"): true,
			filepath.Join(alias, "x"):              true,
			filepath.Join(linked, ".cache", "x"):   true,
			outside:                                false,
			exit:                                   false,
			missing:                                true,
		} {
			for _, name := range []string{dir, relative(dir)} {
				if err := outsideCheckout(named, name); (err != nil) != refused {
					t.Errorf("outsideCheckout(%s, %s) = %v, want refused %t", named, name, err, refused)
				}
			}
		}
	}
	if err := outsideCheckout(missing, outside); err == nil {
		t.Errorf("outsideCheckout(%s, %s) = nil, want it refused for a checkout with no real path", missing, outside)
	}

	ours := filepath.Join("..", "..", "..", "..")
	repo := filepath.Join(root, "repo")
	if err := os.Symlink(filepath.Join(wd, ours), repo); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{ours, filepath.Join(wd, ours), wd, repo, filepath.Join(repo, "packages")} {
		if err := outsideCheckout(ours, dir); err == nil {
			t.Errorf("outsideCheckout(%s, %s) = nil, want it refused as the checkout or below it", ours, dir)
		}
	}
}

// packedPlugin packs the plugin under packages/<name> as its release is packed — the committed
// manifest's `omp.extensions` rewritten to the one built bundle, dist/<entry>.js, and pi-legion's
// `legion.daemonApiVersion` written, then `bun pm pack`, which runs the package's prepack (the
// build, the notices, the staged skills) — and unpacks the tarball into base, a directory of the
// test's outside the checkout whose path Bun can load from, which it answers. The rewrite is in
// place, since bun packs the manifest it finds, so the committed manifest is restored byte for
// byte whatever the pack did, and no two packs of one package may run at once; the one test that
// packs does so one package after the other.
func packedPlugin(t *testing.T, base, name, entry string) string {
	t.Helper()
	// The checkout's package (testcheckout), where the job's bun install wrote node_modules and
	// whose root manifest's workspaces are all there: a runfiles tree holds neither.
	pkg := testcheckout.In(t, filepath.Join("..", "..", "..", name))
	path := filepath.Join(pkg, "package.json")
	committed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(committed, &manifest); err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	manifest["omp"].(map[string]any)["extensions"] = []string{"dist/" + entry + ".js"}
	// pi-legion's committed manifest declares no daemon API contract: every pack writes the
	// build's number into it (scripts/e2e/lib/pack-plugin.sh, release.yaml, worker.Dockerfile),
	// and the bundle the prepack builds inlines it. This pack writes it as they do.
	if name == "pi-legion" {
		manifest["legion"] = map[string]any{"daemonApiVersion": api.DaemonAPIVersion()}
	}
	rewritten, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, rewritten, 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(base, "pack-"+name)
	mkdir(t, out)
	pack := exec.Command("bun", "pm", "pack", "--destination", out, "--quiet")
	pack.Dir = pkg
	output, packErr := pack.CombinedOutput()
	if err := os.WriteFile(path, committed, 0o644); err != nil {
		t.Fatalf("restore %s: %v", path, err)
	}
	if packErr != nil {
		t.Fatalf("bun pm pack in %s: %v\n%s", pkg, packErr, output)
	}
	entries, err := os.ReadDir(out)
	var tarballs []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".tgz") {
			tarballs = append(tarballs, filepath.Join(out, entry.Name()))
		}
	}
	if err != nil || len(tarballs) != 1 {
		t.Fatalf("bun pm pack wrote %v (%v), want one tarball", tarballs, err)
	}
	unpacked := filepath.Join(base, name)
	mkdir(t, unpacked)
	if output, err := exec.Command("tar", "xzf", tarballs[0], "-C", unpacked, "--strip-components=1").CombinedOutput(); err != nil {
		t.Fatalf("unpack %s: %v\n%s", tarballs[0], err, output)
	}
	return unpacked
}
