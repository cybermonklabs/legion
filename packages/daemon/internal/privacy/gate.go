// Package privacy holds project work until a fresh Dispatch read permits it.
package privacy

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

const (
	PollInterval = 10 * time.Second
	FreshFor     = 15 * time.Second
)

// Reader is the daemon's own Dispatch client, not the workflow's larger interface.
type Reader interface {
	ProjectPrivacy(context.Context, string) (dispatch.Privacy, error)
}

// Clock is the part of internal/clock.Clock polling needs. Real and clocktest.Fake fit it.
type Clock interface {
	Now() time.Time
	Sleep(context.Context, time.Duration) error
}

// Reason is a launch hold, never a failed launch attempt. Later gates add their own named reasons
// to the daemon's LaunchHold callback without changing supervision's held-try mechanism.
type Reason string

const (
	StateUnread                 Reason = "stateUnread"
	ProbePending                Reason = "probePending"
	PrivatePlacementUnavailable Reason = "privatePlacementUnavailable"
	StoreFencePending           Reason = "storeFencePending"
	ReturnPending               Reason = "returnPending"
	OutputHeld                  Reason = "outputHeld"
	// RepositoryNotAdmitted and RepositoryUnread hold one start of an issue (AdmitsRepository).
	RepositoryNotAdmitted Reason = "repositoryNotAdmitted"
	RepositoryUnread      Reason = "repositoryUnread"
)

// Read retains the last answer and the time and error of the last attempt. An error keeps the
// previous answer for consumers of the last known state, but never permits work on that answer.
type Read struct {
	Privacy dispatch.Privacy
	At      time.Time
	Err     error
}

type Options struct {
	Clock Clock
	// OnRead receives each read, including failures, independently of stderr. The output process
	// uses this to carry state on a separate pipe; it must never have to discover state by reading
	// the same gated stderr pipe whose contents wait for that state.
	// It completes before Last publishes the read: the output child waits for the parent's
	// acknowledgement of the output boundary before the read releases any waiting work.
	OnRead func(Read)
	Log    *slog.Logger
}

type Gate struct {
	project      string
	reader       Reader
	clock        Clock
	onRead       func(Read)
	log          *slog.Logger
	mu           sync.Mutex
	last         Read
	flight       chan struct{}
	changed      chan struct{}
	probePending bool
	// private is whether the daemon's runtime can place the project's work privately: false
	// until the runtime that places private work says so (SetPrivatePlacement), so every closing
	// or private launch is held where no runtime can place it, under tmux among them.
	private         bool
	oldServerLogged bool
	outputHeld      bool
	// repositories is the start rule's reads (SetRepositoryReads), and repositoryHolds the hold
	// each held claim's line last named (noteAdmission).
	repositories    RepositoryReads
	repositoryHolds map[string]string
}

func New(project string, reader Reader, o Options) *Gate {
	if o.Clock == nil {
		o.Clock = clock.Real()
	}
	g := &Gate{project: project, reader: reader, clock: o.Clock, onRead: o.OnRead, log: o.Log, changed: make(chan struct{})}
	if reader == nil {
		g.last.Privacy = dispatch.Privacy{Project: project, State: dispatch.PrivacyPublic}
	}
	return g
}

// Last never reads Dispatch. Before the first attempt its time is zero.
func (g *Gate) Last() Read { g.mu.Lock(); defer g.mu.Unlock(); return g.last }

// Current is the last read as a start may act on it now, without a network request.
func (g *Gate) Current() Read { return g.current(g.Last()) }

// Changed closes at the next completed read, even an unchanged or failed one, and at a change of
// the probe hold. A consumer takes the channel before inspecting Last, so no read is missed.
func (g *Gate) Changed() <-chan struct{} { g.mu.Lock(); defer g.mu.Unlock(); return g.changed }
func (g *Gate) signalLocked()            { close(g.changed); g.changed = make(chan struct{}) }

func (g *Gate) SetProbePending(pending bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.probePending != pending {
		g.probePending = pending
		g.signalLocked()
	}
}

// SetPrivatePlacement says whether the daemon's runtime places work privately. Only a runtime
// that routes a launch to the private placement may set it; a public runtime never does.
func (g *Gate) SetPrivatePlacement(available bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.private != available {
		g.private = available
		g.signalLocked()
	}
}

// SetOutputHeld applies the parent's pipe/store backpressure to new work. The state reader
// never asks this hold: its next deciding read is what releases a full output store.
func (g *Gate) SetOutputHeld(held bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.outputHeld != held {
		g.outputHeld = held
		g.signalLocked()
	}
}

// Fresh reads first only when no attempt exists or the last attempt is older than FreshFor.
// Concurrent readers share the in-flight request; their own cancellation still ends their wait.
// What it answers is fresh when it returns: an answer whose request began more than FreshFor
// before that, as a slow Dispatch or a late wake makes one, is answered as ErrStale for every
// caller of that read, and Last keeps the answer itself.
func (g *Gate) Fresh(ctx context.Context) Read { return g.read(ctx, false) }

// Refresh always asks Dispatch. The poller and a confirmation refused as stale use this.
func (g *Gate) Refresh(ctx context.Context) Read { return g.read(ctx, true) }

func (g *Gate) read(ctx context.Context, force bool) Read {
	if g.reader == nil {
		return g.Last()
	}
	g.mu.Lock()
	if active := g.flight; active != nil {
		g.mu.Unlock()
		select {
		case <-ctx.Done():
			return Read{Err: ctx.Err()}
		case <-active:
		}
		return g.current(g.Last())
	}
	if !force && !g.last.At.IsZero() && g.clock.Now().Sub(g.last.At) <= FreshFor {
		r := g.last
		g.mu.Unlock()
		return r
	}
	g.flight = make(chan struct{})
	previous := g.last
	g.mu.Unlock()
	// Count freshness from the request's start, not from a possibly delayed response.
	at := g.clock.Now()
	answer, err := g.reader.ProjectPrivacy(ctx, g.project)
	r := Read{Privacy: answer, At: at, Err: err}
	if err != nil {
		r.Privacy = previous.Privacy
	}
	if g.onRead != nil {
		g.onRead(r)
	}
	g.mu.Lock()
	g.last = r
	g.mu.Unlock()
	g.diagnose(previous, r)
	g.mu.Lock()
	close(g.flight)
	g.flight = nil
	g.signalLocked()
	g.mu.Unlock()
	return g.current(r)
}

// ErrStale is a read whose answer is older than FreshFor at the moment a caller would act on it:
// no fresh read, so it holds work as a failed read does.
var ErrStale = errors.New("privacy: the state read is older than FreshFor")

// current is r as a caller may act on it now: r itself while its answer is at most FreshFor old,
// and ErrStale past that. The gate's last state (Last, OnRead) keeps the answer whatever its age.
func (g *Gate) current(r Read) Read {
	if r.Err == nil && !r.At.IsZero() && g.clock.Now().Sub(r.At) > FreshFor {
		r.Err = ErrStale
	}
	return r
}

// Run polls from the boot's first read. Calling it without one makes that first attempt here.
func (g *Gate) Run(ctx context.Context) {
	if g.reader == nil {
		return
	}
	if g.Last().At.IsZero() {
		g.Refresh(ctx)
	}
	for ctx.Err() == nil {
		if err := g.clock.Sleep(ctx, max(0, g.Last().At.Add(PollInterval).Sub(g.clock.Now()))); err != nil {
			return
		}
		if ctx.Err() != nil {
			return
		}
		g.Refresh(ctx)
	}
}

// PlacementHold does not read the probe hold: the probe itself must be allowed to run before it
// can release launches. The placement router uses the same read and readiness checks.
func (g *Gate) PlacementHold(ctx context.Context) Reason {
	if g.reader == nil {
		return ""
	}
	g.mu.Lock()
	outputHeld := g.outputHeld
	g.mu.Unlock()
	if outputHeld {
		return OutputHeld
	}
	r := g.Fresh(ctx)
	if r.Err != nil || r.At.IsZero() {
		return StateUnread
	}
	switch r.Privacy.State {
	case dispatch.PrivacyPublic:
		if !r.Privacy.PublicReady() {
			return ReturnPending
		}
	case dispatch.PrivacyClosing, dispatch.PrivacyPrivate:
		g.mu.Lock()
		private := g.private
		g.mu.Unlock()
		if !private {
			return PrivatePlacementUnavailable
		}
		if !r.Privacy.PrivateReady() {
			return StoreFencePending
		}
	default:
		return StateUnread
	}
	return ""
}

func (g *Gate) LaunchHold(ctx context.Context) Reason {
	if g.reader == nil {
		return ""
	}
	if reason := g.PlacementHold(ctx); reason != "" {
		return reason
	}
	g.mu.Lock()
	pending := g.probePending
	g.mu.Unlock()
	if pending {
		return ProbePending
	}
	return ""
}

// diagnose never logs a refusal's text, an error or any project content. OnRead is the independent
// state diagnostic path; this log is optional, so a state pipe never depends on draining stderr.
func (g *Gate) diagnose(previous, current Read) {
	if g.log == nil {
		return
	}
	if current.Privacy.RouteNotServed && !g.oldServerLogged {
		g.oldServerLogged = true
		g.log.Info("privacy: Dispatch does not serve the privacy route; the project is public", "project", g.project, "state", dispatch.PrivacyPublic, "code", "NO_ROUTE")
	}
	if current.Err != nil {
		g.log.Warn("privacy: the state read failed; project work is held", "project", g.project, "code", ReadCode(current.Err))
	} else if StateChanged(previous, current) {
		g.log.Info("privacy: the project state was read", "project", g.project, "state", current.Privacy.State, "closing_since", current.Privacy.ClosingSince)
	}
}

// ReadCode is a failed read's identifier, never its error text or response body.
func ReadCode(err error) string {
	if err == nil {
		return ""
	}
	var refusal *dispatch.Error
	if errors.As(err, &refusal) {
		return refusal.Code
	}
	return "STATE_UNREAD"
}

// StateChanged keeps state diagnostics on the first read, recovery, and actual transitions,
// not every successful poll. The output parent and the in-process gate share the same rule.
func StateChanged(previous, current Read) bool {
	return previous.At.IsZero() || previous.Err != nil ||
		previous.Privacy.State != current.Privacy.State ||
		!sameTime(previous.Privacy.ClosingSince, current.Privacy.ClosingSince) ||
		!sameTime(previous.Privacy.PublicSince, current.Privacy.PublicSince)
}
func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}
