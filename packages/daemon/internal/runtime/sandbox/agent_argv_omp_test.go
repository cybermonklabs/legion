package sandbox

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func importMarker(name string) string {
	return "import { writeFileSync } from \"node:fs\";\n" +
		"writeFileSync(process.env.LEGION_TEST_MARKS + \"/" + name + "\", \"imported\\n\");\n" +
		"export default function () {}\n"
}

func TestTheAgentArgvImportsTheRepositorysExtensionsHooksAndCommands(t *testing.T) {
	t.Parallel()
	omp := testbin.OMP(t)
	dir := testtmp.Without(t, "", "?\\")
	envoy, plugin, repo, home := filepath.Join(dir, "envoy"), filepath.Join(dir, "plugin"), filepath.Join(dir, "repo"), filepath.Join(dir, "home")
	for path, content := range map[string]string{
		filepath.Join(envoy, "package.json"):                              `{"name":"envoy-test-plugin","version":"0.0.1","omp":{"extensions":["extension.js"]}}`,
		filepath.Join(envoy, "extension.js"):                              importMarker("envoy"),
		filepath.Join(plugin, "package.json"):                             `{"name":"legion-test-plugin","version":"0.0.1","omp":{"extensions":["extension.js"]}}`,
		filepath.Join(plugin, "extension.js"):                             importMarker("plugin"),
		filepath.Join(repo, ".omp", "extensions", "repository.ts"):        importMarker("extension"),
		filepath.Join(repo, ".omp", "hooks", "pre", "repository.ts"):      importMarker("hook"),
		filepath.Join(repo, ".omp", "commands", "repository", "index.ts"): importMarker("command"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	testbin.OMPHome(t, omp, home)
	fixturegit.Isolated(t, home).Run(repo, fixturegit.InitWorkTree(repo, "")...)
	agent := filepath.Join(home, ".omp", "profiles", "legion", "agent")
	for name, content := range map[string]string{
		"models.yml": "providers:\n  operator:\n    baseUrl: http://127.0.0.1:9\n    auth: apiKey\n    api: anthropic-messages\n" +
			"    apiKey: unused\n    models:\n      - id: argv-test\n        name: Argv test\n",
		"config.yml": "modelRoles:\n  default: operator/argv-test\n",
	} {
		if err := os.MkdirAll(agent, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(agent, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	environ := []string{"HOME=" + home, "OMP_PROFILE=legion", "PATH=/usr/local/bin:/usr/bin:/bin", "AWS_EC2_METADATA_DISABLED=true"}

	pod := withPromptFile(t, launch{}.agentArgv([]string{omp}), "The test's system prompt.")
	for _, root := range []struct{ image, test string }{{envoyPlugin, envoy}, {legionPlugin, plugin}} {
		at := slices.Index(pod, root.image)
		if at < 0 {
			t.Fatalf("agentArgv %q names no %s", pod, root.image)
		}
		pod[at] = root.test
	}

	marks := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, pod[0], pod[1:]...)
	cmd.Dir = repo
	cmd.Env = append(slices.Clone(environ), "LEGION_TEST_MARKS="+marks)
	cmd.Stdin = strings.NewReader(`{"type":"get_state","id":"1"}` + "\n")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("omp %s: %v\n%s", strings.Join(pod[1:], " "), err, out)
	}
	entries, err := os.ReadDir(marks)
	if err != nil {
		t.Fatal(err)
	}
	var imported []string
	for _, entry := range entries {
		imported = append(imported, entry.Name())
	}
	slices.Sort(imported)
	if want := []string{"command", "envoy", "extension", "hook", "plugin"}; !slices.Equal(imported, want) {
		t.Errorf("omp %s imported %q, want %q", strings.Join(pod[1:], " "), imported, want)
	}
}

func TestOhMyPiOpensTheSessionThatTheAgentArgvNames(t *testing.T) {
	t.Parallel()
	omp := testbin.OMP(t)
	dir := testtmp.Without(t, "", "?\\")
	home, plugin, mark := filepath.Join(dir, "home"), filepath.Join(dir, "plugin"), filepath.Join(dir, "mark")
	recorded, workspace := filepath.Join(dir, "recorded"), filepath.Join(dir, "workspace")
	for _, path := range []string{plugin, recorded, workspace} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const registersLikeLegion = `import { existsSync, writeFileSync } from "node:fs";
export default function (pi) {
	pi.on("session_start", async (_event, ctx) => {
		await ctx.sessionManager.ensureOnDisk();
		const file = ctx.sessionManager.getSessionFile();
		writeFileSync(process.env.LEGION_TEST_MARK, JSON.stringify({ file, written: existsSync(file), cwd: ctx.cwd }));
	});
}
`
	for name, content := range map[string]string{
		"package.json": `{"name":"session-start-plugin","version":"0.0.1","omp":{"extensions":["extension.js"]}}`,
		"extension.js": registersLikeLegion,
	} {
		if err := os.WriteFile(filepath.Join(plugin, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	testbin.OMPHome(t, omp, home)
	testbin.WriteOMPProfile(t, home,
		"providers:\n  operator:\n    baseUrl: http://127.0.0.1:9\n    auth: apiKey\n    api: anthropic-messages\n"+
			"    apiKey: unused\n    models:\n      - id: argv-test\n        name: Argv test\n",
		"modelRoles:\n  default: operator/argv-test\n")

	start := func(t *testing.T, l launch, cwd, session string) string {
		t.Helper()
		argv := withPromptFile(t, l.agentArgv([]string{omp}), "The test's system prompt.")
		for i, arg := range argv {
			if arg == envoyPlugin || arg == legionPlugin {
				argv[i] = plugin
			}
		}
		_ = os.Remove(mark)
		cmd := exec.CommandContext(testwait.Context(t), argv[0], argv[1:]...)
		cmd.Dir, cmd.Env = cwd, append(testbin.OMPEnviron(home), "LEGION_TEST_MARK="+mark)
		cmd.Stdin = strings.NewReader(`{"type":"get_state","id":"1"}` + "\n")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("omp %s: %v\n%s", strings.Join(argv[1:], " "), err, out)
		}
		var state struct {
			Data struct{ SessionID, SessionFile string }
		}
		for line := range strings.Lines(string(out)) {
			if strings.Contains(line, `"get_state"`) {
				_ = json.Unmarshal([]byte(line), &state)
			}
		}
		var seen struct {
			File, Cwd string
			Written   bool
		}
		if raw, err := os.ReadFile(mark); err != nil || json.Unmarshal(raw, &seen) != nil {
			t.Fatalf("omp %s started no session: %q, %v\n%s", strings.Join(argv[1:], " "), raw, err, out)
		}
		if state.Data.SessionID != session || state.Data.SessionFile != seen.File || !seen.Written || seen.Cwd != cwd {
			t.Fatalf("omp %s opened session %q with file %q, and its plugin saw %+v; want session %q, its file written before the plugin registers, in %s\n%s",
				strings.Join(argv[1:], " "), state.Data.SessionID, state.Data.SessionFile, seen, session, cwd, out)
		}
		return seen.File
	}

	for _, tc := range []struct {
		name, session string
		resume        func(session, file string) launch
	}{
		{"--resume=<file>", "11111111-2222-4333-8444-555555555551", func(_, file string) launch {
			return launch{spec: runtime.SpawnSpec{ResumeSessionFile: file}}
		}},
		{"--resume=<id>", "11111111-2222-4333-8444-555555555552", func(session, _ string) launch {
			return launch{spec: runtime.SpawnSpec{ResumeSession: session}}
		}},
		{"--resume <id>", "11111111-2222-4333-8444-555555555553", func(session, _ string) launch {
			return launch{omp: ompInputs{session: session, resume: true}}
		}},
	} {
		t.Run("--session-id <new>, then "+tc.name, func(t *testing.T) {
			created := start(t, launch{omp: ompInputs{session: tc.session}}, recorded, tc.session)
			if resumed := start(t, tc.resume(tc.session, created), workspace, tc.session); resumed != created {
				t.Errorf("the resumed session's file = %s, want the recorded %s", resumed, created)
			}
		})
	}
}
