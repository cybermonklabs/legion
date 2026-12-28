//go:build linux

package launcher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

type packClone struct {
	*jjClone
	commit  string
	cover   RoleCover
	objects fixturegit.Objects
}

func newPackClone(t *testing.T) *packClone {
	t.Helper()
	requireRoleNamespaces(t)
	root := namespaceScratch(t, "")
	c := newJJCloneUnder(t, root)
	c.run.Run(c.clone, "git", "pack-refs", "--all")
	p := &packClone{
		jjClone: c, commit: c.run.Run(c.clone, "git", "rev-parse", "refs/remotes/origin/main"),
		cover: coverUnder(t, filepath.Join(root, "cover")),
	}
	if loose := p.looseJJ(); len(loose) != 0 {
		t.Fatalf("the clone holds loose refs under refs/jj after `git pack-refs --all`: %v", loose)
	}
	return p
}

func (c *packClone) sweep(log *lockedBuffer, proc string) *gitLockSweep {
	c.t.Helper()
	s := c.lockClone.sweep(log, proc)
	s.cover = c.cover
	return s
}

func (c *packClone) writeRefs(refs ...string) {
	c.t.Helper()
	var input strings.Builder
	for _, ref := range refs {
		fmt.Fprintf(&input, "create %s %s\n", ref, c.commit)
	}
	update := exec.Command("git", "update-ref", "--stdin")
	update.Dir, update.Env, update.Stdin = c.clone, c.run.Env, strings.NewReader(input.String())
	if out, err := update.CombinedOutput(); err != nil {
		c.t.Fatalf("git update-ref --stdin of %d refs: %v\n%s", len(refs), err, out)
	}
}

func (c *packClone) splitObjects() {
	c.t.Helper()
	c.objects = fixturegit.SplitObjects(c.run, c.gitDir, c.commit)
	c.run.Run(c.clone, "git", "update-ref", "refs/jj/keep/l0", c.objects.Loose)
}

func keepRefs(prefix string, n int) []string {
	refs := make([]string, n)
	for i := range refs {
		refs[i] = "refs/jj/keep/" + prefix + strconv.Itoa(i)
	}
	return refs
}

func (c *packClone) looseJJ() []string {
	c.t.Helper()
	var loose []string
	err := filepath.WalkDir(filepath.Join(c.gitDir, "refs", "jj"), func(path string, entry fs.DirEntry, err error) error {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return err
		case entry.Type().IsRegular() && !strings.HasPrefix(entry.Name(), ".") && !strings.HasSuffix(entry.Name(), ".lock"):
			loose = append(loose, path)
		}
		return nil
	})
	if err != nil {
		c.t.Fatal(err)
	}
	return loose
}

func (c *packClone) listing() string {
	c.t.Helper()
	return c.run.Run(c.clone, "git", "for-each-ref", "--format=%(refname) %(objectname)")
}

func (c *packClone) requireLoose(log *lockedBuffer, n int) {
	c.t.Helper()
	if loose := c.looseJJ(); len(loose) != n {
		c.t.Fatalf("refs/jj holds %d loose refs, want %d: %v; the sweep's log:\n%s", len(loose), n, loose, log.String())
	}
}

func (c *packClone) requireListing(log *lockedBuffer, before string) {
	c.t.Helper()
	if after := c.listing(); after != before {
		c.t.Fatalf("the refs moved:\nbefore:\n%s\nafter:\n%s\nthe sweep's log:\n%s", before, after, log.String())
	}
}

func requireLineStarting(t *testing.T, log *lockedBuffer, prefix string) {
	t.Helper()
	if countLinesStarting(log, prefix) == 0 {
		t.Fatalf("the log holds no line beginning %q; it holds:\n%s", prefix, log.String())
	}
}

func countLinesStarting(log *lockedBuffer, prefix string) int {
	count := 0
	for _, line := range strings.Split(log.String(), "\n") {
		if strings.HasPrefix(line, prefix) {
			count++
		}
	}
	return count
}

func packedLine(s *gitLockSweep, before, after int) string {
	return fmt.Sprintf("launcher: packed the refs under refs/jj of the clone %q: %d loose before, %d after, in ", s.ws.Clone, before, after)
}

func standInGit(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(namespaceScratch(t, ""), "git")
	if err := execfile.Write(path, []byte("#!/bin/bash\nexport LC_ALL=C\nset -u\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func recordingGit(t *testing.T) (git, started string) {
	t.Helper()
	started = filepath.Join(namespaceScratch(t, ""), "started")
	return standInGit(t, "printf '%s\\n' \"$*\" >> "+shellprefix.Literal(started)+"\n"), started
}

func requireNoStart(t *testing.T, started string, log *lockedBuffer) {
	t.Helper()
	body, err := os.ReadFile(started)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the pass started the sweep's git (%v): %q; its log:\n%s", err, body, log.String())
	}
}

const leftRef = "k0"

func leaveFiles(ready string) string {
	return ": > .git/packed-refs.lock\n: > .git/packed-refs.new\n: > .git/refs/jj/keep/" + leftRef + ".lock\n: > " + shellprefix.Literal(ready) + "\n"
}

func (c *packClone) leftFiles() []string {
	return []string{
		filepath.Join(c.gitDir, "packed-refs.lock"),
		filepath.Join(c.gitDir, "packed-refs.new"),
		filepath.Join(c.gitDir, "refs", "jj", "keep", leftRef+".lock"),
	}
}

const waitForever = "end=$((SECONDS + 60)); while [ \"$SECONDS\" -lt \"$end\" ]; do sleep 0.05; done\n"

type standInBound struct {
	ended chan struct{}
	once  sync.Once
}

func newStandInBound() *standInBound {
	return &standInBound{ended: make(chan struct{})}
}

func (b *standInBound) expire(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
	bound, pass, cancel := testwait.StandInDeadline(ctx)
	go func() {
		select {
		case <-b.ended:
			pass(nil)
		case <-bound.Done():
		}
	}()
	return bound, cancel
}

func (b *standInBound) end() {
	b.once.Do(func() { close(b.ended) })
}

type runningPass struct {
	done     chan struct{}
	returned time.Time
}

func startPass(t *testing.T, s *gitLockSweep, ctx context.Context, first bool, b *standInBound) *runningPass {
	t.Helper()
	p := &runningPass{done: make(chan struct{})}
	go func() {
		s.pass(ctx, first)
		p.returned = time.Now()
		close(p.done)
	}()
	t.Cleanup(func() {
		if b != nil {
			b.end()
		}
		select {
		case <-p.done:
		case <-time.After(cleanupBound(t)):
			t.Errorf("the sweep's pass did not return before its testwait bound expired")
		}
	})
	return p
}

func (p *runningPass) wait(t *testing.T) time.Time {
	t.Helper()
	testwait.Receive(t, "the sweep's pass to return", p.done)
	return p.returned
}

func awaitFile(t *testing.T, path string) {
	t.Helper()
	testwait.Eventually(t, "the stand-in pack to write "+path, func() bool {
		_, err := os.Lstat(path)
		return err == nil
	})
}

func stoppedLine(s *gitLockSweep, bound time.Duration, ending string) string {
	return fmt.Sprintf("launcher: the pack of the refs under refs/jj of the clone %q was stopped at its bound of %s (SIGTERM, then SIGKILL after %s), which ended it with %q",
		s.ws.Clone, bound, procgroup.StopGrace, ending)
}

const termLatency = 250 * time.Millisecond

func readEpoch(t *testing.T, path string) time.Time {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the stand-in wrote no time to %s: %v", path, err)
	}
	seconds, micros, ok := strings.Cut(strings.TrimSpace(string(body)), ".")
	whole, err := strconv.ParseInt(seconds, 10, 64)
	fraction, fractionErr := strconv.ParseInt(micros, 10, 64)
	if !ok || err != nil || fractionErr != nil {
		t.Fatalf("the stand-in wrote %q to %s, which is no $EPOCHREALTIME", body, path)
	}
	return time.Unix(whole, fraction*int64(time.Microsecond))
}

func TestRefPack(t *testing.T) {
	t.Parallel()

	t.Run("part 1: a first pass packs the loose refs under refs/jj and no other", func(t *testing.T) {
		t.Parallel()
		c := newPackClone(t)
		others := []string{"refs/heads/one", "refs/heads/two", "refs/heads/three", "refs/tags/v1"}
		c.writeRefs(append(keepRefs("k", 10), others...)...)
		before := c.listing()
		log := &lockedBuffer{}
		s := c.sweep(log, procRoot(t, os.Getpid()))
		s.pass(context.Background(), true)
		c.requireLoose(log, 0)
		for _, ref := range others {
			if info, err := os.Lstat(filepath.Join(c.gitDir, filepath.FromSlash(ref))); err != nil || !info.Mode().IsRegular() {
				t.Fatalf("%s is no loose ref after the pack (%v); the sweep's log:\n%s", ref, err, log.String())
			}
		}
		c.requireListing(log, before)
		requireLineStarting(t, log, packedLine(s, 10, 0))
		if s.packFailed {
			t.Fatalf("a pack that succeeded left packFailed set; the log:\n%s", log.String())
		}
	})

	t.Run("part 2: a clock pass packs at 64 loose refs and not at 63", func(t *testing.T) {
		t.Parallel()
		c := newPackClone(t)
		c.writeRefs(keepRefs("k", 63)...)
		packed := filepath.Join(c.gitDir, "packed-refs")
		bytesBefore, err := os.ReadFile(packed)
		if err != nil {
			t.Fatal(err)
		}
		infoBefore, err := os.Lstat(packed)
		if err != nil {
			t.Fatal(err)
		}
		git, started := recordingGit(t)
		log := &lockedBuffer{}
		s := c.sweep(log, procRoot(t, os.Getpid()))
		s.git = git
		s.pass(context.Background(), false)
		requireNoStart(t, started, log)
		bytesAfter, err := os.ReadFile(packed)
		if err != nil {
			t.Fatal(err)
		}
		infoAfter, err := os.Lstat(packed)
		if err != nil {
			t.Fatal(err)
		}
		if string(bytesAfter) != string(bytesBefore) || !os.SameFile(infoAfter, infoBefore) || !infoAfter.ModTime().Equal(infoBefore.ModTime()) {
			t.Fatal("a clock pass over 63 loose refs changed packed-refs")
		}
		if log.String() != "" {
			t.Fatalf("a clock pass that packed nothing wrote:\n%s", log.String())
		}
		c.requireLoose(log, 63)

		c.writeRefs("refs/jj/keep/k63")
		s.git = "git"
		s.pass(context.Background(), false)
		c.requireLoose(log, 0)
		requireLineStarting(t, log, packedLine(s, 64, 0))

		c.writeRefs(keepRefs("l", 63)...)
		c.lock("refs/jj/keep/x.lock", "", 0)
		s.git = git
		s.pass(context.Background(), false)
		requireNoStart(t, started, log)
		c.requireLoose(log, 63)
	})

	t.Run("part 3: a pack that fails leaves every ref and the next pass packs again", func(t *testing.T) {
		t.Parallel()
		c := newPackClone(t)
		c.writeRefs(keepRefs("k", 5)...)
		before := c.listing()
		lock := c.lock("packed-refs.lock", "", 0)
		held, err := os.OpenFile(lock, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer held.Close()
		log := &lockedBuffer{}
		s := c.sweep(log, procRoot(t, os.Getpid()))
		s.pass(context.Background(), true)
		requireKept(t, log, lock, "a process of the container holds it open")
		c.requireListing(log, before)
		c.requireLoose(log, 5)
		failed := fmt.Sprintf("launcher: the pack of the refs under refs/jj of the clone %q exited 128: ", s.ws.Clone)
		if count := countLinesStarting(log, failed); count != 1 {
			t.Fatalf("the failed pack wrote %d lines beginning %q, want 1; the log:\n%s", count, failed, log.String())
		}
		if !strings.Contains(log.String(), "packed-refs.lock") {
			t.Fatalf("the failure line does not carry what git said of the lock; the log:\n%s", log.String())
		}
		if !s.packFailed {
			t.Fatalf("a pack that failed left packFailed clear; the log:\n%s", log.String())
		}

		if err := held.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(lock); err != nil {
			t.Fatal(err)
		}
		s.pass(context.Background(), false)
		c.requireLoose(log, 0)
		requireLineStarting(t, log, packedLine(s, 5, 0))
		if s.packFailed {
			t.Fatalf("a pack that succeeded left packFailed set; the log:\n%s", log.String())
		}
	})

	t.Run("part 4: a pack that ignores SIGTERM", func(t *testing.T) {
		t.Parallel()
		ignoresTerm := func(t *testing.T, term, ready string) string {
			return standInGit(t, "trap 'printf \"%s\\n\" \"$EPOCHREALTIME\" > "+shellprefix.Literal(term)+"' TERM\n"+leaveFiles(ready)+waitForever)
		}

		t.Run("gets SIGKILL a second after its SIGTERM, and its files go", func(t *testing.T) {
			t.Parallel()
			c := newPackClone(t)
			c.writeRefs(keepRefs("k", 64)...)
			before := c.listing()
			dir := namespaceScratch(t, "")
			term, ready := filepath.Join(dir, "term"), filepath.Join(dir, "ready")
			log := &lockedBuffer{}
			s := c.sweep(log, procRoot(t, os.Getpid()))
			s.git = ignoresTerm(t, term, ready)
			bound := newStandInBound()
			s.expire = bound.expire
			p := startPass(t, s, context.Background(), false, bound)
			awaitFile(t, ready)
			bound.end()
			returned := p.wait(t)
			termed := readEpoch(t, term)
			if returned.Sub(termed) < procgroup.StopGrace-termLatency {
				t.Fatalf("the pack's TERM trap ran at %s and the pass had returned by %s, %s later: its SIGKILL came before the %s grace after its SIGTERM; the log:\n%s",
					termed.Format(time.RFC3339Nano), returned.Format(time.RFC3339Nano), returned.Sub(termed), procgroup.StopGrace, log.String())
			}
			requireLine(t, log, stoppedLine(s, gitPackBound, "signal: killed"))
			for _, path := range c.leftFiles() {
				requireRemoved(t, log, path)
			}
			c.requireListing(log, before)
			if !s.packFailed {
				t.Fatalf("a stopped pack left packFailed clear; the log:\n%s", log.String())
			}

			s.git, s.expire = "git", nil
			s.pass(context.Background(), false)
			c.requireLoose(log, 0)
			requireLineStarting(t, log, packedLine(s, 64, 0))
		})

		t.Run("a packed-refs.lock a process of the test holds open stays", func(t *testing.T) {
			t.Parallel()
			c := newPackClone(t)
			c.writeRefs(keepRefs("k", 64)...)
			dir := namespaceScratch(t, "")
			term, ready := filepath.Join(dir, "term"), filepath.Join(dir, "ready")
			log := &lockedBuffer{}
			s := c.sweep(log, procRoot(t, os.Getpid()))
			s.git = ignoresTerm(t, term, ready)
			bound := newStandInBound()
			s.expire = bound.expire
			p := startPass(t, s, context.Background(), false, bound)
			awaitFile(t, ready)
			left := c.leftFiles()
			held, err := os.OpenFile(left[0], os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Close()
			bound.end()
			p.wait(t)
			requireKept(t, log, left[0], "a process of the container holds it open")
			for _, path := range left[1:] {
				requireRemoved(t, log, path)
			}
		})
	})

	t.Run("part 5: a first pass whose pack outlasts the first pass's bound", func(t *testing.T) {
		t.Parallel()
		c := newPackClone(t)
		c.writeRefs(keepRefs("k", 10)...)
		before := c.listing()
		ready := filepath.Join(namespaceScratch(t, ""), "ready")
		log := &lockedBuffer{}
		s := c.sweep(log, procRoot(t, os.Getpid()))
		s.interval = time.Hour
		s.recheck = time.Hour
		s.git = standInGit(t, "trap '' TERM\n"+leaveFiles(ready)+waitForever)
		bound := newStandInBound()
		s.expire = bound.expire
		ctx, cancel := context.WithCancel(context.Background())
		served := make(chan (<-chan struct{}), 1)
		go func() { served <- s.serve(ctx) }()
		var done <-chan struct{}
		t.Cleanup(func() {
			bound.end()
			cancel()
			if done == nil {
				done = testwait.Receive(t, "serve's return after its first pass", served)
			}
			testwait.Receive(t, "the sweep's ticker to return", done)
		})
		awaitFile(t, ready)
		bound.end()
		done = testwait.Receive(t, "serve's return after its first pass", served)
		requireLine(t, log, stoppedLine(s, gitLockFirstPassBound, "signal: killed"))
		for _, path := range c.leftFiles() {
			requireRemoved(t, log, path)
		}
		c.requireListing(log, before)
		if strings.Contains(log.String(), "with locks it had not decided") {
			t.Fatalf("a stopped first pack wrote serve's line of a lock loop its bound stopped; the log:\n%s", log.String())
		}

		s.mu.Lock()
		s.git, s.expire = "git", nil
		s.mu.Unlock()
		s.pass(ctx, false)
		c.requireLoose(log, 0)
		requireLineStarting(t, log, packedLine(s, 10, 0))
	})

	t.Run("part 6: a packed-refs.new no process holds goes as a lock does", func(t *testing.T) {
		t.Parallel()
		t.Run("at the first pass, at any age", func(t *testing.T) {
			t.Parallel()
			c := newPackClone(t)
			left := c.lock("packed-refs.new", "", time.Second)
			log := &lockedBuffer{}
			c.sweep(log, procRoot(t, os.Getpid())).pass(context.Background(), true)
			requireRemoved(t, log, left)
		})
		t.Run("at a clock pass, once it is older than the guard", func(t *testing.T) {
			t.Parallel()
			c := newPackClone(t)
			left := c.lock("packed-refs.new", "", time.Second)
			log := &lockedBuffer{}
			s := c.sweep(log, procRoot(t, os.Getpid()))
			s.pass(context.Background(), false)
			requireKept(t, log, left, "it is younger than the "+gitLockGuard.String()+" guard")
			old := time.Now().Add(-time.Hour)
			if err := os.Chtimes(left, old, old); err != nil {
				t.Fatal(err)
			}
			s.pass(context.Background(), false)
			requireRemoved(t, log, left)
		})
		t.Run("one a process of the test holds open stays", func(t *testing.T) {
			t.Parallel()
			c := newPackClone(t)
			left := c.lock("packed-refs.new", "", time.Hour)
			held, err := os.OpenFile(left, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Close()
			log := &lockedBuffer{}
			c.sweep(log, procRoot(t, os.Getpid())).pass(context.Background(), true)
			requireKept(t, log, left, "a process of the container holds it open")
		})
	})
}

func TestRefPackFirstPassWithNothingLooseStartsNoGit(t *testing.T) {
	t.Parallel()
	c := newPackClone(t)
	git, started := recordingGit(t)
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	s.git = git
	s.pass(context.Background(), true)
	requireNoStart(t, started, log)
	if log.String() != "" {
		t.Fatalf("a first pass with nothing to pack wrote:\n%s", log.String())
	}
}

func TestRefPackReportsEachFailedPack(t *testing.T) {
	t.Parallel()
	c := newPackClone(t)
	c.writeRefs(keepRefs("k", 64)...)
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	s.git = standInGit(t, "printf 'a pack that fails\\n' >&2\nexit 3\n")
	s.pass(context.Background(), false)
	s.pass(context.Background(), false)
	failed := fmt.Sprintf("launcher: the pack of the refs under refs/jj of the clone %q exited 3: %q", s.ws.Clone, "a pack that fails")
	if count := strings.Count(log.String(), failed+"\n"); count != 2 {
		t.Fatalf("two failed packs wrote %d lines %q, want 2; the log:\n%s", count, failed, log.String())
	}
}

type roleDelete struct {
	c      *packClone
	ref    string
	lock   string
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.Reader
}

func (c *packClone) startRoleDelete(ref string, args ...string) *roleDelete {
	c.t.Helper()
	cmd := exec.Command("git", append(args, "update-ref", "--stdin")...)
	cmd.Dir, cmd.Env = c.clone, c.run.Env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		c.t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		c.t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		c.t.Fatal(err)
	}
	c.t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if _, err := fmt.Fprintf(stdin, "start\ndelete %s\nprepare\n", ref); err != nil {
		c.t.Fatal(err)
	}
	return &roleDelete{c: c, ref: ref, lock: filepath.Join(c.gitDir, "packed-refs.lock"), cmd: cmd, stdin: stdin, stdout: stdout}
}

func (r *roleDelete) prepared(t *testing.T) {
	t.Helper()
	said := make([]byte, 0, 64)
	for !strings.Contains(string(said), "prepare: ok\n") {
		chunk := make([]byte, 64)
		n, err := r.stdout.Read(chunk)
		if err != nil {
			t.Fatalf("the role's git update-ref said %q and then: %v", said, err)
		}
		said = append(said, chunk[:n]...)
	}
	if swept(r.lock) {
		t.Fatal("the role's transaction holds no packed-refs.lock after its prepare")
	}
}

func (r *roleDelete) requireCommits(t *testing.T, log *lockedBuffer) {
	t.Helper()
	if swept(r.lock) || strings.Contains(log.String(), "removed the git lock "+strconv.Quote(r.lock)+",") {
		t.Fatalf("the sweep removed the role's packed-refs.lock after the stopped pack; the log:\n%s", log.String())
	}
	if _, err := fmt.Fprint(r.stdin, "commit\n"); err != nil {
		t.Fatal(err)
	}
	if err := r.stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.cmd.Wait(); err != nil {
		t.Fatalf("the role's transaction failed its commit after the sweep's pass: %v; the log:\n%s", err, log.String())
	}
	if refs := r.c.run.Run(r.c.clone, "git", "for-each-ref", r.ref); refs != "" {
		t.Fatalf("the role's committed delete left %q", refs)
	}
}

func TestRefPackLeavesARolesPackedRefsLockAfterTheStoppedPackCommitted(t *testing.T) {
	t.Parallel()
	c := newPackClone(t)
	c.writeRefs("refs/heads/gone")
	c.run.Run(c.clone, "git", "pack-refs", "--all")
	c.writeRefs(keepRefs("k", 64)...)
	ready := filepath.Join(namespaceScratch(t, ""), "ready")
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t))
	s.git = standInGit(t, "trap '' TERM\n: > .git/packed-refs.lock\ncp .git/packed-refs .git/packed-refs.new\nmv -f .git/packed-refs.new .git/packed-refs\nrm -f .git/packed-refs.lock\n: > "+shellprefix.Literal(ready)+"\n"+waitForever)
	bound := newStandInBound()
	s.expire = bound.expire
	p := startPass(t, s, context.Background(), false, bound)
	awaitFile(t, ready)
	role := c.startRoleDelete("refs/heads/gone")
	role.prepared(t)

	bound.end()
	p.wait(t)
	requireLine(t, log, stoppedLine(s, gitPackBound, "signal: killed"))
	role.requireCommits(t, log)
}

func TestRefPackLeavesARolesPackedRefsLockAfterTheStoppedPackDiedByTerm(t *testing.T) {
	t.Parallel()
	c := newPackClone(t)
	c.writeRefs("refs/heads/gone")
	c.run.Run(c.clone, "git", "pack-refs", "--all")
	c.writeRefs(keepRefs("k", 64)...)
	ready := filepath.Join(namespaceScratch(t, ""), "ready")
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t))
	jjLock := filepath.Join(c.gitDir, "refs", "jj", "keep", leftRef+".lock")
	s.git = standInGit(t, ": > .git/packed-refs.lock\n: > .git/refs/jj/keep/"+leftRef+".lock\n"+
		"trap 'rm -f .git/packed-refs.lock; trap - TERM; kill -TERM $$' TERM\n"+
		": > "+shellprefix.Literal(ready)+"\n"+waitForever)
	bound := newStandInBound()
	s.expire = bound.expire
	held := time.Now()
	s.graceNow = func() time.Time { return held }
	prepared := make(chan struct{})
	var answered sync.Once
	answer := func() { answered.Do(func() { close(prepared) }) }
	s.beforeLeftovers = func() { <-prepared }
	p := startPass(t, s, context.Background(), false, bound)
	t.Cleanup(answer)
	awaitFile(t, ready)
	role := c.startRoleDelete("refs/heads/gone", "-c", "core.packedRefsTimeout=60000")

	bound.end()
	role.prepared(t)
	answer()
	p.wait(t)
	requireLine(t, log, stoppedLine(s, gitPackBound, "signal: terminated"))
	requireRemoved(t, log, jjLock)
	if roleNew := filepath.Join(c.gitDir, "packed-refs.new"); swept(roleNew) {
		t.Fatalf("the sweep removed the packed-refs.new the role's prepare wrote; the log:\n%s", log.String())
	}
	role.requireCommits(t, log)
}

func TestRefPackRemovesItsLockLeftBetweenItsCommitAndItsUnlock(t *testing.T) {
	t.Parallel()
	c := newPackClone(t)
	c.writeRefs(keepRefs("k", 64)...)
	ready := filepath.Join(namespaceScratch(t, ""), "ready")
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	s.git = standInGit(t, "trap '' TERM\n: > .git/packed-refs.lock\ntouch -d \"@$((EPOCHSECONDS - 1))\" .git/packed-refs.lock\ncp .git/packed-refs .git/packed-refs.new\nmv -f .git/packed-refs.new .git/packed-refs\n: > "+shellprefix.Literal(ready)+"\n"+waitForever)
	bound := newStandInBound()
	s.expire = bound.expire
	p := startPass(t, s, context.Background(), false, bound)
	awaitFile(t, ready)
	bound.end()
	p.wait(t)
	requireLine(t, log, stoppedLine(s, gitPackBound, "signal: killed"))
	requireRemoved(t, log, filepath.Join(c.gitDir, "packed-refs.lock"))
}

func TestRefPackLeavesALockOlderThanItsStartToTheGuard(t *testing.T) {
	t.Parallel()
	c := newPackClone(t)
	c.writeRefs(keepRefs("k", 64)...)
	older := c.lock("packed-refs.lock", "", 5*time.Minute)
	ready := filepath.Join(namespaceScratch(t, ""), "ready")
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	s.git = standInGit(t, "trap '' TERM\n: > .git/packed-refs.new\n: > "+shellprefix.Literal(ready)+"\n"+waitForever)
	bound := newStandInBound()
	s.expire = bound.expire
	p := startPass(t, s, context.Background(), false, bound)
	awaitFile(t, ready)
	bound.end()
	p.wait(t)
	requireRemoved(t, log, filepath.Join(c.gitDir, "packed-refs.new"))
	if swept(older) || strings.Contains(log.String(), "removed the git lock "+strconv.Quote(older)+",") {
		t.Fatalf("the sweep removed a packed-refs.lock older than the pack's start; the log:\n%s", log.String())
	}
	requireKept(t, log, older, "it is younger than the "+gitLockGuard.String()+" guard")
}

func TestRefPackCleansUpAfterADeathItDidNotCause(t *testing.T) {
	t.Parallel()
	c := newPackClone(t)
	c.writeRefs(keepRefs("k", 64)...)
	before := c.listing()
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	s.git = standInGit(t, leaveFiles(filepath.Join(namespaceScratch(t, ""), "ready"))+"kill -KILL $$\n")
	s.pass(context.Background(), false)
	requireLine(t, log, fmt.Sprintf("launcher: the pack of the refs under refs/jj of the clone %q was ended by a signal the launcher did not send: %q", s.ws.Clone, "signal: killed"))
	for _, path := range c.leftFiles() {
		requireRemoved(t, log, path)
	}
	c.requireListing(log, before)
	if !s.packFailed {
		t.Fatalf("a pack a signal ended left packFailed clear; the log:\n%s", log.String())
	}
}

func TestRefPackCleansUpAfterACrash(t *testing.T) {
	t.Parallel()
	c := newPackClone(t)
	c.writeRefs(keepRefs("k", 64)...)
	before := c.listing()
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	s.git = standInGit(t, leaveFiles(filepath.Join(namespaceScratch(t, ""), "ready"))+"ulimit -c 0\nkill -ABRT $$\n")
	s.pass(context.Background(), false)
	crashed := func(ending string) string {
		return fmt.Sprintf("launcher: the pack of the refs under refs/jj of the clone %q was ended by a signal the launcher did not send: %q", s.ws.Clone, ending)
	}
	if lines := strings.Split(log.String(), "\n"); !slices.Contains(lines, crashed("signal: aborted")) && !slices.Contains(lines, crashed("signal: aborted (core dumped)")) {
		t.Fatalf("the log holds no line %q; it holds:\n%s", crashed("signal: aborted"), log.String())
	}
	for _, path := range c.leftFiles() {
		requireRemoved(t, log, path)
	}
	c.requireListing(log, before)
	if !s.packFailed {
		t.Fatalf("a pack a crash ended left packFailed clear; the log:\n%s", log.String())
	}
}

func TestRefPackRemovesNothingWhenItCannotReadProc(t *testing.T) {
	t.Parallel()
	c := newPackClone(t)
	c.writeRefs(keepRefs("k", 64)...)
	log := &lockedBuffer{}
	s := c.sweep(log, filepath.Join(t.TempDir(), "no-proc"))
	s.git = standInGit(t, leaveFiles(filepath.Join(namespaceScratch(t, ""), "ready"))+"kill -KILL $$\n")
	s.pass(context.Background(), false)
	for _, path := range c.leftFiles() {
		if swept(path) {
			t.Fatalf("a cleanup that could not read /proc removed %s; the log:\n%s", path, log.String())
		}
	}
	requireLineStarting(t, log, "launcher: the git lock sweep: \"read the container's processes: ")
	if !s.packFailed {
		t.Fatalf("a pack a signal ended left packFailed clear; the log:\n%s", log.String())
	}
}

func TestRefPackCleanupRemovesNothingWhereTheLayoutGuardRefuses(t *testing.T) {
	t.Parallel()
	c := newPackClone(t)
	c.writeRefs(keepRefs("k", 64)...)
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	away := filepath.Join(namespaceScratch(t, ""), "away")
	link := filepath.Join(c.gitDir, "refs", "jj")
	s.git = standInGit(t, leaveFiles(filepath.Join(namespaceScratch(t, ""), "ready"))+
		"mv .git/refs/jj "+shellprefix.Literal(away)+"\nln -s "+shellprefix.Literal(away)+" .git/refs/jj\nkill -KILL $$\n")
	s.pass(context.Background(), false)
	left := c.leftFiles()
	left[2] = filepath.Join(away, "keep", leftRef+".lock")
	for _, path := range left {
		if swept(path) {
			t.Fatalf("a cleanup the layout guard refused removed %s; the log:\n%s", path, log.String())
		}
	}
	requireLine(t, log, fmt.Sprintf("launcher: the git lock sweep: %q", fmt.Sprintf("the clone of %s: refusing the files a pack of the refs of %s left: %s is a symlink, which git never creates", s.ws.Dir, s.ws.Clone, link)))
	if !s.packFailed {
		t.Fatalf("a pack a signal ended left packFailed clear; the log:\n%s", log.String())
	}
}

func TestRefPackStoppedByTheContainersEndCleansUpInThatPass(t *testing.T) {
	t.Parallel()
	c := newPackClone(t)
	c.writeRefs(keepRefs("k", 64)...)
	ready := filepath.Join(namespaceScratch(t, ""), "ready")
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	s.git = standInGit(t, "trap '' TERM\n"+leaveFiles(ready)+waitForever)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := startPass(t, s, ctx, false, nil)
	awaitFile(t, ready)
	cancel()
	ended := time.Now()
	returned := p.wait(t)
	if limit := procgroup.StopGrace + procgroup.WaitDelay + gitPackEndBound; returned.Sub(ended) > limit {
		t.Fatalf("the pass returned %s after the container's end, past the %s its stop and its cleanup may take; the log:\n%s", returned.Sub(ended), limit, log.String())
	}
	requireLine(t, log, fmt.Sprintf("launcher: the pack of the refs under refs/jj of the clone %q was stopped at the container's end (SIGTERM, then SIGKILL after %s), which ended it with %q",
		s.ws.Clone, procgroup.StopGrace, "signal: killed"))
	for _, path := range c.leftFiles() {
		requireRemoved(t, log, path)
	}
}

func TestAMicroVMLaunchersPackEndsEveryProcessItsGitStarted(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Fatalf("this case's stand-in starts a process in a session of its own with setsid, which the worker image and CI both install: %v", err)
	}
	t.Run("the real git packs the loose refs", func(t *testing.T) {
		t.Parallel()
		if !inMicroVMStage(t) {
			return
		}
		c := newPackClone(t)
		c.writeRefs(keepRefs("k", 10)...)
		before := c.listing()
		log := &lockedBuffer{}
		s := c.sweep(log, "/proc")
		s.microVM = true
		s.pass(context.Background(), true)
		c.requireLoose(log, 0)
		c.requireListing(log, before)
		requireLineStarting(t, log, packedLine(s, 10, 0))
	})
	t.Run("the sweep ends what git started, and git reads no covered file", func(t *testing.T) {
		t.Parallel()
		requireNamespaceParents(t)
		if !inMicroVMStage(t) {
			return
		}
		c := newPackClone(t)
		markers := writePackMarkers(t, c)
		report := filepath.Join(namespaceScratch(t, ""), "report")
		before := make([]map[string]fixturegit.Entry, len(markers))
		var probe strings.Builder
		for i, marker := range markers {
			dir := filepath.Dir(marker.path)
			before[i] = fixturegit.Snapshot(t, dir)
			fmt.Fprintf(&probe, "if out=$(cat %s 2>&1); then echo \"read-%s-ok: $out\"; else echo \"read-%s-missing: $out\"; fi >> %s\n",
				shellprefix.Literal(marker.path), marker.name, marker.name, shellprefix.Literal(report))
			fmt.Fprintf(&probe, "if printf 'planted\\n' > %s 2>/dev/null; then echo \"wrote-%s\" >> %s; fi\n",
				shellprefix.Literal(filepath.Join(dir, "planted")), marker.name, shellprefix.Literal(report))
		}
		c.writeRefs(keepRefs("l", 64)...)
		log := &lockedBuffer{}
		s := c.sweep(log, "/proc")
		s.microVM = true
		self, started := stopMicroVMStandIn(t, s, probe.String())
		reported, err := os.ReadFile(report)
		if err != nil {
			t.Fatalf("the stand-in wrote no report (%v), so this row tried no marker; the log:\n%s", err, log.String())
		}
		for i, marker := range markers {
			if !strings.Contains(string(reported), "read-"+marker.name+"-missing: ") {
				t.Errorf("the stand-in over %s (%s) did not report finding nothing there; its report:\n%s", marker.name, marker.path, reported)
			}
			for _, forbidden := range []string{"read-" + marker.name + "-ok", "wrote-" + marker.name, marker.line} {
				if strings.Contains(string(reported), forbidden) {
					t.Errorf("the stand-in's report holds %q for %s; its report:\n%s", forbidden, marker.path, reported)
				}
			}
			fixturegit.RequireUnchanged(t, "the stand-in over "+marker.name, filepath.Dir(marker.path), before[i])
		}
		requireLine(t, log, stoppedLine(s, gitPackBound, "signal: killed"))
		for _, file := range []string{self, started} {
			pid := standInPid(t, log, file)
			if state, _, _, ok := statStateParentAndGroup("/proc", pid); ok && !exitedState(state) {
				t.Errorf("the process %d of the pack's stand-in git (%s) is still %s after the pass returned, want it ended by the launcher's sweep of the init's user namespace; the log:\n%s",
					pid, filepath.Base(file), state, log.String())
			}
		}
		for _, path := range c.leftFiles() {
			requireRemoved(t, log, path)
		}
	})
	t.Run("with the sweep turned off, git's process outlives the init", func(t *testing.T) {
		t.Parallel()
		if !inMicroVMStage(t) {
			return
		}
		c := newPackClone(t)
		c.writeRefs(keepRefs("l", 64)...)
		log := &lockedBuffer{}
		s := c.sweep(log, "/proc")
		s.microVM = true
		s.sweepNamespace = func(*os.File) error { return nil }
		self, started := stopMicroVMStandIn(t, s, "")
		selfPid, startedPid := standInPid(t, log, self), standInPid(t, log, started)
		t.Cleanup(func() {
			_ = syscall.Kill(selfPid, syscall.SIGKILL)
			_ = syscall.Kill(startedPid, syscall.SIGKILL)
		})
		if state, _, _, ok := statStateParentAndGroup("/proc", startedPid); !ok || exitedState(state) {
			t.Fatalf("the process %d the pack's stand-in git started is %q (in /proc: %v) after the pass returned with the sweep of the init's user namespace turned off, want it still running, so that the other row's end of it is that sweep's; the log:\n%s",
				startedPid, state, ok, log.String())
		}
	})
}

func stopMicroVMStandIn(t *testing.T, s *gitLockSweep, probe string) (self, started string) {
	t.Helper()
	dir := namespaceScratch(t, "")
	self, started = filepath.Join(dir, "self"), filepath.Join(dir, "started")
	ready := filepath.Join(dir, "ready")
	s.git = standInGit(t, "trap '' TERM\nprintf '%s\\n' \"$$\" > "+shellprefix.Literal(self)+"\n"+probe+
		"setsid sleep 300 </dev/null >/dev/null 2>&1 &\nprintf '%s\\n' \"$!\" > "+shellprefix.Literal(started)+"\n"+
		"exec 3>> .git/packed-refs.new\n"+leaveFiles(ready)+waitForever)
	bound := newStandInBound()
	s.expire = bound.expire
	p := startPass(t, s, context.Background(), false, bound)
	awaitFile(t, ready)
	bound.end()
	p.wait(t)
	return self, started
}

func standInPid(t *testing.T, log *lockedBuffer, file string) int {
	t.Helper()
	body, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("the stand-in wrote no pid to %s (%v); the log:\n%s", file, err, log.String())
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(body)))
	if err != nil {
		t.Fatalf("the stand-in wrote %q to %s, want a pid: %v", body, file, err)
	}
	return pid
}

func TestRefPackThatCouldNotStartCountsAsFailed(t *testing.T) {
	t.Parallel()
	t.Run("the first pass's bound spent before the pack", func(t *testing.T) {
		t.Parallel()
		c := newPackClone(t)
		c.writeRefs(keepRefs("k", 10)...)
		git, started := recordingGit(t)
		log := &lockedBuffer{}
		s := c.sweep(log, procRoot(t, os.Getpid()))
		s.interval, s.firstBound, s.git = time.Hour, 0, git
		ctx, cancel := context.WithCancel(context.Background())
		done := s.serve(ctx)
		t.Cleanup(func() { cancel(); testwait.Receive(t, "the sweep's ticker to return", done) })
		requireNoStart(t, started, log)
		requireLine(t, log, fmt.Sprintf("launcher: the pack of the refs under refs/jj of the clone %q did not start: %q", s.ws.Clone, "the first pass's bound of 0s ended before it"))
		s.mu.Lock()
		failed := s.packFailed
		s.git = "git"
		s.mu.Unlock()
		if !failed {
			t.Fatalf("a pack that did not start left packFailed clear; the log:\n%s", log.String())
		}
		s.pass(ctx, false)
		c.requireLoose(log, 0)
		requireLineStarting(t, log, packedLine(s, 10, 0))
	})
	t.Run("a git that cannot be started", func(t *testing.T) {
		t.Parallel()
		c := newPackClone(t)
		c.writeRefs(keepRefs("k", 10)...)
		log := &lockedBuffer{}
		s := c.sweep(log, procRoot(t, os.Getpid()))
		s.git = filepath.Join(t.TempDir(), "no-git")
		s.pass(context.Background(), true)
		requireLineStarting(t, log, fmt.Sprintf("launcher: the pack of the refs under refs/jj of the clone %q did not start: ", s.ws.Clone))
		if !s.packFailed {
			t.Fatalf("a pack that did not start left packFailed clear; the log:\n%s", log.String())
		}
		c.requireLoose(log, 10)
	})
}

func TestRefPackKeepsARefNamedPackedRefsNew(t *testing.T) {
	t.Parallel()
	c := newPackClone(t)
	c.writeRefs("refs/heads/packed-refs.new")
	ref := filepath.Join(c.gitDir, "refs", "heads", "packed-refs.new")
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	locks, _, err := workspace.GitLocksOf(s.ws)
	if err != nil {
		t.Fatal(err)
	}
	for _, lock := range locks {
		if lock == ref {
			t.Fatalf("GitLocksOf answered the ref %s as a lock", ref)
		}
	}
	s.pass(context.Background(), true)
	s.pass(context.Background(), false)
	if swept(ref) || strings.Contains(log.String(), strconv.Quote(ref)) {
		t.Fatalf("a pass took the ref %s for a lock; the log:\n%s", ref, log.String())
	}
	if refs := c.run.Run(c.clone, "git", "for-each-ref", "--format=%(refname)", "refs/heads/packed-refs.new"); refs != "refs/heads/packed-refs.new" {
		t.Fatalf("for-each-ref of the ref = %q", refs)
	}
}

func TestRefPackNoPackWhereTheLayoutGuardRefuses(t *testing.T) {
	t.Parallel()
	for _, first := range []bool{true, false} {
		name := map[bool]string{true: "a first pass", false: "a clock pass"}[first]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newPackClone(t)
			c.writeRefs(keepRefs("k", 30)...)
			git, started := recordingGit(t)
			log := &lockedBuffer{}
			s := c.sweep(log, procRoot(t, os.Getpid()))
			s.git = git
			moved := c.gitDir + "-moved"
			if err := os.Rename(c.gitDir, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(moved, c.gitDir); err != nil {
				t.Fatal(err)
			}
			s.pass(context.Background(), first)
			requireNoStart(t, started, log)
			if !strings.Contains(log.String(), c.gitDir+" is a symlink") {
				t.Fatalf("the pass over a symlinked .git wrote no refusal naming it:\n%s", log.String())
			}
			if s.packFailed != first {
				t.Fatalf("after a refused %s packFailed = %v, want %v", name, s.packFailed, first)
			}
			if !first {
				return
			}
			if err := os.Remove(c.gitDir); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(moved, c.gitDir); err != nil {
				t.Fatal(err)
			}
			s.git = "git"
			s.pass(context.Background(), false)
			c.requireLoose(log, 0)
			requireLineStarting(t, log, packedLine(s, 30, 0))
		})
	}
}

func TestRefPackCountFollowsNoLink(t *testing.T) {
	t.Parallel()
	logs := map[int]string{}
	for _, n := range []int{gitPackThreshold - 1, gitPackThreshold} {
		t.Run(fmt.Sprintf("%d keep refs through the link", n), func(t *testing.T) {
			c := newPackClone(t)
			git, started := recordingGit(t)
			log := &lockedBuffer{}
			s := c.sweep(log, procRoot(t, os.Getpid()))
			s.git = git
			refs := filepath.Join(c.gitDir, "refs")
			outside := filepath.Join(namespaceScratch(t, ""), "refs")
			c.writeRefs(keepRefs("k", n)...)
			if err := os.Rename(refs, outside); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, refs); err != nil {
				t.Fatal(err)
			}
			c.requireLoose(log, n)
			before := fixturegit.Snapshot(t, outside)
			s.pass(context.Background(), false)
			logs[n] = strings.ReplaceAll(log.String(), s.ws.Clone, "<clone>")
			requireNoStart(t, started, log)
			fixturegit.RequireUnchanged(t, "a clock pass over a clone whose .git/refs links to it", outside, before)
			if !lineHolding(log, fmt.Sprintf("launcher: the pack of the refs under refs/jj of the clone %q did not start: ", s.ws.Clone), refs+" is a symlink") {
				t.Fatalf("a clock pass over a symlinked .git/refs, %d keep refs through it, wrote no line saying the pack did not start, naming %s:\n%s", n, refs, log.String())
			}
			if !s.packFailed {
				t.Fatalf("a clock pass whose guard refused the pack left packFailed clear; the log:\n%s", log.String())
			}
		})
	}
	if short, at := logs[gitPackThreshold-1], logs[gitPackThreshold]; short != at {
		t.Fatalf("what a clock pass over a symlinked .git/refs wrote depends on what the link's target holds:\n%d keep refs there:\n%s\n%d keep refs there:\n%s", gitPackThreshold-1, short, gitPackThreshold, at)
	}
}

func TestRefPackGuardFollowsNoLink(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"objects", "objects/info"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			logs := map[bool]string{}
			for _, there := range []bool{false, true} {
				target := map[bool]string{false: "a missing path", true: "a regular file"}[there]
				t.Run("a link to "+target, func(t *testing.T) {
					c := newPackClone(t)
					git, started := recordingGit(t)
					log := &lockedBuffer{}
					s := c.sweep(log, procRoot(t, os.Getpid()))
					s.git = git
					link := filepath.Join(c.gitDir, filepath.FromSlash(name))
					scratch := namespaceScratch(t, "")
					if err := os.Rename(link, filepath.Join(scratch, "moved")); err != nil && !errors.Is(err, fs.ErrNotExist) {
						t.Fatal(err)
					}
					outside, content := filepath.Join(scratch, "outside"), "a file outside the clone\n"
					if there {
						if err := os.WriteFile(outside, []byte(content), 0o644); err != nil {
							t.Fatal(err)
						}
					}
					if err := os.Symlink(outside, link); err != nil {
						t.Fatal(err)
					}
					s.pass(context.Background(), false)
					logs[there] = strings.ReplaceAll(log.String(), s.ws.Clone, "<clone>")
					requireNoStart(t, started, log)
					info, err := os.Lstat(outside)
					if there {
						body, read := os.ReadFile(outside)
						if err != nil || !info.Mode().IsRegular() || read != nil || string(body) != content {
							t.Fatalf("a clock pass over a clone whose .git/%s links to the file %s left it as %v (%v), holding %q (%v), want a regular file holding %q; the log:\n%s", name, outside, info, err, body, read, content, log.String())
						}
					} else if !errors.Is(err, fs.ErrNotExist) {
						t.Fatalf("a clock pass over a clone whose .git/%s links to the missing path %s left it there as %v (%v); the log:\n%s", name, outside, info, err, log.String())
					}
					if !lineHolding(log, fmt.Sprintf("launcher: the pack of the refs under refs/jj of the clone %q did not start: ", s.ws.Clone), link+" is a symlink") {
						t.Fatalf("a clock pass over a symlinked .git/%s, to %s, wrote no line saying the pack did not start, naming %s:\n%s", name, target, link, log.String())
					}
					if !s.packFailed {
						t.Fatalf("a clock pass whose guard refused the pack left packFailed clear; the log:\n%s", log.String())
					}
				})
			}
			if missing, file := logs[false], logs[true]; missing != file {
				t.Fatalf("what a clock pass over a symlinked .git/%s wrote depends on what the link names:\na missing path:\n%s\na regular file:\n%s", name, missing, file)
			}
			for _, row := range []struct {
				kind  string
				plant func(t *testing.T, at string)
			}{
				{"a fifo", func(t *testing.T, at string) {
					if err := syscall.Mkfifo(at, 0o644); err != nil {
						t.Fatal(err)
					}
				}},
				{"a regular file", func(t *testing.T, at string) {
					if err := os.WriteFile(at, []byte("not a directory\n"), 0o644); err != nil {
						t.Fatal(err)
					}
				}},
			} {
				t.Run(row.kind, func(t *testing.T) {
					t.Parallel()
					c := newPackClone(t)
					git, started := recordingGit(t)
					log := &lockedBuffer{}
					s := c.sweep(log, procRoot(t, os.Getpid()))
					s.git = git
					at := filepath.Join(c.gitDir, filepath.FromSlash(name))
					if err := os.RemoveAll(at); err != nil {
						t.Fatal(err)
					}
					if info, err := os.Lstat(filepath.Dir(at)); err != nil || !info.IsDir() {
						t.Fatalf("the parent of .git/%s is %v (%v), want a real directory", name, info, err)
					}
					row.plant(t, at)
					what := "a clock pass over .git/" + name + " that is " + row.kind
					fixturegit.ReturnsWithin(t, at, what, func() { s.pass(context.Background(), false) })
					requireNoStart(t, started, log)
					if !lineHolding(log, fmt.Sprintf("launcher: the pack of the refs under refs/jj of the clone %q did not start: ", s.ws.Clone), at+" is no directory") {
						t.Fatalf("%s wrote no line saying the pack did not start, naming %s as no directory:\n%s", what, at, log.String())
					}
					if !s.packFailed {
						t.Fatalf("a clock pass whose guard refused the pack left packFailed clear; the log:\n%s", log.String())
					}
				})
			}
		})
	}
}

func TestRefPackFollowsNoLink(t *testing.T) {
	t.Parallel()
	tables := fixturegit.ReftableTables(t)
	realGit := fixturegit.CompiledGit(t)
	for _, path := range fixturegit.GitLayout {
		for _, redirect := range path.Redirects() {
			refusal := refusalOf(path, redirect)
			row := fifoRow{path.Name, redirect}
			clocked := refusal != gitRuns || slices.Contains(gitWaits, row) || slices.Contains(versionWaits, row)
			t.Run(path.Label()+", "+redirect.String(), func(t *testing.T) {
				t.Parallel()
				c := newPackClone(t)
				c.writeRefs(keepRefs("k", 64)...)
				c.splitObjects()
				git, started := recordingRealGit(t, realGit)
				log := &lockedBuffer{}
				s := c.sweep(log, procRoot(t, os.Getpid()))
				s.git, s.interval, s.firstBound = git, time.Hour, followBound
				bound := newStandInBound()
				s.expire = bound.expire
				if clocked {
					endAfterStart(t, bound, started, followBound)
				}
				planted := fixturegit.Outside{Objects: c.objects, Tables: tables, Dir: namespaceScratch(t, "")}.Plant(t, c.gitDir, path, redirect)
				before := fixturegit.Snapshot(t, planted.Outside)
				what := "the launcher's first pass over " + path.Label() + " (" + path.Source + "), " + redirect.String() + ","
				var took time.Duration
				waitedFor := what + " to return"
				switch {
				case redirect == fixturegit.PackedRefsLockHeld || redirect == fixturegit.RefLockHeld:
					waitedFor += " (only the row's end stops its git, so a git whose wait for the lock the test's process holds the pack's pins do not end holds it)"
				case !clocked:
					waitedFor += " (only the row's end stops its git, so a git that waits on a fifo at a row neither gitWaits nor versionWaits names holds it)"
				}
				fixturegit.Returns(t, planted.FIFO, waitedFor, bound.end, func() { took = firstPass(s) })
				fixturegit.RequireUnchanged(t, what, planted.Outside, before)
				switch refusal {
				case walkRefuses:
					requireNoStart(t, started, log)
					if !lineHolding(log, planted.Named+" is a symlink") {
						t.Errorf("%s wrote no refusal naming %s:\n%s", what, planted.Named, log.String())
					}
				case packRefuses:
					requireNoStart(t, started, log)
					if !lineHolding(log, "did not start", planted.Named) {
						t.Errorf("%s wrote no line saying the pack did not start, naming %s:\n%s", what, planted.Named, log.String())
					}
				default:
					if body, err := os.ReadFile(started); err != nil || len(body) == 0 {
						t.Errorf("%s started no git (%v); its log:\n%s", what, err, log.String())
					}
					if lineHolding(log, "did not start") {
						t.Errorf("%s wrote that the pack did not start:\n%s", what, log.String())
					}
					waitEnded := stoppedLine(s, followBound, "signal: terminated")
					switch {
					case redirect == fixturegit.PackedRefsLockHeld || redirect == fixturegit.RefLockHeld:
						if !lineHolding(log, "launcher: kept the git lock "+strconv.Quote(planted.Path)+",", "a process of the container holds it open") {
							t.Errorf("%s wrote no line keeping the lock the test's process holds, so git met no lock of it to wait for:\n%s", what, log.String())
						}
					case slices.Contains(gitWaits, row):
						if !lineHolding(log, waitEnded) {
							t.Errorf("%s wrote no line %q: its git did not wait on the fifo %s until the pass's bound stopped it and the SIGTERM ended it; its log:\n%s", what, waitEnded, planted.FIFO, log.String())
						}
					case slices.Contains(versionWaits, row):
						stopped := lineHolding(log, fmt.Sprintf("launcher: the pack of the refs under refs/jj of the clone %q was stopped at its bound of %s ", s.ws.Clone, followBound))
						if stopped && !lineHolding(log, waitEnded) {
							t.Errorf("%s had its git stopped at the pass's bound but wrote no line %q; its log:\n%s", what, waitEnded, log.String())
						}
						t.Logf("%s had its git wait on the fifo %s until the pass's bound of %s stopped it: %t, which depends on git's version; the pass took %s", what, planted.FIFO, followBound, stopped, took)
					}
				}
			})
		}
	}
}

const followBound = 6 * time.Second

func endAfterStart(t *testing.T, b *standInBound, started string, after time.Duration) {
	t.Helper()
	t.Cleanup(b.end)
	go func() {
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			if body, err := os.ReadFile(started); err == nil && len(body) > 0 {
				break
			}
			select {
			case <-b.ended:
				return
			case <-tick.C:
			}
		}
		select {
		case <-b.ended:
		case <-time.After(after):
			b.end()
		}
	}()
}

type fifoRow struct {
	name     string
	redirect fixturegit.Redirect
}

var gitWaits = []fifoRow{
	{"objects/[0-9a-f][0-9a-f]/[0-9a-f]{38}", fixturegit.FIFOInPlace},
	{"objects/pack/pack-[0-9a-f]{40}.idx", fixturegit.FIFOInPlace},
	{"objects/pack/multi-pack-index", fixturegit.FIFOInPlace},
	{"config.worktree", fixturegit.FIFOInPlace},
	{"config", fixturegit.IncludeFIFO},
	{"objects/info/alternates", fixturegit.AlternateAlternatesFIFO},
}

var versionWaits = []fifoRow{
	{"shallow", fixturegit.FIFOInPlace},
	{"info/grafts", fixturegit.FIFOInPlace},
	{"objects/info/alternates", fixturegit.AlternateMultiPackIndexFIFO},
}

func firstPass(s *gitLockSweep) time.Duration {
	ctx, cancel := context.WithCancel(context.Background())
	began := time.Now()
	done := s.serve(ctx)
	took := time.Since(began)
	cancel()
	<-done
	return took
}

type passRefusal int

const (
	gitRuns passRefusal = iota
	walkRefuses
	packRefuses
)

func refusalOf(path fixturegit.GitPath, redirect fixturegit.Redirect) passRefusal {
	inPlace := redirect == fixturegit.LinkToFile || redirect == fixturegit.FIFOInPlace
	switch {
	case redirect == fixturegit.LinkToDirectory && slices.Contains([]string{".", "worktrees"}, path.Name):
		return walkRefuses
	case redirect == fixturegit.LinkToDirectory && slices.Contains([]string{"refs", "refs/jj", "refs/jj/keep", "objects", "objects/info"}, path.Name),
		inPlace && slices.Contains([]string{"HEAD", "config", "packed-refs", "objects/info/alternates", "refs/jj/keep/" + workspace.PackKeepFile}, path.Name),
		path.Name == "commondir",
		redirect == fixturegit.LinkToFile && path.Name == "refs/jj/keep/k0",
		redirect == fixturegit.RefTableConfig:
		return packRefuses
	}
	return gitRuns
}

func recordingRealGit(t *testing.T, git string) (string, string) {
	t.Helper()
	started := filepath.Join(namespaceScratch(t, ""), "started")
	return standInGit(t, "printf '%s\\n' \"$*\" >> "+shellprefix.Literal(started)+"\nexec "+shellprefix.Literal(git)+" \"$@\"\n"), started
}

func lineHolding(log *lockedBuffer, words ...string) bool {
	for _, line := range strings.Split(log.String(), "\n") {
		if !slices.ContainsFunc(words, func(word string) bool { return !strings.Contains(line, word) }) {
			return true
		}
	}
	return false
}

func TestRefPackKeepsRefsJJKeepWithItsDotFile(t *testing.T) {
	t.Parallel()
	c := newPackClone(t)
	c.writeRefs(keepRefs("k", 10)...)
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	s.pass(context.Background(), true)
	c.requireLoose(log, 0)
	requireLineStarting(t, log, packedLine(s, 10, 0))
	keep := filepath.Join(c.gitDir, "refs", "jj", "keep")
	for _, dir := range []string{filepath.Dir(keep), keep} {
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
			t.Fatalf("after the pack %s is no directory (%v); the log:\n%s", dir, err, log.String())
		}
	}
	if info, err := os.Lstat(filepath.Join(keep, workspace.PackKeepFile)); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("after the pack refs/jj/keep holds no regular %s (%v); the log:\n%s", workspace.PackKeepFile, err, log.String())
	}
	if out, err := c.run.Try(c.dir, "jj", "new", "--color=never"); err != nil {
		t.Fatalf("jj new right after the pack: %v\n%s", err, out)
	}
	if said, err := c.run.Try(c.clone, "git", "for-each-ref", "refs/jj"); err != nil || strings.Contains(said, "warning") || strings.Contains(said, workspace.PackKeepFile) {
		t.Fatalf("git for-each-ref refs/jj beside the dot-file answered %v:\n%s", err, said)
	}
}

func TestRefPackWritesAnUnchangedCountOnce(t *testing.T) {
	t.Parallel()
	c := newPackClone(t)
	keep := filepath.Join(c.gitDir, "refs", "jj", "keep")
	if err := os.MkdirAll(keep, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range 64 {
		if err := os.WriteFile(filepath.Join(keep, "broken"+strconv.Itoa(i)), []byte(fmt.Sprintf("%040x\n", i+1)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	s.pass(context.Background(), false)
	s.pass(context.Background(), false)
	unchanged := fmt.Sprintf("launcher: the pack of the refs under refs/jj of the clone %q exited 0 and left the count as it was: 64 loose before, 64 after, in ", s.ws.Clone)
	if count := countLinesStarting(log, unchanged); count != 1 {
		t.Fatalf("two packs that left the count wrote %d lines beginning %q, want 1; the log:\n%s", count, unchanged, log.String())
	}
	if s.packFailed {
		t.Fatalf("a pack that exited 0 left packFailed set; the log:\n%s", log.String())
	}
	c.requireLoose(log, 64)
}

func TestRefPackNotByALauncherThatIsNotTheFirstProcess(t *testing.T) {
	t.Parallel()
	c := newPackClone(t)
	c.writeRefs(keepRefs("k", 300)...)
	useLauncherWorkDir(t, c.dir)
	useContainerInit(t, false)
	shortGitLockClock(t, 20*time.Millisecond, time.Millisecond)
	f := newFleet(t, 2*time.Second, "tester")
	requireLine(t, f.stderr, fmt.Sprintf("launcher: git lock sweep: off reason=the launcher is pid %d, not the container's first process, so it cannot see every process that may hold a lock", os.Getpid()))
	if err := f.stop(); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("the launcher answered %v at its end; its log:\n%s", err, f.stderr.String())
	}
	c.requireLoose(f.stderr, 300)
	if strings.Contains(f.stderr.String(), "refs under refs/jj") {
		t.Fatalf("a launcher that is not the container's first process packed; its log:\n%s", f.stderr.String())
	}
}

func TestRefPackRunsBeforeTheFirstRoleStarts(t *testing.T) {
	t.Parallel()
	c := newPackClone(t)
	c.writeRefs(keepRefs("k", 300)...)
	useLauncherWorkDir(t, c.dir)
	useSweepingLauncher(t)
	f := newFleet(t, 2*time.Second, "tester")
	c.requireLoose(f.stderr, 0)
	requireLineStarting(t, f.stderr, fmt.Sprintf("launcher: packed the refs under refs/jj of the clone %q: 300 loose before, 0 after, in ", c.clone))
}

func TestRefPackAtTheFirstRoleStartWhereTheDirectoryIsNoWorkspace(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	c := newPackClone(t)
	c.writeRefs(keepRefs("k", 300)...)
	useLauncherWorkDir(t, t.TempDir())
	useSweepingLauncher(t)
	f := newFleet(t, 5*time.Second, "tester")
	c.requireLoose(f.stderr, 300)
	if got := f.role("tester").start(roleStart(1, c.dir, nil)); !got.OK {
		t.Fatalf("the start answered %#v; the launcher's log:\n%s", got, f.stderr.String())
	}
	c.requireLoose(f.stderr, 0)
	requireLineStarting(t, f.stderr, fmt.Sprintf("launcher: packed the refs under refs/jj of the clone %q: 300 loose before, 0 after, in ", c.clone))
}

func TestRefPackReadsNoFileOfARole(t *testing.T) {
	t.Parallel()
	realGit := fixturegit.CompiledGit(t)
	template := newPackClone(t)
	template.writeRefs(keepRefs("k", 64)...)
	template.splitObjects()
	for markerIndex, markerName := range []string{"roles", "reviews"} {
		for _, path := range fixturegit.GitLayout {
			redirect, target := fixturegit.LinkToFile, func(marker string) string { return marker }
			if path.Dir {
				redirect, target = fixturegit.LinkToDirectory, filepath.Dir
			}
			refusal := refusalOf(path, redirect)
			if strings.HasPrefix(path.Name, "refs/jj/") {
				refusal = packRefuses
			}
			t.Run(markerName+"/"+path.Label(), func(t *testing.T) {
				t.Parallel()
				c, markers := template.markedCopy(t)
				marker := markers[markerIndex]
				before := fixturegit.Snapshot(t, filepath.Dir(marker.path))
				git, started, said := recordingSaidGit(t, realGit)
				log := &lockedBuffer{}
				s := c.sweep(log, procRoot(t, os.Getpid()))
				s.git = git
				bound := newStandInBound()
				s.expire = bound.expire
				at := path.In(c.gitDir, c.objects)
				if err := os.RemoveAll(at); err != nil {
					t.Fatal(err)
				}
				mkdirFixture(t, filepath.Dir(at))
				if err := os.Symlink(target(marker.path), at); err != nil {
					t.Fatal(err)
				}
				path.Configure(t, c.gitDir)
				what := "the sweep's clock pass over a link at " + path.Label() + " (" + path.Source + ") to the " + marker.name + " " + map[bool]string{true: "directory", false: "file"}[path.Dir]
				fixturegit.Returns(t, at, what+" to return", bound.end, func() { s.pass(context.Background(), false) })
				if strings.Contains(log.String(), marker.line) {
					t.Errorf("%s wrote the line of %s into the launcher's log:\n%s", what, marker.path, log.String())
				}
				output, err := os.ReadFile(said)
				switch {
				case errors.Is(err, fs.ErrNotExist) && refusal != gitRuns:
				case err != nil:
					t.Errorf("%s left no output of the pack's git (%v); the log:\n%s", what, err, log.String())
				case strings.Contains(string(output), marker.line):
					t.Errorf("%s had git print the line of %s:\n%s", what, marker.path, output)
				}
				fixturegit.RequireUnchanged(t, what, filepath.Dir(marker.path), before)
				if refusal != gitRuns {
					return
				}
				if body, err := os.ReadFile(started); err != nil || len(body) == 0 {
					t.Errorf("%s started no git (%v); its log:\n%s", what, err, log.String())
				}
				if !lineHolding(log, fmt.Sprintf("launcher: the pack of the refs under refs/jj of the clone %q exited ", s.ws.Clone)) {
					t.Errorf("%s wrote no line of a pack that exited; its log:\n%s", what, log.String())
				}
			})
		}
	}
	t.Run("a git that reads and writes each covered marker itself", func(t *testing.T) {
		t.Parallel()
		c, markers := template.markedCopy(t)
		before := make([]map[string]fixturegit.Entry, len(markers))
		var script strings.Builder
		script.WriteString("echo \"uid=$(id -u)\"\n")
		script.WriteString("while read -r key value; do [ \"$key\" = 'CapEff:' ] && echo \"cap=$value\"; done < /proc/self/status\n")
		for i, marker := range markers {
			dir := filepath.Dir(marker.path)
			before[i] = fixturegit.Snapshot(t, dir)
			planted := filepath.Join(dir, "planted")
			fmt.Fprintf(&script, "if out=$(cat %s 2>&1); then echo \"read-%s-ok: $out\"; else echo \"read-%s-missing: $out\"; fi\n", shellprefix.Literal(marker.path), marker.name, marker.name)
			fmt.Fprintf(&script, "if printf 'planted\\n' > %s 2>/dev/null; then echo \"wrote-%s\"; fi\n", shellprefix.Literal(planted), marker.name)
			fmt.Fprintf(&script, "if umount %s 2>/dev/null; then echo \"unmounted-%s\"; cat %s 2>&1; fi\n", shellprefix.Literal(marker.root), marker.name, shellprefix.Literal(marker.path))
		}
		script.WriteString("exit 3\n")
		log := &lockedBuffer{}
		s := c.sweep(log, procRoot(t, os.Getpid()))
		s.git = standInGit(t, script.String())
		bound := newStandInBound()
		s.expire = bound.expire
		fixturegit.Returns(t, "", "the sweep's clock pass with a git that reads and writes each covered marker itself to return", bound.end, func() { s.pass(context.Background(), false) })
		exitLine := fmt.Sprintf("launcher: the pack of the refs under refs/jj of the clone %q exited 3: ", s.ws.Clone)
		if !lineHolding(log, exitLine, fmt.Sprintf("uid=%d", roleUID), "cap=0000000000000000") {
			t.Errorf("the stand-in did not exit 3 as uid %d with no effective capability; the log:\n%s", roleUID, log.String())
		}
		for i, marker := range markers {
			if !lineHolding(log, exitLine, "read-"+marker.name+"-missing: ") {
				t.Errorf("the stand-in over %s (%s) did not report finding nothing there; the log:\n%s", marker.name, marker.path, log.String())
			}
			if strings.Contains(log.String(), marker.line) {
				t.Errorf("the stand-in read %s (%s), and the launcher's log holds its line:\n%s", marker.name, marker.path, log.String())
			}
			for _, forbidden := range []string{"wrote-" + marker.name, "unmounted-" + marker.name} {
				if strings.Contains(log.String(), forbidden) {
					t.Errorf("the stand-in reported %s for %s; the log:\n%s", forbidden, marker.path, log.String())
				}
			}
			fixturegit.RequireUnchanged(t, "the stand-in over "+marker.name, filepath.Dir(marker.path), before[i])
		}
	})
}

type packMarker struct {
	name string
	root string
	path string
	line string
}

// markedCopy gives a row its own copy of the clone c, with the packed-refs.new that fails every pack
// and the markers. Building the clone takes about 18 git and jj commands, which over this test's
// rows fill its shard's time, so each row copies one clone that the test built once. The copy's
// pointers name the copy, in the form newLockCloneUnder writes; a relative .jj/repo already does.
func (c *packClone) markedCopy(t *testing.T) (*packClone, []packMarker) {
	t.Helper()
	root := namespaceScratch(t, "")
	rebased := func(path string) string {
		relative, err := filepath.Rel(c.root, path)
		if err != nil || !filepath.IsLocal(relative) {
			t.Fatalf("%s is not under the clone's root %s (%v)", path, c.root, err)
		}
		return filepath.Join(root, relative)
	}
	copied := &lockClone{t: t, root: root, dir: rebased(c.dir), clone: rebased(c.clone), gitDir: rebased(c.gitDir), worktree: rebased(c.worktree), repo: rebased(c.repo)}
	fixturegit.CopyTree(t, c.clone, copied.clone)
	fixturegit.CopyTree(t, c.dir, copied.dir)
	copied.write(filepath.Join(copied.dir, ".git"), "gitdir: "+copied.worktree+"\n")
	copied.write(filepath.Join(copied.worktree, "gitdir"), filepath.Join(copied.dir, ".git")+"\n")
	repoPointer := filepath.Join(copied.dir, ".jj", "repo")
	repo, err := os.ReadFile(repoPointer)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.IsAbs(strings.TrimSpace(string(repo))) {
		copied.write(repoPointer, copied.repo+"\n")
	}
	run := c.run
	run.TB = t
	p := &packClone{
		jjClone: &jjClone{lockClone: copied, run: run},
		commit:  c.commit, cover: coverUnder(t, filepath.Join(root, "cover")), objects: c.objects,
	}
	p.lock("packed-refs.new", "", 0)
	return p, writePackMarkers(t, p)
}

func writePackMarkers(t *testing.T, c *packClone) []packMarker {
	t.Helper()
	reviews, err := workspace.ReviewRootOf(c.dir)
	if err != nil {
		t.Fatal(err)
	}
	unique := strconv.FormatInt(time.Now().UnixNano(), 36)
	markers := []packMarker{
		{
			name: "roles",
			root: c.cover.RolesDir,
			path: filepath.Join(c.cover.RolesDir, "reviewer", RolePrivateDir, "marker"),
			line: "a line of a role's own file, " + unique,
		},
		{
			name: "reviews",
			root: reviews,
			path: filepath.Join(reviews, lockCloneOwner, lockCloneRepo, lockCloneIssue, ".git", "marker"),
			line: "a line of a reviewer's clone, " + unique,
		},
	}
	for _, marker := range markers {
		mkdirFixture(t, filepath.Dir(marker.path))
		if err := os.WriteFile(marker.path, []byte(marker.line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if body, err := os.ReadFile(marker.path); err != nil || string(body) != marker.line+"\n" {
			t.Fatalf("the %s marker %s reads %q (%v), want its line", marker.name, marker.path, body, err)
		}
	}
	return markers
}

func recordingSaidGit(t *testing.T, git string) (string, string, string) {
	t.Helper()
	scratch := namespaceScratch(t, "")
	started, said := filepath.Join(scratch, "started"), filepath.Join(scratch, "said")
	return standInGit(t, "printf '%s\\n' \"$*\" >> "+shellprefix.Literal(started)+"\n"+
		shellprefix.Literal(git)+" \"$@\" > "+shellprefix.Literal(said)+" 2>&1\ncode=$?\ncat "+shellprefix.Literal(said)+"\nexit \"$code\"\n"), started, said
}
