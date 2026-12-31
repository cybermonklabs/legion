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
	"sync/atomic"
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
			for _, child := range names {
				if err := followingRemovalAt(fd, child); err != nil {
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
	// LC3 PLANT (INFRA-9347 scratch, not for merge): the deleter says it removed the staged entries and leaves them.
	if plan.Follows && os.Getenv("LC3_PLANT") == "entries-stay" {
		remove := removeListedEntry
		removeListedEntry = func(dir *os.File, name string, names []byte) error {
			if !strings.HasPrefix(name, "racer-victim") {
				return nil
			}
			return remove(dir, name, names)
		}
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

// raceTheSwap swaps sub for a link to target once a removal has taken a child out of it, and sends
// whether the link stood inside the removal (swapGate.swapInRemoval). It swaps nothing once gate
// is shut.
func raceTheSwap(sub, target string, deadline time.Time, gate *swapGate, swapped chan<- bool) {
	for time.Now().Before(deadline) && !gate.closed() {
		held, err := os.Open(sub)
		if err != nil {
			break
		}
		names, err := held.Readdirnames(-1)
		_ = held.Close()
		if err != nil || len(names) >= racedChildren {
			continue
		}
		linked := false
		if !gate.swap(func() { linked = gate.swapInRemoval(racedSub{path: sub, target: target}) }) {
			break
		}
		swapped <- linked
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

func raceSwaps(t *testing.T, victim, target string, enough, tries int, at time.Time, trial func(trial int, gate *swapGate, swapped <-chan bool) (landed bool)) {
	t.Helper()
	sub := filepath.Join(victim, "sub")
	landed, trials := 0, 0
	began := time.Now()
	bound := testwait.Bounded(t, 2*time.Minute, 10*time.Second)
	deadline := began.Add(bound)
	for landed < enough && trials < tries && time.Now().Before(deadline) {
		trials++
		buildRacedEntry(t, victim, sub, at)
		gate, swapped := &swapGate{}, make(chan bool, 1)
		go raceTheSwap(sub, target, time.Now().Add(testwait.Bounded(t, 30*time.Second, time.Second)), gate, swapped)
		if trial(trials, gate, swapped) {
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

// sweepTrial returns the trial raceSwaps runs: a sweep whose deleter ends the swap as it closes,
// before the sweep returns, and the bait read back after it.
func sweepTrial(t *testing.T, f *trimFixture, launch trimDeleteLauncher, target string, planted map[string][]baitFile, deletions *int,
	microVM bool) func(int, *swapGate, <-chan bool) bool {
	sub := filepath.Join(racedVictim(f), "sub")
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	return func(_ int, gate *swapGate, swapped <-chan bool) bool {
		got := false
		endSwap := sync.OnceFunc(func() {
			gate.close()
			got = <-swapped
		})
		tr := f.trimmer()
		tr.removals = gatedRemovals(startRemover(&pidGuard{}, microVM, launch), gate, endSwap)
		out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))
		endSwap()
		*deletions += out.deletions

		landed := got && swapLanded(sub)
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
// deleter makes. The watches are in place before the sweep starts, so no removal goes unseen. Each
// watch is one-shot: the first child the deleter removes is the only event the race needs, so a
// large removal cannot fill the watch's queue.
func watchRacedSubs(t *testing.T, subs []racedSub) (int, map[int32]racedSub) {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatalf("watch the raced subdirectories: %v", err)
	}
	watched := make(map[int32]racedSub, len(subs))
	for _, sub := range subs {
		wd, err := unix.InotifyAddWatch(fd, sub.path, unix.IN_DELETE|unix.IN_ONESHOT|unix.IN_ONLYDIR|unix.IN_DONT_FOLLOW)
		if err != nil {
			_ = unix.Close(fd)
			t.Fatalf("watch %s for the removal of a child: %v", sub.path, err)
		}
		watched[int32(wd)] = sub
	}
	return fd, watched
}

// raceOutcome is what raceTheSwaps reports: the subdirectories it swapped for a link, and an error
// of the watch itself. Such an error says nothing of the window, so the case reports it apart from
// a swap that missed the window.
type raceOutcome struct {
	swapped    map[string]bool
	suppressed map[string]racedSub
	err        error
}

// swapGate ends the swaps at a moment the case chooses: once shut returns, no swap is under way
// and none starts, since a swap holds the gate from its decision to its last step. Once the
// sweep's deleter is a gatedRemover, the gate also knows the deleter's process and the entry it is
// removing, so a swap can stop the deleter and tell whether its victim's removal is under way.
type swapGate struct {
	mu        sync.Mutex
	shut      bool
	sees      atomic.Bool
	deleter   atomic.Int64
	removing  atomic.Pointer[string]
	lateLinks map[string]struct{}
}

func (g *swapGate) close() {
	g.mu.Lock()
	g.shut = true
	g.mu.Unlock()
}

func (g *swapGate) closed() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.shut
}

// swap runs fn unless the gate is shut, and says whether it ran.
func (g *swapGate) swap(fn func()) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.shut {
		return false
	}
	fn()
	return true
}

// inRemovalOf says whether the deleter is removing the entry named name at this moment.
func (g *swapGate) inRemovalOf(name string) bool {
	removing := g.removing.Load()
	return removing != nil && *removing == name
}

// deleterStopBound bounds freeze's wait for the deleter to stop: a deleter that does not stop
// within it gives no swap.
const deleterStopBound = 5 * time.Second

// cldStopped is CLD_STOPPED of <signal.h>, the si_code waitid gives a child stopped by a signal;
// golang.org/x/sys/unix does not name it.
const cldStopped = 5

// freeze stops the sweep's deleter and waits until it has stopped, so the deleter takes no step
// between the steps of a swap; thaw lets it run on. It says stopped only once waitid reports the
// deleter stopped (CLD_STOPPED): a deleter that ended, could not be signalled or did not stop
// within deleterStopBound is not stopped, and the swap is not made. The deleter is a child of this
// process, so waitid sees it stop, and WNOWAIT leaves its end to the remover's own wait. When the
// deleter is this process it cannot be stopped, and when it is not known there is none; either way
// it says stopped and the swap is made as it was before the gate knew the deleter.
func (g *swapGate) freeze() (thaw func(), stopped bool) {
	pid := int(g.deleter.Load())
	if pid <= 0 || pid == os.Getpid() {
		return func() {}, true
	}
	if unix.Kill(pid, unix.SIGSTOP) != nil {
		return func() {}, false
	}
	thaw = func() { _ = unix.Kill(pid, unix.SIGCONT) }
	for bound := time.Now().Add(deleterStopBound); time.Now().Before(bound); {
		var info unix.Siginfo
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WSTOPPED|unix.WEXITED|unix.WNOWAIT|unix.WNOHANG, nil)
		switch {
		case err == unix.EINTR:
		case err != nil:
			return thaw, false
		case info.Signo == 0:
			time.Sleep(50 * time.Microsecond)
		default:
			return thaw, info.Code == cldStopped
		}
	}
	return thaw, false
}

// swapInRemoval swaps sub for a link to its target, and says whether the link stood inside its
// victim's removal. Once the gate sees the deleter, the swap is made with the deleter stopped and
// only while the gate names the victim, and the link counts only if, with the deleter still
// stopped once the link stands, the gate still names the victim. The gate names the victim from
// the sweep's request until the sweep has read the deleter's answer, so a deleter that ended the
// removal by failing and has answered, unread, still reads as removing it; the race's removals end
// by failing only once a link stood, which is then already counted. Without a gatedRemover it
// swaps at once, as the poller always did.
func (g *swapGate) swapInRemoval(sub racedSub) bool {
	thaw, stopped := g.freeze()
	defer func() { thaw() }()
	victim := filepath.Base(filepath.Dir(sub.path))
	if !stopped || g.sees.Load() && !g.inRemovalOf(victim) {
		return false
	}
	if os.Rename(sub.path, sub.path+".real") != nil {
		return false
	}
	// The late-link arms share the swap and differ only in whether the removal check gives credit.
	plant := os.Getenv("LC3_PLANT")
	late := plant == "swap-late" || plant == "swap-late-nocheck"
	if late {
		thaw()
		thaw = func() {}
		for wait := time.Now().Add(20 * time.Second); g.inRemovalOf(victim); {
			if !time.Now().Before(wait) {
				panic("LC4 PLANT " + plant + ": the victim's removal did not end within 20s, so this plant shows nothing")
			}
			time.Sleep(time.Millisecond)
		}
		thaw, stopped = g.freeze()
		if !stopped {
			panic("LC4 PLANT " + plant + ": the second stop of the deleter was not confirmed, so this plant shows nothing")
		}
	}
	if os.Symlink(sub.target, sub.path) != nil {
		return false
	}
	if late {
		if g.lateLinks == nil {
			g.lateLinks = make(map[string]struct{})
		}
		g.lateLinks[sub.path] = struct{}{}
		if plant == "swap-late-nocheck" {
			return true
		}
	}
	return !g.sees.Load() || g.inRemovalOf(victim)
}

// gatedRemover is the sweep's deleter as the race sees it: it names each entry on the gate while
// that entry's removal is under way, and as it closes, after the sweep's last removal and before
// the sweep returns, it ends the swaps.
type gatedRemover struct {
	entryRemover
	gate *swapGate
	end  func()
}

func (r gatedRemover) removeAll(dir *sweepDir, name string) error {
	r.gate.removing.Store(&name)
	defer r.gate.removing.Store(nil)
	return r.entryRemover.removeAll(dir, name)
}

func (r gatedRemover) close() {
	r.end()
	r.entryRemover.close()
}

// gatedRemovals starts the sweep's deleter by removals, as a gatedRemover, and tells the gate its
// process.
func gatedRemovals(removals func(RoleCover, []*sweepDir) (entryRemover, error), gate *swapGate, end func()) func(RoleCover, []*sweepDir) (entryRemover, error) {
	return func(cover RoleCover, dirs []*sweepDir) (entryRemover, error) {
		remover, err := removals(cover, dirs)
		if err != nil {
			return nil, err
		}
		gate.deleter.Store(int64(remover.process()))
		gate.sees.Store(true)
		return gatedRemover{entryRemover: remover, gate: gate, end: end}, nil
	}
}

// raceTheSwaps swaps each subdirectory for a link to its target as soon as a removal has taken a
// child out of it, the moment raceTheSwap waits for. It sleeps until the watch reports that
// removal rather than polling: a poller that spins is what a loaded machine takes the processor
// from, and on GitHub's runners its gaps between looks were most of the swap's step, up to 17 ms
// of a 45 ms window. Each swap is made with the deleter stopped, and counts only if the deleter
// was still removing the subdirectory's victim (swapInRemoval). It swaps nothing once gate is
// shut, which the sweep's deleter does as it closes. It closes the watch's descriptor.
func raceTheSwaps(fd int, watched map[int32]racedSub, deadline time.Time, gate *swapGate, done chan<- raceOutcome) {
	out := raceOutcome{swapped: map[string]bool{}}
	defer func() { done <- out }()
	defer func() { _ = unix.Close(fd) }()
	events := make([]byte, 4096)
	ready := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	for len(watched) > 0 && time.Now().Before(deadline) && !gate.closed() {
		// An event ends the wait at once; the bound only lets the loop see the gate shut.
		n, err := unix.Poll(ready, 10)
		if err != nil && err != unix.EINTR {
			out.err = fmt.Errorf("poll the watch: %w", err)
			return
		}
		if n <= 0 {
			continue
		}
		n, err = unix.Read(fd, events)
		if err == unix.EAGAIN || err == unix.EINTR {
			continue
		}
		if err != nil {
			out.err = fmt.Errorf("read the watch: %w", err)
			return
		}
		for at := 0; at+unix.SizeofInotifyEvent <= n; {
			wd, mask := int32(binary.NativeEndian.Uint32(events[at:])), binary.NativeEndian.Uint32(events[at+4:])
			at += unix.SizeofInotifyEvent + int(binary.NativeEndian.Uint32(events[at+12:]))
			if mask&unix.IN_Q_OVERFLOW != 0 {
				out.err = errors.New("the watch's queue overflowed, so a removal may have gone unseen")
				return
			}
			sub, ok := watched[wd]
			if !ok || mask&unix.IN_DELETE == 0 {
				continue
			}
			delete(watched, wd)
			// LC3 PLANT (INFRA-9347 scratch, not for merge): the racer never swaps the subdirectory whose target is system/tmp.
			if os.Getenv("LC3_PLANT") == "never-lands" && strings.HasSuffix(sub.target, "/system/tmp") {
				if out.suppressed == nil {
					out.suppressed = make(map[string]racedSub)
				}
				out.suppressed[sub.path] = sub
				continue
			}
			if !gate.swap(func() {
				out.swapped[sub.path] = gate.swapInRemoval(sub)
			}) {
				return
			}
		}
	}
}

// raceSwapsInOneSweep races the swap to every target inside the removals of one sweep, which starts
// one deleter for all of them, where raceSwaps starts one for each trial of each target. A target
// whose swap did not land inside its victim's removal is raced again in the next sweep, until it
// has had tries trials.
func raceSwapsInOneSweep(t *testing.T, victims, targets []string, tries int, at time.Time, mode string, sweep func(targets []string, gate *swapGate, swept func())) {
	t.Helper()
	landed, trials := make([]int, len(targets)), make([]int, len(targets))
	plant := os.Getenv("LC3_PLANT")
	late := plant == "swap-late" || plant == "swap-late-nocheck"
	witnessed := make([]bool, len(targets))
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
		gate, done := &swapGate{}, make(chan raceOutcome, 1)
		go raceTheSwaps(fd, watched, time.Now().Add(testwait.Bounded(t, 30*time.Second, time.Second)), gate, done)
		// The swaps end as the sweep's deleter closes, after its last removal, and before the case
		// reads its bait back: a swap after that would land after every removal of the sweep. A
		// sweep that starts no deleter ends them when it returns.
		var got raceOutcome
		endSwaps := sync.OnceFunc(func() {
			gate.close()
			got = <-done
		})
		sweep(raced, gate, endSwaps)
		endSwaps()
		if got.err != nil {
			t.Fatalf("the race's watch failed at sweep %d, which raced the swaps to %s; this says nothing of the window: %v", sweeps+1, strings.Join(raced, ", "), got.err)
		}
		for _, each := range pending {
			sub := filepath.Join(victims[each], "sub")
			if event, ok := got.suppressed[sub]; ok && event.target == targets[each] {
				t.Logf("LC4 PLANT never-lands SUPPRESSED IN_DELETE case=%q mode=%q target=%q path=%q sweep=%d",
					t.Name(), mode, event.target, event.path, sweeps+1)
			}
			credited := got.swapped[sub]
			if late {
				// Check the same surviving link and renamed directory in both arms, even
				// when the removal check denied credit. Only the late swap records this path.
				_, madeLate := gate.lateLinks[sub]
				destination, err := os.Readlink(sub)
				stands := madeLate && err == nil && destination == targets[each] && swapLanded(sub)
				credited = credited && stands
				if stands {
					witnessed[each] = true
					t.Logf("LC4 PLANT %s WITNESS case=%q mode=%q target=%q path=%q sweep=%d credited=%t",
						plant, t.Name(), mode, targets[each], sub, sweeps+1, credited)
				}
			} else {
				credited = credited && swapLanded(sub)
			}
			if credited {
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
		if late && !witnessed[each] {
			t.Errorf("LC4 PLANT %s UNKNOWN case=%q mode=%q target=%q: no late link satisfied swapLanded",
				plant, t.Name(), mode, target)
			continue
		}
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
// victim of the sweep, which ends the swaps as it closes, and the bait read back after the sweep.
func sweepsRacing(t *testing.T, f *trimFixture, launch trimDeleteLauncher, planted map[string][]baitFile, deletions *int, microVM bool) func([]string, *swapGate, func()) {
	f.useVolume(steady(90))
	f.setSettings(trimSettings())
	return func(targets []string, gate *swapGate, swept func()) {
		tr := f.trimmer()
		tr.removals = gatedRemovals(startRemover(&pidGuard{}, microVM, launch), gate, swept)
		out := tr.sweep(context.Background(), *trimSettings(), steady(90)(0))
		swept()
		if os.Getenv("LC3_PLANT") != "no-deletions" {
			*deletions += out.deletions
		} else if out.deletions > 0 {
			mode := "gVisor"
			if microVM {
				mode = "microVM"
			}
			t.Logf("LC4 PLANT no-deletions WITHHELD case=%q mode=%q reported=%d accounted=%d",
				t.Name(), mode, out.deletions, *deletions)
		}
		if os.Getenv("LC3_PLANT") == "protected-gone" && len(f.protected) > 0 {
			_ = os.Remove(f.protected[0].path)
		}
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
			raceSwapsInOneSweep(t, racedVictims(f, targets), targets, 4, at, mode.name, sweepsRacing(t, f, deleter, planted, &deletions, mode.microVM))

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
	raceSwapsInOneSweep(t, racedVictims(g, targets), targets, 4, at, "microVM", sweepsRacing(t, g, following, planted, &deletions, true))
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
