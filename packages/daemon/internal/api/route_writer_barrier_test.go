package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// routeWriterRows is the writer rows of internal/daemon's TestEveryTreeWriterTakesTheSharedBarrier
// that an API route calls, here because the routes' server and harness are this package's: each
// prepares a harness and answers its pool and the route's request.
var routeWriterRows = []struct {
	name    string
	prepare func(t *testing.T) (*store.Pool, func(context.Context) error)
}{
	{name: "API route: POST of a handoff completion", prepare: func(t *testing.T) (*store.Pool, func(context.Context) error) {
		h, _ := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
		seedIssueAt(t, h, "LEGION-208", phase.Implementing)
		implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
		written := implementer.writeHandoff("implement", 2)
		request := HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, HandoffID: written, HandoffVersion: 2}
		return h.store.Pool(), func(context.Context) error {
			h.requestUnsettled(http.MethodPost, "/legion/v1/handoff/complete", request, nil)
			return nil
		}
	}},
	{name: "API route: POST of the operator's pod release confirmation (ConfirmPodRelease)", prepare: func(t *testing.T) (*store.Pool, func(context.Context) error) {
		h := newPodReleaseHarness(t)
		h.runtime.ScriptIssuePod("LEGION-208", "pod-a")
		request := OperatorPodReleaseConfirmationRequest{Issue: "LEGION-208", PodUID: "pod-a", Reason: "The operator lets the workspace go."}
		return h.store.Pool(), func(context.Context) error {
			h.requestUnsettled(http.MethodPost, operatorPodReleaseConfirmationRoute, request, operatorAuthorization())
			return nil
		}
	}},
}

// operatorAuthorization is the header of a request the operator makes (harness.operator).
func operatorAuthorization() http.Header {
	return http.Header{"Authorization": {"Bearer " + testOperatorToken}}
}

// TestEveryRouteWriterTakesTheSharedBarrier holds the project barrier exclusive and makes each
// route's request: the transaction the route runs waits behind the holder. Its control, for each
// row, is the same request with no barrier held, which the route answers at once.
func TestEveryRouteWriterTakesTheSharedBarrier(t *testing.T) {
	t.Parallel()
	for _, row := range routeWriterRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			t.Run("with the barrier held", func(t *testing.T) {
				t.Parallel()
				pool, write := row.prepare(t)
				if !testpg.WaitsBehindTheBarrier(t, pool, write) {
					t.Errorf("%s did not wait behind the exclusive barrier", row.name)
				}
			})
			t.Run("control: with no barrier held", func(t *testing.T) {
				t.Parallel()
				_, control := row.prepare(t)
				if !testpg.ReturnsUnheld(t, control) {
					t.Errorf("%s did not return with no barrier held", row.name)
				}
			})
		})
	}
}
