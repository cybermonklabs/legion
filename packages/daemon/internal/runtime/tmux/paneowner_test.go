package tmux

import (
	"bufio"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type paneProc struct {
	uids        [4]int
	argv        []string
	parent      int
	ticks       uint64
	children    []int
	status      string
	statusErr   error
	childrenErr error
}

type paneUserServer struct {
	*fakeServerRuntime
	mu        sync.Mutex
	listed    bool
	panePID   int
	procs     map[int]paneProc
	kills     int
	killFails bool
	lingering bool
	reads     map[string]int
}

func paneUserAccount() paneuser.Account {
	return paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}
}

func newPaneUserServer(t *testing.T, paneUser bool, procs map[int]paneProc) *paneUserServer {
	t.Helper()
	f := newFakeServerRuntimeWith(t, nil, quietLog(), func(o *Options) {
		if paneUser {
			o.PaneUser = paneUserOf(t, paneUserAccount(), &recordingSwitch{}, "/usr/bin/sudo")
		}
	})
	s := &paneUserServer{fakeServerRuntime: f, listed: true, panePID: 4242, procs: procs, reads: map[string]int{}}
	f.run = func(_ context.Context, argv []string) (result, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		switch verb(argv) {
		case "list-panes":
			switch {
			case !slices.Contains(argv, "-t"):
				return result{exitCode: 1, stderr: "no server running on /tmp/tmux/legion-omp"}, nil
			case !s.listed:
				return result{exitCode: 1, stderr: "can't find pane: %1"}, nil
			}
			return result{stdout: fmt.Sprintf("%%1 %d\n", s.panePID)}, nil
		case "list-windows":
			return result{exitCode: 1, stderr: "no server running on /tmp/tmux/legion-omp"}, nil
		case "kill-pane":
			s.kills++
			if s.killFails {
				return result{exitCode: 1, stderr: "server not responding"}, nil
			}
			s.listed = false
			if !s.lingering {
				s.procs = map[int]paneProc{}
			}
			return result{}, nil
		}
		return result{exitCode: 1, stderr: "the fake tmux server answers no " + verb(argv)}, nil
	}
	f.readProc = func(path string) ([]byte, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.reads[path]++
		head, entry, _ := strings.Cut(strings.TrimPrefix(path, "/proc/"), "/")
		pid, err := strconv.Atoi(head)
		if err != nil {
			return nil, fs.ErrNotExist
		}
		p, ok := s.procs[pid]
		if !ok {
			return nil, fs.ErrNotExist
		}
		comm := filepath.Base(p.argv[0])
		switch entry {
		case "stat":
			return fmt.Appendf(nil, "%d (%s) S %d %d %d 0 -1 4194560 812 0 0 0 3 1 0 0 20 0 1 0 %d 8912896 486\n", pid, comm, p.parent, pid, pid, p.ticks), nil
		case "cmdline":
			return []byte(strings.Join(p.argv, "\x00") + "\x00"), nil
		case "status":
			if p.statusErr != nil {
				return nil, p.statusErr
			}
			if p.status != "" {
				return []byte(p.status), nil
			}
			return fmt.Appendf(nil, "Name:\t%s\nUid:\t%d\t%d\t%d\t%d\n", comm, p.uids[0], p.uids[1], p.uids[2], p.uids[3]), nil
		case fmt.Sprintf("task/%d/children", pid):
			if p.childrenErr != nil {
				return nil, p.childrenErr
			}
			var children strings.Builder
			for _, child := range p.children {
				fmt.Fprintf(&children, "%d ", child)
			}
			return []byte(children.String()), nil
		}
		return nil, fs.ErrNotExist
	}
	f.listProc = func(dir string) ([]string, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		head, entry, _ := strings.Cut(strings.TrimPrefix(dir, "/proc/"), "/")
		pid, err := strconv.Atoi(head)
		if _, ok := s.procs[pid]; err != nil || !ok || entry != "task" {
			return nil, fs.ErrNotExist
		}
		return []string{head}, nil
	}
	return s
}

const (
	paneToken = claim.Token("legion-omp-legion-1-architect")
	paneTicks = 1234567
)

func paneLocator() runtime.Locator {
	return runtime.Locator{
		Runtime: runtime.RuntimeTmux, Claim: paneToken, Incarnation: "4242:" + strconv.Itoa(paneTicks),
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"},
	}
}

func shimArgv() []string {
	return []string{"/opt/legion", "worker-shim", "--path", "/state/bin:/usr/bin", "--dir", "/state/workspaces/LEGION-1", "--connect", "unix:///s", "--", "omp", "--mode", "rpc"}
}

func sudoArgv() []string {
	return append([]string{"/usr/bin/sudo", "-n", "-E", "-H", "-u", "legion-pane", "--"}, shimArgv()...)
}

func same(uid int) [4]int { return [4]int{uid, uid, uid, uid} }

func (s *paneUserServer) reconcile(t *testing.T) error {
	t.Helper()
	loc := paneLocator()
	return s.ReconcileOrphans(context.Background(), []runtime.Known{{Claim: paneToken, Locator: &loc}}, 0)
}

func (s *paneUserServer) swept(t *testing.T) []runtime.Observation {
	t.Helper()
	out := make(chan runtime.Observation, 8)
	if !s.sweep(context.Background(), out) {
		t.Fatal("the sweep ended before it finished")
	}
	close(out)
	var got []runtime.Observation
	for obs := range out {
		got = append(got, obs)
	}
	return got
}

func (s *paneUserServer) read(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads[path]
}

func (s *paneUserServer) killed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.kills
}

func TestPaneUserCutoverStopsARetainedDaemonUserPane(t *testing.T) {
	t.Parallel()
	s := newPaneUserServer(t, true, map[int]paneProc{
		4242: {uids: same(os.Getuid()), argv: shimArgv(), parent: 1, ticks: paneTicks},
	})
	if err := s.reconcile(t); err != nil {
		t.Fatalf("the boot's reconciliation over a daemon-user pane = %v, want it replaced", err)
	}
	if got := s.killed(); got != 1 {
		t.Fatalf("the reconciliation sent %d kill-pane, want one for the daemon-user pane", got)
	}
	if err := s.CheckPaneUserHello(paneToken); err == nil {
		t.Error("the claim's hello is accepted while its pane waits for its relaunch as the pane user")
	}
	if err := s.reconcile(t); err != nil || s.killed() != 1 {
		t.Fatalf("a second reconciliation = %v after %d kill-pane, want nothing new before the sweep reports the replacement", err, s.killed())
	}
	got := s.swept(t)
	want := fmt.Sprintf("ran as uid %d, and runtime.tmux.pane_user is legion-pane (uid %d)", os.Getuid(), os.Getuid()+1)
	if len(got) != 1 || got[0].Locator.Incarnation != paneLocator().Incarnation || got[0].Kind != runtime.Gone || !got[0].Displaced ||
		!strings.Contains(got[0].Detail, want) {
		t.Fatalf("the sweep after the replacement reported %+v, want one Gone and Displaced observation of the old incarnation naming %q", got, want)
	}
	if again := s.swept(t); len(again) != 0 {
		t.Errorf("a second sweep reported %+v, want nothing: the replacement is reported once", again)
	}
}

func TestPaneUserCutoverKeepsAPaneBehindRootSudo(t *testing.T) {
	t.Parallel()
	pane := os.Getuid() + 1
	s := newPaneUserServer(t, true, map[int]paneProc{
		4242: {uids: [4]int{os.Getuid(), 0, 0, 0}, argv: sudoArgv(), parent: 1, ticks: paneTicks, children: []int{4243}},
		4243: {uids: same(0), argv: sudoArgv(), parent: 4242, ticks: paneTicks + 1, children: []int{4244}},
		4244: {uids: same(pane), argv: shimArgv(), parent: 4243, ticks: paneTicks + 2},
	})
	for range 2 {
		if err := s.reconcile(t); err != nil {
			t.Fatalf("the reconciliation over a pane-user shim behind root sudo = %v, want it confirmed", err)
		}
	}
	if got := s.killed(); got != 0 {
		t.Errorf("the reconciliation sent %d kill-pane over a pane whose shim runs as the pane user, want none", got)
	}
	if got := s.read("/proc/4244/status"); got != 1 {
		t.Errorf("the shim's status was read %d times over two reconciliations, want once: a confirmed pane is not read again", got)
	}
	if err := s.CheckPaneUserHello(paneToken); err != nil {
		t.Errorf("the hello of a confirmed pane-user pane = %v, want it accepted", err)
	}
	if got := s.swept(t); len(got) != 1 || got[0].Kind != runtime.Alive || got[0].Displaced {
		t.Errorf("the sweep over the confirmed pane reported %+v, want it alive", got)
	}
}

func TestPaneUserCutoverConfirmsTheShimOfARealPane(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "worker-shim"), []byte("echo $$\nread _\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pane := exec.Command("/bin/sh", "-c", "/bin/sh worker-shim; :", "omp")
	pane.Dir = dir
	hold, err := pane.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	said, err := pane.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := pane.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = hold.Close()
		_ = pane.Wait()
	})
	line, err := bufio.NewReader(said).ReadString('\n')
	if err != nil {
		t.Fatalf("the worker shim below pid %d said no pid of its own: %q, %v", pane.Process.Pid, line, err)
	}
	shim, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatal(err)
	}
	_, err = os.Stat(fmt.Sprintf("/proc/%d/task/%d/children", pane.Process.Pid, pane.Process.Pid))
	t.Logf("pane pid %d, worker shim pid %d; this kernel lists children in /proc/<pid>/task/<tid>/children: %t", pane.Process.Pid, shim, err == nil)

	account := paneuser.Account{Name: "legion-pane", UID: os.Getuid(), GID: os.Getgid(), Home: "/var/lib/legion-pane"}
	f := newFakeServerRuntimeWith(t, nil, quietLog(), func(o *Options) {
		o.PaneUser = paneUserOf(t, account, &recordingSwitch{}, "/usr/bin/sudo")
	})
	f.run = func(_ context.Context, argv []string) (result, error) {
		if verb(argv) == "list-panes" && slices.Contains(argv, "-t") {
			return result{stdout: fmt.Sprintf("%%1 %d\n", pane.Process.Pid)}, nil
		}
		return result{exitCode: 1, stderr: "no server running on /tmp/tmux/legion-omp"}, nil
	}
	var mu sync.Mutex
	reads := map[string]int{}
	f.readProc = func(path string) ([]byte, error) {
		body, err := os.ReadFile(path)
		if err == nil {
			mu.Lock()
			reads[path]++
			mu.Unlock()
		}
		return body, err
	}
	ticks, alive, err := f.startTicks(pane.Process.Pid)
	if err != nil || !alive {
		t.Fatalf("the start time of the pane's process %d = (%d, %t, %v)", pane.Process.Pid, ticks, alive, err)
	}
	loc := paneLocator()
	loc.Incarnation = fmt.Sprintf("%d:%d", pane.Process.Pid, ticks)

	if err := f.ReconcileOrphans(context.Background(), []runtime.Known{{Claim: paneToken, Locator: &loc}}, 0); err != nil {
		t.Fatalf("the reconciliation over a pane whose worker shim %d runs as uid %d = %v, want it confirmed", shim, account.UID, err)
	}
	if err := f.CheckPaneUserHello(paneToken); err != nil {
		t.Errorf("the hello of a pane whose worker shim runs as the pane user = %v, want it accepted", err)
	}
	if got := (&paneUserServer{fakeServerRuntime: f}).swept(t); len(got) != 1 || got[0].Kind != runtime.Alive || got[0].Displaced {
		t.Errorf("the sweep over the confirmed pane reported %+v, want it alive", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if reads[fmt.Sprintf("/proc/%d/status", shim)] == 0 {
		t.Errorf("the reconciliation never read the status of the worker shim %d", shim)
	}
}

func TestPaneUserCutoverReadsNoLaunchOfItsOwnAndNothingWithoutAPaneUser(t *testing.T) {
	t.Parallel()
	shell := []string{"/bin/sh", "-c", "exec /usr/bin/sudo -n -E -H -u legion-pane -- /opt/legion worker-shim -- omp"}
	launched := newPaneUserServer(t, true, map[int]paneProc{
		4242: {uids: same(os.Getuid()), argv: shell, parent: 1, ticks: paneTicks},
	})
	launched.track(paneLocator(), "LEGION-1", ghrepo.Repository{}, "", claim.RoleArchitect)
	daemonUser := newPaneUserServer(t, false, map[int]paneProc{
		4242: {uids: same(os.Getuid()), argv: shimArgv(), parent: 1, ticks: paneTicks},
	})
	for name, s := range map[string]*paneUserServer{"a launch of this runtime": launched, "a deployment with no pane user": daemonUser} {
		if err := s.reconcile(t); err != nil {
			t.Errorf("%s: the reconciliation = %v", name, err)
		}
		if s.killed() != 0 || s.read("/proc/4242/status") != 0 {
			t.Errorf("%s: the reconciliation sent %d kill-pane and read the pane's status %d times, want neither", name, s.killed(), s.read("/proc/4242/status"))
		}
		if err := s.CheckPaneUserHello(paneToken); err != nil {
			t.Errorf("%s: the hello = %v, want it accepted", name, err)
		}
	}
}

func TestPaneUserCutoverHoldsAPaneWhoseUserItCannotRead(t *testing.T) {
	t.Parallel()
	daemon, pane := os.Getuid(), os.Getuid()+1
	shell := []string{"/bin/sh", "-c", "exec /usr/bin/sudo -n -E -H -u legion-pane -- /opt/legion worker-shim -- omp"}
	for _, tc := range []struct {
		name  string
		procs map[int]paneProc
		says  string
	}{
		{name: "a shell that has not exec'd", procs: map[int]paneProc{
			4242: {uids: same(daemon), argv: shell, parent: 1, ticks: paneTicks},
		}, says: "found 0 worker shims"},
		{name: "a status it cannot read", procs: map[int]paneProc{
			4242: {uids: same(daemon), argv: shimArgv(), parent: 1, ticks: paneTicks, statusErr: fs.ErrPermission},
		}, says: "permission denied"},
		{name: "a status with no Uid line", procs: map[int]paneProc{
			4242: {argv: shimArgv(), parent: 1, ticks: paneTicks, status: "Name:\tlegion\n"},
		}, says: "no Uid line"},
		{name: "a malformed Uid line", procs: map[int]paneProc{
			4242: {argv: shimArgv(), parent: 1, ticks: paneTicks, status: "Uid:\t1000\t1000\n"},
		}, says: "holds 2 fields"},
		{name: "a shim with mixed uids", procs: map[int]paneProc{
			4242: {uids: [4]int{daemon, pane, pane, pane}, argv: shimArgv(), parent: 1, ticks: paneTicks},
		}, says: "do not agree"},
		{name: "two shims under sudo", procs: map[int]paneProc{
			4242: {uids: [4]int{daemon, 0, 0, 0}, argv: sudoArgv(), parent: 1, ticks: paneTicks, children: []int{4243, 4244}},
			4243: {uids: same(pane), argv: shimArgv(), parent: 4242, ticks: paneTicks + 1},
			4244: {uids: same(daemon), argv: shimArgv(), parent: 4242, ticks: paneTicks + 2},
		}, says: "found 2 worker shims"},
		{name: "a child list it cannot read", procs: map[int]paneProc{
			4242: {uids: [4]int{daemon, 0, 0, 0}, argv: sudoArgv(), parent: 1, ticks: paneTicks, childrenErr: fs.ErrPermission, children: []int{4243}},
			4243: {uids: same(pane), argv: shimArgv(), parent: 4242, ticks: paneTicks + 1},
		}, says: "permission denied"},
		{name: "a child that left its parent", procs: map[int]paneProc{
			4242: {uids: [4]int{daemon, 0, 0, 0}, argv: sudoArgv(), parent: 1, ticks: paneTicks, children: []int{4243}},
			4243: {uids: same(pane), argv: shimArgv(), parent: 9999, ticks: paneTicks + 1},
		}, says: "left its parent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newPaneUserServer(t, true, tc.procs)
			err := s.reconcile(t)
			if err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("the reconciliation = %v, want it to fail naming %q", err, tc.says)
			}
			if got := s.killed(); got != 0 {
				t.Errorf("the reconciliation sent %d kill-pane over a pane whose user it could not read, want none", got)
			}
			if err := s.CheckPaneUserHello(paneToken); err == nil {
				t.Error("the hello of a pane whose user was not read is accepted")
			}
			if got := s.swept(t); len(got) != 1 || got[0].Kind != runtime.Uncertain || got[0].Displaced {
				t.Errorf("the sweep over the unread pane reported %+v, want it Uncertain and nothing displaced", got)
			}
			s.mu.Lock()
			s.procs = map[int]paneProc{
				4242: {uids: [4]int{daemon, 0, 0, 0}, argv: sudoArgv(), parent: 1, ticks: paneTicks, children: []int{4243}},
				4243: {uids: same(pane), argv: shimArgv(), parent: 4242, ticks: paneTicks + 1},
			}
			s.mu.Unlock()
			if err := s.reconcile(t); err != nil {
				t.Fatalf("the reconciliation once the pane's shim reads as the pane user = %v, want it confirmed", err)
			}
			if got := s.killed(); got != 0 {
				t.Errorf("the reconciliations sent %d kill-pane over a pane that runs as the pane user, want none", got)
			}
			if err := s.CheckPaneUserHello(paneToken); err != nil {
				t.Errorf("the hello of the pane once confirmed = %v, want it accepted", err)
			}
			if got := s.swept(t); len(got) != 1 || got[0].Kind != runtime.Alive || got[0].Displaced {
				t.Errorf("the sweep over the pane once confirmed reported %+v, want it alive", got)
			}
		})
	}
}

func TestPaneUserCutoverNeverStopsAnotherIncarnation(t *testing.T) {
	t.Parallel()
	daemon := os.Getuid()
	for _, tc := range []struct {
		name   string
		adjust func(*paneUserServer)
		kind   runtime.ObservationKind
	}{
		{name: "the pane has gone", adjust: func(s *paneUserServer) { s.listed = false }, kind: runtime.Gone},
		{name: "another process took the pid", adjust: func(s *paneUserServer) {
			s.procs[4242] = paneProc{uids: same(daemon), argv: shimArgv(), parent: 1, ticks: paneTicks + 9}
		}, kind: runtime.NotRecordedProcess},
		{name: "the pane runs no harness", adjust: func(s *paneUserServer) {
			s.procs[4242] = paneProc{uids: same(daemon), argv: []string{"bash"}, parent: 1, ticks: paneTicks}
		}, kind: runtime.NotRecordedProcess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newPaneUserServer(t, true, map[int]paneProc{
				4242: {uids: same(daemon), argv: shimArgv(), parent: 1, ticks: paneTicks},
			})
			tc.adjust(s)
			if err := s.reconcile(t); err != nil {
				t.Fatalf("the reconciliation = %v, want the pane adopted for the sweep to judge", err)
			}
			if got := s.killed(); got != 0 {
				t.Errorf("the reconciliation sent %d kill-pane over a pane that is not the recorded process, want none", got)
			}
			if got := s.swept(t); len(got) != 1 || got[0].Kind != tc.kind || got[0].Displaced {
				t.Errorf("the sweep reported %+v, want one %s observation and nothing displaced", got, tc.kind)
			}
		})
	}
	t.Run("tmux cannot list the pane", func(t *testing.T) {
		t.Parallel()
		s := newPaneUserServer(t, true, map[int]paneProc{
			4242: {uids: same(daemon), argv: shimArgv(), parent: 1, ticks: paneTicks},
		})
		run := s.run
		s.run = func(ctx context.Context, argv []string) (result, error) {
			if verb(argv) == "list-panes" && slices.Contains(argv, "-t") {
				return result{exitCode: 1, stderr: "server not responding"}, nil
			}
			return run(ctx, argv)
		}
		if err := s.reconcile(t); err == nil || !strings.Contains(err.Error(), "server not responding") {
			t.Fatalf("the reconciliation = %v, want it to fail naming the listing", err)
		}
		if got := s.killed(); got != 0 {
			t.Errorf("the reconciliation sent %d kill-pane over a pane it could not list, want none", got)
		}
		if err := s.CheckPaneUserHello(paneToken); err == nil {
			t.Error("the hello of a pane tmux could not list is accepted")
		}
	})
}

func TestPaneUserCutoverDoesNotDisplaceAnUnconfirmedStop(t *testing.T) {
	t.Parallel()
	s := newPaneUserServer(t, true, map[int]paneProc{
		4242: {uids: same(os.Getuid()), argv: shimArgv(), parent: 1, ticks: paneTicks},
	})
	s.killFails = true
	if err := s.reconcile(t); err == nil || !strings.Contains(err.Error(), "server not responding") {
		t.Fatalf("the reconciliation whose kill-pane failed = %v, want it to fail naming the stop", err)
	}
	if err := s.CheckPaneUserHello(paneToken); err == nil {
		t.Error("the hello of a daemon-user pane whose stop failed is accepted")
	}
	if got := s.swept(t); len(got) != 1 || got[0].Kind != runtime.Uncertain || got[0].Displaced {
		t.Fatalf("the sweep after the failed stop reported %+v, want the pane Uncertain and nothing displaced", got)
	}
	s.mu.Lock()
	s.killFails = false
	s.mu.Unlock()
	if err := s.reconcile(t); err != nil {
		t.Fatalf("the reconciliation after the failed stop = %v, want the pane replaced", err)
	}
	if got := s.swept(t); len(got) != 1 || got[0].Kind != runtime.Gone || !got[0].Displaced {
		t.Errorf("the sweep after the replacement reported %+v, want it Gone and Displaced", got)
	}
}

func TestPaneUserCutoverReportsAReplacementOnlyOnceItsProcessEnded(t *testing.T) {
	t.Parallel()
	s := newPaneUserServer(t, true, map[int]paneProc{
		4242: {uids: same(os.Getuid()), argv: shimArgv(), parent: 1, ticks: paneTicks},
	})
	s.lingering = true
	if err := s.reconcile(t); err != nil {
		t.Fatalf("the reconciliation = %v", err)
	}
	if obs, err := s.Probe(context.Background(), paneLocator()); err != nil || obs.Kind != runtime.Uncertain || obs.Displaced {
		t.Fatalf("the probe of a stopped pane whose process still runs = (%+v, %v), want Uncertain", obs, err)
	}
	if got := s.swept(t); len(got) != 0 {
		t.Fatalf("the sweep while the stopped pane's process still runs reported %+v, want nothing", got)
	}
	s.mu.Lock()
	s.procs = map[int]paneProc{}
	s.mu.Unlock()
	if got := s.swept(t); len(got) != 1 || got[0].Kind != runtime.Gone || !got[0].Displaced {
		t.Errorf("the sweep once the process ended reported %+v, want it Gone and Displaced", got)
	}
}
