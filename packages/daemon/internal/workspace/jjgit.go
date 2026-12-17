package workspace

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// The jj and git plumbing the shim runs over an issue workspace (internal/shim), the idle release's
// read of the workspace's unpushed work among it: one runner, so every command of it stops the same
// way at its budget's end and every failure names the stale git locks it hit.

// GitDir is the git directory behind a jj workspace, read from jj's own files rather than from a
// git that would search upward from wherever it was started: <workspace>/.jj/repo names the
// repository (a directory in the repository's own workspace, a file holding its path in every
// other), and <repo>/store/git_target names the git directory relative to <repo>/store. The
// shim's read of the fix's own branch on origin needs it (internal/shim's fixStart): that read is
// a `git ls-remote`, which answers an absent branch with no line, where jj has no command that
// asks origin for one branch without fetching it. Each caller wraps the error with the prefix its
// own component reports under.
func GitDir(workspace string) (string, error) {
	repo := filepath.Join(workspace, ".jj", "repo")
	info, err := os.Stat(repo)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", repo, err)
	}
	if !info.IsDir() {
		named, err := os.ReadFile(repo)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", repo, err)
		}
		repo = absoluteUnder(filepath.Join(workspace, ".jj"), strings.TrimSpace(string(named)))
	}
	target, err := os.ReadFile(filepath.Join(repo, "store", "git_target"))
	if err != nil {
		return "", fmt.Errorf("read the workspace's git directory: %w", err)
	}
	return absoluteUnder(filepath.Join(repo, "store"), strings.TrimSpace(string(target))), nil
}

// absoluteUnder resolves path as jj writes it: absolute as it stands, relative to base otherwise.
func absoluteUnder(base, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Clean(filepath.Join(base, path))
}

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
	return runCommandOn(ctx, start, time.Now, budget, started, env, dir, stdin, args)
}

// runCommandOn is RunCommand whose stop's grace reads the time from graceNow
// (procgroup.ConfigureOn).
func runCommandOn(ctx context.Context, start procgroup.Starter, graceNow func() time.Time, budget time.Duration, started time.Time, env []string, dir string, stdin []byte, args []string) (string, error) {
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
	// (procgroup.ConfigureOn, which also answers whether that stop is what ended the command).
	killed := procgroup.ConfigureOn(cmd, graceNow)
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

type lockReport struct {
	opening, closing string
}

// gitLockReports are the fixed text around lock paths in jj's git backend (gitoxide) and git's
// lockfile API.
var gitLockReports = []lockReport{
	{"The lockfile at '", "' might need manual deletion"},
	{"Unable to create '", "': File exists"},
}

// lockPathLimit is Linux's PATH_MAX, including the terminating NUL byte.
// Linux rejects a path of this many bytes or more with ENAMETOOLONG.
const lockPathLimit = 4096

// lockPaths scans the whole output for report's captures, in order.
// Paths are unescaped and may contain quotes, line breaks, or the opening text.
// Each capture ends at the first closing at least one byte after its opening.
// Stop when no closing remains, rather than scanning the same tail for each nested opening.
// packages/pi-shared/src/git-lock.ts uses the same algorithm.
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

// lockCandidates returns the capture, then each suffix after a nested opening, from left to right.
// Trying the capture first preserves paths that hold the opening.
// A suffix after a nested opening handles a cut-off opening before another report.
// Candidates must be non-empty and shorter than lockPathLimit before slicing, hashing, or Lstat.
// For capture length L, candidate bytes total at most about L * (4095 / (2 * len(opening)) + 1).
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
