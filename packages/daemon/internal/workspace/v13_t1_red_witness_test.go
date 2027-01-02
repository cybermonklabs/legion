package workspace

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlanV13T1KeepsBothEdits(t *testing.T) {
	for _, row := range []struct{ route, scenario string }{
		{"issue", "describe"},
		{"working-copy", "merge-describe"},
		{"working-copy", "merge-rebase"},
		{"working-copy", "parent-rewritten"},
		{"working-copy", "rebase"},
		{"working-copy", "describe"},
		{"issue", "merge-parent-rewritten"},
	} {
		key := row.route + "/" + row.scenario
		t.Run(key, func(t *testing.T) {
			ctx := t.Context()
			run, req := newLocalRunner(t), provisionRequest(t)
			if root := os.Getenv("COPIES_T1_CHECKOUT_ROOT"); root != "" {
				req.StateDir = t1StateDir(t, root)
				req.Source = FromGitHub(staticToken("test-installation-token"), req.StateDir)
			}
			issue, err := Provision(ctx, run, req)
			if err != nil {
				t.Fatalf("prepare issue checkout: %v", err)
			}
			ws := issue
			open := func() (Workspace, error) { return Provision(ctx, run, req) }
			if row.route == "working-copy" {
				const branch = "legion/WIDGETS-42.edit"
				pushRemoteBranch(t, run.remote, branch, "branch.txt")
				taskRun := fetchesAtLocalRemote{recordingRunner: run, urls: []string{GitHubURL(req.Repo)}}
				open = func() (Workspace, error) { return ProvisionTask(ctx, ctx, taskRun, issue.Dir, branch, req.Log) }
				if ws, err = open(); err != nil {
					t.Fatalf("prepare task checkout: %v", err)
				}
			}

			writeFiles(t, ws.Dir, map[string]string{"a.txt": "a base\n"})
			runSetup(t, ws.Dir, "jj", "commit", "-m", "base")
			base := commitOf(t, ws.Dir, "@-")
			merge := strings.HasPrefix(row.scenario, "merge-")
			if merge {
				writeFiles(t, ws.Dir, map[string]string{"a.txt": "a left\n"})
			}
			runSetup(t, ws.Dir, "jj", "commit", "-m", "left")
			left := commitOf(t, ws.Dir, "@-")
			writer := filepath.Join(t.TempDir(), "writer")
			runSetup(t, ws.Dir, "jj", "workspace", "add", "--name", "writer", "-r", base, writer)
			if merge {
				writeFiles(t, writer, map[string]string{"a.txt": "a right\n"})
				runSetup(t, writer, "jj", "commit", "-m", "right")
				runSetup(t, ws.Dir, "jj", "new", left, commitOf(t, writer, "@-"))
			}
			before := commitOf(t, ws.Dir, "@")
			runSetup(t, ws.Dir, "jj", "--ignore-working-copy", "bookmark", "create", "legion/parent", "legion/stale", "-r", left)
			runSetup(t, ws.Clone, "git", "update-ref", "refs/remotes/origin/legion/parent", left)
			runSetup(t, ws.Dir, "jj", "--ignore-working-copy", "git", "import")
			runSetup(t, ws.Dir, "jj", "--ignore-working-copy", "bookmark", "track", "legion/parent@origin")
			runSetup(t, ws.Dir, "jj", "status")
			action := strings.TrimPrefix(row.scenario, "merge-")
			switch action {
			case "describe":
				runSetup(t, writer, "jj", "describe", "-r", before, "-m", "by another workspace")
			case "rebase":
				runSetup(t, writer, "jj", "new", left)
				writeFiles(t, writer, map[string]string{"up.txt": "up\n"})
				runSetup(t, writer, "jj", "commit", "-m", "left, next")
				args := []string{"jj", "rebase", "-r", before, "-d", commitOf(t, writer, "@-")}
				if merge {
					args = append(args, "-d", `description(exact:"right\n")`)
				}
				runSetup(t, writer, args...)
			case "parent-rewritten":
				runSetup(t, writer, "jj", "edit", left)
				writeFiles(t, writer, map[string]string{"up.txt": "up\n"})
				runSetup(t, writer, "jj", "status")
			}

			edits := map[string]string{"a.txt": "a resolved by the role\n", "new.txt": "new\n"}
			writeFiles(t, ws.Dir, edits)
			runSetup(t, writer, "jj", "bookmark", "delete", "legion/stale")
			if action == "parent-rewritten" {
				runSetup(t, ws.Clone, "git", "update-ref", "refs/remotes/origin/legion/parent", commitOf(t, writer, "legion/parent"))
				runSetup(t, writer, "jj", "git", "import")
			}
			paths := []string{"a.txt", "new.txt"}
			original := t1EditHashes(t, ws.Dir, paths)
			for _, path := range paths {
				if original[path] == nil || *original[path] != fmt.Sprintf("%x", sha256.Sum256([]byte(edits[path]))) {
					t.Fatalf("fixture edit %s differs before reopening", path)
				}
			}
			kept, err := open()
			if err != nil || kept.Dir != ws.Dir {
				t.Fatalf("reopen should return the same usable checkout: %q, %v", kept.Dir, err)
			}
			actual := t1EditHashes(t, kept.Dir, paths)
			recordT1Edits(t, key, kept.Dir, original, actual)
			for _, path := range paths {
				if actual[path] == nil || *actual[path] != *original[path] {
					body, err := os.ReadFile(filepath.Join(kept.Dir, path))
					t.Errorf("on-disk edit bytes for %s = %q (%v), want %q", path, body, err, edits[path])
				}
			}
		})
	}
}

func t1StateDir(t *testing.T, root string) string {
	t.Helper()
	dir, err := os.MkdirTemp(root, "copies-t1-")
	if err != nil {
		t.Fatalf("prepare retained T1 fixture directory: %v", err)
	}
	return dir
}

func t1EditHashes(t *testing.T, dir string, paths []string) map[string]*string {
	t.Helper()
	files := make(map[string]*string, len(paths))
	for _, path := range paths {
		body, err := os.ReadFile(filepath.Join(dir, path))
		if os.IsNotExist(err) {
			files[path] = nil
			continue
		}
		if err != nil {
			t.Fatalf("read edit %s: %v", path, err)
		}
		hash := fmt.Sprintf("%x", sha256.Sum256(body))
		files[path] = &hash
	}
	return files
}

func recordT1Edits(t *testing.T, key, checkout string, before, after map[string]*string) {
	t.Helper()
	path := os.Getenv("COPIES_OBSERVATIONS")
	if path == "" {
		return
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatalf("open T1 observations: %v", err)
	}
	writeErr := json.NewEncoder(file).Encode(map[string]any{
		"case": key, "checkout": checkout,
		"t1_edits": map[string]map[string]*string{"before_open": before, "after_open": after},
	})
	if err := file.Close(); err != nil {
		t.Fatalf("close T1 observations: %v", err)
	}
	if writeErr != nil {
		t.Fatalf("write T1 observations: %v", writeErr)
	}
}
