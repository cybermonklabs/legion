package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
)

func TestPrepushRepositoriesDefaultToNone(t *testing.T) {
	for _, body := range []string{"", "prepush_repositories:\n", "prepush_repositories: []\n"} {
		cfg, err := Load(writeConfigFile(t, minimalFile+body), noEnv)
		if err != nil {
			t.Fatalf("Load(%q): %v", body, err)
		}
		if len(cfg.PrepushRepositories) != 0 {
			t.Errorf("Load(%q) PrepushRepositories = %q, want none", body, cfg.PrepushRepositories)
		}
		rendered := ghconfig.RenderPrepushRepositories(cfg.PrepushRepositories)
		if rendered != "" {
			t.Errorf("Load(%q): the role's list file holds %q, want it empty", body, rendered)
		}
		path := filepath.Join(t.TempDir(), ghconfig.PrepushRepositoriesFile)
		if err := os.WriteFile(path, []byte(rendered), 0o600); err != nil {
			t.Fatal(err)
		}
		if trusted, err := ghconfig.ReadPrepushRepositories(path); err != nil || len(trusted) != 0 {
			t.Errorf("Load(%q): the role's list file reads as %q, %v; want no trusted destination and no error", body, trusted, err)
		}
	}
}

func TestAnAddedPrepushRepositoryIsKept(t *testing.T) {
	want := []string{
		"https://github.com/cybermonklabs/legion.git",
		"git@github.com:Acme/Widgets.git",
		"ssh://git@github.com/acme/gadgets",
		"https://git.example.test/acme/tools.git",
		"git@git.example.test:acme/tools.git",
		"git@git.example.test:tools@v2.git",
		"ssh://deploy@git.example.test/acme/tools.git",
	}
	body := "prepush_repositories:\n"
	for _, url := range want {
		body += "  - " + url + "\n"
	}
	cfg, err := Load(writeConfigFile(t, minimalFile+body), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !slices.Equal(cfg.PrepushRepositories, want) {
		t.Errorf("PrepushRepositories = %q, want %q", cfg.PrepushRepositories, want)
	}
}

func TestAPrepushEntryThatIsNoURLIsRefusedByItsKey(t *testing.T) {
	const rule = " must be a repository URL: a github.com repository as https://github.com/<owner>/<name>.git, ssh://git@github.com/<owner>/<name>.git or git@github.com:<owner>/<name>.git, or another host's as <scheme>://<host>/<path> or <host>:<path>, with no space or control character"
	token := fakeTokens()[3].text
	for _, tc := range []struct{ name, body, want string }{
		{"not a list", "prepush_repositories: https://github.com/cybermonklabs/legion.git\n",
			"prepush_repositories must be an array of repository URLs"},
		{"an entry that is no string", "prepush_repositories:\n  - {url: https://github.com/cybermonklabs/legion.git}\n",
			"prepush_repositories[0] must be a string: a repository URL"},
		{"a bare name", "prepush_repositories:\n  - https://github.com/cybermonklabs/legion.git\n  - widgets\n",
			"prepush_repositories[1]" + rule},
		{"an owner and name with no host", "prepush_repositories:\n  - acme/widgets\n", "prepush_repositories[0]" + rule},
		{"a local path", "prepush_repositories:\n  - /srv/git/widgets.git\n", "prepush_repositories[0]" + rule},
		{"a relative path", "prepush_repositories:\n  - ../widgets.git\n", "prepush_repositories[0]" + rule},
		{"a file URL", "prepush_repositories:\n  - file:///srv/git/widgets.git\n", "prepush_repositories[0]" + rule},
		{"a host with no path", "prepush_repositories:\n  - https://git.example.test\n", "prepush_repositories[0]" + rule},
		{"a host with an empty path", "prepush_repositories:\n  - https://git.example.test/\n", "prepush_repositories[0]" + rule},
		{"a github.com URL naming no repository", "prepush_repositories:\n  - https://github.com/acme\n", "prepush_repositories[0]" + rule},
		{"an empty entry", "prepush_repositories:\n  - ''\n", "prepush_repositories[0]" + rule},
		{"a space", "prepush_repositories:\n  - 'https://github.com/acme/widgets.git extra'\n", "prepush_repositories[0]" + rule},
		{"a line break", "prepush_repositories:\n  - \"https://github.com/acme/widgets.git\\nhttps://github.com/acme/gadgets.git\"\n",
			"prepush_repositories[0]" + rule},
		{"git's host form with no host", "prepush_repositories:\n  - ':acme/widgets.git'\n", "prepush_repositories[0]" + rule},
		{"a token", "prepush_repositories:\n  - " + token + "\n", "prepush_repositories[0]" + rule},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeConfigFile(t, minimalFile+tc.body), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("Load error = %v, want %q", err, tc.want)
			}
			holdsNoPiece(t, err, token)
		})
	}
}

func TestAPrepushEntryWithACredentialIsRefusedByItsKey(t *testing.T) {
	const rule = " must hold no credential: no password after its user, and no user at all in an http or https URL"
	token := fakeTokens()[3].text
	for _, tc := range []struct{ name, url string }{
		{"an https URL with a user and a token", "https://x-access-token:" + token + "@github.com/acme/widgets.git"},
		{"an https URL with a token as its user", "https://" + token + "@github.com/acme/widgets.git"},
		{"an http URL with a user", "http://deploy@git.example.test/acme/tools.git"},
		{"an ssh URL with a password", "ssh://git:" + token + "@github.com/acme/widgets.git"},
		{"a git URL with a password", "git://deploy:" + token + "@git.example.test/acme/tools.git"},
		{"a git+ssh URL with an empty password", "git+ssh://deploy:@git.example.test/acme/tools.git"},
		{"git's host form with a password", "git:" + token + "@github.com:acme/widgets.git"},
		{"git's host form with an @ in its password", "deploy:p@ss@git.example.test:acme/tools.git"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := "prepush_repositories:\n  - https://github.com/cybermonklabs/legion.git\n  - '" + tc.url + "'\n"
			_, err := Load(writeConfigFile(t, minimalFile+body), noEnv)
			if want := "prepush_repositories[1]" + rule; err == nil || err.Error() != want {
				t.Fatalf("Load error = %v, want %q", err, want)
			}
			holdsNoPiece(t, err, token)
		})
	}
}
