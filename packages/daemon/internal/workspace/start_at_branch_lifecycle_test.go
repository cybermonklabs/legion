package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestStartAtBranchAfterProvisioningWithoutTheIssueBranch(t *testing.T) {
	t.Parallel()
	for _, localWork := range []bool{false, true} {
		name := "empty working copy"
		if localWork {
			name = "local bookmark with work"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			req := provisionRequest(t)
			req.Issue = "ACME-1"
			ref := "refs/heads/" + nextBranch
			mergedHead := strings.TrimSpace(runSetup(t, run.remote, "git", "rev-parse", "refs/heads/main"))
			runSetup(t, run.remote, "git", "update-ref", ref, mergedHead)
			runSetup(t, run.remote, "git", "update-ref", "-d", ref, mergedHead)

			ws, err := Provision(t.Context(), run, req)
			if err != nil {
				t.Fatalf("provision after the issue branch was deleted: %v", err)
			}
			jj := run.tools["jj"]
			if localWork {
				if err := os.WriteFile(filepath.Join(ws.Dir, "notes.txt"), []byte("unpublished work\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				runSetup(t, ws.Dir, jj, "describe", "-m", "Unpublished work")
				runSetup(t, ws.Dir, jj, "bookmark", "set", nextBranch, "-r", "@")
			}
			before := commitOf(t, ws.Dir, "@")
			localRev := `present("` + nextBranch + `")`
			if local := commitOf(t, ws.Dir, localRev); !localWork && local != "" {
				if empty := commitOf(t, ws.Dir, `@ & empty() & description(exact:"")`); local != before || empty != before {
					t.Fatalf("before origin recreated the branch, local bookmark = %q, want only the empty, undescribed working copy %s", local, before)
				}
				t.Logf("provisioning left a local bookmark on empty, undescribed working copy %s", local)
			}

			pushTreeFiles(t, run.remote, "main", map[string]string{"next.txt": "the new base\n"})
			at := strings.TrimSpace(runSetup(t, run.remote, "git", "rev-parse", "refs/heads/main"))
			runSetup(t, run.remote, "git", "update-ref", ref, at)
			started, err := StartAtBranch(func(args ...string) (string, error) {
				return RunCommand(t.Context(), procgroup.NoReaper, time.Minute, time.Now(), setupEnvironment(), ws.Dir, nil, args)
			}, jj, ws.Dir, nextBranch, "main", mergedHead)
			if localWork {
				if err == nil || !strings.Contains(err.Error(), "is not tracked") {
					t.Fatalf("StartAtBranch = %+v, %v; want the untracked bookmark refusal", started, err)
				}
				if local, working := commitOf(t, ws.Dir, localRev), commitOf(t, ws.Dir, "@"); local != before || working != before {
					t.Fatalf("start changed the local bookmark or working copy: %s, %s; want both at %s", local, working, before)
				}
				return
			}
			if want := (runtime.StartedAt{Moved: true, From: before, At: at}); err != nil || started != want {
				t.Fatalf("StartAtBranch = %+v, %v; want %+v", started, err, want)
			}
			if local, parent := commitOf(t, ws.Dir, localRev), commitOf(t, ws.Dir, "@-"); local != at || parent != at {
				t.Fatalf("start left the local bookmark or working-copy parent at %s, %s; want both at the recreated branch %s", local, parent, at)
			}
			rows, err := readBookmark(t.Context(), run, ws, nextBranch)
			if err != nil || !rows.origin.tracked {
				t.Fatalf("recreated origin bookmark is not tracked after the start: %+v, %v", rows.origin, err)
			}
		})
	}
}
