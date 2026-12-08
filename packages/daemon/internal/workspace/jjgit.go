package workspace

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// The jj and git plumbing the shim runs over an issue workspace (internal/shim), the idle release's
// read of the workspace's unpushed work among it: one runner, so every command of it stops the same
// way at its budget's end and every failure names the stale git locks it hit.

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
// stands would read a repository nobody named (docs/testing.md). stdin is fed to the command, and
// nil is an empty standard input. started is when the caller's budget began, which a timeout's
// report names. A failure's report ends with a note on each stale git lock it names
// (StaleGitLockNote). The command timed out only when the budget ended it: once the command has
// exited on its own, procgroup.WaitDelay can hold the wait open past the budget for a child still
// holding the command's pipes, and the command's own exit is then its answer. A command that
// never started because an earlier one on the same budget spent it timed out too, while a command
// the caller stopped by cancelling its context, rather than the budget ending it, reports the
// signal its stop sent (procgroup.Err), not a timeout.
func RunCommand(ctx context.Context, start procgroup.Starter, budget time.Duration, started time.Time, env []string, dir string, stdin []byte, args []string) (string, error) {
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Env = env
	cmd.Dir = dir
	if len(stdin) > 0 {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// The budget's end stops the command the way every other git and jj of this package is
	// stopped: SIGTERM to the command's own process group, a grace for a git that handles it to
	// remove the lock files it holds, then SIGKILL to the group, and procgroup.WaitDelay as the
	// bound on the wait for a child that still holds the pipes once the command itself has gone
	// (procgroup.Configure, which also answers whether that stop is what ended the command).
	killed := procgroup.Configure(cmd)
	// A start that failed leaves cmd.Process nil (procgroup.Run), so a budget already spent before
	// the start still reads as a timeout below.
	err := procgroup.Run(cmd, start)
	command := strings.Join(args, " ")
	// The budget ended the command only when that stop is what ended it (procgroup.Configure,
	// never the deadline having passed by the time the wait returned) and the budget is what ended
	// ctx, which is how execRunner reads its own TimedOut (config.go). It is read before the run's
	// own error is propagated: exec reports a command whose Cancel succeeded and which then exited
	// cleanly as the context's error, which is what a git that handles its SIGTERM and exits 0
	// inside the grace does.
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
		message := fmt.Sprintf("Command timed out after %s s (ran %.1f s): %s",
			strconv.FormatFloat(budget.Seconds(), 'f', -1, 64), time.Since(started).Seconds(), command)
		if report != "" {
			message += "\n" + report
		}
		return "", errors.New(message)
	}
	return "", fmt.Errorf("Command failed (exit %d): %s\n%s", cmd.ProcessState.ExitCode(), command, report)
}

// gitLockReports are the ways a git or jj failure names the lock file it could not take: jj's git
// backend (gitoxide), and git's own lockfile API, which every git jj runs reports through. Each
// writes the path between single quotes and escapes nothing in it, so the path runs to the
// message's fixed text after it, not to the next quote, and may hold any byte a path can, a `'`
// or a line break among them. git writes `Unable to create '<path>': <strerror>` for every errno,
// and only EEXIST's ends `': File exists`, so a match can run from an earlier report's opening,
// closed by another errno's text, to this one's close: the path is what follows the last opening
// inside it. pi-shared's git-lock.ts reads the same paths.
var gitLockReports = []gitLockReport{
	lockReport("The lockfile at '", "' might need manual deletion"),
	lockReport("Unable to create '", "': File exists"),
}

// gitLockReport is one way a failure names a lock: the text before the path, and the pattern that
// captures the path up to the report's fixed text after it.
type gitLockReport struct {
	opening string
	pattern *regexp.Regexp
}

func lockReport(opening, closing string) gitLockReport {
	return gitLockReport{opening, regexp.MustCompile(regexp.QuoteMeta(opening) + `((?s:.+?))` + regexp.QuoteMeta(closing))}
}

// path is the lock a match's capture names: the text after the last opening inside it.
func (report gitLockReport) path(capture string) string {
	if at := strings.LastIndex(capture, report.opening); at >= 0 {
		return capture[at+len(report.opening):]
	}
	return capture
}

// staleGitLockNoteFile is the note's wording, held in a data file beside this one rather than in
// a string literal here because packages/pi-shared's own copy of this note is held to that
// wording by a test that reads it and compares the two (git-lock.test.ts): a data file is one
// text both languages read as it stands, where a Go literal is one this package could rewrap or
// split over a const block at any time, breaking a test in another package.
//
// It holds the note's one line and the newline that ends that line, which the note itself does
// not carry: the template below is this text without that newline, and the other side strips
// the same one byte, so the two notes are equal byte for byte.
//
// The numbers in it are internal/launcher's gitLockGuard (15 minutes) and gitLockInterval (a
// minute), which this package cannot read: internal/launcher imports this one. A test there
// renders this note and asserts both numbers, so a change of either without a change of this
// wording fails (TestStaleGitLockNoteCarriesTheLaunchersSweepNumbers).
//
//go:embed stale-git-lock-note.txt
var staleGitLockNoteFile string

// staleGitLockNoteText is that wording as a format template, with the lock's path and its age in
// that order: the data file without the newline that ends its only line.
var staleGitLockNoteText = strings.TrimSuffix(staleGitLockNoteFile, "\n")

// StaleGitLockNote is one line for each git lock file output names that is still on disk: its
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
	var locks, notes []string
	for _, report := range gitLockReports {
		for _, match := range report.pattern.FindAllStringSubmatch(output, -1) {
			if lock := report.path(match[1]); !slices.Contains(locks, lock) {
				locks = append(locks, lock)
			}
		}
	}
	for _, lock := range locks {
		info, err := os.Lstat(lock)
		if err != nil {
			continue
		}
		notes = append(notes, fmt.Sprintf(staleGitLockNoteText, lock, now.Sub(info.ModTime()).Round(time.Second)))
	}
	return strings.Join(notes, "\n")
}
