package sandbox

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testlaunch"
)

// launchAdapterFramesVariable names the directory TestCaptureLaunchAdapterFrames writes its frames
// into, and launchAdapterHeadVariable the commit of the code that rendered them, which each frame's
// header names. Both are LEGION_TEST_ variables, the prefix TestMain's fixtureenv.MustGuard keeps.
// A run that sets neither writes nothing.
const (
	launchAdapterFramesVariable = "LEGION_TEST_LAUNCH_ADAPTER_FRAMES"
	launchAdapterHeadVariable   = "LEGION_TEST_LAUNCH_ADAPTER_HEAD"
)

// launchAdapterCapture is the command that writes the frames, which each frame's header names.
const launchAdapterCapture = "cd packages/daemon && " + launchAdapterFramesVariable + "=$PWD/internal/daemon/testdata/launch-adapter " +
	launchAdapterHeadVariable + "=<commit> go test -count=1 -v ./internal/runtime/sandbox/ -run '^TestCaptureLaunchAdapterFrames$'"

// launchAdapterRedaction is what a frame's header says of the values it replaced.
const launchAdapterRedaction = "The value of each environment variable whose name holds TOKEN, SECRET, PASSWORD, CREDENTIAL or KEY, " +
	"and the argument after each flag whose name holds one of them, is " + testlaunch.Redacted + " where it is no absolute path; " +
	"a path to a credential's file is kept. The credentials the start command's files carry are no part of a frame. " +
	"The runtime is the package's test runtime (goldenOptions), so every value is a fixture's."

// launchAdapterShape is one start command the launch adapter's tests take: the name of its fixture
// file, what it is, and the launch that renders it.
type launchAdapterShape struct {
	name, shape string
	spec        func(t *testing.T) runtime.SpawnSpec
	// check holds the rendered command to the shape it is named for, so a frame written under
	// that name is that shape.
	check func(t *testing.T, start shimwire.LauncherStart)
}

// launchAdapterShapes are the four start commands the launch adapter rewrites in the real-process
// proofs that run it (packages/daemon/internal/daemon/testdata/launch-adapter/main.go): a launch
// with no plugins of its own, launches that install a pair from tarball paths and from exact
// versions, and a Resume of a recorded session.
func launchAdapterShapes() []launchAdapterShape {
	return []launchAdapterShape{
		{
			name: "no-plugins", shape: "a Spawn that carries no plugin pair: the agent's argv names the image's two plugin roots",
			spec: workerSpec,
			check: func(t *testing.T, start shimwire.LauncherStart) {
				agent := agentOfStart(t, start)
				if agent[0] == "/bin/sh" || !slices.Contains(agent, envoyPlugin) || !slices.Contains(agent, legionPlugin) {
					t.Errorf("the plain launch's agent argv is %q, want the agent itself naming %s and %s", agent, envoyPlugin, legionPlugin)
				}
			},
		},
		{
			name: "tarball-install", shape: "a Spawn that installs a pair from tarball paths: the agent's argv is wrapped in the start script",
			spec: func(t *testing.T) runtime.SpawnSpec {
				spec := workerSpec(t)
				spec.Plugins = &runtime.PluginInstall{
					PiLegion: "/tmp/legion-e2e-pack/pi-legion/sjawhar-pi-legion-18.14.1.tgz",
					PiEnvoy:  "/tmp/legion-e2e-pack/pi-envoy/sjawhar-pi-envoy-18.14.1.tgz", Contract: 24,
				}
				return spec
			},
			check: func(t *testing.T, start shimwire.LauncherStart) {
				checkInstallingStart(t, start, "/tmp/legion-e2e-pack/pi-legion/sjawhar-pi-legion-18.14.1.tgz",
					"/tmp/legion-e2e-pack/pi-envoy/sjawhar-pi-envoy-18.14.1.tgz")
			},
		},
		{
			name: "version-install", shape: "a Spawn that installs a pair by exact version: the agent's argv is wrapped in the start script",
			spec: func(t *testing.T) runtime.SpawnSpec {
				spec := workerSpec(t)
				spec.Plugins = testPlugins()
				return spec
			},
			check: func(t *testing.T, start shimwire.LauncherStart) {
				checkInstallingStart(t, start, runtime.PiLegionPackage+"@"+testPlugins().PiLegion, runtime.PiEnvoyPackage+"@"+testPlugins().PiEnvoy)
			},
		},
		{
			name: "resume", shape: "a Resume of the session the claim recorded, generation 2: the agent's argv carries --resume",
			spec: func(t *testing.T) runtime.SpawnSpec {
				spec := workerSpec(t)
				spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
				return spec
			},
			// The runtime renders the resume as `--resume <id>` where the launch resumes by the
			// session's id and as `--resume=<file>` where it resumes by the recorded file
			// (agentArgv); either is the Resume's word.
			check: func(t *testing.T, start shimwire.LauncherStart) {
				agent := agentOfStart(t, start)
				resumes := slices.IndexFunc(agent, func(word string) bool {
					return word == "--resume" || word == "--resume="+resumeSession
				})
				if resumes < 0 {
					t.Errorf("the Resume's agent argv is %q, want --resume", agent)
				}
				if !slices.Contains(agent, "--resume-in-cwd") {
					t.Errorf("the Resume's agent argv is %q, want --resume-in-cwd", agent)
				}
				if start.Generation != 2 || start.ResumeFile != resumeSession {
					t.Errorf("the Resume starts generation %d resuming %q, want generation 2 resuming %s", start.Generation, start.ResumeFile, resumeSession)
				}
			},
		},
	}
}

// agentOfStart is the agent's command in start: every word of its argv after the shim's `--`.
func agentOfStart(t *testing.T, start shimwire.LauncherStart) []string {
	t.Helper()
	at := slices.Index(start.Argv, "--")
	if at < 0 || at+1 >= len(start.Argv) {
		t.Fatalf("the start command's argv %q carries no agent after --", start.Argv)
	}
	return start.Argv[at+1:]
}

// checkInstallingStart holds start to an installing launch's shape: `/bin/sh -c <script>
// legion-start 0 <agent argv…>`, whose script hands bun both sources and whose agent argv names the
// two installed roots under the generation's directory of the role's state home.
func checkInstallingStart(t *testing.T, start shimwire.LauncherStart, legion, envoy string) {
	t.Helper()
	agent := agentOfStart(t, start)
	if len(agent) < 5 || agent[0] != "/bin/sh" || agent[1] != "-c" || agent[3] != startName || agent[4] != "0" {
		t.Fatalf("the installing launch's agent argv is %q, want /bin/sh -c <script> %s 0 <agent argv…>", agent, startName)
	}
	for _, source := range []string{legion, envoy} {
		if !strings.Contains(agent[2], source) {
			t.Errorf("the install script names no %s:\n%s", source, agent[2])
		}
	}
	installedEnvoy, installedLegion := pluginRoots(pluginGenDir(roleStateHome(claim.Agent(claim.RoleTester)), start.Generation))
	if !slices.Contains(agent[5:], installedEnvoy) || !slices.Contains(agent[5:], installedLegion) {
		t.Errorf("the wrapped agent argv %q names no installed root (%s, %s)", agent[5:], installedEnvoy, installedLegion)
	}
}

// credentialFlag is whether word is a flag, with no value joined to it, whose name names a
// credential (testlaunch.CredentialName): the argument after it is its value.
func credentialFlag(word string) bool {
	return strings.HasPrefix(word, "-") && !strings.Contains(word, "=") && testlaunch.CredentialName(word)
}

// redactFrameValue is value, or testlaunch.Redacted where it is no absolute path: a frame keeps the
// path of a credential's file, which the launch adapter rewrites, and drops a value that could be
// the credential itself.
func redactFrameValue(value string) string {
	if strings.HasPrefix(value, "/") {
		return value
	}
	return testlaunch.Redacted
}

// redactFrame is start's argv and environment with launchAdapterRedaction applied.
func redactFrame(start shimwire.LauncherStart) testlaunch.Command {
	argv := slices.Clone(start.Argv)
	for i := 1; i < len(argv); i++ {
		if credentialFlag(start.Argv[i-1]) {
			argv[i] = redactFrameValue(argv[i])
		} else if flag, value, joined := strings.Cut(argv[i], "="); joined && credentialFlag(flag) {
			argv[i] = flag + "=" + redactFrameValue(value)
		}
	}
	env := slices.Clone(start.Env)
	for i, entry := range env {
		if name, value, _ := strings.Cut(entry, "="); testlaunch.CredentialName(name) {
			env[i] = name + "=" + redactFrameValue(value)
		}
	}
	return testlaunch.Command{Argv: argv, Env: env}
}

// The four start commands the launch adapter rewrites, rendered by launcherCommand over the
// package's test runtime (goldenOptions) and held each to the shape it is named for. With
// LEGION_TEST_LAUNCH_ADAPTER_FRAMES naming a directory and LEGION_TEST_LAUNCH_ADAPTER_HEAD the commit
// the code ran at, it writes each as `<name>.json` there, the fixtures of
// packages/daemon/internal/daemon/launch_adapter_test.go, each with a header that names this
// capture's command and that commit. A run that names no directory compares each committed frame's
// argv and environment with the current render and writes nothing. The header's commit records the
// capture, not the current render, so it is no part of that comparison.
func TestCaptureLaunchAdapterFrames(t *testing.T) {
	t.Parallel()
	out, head := os.Getenv(launchAdapterFramesVariable), os.Getenv(launchAdapterHeadVariable)
	if out != "" && !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(head) {
		t.Fatalf("%s names %s, and %s is %q, want the full commit id of the code that renders the frames", launchAdapterFramesVariable, out, launchAdapterHeadVariable, head)
	}
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	for _, shape := range launchAdapterShapes() {
		t.Run(shape.name, func(t *testing.T) {
			start := launcherCommand(launchOf(t, r, shape.spec(t)), r)
			if len(start.Argv) < 2 || start.Argv[0] != r.tools.Legion || start.Argv[1] != "worker-shim" {
				t.Fatalf("the start command's argv is %q, want %s worker-shim …", start.Argv, r.tools.Legion)
			}
			shape.check(t, start)
			frame := testlaunch.Frame{
				Header:  testlaunch.FrameHeader{Shape: shape.shape, Capture: launchAdapterCapture, Head: head, Redacted: launchAdapterRedaction},
				Command: redactFrame(start),
			}
			// Written as checkGolden writes a golden: indented, and with `&`, `<` and `>` as
			// themselves, so the frame reads as the command it is.
			var encoded bytes.Buffer
			encoder := json.NewEncoder(&encoded)
			encoder.SetEscapeHTML(false)
			encoder.SetIndent("", "  ")
			if err := encoder.Encode(frame); err != nil {
				t.Fatal(err)
			}
			t.Logf("%s:\n%s", shape.name, encoded.Bytes())
			if out == "" {
				path := filepath.Join("..", "..", "daemon", "testdata", "launch-adapter", shape.name+".json")
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				decoder := json.NewDecoder(bytes.NewReader(raw))
				decoder.DisallowUnknownFields()
				var committed testlaunch.Frame
				if err := decoder.Decode(&committed); err != nil {
					t.Fatalf("decode %s: %v", path, err)
				}
				for _, field := range []struct {
					name                string
					committed, rendered []string
				}{
					{"argv", committed.Argv, frame.Argv},
					{"env", committed.Env, frame.Env},
				} {
					for i := range max(len(field.committed), len(field.rendered)) {
						switch {
						case i >= len(field.committed):
							t.Fatalf("%s: %s[%d] is absent in the committed frame, current render is %q", shape.name, field.name, i, field.rendered[i])
						case i >= len(field.rendered):
							t.Fatalf("%s: %s[%d] in the committed frame is %q, current render ends here", shape.name, field.name, i, field.committed[i])
						case field.committed[i] != field.rendered[i]:
							t.Fatalf("%s: %s[%d] in the committed frame is %q, current render is %q", shape.name, field.name, i, field.committed[i], field.rendered[i])
						}
					}
				}
				return
			}
			if t.Failed() {
				return
			}
			if err := os.MkdirAll(out, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(out, shape.name+".json"), encoded.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
		})
	}
}
