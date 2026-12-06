package workspace

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

func TestGitProvesACleanForwardMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, kind      string
		conflict, clean bool
	}{
		{"automatic merge", "clean", false, true},
		{"resolved conflict", "conflict", true, false},
		{"edit inside a clean merge", "edited", false, false},
		{"single parent comment", "comment", false, false},
		{"single parent behavior", "behavior", false, false},
		{"single parent fixture", "fixture", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fixturegit.NewForwardHistory(t, tc.conflict)
			head := f.MakeForwardHead(t, tc.kind)
			state := t.TempDir()
			minted := 0
			origin := OriginWithToken(f.Dir, func() (string, error) { minted++; return "read-lease", nil }, state)
			run := NewRunnerIn(procgroup.NoReaper, f.Runner.Env, CommandTimeout, map[string]string{"git": fixturegit.CompiledGit(t)})
			got, err := CleanForwardMerge(context.Background(), run, origin, state, f.Old, head, "main")
			if err != nil || got != tc.clean {
				t.Fatalf("Git evidence = %t, %v, want clean %t", got, err, tc.clean)
			}
			if minted == 0 {
				t.Fatal("Git evidence fetched nothing through the read lease")
			}
			if files, err := os.ReadDir(state); err != nil || len(files) != 0 {
				t.Fatalf("evidence or credentials remain: %v, %v", files, err)
			}
			if tc.clean {
				// A merge parent that main no longer holds is not evidence.
				f.Runner.Run(f.Dir, "git", "update-ref", "refs/heads/main", f.Old)
				if clean, err := CleanForwardMerge(context.Background(), run, origin, state, f.Old, head, "main"); err != nil || clean {
					t.Fatalf("a foreign main parent = %t, %v", clean, err)
				}
			}
			if clean, err := CleanForwardMerge(context.Background(), run, origin, state, f.Old, strings.Repeat("ab", 20), "main"); clean || err == nil {
				t.Fatalf("a failed fetch = %t, %v", clean, err)
			}
		})
	}
}
