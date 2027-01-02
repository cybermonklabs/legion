package launcher

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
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
	return newRoleCommandRigFor(t, "")
}

// newRoleCommandRigFor makes the rig in a directory whose path is short enough for the socket below it.
func newRoleCommandRigFor(t *testing.T, socket string) *roleCommandRig {
	t.Helper()
	requireRoleNamespaces(t)
	const role = "a"
	dir := namespaceScratch(t, socket)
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

func (r *roleCommandRig) programLayer(name string) string {
	return filepath.Join(r.cover.homeLayerOf(r.role), "upper", name)
}

func (r *roleCommandRig) roleState(name string) string {
	return filepath.Join(r.cover.RolesDir, r.role, RoleStateDir, name)
}

func (r *roleCommandRig) stateDir() string { return filepath.Join(r.cover.FixedRoot, RoleStateDir) }

func (r *roleCommandRig) startProgram(t *testing.T) func() {
	t.Helper()
	argv := []string{"/bin/sh", "-c", "echo program > " + filepath.Join(r.cover.Home, "from-program") + "; exec sleep 600"}
	process, err := r.m.command(shimwire.LauncherStart{Generation: 5, Argv: argv}, os.Environ(), false)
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

// The kernel can hold a process for longer than the launcher waits after the kill. The test does the
// same to the launcher: it holds the pipe open over which the command's first process says its end.
func TestAStopProvesNoEndWhileACommandOfTheStartIsLeft(t *testing.T) {
	t.Parallel()
	for name, program := range map[string]bool{"of a start that ran no program": false, "beside the program": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRoleCommandRigFor(t, filepath.Join("roles", "a", RolePrivateDir, shimwire.GenerationDir(5), agentSocketFile))
			run := r.m.Run
			if program {
				r.m.private = filepath.Join(r.cover.RolesDir, r.role, RolePrivateDir)
				if result := startCommand(context.Background(), t, r.m, shimwire.LauncherStart{ID: "start-5", Generation: 5, TaskScope: true,
					Argv: []string{"/bin/sh", "-c", "exec sleep 600"}}, startMark{received: time.Now()}); !result.OK {
					t.Fatalf("the program did not start: %s", result.Error)
				}
				run = r.m.Beside
			} else if err := r.m.beginScope(5); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ended := make(chan error, 1)
			go func() {
				ended <- run(ctx, roleCommand{Generation: 5, Argv: []string{"/bin/sh", "-c",
					"echo up > " + filepath.Join(r.stateDir(), "up") + "; exec sleep 601"}})
			}()
			if !untilFile(t, r.roleState("up")) {
				t.Fatalf("the command never started; the launcher's log: %s", r.m.log.stderr.(*lockedBuffer).String())
			}
			r.m.guard.mu.Lock()
			pids := slices.Collect(maps.Keys(r.m.guard.run))
			r.m.guard.mu.Unlock()
			// The program's own role-init says its end in the same way, and has the lower number.
			left, err := os.OpenFile(filepath.Join("/proc", strconv.Itoa(slices.Max(pids)), "fd", strconv.Itoa(roleStatusFD)), os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = left.Close() })

			cancel()
			if err := <-ended; !errors.Is(err, errCommandLeft) {
				t.Fatalf("the command returned %v, want %v", err, errCommandLeft)
			}
			stop := func(generation uint64) shimwire.LauncherStopResult {
				return r.m.stop(shimwire.LauncherStop{ID: "stop-" + strconv.FormatUint(generation, 10), Generation: generation, GraceMs: 200, ProveScope: true})
			}
			if result := stop(5); result.OK || result.ScopeEnded {
				t.Errorf("a stop answered %+v while the launcher had not seen the end of the command", result)
			}
			if result := stop(4); !result.OK {
				t.Errorf("the stop of the generation before answered %+v, and nothing of it is left", result)
			}
			if err := r.m.beginScope(6); !errors.Is(err, errRoleMayRun) {
				t.Errorf("the next generation began with %v, want %v", err, errRoleMayRun)
			}
			_ = left.Close()
			waitFor(t, "a stop proves the end once the command is gone", func() bool { return stop(5).ScopeEnded })
		})
	}
}

// A process that ended belongs to its group until its parent takes it away. The program beside the agent
// starts one below a parent that left the group and takes nothing: the kernel can hold one for as long.
func TestAFailedStartProvesNoEndWhileAProgramBesideTheAgentIsLeft(t *testing.T) {
	t.Parallel()
	r := newRoleCommandRigFor(t, filepath.Join("roles", "a", RolePrivateDir, shimwire.GenerationDir(5), agentSocketFile))
	r.m.private = filepath.Join(r.cover.RolesDir, r.role, RolePrivateDir)
	volume := filepath.Join(r.dir, "volume")
	if err := os.MkdirAll(volume, 0o755); err != nil {
		t.Fatal(err)
	}
	up, parent := filepath.Join(volume, "up"), 0
	heldRunner(r.m, func(context.Context, agentrun.Host, agentrun.Daemon) error {
		if !untilFile(t, up) {
			return errors.New("the program beside the agent never started")
		}
		text, err := os.ReadFile(up)
		if err != nil {
			return err
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(text)))
		if err != nil {
			return err
		}
		for range 2000 {
			if group, err := syscall.Getpgid(pid); err != nil || group == pid {
				parent = pid
				return cmp.Or(err, errors.New("the journal did not open"))
			}
			time.Sleep(10 * time.Millisecond)
		}
		return errors.New("the parent never left the group")
	})
	started := r.m.start(context.Background(), shimwire.LauncherStart{ID: "start-5", Generation: 5, TaskScope: true, Argv: []string{"/bin/true"},
		Env:   append(environmentIn(filepath.Join(volume, "caches"))[len(os.Environ()):], "XDG_STATE_HOME="+filepath.Join(volume, "state")),
		Files: map[string]string{"role.md": "You implement."},
		Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramClaudeCode, Role: r.role, RoleType: "implementer", Directory: volume,
			RoleTextFile: filepath.Join(generationDir(filepath.Join(r.m.cfg.fixedRoot(), RolePrivateDir), 5), "role.md"),
			Beside: [][]string{{"/bin/sh", "-c", `(sleep 600 & exec setsid sleep 601) >/dev/null 2>&1 &
				echo $! >"$0.new"; mv "$0.new" "$0"; exec sleep 602`, up}}}},
		startMark{received: time.Now(), stopped: make(chan struct{})})
	if parent == 0 {
		t.Fatalf("the start answered %+v, and no process of the program beside the agent is held", started)
	}
	letGo := sync.OnceFunc(func() { _ = syscall.Kill(parent, syscall.SIGKILL) })
	t.Cleanup(letGo)
	if started.OK || !strings.Contains(started.Error, errCommandLeft.Error()) {
		t.Errorf("the start answered %+v, want %q: a program beside the agent is left", started, errCommandLeft)
	}
	stop := func() shimwire.LauncherStopResult {
		return r.m.stop(shimwire.LauncherStop{ID: "stop-5", Generation: 5, GraceMs: 200, ProveScope: true})
	}
	if result := stop(); result.OK || result.ScopeEnded {
		t.Errorf("a stop answered %+v while a program beside the agent was left", result)
	}
	letGo()
	waitFor(t, "a stop proves the end once the program beside the agent is gone", func() bool { return stop().ScopeEnded })
}

func TestTheLauncherMakesADirectoryOfTheRolesEnvironmentOnlyWhereTheRoleItselfCan(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		linked bool
		made   []string
	}{
		"in a new directory of the volume":                   {false, []string{"tmp"}},
		"behind a link to the directories of the other role": {true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRoleCommandRigFor(t, filepath.Join("roles", "a", RolePrivateDir, shimwire.GenerationDir(5), agentSocketFile))
			if err := layOutRoles(r.cover.RolesDir, "", map[string]string{"b": "launcher-token-b\n"}); err != nil {
				t.Fatal(err)
			}
			volume, target := filepath.Join(r.dir, "volume"), filepath.Join(r.dir, "volume", "own")
			if tc.linked {
				target = filepath.Join(r.cover.RolesDir, "b", RolePrivateDir)
			}
			r.m.private = filepath.Join(r.cover.RolesDir, r.role, RolePrivateDir)
			dir := generationDir(r.m.private, 5)
			for _, made := range []string{volume, target, dir} {
				if err := os.MkdirAll(made, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(dir, "role.md"), []byte("You implement."), 0o600); err != nil {
				t.Fatal(err)
			}
			roleText := filepath.Join(generationDir(filepath.Join(r.m.cfg.fixedRoot(), RolePrivateDir), 5), "role.md")
			scratch := filepath.Join(volume, "scratch")
			if err := os.Symlink(target, scratch); err != nil {
				t.Fatal(err)
			}
			env := append(environmentIn(filepath.Join(volume, "caches")), "XDG_STATE_HOME="+filepath.Join(volume, "state"), "TMPDIR="+filepath.Join(scratch, "tmp"))
			active := &child{generation: 5, dir: dir, agentSpawned: make(chan struct{}), runEnded: make(chan struct{}),
				done: make(chan struct{}), unproven: make(chan struct{})}
			ran := errors.New("the runner ran")
			heldRunner(r.m, func(context.Context, agentrun.Host, agentrun.Daemon) error { return ran })
			started := r.m.startAgentRun(t.Context(), shimwire.LauncherStart{ID: "start-5", Generation: 5, Argv: []string{"/bin/true"},
				Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramClaudeCode, Role: r.role, RoleType: "implementer", Directory: volume, RoleTextFile: roleText}},
				env, dir, active, startMark{stopped: make(chan struct{})})
			if errors.Is(started, ran) == tc.linked {
				t.Errorf("the start answered %v, want the runner to run only where the role has its directory", started)
			}
			entries, err := os.ReadDir(target)
			if err != nil {
				t.Fatal(err)
			}
			var made []string
			for _, entry := range entries {
				made = append(made, entry.Name())
			}
			if !slices.Equal(made, tc.made) {
				t.Errorf("the start left %q in %s, want %q", made, target, tc.made)
			}
		})
	}
}
