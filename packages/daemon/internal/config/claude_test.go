package config

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
)

const claudeKeyLine = "claude_api_key_command: cat /var/run/model-key/key\n"

func TestClaudeAPIKeyCommandTakesACommand(t *testing.T) {
	for _, command := range []string{
		"cat /var/run/model-key/key",
		`gcloud auth print-identity-token --impersonate-service-account="$ACCOUNT" --audiences=example --include-email`,
		"print-gateway-key",
		"/tmp/run-0123456789abcdef/claude-key-command",
	} {
		cfg, err := Load(writeConfigFile(t, minimalFile+"claude_api_key_command: "+strconv.Quote(command)+"\n"), noEnv)
		if err != nil || cfg.ClaudeAPIKeyCommand != command {
			t.Errorf("Load of the command %q = %q, %v; want it as written", command, cfg.ClaudeAPIKeyCommand, err)
		}
	}
}

func TestClaudeAPIKeyCommandRefusesACredential(t *testing.T) {
	const want = "claude_api_key_command must be the command that prints the credential, never the credential itself: " +
		"write a command such as cat /path/to/key, or a program's absolute path, or name the key in provider_keys"
	for _, token := range fakeTokens() {
		t.Run(token.shape, func(t *testing.T) {
			_, err := Load(writeConfigFile(t, minimalFile+"claude_api_key_command: "+strconv.Quote(token.text)+"\n"), noEnv)
			if err == nil || err.Error() != want {
				t.Fatalf("Load = %v, want %q", err, want)
			}
			holdsNoPiece(t, err, token.text)
		})
	}
	if _, err := Load(writeConfigFile(t, minimalFile+"claude_api_key_command: ANTHROPIC_API_KEY\n"), noEnv); err == nil || err.Error() != want {
		t.Errorf("Load of a variable's name = %v, want %q", err, want)
	}
	for _, tc := range []struct{ name, value, want string }{
		{"blank", `"  "`, "claude_api_key_command must not be empty"},
		{"an argv", "[cat, /var/run/model-key/key]", "claude_api_key_command must be a string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Load(writeConfigFile(t, minimalFile+"claude_api_key_command: "+tc.value+"\n"), noEnv); err == nil || err.Error() != tc.want {
				t.Errorf("Load = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestARoleOnClaudeNeedsACredentialSource(t *testing.T) {
	const onClaude = "worker_backends: {tester: claude, implementer: claude}\n"
	const want = "worker_backends.implementer, worker_backends.tester: Claude Code has no credential: " +
		"set claude_api_key_command to the command that prints one, or name ANTHROPIC_API_KEY in provider_keys"
	for _, tc := range []struct{ name, body, want string }{
		{"neither source", onClaude, want},
		{"another provider's key", onClaude + "provider_keys: {GEMINI_API_KEY: GEMINI_API_KEY_TESTS}\n", want},
		{"the key command", onClaude + claudeKeyLine, ""},
		{"the provider key", onClaude + "provider_keys: {ANTHROPIC_API_KEY: ANTHROPIC_API_KEY_TESTS}\n", ""},
		{"no role on claude", "worker_backends: {tester: omp}\n", ""},
	} {
		for runtime, load := range map[string]func() error{
			"tmux": func() error { _, err := Load(writeConfigFile(t, minimalFile+tc.body), noEnv); return err },
			"kubernetes": func() error {
				_, err := LoadForValidation(writeConfigFile(t, kubernetesFile+tc.body), noEnv)
				return err
			},
		} {
			t.Run(tc.name+"/"+runtime, func(t *testing.T) {
				if err := load(); (err == nil) != (tc.want == "") || err != nil && err.Error() != tc.want {
					t.Errorf("load = %v, want %q", err, tc.want)
				}
			})
		}
	}
}

func TestClaudeSettingsCarryTheCommandAndItsInterval(t *testing.T) {
	withCommand, err := Load(writeConfigFile(t, minimalFile+claudeKeyLine), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	want := claudelaunch.Settings{APIKeyCommand: strings.TrimPrefix(strings.TrimSpace(claudeKeyLine), "claude_api_key_command: "), APIKeyHelperTTL: 5 * time.Minute}
	if got := withCommand.ClaudeSettings(); got != want {
		t.Errorf("ClaudeSettings = %+v, want %+v", got, want)
	}
	without, err := Load(writeConfigFile(t, minimalFile), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if got := without.ClaudeSettings(); got != (claudelaunch.Settings{}) {
		t.Errorf("ClaudeSettings with no command = %+v, want none", got)
	}
}
