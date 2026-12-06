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

// The old head-first fetch had no ref to negotiate from when main advanced past
// the merged parent. Git sent the shared history twice. Count the actual objects
// upload-pack writes, rather than the calls made by CleanForwardMerge.
func TestAForwardMergeFetchTransfersSharedHistoryOnce(t *testing.T) {
	t.Parallel()
	f := fixturegit.NewForwardHistory(t, false)
	head := f.MakeForwardHead(t, "clean")
	f.Runner.Run(f.Dir, "git", "checkout", "--quiet", "main")
	f.Runner.Run(f.Dir, "git", "commit", "--quiet", "--allow-empty", "-m", "main advanced beyond the merged parent")
	reachable := strings.Fields(f.Runner.Run(f.Dir, "git", "rev-list", "--objects", "--no-object-names", head, "main"))
	trace := filepath.Join(t.TempDir(), "transfer.json")
	run := NewRunnerIn(procgroup.NoReaper, f.Runner.With("GIT_TRACE2_EVENT="+trace).Env, CommandTimeout,
		map[string]string{"git": fixturegit.CompiledGit(t)})
	state := t.TempDir()
	origin := OriginWithToken(f.Dir, func() (string, error) { return "read-lease", nil }, state)
	if clean, err := CleanForwardMerge(context.Background(), run, origin, state, f.Old, head, "main"); err != nil || !clean {
		t.Fatalf("Git evidence = %t, %v, want a clean merge while main is ahead", clean, err)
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
	// Negative control: restoring the head-first fetch in CleanForwardMerge
	// sends main's shared ancestry twice and exceeds this reachable-object count.
	if written != len(reachable) {
		t.Fatalf("origin packed %d objects for %d reachable objects: shared history must transfer once", written, len(reachable))
	}
}
