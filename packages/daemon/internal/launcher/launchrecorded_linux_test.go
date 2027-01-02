//go:build linux

package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/launchreport"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	recordedTestID  = "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"
	recordedTestPod = "pod-uid-recorded"
)

// recordedHelperFixture is an installed-helper stand-in. It writes its pid, arguments, environment and
// descriptors under its record directory and then answers as behavior says.
type recordedHelperFixture struct {
	path, record string
}

func newRecordedHelper(t *testing.T, behavior string) recordedHelperFixture {
	t.Helper()
	dir := t.TempDir()
	h := recordedHelperFixture{path: filepath.Join(dir, "theorem-session"), record: filepath.Join(dir, "record")}
	if err := os.Mkdir(h.record, 0o700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nrec=" + h.record + "\n" +
		"echo $$ > \"$rec/pid\"\nprintf '%s\\n' \"$@\" > \"$rec/args\"\nenv > \"$rec/env\"\n" +
		"ls -l /proc/$$/fd > \"$rec/fds\"\n: > \"$rec/ran\"\n" + behavior + "\n"
	if err := testexec.WriteFile(h.path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h recordedHelperFixture) ran() bool {
	_, err := os.Stat(filepath.Join(h.record, "ran"))
	return err == nil
}

func (h recordedHelperFixture) read(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(h.record, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

const (
	helperAbsent    = "echo --session-id"
	helperResumable = "echo --resume"
	helperElsewhere = "echo \"theorem-session: the session store holds the omp session $5 only at elsewhere-host\" >&2\nexit 1"
	helperFailed    = "echo \"theorem-session: connect: the reader was refused\" >&2\nexit 2"
	helperGarbled   = "echo maybe"
	helperBlocked   = "exec /bin/sleep 300"
)

// recordedManager is a roles-directory launcher of the controller role whose agent-start hand-off
// names recordedTestID.
func recordedManager(t *testing.T, helper recordedHelperFixture, capable bool) (*manager, string, string) {
	t.Helper()
	entry, outer := probeEntry(t)
	cfg := Config{
		PodUID: recordedTestPod, RolesDir: t.TempDir(), StopGrace: 2 * time.Second, MicroVM: true,
		Bootstrap:          Bootstrap{SessionID: recordedTestID, Start: shimwire.SelectorSessionID, PodUID: recordedTestPod},
		recordedHelperPath: helper.path, recordedReaderPath: "/run/reader/store.dsn",
		reporter: func(string) (string, bool, error) { return outer, capable, nil },
	}
	// A microVM's launcher ends a role by the namespace it holds, which it reads through its guard.
	m := &manager{cfg: cfg, role: "controller", namespaced: true, private: shortTempDir(t), requests: map[string]request{}, log: &roleLog{},
		guard: &pidGuard{}}
	t.Cleanup(m.stopActive)
	return m, entry, outer
}

func recordedCommand(generation uint64, argv []string, entry string) shimwire.LauncherStart {
	return shimwire.LauncherStart{
		ID: fmt.Sprintf("start-%d", generation), Generation: generation, AgentExecutable: entry, Argv: argv,
		Env:      []string{probeSentinelEnv + "=caller"},
		Recorded: &shimwire.LauncherRecorded{SessionID: recordedTestID, PodUID: recordedTestPod, Role: "controller", Generation: generation},
	}
}

func shimArgv(t *testing.T, vector []string) []string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return slices.Concat([]string{self, shimArgument, "--"}, vector)
}

func openMark() startMark {
	return startMark{received: time.Now(), stopped: make(chan struct{}), connectionEnded: make(chan struct{})}
}

func TestRecordedStartLookup(t *testing.T) {
	t.Parallel()
	looked := func(name, behavior string, words func(entry string) []string, want string) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			helper := newRecordedHelper(t, behavior)
			m, entry, _ := recordedManager(t, helper, true)
			plan, err := m.planLaunch(context.Background(), recordedCommand(1, shimArgv(t, words(entry)), entry), nil, openMark())
			if err != nil {
				t.Fatal(err)
			}
			if !plan.reporting || plan.recorded == nil || plan.recorded.selector != want || plan.recorded.session != recordedTestID {
				t.Fatalf("the plan = %+v %+v, want a reporting start with %s %s", plan, plan.recorded, want, recordedTestID)
			}
			args := strings.Split(strings.TrimSuffix(helper.read(t, "args"), "\n"), "\n")
			if wantArgs := []string{"agent-flag", "--store-dsn-file", "/run/reader/store.dsn", "--", recordedTestID}; !slices.Equal(args, wantArgs) {
				t.Fatalf("the helper ran with %q, want %q", args, wantArgs)
			}
			env := helper.read(t, "env")
			for _, name := range append([]string{probeSentinelEnv}, shimwire.ReservedLaunchNames...) {
				if strings.Contains(env, name+"=") {
					t.Fatalf("the helper's environment holds %s:\n%s", name, env)
				}
			}
			if !strings.Contains(env, "PATH="+shimwire.LaunchStartupPath+"\n") {
				t.Fatalf("the helper's PATH is not the image's own:\n%s", env)
			}
			if fds := helper.read(t, "fds"); strings.Contains(fds, "socket:") {
				t.Fatalf("the helper holds a socket:\n%s", fds)
			}
		})
	}
	agentWords := func(extra ...string) func(entry string) []string {
		return func(entry string) []string { return append([]string{entry}, extra...) }
	}
	looked("absent", helperAbsent, agentWords("--print", "hi"), shimwire.SelectorSessionID)
	looked("resumable", helperResumable, agentWords("--print", "hi"), shimwire.SelectorResume)
	looked("after-separator", helperAbsent, agentWords("--", "--session-id", "another"), shimwire.SelectorSessionID)
	looked("shell-absent", helperAbsent, func(entry string) []string {
		return shellStart(true, []string{"/bin/true", "--session-id", "another"}, []string{entry, "--print"})
	}, shimwire.SelectorSessionID)

	refusedByHelper := func(name, behavior string, want error, hidden string) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			helper := newRecordedHelper(t, behavior)
			m, entry, _ := recordedManager(t, helper, true)
			_, err := m.planLaunch(context.Background(), recordedCommand(1, shimArgv(t, []string{entry}), entry), nil, openMark())
			if !errors.Is(err, want) || !helper.ran() {
				t.Fatalf("the plan's error = %v, want %v after the helper ran", err, want)
			}
			if errors.Is(want, errRecordedUnknown) && errors.Is(err, errRecordedStoredElsewhere) {
				t.Fatalf("an unknown answer read as stored elsewhere: %v", err)
			}
			if strings.Contains(err.Error(), hidden) {
				t.Fatalf("the refusal carries the helper's diagnostics: %v", err)
			}
		})
	}
	refusedByHelper("stored-elsewhere", helperElsewhere, errRecordedStoredElsewhere, "elsewhere-host")
	refusedByHelper("unknown", helperFailed, errRecordedUnknown, "the reader was refused")
	refusedByHelper("unknown-output", helperGarbled, errRecordedUnknown, "maybe")
	t.Run("unknown-missing-helper", func(t *testing.T) {
		t.Parallel()
		helper := recordedHelperFixture{path: filepath.Join(t.TempDir(), "absent")}
		m, entry, _ := recordedManager(t, helper, true)
		_, err := m.planLaunch(context.Background(), recordedCommand(1, shimArgv(t, []string{entry}), entry), nil, openMark())
		if !errors.Is(err, errRecordedUnknown) {
			t.Fatalf("the plan's error = %v, want unknown", err)
		}
	})

	noLookup := func(name string, words func(entry string) []string, wantErr error) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			helper := newRecordedHelper(t, helperAbsent)
			m, entry, _ := recordedManager(t, helper, true)
			plan, err := m.planLaunch(context.Background(), recordedCommand(1, shimArgv(t, words(entry)), entry), nil, openMark())
			if helper.ran() {
				t.Fatal("the launcher looked the session up")
			}
			if wantErr != nil {
				if !errors.Is(err, wantErr) {
					t.Fatalf("the plan's error = %v, want %v", err, wantErr)
				}
				return
			}
			if err != nil || plan.recorded == nil || plan.recorded.selector != "" || plan.recorded.session != recordedTestID {
				t.Fatalf("the plan = %+v, %v, want the start's own selector kept for %s", plan.recorded, err, recordedTestID)
			}
		})
	}
	noLookup("explicit-match-value", agentWords("--session-id", recordedTestID, "--print"), nil)
	noLookup("explicit-match-equals", agentWords("--resume="+recordedTestID), nil)
	noLookup("explicit-match-shell", func(entry string) []string {
		return shellStart(false, []string{"/bin/true"}, []string{entry, "--resume", recordedTestID})
	}, nil)
	noLookup("explicit-mismatch-value", agentWords("--resume", "another"), errRecordedSelector)
	noLookup("explicit-mismatch-equals", agentWords("--session-id=another"), errRecordedSelector)
	noLookup("explicit-mismatch-shell", func(entry string) []string {
		return shellStart(true, nil, []string{entry, "--session-id=another"})
	}, errRecordedSelector)
	noLookup("selector-without-id", agentWords("--print", "--resume"), errRecordedSelector)
	noLookup("other-selector", agentWords("--continue"), errRecordedSelector)
	noLookup("non-agent", agentWords("models", "ls", "--resume", "another"), nil)

	refused := func(name string, change func(m *manager, command *shimwire.LauncherStart)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			helper := newRecordedHelper(t, helperAbsent)
			m, entry, _ := recordedManager(t, helper, true)
			command := recordedCommand(1, shimArgv(t, []string{entry}), entry)
			change(m, &command)
			_, err := m.planLaunch(context.Background(), command, nil, openMark())
			if !errors.Is(err, errRecordedRefused) || helper.ran() {
				t.Fatalf("the plan's error = %v and the helper ran %t, want a refusal before any look-up", err, helper.ran())
			}
		})
	}
	refused("forged-id", func(_ *manager, c *shimwire.LauncherStart) { c.Recorded.SessionID = "another" })
	refused("bootstrap-incomplete", func(m *manager, _ *shimwire.LauncherStart) { m.cfg.Bootstrap.Start = "" })
	refused("bootstrap-absent", func(m *manager, _ *shimwire.LauncherStart) { m.cfg.Bootstrap = Bootstrap{} })
	refused("stale-pod", func(_ *manager, c *shimwire.LauncherStart) { c.Recorded.PodUID = "pod-uid-old" })
	refused("downward-pod", func(m *manager, _ *shimwire.LauncherStart) { m.cfg.Bootstrap.PodUID = "pod-uid-other" })
	refused("other-role", func(_ *manager, c *shimwire.LauncherStart) { c.Recorded.Role = "tester" })
	refused("direct-controller", func(m *manager, _ *shimwire.LauncherStart) { m.namespaced = false })
	refused("no-capability", func(m *manager, _ *shimwire.LauncherStart) {
		m.cfg.reporter = func(string) (string, bool, error) { return "", false, nil }
	})
	refused("unshaped", func(_ *manager, c *shimwire.LauncherStart) { c.Argv = []string{"/bin/sh", "-c", "exec omp"} })
	refused("handoff-without-expectation", func(_ *manager, c *shimwire.LauncherStart) { c.Recorded = nil })

	ended := func(name string, end func(mark startMark, stopped, lost chan struct{}), want func(error) bool) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			helper := newRecordedHelper(t, helperBlocked)
			m, entry, _ := recordedManager(t, helper, true)
			stopped, lost := make(chan struct{}), make(chan struct{})
			mark := startMark{received: time.Now(), stopped: stopped, connectionEnded: lost}
			done := make(chan error, 1)
			go func() {
				_, err := m.planLaunch(context.Background(), recordedCommand(1, shimArgv(t, []string{entry}), entry), nil, mark)
				done <- err
			}()
			var pid int
			if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
				raw, err := os.ReadFile(filepath.Join(helper.record, "pid"))
				pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
				return err == nil && pid > 0
			}) {
				t.Fatal("the helper never started")
			}
			end(mark, stopped, lost)
			err := testwait.Receive(t, "the end of the look-up", done)
			if !want(err) {
				t.Fatalf("the look-up ended with %v", err)
			}
			if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
				t.Fatalf("the helper %d is still there after the look-up returned: %v", pid, err)
			}
		})
	}
	ended("stop-during-lookup", func(_ startMark, stopped, _ chan struct{}) { close(stopped) }, func(err error) bool {
		return err != nil && strings.Contains(err.Error(), "stop of generation 1")
	})
	ended("stream-loss-during-lookup", func(_ startMark, _, lost chan struct{}) { close(lost) }, func(err error) bool {
		return errors.Is(err, errConnectionEnded)
	})

	t.Run("before-writer", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			behavior string
			started  bool
		}{{"absent", helperAbsent, true}, {"stored-elsewhere", helperElsewhere, false}} {
			t.Run(tc.name, func(t *testing.T) {
				helper := newRecordedHelper(t, tc.behavior)
				m, entry, outer := recordedManager(t, helper, true)
				probes := t.TempDir()
				var mu sync.Mutex
				var writers, early int
				dialer := &sessionDialer{addr: idleUpstream(t)}
				m.cfg.SessionDatabase = testDatabase
				m.cfg.SessionDialer = func(ctx context.Context, signer sessionproxy.Signer) (sessionproxy.Dialer, error) {
					mu.Lock()
					writers++
					if !helper.ran() {
						early++
					}
					mu.Unlock()
					return dialer.build(ctx, signer)
				}
				m.cfg.roleInitLaunch = func(cfg RoleInitConfig) ([]string, []string, error) {
					argv, _, err := roleInitLaunch(cfg)
					return argv, []string{reportProbeEnv + "=" + probes}, err
				}
				command := recordedCommand(1, shimArgv(t, []string{entry, "--print"}), entry)
				got := m.start(context.Background(), command, openMark())
				mu.Lock()
				defer mu.Unlock()
				if !tc.started {
					if got.OK || writers != 0 {
						t.Fatalf("the start = %+v with %d writers, want a refusal before any writer", got, writers)
					}
					return
				}
				if !got.OK || writers == 0 || early != 0 {
					t.Fatalf("the start = %+v, writers %d, %d before the look-up", got, writers, early)
				}
				probe := readProbes(t, probes, 1)[0]
				if fd, ok := probe.flag(shimwire.LaunchReportFlag); !ok || fd != "4" {
					t.Fatalf("role-init's report descriptor flag = %q, %t", fd, ok)
				}
				if held := probe.sockets(); len(held) != 2 || held[0].FD != roleStatusFD || held[1].FD != 4 {
					t.Fatalf("role-init holds the sockets %+v, want its status line at %d and the report end at 4", held, roleStatusFD)
				}
				shim := probe.vector()
				wantFlags := []string{
					"--" + shimwire.LaunchEntryFlag + "=" + entry, "--" + shimwire.LaunchExecFlag + "=" + outer,
					"--" + shimwire.LaunchGenerationFlag + "=1", "--" + shimwire.LaunchSelectorFlag + "=" + shimwire.SelectorSessionID,
					"--" + shimwire.LaunchSessionFlag + "=" + recordedTestID,
				}
				for _, flag := range wantFlags {
					if !slices.Contains(shim, flag) {
						t.Errorf("the shim argv %q lacks %s", shim, flag)
					}
				}
				if slices.ContainsFunc(shim, func(arg string) bool { return strings.HasPrefix(arg, "--"+shimwire.LaunchReportFlag) }) {
					t.Errorf("the launcher named the shim's report descriptor, which role-init names: %q", shim)
				}
				receiver, sender, err := launchreport.Socketpair()
				if err != nil {
					t.Fatal(err)
				}
				defer receiver.Close()
				defer sender.Close()
				line := withShimFlags(shim, launchReportFlag(int(sender.Fd())))
				bound, refused := parseShimLine(line[min(len(line), 2):])
				wantVector := shim[slices.Index(shim, "--")+1:]
				if refused != "" || !bound.Reporting || bound.Entry != entry || bound.Exec != outer || bound.Generation != 1 ||
					bound.Selector != shimwire.SelectorSessionID || bound.Session != recordedTestID || !slices.Equal(bound.Vector, wantVector) {
					t.Errorf("the worker shim's own parser bound %+v (%q) from %q as role-init starts it", bound, refused, line)
				}
				if len(probe.Reserved) != 0 {
					t.Errorf("role-init's environment holds %q", probe.Reserved)
				}
			})
		}
	})
}
