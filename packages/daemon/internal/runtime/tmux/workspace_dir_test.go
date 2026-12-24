package tmux

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

func TestTheWorkspaceDirIsThePanesStartDirectory(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	r := &Runtime{stateDir: stateDir}
	for name, repository := range map[string]ghrepo.Repository{
		"a repository's workspace": ghrepo.MustParse("sjawhar/legion"),
		"no repository":            {},
	} {
		t.Run(name, func(t *testing.T) {
			spec := testSpec()
			spec.Repository = repository
			want, err := WorkspaceDir(stateDir, repository, spec.Issue)
			if err != nil {
				t.Fatal(err)
			}
			if !repository.IsZero() {
				if err := os.MkdirAll(want, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			got, err := r.workspaceDir(spec)
			if err != nil || got != want {
				t.Fatalf("the pane's workspace = %q, %v; want the WorkspaceDir %q", got, err, want)
			}
			command := shimShellCommand(shimCommand{
				tmux: "/usr/bin/tmux", socket: "socket", workspace: got, legion: "legion",
				streamAddress: "unix:///stream", bootTokenFile: "/token", inner: "omp",
			})
			if enter := " --dir " + shellprefix.Word(want) + " "; !strings.Contains(command, enter) {
				t.Fatalf("the pane's shell command %q does not tell the worker shim %q", command, enter)
			}
		})
	}
}

func TestThePaneStartsInTheTaskPlace(t *testing.T) {
	bin := t.TempDir()
	trace := filepath.Join(bin, "repository-commands")
	probe := []byte("#!/bin/sh\nprintf '%s\\n' \"$0 $*\" >>" + shellprefix.Literal(trace) + "\n")
	for _, tool := range []string{"git", "jj"} {
		if err := execfile.Write(filepath.Join(bin, tool), probe, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
	status := exec.CommandContext(t.Context(), "git", "status")
	status.Dir = bin
	if err := status.Run(); err != nil {
		t.Fatalf("exercise the Git command trace: %v", err)
	}
	if got, err := os.ReadFile(trace); err != nil || !strings.Contains(string(got), " status\n") {
		t.Fatalf("Git command trace did not record the control: %q, %v", got, err)
	}
	if err := os.Remove(trace); err != nil {
		t.Fatal(err)
	}
	worktree := runtime.Place{Kind: runtime.PlaceWorktree, Task: "build", Branch: "legion/LEGION-43.build", At: strings.Repeat("a", 40)}
	pod := worktree
	pod.Kind = runtime.PlacePod
	for _, row := range []struct {
		name  string
		place runtime.Place
	}{
		{"worktree", worktree},
		{"issue", runtime.Place{Kind: runtime.PlaceIssue}},
		{"absent", runtime.Place{}},
		{"pod", pod},
		{"provision fails", worktree},
		{"resume", worktree},
	} {
		t.Run(row.name, func(t *testing.T) {
			var issueDir string
			var calls int
			taskDir := filepath.Join(t.TempDir(), "task copy from hook")
			failure := errors.New("revision is missing from origin")
			f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
				o.Environ = append(o.Environ, "PATH="+bin+string(filepath.ListSeparator)+os.Getenv("PATH"), "HOME="+t.TempDir())
				if row.name == "resume" {
					o.Launchers[runtime.BackendOmp] = cwdSessionLauncher{o.Launchers[runtime.BackendOmp]}
				}
				o.ProvisionTask = func(_ context.Context, issue string, place runtime.Place) (string, error) {
					calls++
					if issue != issueDir || place != row.place {
						t.Errorf("provision called with %q and %+v; want %q and %+v", issue, place, issueDir, row.place)
					}
					if row.name == "provision fails" {
						return "", failure
					}
					return taskDir, nil
				}
			})
			spec := f.spec(t, claim.RoleTester)
			spec.Place = row.place
			var err error
			issueDir, err = WorkspaceDir(f.stateDir, spec.Repository, spec.Issue)
			if err != nil {
				t.Fatal(err)
			}
			var session string
			if row.name == "resume" {
				spec.ResumeSession = resumeSessionID
				session = filepath.Join(taskDir, "sessions", "--task--", "saved_"+resumeSessionID+".jsonl")
				writeSession(t, session, time.Now())
				_, err = f.Resume(t.Context(), nil, spec)
			} else {
				_, err = f.Spawn(t.Context(), spec)
			}
			if row.name == "provision fails" {
				if !errors.Is(err, failure) || calls != 1 || len(f.argvs) != 0 {
					t.Fatalf("launch with failed provisioning = %v, %d hook calls and %d tmux commands; want the provision error, one call and no tmux command", err, calls, len(f.argvs))
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			wantDir, wantCalls := issueDir, 0
			if row.place.Kind == runtime.PlaceWorktree {
				wantDir, wantCalls = taskDir, 1
			}
			if command := f.paneCommand(t); !strings.Contains(command, " --dir "+shellprefix.Word(wantDir)+" ") {
				t.Errorf("the pane command did not start the shim in %s", wantDir)
			}
			if session != "" && !strings.Contains(f.paneCommand(t), "--resume="+shellprefix.Word(session)) {
				t.Errorf("the pane command did not resume the session at %s", session)
			}
			if pairs := f.pairs(t); !slices.Contains(pairs, "LEGION_WORKSPACE="+issueDir) {
				t.Errorf("the pane was not told LEGION_WORKSPACE=%s", issueDir)
			}
			if calls != wantCalls {
				t.Errorf("task provisioning calls = %d, want %d", calls, wantCalls)
			}
		})
	}
	if entries, err := os.ReadFile(trace); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("pane launch ran Git or Jujutsu commands: %q, read trace: %v", entries, err)
	}
}

type cwdSessionLauncher struct{ Launcher }

func (cwdSessionLauncher) SessionsDir(_ runtime.SpawnSpec, _ Host, _ map[string]string, workDir string) (string, error) {
	return filepath.Join(workDir, "sessions"), nil
}
