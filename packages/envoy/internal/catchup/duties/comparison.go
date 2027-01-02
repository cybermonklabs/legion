package duties

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	compareLookEvery = 5 * time.Second
	compareAskedFor  = time.Hour
	compareRequest   = "compare." + stores.DutyLists
)

var errNoPlace = errors.New("a slice of fan-out has no place in this log yet")

type comparer interface {
	Compare(ctx context.Context, store *stores.Store, session string) error
	NameAgain(ctx context.Context, store *stores.Store, session string) error
}

// Comparison compares the list of every session: at once for a new log or new records and where the key of the duty
// does not say that this was ever done, and at most once an hour where a session has asked for it: what the log lacks
// of one session it can lack of others, whose agents may be away and ask nothing. The run says in the request that
// it has begun, before it lists the sessions: whoever finds a loss after that asks again, and the run deletes only the
// request that it has marked. It does so once the key says that the run is over, since in the other order a stop between
// the two would lose the request. The comparison rests while serving returns an error.
//
// The sessions that the log or fan-out knows and that have no copy go first. Once each of them had its turn, the key
// says so, and a new session need not wait for all others. Both groups go in the order of the log, several sessions at
// once, so that the server loads each block of the log once.
//
// Records that came back from a backup also lack the names of the sessions that were replaced since. So the first run
// for new records goes over the sessions once more before the key says that it is done, and gives each name back to the
// session that reads for it. That comes after the lists, since a way can lead over several of them.
//
// A list that cannot be compared is tried again until it can, and its session is named in the key as open. All others
// count as compared, so that one key that nobody can read does not keep each new session out. Where more than
// stores.DutyMaxOpen are left, a store is at fault and not a key, and none counts as compared. Beside the open ones the
// key keeps the stores in which they were last compared, since done_for names the new ones by then.
func Comparison(c clock.Clock, k *lists.Keeper, serving func(context.Context) error) Work {
	return comparison(c, k, serving)
}

func comparison(c clock.Clock, k comparer, serving func(context.Context) error) Work {
	var r *run
	return func(ctx context.Context, open func() (*stores.Store, error), held *Held) error {
		if r == nil || r.held != held {
			r = &run{clock: c, keeper: k, serving: serving, held: held}
		}
		for {
			store, err := open()
			if err != nil {
				return err
			}
			err = r.look(ctx, store)
			switch {
			case r.waits(err):
			case err != nil:
				return err
			}
			if c.Sleep(ctx, compareLookEvery) != nil {
				return nil
			}
		}
	}
}

type run struct {
	clock   clock.Clock
	keeper  comparer
	serving func(context.Context) error
	held    *Held
	waiting string

	going    bool
	named    bool
	stores   stores.Compared
	request  stores.Record
	sessions int
	uncopied []string
	left     []string
	unnamed  []string
	ordered  bool
	failed   int
}

type refusal struct{ error }

func (r refusal) Unwrap() error { return r.error }

func (r *run) waits(err error) bool {
	var refused refusal
	if !errors.As(err, &refused) && !errors.Is(err, stores.ErrRecoveryNotSettled) && !errors.Is(err, errNoPlace) &&
		!errors.Is(err, bus.ErrStreamIdentityChanged) {
		return false
	}
	if why := err.Error(); why != r.waiting {
		r.waiting = why
		r.held.settings.Logger.Info("catch-up waits before it compares the lists", "error", err)
	}
	return true
}

func (r *run) look(ctx context.Context, store *stores.Store) error {
	if err := r.serves(ctx); err != nil {
		return err
	}
	now, request, err := r.present(ctx, store)
	if err != nil {
		return err
	}
	if !r.going || !r.stores.SameStores(now) || r.named && r.due(request) {
		if r.going, err = r.begin(ctx, store, now, request); err != nil || !r.going {
			return err
		}
	}
	r.waiting = ""
	if err := r.compare(ctx, store); err != nil {
		return err
	}
	left := len(r.open())
	r.held.settings.Open(left)
	if err := r.note(ctx, store); err != nil {
		return err
	}
	if left > 0 {
		r.request = stores.Record{}
		return nil
	}
	r.going = false
	r.held.settings.Logger.Info("catch-up has compared the lists", "sessions", r.sessions)
	return r.answer(ctx, store)
}

func (r *run) open() []string {
	open := slices.Concat(r.uncopied, r.left)
	if len(open) > stores.DutyMaxOpen {
		return open
	}
	for _, session := range r.unnamed {
		if !slices.Contains(open, session) {
			open = append(open, session)
		}
	}
	return open
}

func (r *run) serves(ctx context.Context) error {
	limited, cancel := clock.WithShownTimeout(r.clock, ctx, stepLimit)
	defer cancel()
	if err := r.serving(limited); err != nil && ctx.Err() == nil {
		return refusal{err}
	}
	return ctx.Err()
}

func (r *run) present(ctx context.Context, store *stores.Store) (stores.Compared, stores.Record, error) {
	ctx, cancel := clock.WithShownTimeout(r.clock, ctx, stepLimit)
	defer cancel()
	log, err := store.ReadLogIdentity(ctx)
	if err != nil {
		return stores.Compared{}, stores.Record{}, err
	}
	request, err := store.ReadRecord(ctx, compareRequest)
	return stores.Compared{LogID: log.Name, RecordsID: request.StoreID, LogLast: log.Info.State.LastSeq}, request, err
}

func (r *run) begin(ctx context.Context, store *stores.Store, now stores.Compared, request stores.Record) (bool, error) {
	duty := r.held.Duty()
	done, err := stores.DecodeCompared(duty.DoneFor)
	if err != nil {
		return false, err
	}
	named := false
	switch {
	case !done.SameStores(now):
		if err := r.see(ctx, duty.FirstSeen, now); err != nil {
			return false, err
		}
		if err := r.everySliceHasAPlace(ctx, store, now.LogID); err != nil {
			return false, err
		}
	case r.due(request):
	case len(duty.Open) > 0:
		named = true
	default:
		return false, nil
	}
	var uncopied []string
	left := slices.Clone(duty.Open)
	if named {
		request = stores.Record{}
		r.held.settings.Open(len(left))
	} else {
		if request, err = r.takes(ctx, store, request); err != nil {
			return false, err
		}
		if uncopied, left, err = r.every(ctx, store); err != nil {
			return false, err
		}
	}
	r.stores, r.request, r.sessions, r.named, r.failed = now, request, len(uncopied)+len(left), named, 0
	r.uncopied, r.left, r.ordered, r.unnamed = uncopied, left, named, slices.Clone(duty.Open)
	if done == nil || done.RecordsID != now.RecordsID {
		r.unnamed = slices.Concat(uncopied, left)
	}
	return true, nil
}

func (r *run) due(request stores.Record) bool {
	last := r.held.Duty().LastRun
	return request.Value.Data != nil && (last == nil || r.clock.Now().UnixMilli()-*last >= compareAskedFor.Milliseconds())
}

func (r *run) takes(ctx context.Context, store *stores.Store, request stores.Record) (stores.Record, error) {
	asked, err := stores.DecodeComparison(request.Value.Data)
	if request.Value.Data == nil || err != nil {
		return request, nil
	}
	ctx, cancel := clock.WithShownTimeout(r.clock, ctx, stepLimit)
	defer cancel()
	now := r.clock.Now().UnixMilli()
	asked.Begun = &now
	got, err := store.WriteComparison(ctx, publishTimeout, request, asked, false)
	if err == nil && got.Operation != stores.Stored {
		err = got.WriteError
	}
	return written(request, got), err
}

func (r *run) see(ctx context.Context, before json.RawMessage, now stores.Compared) error {
	old, err := stores.DecodeCompared(before)
	if err != nil || old.SameStores(now) {
		return err
	}
	seen, err := naming(before, now)
	if err != nil {
		return err
	}
	return r.held.Note(ctx, func(d *stores.Duty) { d.FirstSeen = seen })
}

func (r *run) everySliceHasAPlace(ctx context.Context, store *stores.Store, log string) error {
	ctx, cancel := clock.WithShownTimeout(r.clock, ctx, stepLimit)
	defer cancel()
	for slice := range native.FanoutSlices {
		_, place, err := store.ReadFanoutPlace(ctx, slice)
		if err != nil {
			return err
		}
		if place.LogID != log {
			return errNoPlace
		}
	}
	return nil
}

func (r *run) every(ctx context.Context, store *stores.Store) (uncopied, others []string, err error) {
	others, err = recorded(ctx, r.clock, store, "list")
	if err != nil {
		return nil, nil, err
	}
	for _, index := range []func(context.Context) ([]string, error){store.FanoutSessions, store.ListedSessions} {
		limited, cancel := clock.WithShownTimeout(r.clock, ctx, stepLimit)
		more, err := index(limited)
		cancel()
		if err != nil {
			return nil, nil, err
		}
		uncopied = append(uncopied, more...)
	}
	slices.Sort(uncopied)
	uncopied = slices.DeleteFunc(slices.Compact(uncopied), func(session string) bool {
		_, found := slices.BinarySearch(others, session)
		return found
	})
	uncopied = inLogOrder(ctx, uncopied, func(session string) uint64 { return rowNumber(ctx, r.clock, store, session) })
	return uncopied, others, ctx.Err()
}

func rowNumber(ctx context.Context, c clock.Clock, store *stores.Store, session string) uint64 {
	ctx, cancel := clock.WithShownTimeout(c, ctx, stepLimit)
	defer cancel()
	if _, row, err := store.ReadFanoutRow(ctx, session); err == nil && row.List != nil {
		return row.List.LogSeq
	}
	return 0
}

func (r *run) byCopy(ctx context.Context, store *stores.Store, sessions []string) []string {
	return inLogOrder(ctx, sessions, func(session string) uint64 {
		if seq := copyNumber(ctx, r.clock, store, session); seq != 0 {
			return seq
		}
		return rowNumber(ctx, r.clock, store, session)
	})
}

func (r *run) compare(ctx context.Context, store *stores.Store) error {
	first, err := r.group(ctx, store, &r.uncopied, r.keeper.Compare)
	if err != nil {
		return err
	}
	if err := r.mark(ctx); err != nil {
		return err
	}
	if !r.ordered {
		left := r.byCopy(ctx, store, r.left)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		r.left, r.ordered = left, true
	}
	other, err := r.group(ctx, store, &r.left, r.keeper.Compare)
	if err != nil {
		return err
	}
	unnamed, err := r.nameAgain(ctx, store)
	if err != nil {
		return err
	}
	failed := len(r.open())
	if failed > 0 && failed != r.failed {
		r.held.settings.Logger.Warn("catch-up could not compare the lists of some sessions and tries again", "sessions", r.sessions, "failed", failed, "error", cmp.Or(first, other, unnamed))
	}
	r.failed = failed
	return nil
}

// nameAgain leaves out each session whose list is not compared yet, since its copy can be from before the handover.
func (r *run) nameAgain(ctx context.Context, store *stores.Store) (failed, err error) {
	uncompared := slices.Concat(r.uncopied, r.left)
	if len(uncompared) > stores.DutyMaxOpen {
		return nil, nil
	}
	var ready, waiting []string
	for _, session := range r.unnamed {
		if slices.Contains(uncompared, session) {
			waiting = append(waiting, session)
		} else {
			ready = append(ready, session)
		}
	}
	failed, err = r.group(ctx, store, &ready, r.keeper.NameAgain)
	r.unnamed = append(ready, waiting...)
	return failed, err
}

func (r *run) group(ctx context.Context, store *stores.Store, sessions *[]string, do func(context.Context, *stores.Store, string) error) (failed, err error) {
	all := *sessions
	going, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var failures failures
	tried, compared := make([]bool, len(all)), make([]bool, len(all))
	each(going, len(all), func(i int) {
		if err := r.serves(going); err != nil {
			stop(err)
			return
		}
		limited, cancel := clock.WithShownTimeout(r.clock, ctx, stepLimit)
		defer cancel()
		err := do(limited, store, all[i])
		if ctx.Err() != nil {
			return
		}
		tried[i], compared[i] = true, err == nil
		failures.add(err)
	})
	var left, again []string
	for i, session := range all {
		switch {
		case !tried[i]:
			left = append(left, session)
		case !compared[i]:
			again = append(again, session)
		}
	}
	*sessions = append(left, again...)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	_, failed = failures.all()
	return failed, context.Cause(going)
}

func (r *run) mark(ctx context.Context) error {
	duty := r.held.Duty()
	if of, err := stores.DecodeCompared(duty.UncopiedFor); err != nil || of.SameStores(r.stores) {
		return err
	}
	open := slices.Clone(r.uncopied)
	for _, session := range duty.Open {
		if slices.Contains(r.unnamed, session) && !slices.Contains(open, session) {
			open = append(open, session)
		}
	}
	if len(open) > stores.DutyMaxOpen {
		return nil
	}
	marked, err := naming(duty.UncopiedFor, stores.Compared{LogID: r.stores.LogID, RecordsID: r.stores.RecordsID})
	if err != nil {
		return err
	}
	return r.held.Note(ctx, func(d *stores.Duty) {
		leaveOpen(d, open)
		d.UncopiedFor = marked
	})
}

// note writes the log's number after the run as well. A session that came back before it stands in the run as a session
// of its own, so a reader that is still below it cannot go by the names alone.
func (r *run) note(ctx context.Context, store *stores.Store) error {
	duty := r.held.Duty()
	open := r.open()
	if len(open) > stores.DutyMaxOpen || r.named && len(open) == len(duty.Open) {
		return nil
	}
	ended, _, err := r.present(ctx, store)
	if err == nil && !r.stores.SameStores(ended) {
		err = bus.ErrStreamIdentityChanged
	}
	if err != nil {
		return err
	}
	done, err := naming(duty.DoneFor, ended)
	if err != nil {
		return err
	}
	if r.named {
		return r.held.Note(ctx, func(d *stores.Duty) {
			leaveOpen(d, open)
			d.DoneFor = done
		})
	}
	now := r.clock.Now().UnixMilli()
	err = r.held.Note(ctx, func(d *stores.Duty) {
		leaveOpen(d, open)
		d.DoneFor, d.LastRun = done, &now
	})
	if err != nil {
		return err
	}
	r.named = true
	r.held.ran()
	return nil
}

func leaveOpen(d *stores.Duty, open []string) {
	switch {
	case len(open) == 0:
		d.OpenFrom = nil
	case len(d.Open) == 0:
		d.OpenFrom = d.DoneFor
	}
	d.Open = open
}

func (r *run) answer(ctx context.Context, store *stores.Store) error {
	if r.request.Value.Data == nil {
		return nil
	}
	ctx, cancel := clock.WithShownTimeout(r.clock, ctx, stepLimit)
	defer cancel()
	now, err := store.ReadRecord(ctx, compareRequest)
	if err != nil || now.StoreID != r.request.StoreID || now.Value.Seq != r.request.Value.Seq {
		return err
	}
	got, err := store.DeleteRecord(ctx, publishTimeout, now, false)
	if err == nil && got.Operation == stores.Unknown {
		err = got.WriteError
	}
	return err
}

func naming(before json.RawMessage, now stores.Compared) (json.RawMessage, error) {
	old, err := stores.DecodeCompared(before)
	if err != nil {
		return nil, err
	}
	var value stores.Compared
	if old != nil {
		value = *old
	}
	value.LogID, value.RecordsID, value.LogLast = now.LogID, now.RecordsID, now.LogLast
	return stores.EncodeCompared(value)
}
