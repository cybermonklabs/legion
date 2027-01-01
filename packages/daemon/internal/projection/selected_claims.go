package projection

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// SelectedClaimStates answers the role states selected by the whole issue projection, as the state lane
// stores them: its baselines and queued changes outlive a rollback to a daemon of the previous release, which
// knows no exhausted state, so an exhausted claim is the failed claim it is stored as.
func SelectedClaimStates(issue string, rows []record.PhaseRow, runs []record.ProjectedRun, claims []*supervise.Claim, project string) map[claim.Role]supervise.ClaimState {
	selected := selectIssueClaims(issue, rows, runs, claims, project)
	states := make(map[claim.Role]supervise.ClaimState, len(selected.workers)+1)
	if selected.architect != nil {
		states[claim.RoleArchitect] = laneState(selected.architect.State)
	}
	for role, worker := range selected.workers {
		states[role] = laneState(worker.claim.State)
	}
	return states
}

// ShowsUnrecorded tells whether the state shows an issue as unrecorded: the project records no such issue,
// and a claim other than the project controller's is on it.
func ShowsUnrecorded(recorded bool, claims []*supervise.Claim) bool {
	return !recorded && slices.ContainsFunc(claims, func(c *supervise.Claim) bool {
		return !claim.IsController(c.Role, c.Issue, c.Tree)
	})
}

func laneState(state supervise.ClaimState) supervise.ClaimState {
	if state == supervise.StateExhausted {
		return supervise.StateFailed
	}
	return state
}

func selectIssueClaims(issue string, rows []record.PhaseRow, runs []record.ProjectedRun, claims []*supervise.Claim, project string) listedIssue {
	byToken := make(map[claim.Token]*supervise.Claim, len(claims))
	for _, c := range claims {
		byToken[c.Token] = c
	}
	var selected listedIssue
	for _, role := range record.IssueRoles(rows) {
		var now record.PhaseRow
		var chose record.ProjectedRun
		var ran bool
		if role == claim.RoleArchitect {
			now = record.ArchitectRow(rows)
		} else {
			now, chose, ran = record.RoleRowNowRun(rows, runs, issue, role)
		}
		at := slices.IndexFunc(rows, func(row record.PhaseRow) bool {
			return row.Role == role && row.StepTask == now.StepTask && row.StepPlace == now.StepPlace
		})
		if at < 0 {
			continue
		}
		row := &rows[at]
		token := row.Claim
		if role != claim.RoleArchitect {
			run := chose
			if !ran {
				run, _ = record.RoleEntryRun(runs, issue, role)
			}
			worker, ofProject := run.ClaimOf(project)
			if !ofProject {
				own, err := claim.NewToken(project, issue, role)
				if err != nil {
					continue
				}
				worker = own
			}
			token = worker
		}
		shown, live := byToken[token]
		if !live {
			continue
		}
		if role == claim.RoleArchitect {
			selected.architect = shown
			continue
		}
		selected.showWorker(role, shownWorker{claim: shown, row: row, task: chose.Ref.Task(), ran: ran})
	}
	for _, current := range claims {
		if claim.IsController(current.Role, current.Issue, current.Tree) {
			continue
		}
		if current.Role == claim.RoleArchitect {
			if selected.architect == nil {
				selected.architect = current
			}
		} else if _, shown := selected.workers[current.Role]; !shown {
			selected.showWorker(current.Role, shownWorker{claim: current})
		}
	}
	return selected
}
