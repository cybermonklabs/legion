package callerrecord

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// DefaultReconcileEvery is how often the keeper lists the project's records and its running callers
// and repairs every difference. Events and the gateway-class lane keep the records current between
// two passes; the pass repairs what they cannot see: a record a person or another program changed
// or deleted, a write the API refused that no event will repeat, and a caller that ended while the
// daemon was down. A missing high record costs a P0 caller the high class until the next pass, and
// a pass costs one label-selected list of at most a few hundred small ConfigMaps and one store read,
// so a minute keeps that loss short at a load the API server does not notice.
const DefaultReconcileEvery = time.Minute

// DefaultRetry is how soon a pass runs after a failed write or a failed pass, instead of a whole
// period later: the gateway-class lane's own pace for a refused mark (outbox.gatewayClassPace).
const DefaultRetry = 5 * time.Second

const (
	settleBound    = 30 * time.Second
	reconcileBound = 2 * time.Minute
)

const (
	putLine             = "caller records: wrote the caller's record"
	deleteLine          = "caller records: deleted the record of a caller that ended or was replaced"
	settleFailedLine    = "caller records: the write of a caller's record failed; a pass over every record follows soon"
	placeFailedLine     = "caller records: the gateway-class row names no place a caller can run"
	reconciledLine      = "caller records: the pass over the project's records repaired them"
	reconcileFailedLine = "caller records: the pass over the project's records failed; it runs again soon"
)

// Classes reads the store's gateway class of an issue (*store.Store implements it). It is the
// read the Sandbox mark makes, so a record and the mark take their class from the same decision.
type Classes interface {
	GatewayClass(ctx context.Context, project, issue string) (runtime.GatewayClass, error)
	GatewayClasses(ctx context.Context, project string) (map[string]runtime.GatewayClass, error)
}

// Options configures a Keeper.
type Options struct {
	Writer  *Writer
	Source  runtime.CallerSource
	Classes Classes
	Log     *slog.Logger
	// ReconcileEvery is the period of the pass over every record; zero takes DefaultReconcileEvery.
	ReconcileEvery time.Duration
	// Retry is how soon a pass follows a failure; zero takes DefaultRetry.
	Retry time.Duration
}

// Keeper keeps one record for each caller its source runs: it writes a caller's record when the
// caller starts and when its class or issue changes, deletes it when the caller ends or is
// replaced, and passes over every record of the project at its start and on a period.
type Keeper struct {
	writer  *Writer
	source  runtime.CallerSource
	classes Classes
	log     *slog.Logger
	every   time.Duration
	retry   time.Duration

	mu      sync.Mutex
	pending map[string][]runtime.CallerKey
	order   []string
	wake    chan struct{}

	placed map[string]runtime.CallerKey
}

// New is a keeper of opts' writer's records.
func New(opts Options) (*Keeper, error) {
	switch {
	case opts.Writer == nil:
		return nil, errors.New("caller records: no writer")
	case opts.Source == nil:
		return nil, errors.New("caller records: no caller source")
	case opts.Classes == nil:
		return nil, errors.New("caller records: no store of gateway classes")
	case opts.ReconcileEvery < 0 || opts.Retry < 0:
		return nil, fmt.Errorf("caller records: the period %s and the retry %s may not be negative", opts.ReconcileEvery, opts.Retry)
	}
	k := &Keeper{
		writer: opts.Writer, source: opts.Source, classes: opts.Classes, log: opts.Log,
		every: opts.ReconcileEvery, retry: opts.Retry,
		pending: map[string][]runtime.CallerKey{}, wake: make(chan struct{}, 1), placed: map[string]runtime.CallerKey{},
	}
	if k.log == nil {
		k.log = slog.Default()
	}
	if k.every == 0 {
		k.every = DefaultReconcileEvery
	}
	if k.retry == 0 {
		k.retry = DefaultRetry
	}
	return k, nil
}

// Note is the gateway-class lane's word that target's class may have changed: the keeper rewrites
// the record of the caller that runs for target now.
func (k *Keeper) Note(target runtime.GatewayClassTarget) {
	place, err := k.source.CallerPlace(target)
	if err != nil {
		k.log.Warn(placeFailedLine, "issue", target.Issue, "controller", target.Controller, "sandbox", target.Sandbox, "error", err)
		return
	}
	k.noteEvent(runtime.CallerEvent{Place: place})
}

func (k *Keeper) noteEvent(e runtime.CallerEvent) {
	if e.Place == "" && e.Ended == (runtime.CallerKey{}) {
		return
	}
	k.mu.Lock()
	ended, queued := k.pending[e.Place]
	if !queued {
		k.order = append(k.order, e.Place)
	}
	if e.Ended != (runtime.CallerKey{}) && !slices.Contains(ended, e.Ended) {
		ended = append(ended, e.Ended)
	}
	k.pending[e.Place] = ended
	k.mu.Unlock()
	select {
	case k.wake <- struct{}{}:
	default:
	}
}

func (k *Keeper) next() (string, []runtime.CallerKey, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.order) == 0 {
		return "", nil, false
	}
	place := k.order[0]
	k.order = k.order[1:]
	ended := k.pending[place]
	delete(k.pending, place)
	return place, ended, true
}

// Run watches the source's callers, passes over every record at once and then on its period, and
// settles each noted place, until ctx ends.
func (k *Keeper) Run(ctx context.Context) {
	k.source.WatchCallers(k.noteEvent)
	defer k.source.WatchCallers(nil)
	timer := time.NewTimer(0)
	defer timer.Stop()
	due := time.Now()
	soon := func() {
		if time.Until(due) > k.retry {
			due = time.Now().Add(k.retry)
			timer.Reset(k.retry)
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			wait := k.every
			if err := k.Reconcile(ctx); err != nil {
				if ctx.Err() != nil {
					return
				}
				k.log.Warn(reconcileFailedLine, "project", k.writer.Project(), "retryIn", k.retry.String(), "error", err)
				wait = k.retry
			}
			due = time.Now().Add(wait)
			timer.Reset(wait)
		case <-k.wake:
			if !k.drain(ctx) {
				soon()
			}
		}
	}
}

func (k *Keeper) drain(ctx context.Context) bool {
	settled := true
	for {
		place, ended, ok := k.next()
		if !ok {
			return settled
		}
		if err := k.settle(ctx, place, ended); err != nil {
			if ctx.Err() != nil {
				return true
			}
			k.log.Warn(settleFailedLine, "project", k.writer.Project(), "place", place, "error", err)
			settled = false
		}
	}
}

// settle writes the record of the caller that runs at place now, and deletes the record of each
// caller that ran there before or that the source saw end there.
func (k *Keeper) settle(ctx context.Context, place string, ended []runtime.CallerKey) error {
	bounded, cancel := context.WithTimeout(ctx, settleBound)
	defer cancel()
	var caller runtime.Caller
	running := false
	if place != "" {
		var err error
		caller, running, err = k.source.CallerAt(bounded, place)
		if err != nil {
			return fmt.Errorf("read the caller at %s: %w", place, err)
		}
	}
	var errs []error
	if running {
		rec, err := k.recordOf(bounded, caller, nil)
		if err == nil {
			err = k.put(bounded, rec, place)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	stale := slices.Clone(ended)
	if before, ok := k.placed[place]; ok {
		stale = append(stale, before)
	}
	if running {
		k.placed[place] = caller.CallerKey
	} else {
		delete(k.placed, place)
	}
	seen := map[runtime.CallerKey]bool{}
	for _, key := range stale {
		if seen[key] || running && key == caller.CallerKey {
			continue
		}
		seen[key] = true
		if err := k.delete(bounded, key, place); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (k *Keeper) put(ctx context.Context, rec Record, place string) error {
	outcome, err := k.writer.Put(ctx, rec)
	if err != nil {
		return err
	}
	if outcome != Unchanged {
		k.log.Info(putLine, "project", k.writer.Project(), "place", place, "uid", rec.UID, "class", rec.Class, "issue", rec.Issue, "outcome", outcome.String())
	}
	return nil
}

func (k *Keeper) delete(ctx context.Context, key runtime.CallerKey, place string) error {
	deleted, err := k.writer.Delete(ctx, key)
	if err != nil {
		return err
	}
	if deleted {
		k.log.Info(deleteLine, "project", k.writer.Project(), "place", place, "uid", key.UID)
	}
	return nil
}

// recordOf is the caller's record: high for the project's controller, else the class the store
// gives the caller's issue (the Sandbox mark's own rule, runtime.GatewayClass.HighFor). With known,
// the classes of the project's issues read once, it reads the store no more.
func (k *Keeper) recordOf(ctx context.Context, c runtime.Caller, known map[string]runtime.GatewayClass) (Record, error) {
	if !c.Controller && c.Issue == "" {
		return Record{}, fmt.Errorf("the caller %s at %s runs neither an issue nor the controller", c.UID, c.Place)
	}
	var gc runtime.GatewayClass
	if !c.Controller {
		if known != nil {
			gc = known[c.Issue]
		} else {
			read, err := k.classes.GatewayClass(ctx, k.writer.Project(), c.Issue)
			if err != nil {
				return Record{}, fmt.Errorf("read the gateway class of %s: %w", c.Issue, err)
			}
			gc = read
		}
	}
	rec := Record{Issuer: c.Issuer, UID: c.UID, Class: ClassOf(gc.HighFor(c.Controller))}
	if !c.Controller {
		rec.Issue = c.Issue
	}
	return rec, rec.validate()
}

// Reconcile writes each missing or wrong record of a caller that runs now, and deletes each record
// of the project whose caller does not run.
func (k *Keeper) Reconcile(ctx context.Context) error {
	bounded, cancel := context.WithTimeout(ctx, reconcileBound)
	defer cancel()
	project := k.writer.Project()
	callers, err := k.source.Callers(bounded)
	if err != nil {
		return fmt.Errorf("list the running callers: %w", err)
	}
	known, err := k.classes.GatewayClasses(bounded, project)
	if err != nil {
		return fmt.Errorf("read the project's gateway classes: %w", err)
	}
	if known == nil {
		known = map[string]runtime.GatewayClass{}
	}
	want := make(map[string]Record, len(callers))
	keep := make(map[string]bool, len(callers))
	placed := make(map[string]runtime.CallerKey, len(callers))
	var errs []error
	for _, c := range callers {
		name := Name(project, c.Issuer, c.UID)
		keep[name] = true
		placed[c.Place] = c.CallerKey
		rec, err := k.recordOf(bounded, c, known)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		want[name] = rec
	}
	listed, err := k.writer.List(bounded)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	var wrote, deleted int
	for _, name := range slices.Sorted(maps.Keys(want)) {
		rec := want[name]
		if held, ok := listed[name]; ok && held.Is(rec) {
			continue
		}
		if _, err := k.writer.Put(bounded, rec); err != nil {
			errs = append(errs, err)
			continue
		}
		wrote++
	}
	for _, name := range slices.Sorted(maps.Keys(listed)) {
		if keep[name] {
			continue
		}
		if _, err := k.writer.DeleteNamed(bounded, name); err != nil {
			errs = append(errs, err)
			continue
		}
		deleted++
	}
	k.placed = placed
	if wrote+deleted > 0 {
		k.log.Info(reconciledLine, "project", project, "callers", len(callers), "listed", len(listed), "written", wrote, "deleted", deleted)
	}
	return errors.Join(errs...)
}
