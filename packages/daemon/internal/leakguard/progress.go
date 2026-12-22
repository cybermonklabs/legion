package leakguard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/programbound"
)

// pushReadStallBound is how long the read of what a push adds, its prefetch (Guard.prefetch) and
// its records (Guard.pushRecords), goes on with no progress before it is stopped and the push
// refused as a setup failure (Guard.watched). Progress is a git of the read writing to its
// standard output or exiting, a record reaching the rules, or a
// pack arriving in the repository being written or finishing (watchProgress). In a partial clone a
// git of the read fetches each object the clone lacks from the clone's promisor remote, and that
// fetch has no bound of its own over a file or ssh transport, nor over HTTPS unless
// http.lowSpeedLimit is set: a promisor that takes the connection and never answers would hold the
// push until a signal. It bounds each wait rather than the whole read because the whole read grows
// with the push, a commit and a fetched blob at a time, while each wait does not. In fresh blobless
// clones of cybermonklabs/legion, on a machine at a load of about 1,200 on 8 cores, the read of one
// commit took 9 min 36 s (8a9540682d8, 1,860 files, 372 fetches) and had not ended after 59 min 37 s
// (b8d5819464c, 2,142 files, 2,078 fetches by then), while the longest time with no progress was
// 7.6 s in the first and the longest fetch 15.8 s in the second. A whole-read bound those pushes
// pass would hold a stalled one for over an hour; this one is more than seven times the longest
// wait measured.
var pushReadStallBound = 2 * time.Minute

func init() {
	programbound.Register(&pushReadStallBound)
}

// packSampleEvery is how often the watch over a read samples arriving, for a push the pack
// directory (packsArriving), while the read runs, besides when its bound would run out. A pack of
// the read's own that appears after the read's last progress is seen at a sample while it arrives,
// and gone at a later one once it is whole (packWatch.arriving); a watch that sampled only when its
// bound ran out would miss a pack that finished just before then, and stop a read whose git still
// compares what it fetched (diff-tree -M did for about 1 s after its fetch). So a pack that a
// sample finds held by the read and a later sample finds gone counts, wherever its end falls; 5 s
// is a twenty-fourth of pushReadStallBound. A sample is one read of the pack directory and a stat
// of each tmp_pack_* in it, and where one was written within the bound and a git of the read runs,
// a getpgid of each process /proc lists and a read of the open files of those in the read's groups
// (heldPacks): about 12,000 getpgid calls on a host of 12,000 processes.
const packSampleEvery = 5 * time.Second

// watch is the watch over a read that ends the read's context once the read has made no progress
// for its bound (watchProgress). at is when the read last made progress, in nanoseconds since
// start, which the read's goroutines and its children's output copies write and the watch's own
// goroutine reads; busy counts the records the rules are scanning, a time that is the guard's own
// and never a stall (watch.busyWith); groups counts, by process group, the gits of the read running
// now (joined), each the first process of a group of its own (procgroup.Configure).
type watch struct {
	start  time.Time
	at     atomic.Int64
	busy   atomic.Int32
	mu     sync.Mutex
	groups map[int]int
}

// watchKey is the key a watched context holds its watch under.
type watchKey struct{}

// watchProgress is ctx under a watch that ends it, with a *stallError as its cause, once the read
// made under it has made no progress for bound: no git of the read has written to its standard
// output or exited (Guard.run, Guard.readOutput), nothing has called progressed with it, no record
// has been with the rules, and arriving, where it is not nil, has answered no later time, for
// bound. arriving is asked at least every packSampleEvery while the read runs, and told when the
// read last made progress of its own and the process groups of the read's gits running then
// (joined); for a push it answers when a pack one of those groups is receiving into the repository
// was last written, or the time of the sample where one has finished since the last sample with
// no progress between (packsArriving). The end stops every git of the read through its process
// group, a lazy fetch and its transport among them. The read waits on one git at a time, so the
// time since the last progress is how long the git it waits on has gone unanswered. The stop it
// answers ends the watch, and the caller calls it once the read is over.
func watchProgress(ctx context.Context, bound time.Duration, arriving func(progressed time.Time, groups []int) time.Time) (context.Context, func()) {
	watched, cancel := context.WithCancelCause(ctx)
	w := &watch{start: time.Now(), groups: map[int]int{}}
	watched = context.WithValue(watched, watchKey{}, w)
	done := make(chan struct{})
	go func() {
		defer close(done)
		// every is the longest the watch sleeps; packed is the latest progress arriving answered.
		every := bound
		if arriving != nil {
			every = packSampleEvery
		}
		var packed time.Time
		timer := time.NewTimer(min(every, bound))
		defer timer.Stop()
		for {
			select {
			case <-watched.Done():
				return
			case <-timer.C:
			}
			if arriving != nil {
				if at := arriving(w.start.Add(time.Duration(w.at.Load())), w.processGroups()); at.After(packed) {
					packed = at
				}
			}
			// Read after the sample, which can take a while, so progress made during it counts.
			quiet := w.idle()
			if !packed.IsZero() {
				quiet = max(0, min(quiet, time.Since(packed)))
			}
			if quiet >= bound {
				cancel(&stallError{bound: bound})
				return
			}
			timer.Reset(min(every, bound-quiet))
		}
	}()
	return watched, func() {
		cancel(nil)
		<-done
	}
}

// idle is how long the read has gone with no progress of its own: none while a record is with the
// rules.
func (w *watch) idle() time.Duration {
	if w.busy.Load() > 0 {
		return 0
	}
	return time.Since(w.start) - time.Duration(w.at.Load())
}

// busyWith runs scan, a record's time with the rules, as the guard's own: no quiet while it runs,
// and its end is progress, marked before busy falls so the watch never reads the scan's time as
// quiet.
func (w *watch) busyWith(scan func() error) error {
	w.busy.Add(1)
	defer func() {
		w.progressed()
		w.busy.Add(-1)
	}()
	return scan()
}

// watchOf is the watch over ctx (watchProgress), and nil where there is none.
func watchOf(ctx context.Context) *watch {
	w, _ := ctx.Value(watchKey{}).(*watch)
	return w
}

// progressed tells the watch over ctx, where there is one, that the read made progress.
func progressed(ctx context.Context) {
	if w := watchOf(ctx); w != nil {
		w.progressed()
	}
}

// joined tells the watch over ctx, where there is one, that a git of the read runs as the first
// process of process group group, until the function it answers is called, once that git has
// ended.
func joined(ctx context.Context, group int) func() {
	w := watchOf(ctx)
	if w == nil {
		return func() {}
	}
	w.mu.Lock()
	w.groups[group]++
	w.mu.Unlock()
	return func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.groups[group]--; w.groups[group] <= 0 {
			delete(w.groups, group)
		}
	}
}

// processGroups are the process groups of the read's gits running now (joined).
func (w *watch) processGroups() []int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Collect(maps.Keys(w.groups))
}

// progressed marks the read's progress now. Two goroutines can mark it at once, so the later time
// is kept, never the one stored last.
func (w *watch) progressed() {
	now := int64(time.Since(w.start))
	for {
		at := w.at.Load()
		if at >= now || w.at.CompareAndSwap(at, now) {
			return
		}
	}
}

// writer is out, a writer of a child's output, as a writer that tells w of each write before it
// passes the write on. It is a pointer, so that one of them given as both a child's standard output
// and its standard error is still one writer, which exec.Cmd copies both through one pipe to.
func (w *watch) writer(out io.Writer) io.Writer {
	return &progressWriter{out: out, w: w}
}

// progressWriter is a writer of a child's output under a watch (watch.writer).
type progressWriter struct {
	out io.Writer
	w   *watch
}

func (p *progressWriter) Write(b []byte) (int, error) {
	p.w.progressed()
	return p.out.Write(b)
}

// stallError is the cause of a context a watch ended (watchProgress): the read made no progress
// for bound.
type stallError struct {
	bound time.Duration
}

func (e *stallError) Error() string {
	return fmt.Sprintf("the read made no progress for %s", spoken(e.bound))
}

// stalledBy is the bound of the watch that ended ctx (watchProgress), and 0 where no watch ended
// it.
func stalledBy(ctx context.Context) time.Duration {
	var stall *stallError
	if errors.As(context.Cause(ctx), &stall) {
		return stall.bound
	}
	return 0
}

// stalledFor is the bound of the watch that stopped the git err says was stopped, and 0 where err
// holds no git's stop by a watch (stoppedError.stalled).
func stalledFor(err error) time.Duration {
	var stop *stoppedError
	if errors.As(err, &stop) {
		return stop.stalled
	}
	return 0
}

// watched runs read, a read of what req adds, under a watch (watchProgress) of pushReadStallBound,
// the packs arriving in the repository counted as progress (packsArriving): the prefetch of the
// files the push is read from (Guard.prefetch) and the read of its records (Guard.readRecords).
// The repository's pack directory is read once, before the watch starts, under ctx alone; a push of
// deletions alone reads nothing of the repository, so it runs no git there. A read the watch ended
// fails with what its failure says, after the stall said (stallWhy), whatever that failure is: a
// git the watch stopped, or one started after the stop, which exec refuses to start. Any other
// failure, a stop by the caller's deadline among them, is answered as it is.
func (g *Guard) watched(ctx context.Context, req PushRequest, read func(context.Context) error) error {
	bound := ownBound(g.pushReadStallBound, &pushReadStallBound)
	var arriving func(time.Time, []int) time.Time
	if req.addsObjects() {
		packs, err := g.git(ctx, req.Dir, "rev-parse", "--path-format=absolute", "--git-path", "objects/pack")
		if err != nil {
			return err
		}
		arriving = packsArriving("/proc", strings.TrimSuffix(packs, "\n"), bound)
	}
	reading, stop := watchProgress(ctx, bound, arriving)
	err := read(reading)
	stop()
	if stalled := stalledBy(reading); err != nil && stalled > 0 {
		return fmt.Errorf("%s: %w", g.stallWhy(ctx, req.Dir, stalled), err)
	}
	return err
}

// readRecords is Guard.pushRecords under a watch (Guard.watched), the time a record is with the
// rules never counted as a stall (watch.busyWith).
func (g *Guard) readRecords(ctx context.Context, req PushRequest, read *pushRead, emit func(Record) error) error {
	return g.watched(ctx, req, func(reading context.Context) error {
		w := watchOf(reading)
		return g.pushRecords(reading, req, read, func(record Record) error {
			return w.busyWith(func() error { return emit(record) })
		})
	})
}

// packsArriving is, for the watch over the read of a push, packWatch.arriving over the pack
// directory packs, read at each sample (packSampleEvery): its tmp_pack_* files, the packs git is
// receiving there (git index-pack writes the pack a fetch receives to tmp_pack_* as it arrives),
// when each was last written, and whether a process of the read's process groups holds it open
// (heldPacks), read from proc, the system's /proc. In an object store several worktrees share,
// other worktrees' fetches write tmp_pack_* files of their own there, a blobless clone of 45
// worktrees about one in each 6 s, so only a file the read's own index-pack holds is the read's.
// Where proc cannot be read, as on a system that has none, every tmp_pack_* counts, and another
// worktree's fetch can then hold up a stop for as long as such fetches keep coming. A file gone
// between the directory's read and its own is gone at this sample. A directory that cannot be read
// answers the zero time. Only the watch's goroutine samples.
func packsArriving(proc, packs string, bound time.Duration) func(progressed time.Time, groups []int) time.Time {
	remembered := &packWatch{bound: bound}
	_, err := os.ReadDir(proc + "/self/fd")
	procfs := err == nil
	return func(progressed time.Time, groups []int) time.Time {
		entries, err := os.ReadDir(packs)
		if err != nil {
			return time.Time{}
		}
		written := map[string]packFile{}
		infos := map[string]os.FileInfo{}
		for _, entry := range entries {
			if !strings.HasPrefix(entry.Name(), "tmp_pack_") {
				continue
			}
			info, there := packEntryInfo(entry)
			if !there {
				continue
			}
			if info == nil {
				// A file whose time cannot be read counts as there, written at no time.
				written[entry.Name()] = packFile{}
				continue
			}
			written[entry.Name()] = packFile{at: info.ModTime()}
			infos[entry.Name()] = info
		}
		// Only a file written within the bound can hold the watch, so only such a file is looked
		// for among the read's processes' open files. They are read too where the last sample
		// counted a pack, so that a pack gone since gives an end only where they still cannot be
		// read or the pack was the read's own (packWatch.arriving).
		listed := time.Now()
		recent := map[string]os.FileInfo{}
		for name, info := range infos {
			if at := info.ModTime(); !at.After(listed) && listed.Sub(at) < bound {
				recent[name] = info
			}
		}
		held, every := map[string]bool{}, !procfs
		if procfs && len(groups) > 0 && (len(recent) > 0 || len(remembered.recent) > 0) {
			var read bool
			held, read = heldPacks(proc, groups, recent)
			every = !read
		}
		for name, file := range written {
			file.ours = held[name]
			written[name] = file
		}
		return remembered.arriving(time.Now(), progressed, written, every)
	}
}

// packEntryInfo is the FileInfo of a pack directory entry, and whether it is still there: a file
// gone between the directory's read and its own is not there. A file whose time cannot be read
// counts as there with a nil info.
func packEntryInfo(entry fs.DirEntry) (os.FileInfo, bool) {
	info, err := entry.Info()
	if err != nil {
		return nil, !errors.Is(err, fs.ErrNotExist)
	}
	return info, true
}

// packFile is a tmp_pack_* file as a sample finds it: when it was last written, and whether a
// process of the read's groups holds it open (packsArriving).
type packFile struct {
	at   time.Time
	ours bool
}

// heldPacks are those of files, tmp_pack_* files by name, that a process of one of groups holds
// open: a process group of a git of the read, which holds that git and what it started, the lazy
// fetch and its index-pack, which writes the pack, among them. Each process proc lists is asked its
// group (getpgid), and each one of groups read for its open files (proc/<pid>/fd); a process or a
// file that ends while it is read is passed over. read is false where proc cannot be listed, or
// the open files of a process of groups cannot be read for another cause than its end: what such a
// process holds is not known.
func heldPacks(proc string, groups []int, files map[string]os.FileInfo) (held map[string]bool, read bool) {
	processes, err := os.ReadDir(proc)
	if err != nil {
		return nil, false
	}
	unreadable := func(err error) bool { return !errors.Is(err, fs.ErrNotExist) }
	held = map[string]bool{}
	for _, process := range processes {
		pid, err := strconv.Atoi(process.Name())
		if err != nil {
			continue
		}
		if group, err := syscall.Getpgid(pid); err != nil || !slices.Contains(groups, group) {
			continue
		}
		dir := proc + "/" + process.Name() + "/fd/"
		fds, err := os.ReadDir(dir)
		if err != nil {
			if unreadable(err) {
				return nil, false
			}
			continue
		}
		for _, fd := range fds {
			info, err := os.Stat(dir + fd.Name())
			if err != nil {
				if unreadable(err) {
					return nil, false
				}
				continue
			}
			for name, file := range files {
				if os.SameFile(info, file) {
					held[name] = true
				}
			}
		}
	}
	return held, true
}

// packWatch is what the watch over a read remembers of the packs arriving between its samples: the
// read's own tmp_pack_* files a sample found held and still there, each with its last write that a
// sample found it held at (owned); the packs the last sample counted written within bound, each
// with whether it was owned (recent); and the read's last progress at the last sample.
type packWatch struct {
	bound      time.Duration
	owned      map[string]time.Time
	recent     map[string]bool
	progressed time.Time
}

// arriving is, at now, given progressed, when the read last made progress of its own, and written,
// the tmp_pack_* files of the pack directory, when each was last written and whether a process of
// the read's holds it, the time a pack of the read's own arriving there was last written; or now,
// where one the last sample counted written within the bound is gone, and the read has made no
// progress since that sample. A fetch still receiving is progress, though the git that asked for
// the object answers nothing until the pack is whole; once it is, index-pack closes it, writes the
// pack's .promisor and renames it to pack-<hash>.pack, and a git that compares what it fetched, as
// the rename detection of a listing does (Guard.fileLines), can still print nothing for a while, so
// the sample that finds the pack gone starts the bound again. A pack of the read's own that is
// closed and not yet renamed stays the read's, at its last write a sample found held, so a sample
// between the close and the rename loses no end. Progress since the last sample ends the quiet
// stretch that sample's files belonged to, so they are forgotten. A file another process holds is
// no progress, nor is a finished pack, pack-*, which is not read: in an object store several
// worktrees share, other fetches write both every few seconds, and the watch would never stop.
// Where every is true, as where /proc cannot be read, every file counts at this sample at its own
// last write, a pack of the read's own among them, but none becomes the read's own, and a file it
// alone counted gives no end once a sample can tell. A time ahead of now says nothing, so a file
// written with a clock ahead of this one holds nothing up.
func (p *packWatch) arriving(now, progressed time.Time, written map[string]packFile, every bool) time.Time {
	if !progressed.Equal(p.progressed) {
		p.recent = nil
	}
	owned := map[string]time.Time{}
	var newest time.Time
	recent := map[string]bool{}
	for name, file := range written {
		future := file.at.After(now)
		at, was := p.owned[name]
		switch {
		case file.ours && !future:
			at = file.at
			owned[name] = at
		case was:
			owned[name] = at
			if every && !future && file.at.After(at) {
				at = file.at
			}
		case every && !future:
			at = file.at
		default:
			continue
		}
		if at.After(newest) {
			newest = at
		}
		if now.Sub(at) < p.bound {
			_, confirmed := owned[name]
			recent[name] = confirmed
		}
	}
	finished := false
	for name, confirmed := range p.recent {
		if _, there := written[name]; !there && (confirmed || every) {
			finished = true
			break
		}
	}
	p.owned, p.recent, p.progressed = owned, recent, progressed
	if finished {
		return now
	}
	return newest
}

// stallWhy is what a read of a push that its watch stopped says first (Guard.watched): in a
// partial clone, that the clone's promisor remote sent nothing for bound, since a read of the
// repository's own objects reaches no other remote, git fetches each object the clone lacks from
// it, and no pack arrived (packsArriving), and what to do: `git ls-remote <remote>` waits on the
// same first answer the stalled fetch waited on, so it shows whether the remote answers, and the
// push can be made again once it does. Elsewhere, or where the configuration cannot be read
// (Guard.promisorRemotes), that no git of the read answered for bound. ctx is the caller's, which
// the watch's stop does not end.
func (g *Guard) stallWhy(ctx context.Context, dir string, bound time.Duration) string {
	remotes, _ := g.promisorRemotes(ctx, dir)
	for i, remote := range remotes {
		remotes[i] = shownText(remote)
	}
	switch len(remotes) {
	case 0:
		return fmt.Sprintf("no git of the read answered for %s", spoken(bound))
	case 1:
		return fmt.Sprintf("this partial clone's promisor remote, %s, which git fetches each object the clone lacks from, sent nothing for %s; `git ls-remote %s` shows whether it answers, and the push can be made again once it does", remotes[0], spoken(bound), remotes[0])
	}
	return fmt.Sprintf("this partial clone's promisor remotes, %s, which git fetches each object the clone lacks from, sent nothing for %s; the push can be made again once they answer", strings.Join(remotes, ", "), spoken(bound))
}
