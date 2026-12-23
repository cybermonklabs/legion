package launcher

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/redact"
	"golang.org/x/sys/unix"
)

// VolumeTrimDeleteSubcommand is `legion launcher`'s second hidden subcommand, the one the
// trimmer runs itself, as RoleInitSubcommand is the one the launcher runs for a role.
const VolumeTrimDeleteSubcommand = "volume-trim-delete"

const volumeRemoverGrace = 5 * time.Second

type entryRemover interface {
	removeAll(dir *sweepDir, name string) error
	process() int
	close()
}

var errRemoverGone = errors.New("the sweep's deleter is gone")

func startRemover(guard *pidGuard, microVM bool, launch trimDeleteLauncher) func(RoleCover, []*sweepDir) (entryRemover, error) {
	return func(cover RoleCover, dirs []*sweepDir) (entryRemover, error) {
		return startContainedRemover(guard, microVM, launch, cover, dirs)
	}
}

type trimDeleteLauncher func(cover RoleCover, microVM bool) (argv, env []string, err error)

func trimDeleteLaunch(cover RoleCover, microVM bool) (argv, env []string, err error) {
	self, err := os.Executable()
	if err != nil {
		return nil, nil, fmt.Errorf("find this binary: %w", err)
	}
	argv = append([]string{self, "launcher", VolumeTrimDeleteSubcommand}, cover.flags()...)
	if microVM {
		argv = append(argv, "--"+MicroVMFlag)
	}
	return argv, nil, nil
}

// VolumeTrimDeleteArgv is the command line trimDeleteLaunch runs one sweep's deleter with for
// cover and microVM, which the test of `legion launcher volume-trim-delete` runs through that
// command (cmd/legion): a flag written here that the command does not register would end every
// sweep's deleter with its usage, and no case of this package can see that, since a test binary is
// not `legion` and its cases re-enter their own helper instead.
func VolumeTrimDeleteArgv(cover RoleCover, microVM bool) ([]string, error) {
	argv, _, err := trimDeleteLaunch(cover, microVM)
	return argv, err
}

type containedRemover struct {
	cmd      *exec.Cmd
	guard    *pidGuard
	requests io.WriteCloser
	replies  *bufio.Reader
	at       map[*sweepDir]int
	said     *saidBuffer
	gone     error
	grace    time.Duration
}

func startContainedRemover(guard *pidGuard, microVM bool, launch trimDeleteLauncher, cover RoleCover, dirs []*sweepDir) (*containedRemover, error) {
	attr, err := roleNamespaceAttr(microVM)
	if err != nil {
		return nil, err
	}
	if launch == nil {
		launch = trimDeleteLaunch
	}
	argv, extra, err := launch(cover, microVM)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = mergeEnv(os.Environ(), extra)
	cmd.SysProcAttr = attr
	remover := &containedRemover{cmd: cmd, guard: guard, at: make(map[*sweepDir]int, len(dirs)), said: &saidBuffer{}}
	for _, dir := range dirs {
		if _, held := remover.at[dir]; held {
			continue
		}
		remover.at[dir] = len(cmd.ExtraFiles)
		cmd.ExtraFiles = append(cmd.ExtraFiles, dir.handle.file)
	}
	cmd.Stderr = remover.said
	if remover.requests, err = cmd.StdinPipe(); err != nil {
		return nil, fmt.Errorf("the sweep's deleter: %w", err)
	}
	replies, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("the sweep's deleter: %w", err)
	}
	remover.replies = newDeleterReplies(replies)
	if _, err := guard.start(cmd); err != nil {
		return nil, fmt.Errorf("start the sweep's deleter in a mount namespace of its own: %w", err)
	}
	return remover, nil
}

func (r *containedRemover) removeAll(dir *sweepDir, name string) error {
	if r.gone != nil {
		return r.gone
	}
	at, held := r.at[dir]
	if !held {
		return fmt.Errorf("%q was not among the directories the listing opened", filepath.Join(dir.root.Path, dir.shard))
	}
	if _, err := fmt.Fprintf(r.requests, "%d %s\n", at, strconv.Quote(name)); err != nil {
		return r.ended(err)
	}
	line, cut, err := readReply(r.replies)
	if err != nil {
		return r.ended(err)
	}
	answer, refusal, _ := strings.Cut(line, " ")
	switch answer {
	case "removed":
		return nil
	case "failed":
		if cut {
			return errors.New(refusal + volumeDeleteReplyCut)
		}
		said, err := strconv.Unquote(refusal)
		if err != nil {
			return r.ended(fmt.Errorf("it answered %q, which is no answer of this protocol", line))
		}
		return errors.New(said)
	default:
		return r.ended(fmt.Errorf("it answered %q, which is no answer of this protocol", line))
	}
}

const (
	volumeDeleteReplyBytes = 4096
	volumeDeleteReplyCut   = "… (the deleter's reply was longer, and was cut here)"
)

func newDeleterReplies(replies io.Reader) *bufio.Reader {
	return bufio.NewReaderSize(replies, volumeDeleteReplyBytes+1)
}

func readReply(replies *bufio.Reader) (string, bool, error) {
	chunk, err := replies.ReadSlice('\n')
	if err == nil && len(chunk) <= volumeDeleteReplyBytes+1 {
		return string(chunk[:len(chunk)-1]), false, nil
	}
	if err != nil && err != bufio.ErrBufferFull {
		return "", false, err
	}
	kept := redact.Read(string(chunk[:min(len(chunk), volumeDeleteReplyBytes)]), true)
	for err == bufio.ErrBufferFull {
		_, err = replies.ReadSlice('\n')
	}
	if err != nil {
		return "", true, err
	}
	return kept, true, nil
}

func (r *containedRemover) ended(err error) error {
	if r.gone == nil {
		r.gone = fmt.Errorf("%w: %v%s", errRemoverGone, err, r.said.trailing())
	}
	return r.gone
}

func (r *containedRemover) process() int {
	return r.cmd.Process.Pid
}

func (r *containedRemover) close() {
	_ = r.requests.Close()
	ended := make(chan error, 1)
	go func() { ended <- r.cmd.Wait() }()
	select {
	case <-ended:
	case <-time.After(cmp.Or(r.grace, volumeRemoverGrace)):
		_ = r.cmd.Process.Kill()
		<-ended
	}
	r.guard.done(r.cmd.Process.Pid)
}

// VolumeTrimDelete is `legion launcher volume-trim-delete`'s body: the containment, then one
// removal per request until the requests end.
//
// Every directory it removes from is a descriptor it was handed at the exec, and every request
// names one by its number among them and an entry by its own name in it: it resolves no path of
// the volume at all. The paths it does resolve are the ones its namespace replaces and `.` under a
// descriptor it was handed, which opens that directory again as the one a removal is made from
// (openPassedDir). It refuses to run anywhere but where the trimmer starts it, before it
// covers anything (requireLaunched, told it runs in a microVM pod by microVM): run by hand it
// holds no descriptor of the volume, and the refusal says so rather than leaving a process that
// has covered nothing reading requests.
//
// The cover it is given is the one role-init is given, whole (RoleCover): the trimmer passes it
// as the launcher built it, so that a role cannot have the deletions reach what no role reaches.
func VolumeTrimDelete(cover RoleCover, microVM bool, requests io.Reader, replies io.Writer) error {
	if err := cover.validate("volume-trim-delete"); err != nil {
		return err
	}
	if err := requireLaunched("volume-trim-delete", microVM); err != nil {
		return err
	}
	if err := containDeletions(cover, microVM); err != nil {
		return fmt.Errorf("volume-trim-delete: %w", err)
	}
	dirs := map[int]*os.File{}
	defer func() {
		for _, dir := range dirs {
			_ = dir.Close()
		}
	}()
	names := make([]byte, volumeRemovalNamesBytes)
	reader := bufio.NewReader(requests)
	for {
		line, err := reader.ReadString('\n')
		if line == "" {
			if err == nil || errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("volume-trim-delete: read a request: %w", err)
		}
		answer := "removed"
		if err := removeOneRequest(dirs, strings.TrimSuffix(line, "\n"), names); err != nil {
			answer = "failed " + strconv.Quote(err.Error())
		}
		if _, err := fmt.Fprintln(replies, answer); err != nil {
			return fmt.Errorf("volume-trim-delete: answer a request: %w", err)
		}
	}
}

func removeOneRequest(dirs map[int]*os.File, request string, names []byte) error {
	number, quoted, found := strings.Cut(request, " ")
	if !found {
		return fmt.Errorf("the request %q names no entry", request)
	}
	at, err := strconv.Atoi(number)
	if err != nil {
		return fmt.Errorf("the request %q names no descriptor: %w", request, err)
	}
	name, err := strconv.Unquote(quoted)
	if err != nil {
		return fmt.Errorf("the request %q names no entry: %w", request, err)
	}
	if !isOneName(name) {
		return fmt.Errorf("%q is not one name in one directory", name)
	}
	dir, held := dirs[at]
	if !held {
		fd := volumeDeleteFirstFD + at
		if at < 0 || fd < volumeDeleteFirstFD {
			return fmt.Errorf("the request names the descriptor %d, which the trimmer passed none at", at)
		}
		if dir, err = openPassedDir(fd); err != nil {
			return err
		}
		dirs[at] = dir
	}
	return removeListedEntry(dir, name, names)
}

func openPassedDir(fd int) (*os.File, error) {
	opened, err := openRetrying(func() (int, error) {
		return unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	})
	if err != nil {
		return nil, fmt.Errorf("the directory at descriptor %d: %w", fd, err)
	}
	dir := os.NewFile(uintptr(opened), "the directory at descriptor "+strconv.Itoa(fd))
	if info, err := dir.Stat(); err != nil || !info.IsDir() {
		_ = dir.Close()
		if err == nil {
			err = fmt.Errorf("it is %s", kindOf(info.Mode()))
		}
		return nil, fmt.Errorf("the directory at descriptor %d: %w", fd, err)
	}
	return dir, nil
}

var removeListedEntry = removeEntryAt

const volumeRemovalNamesBytes = 8192

const volumeDeleteFirstFD = 3

type saidBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	cut bool
}

const (
	volumeDeleteSaidBytes = volumeDeleteReplyBytes
	volumeDeleteSaidCut   = "… (the deleter said more, which was cut here)"
)

// Write keeps what fits under the bound and answers the whole of p as written, so the copy exec
// runs from the child's standard error drains it to its end rather than stopping at an error and
// closing the pipe under the child (os/exec's exec.go:613-614, go1.27.3).
func (b *saidBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	kept := p
	if room := volumeDeleteSaidBytes - b.buf.Len(); len(kept) > room {
		kept, b.cut = kept[:max(room, 0)], true
	}
	b.buf.Write(kept)
	return len(p), nil
}

func (b *saidBuffer) trailing() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	said := strings.TrimSpace(redact.Read(b.buf.String(), true))
	if b.cut {
		said += volumeDeleteSaidCut
	}
	if said == "" {
		return ""
	}
	return " (" + strings.ReplaceAll(said, "\n", "; ") + ")"
}
