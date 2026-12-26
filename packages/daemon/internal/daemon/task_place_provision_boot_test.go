package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const noProvisioner = "the tmux runtime has no task workspace provisioner"

// The boot fills its plan's task workspace provisioner from its workflow and builds its runtime
// from that plan; where the runtime reads a plan the boot never filled, the engine accepts a
// placement production cannot provision: every confirmed worktree launch refuses with "the tmux
// runtime has no task workspace provisioner", and the task's work silently never starts.
// Each arm runs the production path: prepare builds the plan and installs the real runtime
// factory, the provisioner is attached to the plan where run attaches the workflow's, and the
// factory builds the runtime, as openSupervision does. No arm sets a tmux option.
func TestAConfirmedPlacementStartsItsWorkerInTheCopyTheBootProvisions(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		place   runtime.Place
		ownCopy bool
	}{
		{name: "issue", place: runtime.Place{Kind: runtime.PlaceIssue}},
		{
			name:    "worktree",
			place:   runtime.Place{Kind: runtime.PlaceWorktree, Task: "build", Branch: "legion/LEGION-43.build", At: strings.Repeat("a", 40)},
			ownCopy: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			cfg := testConfig(t)
			project, err := claim.ProjectToken(cfg.Project)
			if err != nil {
				t.Fatal(err)
			}
			socket := "legion-" + project
			root := testtmp.Dir(t, filepath.Join("tmux-"+strconv.Itoa(os.Getuid()), socket))
			observed := filepath.Join(root, "worker-dir")
			shim := filepath.Join(root, "legion")
			if err := execfile.Write(shim, []byte("#!/bin/sh\n"+
				"while [ \"$#\" -gt 1 ] && [ \"$1\" != --dir ]; do shift; done\n"+
				"[ \"$1\" = --dir ] || exit 1\n"+
				"cd \"$2\" || exit 1\n"+
				"pwd -P > "+shellprefix.Literal(observed)+"\n"+
				"exec /bin/sleep 60\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			tmuxPath, err := exec.LookPath("tmux")
			if err != nil {
				t.Fatalf("the worker's starting directory is read from a real pane: %v", err)
			}
			environ := tmuxBootEnviron(cfg.StateDir, "HOME="+t.TempDir(), "TMUX_TMPDIR="+root)
			t.Cleanup(func() {
				kill := exec.Command(tmuxPath, "-L", socket, "kill-server")
				kill.Env = environ
				_, _ = kill.CombinedOutput()
			})
			ompPath := func(name string) string {
				if name == "LEGION_OMP_PATH" {
					return shim
				}
				return os.Getenv(name)
			}

			prepared, err := prepare(cfg, quietLogger(), overrides{environ: environ, paneLegion: shim, getenv: ompPath})
			if err != nil {
				t.Fatalf("prepare the daemon's own tmux configuration: %v", err)
			}
			var asked []runtime.Place
			var made []string
			prepared.provisionTask = func(_ context.Context, issueDir string, wanted runtime.Place) (string, error) {
				asked = append(asked, wanted)
				copyDir := filepath.Join(filepath.Dir(issueDir), filepath.Base(issueDir)+"."+wanted.Task)
				if err := os.MkdirAll(copyDir, 0o700); err != nil {
					return "", err
				}
				made = append(made, copyDir)
				return copyDir, nil
			}
			listener, err := stream.Listen(ctx, prepared.stream, nil,
				stream.Options{RPCTimeout: cfg.WorkerRPCTimeout, Log: quietLogger(), Modes: prepared.paneModes})
			if err != nil {
				t.Fatalf("listen on the daemon's worker stream: %v", err)
			}
			rt, err := prepared.newRuntime(ctx, listener, listener.Addr(), nil, appauth.RoleApps{}, nil, nil, nil, prepared.release.held)
			if err != nil {
				t.Fatalf("build the prepared tmux runtime: %v", err)
			}

			const issue = "LEGION-43"
			token, err := claim.NewToken(project, issue, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			rolePrompt := filepath.Join(t.TempDir(), "role-prompt.md")
			if err := os.WriteFile(rolePrompt, []byte("You are the implementer.\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			spec := runtime.SpawnSpec{
				Claim: token, Project: project, Tree: issue, Issue: issue, Role: claim.RoleImplementer,
				Generation: 1, BootToken: "boot-token-of-" + issue, Backend: runtime.BackendOmp,
				Prompt: runtime.PromptParts{RolePromptPaths: []string{rolePrompt}},
				Place:  row.place,
			}

			_, err = rt.Spawn(ctx, spec)

			switch {
			case err != nil && strings.Contains(err.Error(), noProvisioner):
				t.Fatalf("the confirmed %s launch of %s refused: %v. The boot's provisioner reaches no runtime, so this placement starts no work at all",
					row.place.Kind, token, err)
			case err != nil:
				t.Fatalf("the confirmed %s launch of %s = %v; want its worker started in the place the binding named", row.place.Kind, token, err)
			}
			issueDir, err := tmux.WorkspaceDir(cfg.StateDir, spec.Repository, issue)
			if err != nil {
				t.Fatal(err)
			}
			wantDir, wantCalls := resolved(t, issueDir), 0
			if row.ownCopy {
				if len(made) != 1 {
					t.Fatalf("the launch made %d copies of the task, want one", len(made))
				}
				wantDir, wantCalls = resolved(t, made[0]), 1
			}
			if len(asked) != wantCalls || (wantCalls == 1 && asked[0] != row.place) {
				t.Fatalf("the prepared runtime asked for the copies %+v, want %d of the confirmed place %+v", asked, wantCalls, row.place)
			}
			var started string
			testwait.Eventually(t, "the worker to record the directory it started in", func() bool {
				read, err := os.ReadFile(observed)
				if err != nil {
					return false
				}
				started = strings.TrimSpace(string(read))
				return started != ""
			})
			if started != wantDir {
				t.Fatalf("the worker of %s started in %s, want %s, the place its %s binding named", token, started, wantDir, row.place.Kind)
			}
		})
	}
}

func resolved(t *testing.T, dir string) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return path
}
