package launcher

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The sweep's pack of the loose refs under refs/jj of the issue clone. jj writes one
// keep ref under refs/jj/keep for each commit it makes and moves none of them, each a loose file
// of its own, and on the pod's 9p volume every full listing of refs reads each such file: over
// 4,625 of them one `git for-each-ref` took 0.31 to 0.60 s, and every role's git and jj list them.
// One sorted packed-refs reads in one go. The pack is `git pack-refs --include refs/jj/*`
// (workspace.PackRefsCommand), run inside the sweep's own pass (gitLockSweep.sweep): one clock,
// one derivation of the clone, one layout guard, and no other pass while it runs.
//
// git writes the new packed-refs as packed-refs.new while it holds packed-refs.lock, renames it
// over packed-refs, and deletes a loose ref only once packed-refs holds it, so a pack stopped at
// any point leaves every ref readable at its commit. What a stopped pack can leave is the lock of
// a loose ref it was pruning and, where a signal git runs no handler for ended it (SIGKILL, or a
// crash such as SIGABRT: diedUnhandled), its packed-refs.lock and its packed-refs.new, each of
// which fails later writes of the roles' git and jj; the sweep's 15-minute rule would leave them
// that long, so the pass the pack ran in removes them itself (cleanUpAfter).

// gitPackThreshold is the loose count under refs/jj at which a clock pass packs. It is in the
// range Gitaly, GitLab's git service, packs at for a packed-refs of 100 kB to 1 MB, about 1,000 to
// 10,000 refs (ShouldRepackReferences: max(16, log(packed size / 100) / log(1.15)) loose refs, 49
// to 66 there). 64 loose refs list in about 8 ms on the pod's volume, and a pack of 64 beside
// 4,625 packed ones took 0.061 s, well inside the 1 s git and jj wait for packed-refs.lock.
const gitPackThreshold = 64

// gitPackBound is how long a pack that is no part of the launcher's own first pass may run: a
// clock pass's, and the one learn's pass runs inside a role start. A pack that hangs on the 9p
// volume would otherwise hold packed-refs.lock, and the sweep's mu, for as long as it hangs. It is
// the first pass's own bound, 30 s: the slowest measured pack, 4,625 loose refs in 9.0 s, packs
// about 15,000 in it, and the clock keeps the count near gitPackThreshold.
const gitPackBound = gitLockFirstPassBound

// gitPackMargin is how much older than the pack's start a file the pack left may look: file times
// come from a coarse clock, which can date a file written just after the start a tick before it.
const gitPackMargin = 2 * time.Second

// gitPackEndBound is how long the cleanup after a pack the container's end stopped may take, so
// the launcher's stop waits at most that long for it. A file it cannot decide in that time stays
// for the next container's first pass, which removes every lock and packed-refs.new no process
// holds, at any age.
const gitPackEndBound = 5 * time.Second

// gitPackSaid is how much of what a failed pack printed its line carries: the last 4 KiB, where
// git's fatal line is.
const gitPackSaid = 4 << 10

// gitPassKind is which of the sweep's passes runs: the rule its locks are decided by, the count
// it packs at, and the bound its pack runs under.
type gitPassKind int

const (
	// clockPass is a pass of the sweep's clock: each lock by its three conditions, and a pack at
	// gitPackThreshold loose refs, or at one after a pack that did not succeed, under a bound of
	// its own (gitPackBound).
	clockPass gitPassKind = iota
	// firstRulePass is a pass under the first pass's rule that is not the launcher's own first
	// pass: learn's, inside the first role start that names the workspace, and a test's. It packs
	// at one loose ref, under a bound of its own (gitPackBound).
	firstRulePass
	// bootPass is the launcher's own first pass (serve), before it serves any role: the first
	// pass's rule, a pack at one loose ref, and one bound over its locks and its pack (firstBound).
	bootPass
)

// bounded is ctx bounded at d, the bound of a pass or of a pack: context.WithTimeout, or a test's
// own end of it where expire is set.
func (s *gitLockSweep) bounded(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if s.expire != nil {
		return s.expire(ctx, d)
	}
	return context.WithTimeout(ctx, d)
}

// pack packs the loose refs under refs/jj of the clone where this pass asks for it, at the end of
// a pass whose walk answered (sweep), with mu held: a pass under the first pass's rule at one loose
// ref or more, "whatever their count", and a clock pass at gitPackThreshold, or at one after a
// pack that did not succeed (packFailed). A pass with nothing loose starts no git, and writes
// nothing where the command's guard holds: the count follows no link, so it finds nothing through
// a symlinked refs/jj or a symlinked directory under it, while git would follow it, so a pass with
// nothing counted asks workspace.PackRefsCommand, which refuses a symlink under refs, and its
// refusal is a pack that did not start, with its line, as every other refusal is. ctx is the
// container's context; bounded is the pass's, which the launcher's own first pass packs under
// (gitLockFirstPassBound), while every other pack gets a bound of its own, gitPackBound, from ctx.
// A pack whose bound has ended before it could start does not start, and is a pack that did not
// succeed.
//
// The command is workspace.PackRefsCommand's, asked for right before the start, so the layout
// guard holds the clone at that start; the program is the sweep's git. It starts through the
// sweep's start, the launcher's pid guard (newGitLockSweep), in a process group of its own, whose
// stop at its bound's end is SIGTERM to the group, then SIGKILL after procgroup.StopGrace where
// the group is still there (procgroup.Configure): git's handler removes its own lock files on the
// SIGTERM, one of the five signals it is set for, and none runs on the SIGKILL (diedUnhandled).
//
// Each end writes a line, quoted as the sweep quotes its lines, since the clone's path is the
// layout's and git's output names files a role wrote: a pack that lowered the count says by how
// much and how long it took; one that exited 0 and left the count as it was (refs git does not
// pack: a broken ref, a file that is no ref) says so once while that lasts (packSame); and every
// pack that did not succeed says how, each time — it did not start, it exited non-zero (with the
// end of what it printed), its bound or the container's end stopped it, or a signal the launcher
// did not send ended it (the kernel's out-of-memory kill, or a crash such as SIGABRT). Each of
// those sets packFailed, so the next pass packs whatever the count, and a signal's end is followed
// by the removal of the files that pack left (cleanUpAfter), which is told whether git runs no
// handler for that signal (diedUnhandled); an exit of 0 clears it.
func (s *gitLockSweep) pack(ctx, bounded context.Context, kind gitPassKind) {
	gitDir := filepath.Join(s.ws.Clone, ".git")
	jjRefs := filepath.Join(gitDir, "refs", "jj")
	before := looseRefsUnder(jjRefs)
	switch {
	case before == 0:
		if _, _, _, err := workspace.PackRefsCommand(s.ws); err == nil {
			return
		}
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
	failed := func(format string, args ...any) {
		s.packFailed, s.packSame = true, false
		s.log("launcher: the pack of the refs under refs/jj of the clone %q "+format, append([]any{s.ws.Clone}, args...)...)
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
	args, env, dir, err := workspace.PackRefsCommand(s.ws)
	if err == nil {
		// The file that keeps refs/jj/keep from emptying when the pack prunes its last keep ref, so
		// the prune cannot remove that directory between a jj's making of it and its lock there
		// (workspace.KeepPackDirectories).
		err = workspace.KeepPackDirectories(s.ws)
	}
	if err != nil {
		failed("did not start: %q", err.Error())
		return
	}
	// What the cleanup after a stop reads ownership from (leftByPack): the moment of the start and
	// packed-refs as it stood right before it.
	started, packedBefore := s.now(), lstatOrNil(filepath.Join(gitDir, "packed-refs"))
	cmd := exec.CommandContext(packCtx, s.git, args...)
	cmd.Env, cmd.Dir = append(os.Environ(), env...), dir
	var said bytes.Buffer
	cmd.Stdout, cmd.Stderr = &said, &said
	killed := procgroup.Configure(cmd)
	err = procgroup.Run(cmd, s.start)
	took := s.now().Sub(started).Round(time.Millisecond)
	ending := procgroup.Ended(err)
	unhandled := diedUnhandled(cmd.ProcessState)
	switch {
	case killed() && ctx.Err() != nil:
		failed("was stopped at the container's end (SIGTERM, then SIGKILL after %s), which ended it with %q", procgroup.StopGrace, ending)
		s.cleanUpAfter(ctx, kind, true, unhandled, started, packedBefore)
	case killed():
		failed("was stopped at its bound of %s (SIGTERM, then SIGKILL after %s), which ended it with %q", bound, procgroup.StopGrace, ending)
		s.cleanUpAfter(ctx, kind, false, unhandled, started, packedBefore)
	case ending.Signal != "":
		failed("was ended by a signal the launcher did not send: %q", ending.Signal)
		s.cleanUpAfter(ctx, kind, false, unhandled, started, packedBefore)
	case procgroup.Err(err) != nil:
		failed("did not start: %q", err.Error())
	case cmd.ProcessState.ExitCode() != 0:
		tail, _ := redact.Tail(strings.TrimSpace(said.String()), gitPackSaid)
		failed("exited %d: %q", cmd.ProcessState.ExitCode(), tail)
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

// cleanUpAfter removes the files a pack a signal ended left that no process holds, with the
// sweep's own reads and lines and no age guard (decide with a guard of none): under the first
// pass's rule at once, since no role runs, and at a clock pass after the second read (recheck)
// finds the same file and no holder, since roles run. It decides those of the files
// workspace.PackLeftoversOf answers behind the layout guard that the pack left, by how it ended
// and by their age (leftByPack); unhandled says a signal git runs no handler for ended it
// (diedUnhandled), so no handler of git's removed its packed-refs.lock and packed-refs.new. It
// runs under the container's context, ctx, and not the pack's bound, which has ended and which
// decide would stop on at once. A pack the container's end stopped (ended) is cleaned up by the
// clock pass's rule, since roles can still be running while the container stops, under a context
// of its own bounded at gitPackEndBound, so the launcher's stop waits at most that long. A guard
// that refuses the clone, or a /proc that cannot be read, removes nothing and writes the sweep's
// refusal line; packFailed stays set, so the next pass packs and decides again, and every file
// left stays for decide's 15-minute rule.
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

// leftByPack is each of paths, the files workspace.PackLeftoversOf answered, that a pack started
// at started left. gitDir is the clone's git directory, which holds the two of paths that are
// packed-refs.lock and packed-refs.new and, below it, the locks under refs/jj; packedBefore is
// packed-refs as it stood right before that start (nil where there was none); and packedRefs says
// whether the two in gitDir can be the pack's at all.
//
// git holds packed-refs.lock with no open descriptor (git 2.47.3 refs/packed-backend.c,
// packed_refs_lock: it closes the lockfile at once, since it writes the new content to
// packed-refs.new), so the sweep's /proc read cannot tell a role's live packed-refs.lock from the
// pack's, and ownership is read from how the pack ended, from packed-refs and from each file's
// age. git's signal handler removes every lock file it holds, packed-refs.lock and packed-refs.new
// among them, on SIGHUP, SIGINT, SIGQUIT, SIGPIPE and SIGTERM alone, and git then dies by that
// signal (diedUnhandled); a role's git that waits for the pack's lock (core.packedRefsTimeout,
// 1 s) can take it in the gap between that death and this read. So at a clock pass, and in the
// cleanup after the container's end, packedRefs holds only where a signal outside those five
// ended the pack: after one of the five, the stop's SIGTERM among them, each of the two that is
// there is a role's, and stays for decide's 15-minute rule. Under the first pass's rule no role
// runs, and packedRefs holds whatever the end.
//
// After a signal git runs no handler for (the stop's SIGKILL, procgroup.StopGrace after its
// SIGTERM; the kernel's out-of-memory kill; a crash such as SIGABRT, SIGSEGV or SIGBUS),
// packed-refs.lock and packed-refs.new are the pack's when they are no older than its start less
// gitPackMargin, and packed-refs is as the start found it or newer than the file. While the pack
// holds packed-refs.lock no other git can take it or replace packed-refs, so an unchanged
// packed-refs is a pack that never let its lock go; a packed-refs newer than the lock is the
// pack's own commit, a pack stopped between its commit and its unlock (files_pack_refs: commit,
// then unlock, then prune). A packed-refs.lock newer than a changed packed-refs is a role's, taken
// after the pack let its lock go, and stays for decide's 15-minute rule. After any signal, each
// lock under refs/jj no older than the start less the margin is the pack's prune lock or the lock
// of one jj ref write, which jj holds for the length of that write and which the /proc read and a
// clock pass's second read keep: a pack a SIGTERM stopped 1.5 s in was measured to leave one.
//
// Three rare cases defeat this. git can create packed-refs.lock in the instant the SIGTERM comes,
// before its handler knows the file: the pack's own lock then stays 15 minutes. A role can rewrite
// packed-refs after the read of packedBefore and before the pack takes its lock, and a signal
// outside the five then end the pack: the pack's own lock then stays 15 minutes. And a signal
// outside the five that the launcher did not send can end the pack in its 1 s wait for a role's
// lock, which the role then holds past the second read: the role's lock can then go. The /proc
// read stays in each case, so a lock a process holds open stays.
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

// diedUnhandled says a signal git runs no handler for ended the process state is of: any signal
// but SIGHUP, SIGINT, SIGQUIT, SIGPIPE and SIGTERM, the five git's lock-file cleanup is set for
// (git 2.47.3 tempfile.c: remove_tempfiles_on_signal, through sigchain_push_common). After any
// other signal git's packed-refs.lock and packed-refs.new can still be there (leftByPack): SIGKILL
// runs no handler, the stop's after procgroup.StopGrace or the kernel's out-of-memory kill, and a
// crash such as SIGABRT (BUG() calls abort()), SIGSEGV or SIGBUS runs none either. It reads the
// wait status itself, since procgroup.Ended names the signal in words alone; no state (a wait
// that failed) and an exit are no such end.
func diedUnhandled(state *os.ProcessState) bool {
	if state == nil {
		return false
	}
	status, ok := state.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() {
		return false
	}
	switch status.Signal() {
	case syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGPIPE, syscall.SIGTERM:
		return false
	}
	return true
}

// samePackedRefs says packed-refs now is packed-refs as it was: the same file by device and inode,
// size and mtime, or absent both times.
func samePackedRefs(was, now fs.FileInfo) bool {
	if was == nil || now == nil {
		return was == nil && now == nil
	}
	return os.SameFile(was, now) && was.Size() == now.Size() && was.ModTime().Equal(now.ModTime())
}

// lstatOrNil is path's FileInfo, or nil where it cannot be read.
func lstatOrNil(path string) fs.FileInfo {
	info, err := os.Lstat(path)
	if err != nil {
		return nil
	}
	return info
}

// looseRefsUnder is the count of loose refs under dir: each regular file whose name neither begins
// with a dot, as workspace.PackKeepFile does, which git reads no ref of, nor ends in .lock, read
// with filepath.WalkDir, which follows no symlink. A missing dir holds none, and a directory the
// walk cannot read counts none: the count decides only whether a pass packs, and git's own read of
// the refs is what packs them.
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
