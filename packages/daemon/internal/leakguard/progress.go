package leakguard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/legion/daemon/internal/programbound"
)

// pushReadStallBound is how long the read of what a push adds (Guard.pushRecords) goes on with no
// progress before it is stopped and the push refused as a setup failure (Guard.readPush). Progress
// is a git of the read writing to its standard output or exiting, a record reaching the rules, or a
// pack git is receiving into the repository growing (watchProgress). In a partial clone a git of
// the read fetches each object the clone lacks from the clone's promisor remote, and that fetch has
// no bound of its own over a file or ssh transport, nor over HTTPS unless http.lowSpeedLimit is
// set: a promisor that takes the connection and never answers would hold the push until a signal.
// It bounds each wait rather than the whole read because the whole read grows with the push, a
// commit and a fetched blob at a time, while each wait does not. In fresh blobless clones of
// cybermonklabs/legion, on a machine at a load of about 1,200 on 8 cores, the read of one commit
// took 9 min 36 s (8a9540682d8, 1,860 files, 372 fetches) and had not ended after 59 min 37 s
// (b8d5819464c, 2,142 files, 2,078 fetches by then), while the longest time with no progress was
// 7.6 s in the first and the longest fetch 15.8 s in the second. A whole-read bound those pushes
// pass would hold a stalled one for over an hour; this one is more than seven times the longest
// wait measured.
var pushReadStallBound = 2 * time.Minute

func init() {
	programbound.Register(&pushReadStallBound)
}

// progress is the watch over a read that ends the read's context once the read has made no
// progress for its bound (watchProgress). at is when the read last made progress, in nanoseconds
// since start, which the read's goroutines and its children's output copies write and the watch's
// own goroutine reads; busy counts the records the rules are scanning, a time that is the guard's
// own and never a stall.
type progress struct {
	start time.Time
	at    atomic.Int64
	busy  atomic.Int32
}

// progressKey is the key a watched context holds its progress under.
type progressKey struct{}

// watchProgress is ctx under a watch that ends it, with a *stallError as its cause, once the read
// made under it has made no progress for bound: no git of the read has written to its standard
// output or exited (Guard.run, Guard.readOutput), nothing has called moved with it, no record has
// been with the rules, and arriving, where it is not nil, answers no later time, for bound. The end
// stops every git of the read through its process group, a lazy fetch and its transport among
// them. The read waits on one git at a time, so the time since the last progress is how long the
// git it waits on has gone unanswered. arriving is asked only once the rest has been quiet for
// bound. The stop it answers ends the watch, and the caller calls it once the read is over.
func watchProgress(ctx context.Context, bound time.Duration, arriving func() time.Time) (context.Context, func()) {
	watched, cancel := context.WithCancelCause(ctx)
	p := &progress{start: time.Now()}
	watched = context.WithValue(watched, progressKey{}, p)
	done := make(chan struct{})
	go func() {
		defer close(done)
		timer := time.NewTimer(bound)
		defer timer.Stop()
		for {
			select {
			case <-watched.Done():
				return
			case <-timer.C:
			}
			idle := p.idle()
			if idle >= bound && arriving != nil {
				if at := arriving(); !at.IsZero() {
					idle = max(0, min(idle, time.Since(at)))
				}
			}
			if idle >= bound {
				cancel(&stallError{bound: bound})
				return
			}
			timer.Reset(bound - idle)
		}
	}()
	return watched, func() {
		cancel(nil)
		<-done
	}
}

// idle is how long the read has gone with no progress of its own: none while a record is with the
// rules.
func (p *progress) idle() time.Duration {
	if p.busy.Load() > 0 {
		return 0
	}
	return time.Since(p.start) - time.Duration(p.at.Load())
}

// watchOf is the watch over ctx (watchProgress), and nil where there is none.
func watchOf(ctx context.Context) *progress {
	p, _ := ctx.Value(progressKey{}).(*progress)
	return p
}

// moved tells the watch over ctx, where there is one, that the read made progress.
func moved(ctx context.Context) {
	if p := watchOf(ctx); p != nil {
		p.moved()
	}
}

// moved marks the read's progress now. Two goroutines can mark it at once, so the later time is
// kept, never the one stored last.
func (p *progress) moved() {
	now := int64(time.Since(p.start))
	for {
		at := p.at.Load()
		if at >= now || p.at.CompareAndSwap(at, now) {
			return
		}
	}
}

// writer is w, a writer of a child's output, as a writer that tells p of each write before it
// passes the write on. It is a pointer, so that one of them given as both a child's standard output
// and its standard error is still one writer, which exec.Cmd copies both through one pipe to.
func (p *progress) writer(w io.Writer) io.Writer {
	return &progressWriter{w: w, p: p}
}

// progressWriter is a writer of a child's output under a watch (progress.writer).
type progressWriter struct {
	w io.Writer
	p *progress
}

func (w *progressWriter) Write(b []byte) (int, error) {
	w.p.moved()
	return w.w.Write(b)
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
// arriving in the repository counted as progress (Guard.packsArriving), and the time a record is
// with the rules never counted as a stall. A read whose git the watch stopped fails with what that
// git's stop says, after the stall said (stallWhy); any other failure, a stop by the caller's
// deadline among them, is answered as it is.
func (g *Guard) readPush(ctx context.Context, req PushRequest, not string, objects []string, parent parentHistory, emit func(Record) error) error {
	bound := ownBound(g.stallBound, &pushReadStallBound)
	read, stop := watchProgress(ctx, bound, g.packsArriving(ctx, req.Dir, bound))
	p := watchOf(read)
	err := g.pushRecords(read, req, not, objects, parent, func(record Record) error {
		p.busy.Add(1)
		defer func() {
			p.moved()
			p.busy.Add(-1)
		}()
		return emit(record)
	})
	stop()
	if stalled := stalledFor(err); stalled > 0 {
		return fmt.Errorf("%s: %w", g.stallWhy(ctx, req.Dir, stalled), err)
	}
	return err
}

// packsArriving is, for the watch over the read of a push from the repository in dir, the time a
// pack git is receiving into the repository was last written, and the zero time where none is: the
// fetch of an object a partial clone lacks writes the pack it receives to objects/pack/tmp_pack_*
// as it arrives (git index-pack), so a fetch still receiving is progress, though the git that asked
// for the object answers nothing until the pack is whole. The pack directory is read with `git
// rev-parse --git-path objects/pack` at the first ask, under bound and ctx, the caller's, so that
// read is no progress of the read's own. Only the watch's goroutine asks.
func (g *Guard) packsArriving(ctx context.Context, dir string, bound time.Duration) func() time.Time {
	var packs string
	var asked bool
	return func() time.Time {
		if !asked {
			asked = true
			bounded, cancel := context.WithTimeout(ctx, bound)
			out, err := g.git(bounded, dir, "rev-parse", "--git-path", "objects/pack")
			cancel()
			if err != nil {
				return time.Time{}
			}
			packs = strings.TrimSuffix(out, "\n")
			if !filepath.IsAbs(packs) {
				packs = filepath.Join(dir, packs)
			}
		}
		if packs == "" {
			return time.Time{}
		}
		entries, err := os.ReadDir(packs)
		if err != nil {
			return time.Time{}
		}
		var newest time.Time
		for _, entry := range entries {
			if !strings.HasPrefix(entry.Name(), "tmp_pack_") {
				continue
			}
			if info, err := entry.Info(); err == nil && info.ModTime().After(newest) {
				newest = info.ModTime()
			}
		}
		return newest
	}
}

// stallWhy is what a read of a push that its watch stopped says first (Guard.readPush): in a
// partial clone, that the clone's promisor remote sent nothing for bound, since a read of the
// repository's own objects reaches no other remote, git fetches each object the clone lacks from
// it, and no pack arrived (Guard.packsArriving); elsewhere, that no git of the read answered for
// bound.
func (g *Guard) stallWhy(ctx context.Context, dir string, bound time.Duration) string {
	remotes := g.promisorRemotes(ctx, dir, bound)
	for i, remote := range remotes {
		remotes[i] = shownText(remote)
	}
	switch len(remotes) {
	case 0:
		return fmt.Sprintf("no git of the read answered for %s", spoken(bound))
	case 1:
		return fmt.Sprintf("this partial clone's promisor remote, %s, which git fetches each object the clone lacks from, sent nothing for %s", remotes[0], spoken(bound))
	}
	return fmt.Sprintf("this partial clone's promisor remotes, %s, which git fetches each object the clone lacks from, sent nothing for %s", strings.Join(remotes, ", "), spoken(bound))
}

// promisorRemotes are the promisor remotes of the repository in dir, the remotes a git there
// fetches an object the repository lacks from, in the order git asks them: the one
// extensions.partialClone names, then each remote whose remote.<name>.promisor git reads as true,
// in the configuration's order, each once. They are read with `git config` under bound, whatever
// the caller's context has come to, and under the guard's environment less GIT_CONFIG, as the push
// reads its configuration (Guard.pushConfiguration). None, where the repository is no partial
// clone or the reads fail: the caller then names no remote.
func (g *Guard) promisorRemotes(ctx context.Context, dir string, bound time.Duration) []string {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bound)
	defer cancel()
	config := func(args ...string) (string, error) {
		return g.gitFed(ctx, child{dir: dir, inherit: withoutConfigFile}, nil, append([]string{"config"}, args...)...)
	}
	var remotes []string
	if out, err := config("--get", "extensions.partialclone"); err == nil && strings.TrimSpace(out) != "" {
		remotes = append(remotes, strings.TrimSpace(out))
	}
	// --type=bool has git read each value as it reads a boolean: a key with no value as true, an
	// empty one as false.
	out, err := config("--null", "--type=bool", "--get-regexp", `^remote\..+\.promisor$`)
	if err != nil {
		return remotes
	}
	for entry := range strings.SplitSeq(out, "\x00") {
		key, value, _ := strings.Cut(entry, "\n")
		name, ok := strings.CutPrefix(key, "remote.")
		name = strings.TrimSuffix(name, ".promisor")
		if ok && value == "true" && !slices.Contains(remotes, name) {
			remotes = append(remotes, name)
		}
	}
	return remotes
}
