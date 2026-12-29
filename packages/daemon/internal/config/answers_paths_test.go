package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func relativeConfigFixture(t *testing.T) (dir, name string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(cwd, dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, filepath.Join(rel, "legion.yaml")
}

func TestAnswersPathsAreAbsoluteWhenLegionYamlIsNamedRelatively(t *testing.T) {
	t.Parallel()
	dir, file := relativeConfigFixture(t)
	if err := os.WriteFile(file, []byte(minimalFile+answersBlock(anthropicByFile, opusPrice, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	writeRoutesFile(t, filepath.Join(dir, "models.yml"), routesYAML)
	if err := os.Mkdir(filepath.Join(dir, "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "keys", "anthropic"), []byte("sk-fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for name, load := range map[string]func(string, func(string) string) (Config, error){"Load": Load, "LoadForValidation": LoadForValidation} {
		cfg, err := load(file, noEnv)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if cfg.Answers == nil {
			t.Fatalf("%s: Answers = nil, want the block settled", name)
		}
		for _, path := range []struct{ field, got, want string }{
			{"Answers.RoutesFile", cfg.Answers.RoutesFile, filepath.Join(dir, "models.yml")},
			{"the anthropic provider's Credential.File", cfg.Answers.Providers[AnswerAnthropic].Credential.File, filepath.Join(dir, "keys", "anthropic")},
		} {
			if !filepath.IsAbs(path.got) || path.got != path.want {
				t.Errorf("%s: %s = %q, want the absolute path %q", name, path.field, path.got, path.want)
			}
		}
	}
}

func TestAnswersAndTmuxDSNFilesAreAbsoluteWhenLegionYamlIsNamedRelatively(t *testing.T) {
	t.Parallel()
	dir, file := relativeConfigFixture(t)
	writeRoutesFile(t, filepath.Join(dir, "models.yml"), routesYAML)
	kubernetes := kubernetesWith(
		"  implement: { app_id: \"1\", private_key_command: \"exit 1\" }\n  review: { app_id: \"2\", private_key_command: \"exit 1\" }\n",
		"  implement: { app_id: \"1\", private_key: implement-test-key }\n  review: { app_id: \"2\", private_key: review-test-key }\n")

	for _, tc := range []struct {
		name, body string
		fields     func(cfg Config) map[string]string
		dsnFile    string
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
		if err := os.WriteFile(file, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(dir, tc.dsnFile)
		for name, load := range map[string]func(string, func(string) string) (Config, error){"Load": Load, "LoadForValidation": LoadForValidation} {
			cfg, err := load(file, noEnv)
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

func TestTmuxOverlaysAreAbsoluteWhenLegionYamlIsNamedRelatively(t *testing.T) {
	t.Parallel()
	dir, file := relativeConfigFixture(t)
	body := minimalFile + `runtime:
  tmux:
    pi_config_files: [overlay.yml, /etc/legion-operator/project.yml, overlay.yml]
`
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(dir, "overlay.yml"), "/etc/legion-operator/project.yml"}
	for name, load := range map[string]func(string, func(string) string) (Config, error){"Load": Load, "LoadForValidation": LoadForValidation} {
		cfg, err := load(file, noEnv)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if cfg.Runtime.Tmux == nil || !slices.Equal(cfg.Runtime.Tmux.PiConfigFiles, want) {
			t.Errorf("%s: Runtime.Tmux = %+v, want PiConfigFiles %q", name, cfg.Runtime.Tmux, want)
		}
	}
}

func TestTmuxOverlayRefusedWhereTheWorkingDirectoryHoldsAColon(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a:b")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	body := minimalFile + `runtime:
  tmux:
    pi_config_files: [overlay.yml]
`
	if err := os.WriteFile("legion.yaml", []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	const want = "runtime.tmux.pi_config_files entry 1, resolved against the directory of legion.yaml (and the working directory where legion.yaml is named by a relative path), holds `:`, which separates the overlays PI_CONFIG_FILES names"
	for name, load := range map[string]func(string, func(string) string) (Config, error){"Load": Load, "LoadForValidation": LoadForValidation} {
		if _, err := load("legion.yaml", noEnv); err == nil || err.Error() != want {
			t.Errorf("%s = %v, want %q", name, err, want)
		}
	}
}
