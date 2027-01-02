package accesslog

import (
	"cmp"
	"context"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/githubrate"
)

// Timing is what a request's line counts of the time the request spent waiting on others, so an
// operator can split its elapsed_ms: its database statements, as db_ms and db_calls (the store's
// pool tracer adds each statement's time from its send to its end, and how many it sent), its
// waits for a pooled connection, as db_wait_ms (that tracer again), its parts for the request pool and
// the system pool, as request_pool_wait_ms and system_pool_wait_ms, its reads of the listener's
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
// DetachedFrom, each on a context that masks the request's line), and a websocket's credential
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
type Timing struct {
	database    atomic.Int64
	statements  atomic.Int64
	poolWait    atomic.Int64
	partWait    [len(sharedParts)]atomic.Int64
	rosterWait  atomic.Int64
	horizonWait atomic.Int64
	githubCalls atomic.Int64
	accessCheck atomic.Int64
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

// PoolPart is the part of the shared pool that a connection is of.
type PoolPart int

const (
	// NoPart is a pool beside the shared one.
	NoPart PoolPart = iota
	// RequestPart is the request pool.
	RequestPart
	// SystemPart is the system pool.
	SystemPart
)

var sharedParts = [...]string{RequestPart: "request_pool_wait_ms", SystemPart: "system_pool_wait_ms"}

// AddPoolWait adds one wait for a connection of a pool, which is part of the shared pool.
func (t *Timing) AddPoolWait(part PoolPart, waited time.Duration) {
	if t != nil {
		t.poolWait.Add(int64(waited))
		t.partWait[part].Add(int64(waited))
	}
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
