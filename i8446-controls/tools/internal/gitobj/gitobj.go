// Package gitobj reads git objects through one long-running `git cat-file --batch`, so the tools
// read any commit's files without a checkout or a build.
package gitobj

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
)

// ErrMissing is returned for an object the repository does not hold.
var ErrMissing = errors.New("gitobj: missing object")

// Repo is one `git cat-file --batch` process over a repository.
type Repo struct {
	dir string
	mu  sync.Mutex
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Reader
}

// Open starts the batch reader in dir, a repository or a worktree of one.
func Open(dir string) (*Repo, error) {
	cmd := exec.Command("git", "-C", dir, "cat-file", "--batch")
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &Repo{dir: dir, cmd: cmd, in: in, out: bufio.NewReaderSize(out, 1<<20)}, nil
}

// Close ends the batch reader.
func (r *Repo) Close() error {
	r.in.Close()
	return r.cmd.Wait()
}

// Dir is the directory the reader runs in.
func (r *Repo) Dir() string { return r.dir }

// Object returns the type and content of rev, any name `git cat-file` takes: a commit, or
// "<commit>:<path>" for a file at that commit.
func (r *Repo) Object(rev string) (string, []byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if strings.ContainsAny(rev, "\n") {
		return "", nil, fmt.Errorf("gitobj: a name with a newline: %q", rev)
	}
	if _, err := io.WriteString(r.in, rev+"\n"); err != nil {
		return "", nil, err
	}
	header, err := r.out.ReadString('\n')
	if err != nil {
		return "", nil, err
	}
	fields := strings.Fields(header)
	if len(fields) == 2 && fields[1] == "missing" {
		return "", nil, fmt.Errorf("%w: %s", ErrMissing, rev)
	}
	if len(fields) != 3 {
		return "", nil, fmt.Errorf("gitobj: unexpected header %q for %s", header, rev)
	}
	size, err := strconv.Atoi(fields[2])
	if err != nil {
		return "", nil, err
	}
	body := make([]byte, size+1)
	if _, err := io.ReadFull(r.out, body); err != nil {
		return "", nil, err
	}
	return fields[1], body[:size], nil
}

// File returns the content of path at commit.
func (r *Repo) File(commit, path string) ([]byte, error) {
	typ, body, err := r.Object(commit + ":" + path)
	if err != nil {
		return nil, err
	}
	if typ != "blob" {
		return nil, fmt.Errorf("gitobj: %s:%s is a %s, not a file", commit, path, typ)
	}
	return body, nil
}

// Git runs one git command in the repository and returns its standard output.
func (r *Repo) Git(args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", r.dir}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}
