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

type idleRigPods struct {
	t       *testing.T
	launch  func(pod, podUID string) (connect string, microVM, ok bool)
	session ompsessions.Database
	dial    func(ctx context.Context, signer sessionproxy.Signer) (sessionproxy.Dialer, error)

	mu       sync.Mutex
	running  map[string]*idleRigPodProcesses
	stopping map[string]bool
	logs     *syncBuffer
	started  map[string]int
	stopped  map[string]int
	ghDirs   map[string]map[string]string

	dirMu   sync.Mutex
	dirRoot string
	dirNext int

	workspace  string
	diagnostic *projectMoveDiagnostic
}

type idleRigPodProcesses struct {
	connect string
	ctx     context.Context
	cancel  context.CancelFunc
	done    sync.WaitGroup
	dirs    []string
}

func (processes *idleRigPodProcesses) run(f func(ctx context.Context)) {
	processes.done.Add(1)
	go func() {
		defer processes.done.Done()
		f(processes.ctx)
	}()
}

func newIdleRigPods(t *testing.T, launch func(pod, podUID string) (connect string, microVM, ok bool), session ompsessions.Database, dial func(ctx context.Context, signer sessionproxy.Signer) (sessionproxy.Dialer, error), diagnostics ...*projectMoveDiagnostic) *idleRigPods {
	t.Helper()
	var diagnostic *projectMoveDiagnostic
	if len(diagnostics) > 0 {
		diagnostic = diagnostics[0]
	}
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
	jj.Ctx = testwait.Context(t)
	diagnostic.fixtureRun(jj, projectMoveScope{Pod: "fixture", Slot: "launcher_workspace"}, "jj_git_init", filepath.Dir(located.Clone), fixturegit.JJInit(located.Clone, false)...)
	diagnostic.fixtureRun(jj, projectMoveScope{Pod: "fixture", Slot: "launcher_workspace"}, "jj_workspace_add", located.Clone, "jj", "workspace", "add", located.Dir, "--name", "legion-208", "-R", located.Clone)
	p := &idleRigPods{t: t, launch: launch, session: session, dial: dial,
		running: map[string]*idleRigPodProcesses{}, stopping: map[string]bool{}, logs: &syncBuffer{}, started: map[string]int{},
		ghDirs:  map[string]map[string]string{},
		dirRoot: root, workspace: located.Dir, diagnostic: diagnostic}
	p.stopped = map[string]int{}
	t.Cleanup(p.stopAll)
	return p
}

func idleRigPodKey(cluster, pod string) string { return cluster + "/" + pod }

func (p *idleRigPods) podReady(cluster, pod, podUID string, roles map[string]string, prepare func(context.Context) error,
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
	logs := p.diagnostic.stream(projectMoveScope{Cluster: cluster, Pod: pod, Slot: "workspace", PodUID: podUID}, "fixture", p.logs)
	processes.run(func(ctx context.Context) {
		if prepare != nil {
			id := p.diagnostic.begin(projectMoveScope{Cluster: cluster, Pod: pod, Slot: "workspace", PodUID: podUID}, "pod_prepare")
			err := prepare(ctx)
			p.diagnostic.end(id)
			if err != nil {
				if ctx.Err() == nil {
					fmt.Fprintf(logs, "pod %s: its init containers failed, so no launcher of it starts: %v\n", key, err)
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
			scope := projectMoveScope{Cluster: cluster, Pod: pod, Slot: role, PodUID: podUID}
			output := p.diagnostic.stream(scope, "stdout_stderr", p.logs, token)
			cfg := launcher.Config{
				Connect: connect, MicroVM: microVM, Token: token, Sandbox: pod, Role: role, PodUID: podUID, PrivateDir: dir,
				Stdout: output, Stderr: output, StopGrace: 10 * time.Second,
				SessionDatabase: p.session, SessionDialer: p.dial, Workspace: p.workspace, GHDir: gh,
			}
			processes.run(func(ctx context.Context) {
				id := p.diagnostic.begin(scope, "launcher_run")
				defer p.diagnostic.end(id)
				if err := launcher.Run(ctx, cfg); err != nil && ctx.Err() == nil {
					fmt.Fprintf(output, "launcher %s/%s: %v\n", pod, role, err)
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

func (p *idleRigPods) log() string { return p.logs.String() }

type idleRigDialer struct{ address string }

func (d idleRigDialer) Dial(ctx context.Context, _ string) (net.Conn, error) {
	var dialer net.Dialer
	return dialer.DialContext(ctx, "tcp", d.address)
}

func (idleRigDialer) Close() error { return nil }

func idleRigSessionTable() string {
	return `create table if not exists omp_session_files (
		path text primary key,
		mtime_ms bigint not null,
		content bytea not null default ''
	)`
}

func idleRigSessionFile(session string) string {
	return "/legion/sessions/" + session + ".jsonl"
}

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
	scratch := filepath.Join(dir, "tmp")
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		t.Fatalf("make the rig's scratch directory: %v", err)
	}
	script += "export TMPDIR=" + shellQuote(scratch) + "\n"
	script += "unset TEST_TIMEOUT\n"
	left := "left=" + strconv.Itoa(int((testwait.DefaultSpan+testwait.Margin)/time.Second)) + "\n"
	if deadline, bounded := t.Deadline(); bounded {
		end := deadline.Add(-replySpare)
		script += idleRigDeadlineVariable + "=" + shellQuote(end.UTC().Format(time.RFC3339Nano)) +
			"\nexport " + idleRigDeadlineVariable + "\n"
		left = "left=$((" + strconv.FormatInt(end.Unix(), 10) + " - $(date +%s)))\n"
	}
	script += left + "[ \"$left\" -ge 1 ] || left=1\n"
	script += "exec " + shellQuote(self) + " -test.run='^TestIdleRigRoleProcess$' -test.timeout=${left}s -test.count=1 \"$@\"\n"
	if err := execfile.Write(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write the rig's legion stand-in: %v", err)
	}
	return path
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func idleRigAgentTool(t *testing.T, dir string) []string {
	t.Helper()
	path := filepath.Join(dir, "omp")
	if err := execfile.Write(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write the rig's omp stand-in: %v", err)
	}
	return []string{path}
}
