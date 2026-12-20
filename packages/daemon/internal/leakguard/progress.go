package leakguard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/legion/daemon/internal/programbound"
)

// pushReadStallBound is how long the read of what a push adds (Guard.pushRecords) goes on with no
// progress before it is stopped and the push refused as a setup failure (Guard.readPush). Progress
// is a git of the read writing to its standard output or exiting, a record reaching the rules, or a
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
// directory (packsArriving), while the read runs, besides when its bound would run out. A pack that
// appears after the read's last progress is seen at a sample while it arrives, and gone at a later
// one once it is whole (packWatch.arriving); a watch that sampled only when its bound ran out would
// miss a pack that finished just before then, and stop a read whose git still compares what it
// fetched (diff-tree -M did for about 1 s after its fetch). So any pack that lives 5 s or more
// counts, wherever its end falls; 5 s is a twenty-fourth of pushReadStallBound, and the sample is
// one read of the pack directory and a stat of each tmp_pack_* in it.
const packSampleEvery = 5 * time.Second

// watch is the watch over a read that ends the read's context once the read has made no progress
// for its bound (watchProgress). at is when the read last made progress, in nanoseconds since
// start, which the read's goroutines and its children's output copies write and the watch's own
// goroutine reads; busy counts the records the rules are scanning, a time that is the guard's own
// and never a stall (watch.busyWith).
type watch struct {
	start time.Time
	at    atomic.Int64
	busy  atomic.Int32
}

// watchKey is the key a watched context holds its watch under.
type watchKey struct{}

// watchProgress is ctx under a watch that ends it, with a *stallError as its cause, once the read
// made under it has made no progress for bound: no git of the read has written to its standard
// output or exited (Guard.run, Guard.readOutput), nothing has called progressed with it, no record
// has been with the rules, and arriving, where it is not nil, has answered no later time, for
// bound. arriving is asked at least every packSampleEvery while the read runs, and told when the
// read last made progress of its own; for a push it answers when a pack arriving in the repository
// was last written, or the time of the sample where one has finished since the last sample with
// no progress between (packsArriving). The end stops every git of the read through its process
// group, a lazy fetch and its transport among them. The read waits on one git at a time, so the
// time since the last progress is how long the git it waits on has gone unanswered. The stop it
// answers ends the watch, and the caller calls it once the read is over.
func watchProgress(ctx context.Context, bound time.Duration, arriving func(progressed time.Time) time.Time) (context.Context, func()) {
	watched, cancel := context.WithCancelCause(ctx)
	w := &watch{start: time.Now()}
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
			quiet := w.idle()
			if arriving != nil {
				if at := arriving(w.start.Add(time.Duration(w.at.Load()))); at.After(packed) {
					packed = at
				}
			}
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

// readPush is Guard.pushRecords under a watch (watchProgress) of pushReadStallBound, the packs
// arriving in the repository counted as progress (packsArriving), and the time a record is with
// the rules never counted as a stall (watch.busyWith). The repository's pack directory is read
// once, before the watch starts, under ctx alone; a push of deletions alone reads nothing of the
// repository, so it runs no git there and no watch. A read the watch ended fails with what its
// failure says, after the stall said (stallWhy), whatever that failure is: a git the watch
// stopped, or one started after the stop, which exec refuses to start. Any other failure, a stop
// by the caller's deadline among them, is answered as it is.
func (g *Guard) readPush(ctx context.Context, req PushRequest, not string, objects []string, parent parentHistory, emit func(Record) error) error {
	if !slices.ContainsFunc(req.Updates, func(update Update) bool { return !update.deletion() }) {
		return g.pushRecords(ctx, req, not, objects, parent, emit)
	}
	packs, err := g.git(ctx, req.Dir, "rev-parse", "--path-format=absolute", "--git-path", "objects/pack")
	if err != nil {
		return err
	}
	bound := ownBound(g.pushReadStallBound, &pushReadStallBound)
	read, stop := watchProgress(ctx, bound, packsArriving(strings.TrimSuffix(packs, "\n"), bound))
	w := watchOf(read)
	err = g.pushRecords(read, req, not, objects, parent, func(record Record) error {
		return w.busyWith(func() error { return emit(record) })
	})
	stop()
	if stalled := stalledBy(read); err != nil && stalled > 0 {
		return fmt.Errorf("%s: %w", g.stallWhy(ctx, req.Dir, stalled), err)
	}
	return err
}

// packsArriving is, for the watch over the read of a push, packWatch.arriving over the pack
// directory packs, read at each sample (packSampleEvery): its tmp_pack_* files, the packs git is
// receiving there (git index-pack writes the pack a fetch receives to tmp_pack_* as it arrives),
// and when each was last written. A directory that cannot be read answers the zero time. Only the
// watch's goroutine samples.
func packsArriving(packs string, bound time.Duration) func(progressed time.Time) time.Time {
	remembered := &packWatch{bound: bound}
	return func(progressed time.Time) time.Time {
		entries, err := os.ReadDir(packs)
		if err != nil {
			return time.Time{}
		}
		written := map[string]time.Time{}
		for _, entry := range entries {
			if !strings.HasPrefix(entry.Name(), "tmp_pack_") {
				continue
			}
			// A file whose time cannot be read counts as there, written at no time.
			var at time.Time
			if info, err := entry.Info(); err == nil {
				at = info.ModTime()
			}
			written[entry.Name()] = at
		}
		return remembered.arriving(time.Now(), progressed, written)
	}
}

// packWatch is what the watch over a read remembers of the packs arriving between its samples: the
// tmp_pack_* files the last sample found written within bound, and the read's last progress at
// that sample.
type packWatch struct {
	bound      time.Duration
	recent     map[string]bool
	progressed time.Time
}

// arriving is, at now, given progressed, when the read last made progress of its own, and written,
// the tmp_pack_* files of the pack directory and when each was last written, the time a pack
// arriving there was last written; or now, where a file the last sample found written within the
// bound is gone, and the read has made no progress since that sample. A fetch still receiving is
// progress, though the git that asked for the object answers nothing until the pack is whole; once
// it is, index-pack renames it to pack-<hash>.pack, and a git that compares what it fetched, as the
// rename detection of a listing does (Guard.fileLines), can still print nothing for a while, so the
// sample that finds the pack gone starts the bound again. Progress since the last sample ends the
// quiet stretch that sample's files belonged to, so they are forgotten. A finished pack, pack-*, is
// not read: in an object store several worktrees share, some other fetch writes one every few
// seconds, and the watch would never stop. Another worktree's fetch into a shared store still
// writes its own tmp_pack_*, and so delays a stop for as long as that fetch runs, and a bound: a
// delay, not a hang. A time ahead of now says nothing, so a file written with a clock ahead of this
// one holds nothing up.
func (p *packWatch) arriving(now, progressed time.Time, written map[string]time.Time) time.Time {
	if !progressed.Equal(p.progressed) {
		p.recent = nil
	}
	var newest time.Time
	recent := map[string]bool{}
	for name, at := range written {
		if at.After(now) {
			continue
		}
		if at.After(newest) {
			newest = at
		}
		if now.Sub(at) < p.bound {
			recent[name] = true
		}
	}
	finished := false
	for name := range p.recent {
		if _, there := written[name]; !there {
			finished = true
			break
		}
	}
	p.recent, p.progressed = recent, progressed
	if finished {
		return now
	}
	return newest
}

// stallWhy is what a read of a push that its watch stopped says first (Guard.readPush): in a
// partial clone, that the clone's promisor remote sent nothing for bound, since a read of the
// repository's own objects reaches no other remote, git fetches each object the clone lacks from
// it, and no pack arrived (packsArriving), and what to do: `git ls-remote <remote>` waits on the
// same first answer the stalled fetch waited on, so it shows whether the remote answers, and the
// push can be made again once it does. Elsewhere, that no git of the read answered for bound.
func (g *Guard) stallWhy(ctx context.Context, dir string, bound time.Duration) string {
	remotes := g.promisorRemotes(ctx, dir)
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

// promisorRemotes are the promisor remotes of the repository in dir, the remotes a git there
// fetches an object the repository lacks from, in the order git asks them (git 2.47.3): each
// remote whose remote.<name>.promisor git reads as true or that has a remote.<name>.partialCloneFilter,
// in the configuration's order, then the one extensions.partialClone names, which git asks last
// even where it is also such a remote. They are read with `git config` under ctx, the caller's,
// which the watch's stop does not end, and under the guard's environment less GIT_CONFIG, as the
// push reads its configuration (Guard.pushConfiguration). None, where the repository is no partial
// clone or the reads fail: the caller then names no remote.
func (g *Guard) promisorRemotes(ctx context.Context, dir string) []string {
	config := func(args ...string) (string, error) {
		return g.gitFed(ctx, child{dir: dir, inherit: withoutConfigFile}, nil, append([]string{"config"}, args...)...)
	}
	var remotes []string
	// --type=bool-or-str has git read a promisor setting as it reads a boolean, a key with no value
	// as true and an empty one as false, and leaves a filter as it is: any filter makes its remote
	// a promisor. git exits 1 where no key matches.
	if out, err := config("--null", "--type=bool-or-str", "--get-regexp", `^remote\..+\.(promisor|partialclonefilter)$`); err == nil {
		for entry := range strings.SplitSeq(out, "\x00") {
			key, value, _ := strings.Cut(entry, "\n")
			rest, ok := strings.CutPrefix(key, "remote.")
			if !ok {
				continue
			}
			name, promisor := strings.CutSuffix(rest, ".promisor")
			if !promisor {
				if name, ok = strings.CutSuffix(rest, ".partialclonefilter"); !ok {
					continue
				}
			}
			if (!promisor || value == "true") && !slices.Contains(remotes, name) {
				remotes = append(remotes, name)
			}
		}
	}
	if out, err := config("--get", "extensions.partialclone"); err == nil {
		if named := strings.TrimSpace(out); named != "" {
			remotes = append(slices.DeleteFunc(remotes, func(remote string) bool { return remote == named }), named)
		}
	}
	return remotes
}
