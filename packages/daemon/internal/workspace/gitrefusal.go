package workspace

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/githubrate"
)

// GitTraceVariable names where git writes its trace2 events. A caller that sets it traces git
// itself, and no git refusal watch takes its place.
const GitTraceVariable = "GIT_TRACE2_EVENT"

// GitTraceLinger bounds how long a watch keeps reading, once its git has exited, the connections
// of processes that git left running. When the watch ends, their writes fail and git turns their
// tracing off: git ignores SIGPIPE while it writes a trace event.
const GitTraceLinger = 5 * time.Second

const gitTraceSocket = "trace2"

// GitTraceSocket is the socket ListenGitTrace binds in dir.
func GitTraceSocket(dir string) string { return filepath.Join(dir, gitTraceSocket) }

// ListenGitTrace listens on a stream socket for git's trace2 events in a new directory under the
// first of parents where it can ("" is the temporary directory), and returns it with that
// directory and the GIT_TRACE2_EVENT value that reaches it. Each git process connects on its own
// and writes into its own connection's buffer, so a watch that reads late or not at all stalls a
// git only once that git has filled a buffer; a datagram socket would stall every git once the
// queue held net.unix.max_dgram_qlen events, ten by the kernel's default.
func ListenGitTrace(parents ...string) (listener *net.UnixListener, dir, target string, err error) {
	for _, parent := range parents {
		dir, err = os.MkdirTemp(parent, "legion-git-")
		if err != nil {
			continue
		}
		socket := GitTraceSocket(dir)
		listener, err = net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
		if err == nil {
			listener.SetUnlinkOnClose(false)
			// A git in a user namespace of its own, as a role's setup runs, connects as another user.
			if err = errors.Join(os.Chmod(dir, 0o711), os.Chmod(socket, 0o622)); err == nil {
				return listener, dir, "af_unix:stream:" + socket, nil
			}
			_ = listener.Close()
		}
		RemoveGitTrace(dir)
	}
	return nil, "", "", err
}

// RemoveGitTrace removes the socket and directory ListenGitTrace made.
func RemoveGitTrace(dir string) {
	_ = os.Remove(GitTraceSocket(dir))
	_ = os.Remove(dir)
}

// GitRefusalWatch reads the trace2 events of one git, and of every git it starts, for the HTTP
// 429s GitHub answered them, and writes a github_quota_refusal line for each. Git reports a 429
// only in an error event of the remote helper that met it, and names the URL that helper serves,
// after any insteadOf, only in the helper's start event.
type GitRefusalWatch struct {
	Role, Issue  string
	Installation func(owner, repository string) string
	Write        func(line []byte)
	mu           sync.Mutex
	remotes      map[string]string
}

type gitTraceEvent struct {
	Event string   `json:"event"`
	Sid   string   `json:"sid"`
	Argv  []string `json:"argv"`
	Msg   string   `json:"msg"`
}

// Serve reads every connection listener takes until ended is closed and each connection then
// open, or waiting to be taken, has ended, or GitTraceLinger has passed; it closes listener.
func (w *GitRefusalWatch) Serve(listener *net.UnixListener, ended <-chan struct{}) {
	var (
		mu    sync.Mutex
		open  = map[net.Conn]bool{}
		read  sync.WaitGroup
		empty = make(chan struct{}, 1)
	)
	serve := func(conn net.Conn) {
		mu.Lock()
		open[conn] = true
		mu.Unlock()
		read.Add(1)
		go func() {
			defer read.Done()
			w.readEvents(conn)
			_ = conn.Close()
			mu.Lock()
			delete(open, conn)
			if len(open) == 0 {
				select {
				case empty <- struct{}{}:
				default:
				}
			}
			mu.Unlock()
		}()
	}
	accepted := make(chan struct{})
	go func() {
		defer close(accepted)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			serve(conn)
		}
	}()
	<-ended
	// An accept past the deadline fails before it looks at the backlog, so the connections a
	// late-running watch has not taken yet, git's own among them, are taken by hand.
	_ = listener.SetDeadline(time.Now())
	<-accepted
	if raw, err := listener.SyscallConn(); err == nil {
		_ = raw.Control(func(fd uintptr) {
			for {
				// As Go's own accept does where accept4 is missing: no fork between the accept
				// and close-on-exec, or a child of the runner would hold git's connection open.
				syscall.ForkLock.RLock()
				taken, _, err := unix.Accept(int(fd))
				if err == nil {
					unix.CloseOnExec(taken)
				}
				syscall.ForkLock.RUnlock()
				if err == unix.EINTR || err == unix.ECONNABORTED {
					continue
				}
				if err != nil {
					return
				}
				file := os.NewFile(uintptr(taken), "trace2")
				conn, err := net.FileConn(file)
				_ = file.Close()
				if err == nil {
					serve(conn)
				}
			}
		})
	}
	linger := time.After(GitTraceLinger)
	for waiting := true; waiting; {
		mu.Lock()
		left := len(open)
		mu.Unlock()
		if left == 0 {
			break
		}
		select {
		case <-empty:
		case <-linger:
			waiting = false
		}
	}
	_ = listener.Close()
	mu.Lock()
	for conn := range open {
		_ = conn.Close()
	}
	mu.Unlock()
	read.Wait()
}

// gitTraceLineMost is the longest event a watch reads; it skips a longer one whole.
const gitTraceLineMost = 1 << 18

func (w *GitRefusalWatch) readEvents(conn net.Conn) {
	events := bufio.NewReaderSize(conn, gitTraceLineMost)
	for {
		line, err := events.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			for err == bufio.ErrBufferFull {
				_, err = events.ReadSlice('\n')
			}
			if err != nil {
				return
			}
			continue
		}
		if len(line) > 0 {
			w.read(line, time.Now())
		}
		if err != nil {
			return
		}
	}
}

func (w *GitRefusalWatch) read(data []byte, at time.Time) {
	var event gitTraceEvent
	if json.Unmarshal(data, &event) != nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	switch event.Event {
	case "start":
		if len(event.Argv) >= 3 && strings.HasPrefix(filepath.Base(event.Argv[0]), "git-remote-http") {
			if w.remotes == nil {
				w.remotes = map[string]string{}
			}
			w.remotes[event.Sid] = event.Argv[2]
		}
	case "error":
		refusal, ok := githubrate.GitTransportRefusalIn([]byte(event.Msg), w.remotes[event.Sid])
		if !ok {
			return
		}
		if refusal.Owner == "" {
			w.Write(gitWatchGap("a 429 from a git whose remote no event named", w.Role, w.Issue))
			return
		}
		receipt := gitRefusalReceipt{Msg: githubrate.QuotaRefusalMsg, Source: "git", Resource: "git",
			Status: http.StatusTooManyRequests, At: at.Unix(), Class: githubrate.GitTransportClass,
			Owner: refusal.Owner, Repository: refusal.Repository, Role: w.Role, Issue: w.Issue}
		if w.Installation != nil {
			receipt.Installation = w.Installation(refusal.Owner, refusal.Repository)
		}
		if line, err := json.Marshal(receipt); err == nil {
			w.Write(append(line, '\n'))
		}
	}
}

type gitRefusalReceipt struct {
	Msg          string `json:"msg"`
	Source       string `json:"source"`
	Installation string `json:"installation,omitempty"`
	Resource     string `json:"resource"`
	Status       int    `json:"status"`
	At           int64  `json:"observed_timestamp_seconds"`
	Class        string `json:"class"`
	Owner        string `json:"owner,omitempty"`
	Repository   string `json:"repository,omitempty"`
	Role         string `json:"role,omitempty"`
	Issue        string `json:"issue,omitempty"`
}

// GitWatchGap is the line a process writes where it ran a git with no refusal watch it meant to
// start, so that a count of git's refusals reads that git as unknown, not as refused nothing.
func GitWatchGap(why string) []byte { return gitWatchGap(why, "", "") }

func gitWatchGap(why, role, issue string) []byte {
	line, _ := json.Marshal(struct {
		Msg       string `json:"msg"`
		Source    string `json:"source"`
		Unwatched int    `json:"unwatched"`
		Why       string `json:"why"`
		Role      string `json:"role,omitempty"`
		Issue     string `json:"issue,omitempty"`
	}{"legion_gh_quota_gap", "git", 1, why, role, issue})
	return append(line, '\n')
}

// watchGitRefusals starts, for a git or jj of a pod's runner, a watch that writes each HTTP 429
// GitHub answers it to the runner's log, and returns the function that ends it once the command
// has exited.
func (r execRunner) watchGitRefusals(tool string, env *[]string) (stop func()) {
	if r.refusals == nil || (tool != "git" && tool != "jj") || variableIn(*env, GitTraceVariable) != nil {
		return func() {}
	}
	listener, dir, target, err := ListenGitTrace("", "/tmp")
	if err != nil {
		_, _ = r.refusals.Write(GitWatchGap(err.Error()))
		return func() {}
	}
	*env = append(*env, GitTraceVariable+"="+target)
	watch := &GitRefusalWatch{Write: func(line []byte) { _, _ = r.refusals.Write(line) }}
	if role := variableIn(*env, "LEGION_ROLE"); role != nil {
		watch.Role = *role
	}
	if issue := variableIn(*env, "LEGION_ISSUE"); issue != nil {
		watch.Issue = *issue
	}
	ended, served := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(served)
		watch.Serve(listener, ended)
	}()
	return func() {
		close(ended)
		<-served
		RemoveGitTrace(dir)
	}
}

func variableIn(env []string, name string) *string {
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(env[i], name+"="); ok {
			return &value
		}
	}
	return nil
}
