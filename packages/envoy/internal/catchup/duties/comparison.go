package duties

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	compareLookEvery = 5 * time.Second
	compareAskedFor  = time.Hour
	compareRequest   = "compare.lists"
)

var errNoPlace = errors.New("a slice of fan-out has no place in this log yet")

type comparer interface {
	Compare(ctx context.Context, store *stores.Store, session string) error
}

// Comparison compares the list of every session: at once for a new log or new records and where the key of the duty
// does not say that this was ever done, and at most once an hour where a session has asked for it. It rests while
// serving returns an error.
//
// A list that cannot be compared is tried again until it can, and its session is named in the key as open. All others
// count as compared, so that one key that nobody can read does not keep each new session out. Where more than
// stores.DutyMaxOpen are left, a store is at fault and not a key, and none counts as compared.
func Comparison(c clock.Clock, k *lists.Keeper, serving func(context.Context) error) Work {
	return comparison(c, k, serving)
}

func comparison(c clock.Clock, k comparer, serving func(context.Context) error) Work {
	var r *run
	return func(ctx context.Context, store *stores.Store, held *Held) error {
		if r == nil || r.held != held {
			r = &run{clock: c, keeper: k, serving: serving, held: held}
		}
		for {
			err := r.look(ctx, store)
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

// run outlives a login, since a comparison can take longer than one.
type run struct {
	clock   clock.Clock
	keeper  comparer
	serving func(context.Context) error
	held    *Held
	waiting string

	going bool
	// named says that the key names the sessions in left as open.
	named    bool
	stores   stores.Compared
	request  stores.Record
	sessions int
	left     []string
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
	if !r.going || !sameStores(&r.stores, now) || r.named && r.due(request) {
		if r.going, err = r.begin(ctx, store, now, request); err != nil || !r.going {
			return err
		}
	}
	r.waiting = ""
	if err := r.compare(ctx, store); err != nil {
		return err
	}
	r.held.settings.Open(len(r.left))
	if err := r.note(ctx); err != nil {
		return err
	}
	if len(r.left) > 0 {
		// A session that asks while a request stands writes no other. So only a run that leaves nobody answers it: until
		// the last one is compared, the log can have lost more than this run has seen.
		r.request = stores.Record{}
		return nil
	}
	r.going = false
	r.held.settings.Logger.Info("catch-up has compared the lists", "sessions", r.sessions)
	return r.answer(ctx, store)
}

func (r *run) serves(ctx context.Context) error {
	limited, cancel := clock.WithShownTimeout(r.clock, ctx, stepLimit)
	defer cancel()
	if err := r.serving(limited); err != nil && ctx.Err() == nil {
		return refusal{err}
	}
	return ctx.Err()
}

// present does not decode the request: one that this build cannot read asks for a comparison too.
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
	case !sameStores(done, now):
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
	sessions := slices.Clone(duty.Open)
	if named {
		request = stores.Record{}
		r.held.settings.Open(len(sessions))
	} else if sessions, err = r.every(ctx, store); err != nil {
		return false, err
	}
	r.stores, r.request, r.sessions, r.left, r.named, r.failed = now, request, len(sessions), sessions, named, 0
	return true, nil
}

func (r *run) due(request stores.Record) bool {
	last := r.held.Duty().LastRun
	return request.Value.Data != nil && (last == nil || r.clock.Now().UnixMilli()-*last >= compareAskedFor.Milliseconds())
}

// see notes the last number that the log had when a holder first saw these stores. A copy of older records counts
// again only once fan-out has passed that number, so a later holder must not move it.
func (r *run) see(ctx context.Context, before json.RawMessage, now stores.Compared) error {
	old, err := stores.DecodeCompared(before)
	if err != nil || sameStores(old, now) {
		return err
	}
	seen, err := naming(before, now)
	if err != nil {
		return err
	}
	return r.held.Note(ctx, func(d *stores.Duty) { d.FirstSeen = seen })
}

// everySliceHasAPlace comes before the first list, since none can be compared without the places and a try of all
// lists is a load on the stores.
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

func (r *run) every(ctx context.Context, store *stores.Store) ([]string, error) {
	sessions, err := copied(ctx, r.clock, store)
	if err != nil {
		return nil, err
	}
	for _, index := range []func(context.Context) ([]string, error){store.FanoutSessions, store.ListedSessions} {
		limited, cancel := clock.WithShownTimeout(r.clock, ctx, stepLimit)
		more, err := index(limited)
		cancel()
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, more...)
	}
	slices.Sort(sessions)
	sessions = inLogOrder(ctx, slices.Compact(sessions), func(session string) uint64 {
		if seq := copyNumber(ctx, r.clock, store, session); seq != 0 {
			return seq
		}
		return rowNumber(ctx, r.clock, store, session)
	})
	return sessions, ctx.Err()
}

func rowNumber(ctx context.Context, c clock.Clock, store *stores.Store, session string) uint64 {
	ctx, cancel := clock.WithShownTimeout(c, ctx, stepLimit)
	defer cancel()
	if _, row, err := store.ReadFanoutRow(ctx, session); err == nil && row.List != nil {
		return row.List.LogSeq
	}
	return 0
}

func (r *run) compare(ctx context.Context, store *stores.Store) error {
	var failed []string
	var first error
	for len(r.left) > 0 {
		if err := r.serves(ctx); err != nil {
			r.left = append(r.left, failed...)
			return err
		}
		session := r.left[0]
		err := r.compareOne(ctx, store, session)
		if ctx.Err() != nil {
			r.left = append(r.left, failed...)
			return ctx.Err()
		}
		if err != nil {
			failed = append(failed, session)
			if first == nil {
				first = err
			}
		}
		r.left = r.left[1:]
	}
	r.left = failed
	if len(failed) > 0 && len(failed) != r.failed {
		r.held.settings.Logger.Warn("catch-up could not compare the lists of some sessions and tries again", "sessions", r.sessions, "failed", len(failed), "error", first)
	}
	r.failed = len(failed)
	return nil
}

func (r *run) compareOne(ctx context.Context, store *stores.Store, session string) error {
	ctx, cancel := clock.WithShownTimeout(r.clock, ctx, stepLimit)
	defer cancel()
	return r.keeper.Compare(ctx, store, session)
}

// note names in one write what was compared and who is left.
func (r *run) note(ctx context.Context) error {
	duty := r.held.Duty()
	if len(r.left) > stores.DutyMaxOpen || r.named && len(r.left) == len(duty.Open) {
		return nil
	}
	open := slices.Clone(r.left)
	if r.named {
		return r.held.Note(ctx, func(d *stores.Duty) { d.Open = open })
	}
	done, err := naming(duty.DoneFor, stores.Compared{LogID: r.stores.LogID, RecordsID: r.stores.RecordsID})
	if err != nil {
		return err
	}
	now := r.clock.Now().UnixMilli()
	if err := r.held.Note(ctx, func(d *stores.Duty) { d.DoneFor, d.LastRun, d.Open = done, &now, open }); err != nil {
		return err
	}
	r.named = true
	r.held.ran()
	return nil
}

// answer deletes the request in the version that was read before the run, and only after the note of the run, since a
// stop between the two in the other order would lose the request. A newer one is from a session that this run may have
// passed already.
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

func sameStores(a *stores.Compared, b stores.Compared) bool {
	return a != nil && a.LogID == b.LogID && a.RecordsID == b.RecordsID
}

// naming keeps the fields that this build does not know.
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
