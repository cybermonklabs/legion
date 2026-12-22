package launcher

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/vwsclient"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
)

type moveVWSFake struct {
	requests    []*vwsv1.MoveBaseRequest
	busy        bool
	status      *vwsv1.StatusResult
	busyMessage string
}

type waitingMoveStatus struct {
	*moveVWSFake
	started, release chan struct{}
}

func (f waitingMoveStatus) Status(ctx context.Context) (*vwsv1.StatusResult, error) {
	close(f.started)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-f.release:
		return f.moveVWSFake.Status(ctx)
	}
}

func (f *moveVWSFake) Status(context.Context) (*vwsv1.StatusResult, error) {
	return f.status, nil
}
func (f *moveVWSFake) MoveBase(_ context.Context, request *vwsv1.MoveBaseRequest) (*vwsv1.MoveBaseResult, error) {
	f.requests = append(f.requests, request)
	if f.busy {
		message := f.busyMessage
		if message == "" {
			message = request.GetWorkspacePath() + " is in use"
		}
		return nil, &vwsclient.Error{Code: vwsv1.Error_BUSY, Message: message}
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
			m := &workspaceMover{client: fake, dir: t.TempDir(), logf: func(s string, args ...any) { fmt.Fprintf(log, s+"\n", args...) },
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
				list := []string{"file", "list", "--ignore-working-copy", "--color=never", "-T",
					`if(file_type == "git-submodule" || file_type == "conflict", json(path) ++ "\n")`}
				want = append(want, list, append(slices.Clone(list), "-r", base), []string{"workspace", "update-base", "--base", fork})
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
				if len(fake.requests) != 1 || len(fake.requests[0].CarryPaths) != 1 || string(fake.requests[0].CarryPaths[0]) != ".lake/build" || result.Carried != 1 {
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
	mover := &workspaceMover{client: fake, dir: t.TempDir(), managers: managers,
		logf: func(s string, args ...any) { fmt.Fprintf(out, s+"\n", args...) },
		jj: func(_ context.Context, args ...string) (string, error) {
			if args[0] == "file" {
				return "", nil
			}
			return `{"base_commit":"` + strings.Repeat("a", 40) + `","fork_point":"` + strings.Repeat("b", 40) + `","carry":[]}`, nil
		},
	}
	result, err := mover.execute(context.Background())
	if err != nil || result.Commit != "" || len(fake.requests) != 1 {
		t.Fatalf("busy move = %+v, %v, requests %d", result, err, len(fake.requests))
	}
	if log := out.String(); !strings.Contains(log, mover.dir+" is in use") || !strings.Contains(log, "holder identity unavailable (other process namespace)") {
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
	m := &workspaceMover{client: fake, dir: t.TempDir(), logf: func(string, ...any) {}, jj: func(_ context.Context, args ...string) (string, error) {
		if len(args) > 1 && args[1] == "update-base" {
			return "", errors.New("update failed")
		}
		if args[0] == "file" {
			return "", nil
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
			fake := &moveVWSFake{status: &vwsv1.StatusResult{State: vwsv1.StatusResult_READY,
				Mounts: []*vwsv1.MountStatus{{WorkspacePath: tc.path, UpperEntries: tc.entries, CommitId: bytes.Repeat([]byte{0xaa}, 20)}}}}
			mover := &workspaceMover{client: fake, dir: "/vws/workspaces/o/r/issue-1", managers: []*manager{owner}, logf: func(string, ...any) {},
				jj: func(context.Context, ...string) (string, error) { return strings.Repeat("b", 40) + "\n", nil }}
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

func TestMoveRefusalDoesNotRequestAnotherWindowAtNextPoll(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	owner := &manager{writer: shimwire.NewWriter(&out), movesSupported: true}
	dir := t.TempDir()
	fake := &moveVWSFake{status: &vwsv1.StatusResult{State: vwsv1.StatusResult_READY,
		Mounts: []*vwsv1.MountStatus{{WorkspacePath: dir, UpperEntries: 10000, CommitId: bytes.Repeat([]byte{0xaa}, 20)}}}}
	mover := &workspaceMover{client: fake, dir: dir, managers: []*manager{owner}, logf: func(string, ...any) {}, jj: func(_ context.Context, args ...string) (string, error) {
		if args[0] == "log" {
			return strings.Repeat("b", 40) + "\n", nil
		}
		return "", errors.New("refused before replacement")
	}}
	mover.poll(t.Context())
	if out.Len() == 0 {
		t.Fatal("fixture did not request its initial move window")
	}
	out.Reset()
	result, err := mover.execute(t.Context())
	if err != nil || result.Commit != "" || len(fake.requests) != 0 {
		t.Fatalf("expected retryable refusal before replacement: %+v, %v", result, err)
	}
	mover.poll(t.Context())
	if out.Len() != 0 {
		t.Fatalf("refusal immediately requested another role restart: %s", out.String())
	}
	mover.retryAfter = time.Now().Add(-time.Second)
	mover.poll(t.Context())
	if out.Len() == 0 {
		t.Fatal("eligible move was permanently suppressed after the retry delay")
	}
}

func TestMoveWindowNotRequestedWhenForkPointMatchesBase(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	dir := t.TempDir()
	owner := &manager{writer: shimwire.NewWriter(&out), movesSupported: true}
	fake := &moveVWSFake{status: &vwsv1.StatusResult{State: vwsv1.StatusResult_READY,
		Mounts: []*vwsv1.MountStatus{{WorkspacePath: dir, UpperEntries: 10000, CommitId: bytes.Repeat([]byte{0xaa}, 20)}}}}
	fork := strings.Repeat("a", 40)
	mover := &workspaceMover{client: fake, dir: dir, managers: []*manager{owner}, logf: func(string, ...any) {}, jj: func(_ context.Context, args ...string) (string, error) {
		if !slices.Contains(args, "--ignore-working-copy") {
			t.Fatalf("poll did not disable snapshotting: %q", args)
		}
		if !slices.Contains(args, "--color=never") {
			return "\x1b[33m" + fork + "\x1b[0m\n", nil
		}
		return fork + "\n", nil
	}}
	mover.poll(t.Context())
	if out.Len() != 0 {
		t.Fatalf("unchanged base requested a disruptive move: %s", out.String())
	}
	fork = strings.Repeat("b", 40)
	mover.poll(t.Context())
	if out.Len() == 0 {
		t.Fatal("changed fork point did not request a window")
	}
}

func TestMoveSkippedInsideWindowDelaysRetry(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	dir := t.TempDir()
	owner := &manager{writer: shimwire.NewWriter(&out), movesSupported: true}
	fake := &moveVWSFake{status: &vwsv1.StatusResult{State: vwsv1.StatusResult_READY,
		Mounts: []*vwsv1.MountStatus{{WorkspacePath: dir, UpperEntries: 10000, CommitId: bytes.Repeat([]byte{0xaa}, 20)}}}}
	fork := strings.Repeat("b", 40)
	mover := &workspaceMover{client: fake, dir: dir, managers: []*manager{owner}, logf: func(string, ...any) {}, jj: func(_ context.Context, args ...string) (string, error) {
		switch args[0] {
		case "log":
			return fork + "\n", nil
		case "workspace":
			return fmt.Sprintf(`{"base_commit":%q,"fork_point":%q}`, fork, fork), nil
		default:
			return "", nil
		}
	}}
	mover.poll(t.Context())
	if out.Len() == 0 {
		t.Fatal("fixture did not request its initial move window")
	}
	out.Reset()
	if result, err := mover.execute(t.Context()); err != nil || result.Commit != fork || len(fake.requests) != 0 {
		t.Fatalf("expected an unchanged-base completion, got %+v, %v", result, err)
	}
	mover.poll(t.Context())
	if out.Len() != 0 {
		t.Fatalf("no-op completion immediately requested another window: %s", out.String())
	}
}

func TestMoveRefusalInvalidatesInFlightPoll(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	dir := t.TempDir()
	owner := &manager{writer: shimwire.NewWriter(&out), movesSupported: true}
	fake := waitingMoveStatus{
		moveVWSFake: &moveVWSFake{status: &vwsv1.StatusResult{State: vwsv1.StatusResult_READY,
			Mounts: []*vwsv1.MountStatus{{WorkspacePath: dir, UpperEntries: 10000, CommitId: bytes.Repeat([]byte{0xaa}, 20)}}}},
		started: make(chan struct{}), release: make(chan struct{}),
	}
	graphReads := 0
	mover := &workspaceMover{client: fake, dir: dir, managers: []*manager{owner}, logf: func(string, ...any) {}, jj: func(_ context.Context, args ...string) (string, error) {
		if args[0] == "log" {
			graphReads++
			return strings.Repeat("b", 40) + "\n", nil
		}
		return "", errors.New("refused before replacement")
	}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		mover.poll(t.Context())
	}()
	<-fake.started
	result, err := mover.execute(t.Context())
	close(fake.release)
	<-done
	if err != nil || result.Commit != "" {
		t.Fatalf("expected a safe refusal, got %+v, %v", result, err)
	}
	if graphReads != 1 {
		t.Fatalf("poll never obtained a changed fork point: %d graph reads", graphReads)
	}
	if out.Len() != 0 {
		t.Fatalf("a poll that started before the refusal sent a stale window: %s", out.String())
	}
}

func TestMoveStaleGrantDoesNotStartAnotherAttempt(t *testing.T) {
	t.Parallel()
	preflights := 0
	mover := &workspaceMover{logf: func(string, ...any) {}, jj: func(_ context.Context, _ ...string) (string, error) {
		preflights++
		return "", errors.New("refused before replacement")
	}}
	for range 2 {
		if result, err := mover.execute(t.Context()); err != nil || result.Commit != "" {
			t.Fatalf("expected empty safe completion, got %+v, %v", result, err)
		}
	}
	if preflights != 1 {
		t.Fatalf("stale grant started preflight again: %d attempts", preflights)
	}
}

// The replacement models the sidecar's implicit root metadata and explicit carries.
type replacingMoveClient struct {
	moveVWSFake
	dir string
}

func (f *replacingMoveClient) MoveBase(_ context.Context, req *vwsv1.MoveBaseRequest) (*vwsv1.MoveBaseResult, error) {
	f.requests = append(f.requests, req)
	stage := f.dir + "-replacement"
	if err := os.Mkdir(stage, 0700); err != nil {
		return nil, err
	}
	carried := uint64(len(req.CarryPaths))
	for _, name := range []string{".jj", ".git"} {
		if err := os.Rename(filepath.Join(f.dir, name), filepath.Join(stage, name)); err == nil {
			carried++
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	for _, path := range req.CarryPaths {
		if err := os.Rename(filepath.Join(f.dir, string(path)), filepath.Join(stage, string(path))); err != nil {
			return nil, err
		}
	}
	if err := os.RemoveAll(f.dir); err != nil {
		return nil, err
	}
	if err := os.Rename(stage, f.dir); err != nil {
		return nil, err
	}
	return &vwsv1.MoveBaseResult{Carried: carried}, nil
}
func TestMovePreservesWorkingCopyMetadata(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, ".jj", "working_copy", "vws_state")
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("registered workspace"), 0600); err != nil {
		t.Fatal(err)
	}
	client := &replacingMoveClient{dir: dir}
	m := &workspaceMover{dir: dir, client: client, logf: t.Logf, jj: func(_ context.Context, args ...string) (string, error) {
		if len(args) > 1 && args[1] == "update-base" {
			_, err := os.ReadFile(file)
			return "", err
		}
		if args[0] == "file" {
			return "", nil
		}
		return `{"base_commit":"` + strings.Repeat("a", 40) + `","fork_point":"` + strings.Repeat("b", 40) + `","carry":[]}`, nil
	}}
	result, err := m.execute(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(client.requests) != 1 || len(client.requests[0].GetCarryPaths()) != 0 {
		t.Fatalf("launcher must leave metadata to the sidecar: %+v", client.requests)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "registered workspace" || result.Commit != strings.Repeat("b", 40) {
		t.Fatalf("metadata=%q, %v; move=%+v", data, err, result)
	}
}
func TestMoveRefusesInvalidUTF8BeforeReplacement(t *testing.T) {
	t.Parallel()
	for _, name := range []string{string([]byte{'n', 255}), filepath.Join("ignored", string([]byte{'d', 255}), "edit")} {
		t.Run(fmt.Sprintf("%x", name), func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(dir, ".jj"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte("only copy of an edit"), 0600); err != nil {
				t.Fatal(err)
			}
			client := &replacingMoveClient{dir: dir}
			var log strings.Builder
			m := &workspaceMover{dir: dir, client: client, logf: func(s string, args ...any) { fmt.Fprintf(&log, s, args...) }, jj: func(_ context.Context, args ...string) (string, error) {
				if args[0] == "file" {
					return "", nil
				}
				return `{"base_commit":"` + strings.Repeat("a", 40) + `","fork_point":"` + strings.Repeat("b", 40) + `","carry":[]}`, nil
			}}
			result, err := m.execute(t.Context())
			data, readErr := os.ReadFile(file)
			if err != nil || result.Commit != "" || len(client.requests) != 0 || readErr != nil || string(data) != "only copy of an edit" || !strings.Contains(log.String(), "invalid UTF-8") {
				t.Fatalf("result=%+v err=%v requests=%d data=%q read=%v log=%s", result, err, len(client.requests), data, readErr, log.String())
			}
		})
	}
}

func TestMoveRetainsPathsJJDoesNotSnapshot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ path, gitlinks, baseGitlinks, carry, want string }{
		{"vendor/project/.git/objects/local", "", "", "", "nested working-copy metadata"},
		{"scratch/project/.jj/work", "", "", "", "nested working-copy metadata"},
		{"vendor/module/local", "\"vendor/module\"\n", "", "", "populated submodule"},
		{"vendor/lower-only/local", "", "\"vendor/lower-only\"\n", "", "populated submodule"},
		{"ignored/project/.git/objects/local", "", "", `"ignored"`, ""},
	} {
		t.Run(tc.path, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, tc.path)
			if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte("only copy"), 0600); err != nil {
				t.Fatal(err)
			}
			client := &replacingMoveClient{dir: dir}
			var log strings.Builder
			m := &workspaceMover{dir: dir, client: client, logf: func(s string, args ...any) { fmt.Fprintf(&log, s, args...) }, jj: func(_ context.Context, args ...string) (string, error) {
				if args[0] == "file" {
					if slices.Contains(args, strings.Repeat("a", 40)) {
						return tc.baseGitlinks, nil
					}
					return tc.gitlinks, nil
				}
				return `{"base_commit":"` + strings.Repeat("a", 40) + `","fork_point":"` + strings.Repeat("b", 40) + `","carry":[` + tc.carry + `]}`, nil
			}}
			result, err := m.execute(t.Context())
			data, readErr := os.ReadFile(file)
			if err != nil || readErr != nil || string(data) != "only copy" {
				t.Fatalf("move lost working-copy bytes: result=%+v err=%v data=%q read=%v log=%s", result, err, data, readErr, log.String())
			}
			if tc.want == "" {
				if len(client.requests) != 1 || result.Commit == "" {
					t.Fatalf("whole-directory carry should move: %+v log=%s", result, log.String())
				}
			} else if len(client.requests) != 0 || result.Commit != "" || !strings.Contains(log.String(), tc.want) {
				t.Fatalf("unsafe move not refused before replacement: %+v log=%s", result, log.String())
			}
		})
	}
}

func TestMoveResourceBusyDoesNotNameAMountHolder(t *testing.T) {
	t.Parallel()
	var log strings.Builder
	fake := &moveVWSFake{busy: true, busyMessage: "loading lower exhausted its index budget"}
	m := &workspaceMover{dir: t.TempDir(), client: fake, logf: func(s string, args ...any) { fmt.Fprintf(&log, s, args...) }, jj: func(_ context.Context, args ...string) (string, error) {
		if args[0] == "file" {
			return "", nil
		}
		return `{"base_commit":"` + strings.Repeat("a", 40) + `","fork_point":"` + strings.Repeat("b", 40) + `"}`, nil
	}}
	result, err := m.execute(t.Context())
	if err != nil || result.Commit != "" || len(fake.requests) != 1 || !strings.Contains(log.String(), fake.busyMessage) || strings.Contains(log.String(), "holder identity") {
		t.Fatalf("resource refusal = %+v %v; log=%s", result, err, log.String())
	}
}

func TestMoveNameInspectionFailsClosed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Symlink("/does/not/exist", filepath.Join(dir, "ordinary-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "empty-module"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := movePathNames(t.Context(), dir, nil, "\"empty-module\"\n"); err != nil {
		t.Fatalf("empty gitlink directory has no data to protect: %v", err)
	}
	if err := movePathNames(t.Context(), dir, nil, "\"../outside\"\n"); err == nil {
		t.Fatal("accepted an escaping jj path")
	}
	if err := movePathNames(t.Context(), dir, nil, `"partial`); err == nil {
		t.Fatal("accepted incomplete submodule evidence")
	}
	if err := movePathNames(t.Context(), dir, nil, ""); err != nil {
		t.Fatalf("link was followed: %v", err)
	}
	if err := movePathNames(t.Context(), filepath.Join(dir, "absent"), nil, ""); err == nil {
		t.Fatal("unreadable walk accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := movePathNames(ctx, dir, nil, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled walk accepted: %v", err)
	}
}
