package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestWorkspaceInitLattice(t *testing.T) {
	t.Parallel()
	const server = "https://lattice.example.test:443"
	for _, tc := range []struct {
		name                      string
		exit                      int
		present, branch, imported bool
		retainedScratch           bool
	}{
		{name: "restores before running jj"},
		{name: "restores the workspace and keeps scratch from a retained volume", retainedScratch: true},
		{name: "starts at the imported issue branch", exit: 3, branch: true, imported: true},
		{name: "refuses an issue branch that GitHub has and Lattice has not imported", exit: 3, branch: true},
		{name: "starts at the default line when GitHub has no issue branch", exit: 3},
		{name: "fails on another restore error", exit: 1},
		{name: "updates an existing workspace", present: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, "workspaces/acme/widgets/demo-1")
			scratch := filepath.Join(dir, "scratch")
			note := filepath.Join(scratch, "notes.txt")
			if tc.retainedScratch {
				if err := os.Mkdir(scratch, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(note, []byte("retained on disk"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			token := filepath.Join(dir, "token")
			if err := os.WriteFile(token, []byte("ghs_fixture\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			makeRepo := func(dir string) {
				t.Helper()
				store := filepath.Join(dir, ".jj/repo/store")
				if err := os.MkdirAll(store, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(store, "lattice.toml"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.present {
				makeRepo(path)
			}
			var calls [][]string
			var stage string
			run := latticeProvisionRunner(func(c workspace.Command) workspace.Result {
				args := c.Argv
				calls = append(calls, slices.Clone(args))
				switch {
				case args[0] == "/opt/lattice/bin/vwsd":
					switch tc.exit {
					case 0:
						makeRepo(path)
						if at := slices.Index(args, "--scratch-dir"); at >= 0 {
							dest := args[at+1]
							if err := os.Mkdir(dest, 0o700); err != nil {
								return workspace.Result{ExitCode: 1, Stderr: err.Error()}
							}
							if err := os.WriteFile(filepath.Join(dest, "notes.txt"), []byte("restored from save"), 0o600); err != nil {
								t.Fatal(err)
							}
						}
						return workspace.Result{}
					case 3:
						return workspace.Result{ExitCode: 3, Stderr: "vwsd restore: acme/widgets has no save for workspace demo-1"}
					}
					return workspace.Result{ExitCode: tc.exit, Stderr: "vwsd restore: restore: Saves.Restore: rpc error: code = FailedPrecondition desc = expired"}
				case slices.Equal(args[:min(3, len(args))], []string{"jj", "lattice", "init"}):
					stage = args[len(args)-1]
					if stage == path || !filepath.IsLocal(pathRelativeTo(t, filepath.Dir(path), stage)) {
						t.Fatalf("init destination = %s, want staging beside %s", stage, path)
					}
					makeRepo(stage)
				case args[0] == "jj" && slices.Contains(args, "list") && slices.Contains(args, `exact:"legion/DEMO-1"`) && tc.imported:
					return workspace.Result{Stdout: "lattice|1|0|0|" + strings.Repeat("b", 64) + "|\n"}
				case slices.Contains(args, "ls-remote") && tc.branch:
					return workspace.Result{Stdout: strings.Repeat("a", 40) + "\trefs/heads/legion/DEMO-1\n"}
				}
				return workspace.Result{}
			})
			ws := processWorkspace()
			ws.standardLog = false
			ws.environ = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + dir, "LEGION_PROVISION_TOKEN_FILE=" + token}
			ws.newRunner = func([]string, time.Duration, map[string]string) workspace.Runner { return run }
			var stdout, stderr bytes.Buffer
			code := runIn(t.Context(), []string{"legion", "workspace-init", "provision", "--lattice-server", server, "--root", dir,
				"--issue", "DEMO-1", "--repo", "acme/widgets", "--default-branch", "main", "--credential-helper", "!legion git-credential"}, &stdout, &stderr, ws)
			restore := []string{"/opt/lattice/bin/vwsd", "restore", "--repo", "acme/widgets", "--workspace", "demo-1", "--workspace-path", path, "--working-copy", "--replace", "--lattice-server", server, "--lattice-ca-file", "/etc/lattice/ca.crt", "--lattice-token-file", "/var/run/secrets/lattice/token"}
			if !tc.retainedScratch {
				restore = append(restore, "--scratch-dir", scratch)
			}
			if tc.exit == 1 {
				if code == 0 || !strings.Contains(stderr.String(), "FailedPrecondition desc = expired") || len(calls) != 1 || !slices.Equal(calls[0], restore) {
					t.Fatalf("restore failure: exit %d, calls %q, stderr %q", code, calls, &stderr)
				}
				return
			}
			if tc.branch && !tc.imported {
				if code == 0 || !strings.Contains(stderr.String(), "legion/DEMO-1") || !strings.Contains(stderr.String(), "imports it") {
					t.Fatalf("unimported issue branch: exit %d, commands %q, stderr %q", code, calls, &stderr)
				}
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatalf("unimported issue branch installed a workspace: %v", err)
				}
				return
			}
			if code != 0 {
				t.Fatalf("workspace-init: exit %d, stdout %q, stderr %q", code, &stdout, &stderr)
			}
			switch {
			case tc.exit == 0 && !tc.present:
				want := "restored from save"
				if tc.retainedScratch {
					want = "retained on disk"
				}
				if got, err := os.ReadFile(note); err != nil || string(got) != want {
					t.Errorf("scratch file after provision = %q, %v, want %q", got, err, want)
				}
			default:
				if _, err := os.Lstat(scratch); !os.IsNotExist(err) {
					t.Errorf("provision created scratch without a saved copy: %v", err)
				}
			}
			fsmonitor := []string{"jj", "config", "set", "--repo", "fsmonitor.backend", "watchman", "--ignore-working-copy", "--color=never", "-R", path}
			if len(calls) == 0 || !slices.Equal(calls[len(calls)-1], fsmonitor) {
				t.Fatalf("commands %q, want to configure watchman at %s", calls, path)
			}
			switch {
			case tc.present:
				if len(calls) != 3 || !slices.Equal(calls[0], []string{"jj", "workspace", "update-stale", "-R", path}) || !slices.Equal(calls[1], []string{"jj", "lattice", "fetch", "-R", path}) {
					t.Fatalf("existing workspace commands = %q", calls)
				}
			case tc.exit == 3:
				if !slices.Equal(calls[0], restore) || len(calls) < 4 ||
					!slices.Equal(calls[1][:3], []string{"jj", "lattice", "init"}) ||
					!slices.Equal(calls[2], []string{"jj", "lattice", "fetch", "-R", stage}) {
					t.Fatalf("fresh workspace did not restore, initialize and fetch Lattice in order: %q", calls)
				}
				var checkedGitHub, tracked, started bool
				for _, call := range calls {
					if slices.Equal(call[:min(len(call), 2)], []string{"jj", "git"}) {
						t.Fatalf("a Git-backed jj command ran: %q", call)
					}
					checkedGitHub = checkedGitHub || slices.Equal(call, []string{"git", "ls-remote", "https://github.com/acme/widgets", "refs/heads/legion/DEMO-1"})
					tracked = tracked || slices.Equal(call, []string{"jj", "bookmark", "track", `"legion/DEMO-1"@lattice`, "-R", stage})
					revision := `"main"@lattice`
					if tc.imported {
						revision = "commit_id(" + strings.Repeat("b", 64) + ")"
					}
					started = started || slices.Equal(call, []string{"jj", "new", revision, "-R", stage})
				}
				if checkedGitHub == tc.imported || tracked != tc.imported || !started {
					t.Fatalf("wrong fresh workspace start for imported=%t: %q", tc.imported, calls)
				}
			default:
				if len(calls) != 2 || !slices.Equal(calls[0], restore) {
					t.Fatalf("restore commands = %q, want restore first and no init", calls)
				}
			}
			if _, err := os.Stat(filepath.Join(path, ".jj/repo/store/lattice.toml")); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(filepath.Join(dir, "repos")); !os.IsNotExist(err) {
				t.Fatalf("lattice mode touched the clone tree: %v", err)
			}
		})
	}
}

type latticeProvisionRunner func(workspace.Command) workspace.Result

func (r latticeProvisionRunner) Run(_ context.Context, c workspace.Command) (workspace.Result, error) {
	if len(c.Argv) == 0 {
		return workspace.Result{}, fmt.Errorf("empty command")
	}
	return r(c), nil
}

func (latticeProvisionRunner) Timeout() time.Duration { return time.Minute }

func pathRelativeTo(t *testing.T, parent, child string) string {
	t.Helper()
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		t.Fatal(err)
	}
	return rel
}
