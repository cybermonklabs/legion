package fixturegit

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
)

type GitDaemon struct {
	Root string

	address string
	git     string
	env     []string

	mu      sync.Mutex
	running map[*exec.Cmd]bool
	served  sync.WaitGroup
}

func ServeGitDaemon(tb testing.TB, git string) *GitDaemon {
	tb.Helper()
	dir := tb.TempDir()
	d := &GitDaemon{
		Root:    filepath.Join(dir, "served"),
		git:     git,
		env:     fixtureenv.Isolated(filepath.Join(dir, "home")),
		running: map[*exec.Cmd]bool{},
	}
	if err := os.Mkdir(d.Root, 0o700); err != nil {
		tb.Fatal(err)
	}
	log, err := os.OpenFile(filepath.Join(dir, "git-daemon.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		tb.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	d.address = listener.Addr().String()
	accepted := make(chan struct{})
	go func() {
		defer close(accepted)
		for {
			conn, err := listener.Accept()
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err != nil {
				tb.Errorf("the git daemon's listener at %s: %v", d.address, err)
				return
			}
			d.serve(tb, conn, log)
		}
	}()
	tb.Cleanup(func() {
		_ = listener.Close()
		<-accepted
		done := make(chan struct{})
		go func() {
			d.served.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			d.mu.Lock()
			for cmd := range d.running {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}
			d.mu.Unlock()
			<-done
		}
		_ = log.Close()
	})
	return d
}

func (d *GitDaemon) serve(tb testing.TB, conn net.Conn, log *os.File) {
	defer conn.Close()
	file, err := conn.(*net.TCPConn).File()
	if err != nil {
		tb.Errorf("the git daemon's connection from %s: %v", conn.RemoteAddr(), err)
		return
	}
	defer file.Close()
	cmd := exec.Command(d.git, "daemon", "--inetd", "--export-all", "--enable=receive-pack", "--informative-errors", "--base-path="+d.Root)
	cmd.Dir, cmd.Env = d.Root, d.env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = file, file, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := cmd.Start(); err != nil {
		tb.Errorf("start git daemon --inetd for the connection from %s: %v", conn.RemoteAddr(), err)
		return
	}
	d.running[cmd] = true
	d.served.Add(1)
	go func() {
		defer d.served.Done()
		_ = cmd.Wait()
		d.mu.Lock()
		delete(d.running, cmd)
		d.mu.Unlock()
	}()
}

func (d *GitDaemon) URL(path string) string {
	return "git://" + d.address + "/" + strings.TrimPrefix(filepath.ToSlash(path), "/")
}

func (d *GitDaemon) Bare(run Runner, name, branch string) (path, url string) {
	run.TB.Helper()
	path = filepath.Join(d.Root, name)
	argv := InitBare(path, branch)
	run.Run(d.Root, append([]string{d.git}, argv[1:]...)...)
	return path, d.URL(name)
}
