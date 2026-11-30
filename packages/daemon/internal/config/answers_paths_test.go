package config

import (
	"os"
	"path/filepath"
	"testing"
)

// A legion.yaml named by a relative path, as `legion config check --config legion.yaml` names it,
// still settles routes_file and each api_key_file as absolute paths, made so against the working
// directory as the process reads it: Oh My Pi reads an answer's key in an empty directory of the
// answer engine's own, where a relative path names no file. Load and LoadForValidation alike.
//
// Not parallel: it changes the whole process's working directory (t.Chdir).
func TestAnswersPathsAreAbsoluteWhenLegionYamlIsNamedRelatively(t *testing.T) {
	t.Chdir(t.TempDir())
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("legion.yaml", []byte(minimalFile+answersBlock(anthropicByFile, opusPrice, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	writeRoutesFile(t, "models.yml", routesYAML)
	if err := os.Mkdir("keys", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("keys", "anthropic"), []byte("sk-fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for name, load := range map[string]func(string, func(string) string) (Config, error){"Load": Load, "LoadForValidation": LoadForValidation} {
		cfg, err := load("legion.yaml", noEnv)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if cfg.Answers == nil {
			t.Fatalf("%s: Answers = nil, want the block settled", name)
		}
		for _, path := range []struct{ field, got, want string }{
			{"Answers.RoutesFile", cfg.Answers.RoutesFile, filepath.Join(wd, "models.yml")},
			{"the anthropic provider's Credential.File", cfg.Answers.Providers[AnswerAnthropic].Credential.File, filepath.Join(wd, "keys", "anthropic")},
		} {
			if !filepath.IsAbs(path.got) || path.got != path.want {
				t.Errorf("%s: %s = %q, want the absolute path %q", name, path.field, path.got, path.want)
			}
		}
	}
}

// The two DSN files settle as absolute paths too where legion.yaml is named by a relative path,
// made so against the working directory as the process reads it: answers.conversation_store's
// dsn_file under runtime.kubernetes.session_store postgres, and runtime.tmux.session_dsn_file,
// which is also the conversation store's under runtime.tmux.session_store postgres. tmux.New
// refuses a relative session_dsn_file. Load and LoadForValidation alike.
//
// Not parallel: it changes the whole process's working directory (t.Chdir).
func TestAnswersAndTmuxDSNFilesAreAbsoluteWhenLegionYamlIsNamedRelatively(t *testing.T) {
	t.Chdir(t.TempDir())
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	writeRoutesFile(t, "models.yml", routesYAML)
	// Load resolves the GitHub Apps' keys, which kubernetesFile's commands refuse, so the
	// Kubernetes file here carries the keys themselves, as minimalFile does.
	kubernetes := kubernetesWith(
		"  implement: { app_id: \"1\", private_key_command: \"exit 1\" }\n  review: { app_id: \"2\", private_key_command: \"exit 1\" }\n",
		"  implement: { app_id: \"1\", private_key: implement-test-key }\n  review: { app_id: \"2\", private_key: review-test-key }\n")

	for _, tc := range []struct {
		name, body string
		// fields are the settled paths cfg names the file by, each to be the relative name
		// dsnFile under the working directory.
		fields  func(cfg Config) map[string]string
		dsnFile string
	}{
		{
			name: "kubernetes postgres, a relative dsn_file",
			body: kubernetes + answersBlock(anthropicByFile, opusPrice, daemonDSNFile),
			fields: func(cfg Config) map[string]string {
				return map[string]string{"Answers.ConversationStore.DSNFile": cfg.Answers.ConversationStore.DSNFile}
			},
			dsnFile: "conversations-dsn",
		},
		{
			name: "tmux postgres, a relative session_dsn_file",
			body: minimalFile + tmuxPostgresStore + answersBlock(anthropicByFile, opusPrice, ""),
			fields: func(cfg Config) map[string]string {
				return map[string]string{
					"Runtime.Tmux.SessionDSNFile":       cfg.Runtime.Tmux.SessionDSN(),
					"Answers.ConversationStore.DSNFile": cfg.Answers.ConversationStore.DSNFile,
				}
			},
			dsnFile: "session-dsn",
		},
	} {
		if err := os.WriteFile("legion.yaml", []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(wd, tc.dsnFile)
		for name, load := range map[string]func(string, func(string) string) (Config, error){"Load": Load, "LoadForValidation": LoadForValidation} {
			cfg, err := load("legion.yaml", noEnv)
			if err != nil {
				t.Fatalf("%s, %s: %v", tc.name, name, err)
			}
			if cfg.Answers == nil {
				t.Fatalf("%s, %s: Answers = nil, want the block settled", tc.name, name)
			}
			for field, got := range tc.fields(cfg) {
				if !filepath.IsAbs(got) || got != want {
					t.Errorf("%s, %s: %s = %q, want the absolute path %q", tc.name, name, field, got, want)
				}
			}
		}
	}
}
