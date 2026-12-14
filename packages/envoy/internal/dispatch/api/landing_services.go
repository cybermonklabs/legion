package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Subscriber, Inbox credential and GitHub-result reads run beside the database parts.
// The route roster is shared by all parts that show a route and has the same one-second bound.

// landingServiceBound is how long a landing waits on its listener, broker or GitHub reads before
// leaving the response part null, or, for the internal roster, showing routes as unknown.
//
// The dashboard draws nothing but its skeleton until the landing answers, so the bound is what one
// silent service costs every cold page, and the roster's bound is paid once however many parts
// show a route (startLandingRoster). A part left null costs far less: the page reads it from the
// route it stands in for once it has drawn. The listener's client has envoy.CallWindow, and
// GitHub's results reads have githubapp.RequestTimeout for comparisons and ciReadDeadline for
// their check-run reads, all longer than this cold-page bound.
// A route read as unknown is what its own read answers after routeRosterTimeout, two seconds.
// A listener that answers between one and two seconds is the case the bound trades away: the
// landing seeds the route chips as unknown where the route's own read would have shown the
// route, and the page shows them unknown until those keys go stale (the client's 30,000 ms
// staleTime) and a later read of them answers. So the bound trades a late page against a late
// or an unknown chip, and it is short.
// One second is below routeRosterTimeout, so the landing's roster read never waits a roster fetch out. It is no
// shorter because the bound must be one a healthy service does not meet: a part a healthy
// service misses is null on every landing, which buys back the read the landing exists to save
// and writes a warning about a service that was answering.
const landingServiceBound = time.Second

// landingServicePart is one part a service outside the database answers, read on a goroutine of
// its own while the landing reads its database parts, and ended at landingServiceBound.
//
// The bound is a deadline on the context the read itself runs on, so it stops the outbound call
// rather than only the landing's wait for it. The listener and GitHub clients build outbound
// requests on that context, so net/http abandons a request when the part's deadline ends.
// GitHub's installation lookup and token mint, which
// the process shares between its reads, run on a context of their own, and a read stops waiting
// on them once its own context ends (githubapp's ttlCache.get). The shared roster read also
// stops waiting when its context ends. Each service part has its own connection mark, as each
// database part does, so concurrent reads never share a mark's held connection.
type landingServicePart[T any] struct {
	name string
	// request is the request's own context: its end is the caller going away, which is no
	// failure of the part.
	request context.Context
	// done closes once the read has returned and value, err and late hold what it answered.
	done  chan struct{}
	value T
	err   error
	// late is whether the bound ended the read: it failed once the bound's deadline had passed.
	late bool
}

// startLandingServicePart starts read under landingServiceBound and answers the part wait takes
// its answer from. ctx is the request's, and must hold no pooled connection, which is how every
// caller starts one: on the request's goroutine, which holds none while it starts a part, since
// each database part reads on a mark of its own (startLandingDatabasePart) and the request reads
// the database itself only to resolve a page's display trees, after that page's last part started.
//
// The read runs on a goroutine that can outlive the request: a part no later part waits on, such
// as the roster read on a page that shows no route, runs on to its bound after the answer is
// written. So it starts through s's read-worker barrier (goReadWorker), which the read-class
// drive test joins before it closes a request's window, as every other read stage that can
// outlive its request does. s is a parameter rather than the receiver because a method cannot
// take a type parameter of its own.
func startLandingServicePart[T any](ctx context.Context, s *server, name string, read func(context.Context) (T, error)) *landingServicePart[T] {
	part := &landingServicePart[T]{name: name, request: ctx, done: make(chan struct{})}
	marked, err := store.ForConcurrentRead(ctx)
	if err != nil {
		// A caller that held a connection here is a bug, not a slow service: the part is left out
		// and logged as any read that failed.
		part.err = err
		close(part.done)
		return part
	}
	s.goReadWorker(func() {
		defer close(part.done)
		bounded, cancel := context.WithTimeout(marked, landingServiceBound)
		defer cancel()
		part.value, part.err = read(bounded)
		part.late = part.err != nil && errors.Is(bounded.Err(), context.DeadlineExceeded)
	})
	return part
}

// wait answers the part once its read has returned, at landingServiceBound at the latest, and
// null for a read that failed. A read the bound ended is logged once, naming the part and the
// bound, so an operator sees which service is slow on a landing that answered 200 without it;
// a request that had already ended is logged as nothing, as landingPart logs it, and every other
// failure goes through landingPart. A part never started - a service this deployment does not
// have, or a page that reads nothing from it - is nil, and answers null at once.
func (p *landingServicePart[T]) wait() T {
	var none T
	if p == nil {
		return none
	}
	<-p.done
	if p.late && p.request.Err() == nil {
		slog.Warn("dispatch: the landing left a part out: its service did not answer within the bound",
			"part", p.name, "bound", landingServiceBound)
		return none
	}
	return landingPart(p.request, p.name, p.value, p.err)
}

// landingRosterKey is the context key a landing's roster read (startLandingRoster) is found under.
type landingRosterKey struct{}

// startLandingRoster starts the landing's one read of the route roster, a service part under
// landingServiceBound, and answers ctx carrying it, which getLanding reads every part through.
// Every database part that shows a route takes this read: the Inbox's asks, the pinned issues,
// the board's issues and the issue itself. readRouteRoster finds it in the part's context and
// waits on it instead of reading the roster itself. The read runs on ctx as it came, carrying
// no landing roster, so it reads the roster.
//
// It is one read rather than one per part for two reasons. Every part of one landing shows the
// same route statuses: read part by part, the stored answer could turn stale or be replaced
// between two of them, and one page could show a route live in its inbox and no_holder on its
// board. And a silent listener costs the landing the bound once, paid by the first part that
// shows a route, however many do: a part that reads the roster for itself waits on the listener's
// shared fetch for up to routeRosterTimeout, outside any bound, and read that way a board landing
// with an open ask on a routed issue answered after 2.077 s behind a silent listener
// (TestLandingDoesNotWaitOnASilentListenerForARoutedIssue). A roster the bound left unanswered
// reads every route unknown, which is what a part's own read answers once it has waited the
// listener out, and no database part logs it, since a silent listener is no failed read
// (routeRosterOrUnknown).
//
// ctx is the request's, and must hold no pooled connection: getLanding starts the read before the
// first database part, and the read takes a connection mark of its own, since it reads the stored
// roster row while the database parts read theirs. A ctx that held one is a bug, which every part
// that takes the read logs as a failed read. A deployment with no listener starts nothing and
// answers ctx as it is, since readRouteRoster answers every route unknown there at once, with
// nothing to wait on and so nothing to share.
//
// The part's name, landing.route_roster, takes no arm's prefix, against the rule above
// landingPart, because no log line ever names it: nothing calls wait on this part.
func (s *server) startLandingRoster(ctx context.Context) context.Context {
	if s.deps.Envoy == nil {
		return ctx
	}
	part := startLandingServicePart(ctx, s, "landing.route_roster", func(bounded context.Context) (routeRoster, error) {
		roster, err := s.readRouteRoster(bounded)
		if err != nil && bounded.Err() != nil {
			// The bound, or the request's end, cut the read of the stored roster row short. That
			// is the listener's answer out of this landing's reach, not a failed read of the
			// database, so it answers what a read the bound ended while it waited on the fetch
			// answers: unanswered, with no error, which no database part logs as a failure.
			return endedRouteRoster(bounded), nil
		}
		return roster, err
	})
	return context.WithValue(ctx, landingRosterKey{}, part)
}

// landingRosterRead answers the landing's roster read (startLandingRoster) that ctx carries,
// with taken true, once that read has returned; a ctx that ends first answers endedRouteRoster,
// as readRouteRoster answers a read whose own context ended while it waited on the shared fetch.
// A ctx that carries no landing's read answers taken false, and the caller reads the roster
// itself. The answer is taken from the part's fields, never through wait, which would log the
// roster read as a part of its own: each part that takes the roster logs what it makes of it.
func landingRosterRead(ctx context.Context) (roster routeRoster, taken bool, err error) {
	part, ok := ctx.Value(landingRosterKey{}).(*landingServicePart[routeRoster])
	if !ok {
		return routeRoster{}, false, nil
	}
	select {
	case <-part.done:
		return part.value, true, part.err
	case <-ctx.Done():
		return endedRouteRoster(ctx), true, nil
	}
}

// landingServices is the landing's parts a service outside the database answers that it can ask
// for before it has read anything, each on its way while the database parts are read. A nil
// member is a part not started, which wait answers null.
type landingServices struct {
	issueSubscribers   *landingServicePart[[]subscriber]
	issueResults       *landingServicePart[*issueCheckResults]
	credentialRequests *landingServicePart[json.RawMessage]
}

// startLandingServices starts reads that need only the caller and address. Credentials belong
// to the Inbox alone; the document page starts subscribers once its document is known.
func (s *server) startLandingServices(ctx context.Context, login string, subscriberCaller model.Actor, read landingRequest, trees bool) landingServices {
	var started landingServices
	if read.page == landingPageInbox && s.deps.AgentSecrets != nil {
		started.credentialRequests = startLandingServicePart(ctx, s, "page.credential_requests", func(ctx context.Context) (json.RawMessage, error) {
			body, err := s.loadCredentialPending(ctx, login)
			if err != nil {
				return nil, err
			}
			if !json.Valid(body) {
				return nil, errors.New("the credential route returned invalid JSON")
			}
			return body, nil
		})
	}
	// A deployment with no listener cannot answer subscribers; leave the part null without
	// logging a deployment's configuration as a failed read.
	if s.deps.Envoy != nil && read.page == landingPageIssue {
		started.issueSubscribers = startLandingServicePart(ctx, s, "issue.subscribers", func(ctx context.Context) ([]subscriber, error) {
			project, _, err := issueProject(ctx, s.deps.Store.Pool, read.key)
			if err != nil {
				return nil, fmt.Errorf("read the issue's project: %w", err)
			}
			seen, err := s.seesProject(ctx, subscriberCaller, project)
			if err != nil {
				return nil, err
			}
			if !seen {
				return nil, errorf(apicode.IssueNotFound, "no issue %s", read.key)
			}
			return s.loadSubscribers(ctx, issueSubscriberBases(project, read.key)...)
		})
	}
	// The results read needs no guard: a deployment with no GitHub App answers it from the
	// database alone, as the route does there.
	if read.page == landingPageIssue {
		started.issueResults = startLandingServicePart(ctx, s, "issue.results", func(ctx context.Context) (*issueCheckResults, error) {
			return s.landingIssueResults(ctx, read.key, trees)
		})
	}
	return started
}

// landingIssueResults is the issue page's results part: GET /api/v1/issues/{key}/results with
// no commit named, read through that route's own loader (readIssueResults). That read asks GitHub
// where a check's results are compared with a pull request's head or derived from a CI run, and
// for a caller that may write it stores what GitHub answered, as the route does; so it runs under
// the bound of a service part (startLandingServices), and ctx is the part's own, which that bound
// ends. A read the bound ended is no answer even where it returned one: what GitHub left
// unanswered within the bound is what the route's own read would have waited for, so the body is
// not that route's, and the part is left null for the page to read from the route. Nor does such
// a read leave the process anything the route's read would answer from: a default branch it did
// not read is not held as unreadable (delivery.Branches.DefaultBranchOf), and a commit whose pull
// requests it did not read is not held claimed (comparisonReader.readThroughHead), so the
// route's read asks GitHub again.
func (s *server) landingIssueResults(ctx context.Context, key string, trees bool) (*issueCheckResults, error) {
	results, err := s.readIssueResults(ctx, key, noCommitNamed, trees)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	return &results, nil
}
