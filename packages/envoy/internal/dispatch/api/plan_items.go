package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type planItem struct {
	docs.OwnerItem
	Kind         string                  `json:"kind" enum:"owner,legion"`
	PlanID       string                  `json:"plan_id,omitempty" format:"uuid"`
	TaskID       string                  `json:"task_id,omitempty"`
	Steps        *[]model.PlannedStep    `json:"steps,omitempty"`
	TaskState    workflowstore.TaskState `json:"task_state,omitempty" enum:"waiting,running,held,passed,done,stopped,left"`
	PlanDocument *model.StepPlanDocument `json:"plan_document,omitempty"`
}

type planItemCounts struct {
	Done    int `json:"done"`
	Dropped int `json:"dropped"`
}

type issueItems struct {
	Goal          *struct{}      `json:"goal"`
	Items         []planItem     `json:"items"`
	Closed        planItemCounts `json:"closed"`
	LegionManaged bool           `json:"legion_managed"`
	LatestCheckIn *planCheckIn   `json:"latest_check_in"`
}

// The issue lock orders the read with the document version, daemon plan publication, and check-in.
// A version written by an older server may still owe its item IDs when the reader reaches it.
func (s *server) getIssueItems(w http.ResponseWriter, r *http.Request) {
	ctx, issue := r.Context(), r.PathValue("key")
	if !s.readsProjectOf(w, r, s.projectOfIssue, errorf(apicode.IssueNotFound, "no issue %s", issue)) {
		return
	}
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if _, err = s.lockIssue(ctx, tx, issue); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer, err := readIssueItems(ctx, tx, issue)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

func readIssueItems(ctx context.Context, tx pgx.Tx, issue string) (issueItems, error) {
	managed, versions, err := selectedItemPlan(ctx, tx, issue)
	if err != nil {
		return issueItems{}, err
	}
	selected := itemPlan(versions)
	titles, err := docs.SyncOwnerItems(ctx, tx, issue, selected)
	if err != nil {
		return issueItems{}, err
	}
	owners, err := docs.ReadOwnerItems(ctx, tx, issue)
	if err != nil {
		return issueItems{}, err
	}
	answer := issueItems{LegionManaged: managed, Items: make([]planItem, 0, len(owners))}
	legion := legionItemIDs(selected)
	if selected != nil {
		states, stateRevision, err := workflowstore.IssueTaskStates(ctx, tx, issue, selected.Generation)
		if err != nil {
			return issueItems{}, err
		}
		runs, err := workflowstore.IssueSteps(ctx, tx, issue)
		if err != nil {
			return issueItems{}, err
		}
		planned := issueStepTasks(issue, versions, runs).Tasks
		document := stepPlanDocument(selected.Document)
		for _, task := range planned {
			id, current := legion[task.Task]
			if !current {
				continue
			}
			block := task.Task
			if selected.Document == nil && block == "default" {
				block = ""
			}
			title := titles[block]
			if title == "" {
				title = task.Task
			}
			state := states[task.Task]
			var revision int64
			if state != "" {
				revision = stateRevision
			}
			answer.Items = append(answer.Items, planItem{
				OwnerItem:    docs.OwnerItem{ItemID: id, Issue: issue, BlockID: block, Title: title, Revision: revision},
				Kind:         "legion",
				PlanID:       selected.ID,
				TaskID:       task.Task,
				Steps:        &task.Planned,
				TaskState:    state,
				PlanDocument: document,
			})
		}
	}
	for _, item := range owners {
		if _, runs := legion[item.BlockID]; runs {
			continue
		}
		switch item.State {
		case "done":
			answer.Closed.Done++
		case "dropped":
			answer.Closed.Dropped++
		}
		answer.Items = append(answer.Items, planItem{OwnerItem: item, Kind: "owner"})
	}
	window, args := planCheckInWindow(issue, logPositions{})
	latest, err := readPlanCheckIns(ctx, tx, window, args, pageQuery{Limit: 1})
	if err != nil {
		return issueItems{}, err
	}
	if len(latest) != 0 {
		answer.LatestCheckIn = &latest[0]
	}
	return answer, nil
}

func selectedItemPlan(ctx context.Context, q store.Queryer, issue string) (bool, []workflowstore.MadePlan, error) {
	managed, err := store.IsLegionManaged(ctx, q, issue)
	if err != nil || !managed {
		return managed, nil, err
	}
	plans, err := workflowstore.IssuesPlans(ctx, q, []string{issue})
	if err != nil {
		return false, nil, fmt.Errorf("read selected plan for %s: %w", issue, err)
	}
	return managed, plans[issue].Versions, nil
}

func itemPlan(versions []workflowstore.MadePlan) *workflowstore.Plan {
	if len(versions) == 0 {
		return nil
	}
	return &versions[len(versions)-1].Plan
}

func legionItemIDs(selected *workflowstore.Plan) map[string]string {
	if selected == nil {
		return nil
	}
	ids := make(map[string]string, len(selected.Tasks))
	for _, task := range selected.Tasks {
		ids[task.ID] = selected.ID + "/" + task.ID
	}
	return ids
}
