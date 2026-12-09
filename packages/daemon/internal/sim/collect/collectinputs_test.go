package collect

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// One input the collection could not read is one entry of the window. An ancestor Dispatch does
// not have, and a ruleset history GitHub refused, are each read again by the reader of the raw
// directory, which says more of each than the collection can, so the collection names neither
// among the inputs it lacks and the window built from its directory lists each once.
func TestTheCollectionNamesEachInputItLacksOnce(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	collected, err := Collect(context.Background(), fixture.cfg)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if !slices.Equal(collected.MissingAncestors, []string{"OTHERA-99"}) {
		t.Fatalf("the collection names the missing ancestors %v, want [OTHERA-99]; this test proves nothing without one",
			collected.MissingAncestors)
	}
	for _, kind := range []string{"ancestor", "ruleset-history"} {
		held := slices.ContainsFunc(collected.Unread, func(entry window.UnreadableInput) bool { return entry.Kind == kind })
		if held {
			t.Errorf("the collection names a %s among the inputs it lacks, which the reader lists itself:\n  %+v",
				kind, collected.Unread)
		}
	}
	w, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatalf("raw.Build of the collected raw directory: %v", err)
	}
	counted := map[string]int{}
	for _, entry := range w.Unreadable {
		counted[entry.Kind]++
	}
	for _, kind := range []string{"ancestor", "ruleset-history"} {
		if counted[kind] != 1 {
			t.Errorf("the window lists %d inputs of the kind %s, want one:\n  %+v", counted[kind], kind, w.Unreadable)
		}
	}
}

// GitHub's commit listing of a base branch is asked for from a bound before the window's reach,
// so the walk of any branch older than that bound ends at a first parent the listing does not
// hold. That is no history the window lacks: the collection names a cut history only where the
// walk ended inside the window's own reach, and so left the reach uncovered.
func TestACutHistoryIsNamedOnlyWhereTheWalkEndedInsideTheReach(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		oldest  string
		wantCut bool
	}{
		{
			name:    "the walk ran back past the reach and the listing's bound cut it there",
			oldest:  "2001-03-05T08:00:00Z",
			wantCut: false,
		},
		{
			name:    "the walk ended inside the window, so the branch's history is not covered",
			oldest:  "2001-03-05T11:40:00Z",
			wantCut: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			out := filepath.Join(t.TempDir(), "raw")
			fixture := newFixture(t, out)
			fixture.commitsJSON = fmt.Sprintf(`[`+
				`{"sha":%q,"commit":{"message":"base three","committer":{"date":"2001-03-05T12:28:00Z"}},"parents":[{"sha":%q}]},`+
				`{"sha":%q,"commit":{"message":"base two","committer":{"date":%q}},"parents":[{"sha":%q}]}`+
				`]`, fixture.base3, fixture.base2, fixture.base2, row.oldest, strings.Repeat("7", 40))
			collected, err := Collect(context.Background(), fixture.cfg)
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			cut := slices.ContainsFunc(collected.Unread, func(entry window.UnreadableInput) bool {
				return entry.Reason == "cut-history" && entry.Subject == "acme/repo-1:main"
			})
			if cut != row.wantCut {
				t.Errorf("the collection names the history of main cut: %t, want %t:\n  %+v",
					cut, row.wantCut, collected.Unread)
			}
		})
	}
}

// A memory cap below zero kills every git command the collection runs before it reads anything,
// so a collection under one is refused rather than run.
func TestAMemoryCapBelowZeroIsRefused(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	fixture.cfg.MemoryCap = -1
	_, err := Collect(context.Background(), fixture.cfg)
	if err == nil || !strings.Contains(err.Error(), "memory cap") {
		t.Errorf("the collection ran with a memory cap of -1 bytes and answered %v; want a refusal naming the cap", err)
	}
}
