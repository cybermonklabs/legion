package workspace

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
)

func TestJJPutsTheCommitTrailersIntoEachCommitAndTheIssueOnlyIntoItsRepository(t *testing.T) {
	t.Parallel()
	layout := fixturegit.NewIssueLayout(t, "legion/WIDGETS-42", "widgets-42")
	const session, issue = "0190f0e4-5a3b-7c1d-8e2f-3a4b5c6d7e8f", "WIDGETS-42"
	store, err := filepath.EvalSymlinks(filepath.Join(layout.Clone, ".jj", "repo"))
	if err != nil {
		t.Fatal(err)
	}
	stores := JJStores(layout.Issue)
	if !slices.Equal(stores, []string{store}) {
		t.Fatalf("the stores of the workspace %s are %q, want its clone's alone, %s", layout.Issue, stores, store)
	}
	config := filepath.Join(t.TempDir(), "commit-trailers.toml")
	text := CommitTrailers{Session: session, Role: claim.Role("implementer"), Issue: issue, Repositories: stores}.JJConfig()
	if err := os.WriteFile(config, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	run := fixturegit.Isolated(t, home).With("JJ_CONFIG=" + filepath.Join(home, "no-jj-config.toml") + string(filepath.ListSeparator) + config)
	other := filepath.Join(t.TempDir(), "other")
	run.Run(filepath.Dir(other), layout.JJ, "git", "init", other)
	jj := func(dir string, args ...string) string {
		t.Helper()
		return run.Out(dir, append([]string{layout.JJ, "-R", dir, "--color=never"}, args...)...)
	}
	described := func(dir, revset string) string {
		t.Helper()
		found := strings.Split(strings.TrimSuffix(jj(dir, "log", "--no-graph", "-r", revset, "-T", `description ++ "\x00"`), "\x00"), "\x00")
		if len(found) != 1 {
			t.Fatalf("%s holds %d commits of %s, want one: %q", dir, len(found), revset, found)
		}
		return found[0]
	}
	lines := []string{"Omp-Session: " + session, "Legion-Role: implementer"}
	for _, repository := range []struct {
		name, dir string
		issue     bool
	}{{"clone", layout.Clone, true}, {"workspace", layout.Issue, true}, {"other", other, false}} {
		jj(repository.dir, "describe", "-m", "change in "+repository.name)
		id := jj(repository.dir, "log", "--no-graph", "-r", "@", "-T", "commit_id")
		jj(repository.dir, "new")
		jj(repository.dir, "revert", "-r", id, "--insert-before", "@")
		jj(repository.dir, "duplicate", "-r", id)
		for _, commit := range []struct {
			what, revset string
			issue        bool
		}{
			{"described", id, repository.issue},
			{"reverted", "@-", false},
			{"duplicated", `description(glob:"change in ` + repository.name + `*") ~ ` + id, repository.issue},
		} {
			message := strings.Split(described(repository.dir, commit.revset), "\n")
			want := slices.Clone(lines)
			if commit.issue {
				want = append(want, "Dispatch: "+issue)
			}
			for _, line := range append(slices.Clone(lines), "Dispatch: "+issue) {
				count, wanted := 0, 0
				for _, said := range message {
					if said == line {
						count++
					}
				}
				if slices.Contains(want, line) {
					wanted = 1
				}
				if count != wanted {
					t.Errorf("the commit that jj %s in the %s holds %q %d times, want %d: %q", commit.what, repository.name, line, count, wanted, message)
				}
			}
		}
	}
}
