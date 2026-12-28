package admit

import (
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func Handlers(records record.Store, project string, engine *workflow.Engine, admission *Admission) []intake.Handler {
	return []intake.Handler{blockers.NewMirror(records, project).NativeAdmission(admission.UsesTypedAdmission), engine, admission,
		workflow.WaitReconciler{Engine: engine}, workflow.GoalReconciler{Engine: engine}}
}
