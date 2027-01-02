package launcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const testWriterAudience = "//iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-pool/providers/example-provider"

var writerDatabase = ompsessions.Database{
	Instance: testInstance, Name: testDatabase.Name, User: testDatabase.User,
	ImpersonateServiceAccount: testServiceAccount, WriterAudience: testWriterAudience,
}

func useTraceScope(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ptrace_scope")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	withLauncher(t, func(cfg *Config) { cfg.ptraceScopeFile = path })
	return path
}

func restartAt(t *testing.T, pod *guardPod, pid int, start uint64) {
	t.Helper()
	path := filepath.Join(pod.proc, strconv.Itoa(pid), "stat")
	stat, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	name := bytes.LastIndexByte(stat, ')')
	fields := strings.Fields(string(stat[name+1:]))
	fields[19] = strconv.FormatUint(start, 10)
	pod.writeWhole(path, string(stat[:name+1])+" "+strings.Join(fields, " ")+"\n")
}

const (
	peerInit = 400 + iota
	peerShim
	peerAgent
	peerRenewer
	peerWorkspaceRead
	peerBroker
	peerCommand
	peerAgentCopy
	peerOrphanShim
	peerOrphanAgent
)

type peerRig struct {
	pod     *guardPod
	manager *manager
	start   shimwire.LauncherStart
	agent   string
}

func newPeerRig(t *testing.T) *peerRig {
	t.Helper()
	exe := launcherExe(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "omp-18.18.6", "omp")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(file, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "omp")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	agent, err := filepath.EvalSymlinks(link)
	if err != nil {
		t.Fatal(err)
	}
	pod := newGuardPod(t)
	pod.addLauncher(exe, 0)
	pod.add(
		guardProcess{pid: peerInit, ppid: guardSelf, exe: exe, args: []string{"legion", "launcher", "role-init", "--role", "tester"}, ns: testerNamespace},
		guardProcess{pid: peerShim, ppid: peerInit, exe: exe, args: []string{"legion", "worker-shim", "--connect", "tcp://daemon"}, ns: testerNamespace},
		guardProcess{pid: peerAgent, ppid: peerShim, exe: agent, args: []string{agent, "--mode", "rpc"}, ns: testerNamespace},
		guardProcess{pid: peerRenewer, ppid: peerShim, exe: "/usr/local/bin/agent-secrets", args: []string{"agent-secrets", "renew"}, ns: testerNamespace},
		guardProcess{pid: peerWorkspaceRead, ppid: peerShim, exe: "/usr/local/bin/jj", args: []string{"jj", "log", "-R", "/workspace", "-r", "@", "--no-graph", "-T", "commit_id"}, ns: testerNamespace},
		guardProcess{pid: peerBroker, ppid: peerAgent, exe: agent, args: []string{agent, "__omp_worker_daemon_broker"}, ns: testerNamespace},
		guardProcess{pid: peerCommand, ppid: peerAgent, exe: "/usr/bin/bash", args: []string{"bash", "-c", "psql"}, ns: testerNamespace},
		guardProcess{pid: peerAgentCopy, ppid: peerAgent, exe: agent, args: []string{agent, "-p", "write a row"}, ns: testerNamespace},
		guardProcess{pid: peerOrphanShim, ppid: peerInit, exe: exe, args: []string{"legion", "worker-shim"}, ns: testerNamespace},
		guardProcess{pid: peerOrphanAgent, ppid: peerOrphanShim, exe: agent, args: []string{agent, "--mode", "rpc"}, ns: testerNamespace},
	)
	return &peerRig{
		pod:     pod,
		manager: &manager{cfg: launcherFor(t, Config{peerProc: pod.proc, selfPID: guardSelf}), role: "tester", child: &child{generation: 4, pid: peerInit}},
		start:   shimwire.LauncherStart{ID: "start-4", Generation: 4, Argv: []string{exe, shimArgument}, AgentExecutable: link},
		agent:   agent,
	}
}

func (r *peerRig) check(t *testing.T) *sessionPeer {
	t.Helper()
	check, err := newSessionPeer(r.manager, r.start, nil)
	if err != nil {
		t.Fatalf("newSessionPeer: %v", err)
	}
	return check
}

func TestTheSessionPeerCheckAdmitsTheLauncherAndTheAgentAlone(t *testing.T) {
	t.Parallel()
	r := newPeerRig(t)
	for _, tc := range []struct {
		pid  int
		what string
	}{
		{peerAgentCopy, "a child of the agent that runs the agent's executable"},
		{peerBroker, "Oh My Pi's daemon broker, a child of the agent"},
		{peerCommand, "a command the agent runs"},
		{peerRenewer, "agent-secrets renew, a direct child of the shim"},
		{peerWorkspaceRead, "the jj of a workspace read, a direct child of the shim"},
		{peerOrphanShim, "an orphan that runs legion worker-shim, younger than the shim"},
		{peerOrphanAgent, "that orphan's child, which runs the agent's executable"},
		{peerShim, "the shim"},
		{peerInit, "the role-init"},
	} {
		t.Run(tc.what, func(t *testing.T) {
			check := r.check(t)
			want := fmt.Sprintf("pid %d is not the agent of generation 4, which is pid %d", tc.pid, peerAgent)
			if err := check.admit(sessionproxy.Peer{PID: tc.pid}); err == nil || err.Error() != want {
				t.Fatalf("the first connection, from pid %d, was answered %v; want %q", tc.pid, err, want)
			}
			if err := check.admit(sessionproxy.Peer{PID: peerAgent}); err != nil {
				t.Fatalf("the agent, pid %d, was refused after pid %d: %v", peerAgent, tc.pid, err)
			}
			if err := check.admit(sessionproxy.Peer{PID: guardSelf}); err != nil {
				t.Fatalf("the launcher was refused: %v", err)
			}
			if err := check.admit(sessionproxy.Peer{PID: tc.pid}); err == nil {
				t.Fatalf("pid %d was admitted once the agent was pinned", tc.pid)
			}
		})
	}
}

func TestTheSessionPeerCheckRefusesAProcessThatTookTheAgentsPid(t *testing.T) {
	t.Parallel()
	r := newPeerRig(t)
	check := r.check(t)
	if err := check.admit(sessionproxy.Peer{PID: peerAgent}); err != nil {
		t.Fatalf("the agent was refused: %v", err)
	}
	restartAt(t, r.pod, peerAgent, 987654)
	want := fmt.Sprintf("pid %d is another process now: it started at 987654, and the agent of generation 4 started at %d", peerAgent, peerAgent*10)
	if err := check.admit(sessionproxy.Peer{PID: peerAgent}); err == nil || err.Error() != want {
		t.Fatalf("the reused pid was answered %v; want %q", err, want)
	}
}

func TestTheSessionPeerCheckKnowsAWrappedAgentOnlyOnceTheWrapperHasExeced(t *testing.T) {
	t.Parallel()
	r := newPeerRig(t)
	wrapper := guardProcess{pid: peerAgent, ppid: peerShim, exe: "/usr/bin/dash",
		args: []string{"/bin/sh", "-c", `legion-setup && exec "$@"`, "legion-start", r.agent, "--mode", "rpc"}, ns: testerNamespace}
	r.pod.add(wrapper)
	check := r.check(t)
	want := fmt.Sprintf("the shim of generation 4, pid %d, has no direct child that runs %s", peerShim, r.agent)
	if err := check.admit(sessionproxy.Peer{PID: peerAgent}); err == nil || err.Error() != want {
		t.Fatalf("the wrapper was answered %v; want %q", err, want)
	}
	if check.found {
		t.Fatalf("the check pinned pid %d before the wrapper's exec", check.pid)
	}
	wrapper.exe, wrapper.args = r.agent, []string{r.agent, "--mode", "rpc"}
	r.pod.add(wrapper)
	if err := check.admit(sessionproxy.Peer{PID: peerAgent}); err != nil {
		t.Fatalf("the agent the wrapper exec'd was refused: %v", err)
	}
}

// The launcher speaks to the agent program of a run over ACP itself, so role-init starts it with no shim
// between them. Whatever else ends up under role-init is not the agent.
func TestTheSessionPeerCheckOfARunOverACPAdmitsOhMyPiAlone(t *testing.T) {
	t.Parallel()
	for program, admits := range map[string]bool{
		shimwire.AgentProgramOhMyPi: true, shimwire.AgentProgramClaudeCode: false, shimwire.AgentProgramCodex: false,
	} {
		t.Run(program, func(t *testing.T) {
			t.Parallel()
			r := newPeerRig(t)
			r.start.Agent = &shimwire.LauncherAgentOrder{Program: program, Executable: r.start.AgentExecutable}
			r.start.AgentExecutable = ""
			wrapper := guardProcess{pid: peerAgent, ppid: peerInit, exe: "/usr/bin/dash",
				args: []string{"/bin/sh", "-c", `make setup && exec "$@"`, "legion-start", r.agent, "acp"}, ns: testerNamespace}
			r.pod.add(
				guardProcess{pid: peerShim, ppid: peerInit, exe: "/usr/bin/git", args: []string{"git", "maintenance", "run"}, ns: testerNamespace},
				wrapper,
			)
			check := r.check(t)
			if err := check.admit(sessionproxy.Peer{PID: peerAgent}); err == nil || check.found {
				t.Fatalf("the wrapper that has not started the agent yet was answered %v, and the check holds pid %d", err, check.pid)
			}
			wrapper.exe, wrapper.args = r.agent, []string{r.agent, "acp"}
			r.pod.add(wrapper, guardProcess{pid: peerOrphanAgent, ppid: peerInit, exe: r.agent, args: []string{r.agent, "-p", "write a row"}, ns: testerNamespace})
			for _, pid := range []int{peerOrphanAgent, peerAgentCopy, peerBroker, peerCommand, peerShim, peerInit} {
				if err := check.admit(sessionproxy.Peer{PID: pid}); err == nil {
					t.Errorf("pid %d was admitted, and the agent is pid %d", pid, peerAgent)
				}
			}
			if err := check.admit(sessionproxy.Peer{PID: peerAgent}); (err == nil) != admits {
				t.Errorf("the agent program was answered %v, want it admitted: %t", err, admits)
			}
			if err := check.admit(sessionproxy.Peer{PID: guardSelf}); err != nil {
				t.Errorf("the launcher was refused: %v", err)
			}
		})
	}
}

const sessionPeerTestOMPWrapper = `#!/bin/sh
# agent-session omp wrapper: installed entry point
real="$(dirname -- "$(readlink -f -- "$0")")/omp.real"
exec "$real" "$@"
`

func TestTheSessionPeerCheckAdmitsTheAgentBehindAnInstalledOMPWrapper(t *testing.T) {
	t.Parallel()
	r := newPeerRig(t)
	entry := filepath.Join(t.TempDir(), "omp")
	backing := entry + ".real"
	binary, err := os.ReadFile(launcherExe(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(backing, binary, 0o755); err != nil {
		t.Fatal(err)
	}
	r.start.AgentExecutable = entry
	r.pod.add(guardProcess{
		pid: peerAgent, ppid: peerShim, exe: backing,
		args: []string{backing, "--mode", "rpc"}, ns: testerNamespace,
	})

	const unmarked = "#!/bin/sh\n# This is not the marked installation wrapper.\nexec \"$0.real\" \"$@\"\n"
	if err := testexec.WriteFile(entry, []byte(unmarked), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := r.check(t).admit(sessionproxy.Peer{PID: peerAgent}); err == nil {
		t.Fatal("a sibling executable was admitted for an unmarked entry")
	}

	if err := testexec.WriteFile(entry, []byte(sessionPeerTestOMPWrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := r.check(t).admit(sessionproxy.Peer{PID: peerAgent}); err != nil {
		t.Fatalf("the agent behind the installed wrapper was refused: %v", err)
	}
}

// TestTheLegacySessionPeerTakesTheCompiledExecutableBesideTheEntry checks the rule of a start without
// launch reporting behind an image that wraps Oh My Pi twice: the agent is the compiled omp.real beside
// the entry the start names, never the second wrapper script beside the marked wrapper, and where
// neither file is compiled the start names no agent, so its check is refused.
func TestTheLegacySessionPeerTakesTheCompiledExecutableBesideTheEntry(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"double-wrapper", "no-compiled"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newPeerRig(t)
			entry := filepath.Join(t.TempDir(), "omp")
			wrapper := filepath.Join(t.TempDir(), "omp")
			for name, body := range map[string]string{
				wrapper:           sessionPeerTestOMPWrapper,
				wrapper + ".real": "#!/bin/sh\nexec /opt/omp/bin/omp.real \"$@\"\n",
			} {
				if err := testexec.WriteFile(name, []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(wrapper, entry); err != nil {
				t.Fatal(err)
			}
			r.start.AgentExecutable = entry
			if row == "no-compiled" {
				if _, err := newSessionPeer(r.manager, r.start, nil); err == nil || !strings.Contains(err.Error(), "which is not a compiled executable") {
					t.Fatalf("the check of a start whose omp.real files are both scripts = %v, want a refusal that names the script", err)
				}
				return
			}
			binary, err := os.ReadFile(launcherExe(t))
			if err != nil {
				t.Fatal(err)
			}
			if err := testexec.WriteFile(entry+".real", binary, 0o755); err != nil {
				t.Fatal(err)
			}
			dir, err := filepath.EvalSymlinks(filepath.Dir(entry))
			if err != nil {
				t.Fatal(err)
			}
			compiled := filepath.Join(dir, "omp.real")
			script, err := filepath.EvalSymlinks(wrapper + ".real")
			if err != nil {
				t.Fatal(err)
			}
			r.pod.add(
				guardProcess{pid: peerAgent, ppid: peerShim, exe: compiled, args: []string{compiled, "--mode", "rpc"}, ns: testerNamespace},
				guardProcess{pid: peerAgentCopy, ppid: peerShim, exe: script, args: []string{script, "--mode", "rpc"}, ns: testerNamespace},
			)
			check := r.check(t)
			if err := check.admit(sessionproxy.Peer{PID: peerAgent}); err != nil {
				t.Fatalf("the process that runs the compiled omp.real beside the entry was refused: %v", err)
			}
			if err := check.admit(sessionproxy.Peer{PID: peerAgentCopy}); err == nil {
				t.Fatal("the process that runs the second wrapper script beside the marked wrapper was admitted")
			}
		})
	}
}

func TestTheSessionPeerCheckOfAClaudeCodeGenerationAdmitsOnlyTheLauncher(t *testing.T) {
	t.Parallel()
	r := newPeerRig(t)
	exe := launcherExe(t)
	r.pod.add(
		guardProcess{pid: peerAgent, ppid: peerShim, exe: exe, args: []string{"legion", "claude-bridge", "--", "/usr/local/bin/claude", "-p"}, ns: testerNamespace},
		guardProcess{pid: peerBroker, ppid: peerAgent, exe: "/usr/local/bin/claude", args: []string{"/usr/local/bin/claude", "-p"}, ns: testerNamespace},
	)
	start := r.start
	start.AgentExecutable = ""
	check, err := newSessionPeer(r.manager, start, []string{claudelaunch.SessionVariable + "=" + claudelaunch.NewSessionID()})
	if err != nil {
		t.Fatalf("newSessionPeer of a Claude Code start: %v", err)
	}
	for _, pid := range []int{peerAgent, peerBroker, peerShim, peerCommand} {
		const want = "generation 4 does not run Oh My Pi, so only the launcher writes its session"
		if err := check.admit(sessionproxy.Peer{PID: pid}); err == nil || err.Error() != want {
			t.Errorf("pid %d was answered %v; want %q", pid, err, want)
		}
	}
	if err := check.admit(sessionproxy.Peer{PID: guardSelf}); err != nil {
		t.Errorf("the launcher was refused: %v", err)
	}
}

func TestTheSessionPeerCheckRefusesWithoutItsGenerationItsTableItsShimOrItsAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, r *peerRig)
		want   string
	}{
		{"no generation runs", func(_ *testing.T, r *peerRig) { r.manager.child = nil }, "generation 4 runs no process"},
		{"another generation runs", func(_ *testing.T, r *peerRig) { r.manager.child.generation = 5 }, "the role runs generation 5, not generation 4"},
		{"the table cannot be read", func(t *testing.T, r *peerRig) { r.manager.cfg.peerProc = filepath.Join(t.TempDir(), "absent") }, "read the process table: "},
		{"the role-init is gone", func(_ *testing.T, r *peerRig) { r.manager.child.pid = peerInit + 99 },
			fmt.Sprintf("the role-init of generation 4, pid %d, is not in the process table", peerInit+99)},
		{"the role-init has no shim", func(_ *testing.T, r *peerRig) {
			r.pod.add(
				guardProcess{pid: peerShim, ppid: peerInit, exe: "/usr/local/bin/legion-old", args: []string{"legion", "worker-shim"}, ns: testerNamespace},
				guardProcess{pid: peerOrphanShim, ppid: peerInit, exe: "/usr/bin/sleep", args: []string{"sleep", "600"}, ns: testerNamespace},
			)
		}, fmt.Sprintf("the role-init of generation 4, pid %d, has no shim", peerInit)},
		{"the shim has no agent", func(_ *testing.T, r *peerRig) {
			r.pod.add(guardProcess{pid: peerAgent, ppid: peerShim, exe: "/usr/bin/node", args: []string{"node", "agent.js"}, ns: testerNamespace})
		}, fmt.Sprintf("the shim of generation 4, pid %d, has no direct child that runs ", peerShim)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPeerRig(t)
			tc.change(t, r)
			check := r.check(t)
			err := check.admit(sessionproxy.Peer{PID: peerAgent})
			if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
				t.Fatalf("the agent's pid was answered %v; want a refusal starting %q", err, tc.want)
			}
			if check.found {
				t.Fatalf("the check pinned pid %d on a refusal", check.pid)
			}
			if err := check.admit(sessionproxy.Peer{PID: guardSelf}); err != nil {
				t.Fatalf("the launcher was refused: %v", err)
			}
		})
	}
}

type writerRig struct {
	m        *manager
	rolesDir string
	log      *lockedBuffer
	dialer   *sessionDialer
}

func newWriterRig(t *testing.T, database ompsessions.Database, dialer *sessionDialer) *writerRig {
	t.Helper()
	r := &writerRig{log: &lockedBuffer{}, dialer: dialer}
	r.rolesDir = namespaceScratch(t, filepath.Join("tester", RolePrivateDir, shimwire.GenerationDir(9), ompsessions.SocketName))
	if err := layOutRoles(r.rolesDir, "", map[string]string{"tester": ownToken("launcher-token-tester") + "\n"}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(r.rolesDir, SessionWriterDirName), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.tokenPath(), []byte(testWriterToken), 0o400); err != nil {
		t.Fatal(err)
	}
	managers, err := newManagers(launcherFor(t, Config{
		Connect: "tcp://127.0.0.1:1", Sandbox: "legion-legion-legion-208", PodUID: "pod-1", RolesDir: r.rolesDir, Roles: []string{"tester"},
		StopGrace: 5 * time.Second, Stdout: r.log, Stderr: r.log, SessionDatabase: database, SessionDialer: dialer.build,
	}), &pidGuard{})
	if err != nil {
		t.Fatal(err)
	}
	r.m = managers[0]
	return r
}

const testWriterToken = "fake-session-writer-token"

func (r *writerRig) tokenPath() string {
	return filepath.Join(r.rolesDir, SessionWriterDirName, SessionWriterTokenFile)
}

func (r *writerRig) generationDir(generation uint64) string {
	return generationDir(filepath.Join(r.rolesDir, "tester", RolePrivateDir), generation)
}

func (r *writerRig) session(t *testing.T, start shimwire.LauncherStart, env []string) (*sessionproxy.Proxy, string, error) {
	t.Helper()
	if err := os.MkdirAll(r.generationDir(start.Generation), 0o700); err != nil {
		t.Fatal(err)
	}
	proxy, clientURL, err := r.m.startSession(context.Background(), start, env, r.generationDir(start.Generation))
	if proxy != nil {
		t.Cleanup(func() { _ = proxy.Close() })
	}
	return proxy, clientURL, err
}

func TestGenerationSelectsTheAgentBeforePreparingTheSessionProxy(t *testing.T) {
	t.Parallel()
	entry := filepath.Join(t.TempDir(), "omp")
	original := testExecutable(t)
	if err := os.Symlink(original, entry); err != nil {
		t.Fatal(err)
	}
	replacement := entry + ".next"
	if err := os.Symlink("/bin/false", replacement); err != nil {
		t.Fatal(err)
	}
	dialer := &sessionDialer{addr: idleUpstream(t)}
	managers, err := newManagers(launcherFor(t, Config{
		Role: "tester", PrivateDir: shortTempDir(t), StopGrace: 500 * time.Millisecond,
		SessionDatabase: testDatabase,
		SessionDialer: func(ctx context.Context, signer sessionproxy.Signer) (sessionproxy.Dialer, error) {
			if err := os.Rename(replacement, entry); err != nil {
				return nil, err
			}
			return dialer.build(ctx, signer)
		},
	}), &pidGuard{})
	if err != nil {
		t.Fatal(err)
	}
	m := managers[0]
	t.Cleanup(m.stopActive)
	got := m.start(t.Context(), shimwire.LauncherStart{
		ID: "start-1", Generation: 1, Argv: []string{"/bin/sleep", "30"}, AgentExecutable: entry,
	}, startMark{})
	if !got.OK {
		t.Fatalf("the generation did not start: %+v", got)
	}
	if changed, err := os.Readlink(entry); err != nil || changed != "/bin/false" {
		t.Fatalf("the proxy setup did not replace the fixture entry: %q, %v", changed, err)
	}
	m.mu.Lock()
	selected := m.child.agent
	m.mu.Unlock()
	if selected != original {
		t.Fatalf("the generation selected %q after proxy setup, want the original %q", selected, original)
	}
}

func (d *sessionDialer) dials() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.bounds)
}

func testExecutable(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return self
}

func roleExecutable(t *testing.T, dir string) string {
	t.Helper()
	body, err := os.ReadFile(testExecutable(t))
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(dir, "launcher.test")
	if err := testexec.WriteFile(copied, body, 0o755); err != nil {
		t.Fatal(err)
	}
	withLauncher(t, func(cfg *Config) { cfg.launcherExecutable = func() (string, error) { return copied, nil } })
	return copied
}

//nolint:paralleltest // it sets environment variables of the whole process (sessionDatabaseAt).
func TestTheLaunchersOwnSessionConnectionsPassTheWriterCheck(t *testing.T) {
	database, dialer := sessionDatabaseAt(t, testdb.PlainDatabase(t, "legion_launcher_writer_test"))
	database.ImpersonateServiceAccount, database.WriterAudience = testServiceAccount, testWriterAudience
	shortenResumeLookup(t)
	useTraceScope(t, "1\n")
	r := newWriterRig(t, database, dialer)
	claude := []string{
		claudelaunch.SessionVariable + "=" + claudelaunch.NewSessionID(),
		ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, "CLAUDE_CONFIG_DIR=" + t.TempDir(),
	}
	for _, tc := range []struct {
		name  string
		start shimwire.LauncherStart
		env   []string
	}{
		{"an Oh My Pi generation", shimwire.LauncherStart{Generation: 4, AgentExecutable: testExecutable(t)}, nil},
		{"a Claude Code generation", shimwire.LauncherStart{Generation: 5}, claude},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, clientURL, err := r.session(t, tc.start, tc.env)
			if err != nil {
				t.Fatalf("startSession: %v; the launcher's log: %s", err, r.log.String())
			}
			before := dialer.dials()
			_, _, err = resumable(context.Background(), tc.env, "sessions/one.jsonl", clientURL, shortResumeLookup, nil)
			if !errors.Is(err, shimwire.SessionGone) {
				t.Fatalf("the resume lookup answered %v; want the table's answer that it holds no such session", err)
			}
			if after := dialer.dials(); after <= before {
				t.Fatalf("the fake dialer saw %d dials before the resume lookup and %d after it; want more", before, after)
			}
			before = dialer.dials()
			if _, err := sessionByID(context.Background(), tc.env, "01a1f5de-4835-7667-b005-e99e3e17edd3", clientURL, shortResumeLookup, nil); !errors.Is(err, shimwire.SessionGone) {
				t.Fatalf("the lookup of a session by its id answered %v; want the table's answer that it holds no such session", err)
			}
			if after := dialer.dials(); after <= before {
				t.Fatalf("the fake dialer saw %d dials before the lookup by id and %d after it; want more", before, after)
			}
			if tc.env != nil {
				keeper, err := newClaudeKeeper(tc.env, "", clientURL, nil)
				if err != nil {
					t.Fatal(err)
				}
				before := dialer.dials()
				if err := keeper.open(context.Background(), nil); err != nil {
					t.Fatalf("the keeper's connection: %v; the launcher's log: %s", err, r.log.String())
				}
				keeper.close()
				if after := dialer.dials(); after <= before {
					t.Fatalf("the fake dialer saw %d dials before the keeper's connection and %d after it; want more", before, after)
				}
			}
			if log := r.log.String(); strings.Contains(log, "refused a connection") {
				t.Fatalf("the proxy refused a connection of the launcher's own: %s", log)
			}
		})
	}
}

func TestAWriterGenerationIsRefusedUnlessYamaForbidsTracingTheAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		content string
		absent  bool
		want    string
	}{
		{"a scope of 0", "0\n", false, `and it reads "0": a process of the role could then trace the agent`},
		{"no scope file", "", true, "and it cannot be read: "},
		{"a scope that is no integer", "classic\n", false, `and it reads "classic": `},
		{"a scope of 1", "1\n", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := useTraceScope(t, tc.content)
			if tc.absent {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			r := newWriterRig(t, writerDatabase, &sessionDialer{addr: idleUpstream(t)})
			proxy, _, err := r.session(t, shimwire.LauncherStart{Generation: 4, AgentExecutable: testExecutable(t)}, nil)
			if tc.want == "" {
				if err != nil || proxy == nil {
					t.Fatalf("startSession = %v; want the generation's proxy", err)
				}
				return
			}
			prefix := "generation 4: the session writer token needs " + path + " to read 1 or more, "
			if err == nil || !strings.HasPrefix(err.Error(), prefix) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("startSession = %v; want a refusal starting %q and naming %q", err, prefix, tc.want)
			}
			if proxy != nil || r.dialer.dials() != 0 {
				t.Fatalf("the refused generation started a proxy (%v) or dialed (%d)", proxy != nil, r.dialer.dials())
			}
			if _, err := os.Stat(filepath.Join(r.generationDir(4), ompsessions.DSNFileName)); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("the refused generation wrote its URL file (%v)", err)
			}
		})
	}
}

func TestOnlyAGVisorWriterGenerationReadsTheTraceScope(t *testing.T) {
	t.Parallel()
	path := useTraceScope(t, "0\n")
	for _, tc := range []struct {
		name    string
		microVM bool
	}{
		{"a gVisor pod's", false},
		{"a microVM pod's", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWriterRig(t, writerDatabase, &sessionDialer{addr: idleUpstream(t)})
			r.m.cfg.MicroVM = tc.microVM
			proxy, _, err := r.session(t, shimwire.LauncherStart{Generation: 4, AgentExecutable: testExecutable(t)}, nil)
			if tc.microVM {
				if err != nil || proxy == nil {
					t.Fatalf("startSession = %v; want the generation's proxy, with %s read as nothing", err, path)
				}
				return
			}
			want := "generation 4: the session writer token needs " + path + ` to read 1 or more, and it reads "0": `
			if err == nil || !strings.HasPrefix(err.Error(), want) || proxy != nil {
				t.Fatalf("startSession = %v (a proxy: %v); want a refusal starting %q and no proxy", err, proxy != nil, want)
			}
		})
	}
}

func TestAnOhMyPiWriterStartMustNameItsAgentsExecutableAsAnAbsolutePath(t *testing.T) {
	t.Parallel()
	useTraceScope(t, "1\n")
	claude := []string{claudelaunch.SessionVariable + "=" + claudelaunch.NewSessionID()}
	overACP := func(executable string) *shimwire.LauncherAgentOrder {
		return &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramOhMyPi, Executable: executable}
	}
	for _, tc := range []struct {
		name  string
		agent string
		env   []string
		order *shimwire.LauncherAgentOrder
		want  string
	}{
		{"no agent executable", "", nil, nil, "generation 4: an Oh My Pi start with the session writer token must name the agent's executable (agentExecutable), and this start names none"},
		{"a relative agent executable", "omp", nil, nil, `generation 4: the agent's executable "omp" is not an absolute path`},
		{"an absolute agent executable", testExecutable(t), nil, nil, ""},
		{"a Claude Code start", "", claude, nil, ""},
		{"an order over ACP with no file", "", nil, overACP(""), "generation 4: an Oh My Pi order must name Oh My Pi's own file (agent.executable), and this one names none"},
		{"an order over ACP with a relative file", "", nil, overACP("omp"), `generation 4: the agent's executable "omp" is not an absolute path`},
		{"an order over ACP with an absolute file", "", nil, overACP(testExecutable(t)), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWriterRig(t, writerDatabase, &sessionDialer{addr: idleUpstream(t)})
			proxy, _, err := r.session(t, shimwire.LauncherStart{Generation: 4, AgentExecutable: tc.agent, Agent: tc.order}, tc.env)
			if tc.want == "" {
				if err != nil || proxy == nil {
					t.Fatalf("startSession = %v; want the generation's proxy", err)
				}
				return
			}
			if err == nil || err.Error() != tc.want {
				t.Fatalf("startSession = %v; want %q", err, tc.want)
			}
			if proxy != nil || r.dialer.dials() != 0 {
				t.Fatalf("the refused generation started a proxy (%v) or dialed (%d)", proxy != nil, r.dialer.dials())
			}
		})
	}
}

//nolint:paralleltest // it unsets environment variables of the whole process (holdMetadataVariables).
func TestTheMetadataEndpointExchangesItsOwnTokenAndNeverTheWriterToken(t *testing.T) {
	holdMetadataVariables(t, "")
	rolesDir := t.TempDir()
	identity := filepath.Join(rolesDir, WorkloadIdentityDirName, WorkloadIdentityTokenFile)
	writer := filepath.Join(rolesDir, SessionWriterDirName, SessionWriterTokenFile)
	for path, token := range map[string]string{identity: "fake-workload-identity-token", writer: testWriterToken} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		writeSubjectToken(t, path, token)
	}
	sts := &fakeSTS{t: t, tokenFile: identity, expiresIn: 3600}
	exchange := httptest.NewServer(sts)
	t.Cleanup(exchange.Close)
	cfg := Config{
		Connect: "tcp://127.0.0.1:1", Sandbox: "legion-legion-legion-208", PodUID: "pod-1", RolesDir: rolesDir, Roles: []string{"tester"},
		MicroVM: true, SessionDatabase: writerDatabase,
		Metadata: &MetadataConfig{WorkloadPool: testWorkloadPool, IdentityProvider: testIdentityProvider, address: "127.0.0.1:0", tokenURL: exchange.URL},
	}
	if err := cfg.validate(); err != nil {
		t.Fatalf("a microVM issue pod's launcher with a writer audience is refused: %v", err)
	}
	log := &lockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	stopped, address := serveMetadata(ctx, cfg, nil, func(format string, args ...any) { _, _ = fmt.Fprintf(log, format+"\n", args...) })
	if address == "" {
		cancel()
		t.Fatalf("the endpoint did not listen: %s", log.String())
	}
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the metadata endpoint's stop", stopped)
	})
	if response, body := getMetadata(t, "http://"+address, tokenPath, flavor); response.StatusCode != http.StatusOK {
		t.Fatalf("the endpoint answered the token request %d %s", response.StatusCode, redacted(body))
	}
	exchanges := sts.answered()
	if len(exchanges) != 1 || exchanges[0].subject != "fake-workload-identity-token" {
		t.Fatalf("the endpoint made %d exchanges; want one, of the workload-identity token and never the writer token", len(exchanges))
	}
}

const (
	peerPlanEnv    = "LEGION_SESSION_PEER_TEST_PLAN"
	peerStandInEnv = "LEGION_SESSION_PEER_TEST_STAND_IN"
)

type peerPlan struct {
	DSNFile  string
	RolesDir string
	End      time.Time
}

const (
	peerChildSaw     = "peer-child"
	peerAgentSaw     = "peer-agent"
	peerAgentEnviron = "peer-agent-environ"
	peerRelease      = "peer-release"
)

var actAsPreload = func() error { return errors.New("the preload's stand-in calls prctl, which needs Linux") }

func sessionPeerShim() int {
	var plan peerPlan
	if err := json.Unmarshal([]byte(os.Getenv(peerPlanEnv)), &plan); err != nil {
		fmt.Fprintln(os.Stderr, "shim stand-in:", err)
		return 1
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "shim stand-in:", err)
		return 1
	}
	args := reentryUntil(plan.End, "TestSessionPeerStandInHelper")
	agent := exec.Command(self, args...)
	agent.Env = append(shimwire.PreloadedAgentEnv(os.Environ(), nil, os.Getpid()), peerStandInEnv+"=agent")
	agent.Stdout, agent.Stderr = os.Stdout, os.Stderr
	if err := agent.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "shim stand-in:", err)
		return 1
	}
	return 0
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestSessionPeerStandInHelper(t *testing.T) {
	which := os.Getenv(peerStandInEnv)
	if which == "" {
		return
	}
	fail := func(err error) {
		fmt.Fprintf(os.Stderr, "%s stand-in: %v\n", which, err)
		os.Exit(2)
	}
	if err := actAsPreload(); err != nil {
		fail(err)
	}
	var plan peerPlan
	if err := json.Unmarshal([]byte(os.Getenv(peerPlanEnv)), &plan); err != nil {
		fail(err)
	}
	socket, err := peerSocket(plan.DSNFile)
	if err != nil {
		fail(err)
	}
	guard := waitBound(t)
	if which == "child" {
		release, err := heldFIFO(filepath.Join("/tmp", peerRelease))
		if err != nil {
			fail(err)
		}
		if err := sayInTmp(peerChildSaw, "connect="+peerConnect(socket, guard)); err != nil {
			fail(err)
		}
		if err := awaitFIFO(release); err != nil {
			fail(err)
		}
		exitHelper(t)
	}
	self, err := os.Executable()
	if err != nil {
		fail(err)
	}
	child := exec.Command(self, reentry(t, "TestSessionPeerStandInHelper")...)
	child.Env = append(os.Environ(), peerStandInEnv+"=child")
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	if err := child.Start(); err != nil {
		fail(err)
	}
	if !testwait.Holds(guard, 20*time.Millisecond, func() bool {
		_, err := os.Stat(filepath.Join("/tmp", peerChildSaw))
		return err == nil
	}) {
		fail(errors.New("the child never reported its connection"))
	}
	token := "read"
	if _, err := os.ReadFile(filepath.Join(plan.RolesDir, SessionWriterDirName, SessionWriterTokenFile)); err != nil {
		token = "unreadable"
	}
	if err := sayInTmp(peerAgentEnviron, strings.Join(os.Environ(), "\x00")); err != nil {
		fail(err)
	}
	if err := sayInTmp(peerAgentSaw, "token="+token+" connect="+peerConnect(socket, guard)); err != nil {
		fail(err)
	}
	_ = child.Wait()
	exitHelper(t)
}

func peerSocket(path string) (string, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	parsed, err := url.Parse(strings.TrimSpace(string(body)))
	if err != nil {
		return "", err
	}
	dir, port := parsed.Query().Get("host"), parsed.Query().Get("port")
	if dir == "" || port == "" {
		return "", fmt.Errorf("the URL file %s names no socket", path)
	}
	return filepath.Join(dir, ".s.PGSQL."+port), nil
}

func peerConnect(socket string, guard time.Duration) string {
	conn, err := net.DialTimeout("unix", socket, guard)
	if err != nil {
		return "unreachable: " + err.Error()
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(guard)); err != nil {
		return "unreachable: " + err.Error()
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		return "refused"
	}
	echoed := make([]byte, len("ping"))
	if _, err := io.ReadFull(conn, echoed); err != nil || string(echoed) != "ping" {
		return "refused"
	}
	return "admitted"
}

func sayInTmp(name, text string) error {
	path := filepath.Join("/tmp", name)
	if err := os.WriteFile(path+".tmp", []byte(text), 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func heldFIFO(path string) (*os.File, error) {
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_RDWR, 0)
}

func awaitFIFO(fifo *os.File) error {
	_, err := fifo.Read(make([]byte, 1))
	return errors.Join(err, fifo.Close())
}

func writeFIFO(path, line string) error {
	fifo, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|syscall.O_NONBLOCK, 0o644)
	if errors.Is(err, syscall.ENXIO) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = fifo.WriteString(line)
	return errors.Join(err, fifo.Close())
}

type peerGeneration struct {
	t *testing.T
	*writerRig
	exe, temp  string
	generation uint64
	overACP    bool
}

func startPeerGeneration(t *testing.T, microVM bool, env ...string) *peerGeneration {
	t.Helper()
	return startPeerGenerationBy(t, microVM, false, env...)
}

func startPeerGenerationBy(t *testing.T, microVM, overACP bool, env ...string) *peerGeneration {
	t.Helper()
	if err := helperCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	requireRoleNamespaces(t)
	useTraceScope(t, "1\n")
	scratch := namespaceScratch(t, "")
	exe := roleExecutable(t, scratch)
	home, homeMounts := filepath.Join(scratch, "home"), filepath.Join(scratch, "home-mounts")
	fixed := namespaceScratch(t, filepath.Join(RolePrivateDir, shimwire.GenerationDir(9), ompsessions.SocketName))
	for _, dir := range []string{filepath.Join(fixed, RoleGHDir), filepath.Join(fixed, RolePrivateDir), filepath.Join(fixed, RoleStateDir),
		filepath.Join(fixed, RoleAgentSecretsDir), home, homeMounts} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	temp := filepath.Join(scratch, "role-tmp")
	useRoleLayout(t, home, homeMounts, fixed, temp)
	database, dialer := writerDatabase, &sessionDialer{addr: echoUpstream(t)}
	if overACP {
		// The launcher itself keeps the claim of such a run in the database.
		database, dialer = sessionDatabaseAt(t, testdb.PlainDatabase(t, "legion_launcher_peer"))
		database.ImpersonateServiceAccount, database.WriterAudience = testServiceAccount, testWriterAudience
		dialer.addr = echoOrDatabase(t, dialer.addr)
	}
	g := &peerGeneration{t: t, writerRig: newWriterRig(t, database, dialer), exe: exe, temp: temp, generation: 1, overACP: overACP}
	g.m.cfg.MicroVM = microVM
	t.Cleanup(g.m.stopActive)
	plan, err := json.Marshal(peerPlan{
		DSNFile:  filepath.Join(generationDir(filepath.Join(fixed, RolePrivateDir), g.generation), ompsessions.DSNFileName),
		RolesDir: g.rolesDir,
		End:      reentryEnd(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	start := shimwire.LauncherStart{
		ID: "start-1", Generation: g.generation, Argv: []string{exe, shimArgument}, Env: append([]string{peerPlanEnv + "=" + string(plan)}, env...), AgentExecutable: exe,
	}
	if overACP {
		g.orderOverACP(&start)
	}
	if got := g.m.start(context.Background(), start, startMark{}); !got.OK {
		t.Fatalf("start = %#v; the launcher's log: %s", got, g.log.String())
	}
	g.said(peerAgentSaw)
	return g
}

// echoOrDatabase gives the address of a listener that sends back what a connection says when it begins with the
// stand-in agent's ping, and connects each other one to the database at address.
func echoOrDatabase(t *testing.T, address string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				first := make([]byte, len("ping"))
				if _, err := io.ReadFull(conn, first); err != nil {
					return
				}
				said := io.MultiReader(bytes.NewReader(first), conn)
				if string(first) == "ping" {
					_, _ = io.Copy(conn, said)
					return
				}
				database, err := net.Dial("tcp", address)
				if err != nil {
					return
				}
				defer func() { _ = database.Close() }()
				go func() {
					_, _ = io.Copy(conn, database)
					_ = conn.Close()
				}()
				_, _ = io.Copy(database, said)
			}()
		}
	}()
	return listener.Addr().String()
}

// orderOverACP makes start the order of an Oh My Pi run over ACP. Its program is the agent's stand-in, which speaks
// no ACP, so in place of the runner only the process is started and ended.
func (g *peerGeneration) orderOverACP(start *shimwire.LauncherStart) {
	start.Argv = append([]string{g.exe}, reentry(g.t, "TestSessionPeerStandInHelper")...)
	start.Env = append(start.Env, peerStandInEnv+"=agent", "HOME=/tmp", "XDG_STATE_HOME="+g.t.TempDir(),
		ompsessions.StorageVariable+"="+ompsessions.SQLStorage)
	start.AgentExecutable = ""
	start.Agent = &shimwire.LauncherAgentOrder{
		Program: shimwire.AgentProgramOhMyPi, Role: "tester", RoleType: "tester", Directory: "/", Executable: g.exe,
	}
	g.m.cfg.runAgent = func(ctx context.Context, _ agentrun.Settings, program agentrun.Program, host agentrun.Host, _ agentrun.Daemon, _ agentrun.Dispatch) error {
		process, err := host.Start(ctx, agentrun.Command{Argv: start.Argv, Environment: program.Command().Environment, Directory: "/"})
		if err != nil {
			return err
		}
		<-ctx.Done()
		end, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		return errors.Join(process.End(end), process.Close())
	}
}

func (g *peerGeneration) roleTmp(name string) string {
	return filepath.Join(g.temp, "tester", "tmp", name)
}

func (g *peerGeneration) said(name string) string {
	g.t.Helper()
	said, err := g.saidWithin(name, waitBound(g.t))
	if err != nil {
		g.t.Fatalf("%v; the launcher's log: %s", err, g.log.String())
	}
	return said
}

func (g *peerGeneration) saidWithin(name string, bound time.Duration) (string, error) {
	return awaitMarker(bound, name, func() (string, bool) {
		body, err := os.ReadFile(g.roleTmp(name))
		return string(body), err == nil
	}, func() (shimwire.LauncherExit, bool) { return generationExit(g.m, g.generation) })
}

func generationExit(m *manager, generation uint64) (shimwire.LauncherExit, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastExit == nil || m.lastExit.Generation != generation {
		return shimwire.LauncherExit{}, false
	}
	return *m.lastExit, true
}

func (g *peerGeneration) release() {
	if err := writeFIFO(g.roleTmp(peerRelease), "release\n"); err != nil {
		g.t.Error(err)
	}
}

func TestARealRolesAgentIsAdmittedAndItsChildIsRefused(t *testing.T) {
	t.Parallel()
	g := startPeerGeneration(t, false)
	defer g.release()
	_, agent := g.requireAgentAdmittedAndChildRefused()
	if !dumpableAsTheCheckReads(t, agent.PID) {
		t.Errorf("the agent, pid %d, of a gVisor pod's generation is not dumpable; want it dumpable, as no preload made it otherwise", agent.PID)
	}
}

func TestARealRunOverACPIsAdmittedAndItsChildIsRefused(t *testing.T) {
	g := startPeerGenerationBy(t, false, true)
	defer g.release()
	g.requireAgentAdmittedAndChildRefused()
}

func dumpableAsTheCheckReads(t *testing.T, pid int) bool {
	t.Helper()
	dir := filepath.Join("/proc", strconv.Itoa(pid))
	dirOwner, err := ownerOf(dir)
	if err != nil {
		t.Fatal(err)
	}
	statusOwner, err := ownerOf(filepath.Join(dir, "status"))
	if err != nil {
		t.Fatal(err)
	}
	return statusOwner == dirOwner
}

func (g *peerGeneration) requireAgentAdmittedAndChildRefused() (*memoryguard.Table, *memoryguard.Process) {
	t := g.t
	t.Helper()
	if said := g.said(peerChildSaw); said != "connect=refused" {
		t.Errorf("the agent's child saw %q; want its connection refused", said)
	}
	if said := g.said(peerAgentSaw); said != "token=unreadable connect=admitted" {
		t.Errorf("the agent saw %q; want the writer token unreadable and its connection admitted", said)
	}
	if dials := g.dialer.dials(); dials != 2 && !g.overACP {
		t.Errorf("the fake dialer saw %d dials; want the proof dial and the agent's", dials)
	}
	g.m.mu.Lock()
	roleInit := g.m.child.pid
	g.m.mu.Unlock()
	table, err := memoryguard.Scan("/proc")
	if err != nil {
		t.Fatal(err)
	}
	init, ok := table.Get(roleInit)
	if !ok {
		t.Fatalf("the role-init, pid %d, is not in the process table", roleInit)
	}
	shim := init
	if !g.overACP {
		shim = roleShim(table, init, g.exe)
	}
	if shim == nil || len(table.Children(shim.PID)) != 1 {
		t.Fatalf("the role-init, pid %d, has no agent program that is its one child, or that of its shim", roleInit)
	}
	agent := table.Children(shim.PID)[0]
	if len(table.Children(agent.PID)) != 1 {
		t.Fatalf("the agent, pid %d, has %d children; want its one child", agent.PID, len(table.Children(agent.PID)))
	}
	child := table.Children(agent.PID)[0]
	want := fmt.Sprintf("sessionproxy: refused a connection to %s from pid %d (%q): pid %d is not the agent of generation 1, which is pid %d",
		testInstance, child.PID, child.Name, child.PID, agent.PID)
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return strings.Contains(g.log.String(), want) }) {
		t.Fatalf("the launcher's log holds no line %q: %s", want, g.log.String())
	}
	if refusals := strings.Count(g.log.String(), "refused a connection"); refusals != 1 {
		t.Errorf("the launcher's log holds %d refusals; want the child's alone: %s", refusals, g.log.String())
	}
	return table, agent
}

func TestTheWriterTokenIsInNoEnvironmentAndNoFileOfItsGeneration(t *testing.T) {
	t.Parallel()
	g := startPeerGeneration(t, false)
	defer g.release()
	for _, entry := range strings.Split(g.said(peerAgentEnviron), "\x00") {
		if strings.Contains(entry, g.tokenPath()) || strings.Contains(entry, testWriterToken) {
			t.Errorf("the generation's environment holds the writer token's path or content: %q", entry)
		}
	}
	if !strings.Contains(g.said(peerAgentEnviron), peerPlanEnv+"=") {
		t.Fatal("the agent's environment file does not hold the start's own environment")
	}
	files := 0
	err := filepath.WalkDir(g.generationDir(1), func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		files++
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(body, []byte(g.tokenPath())) || bytes.Contains(body, []byte(testWriterToken)) {
			t.Errorf("%s holds the writer token's path or content", path)
		}
		return nil
	})
	if err != nil || files == 0 {
		t.Fatalf("read the generation's directory: %v (%d files)", err, files)
	}
}
