package pg

import (
	"context"

	"github.com/sjawhar/envoy/poolguard"
)

// Class names the kind of work a connection serves. It sets no access mode: it says which
// count a connection's use and its wait for the pool land in.
type Class string

const (
	// ClassFacts holds every transaction store.TransactScoped runs, intake.ApplyFact's among them:
	// the only transactions that take the project barrier (treelock.ErrNotFacts refuses any
	// other). Two transactions count in it without the barrier, as they did before the runner:
	// the re-hold of an outbox notice that is no no-reader notice and takes no kept rows
	// (internal/daemon's reholdNotice) and store.ReopenTreeForRetro's read of the tree's lifecycle
	// before its write.
	ClassFacts Class = "facts"
	// ClassOutbox holds the outbox lanes, the merge-read lane and its slot.
	ClassOutbox Class = "outbox"
	// ClassAPI holds the transactions of the routes the API server marks.
	ClassAPI Class = "api"
	// ClassSupervise holds the supervision callbacks and the daemon's other loops.
	ClassSupervise Class = "supervise"
	// ClassBoot holds the boot's steps that take no fact lock and the migrator.
	ClassBoot Class = "boot"
	// ClassHold is a connection of its own, outside the pool, that holds a session-level key: the
	// project hold's, and the claim index build's.
	ClassHold Class = "hold"
	// ClassSessions is the session store's connection, to another database, outside the pool.
	ClassSessions Class = "sessions"
	// ClassUnmarked holds a connection taken on a context that names no class.
	ClassUnmarked Class = "unmarked"
)

// ClassSpec is one class of the table: its name, and whether its connections come from the pool.
type ClassSpec struct {
	Name   Class
	Pooled bool
}

// ClassTable is every class, in the order the counts report them.
var ClassTable = [...]ClassSpec{
	{Name: ClassFacts, Pooled: true},
	{Name: ClassOutbox, Pooled: true},
	{Name: ClassAPI, Pooled: true},
	{Name: ClassSupervise, Pooled: true},
	{Name: ClassBoot, Pooled: true},
	{Name: ClassHold},
	{Name: ClassSessions},
	{Name: ClassUnmarked, Pooled: true},
}

// classKey is the context key a context's class lives under.
type classKey struct{}

// Track marks a sequential caller for the nested-acquire guard, keeping a mark ctx already
// carries, and names class as the class its connections count in.
func Track(ctx context.Context, class Class) context.Context {
	return InClass(poolguard.WithTransactionTracking(ctx), class)
}

// Worker gives one of a caller's side-by-side goroutines a fresh guard mark and no commit scope
// (ForConcurrentWorker), and names class as the class its connections count in.
func Worker(ctx context.Context, class Class) context.Context {
	return InClass(ForConcurrentWorker(ctx), class)
}

// InClass keeps ctx's guard mark and commit scope and names class as the class of the connections
// taken under it.
func InClass(ctx context.Context, class Class) context.Context {
	return context.WithValue(ctx, classKey{}, class)
}

// ClassOf is the class ctx names, ClassUnmarked where it names none.
func ClassOf(ctx context.Context) Class {
	if class, ok := ctx.Value(classKey{}).(Class); ok {
		return class
	}
	return ClassUnmarked
}
