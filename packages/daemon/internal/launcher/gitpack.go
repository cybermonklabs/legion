package launcher

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

const gitPackThreshold = 64

const gitPackBound = gitLockFirstPassBound

const gitPackMargin = 2 * time.Second

const gitPackEndBound = 5 * time.Second

const gitPackSaid = 4 << 10

type gitPassKind int

const (
	clockPass gitPassKind = iota
	firstRulePass
	bootPass
)

func (s *gitLockSweep) bounded(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if s.expire != nil {
		return s.expire(ctx, d)
	}
	return context.WithTimeout(ctx, d)
}

func (s *gitLockSweep) pack(ctx, bounded context.Context, kind gitPassKind) {
	failed := func(format string, args ...any) {
		s.packFailed, s.packSame = true, false
		s.log("launcher: the pack of the refs under refs/jj of the clone %q "+format, append([]any{s.ws.Clone}, args...)...)
	}
	args, env, dir, err := workspace.PackRefsCommand(s.ws)
	if err != nil {
		failed("did not start: %q", err.Error())
		return
	}
	gitDir := filepath.Join(s.ws.Clone, ".git")
	jjRefs := filepath.Join(gitDir, "refs", "jj")
	before := looseRefsUnder(jjRefs)
	switch {
	case before == 0:
		return
	case kind == clockPass && before < gitPackThreshold && !s.packFailed:
		return
	}
	bound, packCtx := s.firstBound, bounded
	if kind != bootPass {
		var cancel context.CancelFunc
		bound = gitPackBound
		packCtx, cancel = s.bounded(ctx, bound)
		defer cancel()
	}
	if packCtx.Err() != nil {
		why := fmt.Sprintf("its bound of %s ended before it", bound)
		switch {
		case ctx.Err() != nil:
			why = "the container's end came before it"
		case kind == bootPass:
			why = fmt.Sprintf("the first pass's bound of %s ended before it", bound)
		}
		failed("did not start: %q", why)
		return
	}
	err = workspace.KeepPackDirectories(s.ws)
	var reviews string
	if err == nil {
		reviews, err = workspace.ReviewRootOf(s.ws.Dir)
	}
	var argv, extra []string
	if err == nil {
		argv, extra, err = s.launch(PackRefsConfig{
			RoleCover: s.cover, ReviewsDir: reviews, Clone: dir, StatusFD: packStatusFD,
			Argv: append([]string{s.git}, args...), MicroVM: s.microVM,
		})
	}
	var status, write *os.File
	if err == nil {
		status, write, err = os.Pipe()
	}
	if err != nil {
		failed("did not start: %q", err.Error())
		return
	}
	defer status.Close()
	cmd := exec.CommandContext(packCtx, argv[0], argv[1:]...)
	cmd.Env = mergeEnv(os.Environ(), slices.Concat(env, extra))
	var said bytes.Buffer
	cmd.Stdout, cmd.Stderr = &said, &said
	cmd.ExtraFiles = []*os.File{write}
	graceNow := s.graceNow
	if graceNow == nil {
		graceNow = time.Now
	}
	killed := procgroup.ConfigureOn(cmd, graceNow)
	if err := applyRoleNamespace(cmd.SysProcAttr, s.microVM); err != nil {
		_ = write.Close()
		failed("did not start: %q", err.Error())
		return
	}
	started, packedBefore := s.now(), lstatOrNil(filepath.Join(gitDir, "packed-refs"))
	start := s.start
	var user *os.File
	var unheld error
	if s.microVM {
		start = func(cmd *exec.Cmd) (func(), error) {
			done, err := s.start(cmd)
			if err != nil {
				return nil, err
			}
			if user, unheld = holdRoleNamespace(cmd.Process.Pid); unheld != nil {
				unheld = fmt.Errorf("the launcher could not hold the user namespace of the pack's init, which it ends the pack's processes by: %w", unheld)
				if ended := endUnheldRoleInit(cmd.Process.Pid); ended != nil {
					unheld = fmt.Errorf("%w; end the init and the processes it started: %w", unheld, ended)
				}
			}
			return done, nil
		}
	}
	err = procgroup.Run(cmd, start)
	var unswept error
	if user != nil {
		sweep := sweepUserNamespace
		if s.sweepNamespace != nil {
			sweep = s.sweepNamespace
		}
		unswept = sweep(user)
		_ = user.Close()
	}
	_ = write.Close()
	reported, _ := io.ReadAll(status)
	took := s.now().Sub(started).Round(time.Millisecond)
	end := packEnd(cmd.ProcessState, reported)
	if unswept != nil {
		failed("left processes in its init's user namespace that the launcher could not end: %q", unswept.Error())
	}
	switch {
	case end == nil && cmd.ProcessState == nil:
		failed("did not start: %q", err.Error())
	case unheld != nil:
		failed("was ended at its start: %q", unheld.Error())
		if end != nil {
			s.cleanUpAfter(ctx, kind, false, diedUnhandled(*end), started, packedBefore)
		}
	case end == nil:
		tail, _ := redact.Tail(strings.TrimSpace(said.String()), gitPackSaid)
		failed("did not start: %q", tail)
	case killed() && ctx.Err() != nil:
		failed("was stopped at the container's end (SIGTERM, then SIGKILL after %s), which ended it with %q", procgroup.StopGrace, endWords(*end))
		s.cleanUpAfter(ctx, kind, true, diedUnhandled(*end), started, packedBefore)
	case killed():
		failed("was stopped at its bound of %s (SIGTERM, then SIGKILL after %s), which ended it with %q", bound, procgroup.StopGrace, endWords(*end))
		s.cleanUpAfter(ctx, kind, false, diedUnhandled(*end), started, packedBefore)
	case end.Signaled():
		failed("was ended by a signal the launcher did not send: %q", endWords(*end))
		s.cleanUpAfter(ctx, kind, false, diedUnhandled(*end), started, packedBefore)
	case end.ExitStatus() != 0:
		tail, _ := redact.Tail(strings.TrimSpace(said.String()), gitPackSaid)
		failed("exited %d: %q", end.ExitStatus(), tail)
	case unswept != nil:
	default:
		s.packFailed = false
		after := looseRefsUnder(jjRefs)
		if after < before {
			s.packSame = false
			s.log("launcher: packed the refs under refs/jj of the clone %q: %d loose before, %d after, in %s", s.ws.Clone, before, after, took)
			return
		}
		if !s.packSame {
			s.packSame = true
			s.log("launcher: the pack of the refs under refs/jj of the clone %q exited 0 and left the count as it was: %d loose before, %d after, in %s; git packs no broken ref and no file that is no ref, and this is said once until a pack ends otherwise",
				s.ws.Clone, before, after, took)
		}
	}
}

func (s *gitLockSweep) cleanUpAfter(ctx context.Context, kind gitPassKind, ended, unhandled bool, started time.Time, packedBefore fs.FileInfo) {
	if s.beforeLeftovers != nil {
		s.beforeLeftovers()
	}
	paths, err := workspace.PackLeftoversOf(s.ws)
	if err != nil {
		s.refuse(fmt.Sprintf("the clone of %s: %v", s.ws.Dir, err))
		return
	}
	first := kind != clockPass && !ended
	left := leftByPack(paths, filepath.Join(s.ws.Clone, ".git"), started, packedBefore, first || unhandled)
	if len(left) == 0 {
		return
	}
	if ended {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), gitPackEndBound)
		defer cancel()
	}
	if reason, _ := s.decide(ctx, first, 0, left); reason != "" {
		s.refuse(reason)
	}
}

func leftByPack(paths []string, gitDir string, started time.Time, packedBefore fs.FileInfo, packedRefs bool) []string {
	since := started.Add(-gitPackMargin)
	packed := lstatOrNil(filepath.Join(gitDir, "packed-refs"))
	var left []string
	for _, path := range paths {
		info, err := os.Lstat(path)
		switch {
		case err != nil || info.IsDir() || info.ModTime().Before(since):
		case filepath.Dir(path) != gitDir:
			left = append(left, path)
		case packedRefs && (samePackedRefs(packedBefore, packed) || packed != nil && packed.ModTime().After(info.ModTime())):
			left = append(left, path)
		}
	}
	return left
}

func diedUnhandled(status syscall.WaitStatus) bool {
	if !status.Signaled() {
		return false
	}
	switch status.Signal() {
	case syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGPIPE, syscall.SIGTERM:
		return false
	}
	return true
}

func packEnd(state *os.ProcessState, reported []byte) *syscall.WaitStatus {
	if status := parseStatus(reported); status != nil {
		return status
	}
	if state == nil || state.ExitCode() == PackRefsSetupFailedExit {
		return nil
	}
	killed := syscall.WaitStatus(syscall.SIGKILL)
	return &killed
}

func endWords(status syscall.WaitStatus) string {
	if status.Exited() {
		return fmt.Sprintf("exit %d", status.ExitStatus())
	}
	words := "signal: " + status.Signal().String()
	if status.CoreDump() {
		words += " (core dumped)"
	}
	return words
}

func samePackedRefs(was, now fs.FileInfo) bool {
	if was == nil || now == nil {
		return was == nil && now == nil
	}
	return os.SameFile(was, now) && was.Size() == now.Size() && was.ModTime().Equal(now.ModTime())
}

func lstatOrNil(path string) fs.FileInfo {
	info, err := os.Lstat(path)
	if err != nil {
		return nil
	}
	return info
}

func looseRefsUnder(dir string) int {
	count := 0
	_ = filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() && !strings.HasPrefix(entry.Name(), ".") && !strings.HasSuffix(entry.Name(), ".lock") {
			count++
		}
		return nil
	})
	return count
}
