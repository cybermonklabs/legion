package workspace

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// Git shows a clean forward merge only for a commit whose two parents are the old head and a
// commit of main, where `git merge-tree --write-tree` of those parents exits 0 and writes the
// commit's own tree. A merge whose conflict was resolved, a merge with an edit inside it and a
// commit with one parent are not clean, and none of them is an error. Each read fetches through
// the one-shot read lease and leaves nothing under the state directory, neither the repository
// it read in nor the credential. A clean merge whose other parent main no longer holds is not
// clean, and a head origin does not hold is a failed read, which is never clean.
//
// Negative controls: CleanForwardMerge with no tree comparison, where two right parents suffice,
// fails the edit inside a clean merge; one that takes a commit with one parent for a merge fails
// the three single-parent rows.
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
				t.Fatalf("Git's read of the head = %t, %v, want clean %t", got, err, tc.clean)
			}
			if minted == 0 {
				t.Fatal("the read fetched nothing through the read lease")
			}
			if files, err := os.ReadDir(state); err != nil || len(files) != 0 {
				t.Fatalf("the read left %v under the state directory (%v), want nothing", files, err)
			}
			if tc.clean {
				// A merge parent that main no longer holds is no forward merge of main.
				f.Runner.Run(f.Dir, "git", "update-ref", "refs/heads/main", f.Old)
				if clean, err := CleanForwardMerge(context.Background(), run, origin, state, f.Old, head, "main"); err != nil || clean {
					t.Fatalf("a merge of a parent main no longer holds = %t, %v, want not clean and no error", clean, err)
				}
			}
			if clean, err := CleanForwardMerge(context.Background(), run, origin, state, f.Old, strings.Repeat("ab", 20), "main"); clean || err == nil {
				t.Fatalf("a head origin does not hold = %t, %v, want not clean and the failed fetch", clean, err)
			}
		})
	}
}

// The read fetches main under a ref before the head, so the head's fetch negotiates from it and
// origin sends the history the two share once, even where main moved past the merge's other
// parent. The test counts the objects origin's pack-objects wrote (trace2's
// pack-objects/write_pack_file/wrote) against the objects reachable from the head and main.
//
// Negative control: CleanForwardMerge that fetches the head first leaves main's fetch no ref to
// negotiate from, and origin sends the shared history twice, more objects than are reachable.
func TestAForwardMergeFetchTransfersSharedHistoryOnce(t *testing.T) {
	t.Parallel()
	f := fixturegit.NewForwardHistory(t, false)
	head := f.MakeForwardHead(t, "clean")
	f.Runner.Run(f.Dir, "git", "checkout", "--quiet", "main")
	f.Runner.Run(f.Dir, "git", "commit", "--quiet", "--allow-empty", "-m", "main moved past the merged parent")
	reachable := strings.Fields(f.Runner.Run(f.Dir, "git", "rev-list", "--objects", "--no-object-names", head, "main"))
	trace := filepath.Join(t.TempDir(), "transfer.json")
	run := NewRunnerIn(procgroup.NoReaper, f.Runner.With("GIT_TRACE2_EVENT="+trace).Env, CommandTimeout,
		map[string]string{"git": fixturegit.CompiledGit(t)})
	state := t.TempDir()
	origin := OriginWithToken(f.Dir, func() (string, error) { return "read-lease", nil }, state)
	if clean, err := CleanForwardMerge(context.Background(), run, origin, state, f.Old, head, "main"); err != nil || !clean {
		t.Fatalf("Git's read of the head = %t, %v, want a clean merge while main stands past it", clean, err)
	}
	file, err := os.Open(trace)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	written := 0
	for decoder := json.NewDecoder(file); ; {
		// A trace2 "data_json" event carries an object in value, so value is decoded only for
		// the one "data" event read here, whose value is a string.
		var event struct {
			Event, Category, Key string
			Value                json.RawMessage
		}
		if err := decoder.Decode(&event); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if event.Event == "data" && event.Category == "pack-objects" && event.Key == "write_pack_file/wrote" {
			var value string
			if err := json.Unmarshal(event.Value, &value); err != nil {
				t.Fatal(err)
			}
			count, err := strconv.Atoi(value)
			if err != nil {
				t.Fatal(err)
			}
			written += count
		}
	}
	if written != len(reachable) {
		t.Fatalf("origin packed %d objects for the %d objects reachable from the head and main: the shared history must be sent once", written, len(reachable))
	}
}
