package accesslog

import (
	"cmp"
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/githubrate"
)

// Timing is what a request's line counts of the time the request spent waiting on others, so an
// operator can split its elapsed_ms: its database statements, as db_ms and db_calls (the store's
// pool tracer adds each statement's time from its send to its end, and how many it sent), its
// waits for a pooled connection, as db_wait_ms (that tracer again), its reads of the listener's
// session list, as roster_wait_ms (api's ReadRouteRoster), the waits of its since reads for a
// safe horizon of the event log, as horizon_wait_ms (api's SinceHorizon, so not the wait of a live
// socket's first subscription), and its requests to GitHub, as github_calls (GitHubTransport).
// horizon_wait_ms overlaps db_ms and db_wait_ms: a request that starts an
// observation of the horizon is charged that observation's statements and its wait for a connection
// there too. They add through the request's context (TimingOf), so work run
// on another context - the server's lifetime, a background worker's, a context Detached masks -
// adds nothing to the line. That work is the listener fetch behind roster_wait_ms and its write of
// the stored copy (api's ReadRouteRoster), the work a request hands to the background, which is a
// broadcast's delivery, a question's answering run and the store of display trees (api's
// DetachedFrom, each on a context that masks the request's line), the record of a limit that GitHub
// answered (githubapp's LimitRecordTimeout), the give-back of a GitHub permit that no request used
// (delivery's commitPullPacing), and a websocket's credential
// checks of its caller, once a second (api's WhileCallerResolves, api.Deps.CredentialCheck). Each
// add is atomic: statements a request runs side by side each add their own time, so db_ms can
// pass elapsed_ms.
// The time is the real clock's, whatever clock elapsed_ms is read on (HandlerOn), but for
// horizon_wait_ms, whose wait runs on the server's own (api.Deps.Clock), and each sum
// is kept in nanoseconds and cut to milliseconds once, when the line is written.
// A query's time runs from its send until its rows are closed, so it includes reading and
// scanning them, and a batch's until its results are closed. A transaction's begin and its
// commit each count as a statement, as does each query of a batch and each copy. A statement
// that pgx prepares first counts once, and the prepare's time is part of that statement's time.
// A wait for a pooled connection includes the time to open a new connection, and a wait that
// failed still counts.
//
// It also holds what a wait for a pooled connection needs to know of its request (connwait):
// whether the request has had one of its own, how long it waited before the first, whether a wait of it was
// refused, whether it has committed and whether it called anything outside. Three of its waits are on
// the line of a request that has them, each the longest of its kind: db_first_wait_ms, up to the
// request's first connection, and db_later_wait_ms, after it, are the waits that connwait bounds, the
// wait of a shared read that the request joined included, which db_wait_ms leaves out;
// db_wait_after_commit_ms began after the request had committed.
//
// A request that the server sends itself for another request, on that one's context, has a Timing of
// its own. What it commits is the outer request's work too, so neither waits under a bound after it.
type Timing struct {
	database    atomic.Int64
	statements  atomic.Int64
	poolWait    atomic.Int64
	rosterWait  atomic.Int64
	horizonWait atomic.Int64
	githubCalls atomic.Int64
	accessCheck atomic.Int64

	started         atomic.Bool
	startMu         sync.Mutex
	startCame       chan struct{}
	unconnectedWait atomic.Int64
	firstWait       atomic.Int64
	laterWait       atomic.Int64
	commits         atomic.Int64
	commitWait      atomic.Int64
	outside         atomic.Bool
	unbounded       atomic.Bool
	refusedWait     atomic.Bool
	refusal         refusal

	outer *Timing
}

// TimingOf is the Timing of the request whose line ctx carries, or nil for a context that carries
// none: one no request made, or one Detached masks. Every method of a nil *Timing does nothing, so
// a caller adds to what it is given without asking first.
func TimingOf(ctx context.Context) *Timing {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return nil
	}
	return &rec.timing
}

// AddDatabase adds one send to the database: spent, from its send to its end, and statements, how
// many statements it sent (one for a statement sent on its own, a batch's count of queries).
func (t *Timing) AddDatabase(spent time.Duration, statements int) {
	if t == nil {
		return
	}
	t.database.Add(int64(spent))
	t.statements.Add(int64(statements))
}

// AddPoolWait adds one wait for a pooled connection.
func (t *Timing) AddPoolWait(waited time.Duration) {
	if t != nil {
		t.poolWait.Add(int64(waited))
	}
}

// NoteStart notes that the request has had a pooled connection of its own. That of a read it shares
// with others is none.
func (t *Timing) NoteStart() {
	if t == nil || t.started.Load() {
		return
	}
	t.startMu.Lock()
	defer t.startMu.Unlock()
	if t.started.CompareAndSwap(false, true) && t.startCame != nil {
		close(t.startCame)
	}
}

// Started reports whether the request, or the one it was sent for, has had a pooled connection of its
// own.
func (t *Timing) Started() bool {
	return t != nil && (t.started.Load() || t.outer.Started())
}

// StartCame is closed once the request has had a pooled connection of its own.
func (t *Timing) StartCame() <-chan struct{} {
	t.startMu.Lock()
	defer t.startMu.Unlock()
	if t.startCame == nil {
		t.startCame = make(chan struct{})
		if t.started.Load() {
			close(t.startCame)
		}
	}
	return t.startCame
}

// AddUnconnectedWait adds one wait of a request that had had no connection of its own until its end, which the
// waits after it take off their bound, and keeps the longest.
func (t *Timing) AddUnconnectedWait(waited time.Duration) {
	if t != nil {
		t.unconnectedWait.Add(int64(waited))
		keepLongest(&t.firstWait, waited)
	}
}

// AddLaterWait keeps the longest bounded wait of a request that had had a connection of its own.
func (t *Timing) AddLaterWait(waited time.Duration) {
	if t != nil {
		keepLongest(&t.laterWait, waited)
	}
}

func keepLongest(kept *atomic.Int64, waited time.Duration) {
	for longest := kept.Load(); int64(waited) > longest; longest = kept.Load() {
		if kept.CompareAndSwap(longest, int64(waited)) {
			return
		}
	}
}

// UnconnectedWait is how long the request has waited in all before its first connection of its own.
func (t *Timing) UnconnectedWait() time.Duration {
	if t == nil {
		return 0
	}
	return time.Duration(t.unconnectedWait.Load())
}

// NoteCommit notes that the request sends a commit of its own work, and that the request it was sent
// for does. TakeBackCommit undoes it where the database proves that the commit stored nothing.
func (t *Timing) NoteCommit() { t.addCommits(1) }

// TakeBackCommit undoes one NoteCommit.
func (t *Timing) TakeBackCommit() { t.addCommits(-1) }

func (t *Timing) addCommits(sent int64) {
	for ; t != nil; t = t.outer {
		t.commits.Add(sent)
	}
}

// Committed reports whether the request has committed work of its own, or is about to.
func (t *Timing) Committed() bool { return t != nil && t.commits.Load() > 0 }

// AddWaitAfterCommit keeps the longest wait for a pooled connection that began after the request
// had committed.
func (t *Timing) AddWaitAfterCommit(waited time.Duration) {
	if t != nil {
		keepLongest(&t.commitWait, waited)
	}
}

// Unbound ends every bound on the request's waits for a pooled connection.
func (t *Timing) Unbound() {
	if t != nil {
		t.unbounded.Store(true)
	}
}

// Unbounded reports whether the request's waits for a pooled connection have no bound: it has
// committed, another service did or may have done a write that it asked for, its answer has begun and is
// no refusal of one of them, it is background work (AsBackground), or it was sent for a request whose own
// waits have none.
func (t *Timing) Unbounded() bool {
	return t != nil && (t.unbounded.Load() || t.Committed() || t.outer.Unbounded())
}

type refusal struct {
	make, close sync.Once
	came        chan struct{}
}

func (r *refusal) signal() chan struct{} {
	r.make.Do(func() { r.came = make(chan struct{}) })
	return r.came
}

// NoteRefusedWait notes that a wait of the request for a pooled connection was refused.
func (t *Timing) NoteRefusedWait() {
	if t != nil {
		t.refusedWait.Store(true)
		t.refusal.close.Do(func() { close(t.refusal.signal()) })
	}
}

// Refusal is closed once a wait of the request for a pooled connection was refused. It is nil for a nil t.
func (t *Timing) Refusal() <-chan struct{} {
	if t == nil {
		return nil
	}
	return t.refusal.signal()
}

// RefusedWait reports whether a wait of the request for a pooled connection was refused.
func (t *Timing) RefusedWait() bool { return t != nil && t.refusedWait.Load() }

// CalledOutside reports whether the request has called another service (NoteOutsideCall), GitHub
// among them.
func (t *Timing) CalledOutside() bool {
	return t != nil && (t.outside.Load() || t.githubCalls.Load() > 0)
}

// NoteOutsideCall notes that the request of ctx calls another service, so a refusal of it no longer
// says that nothing ran. A check of the request's own credential is no such call.
func NoteOutsideCall(ctx context.Context) {
	if t := TimingOf(ctx); t != nil {
		t.outside.Store(true)
	}
}

type backgroundKey struct{}

// AsBackground is ctx for work that the server does through one of its own routes and that no caller
// waits for: a request served on it waits for a pooled connection without a bound.
func AsBackground(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundKey{}, true)
}

// AddRosterWait adds one read of the listener's session list.
func (t *Timing) AddRosterWait(waited time.Duration) {
	if t != nil {
		t.rosterWait.Add(int64(waited))
	}
}

// AddHorizonWait adds one wait of a since read for a safe horizon of the event log.
func (t *Timing) AddHorizonWait(waited time.Duration) {
	if t != nil {
		t.horizonWait.Add(int64(waited))
	}
}

// AddAccessCheck adds one authoritative grant read, or the setting of the rights it found on the
// transaction, to the request's access-check time.
func (t *Timing) AddAccessCheck(spent time.Duration) {
	if t != nil {
		t.accessCheck.Add(int64(spent))
	}
}

type gitHubCallsKey struct{}

// CountGitHubCalls counts the requests a background operation sends through GitHubTransport.
// A shared fetch's requests belong to the operation that started it, not to its waiters.
func CountGitHubCalls(ctx context.Context) (context.Context, *atomic.Int64) {
	count := new(atomic.Int64)
	return context.WithValue(ctx, gitHubCallsKey{}, count), count
}

// GitHubTransport is base, http.DefaultTransport where base is nil, adding each request it hands
// to base to the github_calls of the request whose line the request's context carries (TimingOf),
// whatever GitHub answers. The App's client (githubapp.New) sends through it its REST and GraphQL
// calls, its installation lookups and token mints and the web app's GitHub reads
// (/api/github/rest/), and the account link's client (githuboauth.New) its code exchange,
// refresh, /user read and revocation, so an answer a client serves from its cache, and a request
// a rate limit holds before it is sent, add nothing, a revalidation GitHub answers 304 adds one,
// and a redirect a client follows is two requests. A shared fetch keeps the values of the context
// of the request that started it (githubapp's ttlCache.get, githubapi's responseCache.read), so
// its requests count on that request's line alone, and on none of those that wait on it, while
// that request still waits on it: the fetch runs on after that request stops waiting, and a
// request it sends once that request's line is written counts on no line. A request
// githubrate.WithoutCounting marks is no request to GitHub (githubapp's download of an artifact
// from the storage GitHub redirects to), and adds nothing.
func GitHubTransport(base http.RoundTripper) http.RoundTripper {
	return gitHubTransport{base: cmp.Or(base, http.DefaultTransport)}
}

type gitHubTransport struct {
	base http.RoundTripper
}

func (t gitHubTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	ctx := request.Context()
	var count *atomic.Int64
	if timing := TimingOf(ctx); timing != nil {
		count = &timing.githubCalls
	} else {
		count, _ = ctx.Value(gitHubCallsKey{}).(*atomic.Int64)
	}
	if count != nil && githubrate.Counted(ctx) {
		count.Add(1)
	}
	return t.base.RoundTrip(request)
}
