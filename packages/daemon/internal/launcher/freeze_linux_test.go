//go:build linux

package launcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func init() {
	guardKeep = append(guardKeep, "LEGION_TEST_FREEZER_CGROUP")
}

func TestRoleFreezerHoldsDetachedWriter(t *testing.T) {
	t.Parallel()
	root := os.Getenv("LEGION_TEST_FREEZER_CGROUP")
	if root == "" {
		skipOutsideCI(t, "set LEGION_TEST_FREEZER_CGROUP to a delegated cgroup v2 subtree")
	}
	if err := os.WriteFile(filepath.Join(root, "cgroup.procs"), []byte(strconv.Itoa(os.Getpid())), 0); err != nil {
		t.Fatalf("join the delegated freezer cgroup %s: %v", root, err)
	}
	group, err := newRoleCgroup(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = group.kill(); _ = group.remove() })
	log := filepath.Join(t.TempDir(), "writer")
	cmd := exec.Command("sh", "-c", `setsid sh -c 'while :; do echo "$$" >> "$1"; sleep 1; done' sh "$1" & wait`, "sh", log)
	cmd.SysProcAttr, err = roleNamespaceAttr(false)
	if err != nil {
		t.Fatal(err)
	}
	actorRoleNamespace(cmd.SysProcAttr)
	fd, err := group.attach(cmd.SysProcAttr)
	if err != nil {
		t.Fatal(err)
	}
	err = cmd.Start()
	_ = fd.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = group.kill(); _ = cmd.Wait() })
	read := func() []byte { body, _ := os.ReadFile(log); return body }
	grows := func(previous []byte) {
		t.Helper()
		testwait.Eventually(t, "the detached writer to append", func() bool { return len(read()) > len(previous) })
	}
	grows(nil)
	m := &manager{
		actor:           &actorControl{},
		child:           &child{group: group, generation: 7},
		transitionID:    "save",
		admissionClosed: true,
	}
	m.cfg.RefreshActorRole = func(_ context.Context, role string, generation uint64) error {
		if generation != 7 {
			t.Errorf("refresh %s generation %d, want generation 7", role, generation)
		}
		return errors.New("credential renewal unavailable")
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	grows(read()) // A process-group stop misses the same writer the freezer must hold.
	t.Log("control: stopping the process group did not stop the detached writer")
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if got := m.actorCommand(ctx, shimwire.LauncherFreeze{TransitionID: "save"}).(shimwire.LauncherTransitionResult); got.Error != "" || got.TransitionID != "save" {
		t.Fatalf("freeze answer = %+v", got)
	}
	before := read()
	if got := m.actorCommand(ctx, shimwire.LauncherThaw{TransitionID: "older"}).(shimwire.LauncherTransitionResult); got.Error == "" {
		t.Fatal("a stale transition thawed the role")
	}
	if got := m.actorCommand(ctx, shimwire.LauncherThaw{TransitionID: "save"}).(shimwire.LauncherTransitionResult); !strings.Contains(got.Error, "credential renewal unavailable") {
		t.Fatalf("thaw after failed credential refresh = %+v", got)
	}
	m.cfg.RefreshActorRole = nil
	if got := m.actorCommand(ctx, shimwire.LauncherThaw{TransitionID: "save"}).(shimwire.LauncherTransitionResult); !strings.Contains(got.Error, "refresh is not configured") {
		t.Fatalf("thaw without a credential refresh hook = %+v", got)
	}
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	<-timer.C
	if got := read(); !bytes.Equal(got, before) {
		t.Fatalf("detached writer changed while frozen: before=%q after=%q", before, got)
	}
	m.cfg.RefreshActorRole = func(context.Context, string, uint64) error { return nil }
	if got := m.actorCommand(ctx, shimwire.LauncherThaw{TransitionID: "save"}).(shimwire.LauncherTransitionResult); got.Error != "" {
		t.Fatalf("thaw answer = %+v", got)
	}
	grows(before)
	pid := strings.Fields(string(before))[0]
	for _, later := range strings.Fields(string(read())) {
		if later != pid {
			t.Fatalf("writer replaced: initial PID %s, later PID %s", pid, later)
		}
	}
	if err := group.setFrozen(ctx, true); err != nil {
		t.Fatal(err)
	}
	before = read()
	if err := group.kill(); err != nil {
		t.Fatal(err)
	}
	if err := group.waitEvent(ctx, "populated", "0"); err != nil {
		t.Fatal(err)
	}
	if got := read(); !bytes.Equal(got, before) {
		t.Fatalf("writer ran before being killed: before=%q after=%q", before, got)
	}
}

func TestActorNonceSurvivesAReconnectButNotAColdBoot(t *testing.T) {
	t.Parallel()
	actor := &actorControl{}
	oldRole, newRole := manager{actor: actor}, manager{actor: actor}
	coldLauncher := manager{actor: &actorControl{}}
	request := func(m *manager, cmd shimwire.LauncherNonce, want string) {
		t.Helper()
		got := m.actorCommand(context.Background(), cmd).(shimwire.LauncherNonceResult)
		if got.ID != cmd.ID || got.Error != "" || got.Value != want {
			t.Fatalf("nonce answer = %+v, want request %q and value %q", got, cmd.ID, want)
		}
	}
	nonce := "owner-value"
	request(&oldRole, shimwire.LauncherNonce{ID: "write", Value: &nonce}, nonce)
	request(&newRole, shimwire.LauncherNonce{ID: "read"}, nonce)
	request(&coldLauncher, shimwire.LauncherNonce{ID: "after-cold-boot"}, "")
}

func TestRestartWaitsForThePreviousRoleCgroupToEmpty(t *testing.T) {
	t.Parallel()
	group := &roleCgroup{path: t.TempDir()}
	eventPath := filepath.Join(group.path, "cgroup.events")
	if err := os.WriteFile(filepath.Join(group.path, "cgroup.kill"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	writePopulation := func(value string) {
		t.Helper()
		if err := os.WriteFile(eventPath, []byte("populated "+value+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writePopulation("1")
	launcher, shim := net.Pipe()
	t.Cleanup(func() { _ = shim.Close() })
	cmd := exec.Command("sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	active := &child{
		generation: 1, group: group, admission: newAdmissionLink(launcher),
		done: make(chan struct{}), dir: t.TempDir(),
	}
	m := &manager{
		actor: &actorControl{}, namespaced: true, child: active, transitionID: "recover",
		private: filepath.Join(t.TempDir(), "absent"), requests: make(map[string]request),
	}
	go m.wait(cmd, active)
	awaitClosed(t, active.done, "the failed generation's wait to report")
	if active.freezerErr == nil {
		t.Fatal("the populated cgroup was not recorded as a failed end")
	}

	ctx, cancel := context.WithTimeout(testwait.Context(t), 50*time.Millisecond)
	defer cancel()
	if err := m.changeFreeze(ctx, shimwire.TypeLauncherRestart, "recover"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("restart before the old cgroup emptied: %v, want it to refuse", err)
	}
	start := shimwire.LauncherStart{ID: "replacement", Generation: 2, Argv: []string{"sh"}}
	if got := m.start(testwait.Context(t), start, startMark{}); got.Error != "the actor role is fenced" {
		t.Fatalf("start before the old cgroup emptied = %+v, want it fenced", got)
	}

	writePopulation("0")
	if err := m.changeFreeze(testwait.Context(t), shimwire.TypeLauncherRestart, "recover"); err != nil {
		t.Fatalf("restart after the old cgroup emptied: %v", err)
	}
	if got := m.start(testwait.Context(t), start, startMark{}); !strings.HasPrefix(got.Error, "read the private directory:") {
		t.Fatalf("start after cgroup cleanup = %+v, want it to reach private directory setup", got)
	}
}

func TestAdmissionLinkCanRetryAfterALateReply(t *testing.T) {
	t.Parallel()
	launcher, shim := net.Pipe()
	t.Cleanup(func() { _ = shim.Close() })
	link := newAdmissionLink(launcher)
	t.Cleanup(func() { _ = link.Close() })
	release := make(chan struct{})
	go func() {
		enc, dec := json.NewEncoder(shim), json.NewDecoder(shim)
		for n := range 2 {
			var req shimwire.WorkerAdmission
			if dec.Decode(&req) != nil {
				return
			}
			if n == 0 {
				<-release
			}
			if enc.Encode(shimwire.WorkerAdmissionResult{
				Sequence: req.Sequence,
				Result:   shimwire.LauncherAdmissionResult{TransitionID: req.Request.TransitionID, Closed: req.Request.Closed},
			}) != nil {
				return
			}
		}
	}()

	ctx, cancel := context.WithTimeout(testwait.Context(t), 300*time.Millisecond)
	defer cancel()
	cmd := shimwire.LauncherAdmission{TransitionID: "save", Closed: true}
	_, err := link.exchange(ctx, cmd)
	close(release)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first admission: %v, want the deadline", err)
	}
	cmd.Closed = false
	if reply, err := link.exchange(testwait.Context(t), cmd); err != nil || reply.Result.Error != "" || reply.Result.Closed {
		t.Fatalf("retry after the delayed close: %+v (%v)", reply, err)
	}
}

func TestCgroupIncludesProcessesInChildGroups(t *testing.T) {
	t.Parallel()
	group := &roleCgroup{path: t.TempDir()}
	nested := filepath.Join(group.path, "nest")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	for path, pids := range map[string]string{group.path: "1\n", nested: "2\n"} {
		if err := os.WriteFile(filepath.Join(path, "cgroup.procs"), []byte(pids), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var pids []int
	if err := group.visitPIDs(func(pid int) error { pids = append(pids, pid); return nil }); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(pids, []int{1, 2}) {
		t.Fatalf("role cgroup processes = %v, want [1 2]", pids)
	}
}
