package config

import (
	"slices"
	"testing"
)

// A file that names no prepush_repositories key, or names it with no value, trusts the one
// repository Legion ships for: cybermonklabs/legion, by its clone URL. The default is a fresh
// slice at each call, so a caller that changes the one it holds leaves the next caller's whole.
func TestPrepushRepositoriesDefaultToLegion(t *testing.T) {
	want := []string{"https://github.com/cybermonklabs/legion.git"}
	for _, body := range []string{"", "prepush_repositories:\n"} {
		cfg, err := Load(writeConfigFile(t, minimalFile+body), noEnv)
		if err != nil {
			t.Fatalf("Load(%q): %v", body, err)
		}
		if !slices.Equal(cfg.PrepushRepositories, want) {
			t.Errorf("Load(%q) PrepushRepositories = %q, want %q", body, cfg.PrepushRepositories, want)
		}
	}
	held := DefaultPrepushRepositories()
	held[0] = "https://github.com/acme/widgets.git"
	if again := DefaultPrepushRepositories(); !slices.Equal(again, want) {
		t.Errorf("DefaultPrepushRepositories() = %q after a caller changed its own, want %q", again, want)
	}
}

// `prepush_repositories: []` is the operator trusting no repository: the empty list, never the
// default, as `hooks: []` runs no hook.
func TestAnEmptyPrepushListTrustsNone(t *testing.T) {
	cfg, err := Load(writeConfigFile(t, minimalFile+"prepush_repositories: []\n"), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.PrepushRepositories == nil || len(cfg.PrepushRepositories) != 0 {
		t.Errorf("PrepushRepositories = %#v, want the empty list the file names and no default", cfg.PrepushRepositories)
	}
}

// A file that names the key trusts what it names, each URL as written and in file order, and no
// default beside it: a github.com repository in each spelling git writes one in, and another
// host's repository by its URL, in either of git's two network forms.
func TestAnAddedPrepushRepositoryIsKept(t *testing.T) {
	want := []string{
		"https://github.com/cybermonklabs/legion.git",
		"git@github.com:Acme/Widgets.git",
		"ssh://git@github.com/acme/gadgets",
		"https://git.example.test/acme/tools.git",
		"git@git.example.test:acme/tools.git",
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
	cfg, err = Load(writeConfigFile(t, minimalFile+"prepush_repositories:\n  - git@github.com:acme/widgets.git\n"), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := []string{"git@github.com:acme/widgets.git"}; !slices.Equal(cfg.PrepushRepositories, want) {
		t.Errorf("PrepushRepositories = %q, want %q alone: a file that names the key trusts no default beside it", cfg.PrepushRepositories, want)
	}
}

// An entry that is no repository URL is refused at load, which the daemon's boot and `legion
// config check` both run, naming the key and the entry's index and never the entry, since a value
// that is no URL need not be one at all, and a token pasted where the URL goes is not: a value
// that is no list, an entry that is no string, a bare name, an owner and name with no host, a
// local path, a file URL, a host with no path, a github.com URL that names no owner and name, an
// empty entry, one holding a space or a line break, which the file of one URL a line could not
// hold, git's host form with no host, and a token.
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
