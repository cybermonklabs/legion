package api

import (
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type HandoffCompleteRequest struct {
	GrantID           string                    `json:"grantId"`
	Summary           string                    `json:"summary"`
	Verdict           string                    `json:"verdict"`
	Commit            string                    `json:"commit,omitempty"`
	Report            string                    `json:"report,omitempty"`
	HandoffID         *string                   `json:"handoffId,omitempty"`
	HandoffVersion    *int                      `json:"handoffVersion,omitempty"`
	WakeAt            *time.Time                `json:"wakeAt,omitempty"`
	CheckOpenedAt     *time.Time                `json:"checkOpenedAt,omitempty"`
	LookID            string                    `json:"lookId,omitempty"`
	PlanRating        *int                      `json:"planRating,omitempty"`
	PlanReason        *string                   `json:"planReason,omitempty"`
	ReturnTo          *int                      `json:"returnTo,omitempty"`
	FailedTasks       []string                  `json:"failedTasks,omitempty"`
	MergedPullRequest *retiredMergedPullRequest `json:"mergedPullRequest,omitempty"`
}

type retiredMergedPullRequest struct {
	Repo        string `json:"repo"`
	Number      int    `json:"number"`
	MergeCommit string `json:"mergeCommit"`
}

func ownClaim(issue record.Issue, role claim.Role, token claim.Token) bool {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return false
	}
	own, err := claim.NewToken(project, issue.Key, role)
	return err == nil && own == token
}

func (p completionPosition) claimServes(c supervise.Claim, role claim.Role, runEntry int64) (serving uint64, entry int64, notCurrent string) {
	issue, at := p.issue, p.phase
	if held := c.Pending; c.ServingGeneration == 0 && held != nil && held.ConfirmedAt.IsZero() && held.DeliveredAt.IsZero() &&
		supervise.HoldsTaskOf(held, issue.Generation, at) && at == phase.Step {
		step, found := record.StepOfPlace(p.steps, p.at)
		if !found {
			return 0, 0, fmt.Sprintf("the task this claim holds (%s) is the step phase's, and task %q of %s has no step at its current place",
				held.ID, p.task, issue.Key)
		}
		if claim.Role(step.Role) != role {
			return 0, 0, fmt.Sprintf("the task this claim holds (%s) is the step phase's, and step %d of task %q of %s is the %s's, not this claim's %s",
				held.ID, p.at.Position, p.task, issue.Key, step.Role, role)
		}
	}
	serving, entry = c.ServingAt(issue.Generation, at, role)
	if serving == 0 {
		if role == claim.RoleMerger && at == phase.Verifying {
			if run, held := c.ServingAt(issue.Generation, phase.Merging, role); run != 0 && !record.EntriesDiffer(held, runEntry) {
				return run, held, ""
			}
		}
		notCurrent = heldTaskNotCurrent(issue.Key, issue.Generation, at, role, runEntry, c.Pending)
	}
	return serving, entry, notCurrent
}

func heldTaskNotCurrent(issue string, current uint64, p phase.Phase, role claim.Role, runEntry int64, pending *supervise.Delivery) string {
	switch {
	case !supervise.HoldsTask(pending):
		if pending == nil {
			return fmt.Sprintf("this claim holds no task at all, and %s is on generation %d in %s", issue, current, p)
		}
		return fmt.Sprintf("this claim holds no task, only the daemon's own delivery of what its relaunch ended (%s), and %s is on generation %d in %s",
			pending.ID, issue, current, p)
	case pending.Generation != current:
		run := fmt.Sprintf("generation %d's", pending.Generation)
		if pending.Generation == 0 {
			run = "no run's (an operator's own task carries no generation)"
		}
		return fmt.Sprintf("the task this claim holds (%s) is %s, and %s is on generation %d", pending.ID, run, issue, current)
	case role == claim.RoleMerger && p == phase.Verifying && pending.Phase == phase.Merging && record.EntriesDiffer(pending.Entry, runEntry):
		return fmt.Sprintf("the task this claim holds (%s) is entry %d of the merging phase, and the merger's run of %s stands on entry %d",
			pending.ID, pending.Entry, issue, runEntry)
	case pending.Phase != p:
		of := "names no phase"
		if pending.Phase != "" {
			of = fmt.Sprintf("is the %s phase's", pending.Phase)
		}
		return fmt.Sprintf("the task this claim holds (%s) %s, and %s is in %s", pending.ID, of, issue, p)
	}
	return ""
}

func servedRetroRun(c supervise.Claim, caller claim.Token, retro *record.RunRetro) uint64 {
	if run := c.ServingRetro(); run > 0 {
		return uint64(run)
	}
	if retro != nil && retro.Open() && retro.Entry > 0 && retro.Agent == caller &&
		c.ServingRun() == retro.Generation && c.ServingEntry(record.PlaceRole(record.PlaceRetro, record.PlanStep{})) == retro.Entry {
		return retro.Generation
	}
	return 0
}

func finishedTaskCompletion(role claim.Role, issue, task string, state record.TaskState) *intake.Refusal {
	stands := "is done"
	if state == record.TaskPassed {
		stands = "passed its own steps and waits for attestation"
	}
	if state == record.TaskLeft {
		stands = "left the workflow with its issue before it was done"
	}
	return &intake.Refusal{Status: http.StatusConflict, Code: "HANDOFF_NOT_CURRENT_PHASE", Message: fmt.Sprintf(
		"task %s of %s %s, so the %s runs no phase of it; this completion changed nothing", task, issue, stands, role)}
}
