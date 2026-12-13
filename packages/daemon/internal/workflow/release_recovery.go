package workflow

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Recovery resumes the session without replaying phase work. A superseded run's own workflow
// starts what it still needs; historical recovery must not authorize that old work again.
func HistoricalRecoveryStart(issue, root record.Issue, c supervise.Claim, run record.RoleRun, pause int64) (record.SuperviseRequest, bool, error) {
	if !c.Released() || c.Issue != issue.Key || c.Tree != issue.Tree ||
		!pods.InWorkflowNotLingering(issue.Standing(), root.Standing(), record.OutOfWorkflow) {
		return record.SuperviseRequest{}, false, nil
	}
	generation := issue.GenerationOf("start", c.Role)
	if serving := c.ServingRun(); serving != 0 && serving != generation {
		return record.SuperviseRequest{}, false, nil
	}
	if !StartFor(run, root, generation, "") {
		return record.SuperviseRequest{}, false, nil
	}
	for _, queued := range run.Queued {
		if queued.Request.Phase != "" && !StartFor(run, root, generation, queued.Request.Phase) {
			return record.SuperviseRequest{}, false, nil
		}
	}
	start := wakeRow(issue, c.Role, "", "", 0, "")
	start.ReleaseResume = true
	if pause != 0 {
		start = PauseWakeRow(issue, c.Role, pause)
		start.AfterSignOff = c.Role == claim.RoleMerger && c.SignOffMarked()
	}
	var err error
	start.Claim, err = record.SuperviseClaimNamed(c.Project, issue.Key, c.Role, c.Token)
	return start, err == nil, err
}
