//go:build testhooks

package core

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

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
	BeforeDeliveryCommit func(ctx context.Context, postKind, postID string) error
	// Routes are the hooks a load test sets on a route of the table; its zero value sets none.
	Routes TestRouteHooks
}

// TestRouteHooks are the two faults a load test puts into the server to see its judge fail. A route
// is "<METHOD> <pattern>", as the table mounts it; empty is none.
type TestRouteHooks struct {
	// DelayRoute's every request waits Delay before the route's handler runs, inside the time its
	// access-log line and its series record (cmd/dispatch: DISPATCH_TEST_ROUTE_DELAY).
	DelayRoute string
	Delay      time.Duration
	// PlantRoute's every 2xx JSON answer holds PlantIssue as the server itself reads it, whatever
	// the caller may read (cmd/dispatch: DISPATCH_TEST_PLANT_ITEM).
	PlantRoute string
	PlantIssue string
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
