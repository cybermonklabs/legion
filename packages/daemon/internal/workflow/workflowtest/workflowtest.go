package workflowtest

import (
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun/workflowcore"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func Core(store record.Store, e *workflow.Engine) workflow.CoreEvents {
	adapter := workflowcore.New(store, e)
	return workflowcore.NewEvents(workflowcore.Runner(nil, adapter).WithClock(e), adapter)
}
