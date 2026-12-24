package workspace

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/githubrate"
)

// GitTraceVariable names where git writes its trace2 events. A caller that sets it traces git
// itself, and no git refusal watch takes its place.
const GitTraceVariable = "GIT_TRACE2_EVENT"

// GitTraceDrain is how long a watch waits, after its git exits, for sends still in flight; it
// then reads whatever the socket's queue holds.
const GitTraceDrain = 20 * time.Millisecond

const gitTraceSocket = "trace2"

// GitTraceSocket is the socket ListenGitTrace binds in dir.
func GitTraceSocket(dir string) string { return filepath.Join(dir, gitTraceSocket) }

// ListenGitTrace binds a datagram socket for git's trace2 events in a new directory under the
// first of parents where it can ("" is the temporary directory), and returns it with that
// directory and the GIT_TRACE2_EVENT value that reaches it. Git connects to it by path, and a
// git still running once the socket is gone writes nothing and fails nothing.
func ListenGitTrace(parents ...string) (conn *net.UnixConn, dir, target string, err error) {
	for _, parent := range parents {
		dir, err = os.MkdirTemp(parent, "legion-git-")
		if err != nil {
			continue
		}
		socket := GitTraceSocket(dir)
		conn, err = net.ListenUnixgram("unixgram", &net.UnixAddr{Name: socket, Net: "unixgram"})
		if err == nil {
			// A git in a user namespace of its own, as a role's setup runs, sends as another user.
			if err = errors.Join(os.Chmod(dir, 0o711), os.Chmod(socket, 0o622)); err == nil {
				return conn, dir, "af_unix:dgram:" + socket, nil
			}
			_ = conn.Close()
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
	remotes      map[string]string
}

type gitTraceEvent struct {
	Event string   `json:"event"`
	Sid   string   `json:"sid"`
	Argv  []string `json:"argv"`
	Msg   string   `json:"msg"`
}

// Read reads conn's events until it fails, as at its read deadline, and then every event still
// in its queue: a read past the deadline fails before it looks at the queue, and a reader slow to
// run would otherwise drop the events git sent last, among them a die's 429.
func (w *GitRefusalWatch) Read(conn *net.UnixConn) {
	buffer := make([]byte, 1<<18)
	for {
		n, err := conn.Read(buffer)
		if err != nil {
			break
		}
		w.read(buffer[:n], time.Now())
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return
	}
	_ = raw.Control(func(fd uintptr) {
		for {
			n, _, err := unix.Recvfrom(int(fd), buffer, unix.MSG_DONTWAIT)
			if err == unix.EINTR {
				continue
			}
			if err != nil {
				return
			}
			w.read(buffer[:n], time.Now())
		}
	})
}

func (w *GitRefusalWatch) read(data []byte, at time.Time) {
	var event gitTraceEvent
	if json.Unmarshal(data, &event) != nil {
		return
	}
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
	conn, dir, target, err := ListenGitTrace("", "/tmp")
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
	read := make(chan struct{})
	go func() {
		defer close(read)
		watch.Read(conn)
	}()
	return func() {
		_ = conn.SetReadDeadline(time.Now().Add(GitTraceDrain))
		<-read
		_ = conn.Close()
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
