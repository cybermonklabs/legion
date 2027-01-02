package duties

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

const (
	passEvery      = 5 * time.Minute
	stepLimit      = 10 * time.Second
	atOnce         = 16
	logTriesAtMost = 64

	wholeListFor = time.Minute
	wantedAtOnce = 4096
)

type renewer interface {
	Renew(ctx context.Context, store *stores.Store, session string, seen lists.Seen, replaced bool) (lists.Outcome, error)
}

// Renewal renews every list that its age or the absence of its session asks for: at once when the duty is taken, and
// then every 5 minutes. A pass has to come within the hour for which a presence stands. After that nobody can tell when
// a session left, and its last renewal would be missing. A session whose presence cannot be read counts as present.
// The renewal goes on where the hub's build is refused, since the lists would end after 72 hours without it. A pass
// goes in the order of the log, so that the server loads each block of the log once. It asks once for all sessions that
// have replaced others, since most have not. Where lists are being written, it waits once for all of them and looks at
// them again, since a new login cuts the pass in its own writings.
//
// A pass ends early, and is no run of the duty, once the log has refused or not answered 64 tries since the last entry
// that it took. The rest would only wait at it, and the next pass begins with the oldest list again. What concerns one
// list alone does not count there: a copy that nobody can read, a list that is too large, or a writer that was first.
//
// After each renewal of a list that keeps such names, of these names alone, and of each handover, names looks at whether
// they still lead where they have to. What it cannot do waits for the next renewal.
//
// Each pass also calls takeOff for each session whose renewal did not fail. It takes the topics that a program may not
// follow now off its list, and says whether the log took an entry for it. A heartbeat does so sooner, but no program has
// to send one.
func Renewal(c clock.Clock, k *lists.Keeper, seen lists.Seen, names func(ctx context.Context, store *stores.Store, session string) error, takeOff func(ctx context.Context, session string) (bool, error)) Work {
	return renewal(c, takingOff{withNames{k, names}, takeOff}, seen)
}

type takingOff struct {
	renewer
	takeOff func(ctx context.Context, session string) (bool, error)
}

func (k takingOff) Renew(ctx context.Context, store *stores.Store, session string, seen lists.Seen, replaced bool) (lists.Outcome, error) {
	got, err := k.renewer.Renew(ctx, store, session, seen, replaced)
	if err != nil {
		return got, err
	}
	took, err := k.takeOff(ctx, session)
	got.LogTook = got.LogTook || took
	return got, err
}

type withNames struct {
	renewer
	names func(ctx context.Context, store *stores.Store, session string) error
}

func (k withNames) Renew(ctx context.Context, store *stores.Store, session string, seen lists.Seen, replaced bool) (lists.Outcome, error) {
	got, err := k.renewer.Renew(ctx, store, session, seen, replaced)
	if wrote := got.LogTook || got.Did != ""; err == nil && wrote && (replaced || got.Did != lists.Renewed) {
		err = k.names(ctx, store, session)
	}
	return got, err
}

func renewal(c clock.Clock, k renewer, seen lists.Seen) Work {
	var of *Held
	var next time.Time
	var left, replacing []string
	var log logTries
	return func(ctx context.Context, open func() (*stores.Store, error), held *Held) error {
		if held != of {
			of, next, left = held, c.Now(), nil
		}
		for {
			if len(left) == 0 && c.Sleep(ctx, next.Sub(c.Now())) != nil {
				return nil
			}
			store, err := open()
			if err != nil {
				return err
			}
			if len(left) == 0 {
				began := c.Now()
				sessions, err := recorded(ctx, c, store, "list")
				if err != nil {
					return err
				}
				if replacing, err = recorded(ctx, c, store, "replaced"); err != nil {
					return err
				}
				sessions = inLogOrder(ctx, sessions, func(session string) uint64 { return copyNumber(ctx, c, store, session) })
				if ctx.Err() != nil {
					return nil
				}
				next, left = began.Add(passEvery), sessions
				log.begin()
			}
			left = renewAll(ctx, c, k, seen, store, held, &log, left, replacing)
			if ctx.Err() != nil {
				return nil
			}
			if !log.ended() {
				held.ran()
			}
		}
	}
}

type logTries struct {
	mu   sync.Mutex
	lost int
}

func (l *logTries) begin() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lost = 0
}

func (l *logTries) tried(took bool, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lost == logTriesAtMost {
		return
	}
	if took {
		l.lost = 0
	}
	if errors.Is(err, lists.ErrLogTakesNothing) {
		l.lost++
	}
}

func (l *logTries) ended() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lost == logTriesAtMost
}

func renewAll(ctx context.Context, c clock.Clock, k renewer, seen lists.Seen, store *stores.Store, held *Held, log *logTries, sessions, replacing []string) []string {
	var failures failures
	renew := func(sessions []string) (left, open []string) {
		reached, errs := make([]bool, len(sessions)), make([]error, len(sessions))
		each(ctx, len(sessions), func(i int) {
			if log.ended() {
				return
			}
			_, replaced := slices.BinarySearch(replacing, sessions[i])
			var got lists.Outcome
			got, errs[i] = renewOne(ctx, c, k, seen, store, sessions[i], replaced)
			reached[i] = ctx.Err() == nil
			log.tried(got.LogTook, errs[i])
		})
		for i, session := range sessions {
			switch {
			case !reached[i]:
				left = append(left, session)
			case errors.Is(errs[i], lists.ErrBeingWritten):
				open = append(open, session)
			default:
				failures.add(errs[i])
			}
		}
		return left, open
	}
	left, open := renew(sessions)
	if len(open) > 0 && !log.ended() {
		if c.Sleep(ctx, lists.WriterHas) != nil {
			left = append(open, left...)
			open = nil
		} else {
			left, open = renew(open)
		}
	}
	for range open {
		failures.add(lists.ErrBeingWritten)
	}
	notTried := 0
	if log.ended() {
		notTried, left = len(left), nil
	}
	if failed, first := failures.all(); failed > 0 {
		held.settings.Logger.Warn("catch-up could not renew some lists and tries again in the next pass", "lists", len(sessions), "failed", failed, "not_tried", notTried, "error", first)
	}
	return left
}

func renewOne(ctx context.Context, c clock.Clock, k renewer, seen lists.Seen, store *stores.Store, session string, replaced bool) (lists.Outcome, error) {
	ctx, cancel := clock.WithShownTimeout(c, ctx, stepLimit)
	defer cancel()
	return k.Renew(ctx, store, session, seen, replaced)
}

func recorded(ctx context.Context, c clock.Clock, store *stores.Store, kind string) ([]string, error) {
	ctx, cancel := clock.WithShownTimeout(c, ctx, stepLimit)
	defer cancel()
	keys, err := store.RecordKeys(ctx, kind)
	for i, key := range keys {
		keys[i] = strings.TrimPrefix(key, kind+".")
	}
	slices.Sort(keys)
	return keys, err
}

func copyNumber(ctx context.Context, c clock.Clock, store *stores.Store, session string) uint64 {
	ctx, cancel := clock.WithShownTimeout(c, ctx, stepLimit)
	defer cancel()
	if _, list, err := store.ReadListCopy(ctx, session); err == nil && list.Newest != nil {
		return list.Newest.Seq
	}
	return 0
}

func inLogOrder(ctx context.Context, sessions []string, number func(session string) uint64) []string {
	type numbered struct {
		session string
		seq     uint64
	}
	all := make([]numbered, len(sessions))
	each(ctx, len(sessions), func(i int) { all[i] = numbered{sessions[i], number(sessions[i])} })
	slices.SortStableFunc(all, func(a, b numbered) int { return cmp.Compare(a.seq-1, b.seq-1) })
	sorted := make([]string, len(all))
	for i, next := range all {
		sorted[i] = next.session
	}
	return sorted
}

func each(ctx context.Context, n int, do func(i int)) {
	var taken atomic.Int64
	var workers sync.WaitGroup
	for range min(n, atOnce) {
		workers.Go(func() {
			for ctx.Err() == nil {
				i := int(taken.Add(1)) - 1
				if i >= n {
					return
				}
				do(i)
			}
		})
	}
	workers.Wait()
}

type failures struct {
	mu    sync.Mutex
	count int
	first error
}

func (f *failures) add(err error) {
	if err == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.count++
	f.first = cmp.Or(f.first, err)
}

func (f *failures) all() (count int, first error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.count, f.first
}

// Wanted keeps the minute in which a session can still send the whole list that this replica asked it for. It belongs
// to the replica that asked, whoever holds the duty. What it does not come to, the next pass of the renewal does.
type Wanted struct {
	clock clock.Clock
	asked chan asked
}

type asked struct {
	session string
	due     time.Time
}

func NewWanted(c clock.Clock) *Wanted {
	return &Wanted{clock: c, asked: make(chan asked, wantedAtOnce)}
}

// Ask begins the minute of session, once the mark that the whole list is wanted stands in its copy. It never waits.
func (w *Wanted) Ask(session string) {
	select {
	case w.asked <- asked{session, w.clock.Now().Add(wholeListFor)}:
	default:
	}
}

// Renew renews the older list of each session whose minute is over and whose whole list has not come, until ctx ends.
func (w *Wanted) Renew(ctx context.Context, s Settings, k *lists.Keeper, seen lists.Seen) {
	w.renew(ctx, s, k, seen)
}

func (w *Wanted) renew(ctx context.Context, s Settings, k renewer, seen lists.Seen) {
	for {
		var next asked
		select {
		case next = <-w.asked:
		case <-ctx.Done():
			return
		}
		if w.clock.Sleep(ctx, next.due.Sub(w.clock.Now())) != nil {
			return
		}
		err := s.on(ctx, stepLimit, func(ctx context.Context, store *stores.Store) error {
			_, err := renewOne(ctx, w.clock, k, seen, store, next.session, true)
			return err
		})
		if err != nil && ctx.Err() == nil {
			s.Logger.Warn("catch-up could not renew the older list of a session whose whole list is wanted", "session", next.session, "error", err)
		}
	}
}
