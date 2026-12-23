package workflowtest

import (
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func Core(store record.Store, e *workflow.Engine) workflow.CoreEvents {
	adapter := workflowcore.New(store, e)
	return workflowcore.NewEvents(workflowcore.Runner(nil, adapter).WithClock(e), adapter)
}
