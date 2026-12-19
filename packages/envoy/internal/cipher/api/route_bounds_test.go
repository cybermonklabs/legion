package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/leasetime"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/oidc"
)

// boundMargin is how far below the timeout of each of its callers a bounded route must end: the
// time the broker's failure needs to reach a caller that is still waiting, on a loaded pod and
// across the network between them.
const boundMargin = time.Second

// callerTimeout is how long one caller of the broker waits for an answer, read from the constant
// that caller's client is built with, and the name of that constant.
type callerTimeout struct {
	name    string
	timeout time.Duration
}

// TestEachBoundedRouteEndsBeforeItsCallersGiveUp: each route whose callers give up before
// wire.RequestDeadline carries a bound (bounded, routeHandler.bound) at least boundMargin below
// the timeout of every one of its callers, each read from the constant that caller's client is
// built with, or for Dispatch's client, which the broker's tests do not import, the least window
// Dispatch's own tests hold it to. A route with no bound, or with one too close to a caller's
// timeout, ends a store or an upstream that stalls as that caller's leaving, context.Canceled,
// which writes no failure line, so a store that stalls on every request would leave none at all.
// Each row of routes() that carries a bound has its callers listed here, so no bound goes
// unchecked against them.
//
// The named reverts: take bounded off one of the listed rows, or raise wire.ReleaseDeadline to 30
// seconds, and this fails naming the route; bound a row this table does not list, and this fails
// naming the row.
func TestEachBoundedRouteEndsBeforeItsCallersGiveUp(t *testing.T) {
	t.Parallel()
	// The Go clients: agent-secrets and agent-secrets-helper, whose HTTP clients carry
	// leasetime.RenewClientTimeout, and every client of internal/cipherclient.
	goClients := []callerTimeout{
		{"leasetime.RenewClientTimeout", leasetime.RenewClientTimeout},
		{"cipherclient.HTTPClient().Timeout", cipherclient.HTTPClient().Timeout},
	}
	// Dispatch's broker client, the one caller of the routes Dispatch's server relays, at the
	// least window it may have: internal/dispatch/cipher's TestCallTimeoutOutlastsTheRelayedBound
	// holds its CallTimeout to wire.RelayedDeadline + boundMargin or more, so a relayed route is
	// held here to a bound of wire.RelayedDeadline at most.
	dispatch := []callerTimeout{{"Dispatch's least window, wire.RelayedDeadline + boundMargin", wire.RelayedDeadline + boundMargin}}
	// The OAuth provider's callers: Dispatch's sign-in code flow to a broker that is its issuer,
	// whose calls internal/oidc bounds, and the Go clients.
	oauthCallers := append([]callerTimeout{{"oidc.TokenTimeout", oidc.TokenTimeout}}, goClients...)
	callers := map[string][]callerTimeout{
		http.MethodPost + " /v1/grants/{id}/values":             goClients,
		http.MethodPost + " /v1/secrets/{name}/reread":          goClients,
		http.MethodGet + " /v1/pending":                         dispatch,
		http.MethodPost + " /v1/grants/{id}/revoke-by-approver": dispatch,
		http.MethodPost + " /v1/oauth/device_authorization":     oauthCallers,
		http.MethodPost + " /v1/oauth/token":                    oauthCallers,
		http.MethodPost + " /v1/oauth/revoke":                   oauthCallers,
	}
	table := map[string]routeHandler{}
	for _, route := range routes() {
		pattern := route.Method + " " + route.Pattern
		table[pattern] = route.Handler
		if _, listed := callers[pattern]; route.Handler.bound > 0 && !listed {
			t.Errorf("%s is bounded to %s and has no entry in callers: its bound is checked against no caller's timeout", pattern, route.Handler.bound)
		}
	}
	for pattern, timeouts := range callers {
		handler, ok := table[pattern]
		switch {
		case !ok:
			t.Errorf("%s is no row of routes()", pattern)
			continue
		case handler.bound <= 0:
			t.Errorf("%s carries no bound: its callers give up before wire.RequestDeadline, so its row needs bounded", pattern)
			continue
		}
		for _, caller := range timeouts {
			if caller.timeout-handler.bound < boundMargin {
				t.Errorf("%s is bounded to %s, which is not %s below %s (%s): a store that stalls would end as that caller's leaving, with no failure line",
					pattern, handler.bound, boundMargin, caller.name, caller.timeout)
			}
		}
	}
}
