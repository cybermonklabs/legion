package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
)

// If this test fails because it is brittle, delete it.
// The push step reads the trusted list at one fixed path, the role's gh bundle's
// prepush-repositories.txt at /var/run/legion/gh, which a build moves only at link time (`-ldflags
// "-X main.prepushRepositoriesFile=<path>"`); this test moves it as such a build would, before
// anything reads it. A missing file, a missing gh directory and an empty file each trust no
// repository; a list is each URL a line, blank lines aside, read through the link a pod's Secret
// volume makes of a file at its top; a directory at the path is no list but an error. Nothing
// else names the list: with the fixed path missing, a list where an environment variable points
// or under the configuration home is not read.
//
//nolint:paralleltest // it sets the package variable prepushRepositoriesFile, and environment variables of the whole process.
func TestTheListReaderReadsOnlyTheFixedPath(t *testing.T) {
	if builtPrepushRepositoriesFile != "/var/run/legion/gh/prepush-repositories.txt" {
		t.Fatalf("the list's path is %s, want the role's gh bundle's /var/run/legion/gh/prepush-repositories.txt", builtPrepushRepositoriesFile)
	}
	linked := prepushRepositoriesFile
	t.Cleanup(func() { prepushRepositoriesFile = linked })
	dir := t.TempDir()
	gh := filepath.Join(dir, "gh")
	prepushRepositoriesFile = filepath.Join(gh, ghconfig.PrepushRepositoriesFile)
	write := func(t *testing.T, path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o440); err != nil {
			t.Fatal(err)
		}
	}
	reads := func(t *testing.T, what string, want []string) {
		t.Helper()
		got, err := ghconfig.ReadPrepushRepositories(prepushRepositoriesFile)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: the list at prepushRepositoriesFile = %q, %v; want %q and no error", what, got, err, want)
		}
	}

	reads(t, "no gh directory", nil)
	if err := os.MkdirAll(gh, 0o755); err != nil {
		t.Fatal(err)
	}
	reads(t, "no file", nil)
	write(t, prepushRepositoriesFile, "")
	reads(t, "an empty file", nil)
	if err := os.Remove(prepushRepositoriesFile); err != nil {
		t.Fatal(err)
	}
	// The kubelet projects a Secret's key at the volume's top as a link into `..data`.
	write(t, filepath.Join(gh, "..data", ghconfig.PrepushRepositoriesFile), "https://github.com/cybermonklabs/legion.git\n\ngit@git.example.test:acme/widgets.git\n")
	if err := os.Symlink(filepath.Join("..data", ghconfig.PrepushRepositoriesFile), prepushRepositoriesFile); err != nil {
		t.Fatal(err)
	}
	reads(t, "a projected list", []string{"https://github.com/cybermonklabs/legion.git", "git@git.example.test:acme/widgets.git"})
	if err := os.Remove(prepushRepositoriesFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(prepushRepositoriesFile, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := ghconfig.ReadPrepushRepositories(prepushRepositoriesFile); err == nil || len(got) != 0 {
		t.Errorf("the list at prepushRepositoriesFile over a directory = %q, %v; want no list and an error", got, err)
	}
	if err := os.Remove(prepushRepositoriesFile); err != nil {
		t.Fatal(err)
	}

	elsewhere := filepath.Join(dir, "elsewhere")
	listed := "https://github.com/acme/elsewhere.git\n"
	for _, path := range []string{
		filepath.Join(elsewhere, ghconfig.PrepushRepositoriesFile),
		filepath.Join(elsewhere, "legion", ghconfig.PrepushRepositoriesFile),
		filepath.Join(elsewhere, ".config", "legion", ghconfig.PrepushRepositoriesFile),
		filepath.Join(elsewhere, "acme", ghconfig.PrepushRepositoriesFile),
	} {
		write(t, path, listed)
	}
	for name, value := range map[string]string{
		"LEGION_GH_OWNERS_DIR":             elsewhere,
		"GH_CONFIG_DIR":                    filepath.Join(elsewhere, "acme"),
		"XDG_CONFIG_HOME":                  elsewhere,
		"HOME":                             elsewhere,
		"LEGION_PREPUSH_REPOSITORIES_FILE": filepath.Join(elsewhere, ghconfig.PrepushRepositoriesFile),
		"LEGION_PREPUSH_REPOSITORIES":      "https://github.com/acme/elsewhere.git",
	} {
		t.Setenv(name, value)
	}
	reads(t, "a list an environment variable or the configuration home names", nil)
}

// A destination is trusted when the URL git hands the hook names a listed repository. A
// github.com URL in any spelling the leak guard reads an owner and a name from (HTTPS, SSH, git's
// host form, a user, a port or a trailing `.git` or not) names the listed repository of the same
// owner and name, compared without case, whichever of those spellings the list writes it in;
// another owner's repository of the same name, a host that only begins with github.com, a path
// and an empty URL name none. Any other URL is trusted only where the list holds that exact URL:
// another spelling of the same host's repository, its case changed or its `.git` dropped, is
// not. An empty list trusts nothing.
func TestATrustedDestinationMatches(t *testing.T) {
	t.Parallel()
	list := []string{"https://github.com/acme/widgets.git", "https://git.example.test/acme/tools.git"}
	for _, tc := range []struct {
		url     string
		trusted bool
	}{
		{"https://github.com/acme/widgets.git", true},
		{"https://github.com/acme/widgets", true},
		{"git@github.com:acme/widgets.git", true},
		{"ssh://git@GitHub.com/Acme/WIDGETS.git", true},
		{"ssh://git@github.com:22/acme/widgets.git", true},
		{"git@github.com:ACME/Widgets.git", true},
		{"https://github.com/other-owner/widgets.git", false},
		{"https://github.com/acme/widgets-two.git", false},
		{"https://github.com.example.test/acme/widgets.git", false},
		{"/srv/git/acme/widgets.git", false},
		{"../widgets.git", false},
		{"", false},
		{"https://git.example.test/acme/tools.git", true},
		{"https://git.example.test/acme/tools", false},
		{"https://GIT.example.test/acme/tools.git", false},
		{"git@git.example.test:acme/tools.git", false},
		{"https://git.example.test/acme/other.git", false},
	} {
		if got := prepushTrusted(list, tc.url); got != tc.trusted {
			t.Errorf("prepushTrusted(%q, %q) = %t, want %t", list, tc.url, got, tc.trusted)
		}
	}
	for _, tc := range []struct {
		listed, url string
		same        bool
	}{
		{"git@github.com:acme/widgets.git", "https://github.com/Acme/Widgets.git", true},
		{"ssh://git@github.com/acme/widgets", "git@github.com:acme/widgets.git", true},
		{"git@github.com:acme/widgets.git", "git@github.com:acme/gadgets.git", false},
		{"https://git.example.test/acme/tools.git", "https://github.com/acme/tools.git", false},
		{"https://github.com/acme/tools.git", "https://git.example.test/acme/tools.git", false},
		{"git@git.example.test:acme/tools.git", "git@git.example.test:acme/tools.git", true},
	} {
		if got := prepushSameRepository(tc.listed, tc.url); got != tc.same {
			t.Errorf("prepushSameRepository(%q, %q) = %t, want %t", tc.listed, tc.url, got, tc.same)
		}
	}
	for _, empty := range [][]string{nil, {}} {
		if prepushTrusted(empty, "https://github.com/acme/widgets.git") {
			t.Errorf("prepushTrusted(%q, …) trusts a destination, want an empty list to trust none", empty)
		}
	}
}
