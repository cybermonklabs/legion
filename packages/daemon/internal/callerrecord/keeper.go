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

// DefaultReconcileEvery is the interval between two passes over the project's records in normal
// running: a pass lists the project's records and its running callers and repairs every
// difference. Events and the gateway-class lane keep the records current between two passes; the
// pass repairs what they cannot see: a record a person or another program changed or deleted, a
// write the API refused that no event will repeat, and a caller that ended while the daemon was
// down. A pass costs one label-selected list of at most a few hundred small ConfigMaps, one store
// read of the running callers' issues and one write for each difference, so a minute is a load the
// API server does not notice. It is the interval between passes, not a bound on the time a repair
// takes: a pass waits for the drain batch that runs when it falls due, and while the records are
// not deployed or a failure backs the passes off, the next pass may be up to one interval later.
const DefaultReconcileEvery = time.Minute

// DefaultRetry is how soon the first pass runs after a failed write or a failed pass, instead of a
// whole interval later: the gateway-class lane's own pace for a refused mark
// (outbox.gatewayClassPace). Each further failed pass in a row doubles the wait, up to the interval
// between passes.
const DefaultRetry = 5 * time.Second

const (
	settleBound    = 30 * time.Second
	reconcileBound = 2 * time.Minute
)

// drainBatch bounds the places one drain settles before the keeper looks again at a pass that is
// due; a pass that falls due also ends the batch early.
const drainBatch = 64

const (
	putLine             = "caller records: wrote the caller's record"
	deleteLine          = "caller records: deleted the record of a caller that ended or was replaced"
	settleFailedLine    = "caller records: writes of callers' records failed; a pass over every record follows soon"
	placeFailedLine     = "caller records: the gateway-class row names no place a caller can run"
	reconciledLine      = "caller records: the pass over the project's records repaired them"
	reconcileFailedLine = "caller records: the pass over the project's records failed; it runs again after a backoff"
	notDeployedLine     = "caller records: the records are not deployed for this project (no grant, or no namespace); the keeper writes none and tries again each interval"
	deployedLine        = "caller records: the records are deployed for this project again; the keeper writes them"
)

// Classes reads the store's gateway class of an issue (*store.Store implements it). It is the
// read the Sandbox mark makes, so a record and the mark take their class from the same decision.
type Classes interface {
	GatewayClass(ctx context.Context, project, issue string) (runtime.GatewayClass, error)
	// GatewayClassesOf reads the gateway classes of the named issues of the project; an issue
	// with no row is absent from the result.
	GatewayClassesOf(ctx context.Context, project string, issues []string) (map[string]runtime.GatewayClass, error)
}

// Options configures a Keeper.
type Options struct {
	Writer  *Writer
	Source  runtime.CallerSource
	Classes Classes
	Log     *slog.Logger
	// ReconcileEvery is the interval between passes over every record in normal running, and the
	// longest backoff; zero takes DefaultReconcileEvery.
	ReconcileEvery time.Duration
	// Retry is how soon the first pass follows a failure; each further failed pass in a row doubles
	// it, up to ReconcileEvery. Zero takes DefaultRetry.
	Retry time.Duration
}

// waitingPlace is one place that waits for a settle.
type waitingPlace struct {
	ended []runtime.CallerKey
	noted bool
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
	pending map[string]*waitingPlace
	// notes and events are the places in the order they were queued: the gateway-class lane's
	// notes, which settle first, and the runtime's caller events. An entry whose place is no
	// longer pending was settled from the other line, and is passed over.
	notes  []string
	events []string
	wake   chan struct{}

	// The rest is the Run goroutine's alone.
	placed map[string]runtime.CallerKey
	// due is when the next pass runs.
	due time.Time
	// failed counts the failed passes in a row; it sets the backoff.
	failed int
	// absent is the error that showed the records are not deployed, while that lasts.
	absent error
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
		pending: map[string]*waitingPlace{}, wake: make(chan struct{}, 1), placed: map[string]runtime.CallerKey{},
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
// the record of the caller that runs for target now, before the caller events queued earlier.
func (k *Keeper) Note(target runtime.GatewayClassTarget) {
	place, err := k.source.CallerPlace(target)
	if err != nil {
		k.log.Warn(placeFailedLine, "issue", target.Issue, "controller", target.Controller, "sandbox", target.Sandbox, "error", err)
		return
	}
	k.enqueue(place, runtime.CallerKey{}, true)
}

func (k *Keeper) noteEvent(e runtime.CallerEvent) {
	k.enqueue(e.Place, e.Ended, false)
}

func (k *Keeper) enqueue(place string, ended runtime.CallerKey, noted bool) {
	if place == "" && ended == (runtime.CallerKey{}) {
		return
	}
	k.mu.Lock()
	q, ok := k.pending[place]
	if !ok {
		q = &waitingPlace{}
		k.pending[place] = q
		if !noted {
			k.events = append(k.events, place)
		}
	}
	if noted && !q.noted {
		q.noted = true
		k.notes = append(k.notes, place)
	}
	if ended != (runtime.CallerKey{}) && !slices.Contains(q.ended, ended) {
		q.ended = append(q.ended, ended)
	}
	k.mu.Unlock()
	select {
	case k.wake <- struct{}{}:
	default:
	}
}

// next is the next place to settle: the oldest noted place, else the oldest place of an event.
func (k *Keeper) next() (string, []runtime.CallerKey, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, line := range []*[]string{&k.notes, &k.events} {
		for len(*line) > 0 {
			place := (*line)[0]
			*line = (*line)[1:]
			if q, ok := k.pending[place]; ok {
				delete(k.pending, place)
				return place, q.ended, true
			}
		}
	}
	return "", nil, false
}

func (k *Keeper) queued() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.pending) > 0
}

// discard drops every queued place. While the records are not deployed a settle can only fail,
// and the pass that finds them deployed again repairs every place.
func (k *Keeper) discard() {
	k.mu.Lock()
	defer k.mu.Unlock()
	clear(k.pending)
	k.notes, k.events = nil, nil
}

// Run watches the source's callers, passes over every record at once and then on its period, and
// settles each noted place in bounded batches, with a pass that falls due run between two batches,
// until ctx ends.
func (k *Keeper) Run(ctx context.Context) {
	k.source.WatchCallers(k.noteEvent)
	defer k.source.WatchCallers(nil)
	timer := time.NewTimer(0)
	defer timer.Stop()
	k.due = time.Now()
	for ctx.Err() == nil {
		if !time.Now().Before(k.due) {
			k.pass(ctx)
			continue
		}
		if k.absent != nil {
			k.discard()
		} else if k.queued() {
			k.drain(ctx)
			continue
		}
		timer.Reset(time.Until(k.due))
		select {
		case <-ctx.Done():
		case <-timer.C:
		case <-k.wake:
		}
	}
}

// backoff is the wait before the next pass after k.failed failed passes in a row: Retry doubled
// once for each, up to the interval between passes.
func (k *Keeper) backoff() time.Duration {
	wait := k.retry
	for range k.failed {
		if wait >= k.every {
			break
		}
		wait *= 2
	}
	return min(wait, k.every)
}

// soon brings the next pass forward to the current backoff after a failed write.
func (k *Keeper) soon() {
	if at := time.Now().Add(k.backoff()); at.Before(k.due) {
		k.due = at
	}
}

// notDeployed enters the state where the records are not deployed, with one warning as it starts,
// and puts the next pass a whole interval away.
func (k *Keeper) notDeployed(err error) {
	if k.absent == nil {
		k.log.Warn(notDeployedLine, "project", k.writer.Project(), "namespace", Namespace, "retryIn", k.every.String(), "error", err.Error())
	}
	k.absent = err
	k.due = time.Now().Add(k.every)
}

// warn logs one line for many failures: their count and the first shownErrors of them.
func (k *Keeper) warn(line string, errs []error, attrs ...any) {
	shown := make([]string, 0, min(len(errs), shownErrors))
	for _, err := range errs[:min(len(errs), shownErrors)] {
		shown = append(shown, err.Error())
	}
	k.log.Warn(line, append([]any{"project", k.writer.Project(), "failed", len(errs), "errors", shown}, attrs...)...)
}

// pass runs one pass over every record and sets when the next one runs.
func (k *Keeper) pass(ctx context.Context) {
	result := k.reconcile(ctx)
	if ctx.Err() != nil {
		return
	}
	if result.absent != nil {
		k.notDeployed(result.absent)
		return
	}
	if k.absent != nil {
		k.absent = nil
		k.log.Info(deployedLine, "project", k.writer.Project(), "namespace", Namespace)
	}
	if len(result.errs) > 0 {
		wait := k.backoff()
		k.failed++
		k.warn(reconcileFailedLine, result.errs, "retryIn", wait.String())
		k.due = time.Now().Add(wait)
		return
	}
	k.failed = 0
	k.due = time.Now().Add(k.every)
}

// drain settles queued places, at most drainBatch of them and none past a pass that falls due once
// the first is settled, and logs the batch's failures in one line.
func (k *Keeper) drain(ctx context.Context) {
	var errs []error
	for settled := 0; settled < drainBatch && (settled == 0 || time.Now().Before(k.due)); settled++ {
		place, ended, ok := k.next()
		if !ok {
			break
		}
		failed, absent := k.settle(ctx, place, ended)
		if ctx.Err() != nil {
			return
		}
		if absent != nil {
			k.notDeployed(absent)
			k.discard()
			return
		}
		errs = append(errs, failed...)
	}
	if len(errs) > 0 {
		k.warn(settleFailedLine, errs)
		k.soon()
	}
}

// settle writes the record of the caller that runs at place now, and deletes the record of each
// caller that ran there before or that the source saw end there. When the source cannot tell who
// runs at place, it still deletes the records of the callers the source saw end: their pods are
// gone, finished or replaced, so their records are safe to delete without the view. It returns
// every failure, or the writer's error that showed the records are not deployed, which ends the
// settle at once.
func (k *Keeper) settle(ctx context.Context, place string, ended []runtime.CallerKey) ([]error, error) {
	bounded, cancel := context.WithTimeout(ctx, settleBound)
	defer cancel()
	var caller runtime.Caller
	running := false
	var errs []error
	if place != "" {
		var err error
		caller, running, err = k.source.CallerAt(bounded, place)
		if err != nil {
			errs = append(errs, fmt.Errorf("read the caller at %s: %w", place, err))
			if before, ok := k.placed[place]; ok && slices.Contains(ended, before) {
				delete(k.placed, place)
			}
			failed, absent := k.deleteEach(bounded, ended, place, runtime.CallerKey{})
			return append(errs, failed...), absent
		}
	}
	if running {
		rec, err := k.recordOf(bounded, caller, nil)
		if err != nil {
			errs = append(errs, err)
		} else if err := k.put(bounded, rec, place); err != nil {
			if NotDeployed(err) {
				return nil, err
			}
			errs = append(errs, err)
		}
	}
	stale := slices.Clone(ended)
	if before, ok := k.placed[place]; ok {
		stale = append(stale, before)
	}
	var keep runtime.CallerKey
	if running {
		k.placed[place] = caller.CallerKey
		keep = caller.CallerKey
	} else {
		delete(k.placed, place)
	}
	failed, absent := k.deleteEach(bounded, stale, place, keep)
	return append(errs, failed...), absent
}

// deleteEach deletes the record of each of keys but keep, once each. It returns every failure, or
// the error that showed the records are not deployed, which ends it at once.
func (k *Keeper) deleteEach(ctx context.Context, keys []runtime.CallerKey, place string, keep runtime.CallerKey) ([]error, error) {
	var errs []error
	seen := map[runtime.CallerKey]bool{}
	for _, key := range keys {
		if seen[key] || key == keep {
			continue
		}
		seen[key] = true
		if err := k.delete(ctx, key, place); err != nil {
			if NotDeployed(err) {
				return nil, err
			}
			errs = append(errs, err)
		}
	}
	return errs, nil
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
// the classes of the running callers' issues read once, it reads the store no more.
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

// classesOf reads the gateway classes of the running callers' issues, and of no other issue.
func (k *Keeper) classesOf(ctx context.Context, callers []runtime.Caller) (map[string]runtime.GatewayClass, error) {
	var issues []string
	for _, c := range callers {
		if !c.Controller && c.Issue != "" {
			issues = append(issues, c.Issue)
		}
	}
	slices.Sort(issues)
	issues = slices.Compact(issues)
	if len(issues) == 0 {
		return map[string]runtime.GatewayClass{}, nil
	}
	known, err := k.classes.GatewayClassesOf(ctx, k.writer.Project(), issues)
	if err != nil {
		return nil, fmt.Errorf("read the gateway classes of the running callers' %d issues: %w", len(issues), err)
	}
	if known == nil {
		known = map[string]runtime.GatewayClass{}
	}
	return known, nil
}

// passResult is what one pass found: every failure, or the error that showed the records are not
// deployed, which ends the pass at once.
type passResult struct {
	errs   []error
	absent error
}

// Reconcile writes each missing or wrong record of a caller that runs now, and deletes each record
// of the project whose caller does not run. It returns every failure of the pass.
func (k *Keeper) Reconcile(ctx context.Context) error {
	result := k.reconcile(ctx)
	if result.absent != nil {
		return result.absent
	}
	return errors.Join(result.errs...)
}

// reconcile lists the project's records first, so a refused list costs no read of the callers or
// the store. It then writes and deletes from that list, with no read of a record before its write:
// it creates a record the list did not find, and updates or deletes a listed one at the listed
// resourceVersion and UID. When the source could read only some places
// (runtime.ErrCallersIncomplete), it writes the records of the callers it read and deletes none.
func (k *Keeper) reconcile(ctx context.Context) passResult {
	bounded, cancel := context.WithTimeout(ctx, reconcileBound)
	defer cancel()
	project := k.writer.Project()
	listed, err := k.writer.List(bounded)
	if err != nil {
		if NotDeployed(err) {
			return passResult{absent: err}
		}
		return passResult{errs: []error{err}}
	}
	var errs []error
	callers, err := k.source.Callers(bounded)
	complete := err == nil
	if err != nil {
		err = fmt.Errorf("list the running callers: %w", err)
		if !errors.Is(err, runtime.ErrCallersIncomplete) {
			return passResult{errs: []error{err}}
		}
		errs = append(errs, err)
	}
	known, err := k.classesOf(bounded, callers)
	if err != nil {
		return passResult{errs: append(errs, err)}
	}
	want := make(map[string]Record, len(callers))
	keep := make(map[string]bool, len(callers))
	placed := make(map[string]runtime.CallerKey, len(callers))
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
	var wrote, deleted int
	for _, name := range slices.Sorted(maps.Keys(want)) {
		rec := want[name]
		var over *Listed
		if held, ok := listed[name]; ok {
			if held.Is(rec) {
				continue
			}
			over = &held
		}
		if _, err := k.writer.PutOver(bounded, rec, over); err != nil {
			if NotDeployed(err) {
				return passResult{absent: err}
			}
			errs = append(errs, err)
			continue
		}
		wrote++
	}
	if complete {
		for _, name := range slices.Sorted(maps.Keys(listed)) {
			if keep[name] {
				continue
			}
			gone, err := k.writer.DeleteListed(bounded, listed[name])
			if err != nil {
				if NotDeployed(err) {
					return passResult{absent: err}
				}
				errs = append(errs, err)
				continue
			}
			if gone {
				deleted++
			}
		}
		k.placed = placed
	} else {
		maps.Copy(k.placed, placed)
	}
	if wrote+deleted > 0 {
		k.log.Info(reconciledLine, "project", project, "callers", len(callers), "listed", len(listed), "written", wrote, "deleted", deleted)
	}
	return passResult{errs: errs}
}
