package callerrecord

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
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

const passBound = time.Minute

const writeAttempts = 5

const shownErrors = 3

const (
	wroteLine       = "caller records: wrote the project's callers"
	passFailedLine  = "caller records: the pass failed; it runs again after a backoff"
	leftOutLine     = "caller records: the pass left callers out of the record"
	notDeployedLine = "caller records: the record is not deployed for this project (no grant, or no object); the keeper writes nothing and tries again each period"
	deployedLine    = "caller records: the record is deployed for this project again; the keeper writes it"
)

// Classes reads the store's gateway classes of the named issues of a project (*store.Store
// implements it); an issue with no row is absent from the result. It is the read the Sandbox mark
// makes, so an entry and the mark take their class from the same decision.
type Classes interface {
	GatewayClassesOf(ctx context.Context, project string, issues []string) (map[string]runtime.GatewayClass, error)
}

// Options configures a Keeper. Issuer is the iss of the tokens of Source's callers, which each
// entry names; a runtime with callers of another issuer has a keeper of its own. Every is the pass
// period and the longest backoff; zero takes DefaultEvery. Retry is how soon the first pass follows
// a failed pass, and each further failed pass in a row doubles it, up to Every; zero takes
// DefaultRetry. Now is the clock of the record's writtenAt; nil takes time.Now.
type Options struct {
	Writer  *Writer
	Source  runtime.CallerSource
	Issuer  string
	Classes Classes
	Log     *slog.Logger
	Every   time.Duration
	Retry   time.Duration
	Now     func() time.Time
}

// Keeper keeps the project's caller record: each pass lists the callers that run now, reads their
// classes and writes the whole list. An event only wakes a pass.
//
// If the update gets a conflict, the pass starts again from a new read and a new list of the
// callers. It does not send the same object again. A pass makes at most writeAttempts updates, so
// a conflict on the last one fails the pass even if time remains. A pass that has not ended one
// minute after it started fails, and counts as a failed pass.
type Keeper struct {
	writer  *Writer
	source  runtime.CallerSource
	issuer  string
	classes Classes
	log     *slog.Logger
	every   time.Duration
	retry   time.Duration
	now     func() time.Time
	wake    chan struct{}

	failed        int
	absent        error
	leftOutLogged time.Time
}

// New is a keeper of opts' writer's record.
func New(opts Options) (*Keeper, error) {
	switch {
	case opts.Writer == nil:
		return nil, errors.New("caller records: no writer")
	case opts.Source == nil:
		return nil, errors.New("caller records: no caller source")
	case opts.Issuer == "" || strings.TrimSpace(opts.Issuer) != opts.Issuer:
		return nil, fmt.Errorf("caller records: the callers' token issuer %q is empty or carries whitespace", opts.Issuer)
	case opts.Classes == nil:
		return nil, errors.New("caller records: no store of gateway classes")
	case opts.Every < 0 || opts.Retry < 0:
		return nil, fmt.Errorf("caller records: the period %s and the retry %s may not be negative", opts.Every, opts.Retry)
	}
	k := &Keeper{
		writer: opts.Writer, source: opts.Source, issuer: opts.Issuer, classes: opts.Classes, log: opts.Log,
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

// Wake wakes a pass, which lists the callers and reads each caller's class again. It never blocks,
// and many wakes before the pass wake it once. The gateway-class lane calls it for each row it
// runs, and the caller source for each change of its callers.
func (k *Keeper) Wake() {
	select {
	case k.wake <- struct{}{}:
	default:
	}
}

// Run passes at once, then on each wake and on the pass period, until ctx ends. After a failed
// pass, or while the record is not deployed, a wake does not bring the next pass forward: the
// pass runs at its backoff or its period, so a failing API gets no request for each event.
func (k *Keeper) Run(ctx context.Context) {
	k.source.WatchCallers(k.Wake)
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

type passResult struct {
	absent  error
	err     error
	leftOut []error
	changed bool
	entries int
}

func (k *Keeper) pass(ctx context.Context) passResult {
	bounded, cancel := context.WithTimeout(ctx, passBound)
	defer cancel()
	for attempt := 1; ; attempt++ {
		read, err := k.writer.Read(bounded)
		if err != nil {
			if NotDeployed(err) {
				return passResult{absent: err}
			}
			return passResult{err: err}
		}
		var leftOut []error
		callers, err := k.source.Callers(bounded)
		if err != nil {
			err = fmt.Errorf("list the running callers: %w", err)
			if !errors.Is(err, runtime.ErrCallersIncomplete) {
				return passResult{err: err}
			}
			leftOut = append(leftOut, err)
		}
		entries, failed, err := k.entries(bounded, callers)
		if err != nil {
			return passResult{err: err}
		}
		leftOut = append(leftOut, failed...)
		encoded, err := Encode(entries)
		if err != nil {
			return passResult{err: err}
		}
		if err := k.writer.Write(bounded, read, encoded, k.now()); err != nil {
			switch {
			case apierrors.IsConflict(err) && attempt < writeAttempts:
				continue
			case NotDeployed(err):
				return passResult{absent: err}
			}
			return passResult{err: err}
		}
		return passResult{leftOut: leftOut, changed: read.Data[KeyCallers] != encoded, entries: len(entries)}
	}
}

func (k *Keeper) entries(ctx context.Context, callers []runtime.Caller) ([]Entry, []error, error) {
	kept := make([]runtime.Caller, 0, len(callers))
	var issues []string
	var failed []error
	for _, c := range callers {
		if !c.Controller && c.Issue == "" {
			failed = append(failed, fmt.Errorf("the caller %s runs neither an issue nor the controller", c.UID))
			continue
		}
		if err := k.entryOf(c, runtime.GatewayClass{}).validate(); err != nil {
			failed = append(failed, err)
			continue
		}
		kept = append(kept, c)
		if !c.Controller {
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
	entries := make([]Entry, 0, len(kept))
	for _, c := range kept {
		entries = append(entries, k.entryOf(c, known[c.Issue]))
	}
	return entries, failed, nil
}

func (k *Keeper) entryOf(c runtime.Caller, class runtime.GatewayClass) Entry {
	e := Entry{Issuer: k.issuer, UID: c.UID, Class: ClassOf(class.HighFor(c.Controller))}
	if !c.Controller {
		e.Issue = c.Issue
	}
	return e
}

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
	if result.err != nil {
		wait := k.backoff()
		k.failed++
		k.warn(passFailedLine, []error{result.err}, "retryIn", wait.String())
		return now.Add(wait)
	}
	if k.absent != nil {
		k.absent = nil
		k.log.Info(deployedLine, "project", project, "namespace", Namespace, "name", k.writer.Name())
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

func (k *Keeper) warn(line string, errs []error, attrs ...any) {
	shown := make([]string, 0, min(len(errs), shownErrors))
	for _, err := range errs[:min(len(errs), shownErrors)] {
		shown = append(shown, err.Error())
	}
	k.log.Warn(line, append([]any{"project", k.writer.Project(), "failed", len(errs), "errors", shown}, attrs...)...)
}
