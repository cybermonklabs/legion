package daemon

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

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
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// idleRigPods runs the processes of every pod the rig's Kubernetes stand-in reports Ready: one
// real `legion launcher` per role of the pod, started in this process as
// packages/daemon/cmd/legion/launcher_test.go starts the command's launcher (launcher.Run over the
// address the daemon's worker stream bound, with the role's own token), and stopped when the pod
// is deleted.
//
// It is the launcher's single-role form, one Run per role rather than one Run for the whole pod's
// roles directory. An issue pod's container runs the roles-dir form, which starts every role
// generation as the init of new user, mount, PID and IPC namespaces over the worker image's
// layout (`legion launcher role-init`, internal/launcher/roleinit_linux.go), and this container
// has neither that layout nor a way to make its mount points. The daemon's side of the protocol is
// the same either way: one authenticated launcher connection per role, each reporting its own
// child's state.
//
// Each launcher's generations keep their Oh My Pi session in the rig's Postgres, through the
// launcher's own session proxy: the runtime is configured with the cloudsql-iam store, so a
// resume's session lookup goes through the proxy's socket (internal/launcher's startSession and
// resumable) rather than through a providers mount this container cannot have, and the proxy's
// upstream dialer is a plain TCP dial of the test database.
type idleRigPods struct {
	t *testing.T
	// launch is how the launchers of a pod run, asked when the pod is Ready: the worker stream
	// they dial and whether they run as a microVM pod's (launcher.Config's Connect and MicroVM),
	// or ok false where none of them may start.
	launch func(pod, podUID string) (connect string, microVM, ok bool)
	// session is the Cloud SQL session database the launchers proxy to, and dial is its upstream.
	session ompsessions.Database
	dial    func(ctx context.Context, signer sessionproxy.Signer) (sessionproxy.Dialer, error)

	mu sync.Mutex
	// running is each live pod's launchers, by the pod's cluster and name (idleRigPodKey): two
	// clusters may each hold a pod of one name, since a pod is named for its claim and not for
	// where it runs.
	running map[string]*idleRigPodProcesses
	// stopping is each pod whose stop (podGone) has taken it out of running and still waits for its
	// launchers to end, and with them the role processes they started (runs).
	stopping map[string]bool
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

	// workspace is the workspace a launcher of a pod of no issue reads when the daemon asks
	// (launcher.Config.Workspace), and workspaces is each issue's own, by issue key
	// (addIssueWorkspace), which a launcher of the issue's pod reads instead: each a jj workspace
	// holding no work, of one shared clone, where provisioning lays them out (workspace.Location),
	// since the launcher's read runs the workspace guards, which derive the clone from that layout
	// (workspace.GuardJJ). The default is made in newIdleRigPods, so the release of a pod no claim
	// owns reads it clean through the pod's launcher (R6); an issue's own lets a test write work
	// into that issue's workspace alone. The launcher's own working directory is the test
	// package's, which is no jj workspace.
	workspace     string
	workspaces    map[string]string
	workspaceRoot string
	jj            fixturegit.Runner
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
	// socket path is bounded (docs/testing/unix-sockets-in-go-tests.md), so the root comes from testtmp.Dir,
	// told the longest path a launcher builds under it: a counter, the generation directory and
	// the session socket's name, written with the constants production uses. The helper measures
	// the root it made against that path and takes a shorter base where the machine's own
	// temporary directory leaves too little room. The root is made here, on the test's own
	// goroutine, because testtmp.Dir ends in t.Fatalf when neither base takes a directory, and
	// privateDir runs on the pod's own goroutine (idleRigPodProcesses.run), where a t.Fatalf
	// would stop that goroutine alone and leave the test to run to its deadline.
	root := testtmp.Dir(t, filepath.Join("999", shimwire.GenerationDir(999), ompsessions.SocketName))
	workspaceRoot := t.TempDir()
	located, err := workspace.Location(workspaceRoot, ghrepo.MustParse("acme/widgets"), "legion-208")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Dir(located.Clone), filepath.Dir(located.Dir)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The shared clone is colocated, as provisioning makes it (workspace's `jj git init
	// --colocate`): a launcher's read of a workspace that holds work walks it in Git through the
	// clone's own .git (workspace.ReadWork, gitReadOptions), which a clone with no .git refuses
	// with "not a git repository".
	jj := fixturegit.Isolated(t, t.TempDir())
	jj.Ctx = testwait.Context(t)
	jj.Run(filepath.Dir(located.Clone), fixturegit.JJInit(located.Clone, true)...)
	jj.Run(located.Clone, "jj", "workspace", "add", located.Dir, "--name", "legion-208", "-R", located.Clone)
	p := &idleRigPods{t: t, launch: launch, session: session, dial: dial,
		running: map[string]*idleRigPodProcesses{}, stopping: map[string]bool{}, logs: &syncBuffer{}, started: map[string]int{},
		ghDirs:  map[string]map[string]string{},
		dirRoot: root, workspace: located.Dir, workspaces: map[string]string{}, workspaceRoot: workspaceRoot, jj: jj}
	p.stopped = map[string]int{}
	t.Cleanup(p.stopAll)
	return p
}

// addIssueWorkspace lays out issue's own workspace in the shared clone, where provisioning lays out
// the issue's (workspace.Location), for the launchers of the issue's pod to read (podReady). It
// runs on the test's goroutine, before the issue's pod is first ready.
func (p *idleRigPods) addIssueWorkspace(issue string) {
	p.t.Helper()
	located, err := workspace.Location(p.workspaceRoot, ghrepo.MustParse("acme/widgets"), issue)
	if err != nil {
		p.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(located.Dir), 0o755); err != nil {
		p.t.Fatal(err)
	}
	p.jj.Run(located.Clone, "jj", "workspace", "add", located.Dir, "--name", strings.ToLower(issue), "-R", located.Clone)
	p.mu.Lock()
	p.workspaces[issue] = located.Dir
	p.mu.Unlock()
}

// issueWorkspace is the workspace addIssueWorkspace laid out for issue, which the launchers of the
// issue's pod read. An issue it laid none out for fails the test.
func (p *idleRigPods) issueWorkspace(issue string) string {
	p.t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	dir, ok := p.workspaces[issue]
	if !ok {
		p.t.Fatalf("the rig laid out no workspace of %s", issue)
	}
	return dir
}

func idleRigPodKey(cluster, pod string) string { return cluster + "/" + pod }

// podReady starts a launcher for each role of the pod, with that role's own launcher token and
// the stream and MicroVM launch answers for the pod, once prepare has readied the pod's disk, as
// the pod's init containers ready it before its main container starts; a nil prepare readies
// nothing. A pod launch refuses gets no launcher and counts no start. Each launcher reads issue's
// own workspace, where addIssueWorkspace laid one out, and the default workspace otherwise. The
// preparation runs on a goroutine of the pod's own (idleRigPodProcesses.run), which then starts
// the launchers, so one pod's preparation holds back no other pod, and a pod gone before its
// preparation ended starts no launcher. Before each launcher starts, record is handed its role,
// its private directory and the pod's processes, beside which record may run its own
// (idleRigPodProcesses.run).
func (p *idleRigPods) podReady(cluster, pod, podUID, issue string, roles map[string]string, prepare func(context.Context) error,
	record func(role, dir string, processes *idleRigPodProcesses),
) {
	connect, microVM, ok := p.launch(pod, podUID)
	if !ok {
		return
	}
	key := idleRigPodKey(cluster, pod)
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, live := p.running[key]; live {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	processes := &idleRigPodProcesses{connect: connect, ctx: ctx, cancel: cancel}
	p.running[key] = processes
	p.started[pod]++
	read := p.workspace
	if own, ok := p.workspaces[issue]; ok {
		read = own
	}
	// The pod's goroutine is counted while p.mu is held, so a podGone that finds the pod waits
	// for it too.
	processes.run(func(ctx context.Context) {
		if prepare != nil {
			if err := prepare(ctx); err != nil {
				if ctx.Err() == nil {
					fmt.Fprintf(p.logs, "pod %s: its init containers failed, so no launcher of it starts: %v\n", key, err)
				}
				return
			}
		}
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
			cfg := launcher.Config{
				Connect: connect, MicroVM: microVM, Token: token, Sandbox: pod, Role: role, PodUID: podUID, PrivateDir: dir,
				Stdout: p.logs, Stderr: p.logs, StopGrace: 10 * time.Second,
				SessionDatabase: p.session, SessionDialer: p.dial, Workspace: read, GHDir: gh,
			}
			processes.run(func(ctx context.Context) {
				if err := launcher.Run(ctx, cfg); err != nil && ctx.Err() == nil {
					fmt.Fprintf(p.logs, "launcher %s/%s: %v\n", pod, role, err)
				}
			})
		}
	})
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

// podGone stops every launcher of the cluster's pod and waits for them, as the kubelet's stop of
// the container does: the pod is gone, so nothing of it may still answer the daemon. The fake
// Kubernetes server calls it on deletion; stopAll bounds the same wait on the test goroutine.
func (p *idleRigPods) podGone(cluster, pod string) {
	p.stop(idleRigPodKey(cluster, pod))
}

func (p *idleRigPods) stop(key string) {
	p.mu.Lock()
	processes, live := p.running[key]
	delete(p.running, key)
	if live {
		p.stopping[key] = true
	}
	_, pod, _ := strings.Cut(key, "/")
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
		delete(p.stopping, key)
		p.stopped[pod]++
		p.mu.Unlock()
	}
	for _, dir := range gh {
		_ = os.RemoveAll(dir)
	}
}

// runs is whether a process of the cluster's pod may still run: its launchers are live, or the
// stop that the pod's end began (podGone) still waits for them to end.
func (p *idleRigPods) runs(cluster, pod string) bool {
	key := idleRigPodKey(cluster, pod)
	p.mu.Lock()
	defer p.mu.Unlock()
	_, live := p.running[key]
	return live || p.stopping[key]
}

func (p *idleRigPods) stopAll() {
	p.mu.Lock()
	keys := make([]string, 0, len(p.running))
	for key := range p.running {
		keys = append(keys, key)
	}
	p.mu.Unlock()
	for _, key := range keys {
		testwait.Returns(p.t, "the launchers of pod "+key+" to stop", func() { p.stop(key) })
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

// idleRigSessionFile is the session file of a session the rig's stand-in agent starts, which it
// reports to the daemon and which a resume names. It is the shape a pod's Oh My Pi writes under its
// own state directory, and its base name is the session's id, which a resumed process reads back.
func idleRigSessionFile(session string) string {
	return "/legion/sessions/" + session + ".jsonl"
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
// test binary has a deadline, the script also names in idleRigDeadlineVariable the latest moment
// the process's requests to the daemon's API end, replySpare before that deadline, since the
// process runs with -test.timeout=0 and reads none of its own; under -timeout 0 it names none.
//
// A binary built with -race sleeps atexit_sleep_ms, a second by default, before it exits, and the
// launcher answers a stop only once its child has exited (internal/launcher's manager.wait), so
// that sleep would hold every release's stop of a role a second longer. The script turns the sleep
// off and keeps whatever else the test process's GORACE asks for, as the launcher's own re-entered
// helpers do (internal/launcher's roleInitHelperLaunch).
func idleRigLegionTool(t *testing.T, dir, rigURL string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "legion")
	gorace := strings.TrimSpace(os.Getenv("GORACE") + " atexit_sleep_ms=0")
	script := "#!/bin/sh\n" + idleRigURLVariable + "=" + shellQuote(rigURL) + "\nexport " + idleRigURLVariable + "\n" +
		"GORACE=" + shellQuote(gorace) + "\nexport GORACE\n"
	// The host child has no pod scratch mount, and can outlive the subtest that booted it.
	scratch := filepath.Join(dir, "tmp")
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		t.Fatalf("make the rig's scratch directory: %v", err)
	}
	script += "export TMPDIR=" + shellQuote(scratch) + "\n"
	if deadline, bounded := t.Deadline(); bounded {
		script += idleRigDeadlineVariable + "=" + shellQuote(deadline.Add(-replySpare).UTC().Format(time.RFC3339Nano)) +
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
