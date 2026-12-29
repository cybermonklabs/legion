package launcher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type roleCommandRig struct {
	m     *manager
	cover RoleCover
	role  string
	dir   string
}

func newRoleCommandRig(t *testing.T) *roleCommandRig {
	t.Helper()
	requireRoleNamespaces(t)
	const role = "a"
	dir := namespaceScratch(t, "")
	cover, err := LayOutRole(dir, role)
	if err != nil {
		t.Fatal(err)
	}
	for _, made := range []string{cover.Home, cover.HomeMounts} {
		if err := os.MkdirAll(made, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := layOutRoles(cover.RolesDir, cover.FixedRoot, map[string]string{role: "launcher-token-a\n"}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cover.RolesDir, RoleHomesDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brokerKeysForSlot(cover.RolesDir, role), "key"), []byte("key-a"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		RolesDir: cover.RolesDir, PodUID: filepath.Base(cover.HomeLayers),
		roleHome: cover.Home, roleHomeMounts: cover.HomeMounts, roleFixedRoot: cover.FixedRoot,
		roleTempDir: cover.TempDir, roleHomeLayers: filepath.Dir(cover.HomeLayers),
		roleInitLaunch: roleInitByTestBinary(t), StopGrace: 2 * time.Second,
	}
	out, errs := &lockedBuffer{}, &lockedBuffer{}
	m := &manager{
		cfg: cfg, role: role, namespaced: true, guard: &pidGuard{},
		log: &roleLog{stdout: out, stderr: errs}, requests: map[string]request{},
	}
	if built := m.cfg.cover(); built != cover {
		t.Fatalf("the manager's cover is %+v, want the test layout %+v", built, cover)
	}
	return &roleCommandRig{m: m, cover: cover, role: role, dir: dir}
}

// programLayer is where the host sees what the role's program wrote under its home.
func (r *roleCommandRig) programLayer(name string) string {
	return filepath.Join(r.cover.homeLayerOf(r.role), "upper", name)
}

func (r *roleCommandRig) roleState(name string) string {
	return filepath.Join(r.cover.RolesDir, r.role, RoleStateDir, name)
}

func (r *roleCommandRig) stateDir() string { return filepath.Join(r.cover.FixedRoot, RoleStateDir) }

// startProgram starts a generation of the role that writes into its home and then waits, as the
// role's program does, and gives back what ends it.
func (r *roleCommandRig) startProgram(t *testing.T) func() {
	t.Helper()
	argv := []string{"/bin/sh", "-c", "echo program > " + filepath.Join(r.cover.Home, "from-program") + "; exec sleep 600"}
	process, err := r.m.command(shimwire.LauncherStart{Generation: 5, Argv: argv}, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	if err := process.start(); err != nil {
		t.Fatal(err)
	}
	active := &child{
		generation: 5, pid: process.cmd.Process.Pid, process: process.cmd.Process,
		status: process.status, output: process.output,
		unproven: make(chan struct{}), done: make(chan struct{}),
	}
	r.m.mu.Lock()
	r.m.child = active
	r.m.mu.Unlock()
	ended := false
	end := func() {
		if ended {
			return
		}
		ended = true
		_ = process.cmd.Process.Kill()
		_ = process.status.Close()
		_ = process.cmd.Wait()
		r.m.mu.Lock()
		r.m.child = nil
		r.m.mu.Unlock()
	}
	t.Cleanup(end)
	if !untilFile(t, r.programLayer("from-program")) {
		t.Fatalf("the role's program never wrote into its own home layer; the launcher's log: %s", r.m.log.stderr.(*lockedBuffer).String())
	}
	return end
}

func untilFile(t *testing.T, path string) bool {
	t.Helper()
	for range 2000 {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func TestACommandBesideTheProgramLeavesTheProgramsHomeAsItWas(t *testing.T) {
	t.Parallel()
	r := newRoleCommandRig(t)
	r.startProgram(t)
	ctx, cancel := context.WithTimeout(context.Background(), waitBound(t))
	defer cancel()
	err := r.m.Beside(ctx, roleCommand{Argv: []string{"/bin/sh", "-c",
		"echo command > " + filepath.Join(r.cover.Home, "from-command") +
			"; cat " + filepath.Join(r.cover.FixedRoot, RoleAgentSecretsDir, "key") + " > " + filepath.Join(r.stateDir(), "read-key")}})
	if err != nil {
		t.Fatalf("a command beside the role's program: %v; the launcher's log: %s", err, r.m.log.stderr.(*lockedBuffer).String())
	}
	if body, err := os.ReadFile(r.roleState("read-key")); err != nil || string(body) != "key-a" {
		t.Fatalf("the command read the role's own agent-secrets key as %q (%v), want key-a", body, err)
	}
	if body, err := os.ReadFile(r.programLayer("from-program")); err != nil || string(body) != "program\n" {
		t.Fatalf("the program's own home layer holds %q (%v), want what the program wrote", body, err)
	}
	if _, err := os.Stat(r.programLayer("from-command")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("what the command wrote under the home reached the program's own layer (%v); a command writes its own layer in memory", err)
	}
}

func TestTwoCommandsOfTheRoleRunAtOnce(t *testing.T) {
	t.Parallel()
	r := newRoleCommandRig(t)
	r.startProgram(t)
	ctx, cancel := context.WithTimeout(context.Background(), waitBound(t))
	defer cancel()
	var running sync.WaitGroup
	errs := make([]error, 2)
	for index, name := range []string{"first", "second"} {
		running.Add(1)
		go func() {
			defer running.Done()
			errs[index] = r.m.Beside(ctx, roleCommand{Argv: []string{"/bin/sh", "-c",
				"echo " + name + " > " + filepath.Join(r.stateDir(), name) + "; sleep 1"}})
		}()
	}
	running.Wait()
	for index, name := range []string{"first", "second"} {
		if errs[index] != nil {
			t.Fatalf("the %s command of two at once: %v; the launcher's log: %s", name, errs[index], r.m.log.stderr.(*lockedBuffer).String())
		}
		if body, err := os.ReadFile(r.roleState(name)); err != nil || string(body) != name+"\n" {
			t.Fatalf("the %s command of two at once wrote %q (%v)", name, body, err)
		}
	}
}

func TestAStopEndsACommandOfTheRoleThatHangs(t *testing.T) {
	t.Parallel()
	r := newRoleCommandRig(t)
	r.startProgram(t)
	ticks := filepath.Join(r.stateDir(), "ticks")
	ended := make(chan error, 1)
	go func() {
		ended <- r.m.Run(context.Background(), roleCommand{Argv: []string{"/bin/sh", "-c",
			"while :; do echo tick >> " + ticks + "; sleep 0.1; done"}})
	}()
	if !untilFile(t, r.roleState("ticks")) {
		t.Fatalf("the hanging command never started; the launcher's log: %s", r.m.log.stderr.(*lockedBuffer).String())
	}
	r.m.endRoleCommands(0)
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the stopped command returned %v, want %v", err, context.Canceled)
		}
	case <-time.After(waitBound(t)):
		t.Fatalf("a stop did not end the command; the launcher's log: %s", r.m.log.stderr.(*lockedBuffer).String())
	}
	first, err := os.ReadFile(r.roleState("ticks"))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	again, err := os.ReadFile(r.roleState("ticks"))
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != len(first) {
		t.Fatalf("the command wrote %d bytes more after the stop ended it, so its processes ran on", len(again)-len(first))
	}
}
