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

func OutputLines(out string) []string {
	var kept []string
	for line := range strings.SplitSeq(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			kept = append(kept, line)
		}
	}
	return kept
}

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
	exited := Result{ExitCode: cmd.ProcessState.ExitCode(), Stdout: stdout.String(), Stderr: stderr.String()}
	return "", &commandExit{exited, fmt.Sprintf("Command failed (exit %d): %s\n%s", exited.ExitCode, command, report)}
}

type commandExit struct {
	result Result
	text   string
}

func (e *commandExit) Error() string { return e.text }

func exitOf(err error) Result {
	var exited *commandExit
	if errors.As(err, &exited) {
		return exited.result
	}
	return Result{}
}

type lockReport struct {
	opening, closing string
}

var gitLockReports = []lockReport{
	{"The lockfile at '", "' might need manual deletion"},
	{`The lockfile at "`, `" might need manual deletion`},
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
