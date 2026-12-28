package admit

import (
	"github.com/cybermonklabs/legion/packages/daemon/internal/blockers"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func Handlers(records record.Store, project string, engine *workflow.Engine, admission *Admission) []intake.Handler {
	return []intake.Handler{blockers.NewMirror(records, project), engine, admission,
		workflow.WaitReconciler{Engine: engine}, workflow.GoalReconciler{Engine: engine}}
}
