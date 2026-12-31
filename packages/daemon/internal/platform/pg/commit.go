package pg

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"runtime/debug"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/puddle/v2"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type BeginPool interface {
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

func logOf(pool BeginPool) *slog.Logger {
	if layer := layerOf(pool); layer != nil {
		return layer.logger()
	}
	return slog.Default()
}

func clockOf(pool BeginPool) clock.Clock {
	if layer := layerOf(pool); layer != nil && layer.clock != nil {
		return layer.clock
	}
	return clock.Real()
}

var ErrCommitOutcomeUnknown = errors.New("the store did not say whether the transaction committed")

var ErrTransactionOnAnotherPool = errors.New("store: a transaction on another pool was opened inside an open transaction")

var ErrJoinOfOtherOptions = errors.New("store: a transaction asked for other options than the open transaction it would join")

var ErrSavepointNotEnded = errors.New("store: a joined write's savepoint was neither rolled back nor released, so its transaction does not commit")

const (
	commitReplyBound  = 1 * time.Second
	outcomeReadBound  = 1 * time.Second
	outcomePollStep   = 50 * time.Millisecond
	outcomeRetryFirst = 1 * time.Second
	outcomeRetryMax   = 30 * time.Second
)

const CommitSettleBound = commitReplyBound + outcomeReadBound

type afterAcquireKey struct{}

type afterAcquire struct{ acquire, write time.Duration }

func BoundAfterAcquire(ctx context.Context, acquire, write time.Duration) (context.Context, context.CancelFunc) {
	bounded, cancel := context.WithTimeout(ctx, acquire+write+CommitSettleBound)
	return context.WithValue(bounded, afterAcquireKey{}, &afterAcquire{acquire: acquire, write: write}), cancel
}

func afterAcquireOf(ctx context.Context) *afterAcquire {
	bound, _ := ctx.Value(afterAcquireKey{}).(*afterAcquire)
	return bound
}

func WithoutWriteBound(ctx context.Context) context.Context {
	return context.WithValue(ctx, afterAcquireKey{}, (*afterAcquire)(nil))
}

func (b *afterAcquire) writing(ctx context.Context) (context.Context, context.CancelFunc) {
	if b == nil {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, b.write)
}

func (b *afterAcquire) writingFrom(ctx context.Context, handedOut time.Time) (context.Context, context.CancelFunc) {
	if b == nil {
		return ctx, func() {}
	}
	return context.WithDeadline(ctx, handedOut.Add(b.write))
}

func (b *afterAcquire) acquiring(ctx context.Context) (context.Context, context.CancelFunc) {
	if b == nil {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, b.acquire)
}

func (b *afterAcquire) running(ctx context.Context, tx pgx.Tx) (context.Context, context.CancelFunc) {
	if own, ok := tx.(*storeTx); ok && !own.handedOut.IsZero() {
		return b.writingFrom(ctx, own.handedOut)
	}
	return b.writing(ctx)
}

func (b *afterAcquire) notBegun(ctx, acquiring context.Context, err error) error {
	if b != nil && ctx.Err() == nil && acquiring.Err() != nil {
		return fmt.Errorf("%w (%s): %w", ErrAcquireBound, b.acquire, err)
	}
	return err
}

var ErrAcquireBound = errors.New("store: the pool handed out no connection within the wait for one")

type BegunWriteError interface {
	error
	WriteBegun() bool
}

func writeBegun(err error) error {
	if err == nil {
		return nil
	}
	return begunError{err}
}

type begunError struct{ err error }

var _ BegunWriteError = begunError{}

func (e begunError) Error() string { return e.err.Error() }

func (e begunError) Unwrap() error { return e.err }

func (begunError) WriteBegun() bool { return true }

type commitHooksKey struct{}

type commitScope struct {
	first             []func()
	hooks             []func()
	unknown           []func()
	beforeRelease     []func()
	before            []func(context.Context, pgx.Tx) error
	guards            map[any]func()
	releasing         bool
	tx                pgx.Tx
	pool              BeginPool
	options           pgx.TxOptions
	writing           atomic.Bool
	savepointNotEnded error
}

func scopeOf(ctx context.Context) *commitScope {
	scope, _ := ctx.Value(commitHooksKey{}).(*commitScope)
	return scope
}

// BeforeCommit registers a write in the current transaction after its body and before its commit.
func BeforeCommit(ctx context.Context, fn func(context.Context, pgx.Tx) error) {
	scope := writingScope(ctx, "pg.BeforeCommit")
	scope.before = append(scope.before, fn)
}

// HoldForCommit starts a guard once for this transaction. A guard releases
// after the commit attempt or the rollback, before post-commit hooks.
func HoldForCommit(ctx context.Context, key any, acquire func() (func(), bool)) bool {
	scope := writingScope(ctx, "pg.HoldForCommit")
	if _, held := scope.guards[key]; held {
		return true
	}
	release, held := acquire()
	if !held {
		return false
	}
	if scope.guards == nil {
		scope.guards = make(map[any]func())
	}
	scope.guards[key] = release
	return true
}

func (s *commitScope) releaseGuards() {
	for key, release := range s.guards {
		delete(s.guards, key)
		release()
	}
}

func OnCommit(ctx context.Context, fn func()) {
	scope := writingScope(ctx, "pg.OnCommit")
	scope.hooks = append(scope.hooks, fn)
}

func OnCommitFirst(ctx context.Context, fn func()) {
	scope := writingScope(ctx, "pg.OnCommitFirst")
	scope.first = append(scope.first, fn)
}

func TryOnCommitFirst(ctx context.Context, limit int, fn func()) bool {
	scope := writingScope(ctx, "pg.TryOnCommitFirst")
	if len(scope.first) >= limit {
		return false
	}
	scope.first = append(scope.first, fn)
	return true
}

func OnCommitOutcomeUnknown(ctx context.Context, fn func()) {
	scope := writingScope(ctx, "pg.OnCommitOutcomeUnknown")
	scope.unknown = append(scope.unknown, fn)
}

func OnCommitReleasing(ctx context.Context, release func()) {
	scope := writingScope(ctx, "pg.OnCommitReleasing")
	scope.releasing = true
	scope.hooks = append(scope.hooks, func() {
		runHooks(scope.beforeRelease)
		release()
	})
}

func OnCommitBeforeRelease(ctx context.Context, fn func()) {
	scope := writingScope(ctx, "pg.OnCommitBeforeRelease")
	if !scope.releasing {
		scope.hooks = append(scope.hooks, fn)
		return
	}
	scope.beforeRelease = append(scope.beforeRelease, fn)
}

func writingScope(ctx context.Context, caller string) *commitScope {
	scope := scopeOf(ctx)
	if scope == nil {
		panic(caller + " outside a transaction's commit scope (store.Transact)")
	}
	if !scope.writing.Load() {
		panic(caller + " on a transaction whose write has returned (store.Transact): the hook would never run")
	}
	return scope
}

func CommitScoped(ctx context.Context) bool {
	scope := scopeOf(ctx)
	return scope != nil && scope.writing.Load()
}

func CommitOptions(ctx context.Context) (pgx.TxOptions, bool) {
	if scope := scopeOf(ctx); scope != nil && scope.writing.Load() {
		return scope.options, true
	}
	return pgx.TxOptions{}, false
}

func LoggerOf(ctx context.Context) *slog.Logger {
	if scope := scopeOf(ctx); scope != nil {
		return logOf(scope.pool)
	}
	return slog.Default()
}

func TransactRaw(ctx context.Context, pool BeginPool, options pgx.TxOptions, write func(ctx context.Context, tx pgx.Tx) error) (err error) {
	bound := afterAcquireOf(ctx)
	if open := scopeOf(ctx); open != nil && open.writing.Load() {
		joining, stop := bound.writing(ctx)
		defer stop()
		return writeBegun(open.join(joining, pool, options, write))
	}
	if firstOf(ctx) != nil && layerOf(pool) == nil {
		return ErrFirstUnsent
	}
	tx, err := pool.BeginTx(ctx, options)
	if err != nil {
		return err
	}
	defer func() { err = writeBegun(err) }()
	ctx, stopBound := bound.running(ctx, tx)
	defer stopBound()
	committing, stop := commitContext(ctx)
	defer stop()
	scope := &commitScope{tx: tx, pool: pool, options: options}
	defer scope.releaseGuards()
	defer func() { _ = tx.Rollback(committing) }()
	own, _ := tx.(*storeTx)
	var opened []CommandTag
	if own != nil {
		opened = own.opened
	}
	scoped := context.WithValue(withOpened(ctx, opened), commitHooksKey{}, scope)
	scoped = treelock.WithHeld(scoped, ProjectOf(pool), isolation(options))
	defer treelock.HeldOf(scoped).End()
	if err := runWrite(scoped, scope, write); err != nil {
		return err
	}
	if scope.savepointNotEnded != nil {
		return fmt.Errorf("%w: %w", ErrSavepointNotEnded, scope.savepointNotEnded)
	}
	xid := ""
	switch {
	case options.AccessMode == pgx.ReadOnly:
	case own != nil && own.xid != "":
		xid = own.xid
	default:
		var assigned *string
		if err := tx.QueryRow(ctx, "select pg_current_xact_id_if_assigned()::text").Scan(&assigned); err != nil {
			return fmt.Errorf("read the transaction's id: %w", err)
		}
		if assigned != nil {
			xid = *assigned
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	hooks := scope.hooks
	if len(scope.first) != 0 {
		hooks = append(scope.first, scope.hooks...)
	}

	err = tx.Commit(committing)
	scope.releaseGuards()
	stop()
	switch {
	case err == nil:
		runHooks(hooks)
		return nil
	case fault.TransactCommitReply(err) != fault.CommitAmbiguous:
		return err
	default:
		return settleLostReply(ctx, pool, xid, hooks, scope.unknown, err)
	}
}

func runWrite(scoped context.Context, scope *commitScope, write func(ctx context.Context, tx pgx.Tx) error) error {
	scope.writing.Store(true)
	defer scope.writing.Store(false)
	if err := write(scoped, scope.tx); err != nil {
		return err
	}
	for _, hook := range scope.before {
		if err := hook(scoped, scope.tx); err != nil {
			return err
		}
	}
	if scope.options.AccessMode != pgx.ReadOnly {
		if pool := layerOf(scope.pool); pool != nil {
			if hook := pool.beforeCommit.Load(); hook != nil {
				return hook.run(scoped, scope.tx)
			}
		}
	}
	return nil
}

func (s *commitScope) join(ctx context.Context, pool BeginPool, options pgx.TxOptions, write func(ctx context.Context, tx pgx.Tx) error) error {
	if firstOf(ctx) != nil {
		return ErrFirstUnsent
	}
	if !samePool(s.pool, pool) {
		return ErrTransactionOnAnotherPool
	}
	if isolation(options) != isolation(s.options) || access(options) != access(s.options) {
		return ErrJoinOfOtherOptions
	}
	if own, _ := s.tx.(*storeTx); own != nil && own.writeTracker != nil {
		if _, typed := pool.(typedBegins); !typed {
			*own.writeTracker = true
		}
	}
	return inSavepoint(ctx, s, s.tx, write)
}

func Savepoint(ctx context.Context, tx pgx.Tx, write func(ctx context.Context, tx pgx.Tx) error) error {
	scope := scopeOf(ctx)
	if scope != nil && !scope.writing.Load() {
		scope = nil
	}
	return inSavepoint(ctx, scope, tx, write)
}

func inSavepoint(ctx context.Context, scope *commitScope, parent pgx.Tx, write func(ctx context.Context, tx pgx.Tx) error) error {
	savepoint, err := parent.Begin(ctx)
	if err != nil {
		return err
	}
	registered, first, uncertain, before, final := 0, 0, 0, 0, 0
	if scope != nil {
		registered, first, uncertain, before, final = len(scope.hooks), len(scope.first), len(scope.unknown), len(scope.beforeRelease), len(scope.before)
	}
	held := treelock.HeldOf(ctx)
	var mark treelock.Mark
	if held != nil {
		mark = held.Mark()
	}
	written := write(ctx, savepoint)
	ending, stop := commitContext(ctx)
	defer stop()
	var ended error
	if written != nil {
		if scope != nil {
			scope.hooks, scope.first, scope.unknown = scope.hooks[:registered], scope.first[:first], scope.unknown[:uncertain]
			scope.beforeRelease = scope.beforeRelease[:before]
			scope.before = scope.before[:final]
		}
		if held != nil {
			held.Rewind(mark)
		}
		ended = savepoint.Rollback(ending)
	} else {
		ended = savepoint.Commit(ending)
	}
	if ended != nil && scope != nil {
		scope.savepointNotEnded = errors.Join(scope.savepointNotEnded, written, ended)
	}
	return errors.Join(written, ended)
}

func isolation(options pgx.TxOptions) pgx.TxIsoLevel {
	if options.IsoLevel == "" {
		return pgx.ReadCommitted
	}
	return options.IsoLevel
}

func access(options pgx.TxOptions) pgx.TxAccessMode {
	if options.AccessMode == "" {
		return pgx.ReadWrite
	}
	return options.AccessMode
}

func samePool(a, b BeginPool) bool {
	if layerA, layerB := layerOf(a), layerOf(b); layerA != nil || layerB != nil {
		return layerA == layerB
	}
	kind := reflect.TypeOf(a)
	return kind == reflect.TypeOf(b) && kind != nil && kind.Comparable() && a == b
}

func layerOf(pool BeginPool) *Pool {
	if guarded, ok := pool.(interface{ PG() *Pool }); ok {
		return guarded.PG()
	}
	return nil
}

type ProjectNamer interface{ Project() string }

func ProjectOf(pool BeginPool) string {
	if named, ok := pool.(ProjectNamer); ok {
		return named.Project()
	}
	return ""
}

func settleLostReply(ctx context.Context, pool BeginPool, xid string, hooks, unknown []func(), lost error) error {
	if xid == "" {
		runHooks(hooks)
		return nil
	}
	reading, cancel := context.WithTimeout(ForConcurrentWorker(context.WithoutCancel(ctx)), outcomeReadBound)
	defer cancel()
	result, statusErr := readOutcome(reading, pool, xid)
	switch result {
	case outcomeCommitted:
		logOf(pool).Warn("store: a commit's reply was lost; the store says the transaction committed",
			"transaction", xid, "error", lost)
		runHooks(hooks)
		return nil
	case outcomeAborted:
		return &notCommittedError{xid: xid, lost: lost}
	default:
		logOf(pool).Warn("store: a commit's reply was lost and the store cannot say whether it landed; its commit hooks wait until it can",
			"transaction", xid, "hooks", len(hooks), "error", lost, "status_error", statusErr)
		runHooks(unknown)
		go watchOutcome(ForConcurrentWorker(context.WithoutCancel(ctx)), pool, xid, hooks)
		return &outcomeUnknownError{xid: xid, lost: lost, status: statusErr}
	}
}

type outcomeUnknownError struct {
	xid          string
	lost, status error
}

func (e *outcomeUnknownError) Error() string {
	return fmt.Sprintf("%v: transaction %s: %v; %v", ErrCommitOutcomeUnknown, e.xid, e.lost, e.status)
}

func (e *outcomeUnknownError) Is(target error) bool { return target == ErrCommitOutcomeUnknown }

func (e *outcomeUnknownError) Unwrap() []error { return []error{e.lost, e.status} }

type notCommittedError struct {
	xid  string
	lost error
}

func (e *notCommittedError) Error() string {
	return fmt.Sprintf("transaction %s did not commit: %v", e.xid, e.lost)
}

func (e *notCommittedError) Unwrap() error { return e.lost }

type noCommitGrace struct{}

func commitContext(ctx context.Context) (committing context.Context, stop func()) {
	if ctx.Value(noCommitGrace{}) != nil {
		return ctx, func() {}
	}
	committing, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stopAfter := context.AfterFunc(ctx, func() {
		bound := time.NewTimer(commitReplyBound)
		defer bound.Stop()
		select {
		case <-bound.C:
		case <-committing.Done():
		}
		cancel()
	})
	return committing, func() {
		stopAfter()
		cancel()
	}
}

func runHooks(hooks []func()) {
	for _, hook := range hooks {
		hook()
	}
}

type outcome int

const (
	outcomeUnknown outcome = iota
	outcomeCommitted
	outcomeAborted
)

func readOutcome(ctx context.Context, pool BeginPool, xid string) (outcome, error) {
	reading := WithoutWriteBound(context.WithValue(context.WithValue(ctx, noCommitGrace{}, true),
		commitHooksKey{}, (*commitScope)(nil)))
	for {
		var status *string
		if err := TransactRaw(reading, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, "select pg_xact_status($1::xid8)", xid).Scan(&status)
		}); err != nil {
			return outcomeUnknown, fmt.Errorf("read the status of transaction %s: %w", xid, err)
		}
		switch {
		case status == nil:
			return outcomeUnknown, fmt.Errorf("the store keeps no status of transaction %s", xid)
		case *status == "committed":
			return outcomeCommitted, nil
		case *status == "aborted":
			return outcomeAborted, nil
		}
		poll := time.NewTimer(outcomePollStep)
		select {
		case <-ctx.Done():
			poll.Stop()
			return outcomeUnknown, fmt.Errorf("transaction %s is still in progress: %w", xid, ctx.Err())
		case <-poll.C:
		}
	}
}

func watchOutcome(ctx context.Context, pool BeginPool, xid string, hooks []func()) {
	log := logOf(pool)
	switch result, _ := pollOutcome(ctx, pool, xid, outcomeRetryFirst); result {
	case outcomeCommitted:
		log.Warn("store: a transaction whose outcome was unknown committed; its commit hooks run now",
			"transaction", xid, "hooks", len(hooks))
		runWatchedHooks(log, xid, hooks)
	case outcomeAborted:
		log.Info("store: a transaction whose outcome was unknown did not commit; its commit hooks are dropped",
			"transaction", xid, "hooks", len(hooks))
	default:
		log.Error("store: the pool closed before the store said whether a transaction committed; its commit hooks did not run",
			"transaction", xid, "hooks", len(hooks))
	}
}

func pollOutcome(ctx context.Context, pool BeginPool, xid string, first time.Duration) (outcome, error) {
	waits := clockOf(pool)
	for wait := first; ; wait = min(max(2*wait, outcomeRetryFirst), outcomeRetryMax) {
		if wait > 0 {
			timer := waits.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return outcomeUnknown, ctx.Err()
			case <-timer.C():
			}
		}
		reading, cancel := context.WithTimeout(ctx, outcomeReadBound)
		result, err := readOutcome(reading, pool, xid)
		cancel()
		switch {
		case result != outcomeUnknown:
			return result, nil
		case errors.Is(err, puddle.ErrClosedPool):
			return outcomeUnknown, err
		}
	}
}

func runWatchedHooks(log *slog.Logger, xid string, hooks []func()) {
	for _, hook := range hooks {
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					log.Error("store: a commit hook the watcher ran panicked",
						"transaction", xid, "panic", fmt.Sprint(recovered), "stack", string(debug.Stack()))
				}
			}()
			hook()
		}()
	}
}
