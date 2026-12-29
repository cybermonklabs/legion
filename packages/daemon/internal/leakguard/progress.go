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

	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
	"github.com/cybermonklabs/legion/packages/daemon/internal/programbound"
)

var pushReadStallBound = 2 * time.Minute

func init() {
	programbound.Register(&pushReadStallBound)
}

const packSampleEvery = 5 * time.Second

type watch struct {
	start  time.Time
	at     atomic.Int64
	busy   atomic.Int32
	mu     sync.Mutex
	groups map[int]int
}

type watchKey struct{}

func watchProgress(ctx context.Context, bound time.Duration, arriving func(progressed time.Time, groups []int) time.Time) (context.Context, func()) {
	watched, cancel := context.WithCancelCause(ctx)
	w := &watch{start: time.Now(), groups: map[int]int{}}
	watched = context.WithValue(watched, watchKey{}, w)
	done := make(chan struct{})
	go func() {
		defer close(done)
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

func (w *watch) idle() time.Duration {
	if w.busy.Load() > 0 {
		return 0
	}
	return time.Since(w.start) - time.Duration(w.at.Load())
}

func (w *watch) busyWith(scan func() error) error {
	w.busy.Add(1)
	defer func() {
		w.progressed()
		w.busy.Add(-1)
	}()
	return scan()
}

func watchOf(ctx context.Context) *watch {
	w, _ := ctx.Value(watchKey{}).(*watch)
	return w
}

func progressed(ctx context.Context) {
	if w := watchOf(ctx); w != nil {
		w.progressed()
	}
}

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

func (w *watch) processGroups() []int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Collect(maps.Keys(w.groups))
}

func (w *watch) progressed() {
	now := int64(time.Since(w.start))
	for {
		at := w.at.Load()
		if at >= now || w.at.CompareAndSwap(at, now) {
			return
		}
	}
}

func (w *watch) writer(out io.Writer) io.Writer {
	return &progressWriter{out: out, w: w}
}

type progressWriter struct {
	out io.Writer
	w   *watch
}

func (p *progressWriter) Write(b []byte) (int, error) {
	p.w.progressed()
	return p.out.Write(b)
}

type stallError struct {
	bound time.Duration
}

func (e *stallError) Error() string {
	return fmt.Sprintf("the read made no progress for %s", spoken(e.bound))
}

func stalledBy(ctx context.Context) time.Duration {
	var stall *stallError
	if errors.As(context.Cause(ctx), &stall) {
		return stall.bound
	}
	return 0
}

func stalledFor(err error) time.Duration {
	var stop *stoppedError
	if errors.As(err, &stop) {
		return stop.stalled
	}
	return 0
}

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

func (g *Guard) readRecords(ctx context.Context, req PushRequest, read *pushRead, emit func(Record) error) error {
	return g.watched(ctx, req, func(reading context.Context) error {
		w := watchOf(reading)
		return g.pushRecords(reading, req, read, func(record Record) error {
			return w.busyWith(func() error { return emit(record) })
		})
	})
}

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
				written[entry.Name()] = packFile{}
				continue
			}
			written[entry.Name()] = packFile{at: info.ModTime()}
			infos[entry.Name()] = info
		}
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
			held, read = heldPacks(proc, groups, recent, os.ReadDir)
			every = !read
		}
		for name, file := range written {
			file.ours = held[name]
			written[name] = file
		}
		return remembered.arriving(time.Now(), progressed, written, every)
	}
}

func packEntryInfo(entry fs.DirEntry) (os.FileInfo, bool) {
	info, err := entry.Info()
	if err != nil {
		return nil, !errors.Is(err, fs.ErrNotExist)
	}
	return info, true
}

type packFile struct {
	at   time.Time
	ours bool
}

func heldPacks(proc string, groups []int, files map[string]os.FileInfo, readDir func(string) ([]os.DirEntry, error)) (held map[string]bool, read bool) {
	processes, err := readDir(proc)
	if err != nil {
		return nil, false
	}
	unreadable := func(err error) bool { return !errors.Is(err, fs.ErrNotExist) }
	held = map[string]bool{}
	for _, process := range fault.ProcEntries(processes) {
		pid, err := strconv.Atoi(process.Name())
		if err != nil {
			continue
		}
		if group, err := syscall.Getpgid(pid); err != nil || !slices.Contains(groups, group) {
			continue
		}
		dir := proc + "/" + process.Name() + "/fd/"
		fds, err := readDir(dir)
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

type packWatch struct {
	bound      time.Duration
	owned      map[string]time.Time
	recent     map[string]bool
	progressed time.Time
}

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
