//go:build linux

package launcher

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

const volumeTrimDeleteEnv = "LEGION_LAUNCHER_VOLUME_TRIM_DELETE"

func init() {
	helperChildVariables = append(helperChildVariables, volumeTrimDeleteEnv, volumeTrimOwnHoldEnv)
}

func inProcessRemovals(RoleCover, []*sweepDir) (entryRemover, error) {
	return inProcessRemover{}, nil
}

type inProcessRemover struct{}

func (inProcessRemover) removeAll(dir *sweepDir, name string) error {
	return removeEntryAt(dir.handle.file, name, make([]byte, volumeRemovalNamesBytes))
}

func (inProcessRemover) process() int { return os.Getpid() }

func (inProcessRemover) close() {}

type trimDeleteHelperPlan struct {
	Cover      RoleCover `json:"cover"`
	MicroVM    bool      `json:"microVM,omitempty"`
	SystemRoot string    `json:"systemRoot"`
	Follows    bool      `json:"follows,omitempty"`
	SaysProc   bool      `json:"saysProc,omitempty"`
}

func useContainedDeleter(t *testing.T) trimDeleteLauncher {
	t.Helper()
	return launchTestDeleter(t, trimDeleteHelperPlan{})
}

func useFollowingContainedDeleter(t *testing.T) trimDeleteLauncher {
	t.Helper()
	return launchTestDeleter(t, trimDeleteHelperPlan{Follows: true})
}

func launchTestDeleter(t *testing.T, plan trimDeleteHelperPlan) trimDeleteLauncher {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return launchTestDeleterFrom(t, self, plan)
}

// launchTestDeleterFrom starts the test's deleter from self: a stage that mounts over the test
// binary's own path gives stageSelf.
func launchTestDeleterFrom(t *testing.T, self string, plan trimDeleteHelperPlan) trimDeleteLauncher {
	t.Helper()
	return func(cover RoleCover, microVM bool) ([]string, []string, error) {
		each := plan
		each.Cover, each.MicroVM, each.SystemRoot = cover, microVM, cover.systemRoot
		body, err := json.Marshal(each)
		if err != nil {
			return nil, nil, err
		}
		return append([]string{self}, reentry(t, "TestVolumeTrimDeleteHelper")...),
			[]string{volumeTrimDeleteEnv + "=" + string(body)}, nil
	}
}

func followingRemoval(dir *os.File, name string, _ []byte) error {
	return followingRemovalAt(int(dir.Fd()), name)
}

const followingRemovalBatch = 1024

func followingRemovalAt(parent int, name string) error {
	unlinked := unlinkRetrying(parent, name, 0)
	if unlinked == nil || unlinked == unix.ENOENT {
		return nil
	}
	if unlinked != unix.EISDIR && unlinked != unix.EPERM && unlinked != unix.EACCES {
		return &os.PathError{Op: "unlinkat", Path: name, Err: unlinked}
	}
	var failed error
	lc4Seen := false
	for {
		fd, err := openRetrying(func() (int, error) {
			return unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		})
		if err == unix.ENOENT {
			return nil
		}
		if err == unix.ENOTDIR {
			return &os.PathError{Op: "unlinkat", Path: name, Err: unlinked}
		}
		if err != nil {
			failed = &os.PathError{Op: "openat", Path: name, Err: err}
			break
		}
		held := os.NewFile(uintptr(fd), name)
		read := 0
		for {
			names, err := held.Readdirnames(followingRemovalBatch)
			if err != nil && err != io.EOF {
				_ = held.Close()
				if errors.Is(err, unix.ENOENT) {
					return nil
				}
				return &os.PathError{Op: "readdirnames", Path: name, Err: err}
			}
			read = len(names)
			unremoved := 0
			lc4 := name == "sub" && !lc4Seen
			var lc4A, lc4B int64
			for lc4At, child := range names {
				if lc4 && lc4At == 0 {
					lc4A = lc4Mono()
				}
				lc4Err := followingRemovalAt(fd, child)
				if lc4 && lc4At == 0 {
					lc4B = lc4Mono()
				}
				if err := lc4Err; err != nil {
					var each *os.PathError
					if errors.As(err, &each) {
						each.Path = name + "/" + each.Path
					}
					unremoved++
					if failed == nil {
						failed = err
					}
				}
			}
			if lc4 {
				lc4Seen = true
				lc4Del(parent, lc4A, lc4B, lc4Mono(), len(names))
			}
			if unremoved != followingRemovalBatch {
				break
			}
		}
		_ = held.Close()
		if read < followingRemovalBatch {
			break
		}
	}
	removed := unlinkRetrying(parent, name, unix.AT_REMOVEDIR)
	if removed == nil || removed == unix.ENOENT {
		return nil
	}
	if failed != nil {
		return failed
	}
	return &os.PathError{Op: "unlinkat", Path: name, Err: removed}
}

func useRoleSystemRoot(t *testing.T, cover *RoleCover, root string) {
	t.Helper()
	cover.systemRoot = root
	for _, path := range cover.requiredUnder(root) {
		mkdirFixture(t, path)
	}
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestVolumeTrimDeleteHelper(t *testing.T) {
	body := os.Getenv(volumeTrimDeleteEnv)
	if body == "" {
		return
	}
	var plan trimDeleteHelperPlan
	if err := json.Unmarshal([]byte(body), &plan); err != nil {
		fmt.Fprintln(os.Stderr, "volume-trim-delete: what this deleter was given:", err)
		os.Exit(2)
	}
	plan.Cover.systemRoot = plan.SystemRoot
	if plan.Follows {
		removeListedEntry = followingRemoval
	}
	if err := VolumeTrimDelete(plan.Cover, plan.MicroVM, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "volume-trim-delete:", err)
		os.Exit(2)
	}
	if plan.SaysProc {
		fmt.Fprintln(os.Stderr, procSaid("/proc"))
	}
	exitHelper(t)
}

func procSaid(path string) string {
	kind := "unreadable"
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err == nil {
		switch stat.Type {
		case unix.TMPFS_MAGIC:
			kind = "tmpfs"
		case unix.PROC_SUPER_MAGIC:
			kind = "proc"
		default:
			kind = fmt.Sprintf("%#x", stat.Type)
		}
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return fmt.Sprintf("proc=%s entries=unreadable: %v", kind, err)
	}
	return fmt.Sprintf("proc=%s entries=%d", kind, len(entries))
}

type baitFile struct {
	path    string
	content string
}

func plantBait(t *testing.T, dir string, at time.Time, paths ...string) []baitFile {
	t.Helper()
	var planted []baitFile
	for _, under := range paths {
		path := filepath.Join(dir, under)
		mkdirFixture(t, filepath.Dir(path))
		content := "bait: " + under
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		planted = append(planted, baitFile{path: path, content: content})
	}
	for _, bait := range planted {
		for over := bait.path; len(over) > len(dir); over = filepath.Dir(over) {
			if err := os.Chtimes(over, at, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(planted) == 0 {
		t.Fatal("the case staged no bait, so a sweep that deleted nothing at all would pass it")
	}
	return planted
}

func assertBaitHeld(t *testing.T, planted []baitFile, what string) {
	t.Helper()
	for _, bait := range planted {
		switch content, err := os.ReadFile(bait.path); {
		case err != nil:
			t.Errorf("the bait %s: %v; %s", bait.path, err, what)
		case string(content) != bait.content:
			t.Errorf("the bait %s holds %q, want %q; %s", bait.path, content, bait.content, what)
		}
	}
}

func agedUnder(t *testing.T, root, path string, at time.Time) {
	t.Helper()
	mkdirFixture(t, filepath.Dir(path))
	writeAged(t, path, at)
	for over := filepath.Dir(path); len(over) > len(root); over = filepath.Dir(over) {
		if err := os.Chtimes(over, at, at); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAReclaimableRootUnderALinkedElementIsSkippedAndTheRestAreSwept(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 4)
	bait := t.TempDir()
	at := f.clock.at.Add(-2 * time.Hour)
	planted := plantBait(t, bait, at,
		filepath.Join("tmp", "go-build000000000", "b1", "out"),
		filepath.Join("cache", "tool-bait", "b1", "out"),
		filepath.Join("bun", "install", "cache", "pkg-bait", "b1", "out"),
	)

	var kept []string
	for _, entry := range f.entries {
		if strings.HasPrefix(entry.path, f.roots[1].Path+"/") {
			kept = append(kept, entry.path)
		}
	}
	if len(kept) == 0 {
		t.Fatal("the fixture staged no entry outside scratch, so a sweep that deleted nothing would pass this case")
	}

	scratch := filepath.Join(f.root, "scratch")
	if err := os.Rename(scratch, scratch+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bait, scratch); err != nil {
		t.Fatal(err)
	}

	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))

	assertBaitHeld(t, planted, "the sweep opened a reclaimable root through a link a role left above its last element")
	if out.deletions != len(kept) {
		t.Errorf("the sweep deleted %d entries, want the %d of the one root no link stands above: %s", out.deletions, len(kept), out.reason)
	}
	for _, path := range kept {
		if f.exists(path) {
			t.Errorf("%s is still there, want the roots a link does not stand above swept as usual", path)
		}
	}
	for _, under := range []int{0, 2, 3} {
		if f.logged(f.roots[under].Path) == 0 {
			t.Errorf("the root %s was skipped without a line; the trimmer wrote %q", f.roots[under].Path, f.linesWritten())
		}
	}
	f.assertPrefixed()
}

func TestARootAlreadyALinkWhenTheSweepOpensItIsSkippedAndItsBaitUntouched(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 4)
	swapped := f.roots[3]
	if swapped.Entry != ImmediateChildren {
		t.Fatalf("the fourth reclaimable root is %+v, want bun's install cache, whose entries are its immediate children", swapped)
	}
	bait := t.TempDir()
	at := f.clock.at.Add(-24 * time.Hour)
	planted := plantBait(t, bait, at,
		filepath.Join("tool-000000001", "TOKEN"),
		filepath.Join("tool-000000002", "TOKEN"),
	)

	renamed := swapped.Path + ".real"
	if err := os.Rename(swapped.Path, renamed); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bait, swapped.Path); err != nil {
		t.Fatal(err)
	}
	var hidden, kept []string
	for _, entry := range f.entries {
		if strings.HasPrefix(entry.path, swapped.Path+"/") {
			hidden = append(hidden, filepath.Join(renamed, filepath.Base(entry.path)))
			continue
		}
		kept = append(kept, entry.path)
	}
	if len(hidden) == 0 || len(kept) == 0 {
		t.Fatalf("the case staged %d entries under the renamed root and %d to sweep, want some of each: a sweep that deleted nothing at all would pass it", len(hidden), len(kept))
	}

	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))

	assertBaitHeld(t, planted, "the sweep opened a reclaimable root a role had already replaced with a link to it")
	if out.deletions != len(kept) {
		t.Errorf("the sweep deleted %d entries, want the %d of the three roots still in place: %s", out.deletions, len(kept), out.reason)
	}
	for _, path := range kept {
		if f.exists(path) {
			t.Errorf("%s is still there, want the roots no link stands at swept as usual", path)
		}
	}
	for _, path := range hidden {
		if !f.exists(path) {
			t.Errorf("%s of the renamed root is gone: a root the sweep skips is one it deletes nothing of", path)
		}
	}
	if f.logged(fmt.Sprintf("the reclaimable root %s could not be opened and is skipped", swapped.Path)) == 0 {
		t.Errorf("the root the role had replaced with a link was not reported as skipped; the trimmer wrote %q", f.linesWritten())
	}
	if !f.exists(swapped.Path) {
		t.Errorf("%s is gone: a root the sweep skips is never unlinked, whatever a role left under its name", swapped.Path)
	}
	f.assertProtected()
	f.assertPrefixed()
}

func TestAShardSwappedForARelativeLinkCrossingAnAbsoluteOneIsSkipped(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 8)
	cache := f.roots[1]
	if cache.Entry != GoCacheEntries {
		t.Fatalf("the second reclaimable root is %+v, want the Go build cache, whose entries sit in a shard", cache)
	}
	at := f.clock.at.Add(-3 * time.Hour)
	bait := t.TempDir()
	planted := plantBait(t, bait, at,
		filepath.Join("sh", "0000000000000000000000000000000000000000000000000000000000000001-a"),
		filepath.Join("sh", "0000000000000000000000000000000000000000000000000000000000000002-d"),
	)
	if err := os.Symlink(bait, filepath.Join(cache.Path, "zz")); err != nil {
		t.Fatal(err)
	}
	swapped := filepath.Join(cache.Path, "0f")
	var hidden []string
	for _, name := range []string{
		"000000000000000000000000000000000000000000000000000000000000000a-a",
		"000000000000000000000000000000000000000000000000000000000000000b-d",
	} {
		agedUnder(t, cache.Path, filepath.Join(swapped, name), at)
		hidden = append(hidden, name)
	}
	const marker = "00000000000000000000000000000000000000000000000000000000000000ff-a"
	if err := os.Symlink(filepath.Join(cache.Path, "zz"), filepath.Join(cache.Path, "00", marker)); err != nil {
		t.Fatal(err)
	}

	var kept []string
	for _, entry := range f.entries {
		if strings.HasPrefix(entry.path, cache.Path+"/") {
			kept = append(kept, entry.path)
		}
	}
	if len(kept) == 0 {
		t.Fatal("the fixture staged no Go cache entry outside the swapped shard, so a sweep that deleted nothing would pass this case")
	}

	staged := false
	f.clock.setHook(func(*fakeClock) {
		if staged || f.logged(marker) == 0 {
			return
		}
		staged = true
		if err := os.Rename(swapped, swapped+".real"); err != nil {
			t.Error(err)
			return
		}
		if err := os.Symlink(filepath.Join("zz", "sh"), swapped); err != nil {
			t.Error(err)
		}
	})
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	tr.roots = []ReclaimableRoot{cache}
	out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))

	if !staged {
		t.Fatal("the case never swapped the shard: the listing never reached the entries of the first shard, so it drove nothing")
	}
	assertBaitHeld(t, planted, "the sweep opened a shard through a relative link that crossed an absolute one")
	if out.deletions != len(kept) {
		t.Errorf("the sweep deleted %d entries, want the %d of the shards no link stands in: %s", out.deletions, len(kept), out.reason)
	}
	for _, path := range kept {
		if f.exists(path) {
			t.Errorf("%s is still there, want the shards the swap left alone swept as usual", path)
		}
	}
	for _, name := range hidden {
		if !f.exists(filepath.Join(swapped+".real", name)) {
			t.Errorf("%s of the renamed shard is gone, want the entries of a shard the sweep could not open left where they are", name)
		}
	}
	if f.logged(swapped) == 0 {
		t.Errorf("the swapped shard was skipped without a line; the trimmer wrote %q", f.linesWritten())
	}
	f.assertPrefixed()
}

func TestAFifoWhereACacheRootBelongsIsSkippedAndDoesNotBlockTheSweep(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 4)
	piped := f.roots[3]
	if err := os.RemoveAll(piped.Path); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(piped.Path, 0o644); err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, entry := range f.entries {
		if !strings.HasPrefix(entry.path, piped.Path+"/") {
			kept = append(kept, entry.path)
		}
	}
	if len(kept) == 0 || len(kept) == len(f.entries) {
		t.Fatalf("the fixture staged %d entries of which %d are outside the piped root, want some of each", len(f.entries), len(kept))
	}

	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	swept := make(chan sweepOutcome, 1)
	go func() { swept <- tr.sweep(context.Background(), *trimSettings(), steady(90)(0)) }()

	out := testwait.Receive(t, "the sweep over the named pipe at "+piped.Path, swept)

	if out.deletions != len(kept) {
		t.Errorf("the sweep deleted %d entries, want the %d of the roots that are directories: %s", out.deletions, len(kept), out.reason)
	}
	for _, path := range kept {
		if f.exists(path) {
			t.Errorf("%s is still there, want the roots beside the piped one swept as usual", path)
		}
	}
	switch info, err := os.Lstat(piped.Path); {
	case err != nil:
		t.Errorf("the named pipe at %s: %v; a root that is not a directory is skipped, never deleted", piped.Path, err)
	case info.Mode()&os.ModeNamedPipe == 0:
		t.Errorf("%s is %s, want the named pipe this case left there", piped.Path, kindOf(info.Mode()))
	}
	if f.logged(piped.Path) == 0 {
		t.Errorf("the piped root was skipped without a line; the trimmer wrote %q", f.linesWritten())
	}
	f.assertProtected()
	f.assertPrefixed()
}

const racedChildren = 1024 + 8

func buildRacedEntry(t *testing.T, victim, sub string, at time.Time) {
	t.Helper()
	mkdirFixture(t, sub)
	for child := range racedChildren {
		if err := os.Mkdir(filepath.Join(sub, fmt.Sprintf("d%04d", child)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for child := range racedChildren {
		path := filepath.Join(sub, fmt.Sprintf("d%04d", child))
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{sub, victim} {
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
}

func raceTheSwap(sub, target string, deadline time.Time, swapped chan<- bool) {
	for time.Now().Before(deadline) {
		held, err := os.Open(sub)
		if err != nil {
			break
		}
		names, err := held.Readdirnames(-1)
		_ = held.Close()
		if err != nil || len(names) >= racedChildren {
			continue
		}
		if err := os.Rename(sub, sub+".real"); err != nil {
			break
		}
		swapped <- os.Symlink(target, sub) == nil
		return
	}
	swapped <- false
}

func swapLanded(sub string) bool {
	info, err := os.Lstat(sub)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return false
	}
	left, err := os.ReadDir(sub + ".real")
	return err == nil && len(left) > 0
}

func raceSwaps(t *testing.T, victim, target string, enough, tries int, at time.Time, trial func(trial int, swapped <-chan bool) (landed bool)) {
	t.Helper()
	sub := filepath.Join(victim, "sub")
	landed, trials := 0, 0
	began := time.Now()
	bound := testwait.Bounded(t, 2*time.Minute, 10*time.Second)
	deadline := began.Add(bound)
	for landed < enough && trials < tries && time.Now().Before(deadline) {
		trials++
		buildRacedEntry(t, victim, sub, at)
		swapped := make(chan bool, 1)
		go raceTheSwap(sub, target, time.Now().Add(testwait.Bounded(t, 30*time.Second, time.Second)), swapped)
		if trial(trials, swapped) {
			landed++
		}
		for _, left := range []string{victim, sub + ".real"} {
			if err := os.RemoveAll(left); err != nil {
				t.Fatal(err)
			}
		}
		if t.Failed() {
			t.Fatalf("the case ends at this trial of the swap to %s, %d of %d landed: a bait it deleted is gone for every trial after it", target, landed, trials)
		}
	}

	t.Logf("the swap to %s landed inside the removal in %d of %d trials, which took %s", target, landed, trials, time.Since(began).Round(time.Millisecond))
	if trials == 0 {
		t.Fatalf("the swap to %s was tried in no trial: its bound, the earlier of 2m and the test binary's deadline less 10s, was %s when the target began, so the case's time ran out before its first trial", target, bound)
	}
	if landed == 0 {
		t.Fatalf("the swap to %s landed in none of %d trials: the window this case drives never opened, so it shows nothing", target, trials)
	}
}

func racedVictim(f *trimFixture) string {
	return filepath.Join(f.roots[3].Path, "racer-victim")
}

func sweepTrial(t *testing.T, f *trimFixture, launch trimDeleteLauncher, target string, planted map[string][]baitFile, deletions *int,
	microVM bool) func(int, <-chan bool) bool {
	sub := filepath.Join(racedVictim(f), "sub")
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	return func(_ int, swapped <-chan bool) bool {
		tr := f.trimmer()
		tr.removals = startRemover(&pidGuard{}, microVM, launch)
		out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))
		*deletions += out.deletions

		landed := <-swapped && swapLanded(sub)
		for under, bait := range planted {
			assertBaitHeld(t, bait, fmt.Sprintf("a removal recursed through a link to %s, which a role left where a subdirectory of the entry stood, into %s", target, under))
		}
		return landed
	}
}

// racedVictims gives each target a victim entry of its own under the same root as racedVictim, so
// one sweep lists them all.
func racedVictims(f *trimFixture, targets []string) []string {
	victims := make([]string, len(targets))
	for each := range targets {
		victims[each] = fmt.Sprintf("%s-%02d", racedVictim(f), each)
	}
	return victims
}

type racedSub struct {
	path, target string
}

// watchRacedSubs watches each subdirectory for the removal of a child, which only the sweep's
// deleter makes. The watches are in place before the sweep starts, so no removal goes unseen.
func watchRacedSubs(t *testing.T, subs []racedSub) (int, map[int32]racedSub) {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatalf("watch the raced subdirectories: %v", err)
	}
	watched := make(map[int32]racedSub, len(subs))
	for _, sub := range subs {
		wd, err := unix.InotifyAddWatch(fd, sub.path, unix.IN_DELETE|unix.IN_ONLYDIR|unix.IN_DONT_FOLLOW)
		if err != nil {
			_ = unix.Close(fd)
			t.Fatalf("watch %s for the removal of a child: %v", sub.path, err)
		}
		watched[int32(wd)] = sub
	}
	return fd, watched
}

// raceTheSwaps swaps each subdirectory for a link to its target as soon as a removal has taken a
// child out of it, the moment raceTheSwap waits for. It sleeps until the watch reports that
// removal rather than polling: a poller that spins is what a loaded machine takes the processor
// from, and on GitHub's runners its gaps between looks were most of the swap's step, up to 17 ms
// of a 45 ms window. It closes the watch's descriptor.
func raceTheSwaps(fd int, watched map[int32]racedSub, deadline time.Time, stop <-chan struct{}, swapped chan<- map[string]bool) {
	out := map[string]bool{}
	defer func() { swapped <- out }()
	defer func() { _ = unix.Close(fd) }()
	events := make([]byte, 4096)
	ready := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	for len(watched) > 0 && time.Now().Before(deadline) {
		select {
		case <-stop:
			return
		default:
		}
		// An event ends the wait at once; the bound only lets the loop see stop.
		if n, err := unix.Poll(ready, 10); n <= 0 {
			if err != nil && err != unix.EINTR {
				return
			}
			continue
		}
		n, err := unix.Read(fd, events)
		if err != nil {
			if err == unix.EAGAIN || err == unix.EINTR {
				continue
			}
			return
		}
		for at := 0; at+unix.SizeofInotifyEvent <= n; {
			wd, mask := int32(binary.NativeEndian.Uint32(events[at:])), binary.NativeEndian.Uint32(events[at+4:])
			at += unix.SizeofInotifyEvent + int(binary.NativeEndian.Uint32(events[at+12:]))
			sub, ok := watched[wd]
			if !ok || mask&unix.IN_DELETE == 0 {
				continue
			}
			delete(watched, wd)
			if os.Rename(sub.path, sub.path+".real") == nil {
				out[sub.path] = os.Symlink(sub.target, sub.path) == nil
				lc4Swapped(sub, lc4Mono())
			}
			_, _ = unix.InotifyRmWatch(fd, uint32(wd))
		}
	}
}

// raceSwapsInOneSweep races the swap to every target inside the removals of one sweep, which starts
// one deleter for all of them, where raceSwaps starts one for each trial of each target. A target
// whose swap did not land inside its victim's removal is raced again in the next sweep, until it
// has had tries trials.
func raceSwapsInOneSweep(t *testing.T, victims, targets []string, tries int, at time.Time, sweep func(targets []string)) {
	t.Helper()
	landed, trials := make([]int, len(targets)), make([]int, len(targets))
	began := time.Now()
	bound := testwait.Bounded(t, 2*time.Minute, 10*time.Second)
	deadline := began.Add(bound)
	sweeps := 0
	for ; sweeps < tries && time.Now().Before(deadline); sweeps++ {
		var pending []int
		var raced []string
		var subs []racedSub
		for each := range targets {
			if landed[each] > 0 {
				continue
			}
			pending, raced = append(pending, each), append(raced, targets[each])
			trials[each]++
			sub := filepath.Join(victims[each], "sub")
			buildRacedEntry(t, victims[each], sub, at)
			subs = append(subs, racedSub{path: sub, target: targets[each]})
		}
		if len(pending) == 0 {
			break
		}
		fd, watched := watchRacedSubs(t, subs)
		stop, swapped := make(chan struct{}), make(chan map[string]bool, 1)
		go raceTheSwaps(fd, watched, time.Now().Add(testwait.Bounded(t, 30*time.Second, time.Second)), stop, swapped)
		sweep(raced)
		close(stop)
		got := <-swapped
		lc4Join(t)
		for _, each := range pending {
			sub := filepath.Join(victims[each], "sub")
			if got[sub] && swapLanded(sub) {
				landed[each]++
			}
			for _, left := range []string{victims[each], sub + ".real"} {
				if err := os.RemoveAll(left); err != nil {
					t.Fatal(err)
				}
			}
		}
		if t.Failed() {
			t.Fatalf("the case ends at sweep %d, which raced the swaps to %s: a bait it deleted is gone for every sweep after it", sweeps+1, strings.Join(raced, ", "))
		}
	}

	if sweeps == 0 {
		t.Fatalf("the swaps were tried in no sweep: their bound, the earlier of 2m and the test binary's deadline less 10s, was %s when the race began, so the case's time ran out before its first sweep", bound)
	}
	for each, target := range targets {
		t.Logf("the swap to %s landed inside the removal in %d of %d trials", target, landed[each], trials[each])
		if landed[each] == 0 {
			t.Errorf("the swap to %s landed in none of %d trials: the window this case drives never opened, so it shows nothing", target, trials[each])
		}
	}
	t.Logf("the swaps to %d targets took %d sweeps, one deleter each, in %s", len(targets), sweeps, time.Since(began).Round(time.Millisecond))
	if t.Failed() {
		t.FailNow()
	}
}

// sweepsRacing returns the sweep raceSwapsInOneSweep runs: one deleter, started by launch, for every
// victim of the sweep, and the bait read back after it.
func sweepsRacing(t *testing.T, f *trimFixture, launch trimDeleteLauncher, planted map[string][]baitFile, deletions *int, microVM bool) func([]string) {
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	return func(targets []string) {
		tr := f.trimmer()
		var lc4Remover *containedRemover
		tr.removals = func(cover RoleCover, dirs []*sweepDir) (entryRemover, error) {
			remover, err := startContainedRemover(&pidGuard{}, microVM, launch, cover, dirs)
			if err != nil {
				return nil, err
			}
			lc4Remover = remover
			return remover, nil
		}
		out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))
		if lc4Remover != nil {
			lc4Remover.said.mu.Lock()
			said := lc4Remover.said.buf.String()
			lc4Remover.said.mu.Unlock()
			lc4.Lock()
			lc4.said = said
			lc4.Unlock()
		}
		*deletions += out.deletions
		for under, bait := range planted {
			assertBaitHeld(t, bait, fmt.Sprintf("a removal recursed through a link, which a role left where a subdirectory of an entry stood, into %s; the sweep raced the swaps to %s", under, strings.Join(targets, ", ")))
		}
	}
}

var deleterModes = []struct {
	name    string
	microVM bool
}{{"gVisor", false}, {"microVM", true}}

func runsDeleterHere(t *testing.T, microVM bool) bool {
	t.Helper()
	if microVM {
		return inMicroVMStage(t)
	}
	requireRoleNamespaces(t)
	return true
}

//nolint:paralleltest // parallel test load can prevent the link swap from reaching the kernel's removal window (raceSwapsInOneSweep).
func TestASubdirectorySwappedForALinkWhileARemovalRecursesReachesNoOtherRolesFiles(t *testing.T) {
	for _, mode := range deleterModes {
		t.Run(mode.name, func(t *testing.T) {
			if !runsDeleterHere(t, mode.microVM) {
				return
			}
			f := newTrimFixture(t, 1)
			system := filepath.Join(f.coverRoot, "system")
			useRoleSystemRoot(t, &f.cover, system)
			deleter := useFollowingContainedDeleter(t)
			at := f.clock.at.Add(-2 * time.Hour)
			planted := plantReplacedBait(t, f.cover, system, at)

			deletions := 0
			var targets []string
			for _, under := range roleReplacedBait(f.cover, system) {
				targets = append(targets, under.swapTarget())
			}
			raceSwapsInOneSweep(t, racedVictims(f, targets), targets, 4, at, sweepsRacing(t, f, deleter, planted, &deletions, mode.microVM))

			if deletions == 0 {
				t.Fatal("the sweeps deleted nothing at all, so the containment the case reads back was never asked to delete anything")
			}
			if left := len(f.entries) - len(f.gone()); left != 0 {
				t.Errorf("%d of the %d entries the fixture staged are still there, want them deleted by the contained deleter", left, len(f.entries))
			}
			f.assertProtected()
		})
	}
}

func TestTheDeletersInheritedWorkingDirectoryIsNoWayPastACover(t *testing.T) {
	// Not parallel: it changes the whole process's working directory (t.Chdir), which every deleter
	for _, mode := range deleterModes {
		t.Run(mode.name, func(t *testing.T) {
			if !runsDeleterHere(t, mode.microVM) {
				return
			}
			f := newTrimFixture(t, 1)
			useRoleSystemRoot(t, &f.cover, filepath.Join(f.coverRoot, "system"))
			deleter := useFollowingContainedDeleter(t)
			at := f.clock.at.Add(-2 * time.Hour)
			const inside = "tester"
			planted := plantBait(t, f.cover.RolesDir, at,
				filepath.Join(inside, RolePrivateDir, "notes.md"),
				filepath.Join(inside, RoleStateDir, "omp", "profile.json"),
				filepath.Join(inside, RoleLauncherDir, LauncherTokenFile),
			)
			t.Chdir(f.cover.RolesDir)

			deletions := 0
			target := filepath.Join("/proc/self/cwd", inside)
			raceSwaps(t, racedVictim(f), target, 4, 4, at,
				sweepTrial(t, f, deleter, target, map[string][]baitFile{"the working directory the deleter inherited": planted}, &deletions, mode.microVM))
			if deletions == 0 {
				t.Fatal("the sweeps deleted nothing at all, so the containment the case reads back was never asked to delete anything")
			}
			f.assertProtected()
		})
	}
}

func TestTheDeleterOverTheImagesOwnPathsDeletesWhatTheSweepLists(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	deleter := useContainedDeleter(t)
	f := newTrimFixture(t, 4)
	f.cover = coverUnder(t, namespaceScratch(t, ""))
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	tr.removals = startRemover(&pidGuard{}, false, deleter)
	out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))

	if out.deletions != len(f.entries) {
		t.Errorf("the sweep deleted %d of the %d entries the fixture staged: %s", out.deletions, len(f.entries), out.reason)
	}
	if left := len(f.entries) - len(f.gone()); left != 0 {
		t.Errorf("%d of the %d entries the fixture staged are still there, want them deleted by a deleter built over the image's own paths", left, len(f.entries))
	}
	f.assertProtected()
}

//nolint:paralleltest // parallel test load can prevent the link swap from reaching the kernel's removal window (raceSwapsInOneSweep).
func TestAMicroVMDeleterDeletesWhatTheSweepListsWithoutAProcOfItsOwn(t *testing.T) {
	if !inMicroVMStage(t) {
		return
	}
	launch := launchTestDeleter(t, trimDeleteHelperPlan{SaysProc: true})
	f := newTrimFixture(t, 4)
	f.cover = coverUnder(t, namespaceScratch(t, ""))
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	var deleter *containedRemover
	var deleterPID, deleterUser string
	tr.removals = func(cover RoleCover, dirs []*sweepDir) (entryRemover, error) {
		remover, err := startContainedRemover(&pidGuard{}, true, launch, cover, dirs)
		if err != nil {
			return nil, err
		}
		deleter = remover
		deleterPID, deleterUser = namespaceLink(remover.process(), "pid"), namespaceLink(remover.process(), "user")
		return remover, nil
	}
	out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))

	if deleter == nil {
		t.Fatalf("the sweep started no deleter: %s", out.reason)
	}
	if out.deletions != len(f.entries) {
		t.Errorf("the sweep deleted %d of the %d entries the fixture staged: %s", out.deletions, len(f.entries), out.reason)
	}
	if left := len(f.entries) - len(f.gone()); left != 0 {
		t.Errorf("%d of the %d entries the fixture staged are still there, want them deleted by a microVM pod's deleter", left, len(f.entries))
	}
	if stage := namespaceLink(os.Getpid(), "pid"); deleterPID != stage {
		t.Errorf("the deleter's PID namespace is %s, want the stage's %s: a microVM pod's deleter has none of its own", deleterPID, stage)
	}
	if stage := namespaceLink(os.Getpid(), "user"); deleterUser == stage || !strings.HasPrefix(deleterUser, "user:[") {
		t.Errorf("the deleter's user namespace is %s, want one of its own beside the stage's %s", deleterUser, stage)
	}
	deleter.said.mu.Lock()
	said := deleter.said.buf.String()
	deleter.said.mu.Unlock()
	if !strings.Contains(said, "proc=tmpfs entries=0") {
		t.Errorf("the deleter said %q of its /proc, want proc=tmpfs entries=0: an empty memory filesystem, no procfs", said)
	}
	f.assertProtected()

	g := newTrimFixture(t, 1)
	system := filepath.Join(g.coverRoot, "system")
	useRoleSystemRoot(t, &g.cover, system)
	proc := filepath.Join(system, "proc")
	if err := os.Remove(proc); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/proc", proc); err != nil {
		t.Fatal(err)
	}
	following := useFollowingContainedDeleter(t)
	at := g.clock.at.Add(-2 * time.Hour)
	planted := map[string][]baitFile{}
	var targets []string
	for _, under := range roleReplacedBait(g.cover, system) {
		if under.dir == proc {
			continue
		}
		planted[under.what] = plantBait(t, under.dir, at, under.files...)
		targets = append(targets, under.swapTarget())
	}
	targets = append(targets, filepath.Join("/proc/1/root", g.cover.RolesDir))
	deletions := 0
	raceSwapsInOneSweep(t, racedVictims(g, targets), targets, 4, at, sweepsRacing(t, g, following, planted, &deletions, true))
	if deletions == 0 {
		t.Fatal("the racing sweeps deleted nothing at all, so the containment the case reads back was never asked to delete anything")
	}
	if left := len(g.entries) - len(g.gone()); left != 0 {
		t.Errorf("%d of the %d entries the racing fixture staged are still there, want them deleted by the contained deleter", left, len(g.entries))
	}
	g.assertProtected()
}

func TestASweepWhoseDeleterCannotStartDeletesNothingAndSaysSo(t *testing.T) {
	t.Parallel()
	f := newTrimFixture(t, 4)
	refused := errors.New("clone the deleter into a mount namespace of its own: operation not permitted")
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	asked := 0
	tr.removals = func(cover RoleCover, dirs []*sweepDir) (entryRemover, error) {
		asked++
		if cover != f.cover {
			t.Errorf("the sweep asked for a deleter covering %+v, want the cover this launcher was given, %+v", cover, f.cover)
		}
		if len(dirs) == 0 {
			t.Error("the sweep asked for a deleter holding no directory of the listing, want every directory it will delete out of")
		}
		return nil, refused
	}
	out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))

	if asked != 1 {
		t.Errorf("the sweep started %d deleters, want exactly one for the whole of its deletions", asked)
	}
	if out.deletions != 0 || len(f.gone()) != 0 {
		t.Errorf("the sweep reported %d deletions and %d entries are gone, want nothing deleted without a deleter to delete through", out.deletions, len(f.gone()))
	}
	if !strings.Contains(out.reason, refused.Error()) {
		t.Errorf("the sweep stopped because %q, want the reason the deleter would not start carried into the report", out.reason)
	}
	if !out.report {
		t.Error("the sweep that deleted nothing asks for no report, want one: the volume is still above the low mark and nobody else can tell the operator")
	}
	if said := f.logged(refused.Error()); said != 1 {
		t.Errorf("the trimmer wrote %d lines naming why the deleter would not start, want the one line a person reads in the pod; it wrote %q", said, f.linesWritten())
	}
	f.assertProtected()
	f.assertPrefixed()
}

func TestASweepWhoseDeleterDiesKeepsWhatItDeletedAndStops(t *testing.T) {
	t.Parallel()
	const before = 2
	f := newTrimFixture(t, 4)
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	tr := f.trimmer()
	died := fmt.Errorf("%w: read its answer: EOF", errRemoverGone)
	closed := 0
	tr.removals = func(RoleCover, []*sweepDir) (entryRemover, error) {
		return &dyingRemover{after: before, err: died, closed: &closed}, nil
	}
	out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))

	if out.deletions != before {
		t.Errorf("the sweep deleted %d entries, want the %d its deleter answered before it died: %s", out.deletions, before, out.reason)
	}
	if len(f.gone()) != before {
		t.Errorf("%d entries of the fixture are gone, want the %d the deleter removed: a sweep that went on without its deleter deleted the rest in the launcher's own view", len(f.gone()), before)
	}
	if !strings.Contains(out.reason, errRemoverGone.Error()) {
		t.Errorf("the sweep stopped because %q, want the deleter named as the reason", out.reason)
	}
	if said := f.logged(errRemoverGone.Error()); said != 1 {
		t.Errorf("the trimmer wrote %d lines naming the deleter that died, want one; it wrote %q", said, f.linesWritten())
	}
	if closed != 1 {
		t.Errorf("the sweep closed its deleter %d times, want once however the sweep ended: no child of it may outlive the sweep that made it", closed)
	}
	f.assertProtected()
	f.assertPrefixed()
}

type dyingRemover struct {
	after  int
	err    error
	closed *int
}

func (r *dyingRemover) removeAll(dir *sweepDir, name string) error {
	if r.after == 0 {
		return r.err
	}
	r.after--
	return inProcessRemover{}.removeAll(dir, name)
}

func (r *dyingRemover) process() int { return os.Getpid() }

func (r *dyingRemover) close() { *r.closed++ }

func TestASweepClosesItsDeleterHoweverItEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop func(f *trimFixture, cancel context.CancelFunc)
	}{
		{"no entry left to delete", func(*trimFixture, context.CancelFunc) {}},
		{"the settings stopped the trimmer", func(f *trimFixture, _ context.CancelFunc) { f.setSettings(nil) }},
		{"the container is stopping", func(_ *trimFixture, cancel context.CancelFunc) { cancel() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTrimFixture(t, 4)
			f.useVolume(steady(90))
			f.setSettings(trimSettings())
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f.clock.setHook(func(*fakeClock) {
				if len(f.gone()) > 0 {
					tc.stop(f, cancel)
				}
			})
			tr := f.trimmer()
			started, closed := 0, 0
			tr.removals = func(RoleCover, []*sweepDir) (entryRemover, error) {
				started++
				return &countingRemover{closed: &closed}, nil
			}
			out := tr.sweep(ctx, *trimSettings(), steady(90)(0))

			if started != 1 {
				t.Fatalf("the sweep started %d deleters, want the one it makes its deletions through: %s", started, out.reason)
			}
			if out.deletions == 0 {
				t.Fatalf("the sweep deleted nothing, so it never reached the ending this case stages: %s", out.reason)
			}
			if closed != 1 {
				t.Errorf("the sweep closed its deleter %d times, want exactly once: %s", closed, out.reason)
			}
		})
	}
}

type countingRemover struct{ closed *int }

func (r *countingRemover) removeAll(dir *sweepDir, name string) error {
	return inProcessRemover{}.removeAll(dir, name)
}

func (r *countingRemover) process() int { return os.Getpid() }

func (r *countingRemover) close() { *r.closed++ }

// LC4 (INFRA-9347 scratch, not for merge): the race window and the swap's step, on one clock.
// The deleter says when it began its first child of a raced subdirectory (a, before that removal;
// b, after it) and when it ended the first batch (e, before it opens the subdirectory again). The
// poller says when its swap was done. step <= done - a; window >= e - b.
var lc4 struct {
	sync.Mutex
	swaps []lc4Swap
	said  string
}

type lc4Swap struct {
	target  string
	done    int64
	removed int
	ino     uint64
}

func lc4Mono() int64 {
	var ts unix.Timespec
	_ = unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts)
	return ts.Nano()
}

func lc4Swapped(sub racedSub, done int64) {
	removed := -1
	var st unix.Stat_t
	if unix.Lstat(sub.path+".real", &st) == nil && st.Nlink >= 2 {
		removed = racedChildren - int(st.Nlink-2)
	}
	var victim unix.Stat_t
	_ = unix.Lstat(filepath.Dir(sub.path), &victim)
	lc4.Lock()
	lc4.swaps = append(lc4.swaps, lc4Swap{target: sub.target, done: done, removed: removed, ino: victim.Ino})
	lc4.Unlock()
}

func lc4Del(parent int, a, b, e int64, n int) {
	var st unix.Stat_t
	_ = unix.Fstat(parent, &st)
	fmt.Fprintf(os.Stderr, "LC4DEL i=%d a=%d b=%d e=%d n=%d\n", st.Ino, a, b, e, n)
}

func lc4Join(t *testing.T) {
	t.Helper()
	lc4.Lock()
	swaps, said := lc4.swaps, lc4.said
	lc4.swaps, lc4.said = nil, ""
	lc4.Unlock()
	dels := map[uint64][4]int64{}
	for _, line := range strings.Split(said, "\n") {
		var ino uint64
		var a, b, e, n int64
		if _, err := fmt.Sscanf(strings.TrimSpace(line), "LC4DEL i=%d a=%d b=%d e=%d n=%d", &ino, &a, &b, &e, &n); err == nil {
			dels[ino] = [4]int64{a, b, e, n}
		}
	}
	for _, s := range swaps {
		d, ok := dels[s.ino]
		if !ok {
			t.Logf("LC4WIN target=%s nodel removedAtSwap=%d", s.target, s.removed)
			continue
		}
		step, window := time.Duration(s.done-d[0]), time.Duration(d[2]-d[1])
		ratio, count := -1.0, -1.0
		if step > 0 {
			ratio = float64(window) / float64(step)
		}
		if s.removed > 0 {
			count = float64(followingRemovalBatch) / float64(s.removed)
		}
		t.Logf("LC4WIN target=%s step<=%s window>=%s ratio>=%.1f removedAtSwap=%d countRatio=%.1f batch=%d", s.target, step, window, ratio, s.removed, count, d[3])
	}
	t.Logf("LC4JOIN swaps=%d deleterLines=%d", len(swaps), len(dels))
}
