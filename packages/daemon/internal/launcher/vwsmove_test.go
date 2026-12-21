package launcher

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/vwsclient"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
)

type moveVWSFake struct {
	requests []*vwsv1.MoveBaseRequest
	busy     bool
	status   *vwsv1.StatusResult
}

func (f *moveVWSFake) Status(context.Context) (*vwsv1.StatusResult, error) {
	return f.status, nil
}
func (f *moveVWSFake) MoveBase(_ context.Context, request *vwsv1.MoveBaseRequest) (*vwsv1.MoveBaseResult, error) {
	f.requests = append(f.requests, request)
	if f.busy {
		return nil, &vwsclient.Error{Code: vwsv1.Error_BUSY, Message: "holder pid 812 session held-session"}
	}
	return &vwsv1.MoveBaseResult{Carried: 1}, nil
}

func TestMoveSkippedWhenBaseIsForkPoint(t *testing.T) {
	t.Parallel()
	for _, same := range []bool{true, false} {
		t.Run(map[bool]string{true: "same", false: "changed"}[same], func(t *testing.T) {
			fake := &moveVWSFake{}
			log := &lockedBuffer{}
			base, fork := strings.Repeat("a", 40), strings.Repeat("b", 40)
			if same {
				fork = base
			}
			var commands [][]string
			m := &workspaceMover{client: fake, dir: "/vws/workspaces/o/r/issue-1", logf: func(s string, args ...any) { fmt.Fprintf(log, s+"\n", args...) },
				jj: func(_ context.Context, args ...string) (string, error) {
					commands = append(commands, args)
					if reflect.DeepEqual(args, []string{"workspace", "vws-status", "--json"}) {
						return `{"base_commit":"` + base + `","fork_point":"` + fork + `","carry":[".lake/build"]}`, nil
					}
					return "", nil
				},
			}
			result, err := m.move(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			want := [][]string{{"status"}, {"workspace", "vws-status", "--json"}}
			if !same {
				want = append(want, []string{"workspace", "update-base", "--base", fork})
			}
			if !reflect.DeepEqual(commands, want) {
				t.Fatalf("commands = %v, want %v", commands, want)
			}
			if result.Commit != fork {
				t.Fatalf("result = %+v", result)
			}
			if same && len(fake.requests) != 0 {
				t.Fatal("moved unchanged base")
			}
			if !same {
				if len(fake.requests) != 1 || string(fake.requests[0].CarryPaths[0]) != ".lake/build" || result.Carried != 1 {
					t.Fatalf("move = %v, result %+v", fake.requests, result)
				}
				if !strings.Contains(log.String(), "launcher: workspace moved to "+fork) {
					t.Fatalf("log = %s", log.String())
				}
			}
		})
	}
}

func TestMoveRefusedLeavesRolesRunning(t *testing.T) {
	t.Parallel()
	out := &lockedBuffer{}
	managers, err := newManagers(Config{Role: "tester", PrivateDir: t.TempDir(), StopGrace: time.Second, Stderr: out}, &pidGuard{})
	if err != nil {
		t.Fatal(err)
	}
	role := managers[0]
	start := func(gen uint64) {
		t.Helper()
		got := role.start(context.Background(), shimwire.LauncherStart{ID: fmt.Sprint(gen), Generation: gen, Argv: []string{"/bin/sleep", "600"}}, startMark{})
		if !got.OK {
			t.Fatal(got)
		}
	}
	start(1)
	t.Cleanup(role.stopActive)
	fake := &moveVWSFake{busy: true}
	mover := &workspaceMover{client: fake, dir: "/vws/workspaces/o/r/issue-1", managers: managers,
		logf: func(s string, args ...any) { fmt.Fprintf(out, s+"\n", args...) },
		jj: func(_ context.Context, args ...string) (string, error) {
			return `{"base_commit":"` + strings.Repeat("a", 40) + `","fork_point":"` + strings.Repeat("b", 40) + `","carry":[]}`, nil
		},
	}
	result, err := mover.execute(context.Background())
	if err != nil || result.Commit != "" || len(fake.requests) != 1 {
		t.Fatalf("busy move = %+v, %v, requests %d", result, err, len(fake.requests))
	}
	if !strings.Contains(out.String(), "holder pid 812 session held-session") {
		t.Fatalf("log = %s", out.String())
	}
	role.mu.Lock()
	stopped := role.child == nil
	role.mu.Unlock()
	if !stopped {
		t.Fatal("move did not end the old generation")
	}
	start(2)
	role.mu.Lock()
	process := role.child.process
	role.mu.Unlock()
	if err := process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("resumed process is not running: %v", err)
	}
}

func TestMoveUpdateFailureKeepsRolesStopped(t *testing.T) {
	t.Parallel()
	fake := &moveVWSFake{}
	m := &workspaceMover{client: fake, dir: "/vws/workspaces/o/r/issue-1", logf: func(string, ...any) {}, jj: func(_ context.Context, args ...string) (string, error) {
		if len(args) > 1 && args[1] == "update-base" {
			return "", errors.New("update failed")
		}
		return `{"base_commit":"` + strings.Repeat("a", 40) + `","fork_point":"` + strings.Repeat("b", 40) + `","carry":[]}`, nil
	}}
	if _, err := m.execute(context.Background()); err == nil || !strings.Contains(err.Error(), "update failed") {
		t.Fatalf("execute = %v", err)
	}
	if _, err := m.execute(context.Background()); err == nil {
		t.Fatal("repeated move escaped the failed reconciliation barrier")
	}
}

func TestMoveWindowRequiresThresholdAndDaemonSupport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		entries   uint64
		supported bool
		path      string
		want      bool
	}{
		{"below", 9999, true, "/vws/workspaces/o/r/issue-1", false},
		{"boundary", 10000, true, "/vws/workspaces/o/r/issue-1", true},
		{"older daemon", 10000, false, "/vws/workspaces/o/r/issue-1", false},
		{"other mount", 10000, true, "/vws/workspaces/o/r/issue-2", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			owner := &manager{writer: shimwire.NewWriter(&out), movesSupported: tc.supported}
			fake := &moveVWSFake{status: &vwsv1.StatusResult{State: vwsv1.StatusResult_READY, Mounts: []*vwsv1.MountStatus{{WorkspacePath: tc.path, UpperEntries: tc.entries}}}}
			mover := &workspaceMover{client: fake, dir: "/vws/workspaces/o/r/issue-1", managers: []*manager{owner}, logf: func(string, ...any) {}}
			mover.poll(context.Background())
			if !tc.want {
				if out.Len() != 0 {
					t.Fatalf("unexpected window %s", out.String())
				}
				return
			}
			frame, err := shimwire.Decode(out.Bytes())
			if err != nil {
				t.Fatal(err)
			}
			window, ok := frame.(shimwire.WorkspaceMoveWindow)
			if !ok || window.Issue != "ISSUE-1" || window.UpperEntries != 10000 {
				t.Fatalf("window = %#v", frame)
			}
		})
	}
}

func TestMoveNeverRequestsWindowForCheckoutMount(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	owner := &manager{writer: shimwire.NewWriter(&out), movesSupported: true}
	fake := &moveVWSFake{status: &vwsv1.StatusResult{State: vwsv1.StatusResult_READY, Mounts: []*vwsv1.MountStatus{{WorkspacePath: "/vws/workspaces/o/r/issue-1", UpperEntries: 10000, Mode: vwsv1.Mode_CHECKOUT}}}}
	mover := &workspaceMover{client: fake, dir: "/vws/workspaces/o/r/issue-1", managers: []*manager{owner}, logf: func(string, ...any) {}}
	mover.poll(context.Background())
	if out.Len() != 0 {
		t.Fatalf("checkout requested a base move: %s", out.String())
	}
}
