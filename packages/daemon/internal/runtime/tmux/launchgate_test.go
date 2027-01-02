package tmux

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestALaunchItsGateRefusesStartsNothing(t *testing.T) {
	t.Parallel()
	const refusal = "boot gate: pi-legion 1.57.0 is installed but not loaded by omp (disabled or unregistered): run OMP_PROFILE=gate omp plugin list"
	var refuses atomic.Bool
	var ran atomic.Int32
	refuses.Store(true)
	f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
		o.LaunchGate = func(context.Context) error {
			ran.Add(1)
			if refuses.Load() {
				return errors.New(refusal)
			}
			return nil
		}
	})
	spec := f.spec(t, claim.RoleTester)

	if _, err := f.Spawn(context.Background(), spec); err == nil || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("the spawn the gate refused answered %v, want an error carrying the gate's reason %q", err, refusal)
	}
	resume := spec
	resume.ResumeSessionFile = filepath.Join(t.TempDir(), "recorded.jsonl")
	if _, err := f.Resume(context.Background(), nil, resume); err == nil || !strings.Contains(err.Error(), refusal) || errors.Is(err, runtime.ErrSessionFileMissing) {
		t.Fatalf("the resume the gate refused answered %v, want an error carrying the gate's reason %q, before any search for its session", err, refusal)
	}
	if n := ran.Load(); n != 2 {
		t.Errorf("the gate ran %d times for two launches, want once for each", n)
	}
	if len(f.argvs) != 0 {
		t.Errorf("a launch the gate refused ran tmux: %q", f.argvs)
	}
	if entries, err := os.ReadDir(runtime.SecretsDir(f.stateDir)); err == nil && len(entries) > 0 {
		t.Errorf("a launch the gate refused wrote %d entries under %s", len(entries), runtime.SecretsDir(f.stateDir))
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}

	refuses.Store(false)
	if _, err := f.Spawn(context.Background(), spec); err != nil {
		t.Fatalf("the spawn the gate let through: %v", err)
	}
	if pairs := f.pairs(t); len(pairs) == 0 {
		t.Errorf("the spawn the gate let through opened no window")
	}
}

func TestTheTmuxServerRefusalProvesNoProcessStarted(t *testing.T) {
	t.Parallel()
	sendErr := errors.New("the reply to pane creation was lost")
	for _, tc := range []struct {
		name   string
		result result
		err    error
		want   error
		proved bool
	}{
		{name: "the server refused the command", result: result{stdout: "legion-start-refused"}, want: runtime.ErrProcessStartStopped, proved: true},
		{name: "the server sent no answer", err: sendErr, want: sendErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := runtime.SpawnSpec{Issue: "TEST-1", OrderProcessStart: func(context.Context, string, func(context.Context) (bool, error)) (runtime.FinishProcessStart, error) {
				return func(func(context.Context) error) {}, nil
			}}
			rt := &Runtime{run: func(_ context.Context, argv []string) (result, error) {
				switch {
				case verb(argv) == "set-option":
					return result{}, nil
				case strings.Contains(strings.Join(argv, " "), "legion-start-refused"):
					return tc.result, tc.err
				case verb(argv) == "if-shell":
					return result{}, sendErr
				default:
					t.Fatalf("unexpected tmux command %q", argv)
					return result{}, nil
				}
			}}
			_, err := rt.createPane(t.Context(), spec, tmuxArgv(rt.socket, "split-window"), false)
			if !errors.Is(err, tc.want) || errors.Is(err, runtime.ErrNoProcessStarted) != tc.proved {
				t.Fatalf("create pane returned %v with proof %t, want %v with proof %t",
					err, errors.Is(err, runtime.ErrNoProcessStarted), tc.want, tc.proved)
			}
		})
	}
}

func TestTaskStartPermitRefusalDoesNotCreateAPane(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"direct", "ordered"} {
		t.Run(name, func(t *testing.T) {
			rt := &Runtime{run: func(_ context.Context, argv []string) (result, error) {
				switch {
				case verb(argv) == "set-option":
					return result{}, nil
				case verb(argv) == "if-shell" && strings.Contains(strings.Join(argv, " "), "display-message -p revoked"):
					return result{stdout: "revoked"}, nil
				default:
					t.Fatalf("the expired task start permit let tmux run %s", verb(argv))
					return result{}, nil
				}
			}}
			spec := runtime.SpawnSpec{
				Issue: "TEST-1",
				IssueProcessStart: func(context.Context) error {
					return runtime.ErrProcessStartStopped
				},
			}
			if name == "ordered" {
				spec.OrderProcessStart = func(context.Context, string, func(context.Context) (bool, error)) (runtime.FinishProcessStart, error) {
					return func(func(context.Context) error) {}, nil
				}
			}
			_, err := rt.createPane(t.Context(), spec, tmuxArgv(rt.socket, "split-window"), false)
			if !errors.Is(err, runtime.ErrNoProcessStarted) || !errors.Is(err, runtime.ErrProcessStartStopped) {
				t.Fatalf("the refused start permit returned %v, want a witnessed refusal", err)
			}
		})
	}
}

func TestArchitectStopAtTmuxCreation(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"new-window", "split-window", "recreated session"} {
		t.Run(name, func(t *testing.T) {
			split := name == "split-window"
			verbWanted, wantChecks := "new-window", 2
			if split {
				verbWanted = "split-window"
			}
			vanished := name == "recreated session"
			if vanished {
				wantChecks++
			}
			g := newRig(t)
			ctx := t.Context()
			const key = "TEST-1"
			if split {
				g.rt.markers = append(g.rt.markers, "sleep 60")
				if _, err := g.rt.openPane(ctx, g.spec(key, key, claim.RoleTester), "", paneCommand(nil, "exec sleep 60"), runtime.TmuxLocator{}); err != nil {
					t.Fatal(err)
				}
			}
			spec := g.spec(key, key, claim.RoleArchitect)
			var revoke func(context.Context) (bool, error)
			var checked, finished int
			spec.CheckProcessStart = func(context.Context) error {
				checked++
				return nil
			}
			spec.OrderProcessStart = func(_ context.Context, issue string, cut func(context.Context) (bool, error)) (runtime.FinishProcessStart, error) {
				if issue != key || checked == 0 || cut == nil {
					t.Fatalf("unexpected start for %q after %d checks", issue, checked)
				}
				revoke = cut
				return func(unknown func(context.Context) error) {
					if unknown != nil {
						t.Error("the server confirmed the outcome")
					}
					finished++
				}, nil
			}
			run := g.rt.run
			stopFirst := true
			var creates int
			g.rt.run = func(call context.Context, argv []string) (result, error) {
				if vanished && verb(argv) == "has-session" {
					vanished = false
					return result{}, nil
				}
				if verb(argv) != "if-shell" || !strings.Contains(strings.Join(argv, " "), verbWanted) {
					return run(call, argv)
				}
				creates++
				if stopFirst {
					if stopped, err := revoke(ctx); err != nil || !stopped {
						t.Fatalf("stop before %s = %t, %v", verbWanted, stopped, err)
					}
					res, err := run(context.WithoutCancel(call), argv)
					if err != nil || res.exitCode != 0 || strings.TrimSpace(res.stdout) != "legion-start-refused" {
						t.Fatalf("the revoked command reached tmux and got %+v, %v", res, err)
					}
					return res, nil
				}
				res, err := run(call, argv)
				if stopped, stopErr := revoke(ctx); stopErr != nil || stopped {
					t.Fatalf("stop after %s = %t, %v", verbWanted, stopped, stopErr)
				}
				return res, err
			}
			pane := paneCommand([]string{"-e", "VALUE=a'b $HOME; #{}\nnext"}, `test "$VALUE" = "a'b \$HOME; #{}
next" && exec sleep 60`)
			if _, err := g.rt.openPane(ctx, spec, "", pane, runtime.TmuxLocator{}); !errors.Is(err, runtime.ErrProcessStartStopped) {
				t.Fatalf("delayed %s = %v, want a refusal from the server", verbWanted, err)
			}
			if panes, err := g.tmux("list-panes", "-a", "-F", "#{pane_id}"); split && (err != nil || strings.Count(panes, "%") != 1) || !split && err == nil {
				t.Fatalf("after refusal, tmux panes = %q, %v", panes, err)
			}
			stopFirst = false
			loc, err := g.rt.openPane(ctx, spec, "", pane, runtime.TmuxLocator{})
			if err != nil || loc.Tmux == nil || loc.Incarnation == "" || checked != wantChecks || finished != 2 || creates != 2 {
				t.Fatalf("created first = %+v, %v, checks %d, finishes %d, creates %d", loc, err, checked, finished, creates)
			}
		})
	}
}

func TestLostArchitectPaneReplyReapsOnlyThatStart(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	ctx := t.Context()
	const key = "TEST-1"
	peer, err := g.rt.openPane(ctx, g.spec(key, key, claim.RoleTester), "", paneCommand(nil, "exec sleep 60"), runtime.TmuxLocator{})
	if err != nil {
		t.Fatal(err)
	}
	g.rt.markers = append(g.rt.markers, "sleep 60")
	spec := g.spec(key, key, claim.RoleArchitect)
	finished := false
	spec.OrderProcessStart = func(context.Context, string, func(context.Context) (bool, error)) (runtime.FinishProcessStart, error) {
		return func(unresolved func(context.Context) error) { finished = unresolved == nil }, nil
	}
	run := g.rt.run
	var lost bool
	g.rt.run = func(ctx context.Context, argv []string) (result, error) {
		res, err := run(ctx, argv)
		if verb(argv) == "if-shell" && strings.Contains(strings.Join(argv, " "), "split-window") {
			if err != nil || res.exitCode != 0 || len(strings.Fields(res.stdout)) != 2 {
				t.Fatalf("no physical split to lose the reply of: %+v, %v", res, err)
			}
			lost = true
			return result{}, nil
		}
		return res, err
	}
	if _, err := g.rt.openPane(ctx, spec, "", paneCommand(nil, "exec sleep 60"), runtime.TmuxLocator{}); err == nil || errors.Is(err, runtime.ErrProcessStartStopped) || !lost || !finished {
		t.Fatalf("lost reply = %v, lost %t, cleanup confirmed %t", err, lost, finished)
	}
	if panes := g.mustTmux("list-panes", "-a", "-F", "#{pane_id}"); panes != peer.Tmux.Pane {
		t.Fatalf("after the lost reply tmux has panes %q, want only %s", panes, peer.Tmux.Pane)
	}
}

func TestLostPaneReplySettlesWhenItsTmuxTargetDisappears(t *testing.T) {
	t.Parallel()
	gone := result{exitCode: 1, stderr: "no server running on /tmp/tmux-1000/legion-test"}
	consumed := result{stdout: "consumed\n"}
	killed := result{exitCode: -1, signal: "signal: killed", stderr: gone.stderr}
	for _, tc := range []struct {
		name           string
		revoke, listed result
		unresolved     bool
	}{
		{"server disappeared", gone, gone, false},
		{"session disappeared", result{exitCode: 1, stderr: "can't find session: legion-test"}, result{stdout: "listed\n"}, false},
		{"server disappeared before listing", consumed, gone, false},
		{"revocation client killed", killed, gone, true},
		{"listing client killed", consumed, killed, true},
		{"no revocation reply", result{}, gone, true},
		{"no listing reply", consumed, result{}, true},
		{"permission denied", result{exitCode: 1, stderr: "permission denied"}, gone, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &Runtime{socket: "legion-test"}
			r.run = func(_ context.Context, argv []string) (result, error) {
				switch verb(argv) {
				case "if-shell":
					return tc.revoke, nil
				case "list-panes":
					return tc.listed, nil
				default:
					t.Fatalf("unexpected command during cleanup: %q", argv)
					return result{}, nil
				}
			}
			if err := r.recoverPane(t.Context(), "@legion_start_test"); (err != nil) != tc.unresolved {
				t.Fatalf("lost pane reply cleanup = %v, want unresolved %t", err, tc.unresolved)
			}
		})
	}
}
