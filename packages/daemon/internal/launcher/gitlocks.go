package launcher

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const gitLockInterval = time.Minute

const gitLockGuard = 15 * time.Minute

const gitLockRecheck = 2 * time.Second

const gitLockProc = "/proc"

type gitLockConfig struct {
	workDir           string
	interval, recheck time.Duration
	remove            func(string) error
	proc              string
	launch            packLauncher
	served            func(<-chan struct{})
}

const gitLockFirstPassBound = 30 * time.Second

type gitLockSweep struct {
	proc     string
	guard    time.Duration
	interval time.Duration
	recheck  time.Duration
	remove   func(string) error
	now      func() time.Time
	log      func(format string, args ...any)

	git             string
	start           procgroup.Starter
	launch          packLauncher
	cover           RoleCover
	microVM         bool
	firstBound      time.Duration
	expire          func(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
	graceNow        func() time.Time
	beforeLeftovers func()
	sweepNamespace  func(user *os.File) error

	fromWorkDir bool

	mu         sync.Mutex
	ws         workspace.Workspace
	learnOnce  sync.Once
	refusal    string
	packFailed bool
	packSame   bool
	// joinAfter holds off the next join of the packs after one failed.
	joinAfter time.Time
}

func serveGitLockSweep(ctx context.Context, managers []*manager) <-chan struct{} {
	cfg := managers[0].cfg
	if !cfg.firstProcess() {
		managers[0].log.linef("launcher: git lock sweep: off reason=the launcher is pid %d, not the container's first process, so it cannot see every process that may hold a lock",
			os.Getpid())
		done := make(chan struct{})
		close(done)
		return done
	}
	sweep := newGitLockSweep(managers[0].log.linef, managers[0].guard.starter(), cfg.cover(), cfg.Workspace, cfg.gitLock)
	sweep.microVM = cfg.MicroVM
	for _, m := range managers {
		m.gitLocks = sweep
	}
	done := sweep.serve(ctx)
	if cfg.gitLock.served != nil {
		cfg.gitLock.served(done)
	}
	return done
}

func newGitLockSweep(log func(format string, args ...any), start procgroup.Starter, cover RoleCover, named string, cfg gitLockConfig) *gitLockSweep {
	if cfg.remove == nil {
		cfg.remove = os.Remove
	}
	s := &gitLockSweep{
		proc: cmp.Or(cfg.proc, gitLockProc), guard: gitLockGuard, interval: cmp.Or(cfg.interval, gitLockInterval),
		recheck: cmp.Or(cfg.recheck, gitLockRecheck), remove: cfg.remove, now: time.Now, log: log,
		git: "git", start: start, launch: cfg.launch, cover: cover, firstBound: gitLockFirstPassBound,
	}
	if s.launch == nil {
		s.launch = packLaunch
	}
	dir, what, from := named, "workspace", "which --"+WorkspaceFlag+" names"
	if dir == "" {
		dir, what, from = cfg.workDir, "working directory", "which is the launcher's own working directory"
	}
	if dir == "" {
		var err error
		if dir, err = os.Getwd(); err != nil {
			s.log("launcher: the git lock sweep cannot read the launcher's working directory (%q); it takes its workspace from the first role start", err)
			return s
		}
		what, from = "working directory", "which is the launcher's own working directory"
	}
	ws, err := workspace.WorkspaceOf(fallbackCheckout(dir))
	if err != nil {
		s.log("launcher: the git lock sweep's %s %q is no jj workspace it can sweep (%q); it takes its workspace from the first role start", what, dir, err)
		return s
	}
	s.ws = ws
	s.fromWorkDir = true
	s.log("launcher: the git lock sweep works the workspace %q, %s, and its clone %q", dir, from, ws.Clone)
	return s
}

func (s *gitLockSweep) serve(ctx context.Context) <-chan struct{} {
	interval := s.interval
	s.mu.Lock()
	stopped := s.sweep(ctx, bootPass)
	s.mu.Unlock()
	if stopped && ctx.Err() == nil {
		s.log("launcher: the git lock sweep's first pass stopped at its bound of %s with locks it had not decided; the launcher serves its roles", s.firstBound)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.pass(ctx, false)
			}
		}
	}()
	return done
}

func (s *gitLockSweep) learn(ctx context.Context, dir string) {
	if s == nil || dir == "" || s.fromWorkDir {
		return
	}
	// A Once and not mu alone: a later role start must not wait for a pass, which holds mu for as
	// long as a join of the packs takes.
	s.learnOnce.Do(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		ws, err := workspace.WorkspaceOf(dir)
		if err != nil {
			s.refuse(fmt.Sprintf("the workspace %s: %v", dir, err))
			return
		}
		s.ws = ws
		s.log("launcher: the git lock sweep works the workspace %q, which the first role start named, and its clone %q", dir, ws.Clone)
		s.sweep(ctx, firstRulePass)
	})
}

func (s *gitLockSweep) pass(ctx context.Context, first bool) bool {
	kind := clockPass
	if first {
		kind = firstRulePass
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sweep(ctx, kind)
}

func (s *gitLockSweep) sweep(ctx context.Context, kind gitPassKind) bool {
	if s.ws.Dir == "" {
		return false
	}
	first := kind != clockPass
	bounded := ctx
	if kind == bootPass {
		var cancel context.CancelFunc
		bounded, cancel = s.bounded(ctx, s.firstBound)
		defer cancel()
	}
	paths, unswept, err := workspace.GitLocksOf(s.ws)
	if err != nil {
		s.refuse(fmt.Sprintf("the clone of %s: %v", s.ws.Dir, err))
		if first {
			s.packFailed = true
		}
		return false
	}
	// A file a fetch or a repack writes a pack through is left as a lock is, and goes as one does.
	packs, packsErr := workspace.ReadPackDir(s.ws)
	reason, stopped := s.decide(bounded, first, s.guard, append(paths, packs.Temporaries...))
	switch {
	case reason != "":
		s.refuse(reason)
	case packsErr != nil:
		s.refuse(fmt.Sprintf("the packs of the clone %s: %v", s.ws.Clone, packsErr))
	case unswept != nil:
		s.refuse(fmt.Sprintf("the clone of %s: %v; the pass swept only the clone's git directory", s.ws.Dir, unswept))
	case !stopped:
		s.refusal = ""
	}
	s.pack(ctx, bounded, kind)
	// Only a clock pass: the others come before a role starts, which a join would hold back.
	if kind == clockPass && ctx.Err() == nil {
		s.join(ctx, packs)
	}
	return stopped
}

func (s *gitLockSweep) decide(ctx context.Context, first bool, guard time.Duration, paths []string) (string, bool) {
	if len(paths) == 0 {
		return "", false
	}
	now := s.now()
	found := s.read(paths)
	if len(found) == 0 {
		return "", false
	}
	held, err := s.holders(found)
	if err != nil {
		return err.Error(), false
	}
	var again []gitLock
	for _, lock := range found {
		if ctx.Err() != nil {
			return "", true
		}
		switch why := held.keeps(lock.path); {
		case why != "":
			s.kept(lock, now, why)
		case first:
			s.removed(lock, now)
		case guard > 0 && now.Sub(lock.info.ModTime()) < guard:
			s.kept(lock, now, fmt.Sprintf("it is younger than the %s guard", guard))
		default:
			again = append(again, lock)
		}
	}
	if len(again) == 0 {
		return "", false
	}
	select {
	case <-ctx.Done():
		return "", true
	case <-time.After(s.recheck):
	}
	later, err := s.holders(again)
	if err != nil {
		return err.Error(), false
	}
	for _, lock := range again {
		if ctx.Err() != nil {
			return "", true
		}
		info, err := os.Lstat(lock.path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		switch why := later.keeps(lock.path); {
		case err == nil && !os.SameFile(info, lock.info):
			s.kept(lock, now, "it changed between the two reads")
		case why != "":
			s.kept(lock, now, why)
		case err != nil:
			s.kept(lock, now, fmt.Sprintf("its second read failed (%q)", err))
		case !info.ModTime().Equal(lock.info.ModTime()):
			s.kept(lock, now, "it changed between the two reads")
		default:
			s.removed(lock, now)
		}
	}
	return "", false
}

type gitLock struct {
	path string
	info fs.FileInfo
}

func (s *gitLockSweep) read(paths []string) []gitLock {
	found := make([]gitLock, 0, len(paths))
	for _, path := range paths {
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			s.log("launcher: the git lock %q could not be read (%q); it stays where it is", path, err)
			continue
		}
		found = append(found, gitLock{path: path, info: info})
	}
	return found
}

type gitLockHolders struct {
	open  map[string]bool
	blind bool
}

func (h gitLockHolders) keeps(path string) string {
	switch {
	case h.blind:
		return "a git or jj whose open files cannot be read is running"
	case h.open[path]:
		return "a process of the container holds it open"
	}
	return ""
}

func (s *gitLockSweep) holders(locks []gitLock) (gitLockHolders, error) {
	pids, err := procPIDs(s.proc)
	if err != nil {
		return gitLockHolders{}, fmt.Errorf("read the container's processes: %v", err)
	}
	held := gitLockHolders{open: map[string]bool{}}
	for _, pid := range pids {
		process := filepath.Join(s.proc, strconv.Itoa(pid))
		files := filepath.Join(process, "fd")
		if state, _, _, ok := statStateParentAndGroup(s.proc, pid); ok {
			task := liveTask(s.proc, pid, state)
			if task == 0 {
				continue
			}
			if task != pid {
				files = filepath.Join(process, "task", strconv.Itoa(task), "fd")
			}
		}
		open, err := os.ReadDir(files)
		if err != nil {
			if gitOrJJ(process) {
				held.blind = true
			}
			continue
		}
		for _, fd := range open {
			info, err := os.Stat(filepath.Join(files, fd.Name()))
			if err != nil {
				continue
			}
			for _, lock := range locks {
				if os.SameFile(info, lock.info) {
					held.open[lock.path] = true
				}
			}
		}
	}
	return held, nil
}

func gitOrJJ(dir string) bool {
	comm, err := os.ReadFile(filepath.Join(dir, "comm"))
	if err != nil {
		return false
	}
	switch strings.TrimSpace(string(comm)) {
	case "git", "jj":
		return true
	}
	return false
}

func (s *gitLockSweep) removed(lock gitLock, now time.Time) {
	if err := s.remove(lock.path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return
		}
		s.kept(lock, now, fmt.Sprintf("it could not be removed: %q", err))
		return
	}
	s.log("%s", s.line("removed", lock, now))
}

func (s *gitLockSweep) kept(lock gitLock, now time.Time, why string) {
	s.log("%s", s.line("kept", lock, now)+": "+why)
}

func (s *gitLockSweep) line(verb string, lock gitLock, now time.Time) string {
	return fmt.Sprintf("launcher: %s the %s %q, %d bytes, last written %s (%s ago)",
		verb, leftNoun(lock.path), lock.path, lock.info.Size(), lock.info.ModTime().UTC().Format(time.RFC3339),
		now.Sub(lock.info.ModTime()).Round(time.Second))
}

func leftNoun(path string) string {
	if name := filepath.Base(path); workspace.PartialPack(name) && filepath.Ext(name) != ".lock" {
		return "partial pack file"
	}
	return "git lock"
}

func (s *gitLockSweep) refuse(reason string) {
	if reason == s.refusal {
		return
	}
	s.refusal = reason
	s.log("launcher: the git lock sweep: %q", reason)
}
