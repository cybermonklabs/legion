package daemon

import (
	"bytes"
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

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/launcher"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ompsessions"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/sessionproxy"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testtmp"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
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

	workspace     string
	workspaces    map[string]string
	workspaceRoot string
	jj            fixturegit.Runner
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

func newIdleRigPods(t *testing.T, launch func(pod, podUID string) (connect string, microVM, ok bool), session ompsessions.Database, dial func(ctx context.Context, signer sessionproxy.Signer) (sessionproxy.Dialer, error)) *idleRigPods {
	t.Helper()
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

func idleRigPodKey(cluster, pod string) string { return cluster + "/" + pod }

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
		if err := projectGitHubFiles(filepath.Join(root, filepath.FromSlash(dir)), data[sandbox.GitHubConfigKey(dir)], hosts); err != nil {
			p.t.Errorf("project the gh files of %s/%s: %v", pod, slot, err)
			return
		}
	}
}

func projectGitHubFiles(dir string, config, hosts []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := projectFile(filepath.Join(dir, ghconfig.ConfigFile), config); err != nil {
		return err
	}
	return projectFile(filepath.Join(dir, ghconfig.HostsFile), hosts)
}

func projectFile(path string, content []byte) error {
	if held, err := os.ReadFile(path); err == nil && bytes.Equal(held, content) {
		return nil
	}
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	_, err = file.Write(content)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(file.Name(), path)
	}
	if err != nil {
		_ = os.Remove(file.Name())
	}
	return err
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
	left := "left=" + strconv.Itoa(int((testwait.DefaultSpan+testwait.Margin())/time.Second)) + "\n"
	if deadline, bounded := t.Deadline(); bounded {
		end := deadline.Add(-replySpare())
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
