//go:build testhooks

package core

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
)

// TestHooks is the switch of the server's test hooks (Deps.TestHooks). Enabled mounts each hook
// at its two paths (servedDeclarations) and starts the hooks' fan-out (startTestHooks); a server
// built without it mounts none. dispatchd-test's main turns it on. The production build's
// TestHooks is empty.
type TestHooks struct {
	Enabled bool
	// Models are the models a request may name in its Dispatch-Test-Model header in place of
	// Rewrite's and Define's own model (test_model.go; cmd/dispatch: DISPATCH_TEST_MODELS), each
	// with its share of its deployment's pacer. Only a server with Enabled reads the header; nil
	// names none.
	Models map[string]reviewer.Model
	// SafeDelete are the test switches shared with the document service.
	SafeDelete *safedeletehooks.Switches
	// FrozenSearch gives the card's seeding search production's recorded answer to a question in
	// place of the local search (cmd/dispatch: DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE). nil searches
	// the server's own store.
	FrozenSearch *GoingFrozenSearch
	// BeforeDeliveryCommit is what a test process runs inside the transaction of every write
	// that makes a delivery, after its write batch and before its commit, with the kind and the
	// id of the post it writes; its error rolls that write back. nil runs nothing; only a test
	// process sets it (cmd/dispatch: DISPATCH_TEST_DELIVERY_COMMIT, in dispatchd-test), so an
	// end-to-end run can hold a write open at that point and kill the process there, or end it in
	// a rollback. register wires it into the server's own seam (Server.BeforeDeliveryCommit),
	// which takes the transaction too.
	BeforeDeliveryCommit   func(ctx context.Context, postKind, postID string) error
	ListenerRosterUncached bool
}

func (h TestHooks) queueRouteRoster(s *Server, b *pgx.Batch) *queuedRouteRoster {
	if h.ListenerRosterUncached {
		return &queuedRouteRoster{}
	}
	return s.queueStoredRouteRoster(b)
}

func (h TestHooks) finishRouteRoster(ctx context.Context, s *Server, read *queuedRouteRoster, awaitStorage bool) (RouteRoster, error) {
	if h.ListenerRosterUncached {
		return s.ListRouteRoster(ctx), nil
	}
	return s.finishStoredRouteRoster(ctx, read, awaitStorage)
}

type ServerHooks struct {
	Fanout           *TestHookFanout                  `json:"-" dispatch:"private"`
	SlowWrites       sync.Map                         `json:"-" dispatch:"private"`
	SlowWritesArming sync.Mutex                       `json:"-" dispatch:"private"`
	NewIssueOverride atomic.Pointer[NewIssueSettings] `json:"-" dispatch:"private"`
}

// DecodeJSONTestHook is DecodeJSON for a route this tree alone calls: the test hooks, mounted only
// under Deps.TestHooks.Enabled. No page or command of another build reaches one, so a member the
// hook does not declare is a mistake in the test that sent it, and is refused by name rather than
// ignored.
func DecodeJSONTestHook(r *http.Request, value any) error {
	body, err := ReadJSONBody(r, value, MaxJSONRequestBytes, ErrJSONTooLarge)
	if err != nil {
		return err
	}
	return RefuseUndeclaredMembers(value, body)
}

// RefuseUndeclaredMembers is DecodeJSONTestHook's refusal on its own, for a test hook that reads
// its body itself and decodes it after: it answers the error naming the top-level members of body
// that value's type does not declare, and nil when it declares them all.
func RefuseUndeclaredMembers(value any, body []byte) error {
	if undeclared := UndeclaredMembers(value, body); len(undeclared) > 0 {
		return Errorf(apicode.InvalidJSON, "the hook does not take: %s", strings.Join(undeclared, ", "))
	}
	return nil
}
