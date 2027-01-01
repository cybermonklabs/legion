package issues

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type issueTimeline struct {
	IssueKey string           `json:"issue_key"`
	AsOf     time.Time        `json:"as_of"`
	DueDate  *string          `json:"due_date" format:"date"`
	ClosedAt *time.Time       `json:"closed_at" required:"true"`
	Tasks    []timelineTask   `json:"tasks" nullable:"false"`
	Outputs  []timelineOutput `json:"outputs" nullable:"false"`
}

type timelineTask struct {
	Key             string           `json:"key"`
	Label           string           `json:"label"`
	EstimateMinutes *int             `json:"estimate_minutes"`
	Needs           []string         `json:"needs" nullable:"false"`
	InPlan          bool             `json:"in_plan"`
	DoneAt          *time.Time       `json:"done_at"`
	Runs            []timelineRun    `json:"runs" nullable:"false"`
	Outputs         []timelineOutput `json:"outputs" nullable:"false"`
}

type timelineRun struct {
	Role      string     `json:"role" enum:"plan,implement,test,review,accept,merge"`
	Attempt   int        `json:"attempt"`
	StartedAt *time.Time `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	Result    *string    `json:"result" enum:"passed,failed,stopped"`
	SessionID string     `json:"session_id"`
	Agent     string     `json:"agent"`
}

func (s *Server) getIssueTimeline(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	tie, err := s.CallerProject(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := issueTimeline{IssueKey: key, Tasks: []timelineTask{}, Outputs: []timelineOutput{}}
	err = s.Deps.Store.Pool.InSnapshot(r.Context(), func(tx pgx.Tx) error {
		ctx, viewer, err := core.SnapshotViewerOf(r.Context(), tx)
		if err != nil {
			return err
		}
		var project, title string
		if err := tx.QueryRow(ctx, `select project_key, title, to_char(due_date, 'YYYY-MM-DD'), closed_at, transaction_timestamp() from issues where key = $1`, key).
			Scan(&project, &title, &answer.DueDate, &answer.ClosedAt, &answer.AsOf); err != nil {
			return err
		}
		if !core.ProjectSeen(ctx)(project) {
			return pgx.ErrNoRows
		}
		return answer.readFacts(legionkit.TaskDependencyContext(ctx, tie), tx, viewer, s.Deps.MergeWindowRepos, title)
	})
	if err != nil {
		s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, key))
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (answer *issueTimeline) readFacts(ctx context.Context, q pgx.Tx, viewer model.Viewer, reviewRepos []string, title string) error {
	key := answer.IssueKey
	facts, err := issueStepFacts(ctx, q, key, true)
	if err != nil {
		return err
	}
	labels := make(map[string]string)
	for _, made := range facts.versions {
		for _, task := range made.Plan.Tasks {
			if label := contracts.FirstNonEmptyLine(task.Text); label != "" {
				labels[task.ID] = label
			}
		}
	}
	var selected workflowstore.MadePlan
	if facts.selectedPlan != nil {
		selected = *facts.selectedPlan
	}
	if err := answer.readPlan(ctx, q, selected, labels, title); err != nil {
		return err
	}
	index := answer.addRuns(facts.steps.Tasks, labels)
	for i := range answer.Tasks {
		answer.Tasks[i].DoneAt = facts.doneAt[answer.Tasks[i].Key]
	}
	pulls := make(map[delivery.PullRequestKey]map[int]bool)
	for _, task := range selected.Plan.Tasks {
		if i, ok := index[task.ID]; ok {
			addTimelinePull(pulls, i, task.Repository, task.PullRequest)
		}
	}
	for _, task := range facts.steps.Tasks {
		if i, ok := index[task.Task]; ok {
			for _, step := range task.Steps {
				if step.Repo != nil && step.PullRequest != nil {
					addTimelinePull(pulls, i, *step.Repo, *step.PullRequest)
				}
			}
		}
	}
	if err := answer.readPulls(ctx, q, viewer, pulls, reviewRepos); err != nil {
		return err
	}
	return answer.readDocuments(ctx, q)
}

func (answer *issueTimeline) readPlan(ctx context.Context, q pgx.Tx, selected workflowstore.MadePlan, labels map[string]string, title string) error {
	var selectedID string
	var selectedVersion int
	plan := selected.Plan
	if plan.Document != nil {
		selectedID, selectedVersion = plan.Document.ArtifactID, plan.Document.Version
	}
	doc, err := documentkit.ReadIssuePlanDocument(ctx, q, answer.IssueKey, selectedID)
	if err != nil {
		return err
	}
	var unmarked map[string]bool
	if doc != nil {
		current := answer.addDocumentTasks(doc)
		missing := make(map[string]bool)
		for _, task := range plan.Tasks {
			if task.BlockID == "" && !current[task.ID] {
				missing[task.ID] = true
			}
		}
		unmarked, err = docs.UnmarkedPlanTaskIDs(ctx, q, doc.ID, selectedVersion, selected.Made, missing)
		if err != nil {
			return err
		}
	} else {
		unmarked = make(map[string]bool)
		for _, task := range plan.Tasks {
			if task.BlockID == "" {
				unmarked[task.ID] = true
			}
		}
	}
	keys := make(map[string]string, len(plan.Tasks))
	for _, task := range plan.Tasks {
		keys[task.TaskKey()] = task.ID
	}
	for _, task := range plan.Tasks {
		if doc != nil && !unmarked[task.ID] {
			continue
		}
		label := contracts.FirstNonEmptyLine(task.Text)
		if label == "" {
			label = labels[task.ID]
			if unmarked[task.ID] && len(unmarked) == 1 && (label == "" || label == task.ID) {
				label = title
			}
		}
		entry := newTimelineTask(task.ID, label, true)
		if task.Needs != nil {
			entry.Needs = append(entry.Needs, *task.Needs...)
		}
		for _, need := range task.QualifiedNeeds {
			if key := keys[need.TaskKey]; need.Issue == answer.IssueKey && key != "" && !slices.Contains(entry.Needs, key) {
				entry.Needs = append(entry.Needs, key)
			}
		}
		answer.Tasks = append(answer.Tasks, entry)
	}
	return nil
}

func (answer *issueTimeline) addDocumentTasks(doc *documentkit.IssuePlanDocument) map[string]bool {
	authored := make(map[string]bool)
	for _, block := range doc.Blocks {
		if block.Type != "plan_task" {
			continue
		}
		task := newTimelineTask(block.ID, contracts.FirstNonEmptyLine(planBlockBody(doc.Markdown, block)), true)
		for _, attr := range block.Attributes {
			switch attr.Name {
			case "size":
				if minutes, err := strconv.Atoi(attr.Minutes); err == nil && minutes >= 1 && minutes <= contracts.MinutesAttributeMax {
					task.EstimateMinutes = &minutes
				}
			case "needs":
				for _, need := range strings.Fields(attr.Value) {
					if target, ok := text.CanonicalBlockRef(need); ok && target.IssueKey+"/"+target.ID == doc.RefKey {
						task.Needs = append(task.Needs, target.Block)
					}
				}
			}
		}
		answer.Tasks = append(answer.Tasks, task)
		authored[block.ID] = true
	}
	return authored
}

func newTimelineTask(key, label string, inPlan bool) timelineTask {
	return timelineTask{Key: key, Label: cmp.Or(label, key), InPlan: inPlan,
		Needs: []string{}, Runs: []timelineRun{}, Outputs: []timelineOutput{}}
}

func timelineStarts(a, b timelineRun) int {
	switch {
	case a.StartedAt != nil && b.StartedAt != nil:
		return a.StartedAt.Compare(*b.StartedAt)
	case a.StartedAt != nil:
		return -1
	case b.StartedAt != nil:
		return 1
	default:
		return 0
	}
}

func (answer *issueTimeline) addRuns(steps []model.StepTask, labels map[string]string) map[string]int {
	inPlan := make(map[string]int, len(answer.Tasks))
	for i := range answer.Tasks {
		inPlan[answer.Tasks[i].Key] = i
	}
	for i := range answer.Tasks {
		task := &answer.Tasks[i]
		task.Needs = slices.DeleteFunc(task.Needs, func(key string) bool { _, ok := inPlan[key]; return !ok })
	}
	var historical []timelineTask
	for _, records := range steps {
		i, planned := inPlan[records.Task]
		var runs []timelineRun
		for _, step := range records.Steps {
			if role := workflowstore.StepPhase(step.Kind, step.Role, step.Type); role != "" {
				run := timelineRun{Role: role, Attempt: step.Attempt, StartedAt: step.StartedAt, EndedAt: step.EndedAt, SessionID: step.Session, Agent: step.Agent}
				if step.Result != "" {
					run.Result = &step.Result
				}
				runs = append(runs, run)
			}
		}
		if len(runs) == 0 {
			continue
		}
		slices.SortStableFunc(runs, timelineStarts)
		if planned {
			answer.Tasks[i].Runs = runs
		} else {
			task := newTimelineTask(records.Task, labels[records.Task], false)
			task.Runs = runs
			historical = append(historical, task)
		}
	}
	slices.SortStableFunc(historical, func(a, b timelineTask) int { return timelineStarts(a.Runs[0], b.Runs[0]) })
	index := maps.Clone(inPlan)
	for _, task := range historical {
		index[task.Key] = len(answer.Tasks)
		answer.Tasks = append(answer.Tasks, task)
	}
	return index
}
