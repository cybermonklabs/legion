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

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

// GitDaemon is a `git daemon` of a test's own on 127.0.0.1: it serves every bare repository under
// Root, receive-pack enabled, at git://127.0.0.1:<port>/<path under Root> (URL), so a push to one
// is a push to a destination with a host, which no check that clears a push to a path on this
// machine clears. The port is one the kernel gave a listener of the test's (127.0.0.1:0), so no
// two tests share one and none waits for a daemon to come up: each connection the listener takes
// runs `git daemon --inetd` on it, git's own daemon serving that one connection.
//
// Each daemon runs the git it was given under fixtureenv.Isolated of a home of its own, so the
// upload-pack and receive-pack it starts read no configuration but the repository's. Its standard
// error, git's account of a refused request, goes to Log. It stops when the test ends: the
// listener closes, and each daemon still running after ten seconds is killed with its process
// group.
type GitDaemon struct {
	// Root is the directory whose bare repositories the daemon serves.
	Root string
	// Log is the file every daemon's standard error goes to.
	Log string

	address string
	git     string
	env     []string

	mu      sync.Mutex
	running map[*exec.Cmd]bool
	served  sync.WaitGroup
}

// ServeGitDaemon starts a GitDaemon of git, the real git's path, serving a new directory of the
// test's own.
func ServeGitDaemon(tb testing.TB, git string) *GitDaemon {
	tb.Helper()
	dir := tb.TempDir()
	d := &GitDaemon{
		Root:    filepath.Join(dir, "served"),
		Log:     filepath.Join(dir, "git-daemon.log"),
		git:     git,
		env:     fixtureenv.Isolated(filepath.Join(dir, "home")),
		running: map[*exec.Cmd]bool{},
	}
	if err := os.Mkdir(d.Root, 0o700); err != nil {
		tb.Fatal(err)
	}
	log, err := os.OpenFile(d.Log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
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

// serve runs one `git daemon --inetd` on conn, its standard input and output the connection
// itself, and closes this process's copies of it once the daemon has started.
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

// URL is the daemon's URL of the repository at path, which is relative to Root.
func (d *GitDaemon) URL(path string) string {
	return "git://" + d.address + "/" + strings.TrimPrefix(filepath.ToSlash(path), "/")
}

// Bare makes an empty bare repository at name under Root, whose HEAD names branch (InitBare), with
// the fixture's runner, and answers its path and its URL.
func (d *GitDaemon) Bare(run Runner, name, branch string) (path, url string) {
	run.TB.Helper()
	path = filepath.Join(d.Root, name)
	argv := InitBare(path, branch)
	run.Run(d.Root, append([]string{d.git}, argv[1:]...)...)
	return path, d.URL(name)
}
