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
