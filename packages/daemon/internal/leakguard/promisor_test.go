package leakguard

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
)

// The promisor remotes are the ones git fetches a missing object from, in its order: each remote
// whose promisor setting git reads as true, or that has a partialclonefilter, in the order the
// configuration names it, and last the one extensions.partialClone names, which git reads from the
// repository's own file alone. A name that begins with a slash is none.
func TestThePromisorRemotesAreTheOnesGitFetchesFrom(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// config are the settings `git config` writes, each a key and its value.
		config [][2]string
		// file is text appended to the repository's configuration file.
		file string
		// env is the environment's own settings, beyond the fixture's.
		env  []string
		want []string
	}{
		{name: "no setting"},
		{name: "a clone's settings", config: [][2]string{{"remote.origin.promisor", "true"}, {"remote.origin.partialclonefilter", "blob:none"}}, want: []string{"origin"}},
		{name: "promisor false", config: [][2]string{{"remote.origin.promisor", "false"}}},
		{name: "promisor 0", config: [][2]string{{"remote.origin.promisor", "0"}}},
		{name: "promisor empty", config: [][2]string{{"remote.origin.promisor", ""}}},
		{name: "promisor yes", config: [][2]string{{"remote.origin.promisor", "yes"}}, want: []string{"origin"}},
		{name: "promisor 0x10", config: [][2]string{{"remote.origin.promisor", "0x10"}}, want: []string{"origin"}},
		{name: "promisor with no value", file: "[remote \"origin\"]\n\tpromisor\n", want: []string{"origin"}},
		{name: "a filter alone", config: [][2]string{{"remote.origin.partialclonefilter", "blob:none"}}, want: []string{"origin"}},
		{name: "a name with a dot", config: [][2]string{{"remote.up.stream.promisor", "true"}}, want: []string{"up.stream"}},
		{name: "a name that begins with a slash", config: [][2]string{{"remote./up.promisor", "true"}}},
		{
			name:   "extensions.partialClone's remote last",
			config: [][2]string{{"remote.a.promisor", "true"}, {"remote.b.promisor", "true"}, {"extensions.partialclone", "a"}},
			want:   []string{"b", "a"},
		},
		{
			name: "extensions.partialClone on the command line",
			env:  []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=extensions.partialclone", "GIT_CONFIG_VALUE_0=c"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fixture := fixturegit.Isolated(t, t.TempDir())
			repo := filepath.Join(t.TempDir(), "repo")
			fixture.Run(filepath.Dir(repo), fixturegit.InitWorkTree(repo, "main")...)
			for _, setting := range tc.config {
				fixture.Run(repo, "git", "config", setting[0], setting[1])
			}
			if tc.file != "" {
				config, err := os.OpenFile(filepath.Join(repo, ".git", "config"), os.O_WRONLY|os.O_APPEND, 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := config.WriteString(tc.file); err != nil {
					t.Fatal(err)
				}
				if err := config.Close(); err != nil {
					t.Fatal(err)
				}
			}
			guard := New(Options{Env: append(fixtureenv.Isolated(t.TempDir()), tc.env...)})
			got, err := guard.promisorRemotes(bound(t), repo)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("the promisor remotes are %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}
