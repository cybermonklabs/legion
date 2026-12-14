package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The single-role launcher form exercises the authenticated protocol without pretending to
// reproduce production's multi-role namespace-init isolation. Child launchers use mapped
// scratch mounts and the isolated PostgreSQL directly; existing callers retain their injected
// Cloud SQL proxy dialer.
type idleRigPods struct {
	t              *testing.T
	childBinary    string
	sessionDSNFile string
	children       []*idleRigLauncherChild
	processStarts  []idleRigProcessStart
	// statesSent is when each launcher, by pod uid and role, last had a state frame written to the
	// daemon. A launcher sends its state only after the daemon acknowledged its hello, and the
	// daemon reads a pod's workspace only through a launcher whose state it has.
	statesSent map[string]time.Time
	// launch is how the launchers of a pod run, asked when the pod is Ready: the worker stream
	// they dial and whether they run as a microVM pod's (launcher.Config's Connect and MicroVM),
	// or ok false where none of them may start.
	launch func(pod, podUID string) (connect string, microVM, ok bool)
	// session is the Cloud SQL session database the launchers proxy to, and dial is its upstream.
	session ompsessions.Database
	dial    func(ctx context.Context, signer sessionproxy.Signer) (sessionproxy.Dialer, error)

	mu sync.Mutex
	// running is each live pod's launchers, by pod name.
	running map[string]*idleRigPodProcesses
	// logs is every launcher's own log, for a failure to name what the pod did.
	logs *syncBuffer
	// started counts the launchers started for a pod, by pod name: a pod that came back is a
	// second start, which is what a wake must produce.
	started map[string]int
	// stopped counts pods whose launchers and child processes have all ended.
	stopped map[string]int
	ghDirs  map[string]map[string]string // pod and slot to the directory of projected gh files

	// dirMu guards dirNext, the counter privateDir numbers each launcher's directory with.
	// dirRoot is set once, in newIdleRigPods, and only read afterwards.
	dirMu   sync.Mutex
	dirRoot string
	dirNext int

	// workspace is the issue workspace every launcher of the rig reads when the daemon asks
	// (launcher.Config.Workspace): a jj workspace holding no work, of a shared clone, both where
	// provisioning lays them out (workspace.Location), since the launcher's read runs the
	// workspace guards, which derive the clone from that layout (workspace.GuardJJ). It is made once
	// in newIdleRigPods, so the release of a pod no claim owns reads it clean through the pod's
	// launcher (R6). The launcher's own working directory is the test package's, which is no jj
	// workspace.
	workspace string
}

// idleRigPodProcesses is one pod's launchers and what runs beside them (run): the worker stream
// the launchers dial, the context that stops them all and the wait that their goroutines have
// ended.
type idleRigPodProcesses struct {
	connect string
	ctx     context.Context
	cancel  context.CancelFunc
	done    sync.WaitGroup
	dirs    []string
}

// run runs f on a goroutine of the pod's: f's context ends when the pod is gone, and podGone
// waits for f to return before it removes the pod's directories. f may call run itself, since
// the goroutine it runs on is counted until it returns, so the wait cannot end in between.
func (processes *idleRigPodProcesses) run(f func(ctx context.Context)) {
	processes.done.Add(1)
	go func() {
		defer processes.done.Done()
		f(processes.ctx)
	}()
}

func newIdleRigPods(t *testing.T, launch func(pod, podUID string) (connect string, microVM, ok bool), session ompsessions.Database, dial func(ctx context.Context, signer sessionproxy.Signer) (sessionproxy.Dialer, error)) *idleRigPods {
	t.Helper()
	// Each launcher's private directory is a numbered subdirectory of this root, and the unix
	// socket of a generation's session database proxy is `<dir>/g<n>/.s.PGSQL.5432`. A unix
	// socket path is bounded (docs/testing.md), so the root comes from testtmp.Dir,
	// told the longest path a launcher builds under it: a counter, the generation directory and
	// the session socket's name, written with the constants production uses. The helper measures
	// the root it made against that path and takes a shorter base where the machine's own
	// temporary directory leaves too little room. The root is made here, on the test's own
	// goroutine, because testtmp.Dir ends in t.Fatalf when neither base takes a directory, and
	// privateDir runs on the fake Kubernetes server's goroutine, where a t.Fatalf would stop
	// that goroutine alone and leave the test to run to its deadline.
	root := testtmp.Dir(t, filepath.Join("999", shimwire.GenerationDir(999), ompsessions.SocketName))
	located, err := workspace.Location(t.TempDir(), ghrepo.MustParse("acme/widgets"), "legion-208")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Dir(located.Clone), filepath.Dir(located.Dir)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	jj := fixturegit.Isolated(t, t.TempDir())
	jj.Run(filepath.Dir(located.Clone), fixturegit.JJInit(located.Clone, false)...)
	jj.Run(located.Clone, "jj", "workspace", "add", located.Dir, "--name", "legion-208", "-R", located.Clone)
	p := &idleRigPods{t: t, launch: launch, session: session, dial: dial,
		running: map[string]*idleRigPodProcesses{}, logs: &syncBuffer{}, started: map[string]int{},
		ghDirs:  map[string]map[string]string{},
		dirRoot: root, workspace: located.Dir}
	p.stopped = map[string]int{}
	t.Cleanup(p.stopAll)
	return p
}

// podReady starts a launcher for each role of the pod, with that role's own launcher token and
// the stream and MicroVM launch answers for the pod; a pod launch refuses gets no launcher and
// counts no start. Before each launcher starts, record is handed its role, its private directory
// and the pod's processes, beside which record may run its own (idleRigPodProcesses.run).
func (p *idleRigPods) podReady(pod, podUID string, roles map[string]string, record func(role, dir string, processes *idleRigPodProcesses)) {
	connect, microVM, ok := p.launch(pod, podUID)
	if !ok {
		return
	}
	p.mu.Lock()
	if _, live := p.running[pod]; live {
		p.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	processes := &idleRigPodProcesses{connect: connect, ctx: ctx, cancel: cancel}
	p.running[pod] = processes
	p.started[pod]++
	p.mu.Unlock()
	for role, token := range roles {
		dir, err := p.privateDir()
		if err != nil {
			p.t.Errorf("make the private directory of %s/%s: %v", pod, role, err)
			continue
		}
		gh, err := p.ghDir(pod, role)
		if err != nil {
			p.t.Errorf("make the gh directory of %s/%s: %v", pod, role, err)
			continue
		}
		processes.dirs = append(processes.dirs, dir)
		record(role, dir, processes)
		if p.childBinary != "" {
			p.startLauncherChild(pod, podUID, role, token, dir, gh, microVM, processes)
			continue
		}
		cfg := launcher.Config{
			Connect: connect, MicroVM: microVM, Token: token, Sandbox: pod, Role: role, PodUID: podUID, PrivateDir: dir,
			Stdout: p.logs, Stderr: p.logs, StopGrace: 10 * time.Second,
			SessionDatabase: p.session, SessionDialer: p.dial, Workspace: p.workspace, GHDir: gh,
		}
		processes.run(func(ctx context.Context) {
			if err := launcher.Run(ctx, cfg); err != nil && ctx.Err() == nil {
				fmt.Fprintf(p.logs, "launcher %s/%s: %v\n", pod, role, err)
			}
		})
	}
}

func (p *idleRigPods) ghDir(pod, slot string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if dir, ok := p.ghDirs[pod][slot]; ok {
		return dir, nil
	}
	dir, err := p.privateDir()
	if err != nil {
		return "", err
	}
	if p.ghDirs[pod] == nil {
		p.ghDirs[pod] = map[string]string{}
	}
	p.ghDirs[pod][slot] = dir
	return dir, nil
}

// project replaces whole files, so a launcher cannot read a partially written credential.
func (p *idleRigPods) project(pod, slot string, data map[string][]byte) {
	root, err := p.ghDir(pod, slot)
	if err != nil {
		p.t.Errorf("make the gh directory of %s/%s: %v", pod, slot, err)
		return
	}
	for key, hosts := range data {
		dir, ok := sandbox.GitHubHostsDir(key)
		if !ok {
			continue
		}
		rendered := ghconfig.Rendered{Hosts: string(hosts), Config: string(data[sandbox.GitHubConfigKey(dir)])}
		if _, err := ghconfig.Write(filepath.Join(root, filepath.FromSlash(dir)), rendered, paneuser.Modes{}); err != nil {
			p.t.Errorf("project the gh files of %s/%s: %v", pod, slot, err)
			return
		}
	}
}

// privateDir is one launcher's private directory, where its generations' credentials and the unix
// socket of each generation's session database proxy live: a numbered subdirectory of the root
// newIdleRigPods made, whose budget that function explains.
//
// The root was `<os.TempDir()>/p<pid>` before, which two takers could share. dirRoot is a field
// of each idleRigPods value, but that path was the same for every value in one process, so two
// rigs in one run shared the root, not only two runs on one host; and a role process runs in a
// PID namespace of its own, where small process ids repeat, so even two hosts' runs collided.
// Takers that share a root delete each other's live sockets when one of them cleans up.
// os.MkdirTemp, which testtmp.Dir makes its root with, creates with O_EXCL, so no two takers
// can share a root or remove what another still serves.
func (p *idleRigPods) privateDir() (string, error) {
	p.dirMu.Lock()
	defer p.dirMu.Unlock()
	p.dirNext++
	dir := filepath.Join(p.dirRoot, strconv.Itoa(p.dirNext))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

// podGone stops every launcher of the pod and waits for them, as the kubelet's stop of the
// container does: the pod is gone, so nothing of it may still answer the daemon.
func (p *idleRigPods) podGone(pod string) {
	p.mu.Lock()
	processes, live := p.running[pod]
	delete(p.running, pod)
	gh := p.ghDirs[pod]
	delete(p.ghDirs, pod)
	p.mu.Unlock()
	if live {
		processes.cancel()
		processes.done.Wait()
		for _, dir := range processes.dirs {
			_ = os.RemoveAll(dir)
		}
		p.mu.Lock()
		p.stopped[pod]++
		p.mu.Unlock()
	}
	for _, dir := range gh {
		_ = os.RemoveAll(dir)
	}
}

func (p *idleRigPods) stopAll() {
	p.mu.Lock()
	pods := make([]string, 0, len(p.running))
	for pod := range p.running {
		pods = append(pods, pod)
	}
	p.mu.Unlock()
	for _, pod := range pods {
		p.podGone(pod)
	}
}

// starts is how many times the pod's launchers were started: one per pod the rig saw Ready.
func (p *idleRigPods) starts(pod string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.started[pod]
}

func (p *idleRigPods) stops(pod string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stopped[pod]
}

// log is every launcher's output so far.
func (p *idleRigPods) log() string { return p.logs.String() }

type idleRigLauncherChild struct {
	pod, podUID, role string
	pid               int
	done              chan struct{}
}

type idleRigProcessStart struct {
	pod, podUID, role string
	generation        uint64
	pid               int
}

func idleRigLauncherBinary(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "legion")
	build := exec.Command("go", "build", "-p=1", "-o", binary, "./cmd/legion")
	build.Dir = testcheckout.In(t, "../..")
	build.Env = append(os.Environ(), "GOFLAGS=")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the launcher's legion binary: %v\n%s", err, output)
	}
	return binary
}

// privateSessionFile writes the session database the launchers' resume reads, the rig's own
// PostgreSQL. A launcher opens one connection to it (ompsessions), and PostgreSQL refuses pgxpool's
// own pool_* settings as unknown run-time parameters, so they are dropped from the DSN.
func (p *idleRigPods) privateSessionFile(dsn string) string {
	p.t.Helper()
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Scheme == "" {
		p.t.Fatalf("the rig's session database DSN is not a URL: %v", err)
	}
	query := parsed.Query()
	for key := range query {
		if strings.HasPrefix(key, "pool_") {
			query.Del(key)
		}
	}
	parsed.RawQuery = query.Encode()
	file := filepath.Join(p.dirRoot, "session-dsn")
	if err := os.WriteFile(file, []byte(parsed.String()), 0o600); err != nil {
		p.t.Fatalf("write the launchers' isolated session database pointer: %v", err)
	}
	return file
}

func (p *idleRigPods) startLauncherChild(pod, uid, role, token, dir, gh string, microVM bool, processes *idleRigPodProcesses) {
	tokenFile := filepath.Join(dir, "launcher-token")
	if err := os.WriteFile(tokenFile, []byte(token), 0o600); err != nil {
		p.t.Errorf("write %s/%s launcher token: %v", pod, role, err)
		return
	}
	relay, err := testnats.ListenLoopback()
	if err != nil {
		p.t.Errorf("listen for %s/%s launcher: %v", pod, role, err)
		return
	}
	processes.run(func(ctx context.Context) {
		defer relay.Close()
		stop := context.AfterFunc(ctx, func() { _ = relay.Close() })
		defer stop()
		for {
			local, err := relay.Accept()
			if err != nil {
				return
			}
			processes.run(func(ctx context.Context) {
				defer local.Close()
				upstream, err := (&net.Dialer{}).DialContext(ctx, "tcp", strings.TrimPrefix(processes.connect, "tcp://"))
				if err != nil {
					if ctx.Err() == nil {
						fmt.Fprintf(p.logs, "dial %s/%s launcher upstream: %v\n", pod, role, err)
					}
					return
				}
				defer upstream.Close()
				stop := context.AfterFunc(ctx, func() { _ = local.Close(); _ = upstream.Close() })
				defer stop()
				copied := make(chan struct{})
				go func() {
					defer close(copied)
					p.forwardLauncher(local, upstream, pod, uid, role, gh, true)
					_ = local.Close()
				}()
				p.forwardLauncher(upstream, local, pod, uid, role, gh, false)
				_ = upstream.Close()
				_ = local.Close()
				<-copied
			})
		}
	})
	args := []string{"launcher", "--connect", "tcp://" + relay.Addr().String(), "--sandbox", pod, "--pod-uid", uid,
		"--token-file", tokenFile, "--role", role, "--private-dir", dir, "--stop-grace", "10s"}
	if microVM {
		args = append(args, "--"+launcher.MicroVMFlag)
	}
	cmd := exec.CommandContext(processes.ctx, p.childBinary, args...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = p.workspace, p.logs, p.logs
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 15 * time.Second
	if err := cmd.Start(); err != nil {
		p.t.Errorf("start %s/%s launcher child: %v", pod, role, err)
		return
	}
	child := &idleRigLauncherChild{pod: pod, podUID: uid, role: role, pid: cmd.Process.Pid, done: make(chan struct{})}
	p.mu.Lock()
	p.children = append(p.children, child)
	p.mu.Unlock()
	processes.run(func(ctx context.Context) {
		err := cmd.Wait()
		close(child.done)
		if ctx.Err() == nil {
			p.t.Errorf("launcher child %s/%s PID %d exited while its pod remained: %v\n%s", pod, role, child.pid, err, p.log())
		}
	})
}

// The rig models container mounts; authentication and control frames cross unchanged.
func (p *idleRigPods) forwardLauncher(dst io.Writer, src io.Reader, pod, uid, role, gh string, fromDaemon bool) {
	reader := bufio.NewReader(src)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		var header struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(line, &header); err != nil {
			p.t.Errorf("decode launcher frame header: %v", err)
			return
		}
		if fromDaemon && header.Type == shimwire.TypeLauncherStart {
			var start shimwire.LauncherStart
			if err := json.Unmarshal(line, &start); err != nil {
				p.t.Errorf("decode launcher start for mount mapping: %v", err)
				return
			}
			oldGH := shimwire.EnvValue(start.Env, "LEGION_GH_OWNERS_DIR")
			for i, entry := range start.Env {
				name, value, _ := strings.Cut(entry, "=")
				switch name {
				case ompsessions.DSNFileVariable:
					value = p.sessionDSNFile
				case "LEGION_GH_OWNERS_DIR":
					value = gh
				case "GH_CONFIG_DIR":
					if oldGH != "" && strings.HasPrefix(value, oldGH+"/") {
						value = gh + strings.TrimPrefix(value, oldGH)
					}
				case "LEGION_WORKSPACE":
					value = p.workspace
				}
				start.Env[i] = name + "=" + value
			}
			line, err = json.Marshal(start)
			if err != nil {
				p.t.Errorf("encode mapped launcher start: %v", err)
				return
			}
			line = append(line, '\n')
		}
		if !fromDaemon && header.Type == shimwire.TypeLauncherState {
			var state shimwire.LauncherState
			if err := json.Unmarshal(line, &state); err != nil {
				p.t.Errorf("decode launcher's actual process state: %v", err)
				return
			}
			if state.Child != nil {
				seen := idleRigProcessStart{pod: pod, podUID: uid, role: role, generation: state.Child.Generation, pid: state.Child.PID}
				p.mu.Lock()
				found := false
				for _, prior := range p.processStarts {
					if prior == seen {
						found = true
						break
					}
				}
				if !found {
					p.processStarts = append(p.processStarts, seen)
				}
				p.mu.Unlock()
			}
		}
		if _, err := io.Copy(dst, bytes.NewReader(line)); err != nil {
			return
		}
		if !fromDaemon && header.Type == shimwire.TypeLauncherState {
			p.mu.Lock()
			if p.statesSent == nil {
				p.statesSent = map[string]time.Time{}
			}
			p.statesSent[uid+"/"+role] = time.Now()
			p.mu.Unlock()
		}
	}
}

func (p *idleRigPods) launcherChildren(pod string) []*idleRigLauncherChild {
	p.mu.Lock()
	defer p.mu.Unlock()
	var children []*idleRigLauncherChild
	for _, child := range p.children {
		if child.pod == pod {
			children = append(children, child)
		}
	}
	return children
}

// stateSentSince reports whether the launcher of role in the pod with uid podUID had a state
// frame written to the daemon after since.
func (p *idleRigPods) stateSentSince(podUID, role string, since time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.statesSent[podUID+"/"+role].After(since)
}

func (p *idleRigPods) actualStarts(pod, role string) []idleRigProcessStart {
	p.mu.Lock()
	defer p.mu.Unlock()
	var starts []idleRigProcessStart
	for _, start := range p.processStarts {
		if start.pod == pod && start.role == role {
			starts = append(starts, start)
		}
	}
	return starts
}

// idleRigDialer dials the rig's Postgres for the launcher's session proxy: the upstream a pod's
// Cloud SQL connector is in production, here a plain TCP connection to the test database's server.
type idleRigDialer struct{ address string }

func (d idleRigDialer) Dial(ctx context.Context, _ string) (net.Conn, error) {
	var dialer net.Dialer
	return dialer.DialContext(ctx, "tcp", d.address)
}

func (idleRigDialer) Close() error { return nil }

// idleRigWriteSessionRow records a session file in the rig's session table, as the agent's Oh My
// Pi does when it writes its session: the launcher refuses to resume a session the table does not
// hold (internal/launcher's sessionWritten), so every session the rig resumes has a row.
func idleRigSessionTable() string {
	return `create table if not exists omp_session_files (
		path text primary key,
		mtime_ms bigint not null,
		content bytea not null default ''
	)`
}

// idleRigSessionFile is the session file the rig's stand-in agent of role reports to the daemon,
// the path a resume names. It is the shape a pod's Oh My Pi writes under its own state directory.
func idleRigSessionFile(issue, role string) string {
	return "/legion/sessions/" + issue + "-" + role + ".jsonl"
}

// idleRigLegionTool writes, under dir, the `legion` the pod's launcher runs as the role process:
// a shell script that re-enters this test binary as TestIdleRigRoleProcess with the whole argv
// the launcher was told, in the shape of packages/daemon/internal/capabilities/image_test.go's
// fakeOmp. The role process the real launcher starts in a pod is `legion worker-shim … -- <omp
// argv>`; this stand-in is that whole process, Oh My Pi included: it speaks the worker stream's
// frames, registers with the daemon, reports ready, claims its role on the Envoy listener, and
// records every message it is given. The script names the rig that process serves, rigURL, in
// idleRigURLVariable itself, so the rig's own test process never sets it: each rig writes its own
// stand-in (toolsDir), and the rigs run beside each other, which a t.Setenv refuses. Where the
// test binary has a deadline, the script also names in idleRigDeadlineVariable the moment the
// process's requests to the daemon's API end, idleRigRequestSpare before that deadline, since the
// process runs with -test.timeout=0 and reads none of its own; under -timeout 0 it names none.
func idleRigLegionTool(t *testing.T, dir, rigURL string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "legion")
	script := "#!/bin/sh\n" + idleRigURLVariable + "=" + shellQuote(rigURL) + "\nexport " + idleRigURLVariable + "\n"
	if deadline, bounded := t.Deadline(); bounded {
		script += idleRigDeadlineVariable + "=" + shellQuote(deadline.Add(-idleRigRequestSpare).UTC().Format(time.RFC3339Nano)) +
			"\nexport " + idleRigDeadlineVariable + "\n"
	}
	script += "exec " + shellQuote(self) + " -test.run='^TestIdleRigRoleProcess$' -test.timeout=0 -test.count=1 \"$@\"\n"
	if err := execfile.Write(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write the rig's legion stand-in: %v", err)
	}
	return path
}

// shellQuote is one argument as a POSIX shell reads it.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// idleRigAgentTool is the agent command the shim's argv ends with, which the stand-in records and
// never runs: a path that names the agent the pod would have started.
func idleRigAgentTool(t *testing.T, dir string) []string {
	t.Helper()
	path := filepath.Join(dir, "omp")
	if err := execfile.Write(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write the rig's omp stand-in: %v", err)
	}
	return []string{path}
}
