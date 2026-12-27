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

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const gitPackThreshold = 64

const gitPackBound = gitLockFirstPassBound

const gitPackMargin = 2 * time.Second

const gitPackEndBound = 5 * time.Second

const gitPackSaid = 4 << 10

// gitJoinThreshold is git's own default gc.autoPackLimit, which the clone's gc.auto=0 turns off.
// A geometric join leaves at most as many packs as the object count doubles, some 22 in a clone of
// millions of objects, so the next one is tens of fetches away.
const gitJoinThreshold = 50

// gitJoinBound bounds a join, which holds the sweep's lock: a stale lock waits one guard more.
const gitJoinBound = gitLockGuard

// gitJoinRetry keeps a clone that cannot be joined from holding every pass of the lock sweep.
const gitJoinRetry = time.Hour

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
	if err := workspace.KeepPackDirectories(s.ws); err != nil {
		failed("did not start: %q", err.Error())
		return
	}
	packedBefore := lstatOrNil(filepath.Join(gitDir, "packed-refs"))
	run := s.runGit(ctx, packCtx, bound, args, env, dir, failed)
	if run.died != nil {
		s.cleanUpAfter(ctx, kind, run.died.ended, run.died.unhandled, run.started, packedBefore)
	}
	if !run.ok {
		return
	}
	s.packFailed = false
	after := looseRefsUnder(jjRefs)
	if after < before {
		s.packSame = false
		s.log("launcher: packed the refs under refs/jj of the clone %q: %d loose before, %d after, in %s", s.ws.Clone, before, after, run.took)
		return
	}
	if !s.packSame {
		s.packSame = true
		s.log("launcher: the pack of the refs under refs/jj of the clone %q exited 0 and left the count as it was: %d loose before, %d after, in %s; git packs no broken ref and no file that is no ref, and this is said once until a pack ends otherwise",
			s.ws.Clone, before, after, run.took)
	}
}

// join repacks the clone's small packs into fewer. Git reads every pack's index in turn for an
// object, and nothing else joins the packs each fetch leaves. Roles read and fetch meanwhile: a
// git that misses an object in a removed pack scans the directory again, and a pack that arrives
// after the repack listed them stays.
func (s *gitLockSweep) join(ctx context.Context, packs workspace.PackDir) {
	if packs.Packs < gitJoinThreshold || s.now().Before(s.joinAfter) {
		return
	}
	failed := func(format string, args ...any) {
		s.joinAfter = s.now().Add(gitJoinRetry)
		s.log("launcher: the join of the packs of the clone %q "+format, append([]any{s.ws.Clone}, args...)...)
	}
	// Read again: the locks and the refs came since, and a role's repack can have started.
	packs, err := workspace.ReadPackDir(s.ws)
	if err != nil {
		failed("did not start: %q", err.Error())
		return
	}
	args, env, dir, err := workspace.RepackCommand(s.ws, packs)
	if err != nil {
		failed("did not start: %q", err.Error())
		return
	}
	if packs.Repacking {
		s.log("launcher: the join of the packs of the clone %q rewrites every pack, since a repack's temporary pack (.tmp-*.pack) is there", s.ws.Clone)
	}
	packCtx, cancel := s.bounded(ctx, gitJoinBound)
	defer cancel()
	run := s.runGit(ctx, packCtx, gitJoinBound, args, env, dir, failed)
	if !run.ok {
		return
	}
	after, err := workspace.ReadPackDir(s.ws)
	if err != nil {
		failed("ran, and the count after it could not be read: %q", err.Error())
		return
	}
	s.log("launcher: joined the packs of the clone %q: %d before, %d after, in %s", s.ws.Clone, packs.Packs, after.Packs, run.took)
}

type gitRun struct {
	ok      bool
	started time.Time
	took    time.Duration
	// died is set where git ended in a way that can leave its files behind.
	died *gitDeath
}

type gitDeath struct{ ended, unhandled bool }

// runGit runs git in a pack init until packCtx ends, and says through failed how it ended when
// that was not with exit 0.
func (s *gitLockSweep) runGit(ctx, packCtx context.Context, bound time.Duration, args, env []string, dir string, failed func(string, ...any)) gitRun {
	reviews, err := workspace.ReviewRootOf(s.ws.Dir)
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
		return gitRun{}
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
		return gitRun{}
	}
	run := gitRun{started: s.now()}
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
	run.took = s.now().Sub(run.started).Round(time.Millisecond)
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
			run.died = &gitDeath{unhandled: diedUnhandled(*end)}
		}
	case end == nil:
		tail, _ := redact.Tail(strings.TrimSpace(said.String()), gitPackSaid)
		failed("did not start: %q", tail)
	case killed() && ctx.Err() != nil:
		failed("was stopped at the container's end (SIGTERM, then SIGKILL after %s), which ended it with %q", procgroup.StopGrace, endWords(*end))
		run.died = &gitDeath{ended: true, unhandled: diedUnhandled(*end)}
	case killed():
		failed("was stopped at its bound of %s (SIGTERM, then SIGKILL after %s), which ended it with %q", bound, procgroup.StopGrace, endWords(*end))
		run.died = &gitDeath{unhandled: diedUnhandled(*end)}
	case end.Signaled():
		failed("was ended by a signal the launcher did not send: %q", endWords(*end))
		run.died = &gitDeath{unhandled: diedUnhandled(*end)}
	case end.ExitStatus() != 0:
		tail, _ := redact.Tail(strings.TrimSpace(said.String()), gitPackSaid)
		failed("exited %d: %q", end.ExitStatus(), tail)
	case unswept != nil:
	default:
		run.ok = true
	}
	return run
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
