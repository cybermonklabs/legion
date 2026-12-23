//go:build linux

package launcher

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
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
		t.Skip("set LEGION_TEST_FREEZER_CGROUP to a delegated cgroup v2 subtree")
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
