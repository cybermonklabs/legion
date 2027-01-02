//go:build testhooks

package core

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

// TestHooks is the switch of the server's test hooks (Deps.TestHooks). Enabled mounts each hook
// at its two paths (ServedDeclarations) and starts the hooks' fan-out (startTestHooks); a server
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
	// a rollback. register wires it into the server's own seam (ServerHooks.BeforeDeliveryCommit),
	// which takes the transaction too.
	BeforeDeliveryCommit func(ctx context.Context, postKind, postID string) error
	// ProcessID returns the process's serving registration ID, by which each process acknowledges
	// the forget hook (HookForgetDatabase). nil acknowledges by the listener's backend PID, as the
	// other hooks do (cmd/dispatch: processIDTestHook).
	ProcessID              func() string
	ListenerRosterUncached bool
	// SearchItemsWorkerRuns says that a process of the same database runs the search items worker
	// (dispatchd-test's main). Where it is false, as in a test's server, a search of the present
	// drains search_items_queue before it reads, so that it reads each write committed before it.
	SearchItemsWorkerRuns bool
}

func (h TestHooks) BeforeSearchForAPI(ctx context.Context, database *store.Store) error {
	if h.SearchItemsWorkerRuns {
		return nil
	}
	worker, cancel := context.WithCancel(poolguard.WithTransactionTracking(context.Background()))
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()
	_, err := database.DrainSearchItemsQueue(worker, versions.HeadForm)
	if ended := ctx.Err(); err != nil && ended != nil {
		return fmt.Errorf("%w: %v", ended, err)
	}
	return err
}

// Serves reports whether the server serves a route with mark: a test hook's only with the test-hooks
// flag, and every other.
func (hooks TestHooks) Serves(mark routing.TestHookMark) bool { return !mark.Marked() || hooks.Enabled }

type serverTestHooks struct {
	Fanout           *TestHookFanout    `json:"-" dispatch:"private"`
	SlowWrites       sync.Map           `json:"-" dispatch:"private"`
	SlowWritesArming sync.Mutex         `json:"-" dispatch:"private"`
	ConflictHook     *WriteConflictHook `json:"-" dispatch:"private"`

	BeforeDeliveryCommit func(ctx context.Context, tx pgx.Tx, write DeliveryWrite) error `json:"-" dispatch:"private"`
	AfterDeliveryCommit  func(ctx context.Context, write DeliveryWrite)                  `json:"-" dispatch:"private"`

	AfterControllerAdmitted func(ctx context.Context) `json:"-" dispatch:"private"`
	RepeatFoundInFlight     func()                    `json:"-" dispatch:"private"`
	KeptSuccessWithheld     func(*http.Request)       `json:"-" dispatch:"private"`
	DecodedWriteStepped     func()                    `json:"-" dispatch:"private"`

	LiveChecksAwaitingUpgrade atomic.Int64 `json:"-" dispatch:"private"`
	RoomReadsStarted          atomic.Int64 `json:"-" dispatch:"private"`
	RoomReadsAnswered         atomic.Int64 `json:"-" dispatch:"private"`
	HeartbeatChecks           atomic.Int64 `json:"-" dispatch:"private"`
}

func (h *serverTestHooks) RunBeforeDeliveryCommit(ctx context.Context, tx pgx.Tx, write DeliveryWrite) error {
	if h.BeforeDeliveryCommit == nil {
		return nil
	}
	return h.BeforeDeliveryCommit(ctx, tx, write)
}

// RunBeforeCommentCommit runs BeforeDeliveryCommit after the writes of a comment, once intentIDs
// holds the deliveries that they made.
func (h *serverTestHooks) RunBeforeCommentCommit(ctx context.Context, ledger *docs.Ledger, tx pgx.Tx, comment string, intentIDs *[]string) error {
	if h.BeforeDeliveryCommit == nil {
		return nil
	}
	return ledger.AfterWrites(func(*store.WriteBatch) error {
		return h.BeforeDeliveryCommit(ctx, tx, DeliveryWrite{PostKind: model.IntentPostComment, PostID: comment, IntentIDs: *intentIDs})
	})
}

func (h *serverTestHooks) BeforeMessageCommit(ctx context.Context, tx pgx.Tx, message model.Message, intentIDs []string) error {
	if message.Target == nil {
		return nil
	}
	return h.RunBeforeDeliveryCommit(ctx, tx, DeliveryWrite{PostKind: model.IntentPostMessage, PostID: message.ID, IntentIDs: intentIDs})
}

func (h *serverTestHooks) AfterDeliveryCommitForAPI(ctx context.Context, write DeliveryWrite) {
	if h.AfterDeliveryCommit != nil {
		h.AfterDeliveryCommit(ctx, write)
	}
}

func (h *serverTestHooks) RunAfterControllerAdmitted(ctx context.Context) {
	if h.AfterControllerAdmitted != nil {
		h.AfterControllerAdmitted(ctx)
	}
}

func (h *serverTestHooks) RunAfterRepeatFoundInFlight() {
	if h.RepeatFoundInFlight != nil {
		h.RepeatFoundInFlight()
	}
}

func (h *serverTestHooks) RunAfterKeptSuccessWithheld(r *http.Request) {
	if h.KeptSuccessWithheld != nil {
		h.KeptSuccessWithheld(r)
	}
}

func (h *serverTestHooks) afterDecodedWriteStep() {
	if h.DecodedWriteStepped != nil {
		h.DecodedWriteStepped()
	}
}

func (h *serverTestHooks) RunBeforeUpgradeWait() { h.LiveChecksAwaitingUpgrade.Add(1) }

func (h *serverTestHooks) RunAfterRoomReadStart() { h.RoomReadsStarted.Add(1) }

func (h *serverTestHooks) RunAfterRoomReadAnswer() { h.RoomReadsAnswered.Add(1) }

func (h *serverTestHooks) RunAfterHeartbeatCheck() { h.HeartbeatChecks.Add(1) }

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
