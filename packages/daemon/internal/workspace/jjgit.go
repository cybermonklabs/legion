package workspace

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// OutputLines is out's non-empty lines, trimmed: what a jj or git command's output is read as,
// and what a multi-line report is joined back from for a notice that must be one line.
func OutputLines(out string) []string {
	var kept []string
	for line := range strings.SplitSeq(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			kept = append(kept, line)
		}
	}
	return kept
}

// RunCommand runs one jj or git command of the workspace within the caller's budget and returns
// its trimmed standard output. start starts the command (procgroup.Starter, never nil: the shim's
// is its subreaper.Guard's).
// dir is the directory the command runs in, which is the workspace its -R or --git-dir names: jj
// searches upward from the directory it runs in for the closest .jj and reads that repository's
// configuration before it applies -R, so a command left standing wherever the caller's process
// stands would read a repository nobody named (docs/testing/a-test-that-starts-jj-or-git-names-a-working-directory.md). stdin is fed to the command, and
// nil is an empty standard input. started is when the caller's budget began: a timeout's report
// names how long ago that was and how much of it the command ran, since the commands of one
// request share its budget and those before the command may have spent most of it. A failure's
// report ends with a note on each stale git lock it names (StaleGitLockNote). The command timed
// out only when the budget ended it: once the command has exited on its own, procgroup.WaitDelay
// can hold the wait open past the budget for a child still holding the command's pipes, and the
// command's own exit is then its answer. A command that never started because an earlier one on
// the same budget spent it timed out too, while a command the caller stopped by cancelling its
// context, rather than the budget ending it, reports the signal its stop sent (procgroup.Err), not
// a timeout.
func RunCommand(ctx context.Context, start procgroup.Starter, budget time.Duration, started time.Time, env []string, dir string, stdin []byte, args []string) (string, error) {
	return runCommandOn(ctx, start, time.Now, budget, started, env, dir, stdin, args)
}

func runCommandOn(ctx context.Context, start procgroup.Starter, graceNow func() time.Time, budget time.Duration, started time.Time, env []string, dir string, stdin []byte, args []string) (string, error) {
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Env = env
	cmd.Dir = dir
	if len(stdin) > 0 {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	killed := procgroup.ConfigureOn(cmd, graceNow)
	began := time.Now()
	err := procgroup.Run(cmd, start)
	command := strings.Join(args, " ")
	timedOut := (killed() && errors.Is(ctx.Err(), context.DeadlineExceeded)) ||
		(cmd.Process == nil && errors.Is(err, context.DeadlineExceeded))
	runErr := procgroup.Err(err)
	if runErr == nil && !timedOut && cmd.ProcessState.ExitCode() == 0 {
		return strings.TrimSpace(stdout.String()), nil
	}
	report := strings.TrimSpace(stderr.String())
	if note := StaleGitLockNote(report, time.Now()); note != "" {
		report += "\n" + note
	}
	if runErr != nil && !timedOut {
		return "", fmt.Errorf("run %s: %w", command, procgroup.Said(runErr, report))
	}
	if timedOut {
		message := fmt.Sprintf("Command timed out after %s s (%.1f s since its budget began, %.1f s of them in this command): %s",
			strconv.FormatFloat(budget.Seconds(), 'f', -1, 64), time.Since(started).Seconds(), time.Since(began).Seconds(), command)
		if report != "" {
			message += "\n" + report
		}
		return "", errors.New(message)
	}
	return "", fmt.Errorf("Command failed (exit %d): %s\n%s", cmd.ProcessState.ExitCode(), command, report)
}

type lockReport struct {
	opening, closing string
}

var gitLockReports = []lockReport{
	{"The lockfile at '", "' might need manual deletion"},
	{"Unable to create '", "': File exists"},
}

const lockPathLimit = 4096

func lockPaths(output string, report lockReport) []string {
	var paths []string
	for from := 0; ; {
		start := strings.Index(output[from:], report.opening)
		if start < 0 {
			break
		}
		captureStart := from + start + len(report.opening)
		if captureStart == len(output) {
			break
		}
		end := strings.Index(output[captureStart+1:], report.closing)
		if end < 0 {
			break
		}
		end += captureStart + 1
		paths = append(paths, output[captureStart:end])
		from = end + len(report.closing)
	}
	return paths
}

func lockCandidates(capture, opening string) []string {
	var candidates []string
	for pos := 0; pos < len(capture); {
		if len(capture)-pos < lockPathLimit {
			candidates = append(candidates, capture[pos:])
		}
		idx := strings.Index(capture[pos:], opening)
		if idx < 0 {
			break
		}
		pos += idx + len(opening)
	}
	return candidates
}

//go:embed stale-git-lock-note.txt
var staleGitLockNoteFile string

var staleGitLockNoteText = strings.TrimSuffix(staleGitLockNoteFile, "\n")

// StaleGitLockNote is a note for each git lock file output names that is still on disk: its
// path, how long ago it was last written, and what becomes of it. A git or jj interrupted
// mid-write leaves its lock, and every later write of what it locks fails on it. In an issue pod
// the launcher of the roles container removes such a lock once no process of the container holds
// it open and it is more than 15 minutes old, and looks again every minute
// (internal/launcher's gitLockSweep), and the pod's `workspace-init provision` removes every lock
// it finds before any container starts (RemoveStaleGitLocks, stalelock.go): the role's answer is
// to run its command again, never to remove the file, which another role's live git may hold.
// Under tmux nothing removes it, and the last sentence is what stands where a pod's image
// predates that sweep. The Legion tools' staleGitLockNote
// (packages/pi-shared/src/git-lock.ts) words the same note for its own jj calls. Empty when
// output names no lock, or each one it names is already gone.
func StaleGitLockNote(output string, now time.Time) string {
	seen := make(map[string]struct{})
	var notes []string
	for _, report := range gitLockReports {
		for _, capture := range lockPaths(output, report) {
			for _, candidate := range lockCandidates(capture, report.opening) {
				if _, noted := seen[candidate]; noted {
					break
				}
				info, err := os.Lstat(candidate)
				if err == nil {
					seen[candidate] = struct{}{}
					notes = append(notes, fmt.Sprintf(staleGitLockNoteText, candidate, now.Sub(info.ModTime()).Round(time.Second)))
					break
				}
			}
		}
	}
	return strings.Join(notes, "\n")
}
