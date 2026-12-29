package projection

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// SelectedClaimStates answers the role states selected by the whole issue projection.
func SelectedClaimStates(issue string, rows []record.PhaseRow, runs []record.ProjectedRun, claims []supervise.Claim, project string) map[claim.Role]supervise.ClaimState {
	selected := selectIssueClaims(issue, rows, runs, claims, project)
	states := make(map[claim.Role]supervise.ClaimState, len(selected.workers)+1)
	if selected.architect != nil {
		states[claim.RoleArchitect] = selected.architect.State
	}
	for role, worker := range selected.workers {
		states[role] = worker.claim.State
	}
	return states
}

func selectIssueClaims(issue string, rows []record.PhaseRow, runs []record.ProjectedRun, claims []supervise.Claim, project string) listedIssue {
	byToken := make(map[claim.Token]*supervise.Claim, len(claims))
	for i := range claims {
		byToken[claims[i].Token] = &claims[i]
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
	for i := range claims {
		current := &claims[i]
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
