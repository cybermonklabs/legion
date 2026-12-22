// Package workflowtest is the workflow core a test's engine runs (Core), for the tests of the
// packages that build a workflow engine (workflow.New). The workflow package's own tests build theirs
// in the package (helpers_test.go's testCore), since this package imports workflow.
package workflowtest

import (
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// Core is the workflow core of a test's engine (workflow.CoreDoor): the adapter over store and e's
// writes, and the core's runner over that adapter on e's clock. The engine applies each event in its
// fact's transaction (corerun.Runner.ApplyIn), including a supervisor's final worker failure.
// ApplyIn takes no pool, so the runner holds none; a test that applies an event in a transaction
// of the runner's own builds a runner over its pool (workflowcore.Runner).
func Core(store record.Store, e *workflow.Engine) workflow.CoreEvents {
	adapter := workflowcore.New(store, e)
	return workflowcore.NewEvents(workflowcore.Runner(nil, adapter).WithClock(e), adapter)
}
