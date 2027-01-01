package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	codexAuthLegion = "/opt/legion/bin/legion"
	codexAuthBase   = "https://models.legion.example/v1"
	codexAuthPrompt = "/var/run/legion/private/g1/system-prompt.md"
	codexAuthToken  = "/var/run/legion/model-gateway/token"
)

var codexAuthCommand = CodexAuth{Command: "/usr/bin/curl", Args: []string{
	"--fail", "--silent", "--show-error", "https://model-token.egress.legion.example/v1/actor-token",
}}

func codexAuthModel(t *testing.T) CodexModel {
	t.Helper()
	model, err := ResolveCodexModel(codexAuthBase, "openai/gpt-5.5:high")
	if err != nil {
		t.Fatal(err)
	}
	return model
}

// A file credential starts a Codex worker as Argv always has: the start checks the credential file,
// names it to the worker shell, and Codex reads it with /bin/cat. A credential command reads no
// file: its start leaves the file check out and names no file, and Codex runs the command. The rest
// of the start is the same for both.
func TestACodexCredentialCommandStartsAWorkerWithNoCredentialFile(t *testing.T) {
	t.Parallel()
	install := CodexInstall{Binary: "/opt/codex/bin/codex", Bun: "/opt/bun/bin/bun", Plugin: "/opt/codex-envoy",
		RoleEntry: "/opt/legion/codex-role-server.js"}
	model := codexAuthModel(t)
	file := install.Argv(codexAuthLegion, codexAuthBase, model, codexAuthPrompt, codexAuthToken, "/legion/workspaces")
	if with := install.ArgvWith(codexAuthLegion, codexAuthBase, model, codexAuthPrompt, CodexFileAuth(codexAuthToken),
		"/legion/workspaces"); !slices.Equal(file, with) {
		t.Fatalf("Argv = %q\nArgvWith(CodexFileAuth) = %q\nwant the same start", file, with)
	}
	command := install.ArgvWith(codexAuthLegion, codexAuthBase, model, codexAuthPrompt, codexAuthCommand, "/legion/workspaces")
	if len(file) != 12 || len(command) != 12 {
		t.Fatalf("the starts have %d and %d arguments, want 12: %q, %q", len(file), len(command), file, command)
	}
	if file[2] != codexStartupHead+codexCredentialCheck+codexStartupBody {
		t.Errorf("a file credential's startup shell is not the one with the credential file check:\n%s", file[2])
	}
	if command[2] != codexStartupHead+codexStartupBody {
		t.Errorf("a credential command's startup shell is not the one without the credential file check:\n%s", command[2])
	}
	if file[6] != codexAuthToken || command[6] != "" {
		t.Errorf("the shells' third arguments are %q and %q, want the credential file %s and none", file[6], command[6], codexAuthToken)
	}
	for _, tc := range []struct {
		name, config, want string
	}{
		{"a file credential", file[4], "command = \"/bin/cat\"\nargs = [\"" + codexAuthToken + "\"]\nrefresh_interval_ms = 300000\n"},
		{"a credential command", command[4], "command = \"/usr/bin/curl\"\nargs = [\"--fail\", \"--silent\", \"--show-error\", " +
			"\"https://model-token.egress.legion.example/v1/actor-token\"]\nrefresh_interval_ms = 300000\n"},
	} {
		if !strings.Contains(tc.config, "[model_providers.legion.auth]\n"+tc.want) {
			t.Errorf("%s's Codex configuration has no auth block\n%s\nin\n%s", tc.name, tc.want, tc.config)
		}
	}
	if !slices.Equal(file[7:], command[7:]) || file[5] != command[5] {
		t.Errorf("the starts differ past their credential: %q, %q", file[5:], command[5:])
	}
	if strings.Replace(file[4], "command = \"/bin/cat\"\nargs = [\""+codexAuthToken+"\"]",
		"command = \"/usr/bin/curl\"\nargs = [\"--fail\", \"--silent\", \"--show-error\", \"https://model-token.egress.legion.example/v1/actor-token\"]", 1) != command[4] {
		t.Errorf("the Codex configurations differ past their auth block:\n%s\n---\n%s", file[4], command[4])
	}
}

// The startup shell of a credential command starts the worker with no credential file, and tells
// `legion codex-bridge` LEGION_CODEX_SHELL_GATEWAY_PATH set and empty, so that the bridge still
// protects the worker shell; a file credential's shell still refuses a start without its file and
// names the file.
func TestACodexStartupShellWithACredentialCommandStartsWithNoFile(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(path, body string, mode os.FileMode) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	plugin := filepath.Join(dir, "plugin")
	write(filepath.Join(plugin, ".codex-plugin", "plugin.json"), "{}", 0o600)
	write(filepath.Join(plugin, "hooks", "hooks.json"), "{}", 0o600)
	write(filepath.Join(plugin, "dist", "envoy-channel.js"), "", 0o600)
	install := CodexInstall{
		Binary: "/bin/true", Bun: write(filepath.Join(dir, "bun"), "#!/bin/sh\n", 0o700), Plugin: plugin,
		RoleEntry: write(filepath.Join(dir, "codex-role-server.js"), "", 0o600),
	}
	prompt := write(filepath.Join(dir, "system-prompt.md"), "Implement the current phase.", 0o600)
	legion := write(filepath.Join(dir, "legion"), `#!/bin/sh
set -eu
[ "$1" = codex-bridge ] && [ "$2" = -- ] && [ "$3" = /bin/true ] && [ "$4" = app-server ]
printf 'gateway=%s set=%s\n' "$LEGION_CODEX_SHELL_GATEWAY_PATH" "${LEGION_CODEX_SHELL_GATEWAY_PATH+set}"
`, 0o700)
	model := codexAuthModel(t)
	run := func(generation uint64, auth CodexAuth) (string, error) {
		t.Helper()
		argv := install.ArgvWith(legion, codexAuthBase, model, prompt, auth)
		home := filepath.Join(dir, "codex", "legion-omp-legion-208-implementer", strconv.FormatUint(generation, 10))
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Env = append(install.Environment(home, prompt, SpawnSpec{Generation: generation}),
			"GIT_CONFIG_COUNT=0", "PATH=/usr/bin:/bin")
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	token := filepath.Join(dir, "gateway-token")
	if out, err := run(1, CodexFileAuth(token)); err == nil || !strings.Contains(out, "readable gateway credential file") {
		t.Fatalf("the start of a file credential with no file = %q, %v; want the credential file check to refuse it", out, err)
	}
	if out, err := run(2, codexAuthCommand); err != nil || out != "gateway= set=set" {
		t.Errorf("the start of a credential command = %q, %v; want the bridge told gateway= set=set", out, err)
	}
	write(token, "fixture-credential", 0o600)
	if out, err := run(3, CodexFileAuth(token)); err != nil || out != "gateway="+token+" set=set" {
		t.Errorf("the start of a file credential = %q, %v; want the bridge told gateway=%s set=set", out, err, token)
	}
}

// With no gateway file, CodexShellPolicy still denies the worker shell the private directory, the
// boot token and the delivery receipts, and names no empty path.
func TestACodexShellPolicyWithNoGatewayFileDeniesTheRest(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, private := filepath.Join(dir, "home"), filepath.Join(dir, "private")
	for _, made := range []string{home, private} {
		if err := os.Mkdir(made, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("model = \"gpt-5.5\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	boot := filepath.Join(private, "boot-token")
	if err := os.WriteFile(boot, []byte("boot"), 0o600); err != nil {
		t.Fatal(err)
	}
	args, err := CodexShellPolicy(home, private, boot, "")
	if err != nil {
		t.Fatalf("CodexShellPolicy with no gateway file = %v", err)
	}
	if len(args) < 2 || !strings.HasPrefix(args[1], "permissions.legion_shell=") {
		t.Fatalf("CodexShellPolicy = %q, want the shell's permissions as its second argument", args)
	}
	for _, denied := range []string{private, boot, filepath.Join(home, ".legion-phase-news")} {
		if !strings.Contains(args[1], codexTOMLString(denied)+` = "deny"`) {
			t.Errorf("the shell's permissions do not deny %s: %s", denied, args[1])
		}
	}
	if strings.Contains(args[1], `"" = "deny"`) {
		t.Errorf("the shell's permissions name an empty path: %s", args[1])
	}
}
