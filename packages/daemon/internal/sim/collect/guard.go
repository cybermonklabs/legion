package collect

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// DefaultMemoryCap is the memory guard's cap on the git processes a collection runs: 1.5 GiB of
// the summed resident memory of one command's process group, the guard the feasibility reading of
// git's verdicts ran under.
const DefaultMemoryCap int64 = 1536 << 20

// gitPoll is how often the guard reads the resident memory of the process group it watches.
const gitPoll = 200 * time.Millisecond

// The guard's time of each git command a collection runs: a merge, and every other read. A
// command past its time is killed, as one past the memory cap is.
const (
	gitMergeTime = 120 * time.Second
	gitReadTime  = 60 * time.Second
)

// gitGuard runs one git command at a time under a memory cap and a time: the command leads a
// process group of its own, the summed resident memory of that group is read as it starts and
// every gitPoll after (rss, groupRSS where nil), and the whole group is killed once that memory
// passes limit or the command outlives its time. Peak is the most memory it read of any command
// it ran. The collector runs its commands one at a time, as the plan says, so the lock a run
// takes is the one place that holds.
type gitGuard struct {
	limit int64
	rss   func(pgid int) int64
	mu    sync.Mutex
	peak  int64
}

// gitRun is what one git command did: its exit code (-1 where it did not exit by itself), what it
// wrote on stdout and stderr, the most memory its group held, why the guard killed it
// (raw.GitMemoryCap, raw.GitTimeout, "" for no kill), and the error that kept it from starting or
// the context's end that stopped it.
type gitRun struct {
	code           int
	stdout, stderr []byte
	peak           int64
	killed         string
	err            error
}

// ok says whether the command exited 0 by itself.
func (r gitRun) ok() bool { return r.err == nil && r.killed == "" && r.code == 0 }

// run runs cmd under the guard, with stdin where it is not nil, and answers what it did. Its
// time timeout is counted from its start, or, where sinceOutput, from the last moment it wrote
// on its standard output, so a command that goes on writing a record a merge is killed only
// once it has written nothing for that time. It takes the guard's lock for the whole run, so a
// collection's git commands run one at a time.
func (g *gitGuard) run(ctx context.Context, cmd *exec.Cmd, timeout time.Duration, stdin []byte, sinceOutput bool) gitRun {
	g.mu.Lock()
	defer g.mu.Unlock()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// Each write on standard output is noted on wrote and moves the deadline; a nil wrote is
	// never ready, so a command whose time runs from its start waits on nothing.
	var wrote chan struct{}
	if sinceOutput {
		wrote = make(chan struct{}, 1)
		cmd.Stdout = notedWriter{writer: &stdout, wrote: wrote}
	}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// A process that left the group yet holds the output open does not hold the run past this.
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		return gitRun{code: -1, err: err}
	}
	pgid := cmd.Process.Pid
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	rss := g.rss
	if rss == nil {
		rss = groupRSS
	}
	tick := time.NewTicker(gitPoll)
	defer tick.Stop()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	var run gitRun
	kill := func(why string) {
		if run.killed == "" && run.err == nil {
			run.killed = why
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
		}
	}
	measure := func() {
		held := rss(pgid)
		run.peak = max(run.peak, held)
		if held > g.limit {
			kill(raw.GitMemoryCap)
		}
	}
	// The group is read as the command starts, so a command that ends before the first tick is
	// read too.
	measure()
	var waited error
	for exited := false; !exited; {
		select {
		case waited = <-done:
			exited = true
		case <-tick.C:
			measure()
		case <-wrote:
			deadline.Reset(timeout)
		case <-deadline.C:
			kill(raw.GitTimeout)
		case <-ctx.Done():
			if run.killed == "" && run.err == nil {
				run.err = ctx.Err()
				_ = syscall.Kill(-pgid, syscall.SIGKILL)
			}
		}
	}
	g.peak = max(g.peak, run.peak)
	run.stdout, run.stderr = stdout.Bytes(), stderr.Bytes()
	run.code = cmd.ProcessState.ExitCode()
	var exit *exec.ExitError
	if waited != nil && !errors.As(waited, &exit) && run.err == nil {
		run.err = waited
	}
	return run
}

// notedWriter writes into writer and notes each write on wrote, where the note before has been
// taken: the guard needs to know only that a write came, and a write never waits on it.
type notedWriter struct {
	writer io.Writer
	wrote  chan<- struct{}
}

func (n notedWriter) Write(p []byte) (int, error) {
	written, err := n.writer.Write(p)
	select {
	case n.wrote <- struct{}{}:
	default:
	}
	return written, err
}

// mostMemory is the most memory any command the guard ran held.
func (g *gitGuard) mostMemory() int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.peak
}

// groupRSS is the summed resident memory of the processes of the process group pgid, in bytes, as
// /proc/<pid>/stat gives each: its fifth field the group, its 24th the resident pages. A process
// that ends while it is read is left out. Linux alone holds the /proc it reads.
func groupRSS(pgid int) int64 {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	page := int64(os.Getpagesize())
	var total int64
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		if err != nil {
			continue
		}
		// The command's name, in parentheses, can hold spaces: the fields after it are read.
		end := bytes.LastIndexByte(stat, ')')
		if end < 0 {
			continue
		}
		fields := strings.Fields(string(stat[end+1:]))
		if len(fields) < 22 {
			continue
		}
		if group, err := strconv.Atoi(fields[2]); err != nil || group != pgid {
			continue
		}
		if pages, err := strconv.ParseInt(fields[21], 10, 64); err == nil {
			total += pages * page
		}
	}
	return total
}

// stderrSummary is what a missing input's detail says of git's own words: each line of text that
// holds more than white space, trimmed, once, in sorted order, joined with "; " and cut to 300
// bytes. It is no last line, because two processes write one stderr, in whichever order they
// happen to run, and two collections of the same inputs must write the same bytes.
func stderrSummary(text []byte) string {
	var lines []string
	for line := range strings.Lines(string(text)) {
		if trimmed := strings.TrimSpace(line); trimmed != "" && !slices.Contains(lines, trimmed) {
			lines = append(lines, trimmed)
		}
	}
	slices.Sort(lines)
	summary := strings.Join(lines, "; ")
	if len(summary) > 300 {
		summary = summary[:300]
	}
	return summary
}
