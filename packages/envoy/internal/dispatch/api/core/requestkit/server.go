package requestkit

import (
	"net/http"

	"strings"

	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

// DefaultSocketCheckBound is how long one check of a socket's credential, and one read of a
// document socket's project, may take before the socket closes for a reopen (WhileCallerResolves,
// startBoundedCheck). It bounds how long a sign-in's or a personal token's sockets outlive its
// revocation on another process. No answer read after the revocation admits the credential, and
// an answer read before it serves no check once identity.IdentityCacheTTL, five seconds, has
// passed since its read began, kept or joined: identity.Cache.join reads again for a caller whose
// joined answer is that old, and refuses one whose second answer is too. The check after that
// falls within defaultCredentialCheck, one second, and ends within this bound, three seconds: so
// the socket closes within nine seconds of the revocation, which leaves a second of the ten for
// the close to reach the page. An entry, a statement and the broker's answer come well inside it;
// what does not is a pool or a lock holding the database back, or a sign-in's check that renews
// its person's membership with the sign-in issuer, which a process does for a person at most once
// an hour after a renewal that succeeded (identity.MembershipMaxAge) and which may take up to that
// refresh's own bound (identity.Membership.Confirm). Such a check closes the socket for a reopen
// rather than keep it open on a membership not yet judged again. The reopened upgrade waits for
// the same refresh, which Membership.Confirm shares per person, under its own request's time: no
// check of a socket starts before its upgrade has resolved its caller (WhileCallerResolves). Each
// runs from that resolution on, beside the reads the upgrade's gate makes after it: the live
// socket's viewer read (liveSocketViewer) and the document socket's viewer and room reads
// (documentSocketViewer, seenDocumentSocket), so the gate's wait adds nothing to the nine seconds.
const DefaultSocketCheckBound = 3 * time.Second

func RouteWrites(route core.ApiRoute) bool { return route.Method != http.MethodGet }

// LiveUpgradeResolvedKey carries, on a live socket's request, the channel the sight gate's viewer
// read closes once the upgrade's own resolution of its caller has returned (liveSocketViewer,
// liveUpgradeResolved). WhileCallerResolves arms the socket's first check only once it has closed.
type LiveUpgradeResolvedKey struct{}

// TrackTransactions marks the request's context for the pool's nested-acquire check
// (poolguard.WithTransactionTracking), for a mount beside the route table: the websockets.
func TrackTransactions(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(poolguard.WithTransactionTracking(r.Context())))
	}
}

// roomReadInterval is how often an open document socket reads whether the credential that admitted
// it still reads the project of the room's document (documentSocketStillReadsRoom), on a timer of
// its own (WhileCallerResolves). A read ends within DefaultSocketCheckBound, so a change that hides
// the project while the socket is open closes it within nine seconds, which leaves the close one
// second to reach the page within the ten seconds that a reader who lost the project may still read.
// The project read is a statement, so it keeps that pace beside the checks, which judge the
// credential every CredentialCheck from memory.
const RoomReadInterval = 6 * time.Second

func refusedStatus(refused *apicode.Refused, r *http.Request) int {
	_, status, _ := apirefusal.VersionPair(core.RequestRefusalForm(r), refused.Code)
	return status
}

func limitedGateActor(caller core.RuleCaller) model.Actor {
	if caller.Broker || caller.Actor.Owner != nil {
		return caller.Actor
	}
	return model.Actor{}
}

// CallerIntrospectionRefusalSuffix is the end of the message that refuses a results-only, a
// deploys-only, an approve-only or a read-only token, or Legion's staging publisher: the
// caller-introspection routes the server mounts, which each of them may also call. The same
// message names both sets of routes on every refusal, /api/v1 and GET /ws/live included.
func CallerIntrospectionRefusalSuffix(routes []core.ApiRoute) string {
	var names []string
	for _, route := range routes {
		if route.CallerIntrospection {
			names = append(names, route.Method+" "+route.Pattern)
		}
	}
	if len(names) == 0 {
		return ": nothing ran"
	}
	return " and the caller-introspection routes (" + strings.Join(names, ", ") + "): nothing ran"
}
