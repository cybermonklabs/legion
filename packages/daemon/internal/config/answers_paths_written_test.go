package config

import (
	"os"
	"path/filepath"
	"testing"
)

// An absolute routes_file and an absolute api_key_file are kept as written (R4 of INFRA-6164's
// spec: "an absolute path as written"), not cleaned: a path such as <dir>/link/../models.yml,
// where link is a symbolic link, names the file the kernel finds through the link's target, and
// filepath.Clean, which filepath.Abs applies, drops "link/.." and names <dir>/models.yml, another
// file. Here the file the kernel reads at the written path names the gateway provider, and the
// file the cleaned path names does not, so a cleaned path refuses the block; the written path loads
// it, and Answers keeps both paths as written.
func TestAnswersKeepsAnAbsolutePathAsWrittenThroughASymbolicLink(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.MkdirAll(filepath.Join(real, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeRoutesFile(t, filepath.Join(real, "models.yml"), routesYAML)
	if err := os.WriteFile(filepath.Join(real, "gateway-key"), []byte("sk-fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	links := filepath.Join(root, "links")
	if err := os.Mkdir(links, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(real, "sub"), filepath.Join(links, "link")); err != nil {
		t.Fatal(err)
	}
	// The file the cleaned path names: a routes file with no gateway provider.
	writeRoutesFile(t, filepath.Join(links, "models.yml"), "providers:\n  anthropic: {baseUrl: https://gateway.internal.example/anthropic}\n")
	routes := links + "/link/../models.yml"
	key := links + "/link/../gateway-key"
	body := minimalFile + "answers:\n  routes_file: " + routes + "\n  providers:\n" +
		"    gateway: {base_url: https://gateway.internal.example/v1, api_key_file: " + key + "}\n" +
		"  prices:\n" + kimiPrice
	for name, load := range map[string]func(string, func(string) string) (Config, error){"Load": Load, "LoadForValidation": LoadForValidation} {
		cfg, err := load(writeConfigFile(t, body), noEnv)
		if err != nil {
			t.Fatalf("%s: %v; want the block loaded from the routes file the written path names", name, err)
		}
		if cfg.Answers == nil {
			t.Fatalf("%s: Answers = nil, want the block settled", name)
		}
		if cfg.Answers.RoutesFile != routes {
			t.Errorf("%s: RoutesFile = %q, want %q as written", name, cfg.Answers.RoutesFile, routes)
		}
		if got := cfg.Answers.Providers["gateway"].Credential.File; got != key {
			t.Errorf("%s: the gateway provider's Credential.File = %q, want %q as written", name, got, key)
		}
	}
}
