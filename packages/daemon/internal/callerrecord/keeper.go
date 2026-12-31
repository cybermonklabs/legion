package callerrecord

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// DefaultEvery is the pass period: the timer runs one pass a minute, besides the passes that
// events wake. The gateway counts the record for three periods after its writtenAt, so one failed
// pass and one conflict restart still leave it counting, while a daemon that stopped writing loses
// its entries within minutes. A pass costs one read of the store, one get and one update of one
// small object, so a minute is a load the API server does not notice.
const DefaultEvery = time.Minute

// DefaultRetry is how soon the next pass runs after a failed pass, instead of a whole period later:
// the gateway-class lane's own pace for a refused mark (outbox.gatewayClassPace). Each further
// failed pass in a row doubles the wait, up to the pass period.
const DefaultRetry = 5 * time.Second

// passBound bounds one pass, its conflict restarts included.
const passBound = 2 * time.Minute

// writeAttempts bounds the attempts of one pass that another writer's change of the record refuses
// (409 Conflict): each attempt reads the record and lists the callers again.
const writeAttempts = 5

// shownErrors is how many errors one log line names; the line gives the count of all of them.
const shownErrors = 3

const (
	wroteLine       = "caller records: wrote the project's callers"
	passFailedLine  = "caller records: the pass failed; it runs again after a backoff"
	leftOutLine     = "caller records: the pass left callers out of the record"
	notDeployedLine = "caller records: the record is not deployed for this project (no grant, or no object); the keeper writes nothing and tries again each period"
	deployedLine    = "caller records: the record is deployed for this project again; the keeper writes it"
)

// Classes reads the store's gateway classes of issues (*store.Store implements it). It is the read
// the Sandbox mark makes, so an entry and the mark take their class from the same decision.
type Classes interface {
	// GatewayClassesOf reads the gateway classes of the named issues of the project; an issue with
	// no row is absent from the result.
	GatewayClassesOf(ctx context.Context, project string, issues []string) (map[string]runtime.GatewayClass, error)
}

// Options configures a Keeper.
type Options struct {
	Writer  *Writer
	Source  runtime.CallerSource
	Classes Classes
	Log     *slog.Logger
	// Every is the pass period, and the longest backoff; zero takes DefaultEvery.
	Every time.Duration
	// Retry is how soon the first pass follows a failed pass; each further failed pass in a row
	// doubles it, up to Every. Zero takes DefaultRetry.
	Retry time.Duration
	// Now is the clock of the record's writtenAt; nil takes time.Now.
	Now func() time.Time
}

// Keeper keeps the project's caller record: each pass lists the callers that run now, reads their
// classes and writes the whole list. An event only wakes a pass.
type Keeper struct {
	writer  *Writer
	source  runtime.CallerSource
	classes Classes
	log     *slog.Logger
	every   time.Duration
	retry   time.Duration
	now     func() time.Time
	wake    chan struct{}

	// The rest is the Run goroutine's alone.
	// failed counts the failed passes in a row; it sets the backoff.
	failed int
	// absent is the error that showed the record is not deployed, while that lasts.
	absent error
	// leftOutLogged is when the last line about callers left out of the record was logged.
	leftOutLogged time.Time
}

// New is a keeper of opts' writer's record.
func New(opts Options) (*Keeper, error) {
	switch {
	case opts.Writer == nil:
		return nil, errors.New("caller records: no writer")
	case opts.Source == nil:
		return nil, errors.New("caller records: no caller source")
	case opts.Classes == nil:
		return nil, errors.New("caller records: no store of gateway classes")
	case opts.Every < 0 || opts.Retry < 0:
		return nil, fmt.Errorf("caller records: the period %s and the retry %s may not be negative", opts.Every, opts.Retry)
	}
	k := &Keeper{
		writer: opts.Writer, source: opts.Source, classes: opts.Classes, log: opts.Log,
		every: opts.Every, retry: opts.Retry, now: opts.Now, wake: make(chan struct{}, 1),
	}
	if k.log == nil {
		k.log = slog.Default()
	}
	if k.every == 0 {
		k.every = DefaultEvery
	}
	if k.retry == 0 {
		k.retry = DefaultRetry
	}
	if k.now == nil {
		k.now = time.Now
	}
	return k, nil
}

// Note is the gateway-class lane's word that target's class may have changed. It wakes a pass,
// which reads every caller's class again.
func (k *Keeper) Note(runtime.GatewayClassTarget) { k.poke() }

// poke wakes a pass; it never blocks, and many pokes before the pass wake it once.
func (k *Keeper) poke() {
	select {
	case k.wake <- struct{}{}:
	default:
	}
}

// Run passes at once, then on each event and on the pass period, until ctx ends. After a failed
// pass, or while the record is not deployed, an event does not bring the next pass forward: the
// pass runs at its backoff or its period, so a failing API gets no request for each event.
func (k *Keeper) Run(ctx context.Context) {
	k.source.WatchCallers(k.poke)
	defer k.source.WatchCallers(nil)
	timer := time.NewTimer(0)
	defer timer.Stop()
	due := time.Now()
	for ctx.Err() == nil {
		if !time.Now().Before(due) {
			result := k.pass(ctx)
			if ctx.Err() != nil {
				return
			}
			due = k.next(result)
			continue
		}
		timer.Reset(time.Until(due))
		select {
		case <-ctx.Done():
		case <-timer.C:
		case <-k.wake:
			if k.failed == 0 && k.absent == nil {
				due = time.Now()
			}
		}
	}
}

// passResult is what one pass did.
type passResult struct {
	// absent is the error that showed the record is not deployed; errs are the failures of a pass
	// that wrote nothing.
	absent error
	errs   []error
	// leftOut are the failures of a pass that wrote the callers it could: a place it could not read,
	// or a caller it could not build an entry for.
	leftOut []error
	// changed is whether the write changed the callers array; entries is its length.
	changed bool
	entries int
}

// pass lists the running callers, reads their classes and writes the whole callers array with a
// new writtenAt, also when no entry differs, at the resourceVersion of a read made before the list.
// A conflict starts it again from a new read and a new list, so it never sends a list older than
// another writer's write.
func (k *Keeper) pass(ctx context.Context) passResult {
	bounded, cancel := context.WithTimeout(ctx, passBound)
	defer cancel()
	for attempt := 1; ; attempt++ {
		read, err := k.writer.Read(bounded)
		if err != nil {
			if NotDeployed(err) {
				return passResult{absent: err}
			}
			return passResult{errs: []error{err}}
		}
		var leftOut []error
		callers, err := k.source.Callers(bounded)
		if err != nil {
			err = fmt.Errorf("list the running callers: %w", err)
			if !errors.Is(err, runtime.ErrCallersIncomplete) {
				return passResult{errs: []error{err}}
			}
			leftOut = append(leftOut, err)
		}
		entries, failed, err := k.entries(bounded, callers)
		if err != nil {
			return passResult{errs: []error{err}}
		}
		leftOut = append(leftOut, failed...)
		encoded, err := Encode(entries)
		if err != nil {
			return passResult{errs: []error{err}}
		}
		if _, err := k.writer.Write(bounded, read, encoded, k.now()); err != nil {
			switch {
			case apierrors.IsConflict(err) && attempt < writeAttempts:
				continue
			case NotDeployed(err):
				return passResult{absent: err}
			}
			return passResult{errs: []error{err}}
		}
		return passResult{leftOut: leftOut, changed: read.Data[KeyCallers] != encoded, entries: len(entries)}
	}
}

// entries is the entry of each caller: high for the project's controller, else the class the store
// gives the caller's issue (the Sandbox mark's own rule, runtime.GatewayClass.HighFor). It reads the
// classes of the callers' issues, and of no other issue, in one store read. A caller it cannot build
// an entry for is left out and returned as a failure; a failed store read fails the whole list.
func (k *Keeper) entries(ctx context.Context, callers []runtime.Caller) ([]Entry, []error, error) {
	var issues []string
	for _, c := range callers {
		if !c.Controller && c.Issue != "" {
			issues = append(issues, c.Issue)
		}
	}
	slices.Sort(issues)
	issues = slices.Compact(issues)
	known := map[string]runtime.GatewayClass{}
	if len(issues) > 0 {
		read, err := k.classes.GatewayClassesOf(ctx, k.writer.Project(), issues)
		if err != nil {
			return nil, nil, fmt.Errorf("read the gateway classes of the running callers' %d issues: %w", len(issues), err)
		}
		if read != nil {
			known = read
		}
	}
	entries := make([]Entry, 0, len(callers))
	var failed []error
	for _, c := range callers {
		if !c.Controller && c.Issue == "" {
			failed = append(failed, fmt.Errorf("the caller %s runs neither an issue nor the controller", c.UID))
			continue
		}
		e := Entry{Issuer: c.Issuer, UID: c.UID, Class: ClassOf(known[c.Issue].HighFor(c.Controller))}
		if !c.Controller {
			e.Issue = c.Issue
		}
		if err := e.validate(); err != nil {
			failed = append(failed, err)
			continue
		}
		entries = append(entries, e)
	}
	return entries, failed, nil
}

// next logs what a pass did and is when the next pass runs: a period later after a pass that wrote,
// a backoff later after one that failed, and a period later while the record is not deployed, which
// logs one warning as it starts and one line as it ends.
func (k *Keeper) next(result passResult) time.Time {
	now := time.Now()
	project := k.writer.Project()
	if result.absent != nil {
		if k.absent == nil {
			k.log.Warn(notDeployedLine, "project", project, "namespace", Namespace, "name", k.writer.Name(), "retryIn", k.every.String(), "error", result.absent.Error())
		}
		k.absent, k.failed = result.absent, 0
		return now.Add(k.every)
	}
	if k.absent != nil {
		k.absent = nil
		k.log.Info(deployedLine, "project", project, "namespace", Namespace, "name", k.writer.Name())
	}
	if len(result.errs) > 0 {
		wait := k.backoff()
		k.failed++
		k.warn(passFailedLine, result.errs, "retryIn", wait.String())
		return now.Add(wait)
	}
	k.failed = 0
	if len(result.leftOut) > 0 && !now.Before(k.leftOutLogged.Add(k.every)) {
		k.leftOutLogged = now
		k.warn(leftOutLine, result.leftOut, "entries", result.entries)
	}
	if result.changed {
		k.log.Info(wroteLine, "project", project, "name", k.writer.Name(), "entries", result.entries)
	}
	return now.Add(k.every)
}

// backoff is the wait before the next pass after k.failed failed passes in a row: Retry doubled
// once for each, up to the pass period.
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

// warn logs one line for many failures: their count and the first shownErrors of them.
func (k *Keeper) warn(line string, errs []error, attrs ...any) {
	shown := make([]string, 0, min(len(errs), shownErrors))
	for _, err := range errs[:min(len(errs), shownErrors)] {
		shown = append(shown, err.Error())
	}
	k.log.Warn(line, append([]any{"project", k.writer.Project(), "failed", len(errs), "errors", shown}, attrs...)...)
}
