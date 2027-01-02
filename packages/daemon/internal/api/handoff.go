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
	serving, entry = c.ServingAt(role)
	if serving == 0 {
		if role == claim.RoleMerger && at == phase.Verifying {
			if run, held := c.ServingAt(role); run != 0 && !record.EntriesDiffer(held, runEntry) {
				return run, held, ""
			}
		}
		notCurrent = fmt.Sprintf("this claim holds no task at all, and %s is on generation %d in %s", issue.Key, issue.Generation, at)
	}
	return serving, entry, notCurrent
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
