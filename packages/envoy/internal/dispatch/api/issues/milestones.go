package issues

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const milestonesPath = "/issues/{key}/milestones"

var milestoneIDForm = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

var milestoneMissing = apicode.Refusal{Condition: apicode.MilestoneMissing, Code: apicode.MilestoneNotFound}

const milestoneNameLimit = 200

type milestoneInput struct {
	Name    *string         `json:"name,omitempty"`
	Order   *int            `json:"order,omitempty"`
	Tasks   *[]string       `json:"tasks,omitempty"`
	Done    *bool           `json:"done,omitempty"`
	DueDate json.RawMessage `json:"due_date,omitempty"`
	Actor   *model.Actor    `json:"actor,omitempty"`
}

func (input *milestoneInput) ValidateJSONBody(body []byte) error {
	if unknown := core.UndeclaredMembers(input, body); len(unknown) > 0 {
		return core.Errorf(apicode.MilestoneInput, "unknown milestone fields: %s", strings.Join(unknown, ", "))
	}
	var sent struct {
		Tasks json.RawMessage `json:"tasks"`
	}
	if err := json.Unmarshal(body, &sent); err != nil {
		return core.Errorf(apicode.MilestoneInput, "give a JSON object with fields to change")
	}
	if string(sent.Tasks) == "null" {
		return core.Errorf(apicode.MilestoneInput, "tasks must be an array of task keys. Give [] to clear the tasks")
	}
	return nil
}

type milestoneRead struct {
	workflowstore.Milestone
	MissingTasks []string `json:"missing_tasks" nullable:"false"`
}

type milestoneWritten struct {
	milestoneRead
	Created      bool     `json:"created"`
	DroppedTasks []string `json:"dropped_tasks,omitempty" nullable:"false"`
}

type milestonesRead struct {
	Milestones []milestoneRead `json:"milestones" nullable:"false"`
}

func (s *Server) readMilestones(w http.ResponseWriter, r *http.Request) {
	ctx, issue, id := r.Context(), r.PathValue("key"), r.PathValue("id")
	if !s.RequireIssueV2(w, r, issue) {
		return
	}
	q := s.Database()
	records, err := workflowstore.IssueMilestones(ctx, q, issue, nil)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	keys, err := milestoneTaskKeys(ctx, q, issue)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	result := milestonesRead{Milestones: make([]milestoneRead, 0, len(records))}
	for _, record := range records {
		if id == record.ID {
			core.WriteJSON(w, http.StatusOK, visibleMilestone(ctx, record, keys))
			return
		}
		result.Milestones = append(result.Milestones, visibleMilestone(ctx, record, keys))
	}
	if id != "" {
		s.WriteHandlerError(w, r, core.Errorf(apicode.MilestoneNotFound, "no milestone %q of %s", id, issue))
		return
	}
	core.WriteJSON(w, http.StatusOK, result)
}

func (s *Server) putMilestone(w http.ResponseWriter, r *http.Request) {
	s.writeMilestone(w, r, core.V2Body[milestoneInput](r), false)
}

func (s *Server) deleteMilestone(w http.ResponseWriter, r *http.Request) {
	s.writeMilestone(w, r, milestoneInput{Actor: core.V2Body[core.ActorInput](r).Actor}, true)
}

func (s *Server) writeMilestone(w http.ResponseWriter, r *http.Request, input milestoneInput, remove bool) {
	issue := r.PathValue("key")
	actor, err := s.RequestWriter(r, input.Actor)
	if err == nil {
		if !s.RequireIssueV2(w, r, issue) {
			return
		}
		var result milestoneWritten
		result, err = s.commitMilestone(r.Context(), issue, r.PathValue("id"), actor, input, remove)
		if err == nil {
			if remove {
				core.WriteJSON(w, http.StatusOK, result.milestoneRead)
				return
			}
			core.WriteJSON(w, http.StatusOK, result)
			return
		}
	}
	s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, issue))
}

func (s *Server) commitMilestone(ctx context.Context, issue, id string, writer core.IssueWriter, input milestoneInput, remove bool) (milestoneWritten, error) {
	var result milestoneWritten
	planChange := input.planChange(remove)
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := s.RequireOpenOwnerStatus(ctx, tx, core.IssueOwner(issue)); err != nil {
			return err
		}
		if planChange != "" {
			_, err := documentkit.LockPlanHolder(ctx, tx, issue)
			return err
		}
		return nil
	})
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	if planChange != "" {
		held, err := core.TaskPlanHasCustody(ctx, tx, issue)
		if err != nil {
			return result, err
		}
		if held {
			if err := core.RequireTaskPlanSelection(ctx, tx, writer, issue, "", "", ""); err != nil {
				if errors.Is(err, core.ErrReportStale) {
					return result, core.Errorf(apicode.RunReportConflict, "%s. Read the workflow and retry after Legion takes the plan task again", err)
				}
				var refused *apicode.Refused
				if errors.As(err, &refused) {
					err = core.Errorf(apicode.RunReportForbidden,
						"cannot %s. While Legion holds the plan, only Legion's architect of this issue may write the name, order, tasks and done. "+
							"The command dispatch milestone due is still available to whoever may set the issue's due date", planChange)
				}
				return result, err
			}
		}
	}
	if !milestoneIDForm.MatchString(id) || len(id) > 128 {
		return result, core.Errorf(apicode.MilestoneInput, "milestone id must be a lowercase slug such as first-eval, at most 128 characters")
	}
	if planChange == "" && input.DueDate == nil {
		return result, core.Errorf(apicode.MilestoneInput, "give at least one field to change")
	}
	due, setsDue, err := issuekit.ParseIssueDueDate(input.DueDate)
	if err != nil {
		return result, err
	}
	records, err := workflowstore.IssueMilestones(ctx, tx, issue, nil)
	if err != nil {
		return result, err
	}
	index := slices.IndexFunc(records, func(record workflowstore.Milestone) bool { return record.ID == id })
	result.Created = index < 0
	record := workflowstore.Milestone{ID: id, Tasks: []string{}}
	if index >= 0 {
		record = records[index]
	} else if remove || input.Name == nil {
		ids := make([]string, 0, len(records))
		for _, milestone := range records {
			ids = append(ids, milestone.ID)
		}
		existing := strings.Join(ids, ", ")
		if existing == "" {
			existing = "none"
		}
		remedy := ""
		if !remove {
			remedy = ". Use dispatch milestone set with --name to make a new one"
		}
		return result, core.Errorf(apicode.MilestoneNotFound, "no milestone %q of %s. Existing milestone IDs: %s%s", id, issue, existing, remedy)
	}
	keys, err := milestoneTaskKeys(ctx, tx, issue)
	if err != nil {
		return result, err
	}
	if err := checkMilestoneTasks(keys, records, id, input.Tasks); err != nil {
		return result, err
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		return result, err
	}
	now = now.UTC()
	if input.Name != nil {
		record.Name = strings.TrimSpace(*input.Name)
	}
	if record.Name == "" || strings.ContainsRune(record.Name, 0) {
		return result, core.Errorf(apicode.MilestoneInput, "name must contain text and no NUL")
	}
	if utf8.RuneCountInString(record.Name) > milestoneNameLimit {
		return result, core.Errorf(apicode.MilestoneInput, "milestone names can have at most %d characters", milestoneNameLimit)
	}
	if input.Order != nil {
		record.Order = *input.Order
	}
	if input.Tasks != nil {
		for _, task := range record.Tasks {
			if !slices.Contains(*input.Tasks, task) {
				result.DroppedTasks = append(result.DroppedTasks, task)
			}
		}
		record.Tasks = *input.Tasks
	}
	if input.Done != nil && *input.Done != (record.DoneAt != nil) {
		record.DoneAt = nil
		if *input.Done {
			record.DoneAt = &now
		}
	}
	if setsDue && !core.StringPointersEqual(record.DueDate, due) {
		record.DueDate, record.DueDateBy, record.DueDateSetAt = due, &writer.Actor, &now
	}
	if !remove && index >= 0 && sameMilestone(record, records[index]) {
		result.milestoneRead = visibleMilestone(ctx, record, keys)
		return result, nil
	}
	record.UpdatedAt, record.UpdatedBy = now, writer.Actor
	if err := workflowstore.PutMilestone(ctx, tx, issue, record, remove); err != nil {
		return result, err
	}
	event, err := s.AppendEvent(ctx, tx, model.MilestoneRecorded.New(model.Event{}, writer.Actor,
		model.MilestoneRecordedEventPayload{Issue: issue, ID: id, Removed: remove}))
	if err != nil {
		return result, err
	}
	if err := tx.Commit(ctx); err != nil {
		return result, err
	}
	s.Publish(ctx, event)
	result.milestoneRead = visibleMilestone(ctx, record, keys)
	return result, nil
}

func (input milestoneInput) planChange(remove bool) string {
	if remove {
		return "remove the milestone"
	}
	var fields []string
	if input.Name != nil {
		fields = append(fields, "name")
	}
	if input.Order != nil {
		fields = append(fields, "order")
	}
	if input.Tasks != nil {
		fields = append(fields, "tasks")
	}
	if input.Done != nil && *input.Done {
		fields = append(fields, "done")
	}
	var changes []string
	if len(fields) > 0 {
		changes = append(changes, "write "+strings.Join(fields, ", "))
	}
	if input.Done != nil && !*input.Done {
		changes = append(changes, "reopen the milestone")
	}
	return strings.Join(changes, " or ")
}

func sameMilestone(a, b workflowstore.Milestone) bool {
	return a.Name == b.Name && a.Order == b.Order && slices.Equal(a.Tasks, b.Tasks) &&
		a.DoneAt == b.DoneAt && a.DueDate == b.DueDate
}

func visibleMilestone(ctx context.Context, held workflowstore.Milestone, keys []string) milestoneRead {
	held.UpdatedBy = core.VisibleActor(ctx, "", held.UpdatedBy)
	if held.DueDateBy != nil {
		visible := core.VisibleActor(ctx, "", *held.DueDateBy)
		held.DueDateBy = &visible
	}
	answer := milestoneRead{Milestone: held, MissingTasks: []string{}}
	for _, task := range held.Tasks {
		if !slices.Contains(keys, task) {
			answer.MissingTasks = append(answer.MissingTasks, task)
		}
	}
	return answer
}

func checkMilestoneTasks(keys []string, records []workflowstore.Milestone, id string, tasks *[]string) error {
	if tasks == nil {
		return nil
	}
	seen := make(map[string]bool, len(*tasks))
	for _, key := range *tasks {
		if !slices.Contains(keys, key) {
			listed := strings.Join(keys, ", ")
			if listed == "" {
				listed = "none"
			}
			return core.Errorf(apicode.MilestoneInput, "task %q is not in the current plan. Current task keys: %s", key, listed)
		}
		if seen[key] {
			return core.Errorf(apicode.MilestoneInput, "task %q occurs more than once", key)
		}
		seen[key] = true
		for _, other := range records {
			if other.ID != id && slices.Contains(other.Tasks, key) {
				return core.Errorf(apicode.MilestoneTaskConflict, "task %q is already in milestone %q. First set that milestone's --task list without it. Use --clear-tasks if no tasks remain", key, other.ID)
			}
		}
	}
	return nil
}

func milestoneTaskKeys(ctx context.Context, q store.Queryer, issue string) ([]string, error) {
	plan, err := workflowstore.NewestPlan(ctx, q, issue)
	if err != nil {
		return nil, err
	}
	var selected string
	if plan != nil && plan.Document != nil {
		selected = plan.Document.ArtifactID
	}
	document, err := documentkit.ReadIssuePlanDocument(ctx, q, issue, selected)
	if err != nil {
		return nil, err
	}
	var keys []string
	if document != nil {
		for _, block := range document.Blocks {
			if block.Type == "plan_task" {
				keys = append(keys, block.ID)
			}
		}
	} else if plan != nil {
		for _, task := range plan.Tasks {
			keys = append(keys, task.ID)
		}
	}
	return keys, nil
}
