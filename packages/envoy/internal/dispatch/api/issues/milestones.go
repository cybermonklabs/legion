package issues

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var milestoneIDForm = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

const milestoneNameLimit = 200

const milestonePatchText = " milestones writes a part of the issue and goes alone in the body with actor at most. " +
	"It is an object keyed by milestone id, with the changed fields or null to remove a milestone. " +
	"All items are written together, or none is. A new milestone needs a name of at most 200 characters. " +
	"Order defaults to zero and tasks to an empty list. Done true records the server time and done false clears it. " +
	"While Legion holds the plan, only its architect may write name, order, tasks or done, or remove a milestone. " +
	"Every task named must be in the plan and may be in only one milestone. Whoever may set the issue's due date can " +
	"set a milestone's due_date (YYYY-MM-DD) or clear it with null. A due date alone cannot create a milestone. " +
	"The answer holds the issue, the milestone list, and milestones_change, keyed by the ids sent. " +
	"Each change gives the record as written or removed, created for a write, and any tasks it dropped. " +
	"The write appends a milestone.recorded event for each change and leaves the issue's unread marks and update time as they were."

// MilestoneInput is the change of one milestone in the issue's milestones member.
type MilestoneInput struct {
	Name    *string         `json:"name,omitempty" maxLength:"200" description:"A plain-text name, required to make a milestone."`
	Order   *int            `json:"order,omitempty"`
	Tasks   *[]string       `json:"tasks,omitempty" nullable:"false"`
	Done    *bool           `json:"done,omitempty"`
	DueDate json.RawMessage `json:"due_date,omitempty"`
}

// ValidateJSONBody refuses fields a milestone write does not take.
func (input *MilestoneInput) ValidateJSONBody(body []byte) error {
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

// MilestoneRead includes the task keys that no longer occur in the plan.
type MilestoneRead struct {
	workflowstore.Milestone
	MissingTasks []string `json:"missing_tasks" nullable:"false"`
}

// MilestoneWritten is the result of one item of a milestone write.
type MilestoneWritten struct {
	MilestoneRead
	Created      *bool    `json:"created,omitempty"`
	DroppedTasks []string `json:"dropped_tasks,omitempty" nullable:"false"`
}

// IssueMilestoneAnswer holds the issue and the results of a PATCH of its milestones.
type IssueMilestoneAnswer struct {
	model.Issue
	Milestones       []MilestoneRead             `json:"milestones" nullable:"false"`
	MilestonesChange map[string]MilestoneWritten `json:"milestones_change" nullable:"false"`
}

func (s *Server) keptMilestonesSeen(ctx context.Context, stored []byte) ([]byte, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(stored, &members); err != nil {
		return nil, err
	}
	if _, ok := members["milestones_change"]; !ok {
		return stored, nil
	}
	ctx, _, err := core.SnapshotViewerOf(ctx, s.Deps.Store.Pool)
	if err != nil {
		return nil, err
	}
	if !core.ViewerHidesRows(ctx) {
		return stored, nil
	}
	changed := false
	sees := core.ReferenceSeen(ctx)
	for _, member := range []string{"milestones", "milestones_change"} {
		projected, hidden, err := contracts.RedactDispatchActors(members[member], "", sees, func(string) bool { return true })
		if err != nil {
			return nil, err
		}
		members[member] = projected
		changed = changed || hidden
	}
	if !changed {
		return stored, nil
	}
	return contracts.EncodeInStoredOrder(stored, members)
}

// IssueMilestoneMembers reads the live milestones and the plan keys they name.
func (s *Server) IssueMilestoneMembers(ctx context.Context, issue string) ([]MilestoneRead, error) {
	credential, err := core.CredentialArgumentIn(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := s.BeginWith(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := findVisibleIssue(ctx, tx, issue, credential); err != nil {
		return nil, core.IssueNotFoundOf(err, issue)
	}
	ctx, _, err = core.SnapshotViewerOf(ctx, tx)
	if err != nil {
		return nil, err
	}
	records, err := workflowstore.IssueMilestones(ctx, tx, issue, nil)
	if err != nil {
		return nil, err
	}
	keys, err := milestoneTaskKeys(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	return milestoneMembers(ctx, records, keys), nil
}

func (s *Server) patchMilestones(w http.ResponseWriter, r *http.Request, raw json.RawMessage) {
	issue := r.PathValue("key")
	answer, err := s.milestonesAnswer(r, raw, issue)
	if err != nil {
		s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, issue))
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) milestonesAnswer(r *http.Request, raw json.RawMessage, issue string) (IssueMilestoneAnswer, error) {
	ctx := r.Context()
	if err := requireIssuePartAlone(r, "milestones"); err != nil {
		return IssueMilestoneAnswer{}, err
	}
	var members map[string]json.RawMessage
	if err := decodeIssuePart(raw, &members); err != nil {
		return IssueMilestoneAnswer{}, err
	}
	if len(members) == 0 {
		return IssueMilestoneAnswer{}, core.Errorf(apicode.MilestoneInput, "milestones must name at least one milestone to write or remove")
	}
	ids := slices.Sorted(maps.Keys(members))
	changes := make(map[string]*MilestoneInput, len(ids))
	for _, id := range ids {
		var input *MilestoneInput
		if err := decodeIssuePart(members[id], &input); err != nil {
			return IssueMilestoneAnswer{}, err
		}
		if input != nil {
			if err := input.ValidateJSONBody(members[id]); err != nil {
				return IssueMilestoneAnswer{}, err
			}
		}
		changes[id] = input
	}
	writer, err := s.RequestWriter(r, core.V2Body[PatchIssueV2Input](r).Actor)
	if err != nil {
		return IssueMilestoneAnswer{}, err
	}
	return s.commitMilestones(ctx, issue, writer, ids, changes)
}

func (s *Server) commitMilestones(ctx context.Context, issue string, writer core.IssueWriter, ids []string, changes map[string]*MilestoneInput) (IssueMilestoneAnswer, error) {
	var result IssueMilestoneAnswer
	credential, err := core.CredentialArgumentIn(ctx)
	if err != nil {
		return result, err
	}
	var planChange string
	for _, id := range ids {
		if change := changes[id].planChange(); change != "" {
			planChange = change
			break
		}
	}
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
			return err
		}
		if err := findVisibleIssue(ctx, tx, issue, credential); err != nil {
			return err
		}
		core.MarkReadCheckPassed(ctx)
		if err := core.OpenOwnerRefusal(ctx, tx, core.IssueOwner(issue), core.RefusedWhenClosed); err != nil {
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
		if err := requireMilestonePlanWriter(ctx, tx, issue, writer, planChange); err != nil {
			return result, err
		}
	}
	ctx, _, err = core.SnapshotViewerOf(ctx, tx)
	if err != nil {
		return result, err
	}
	form, arguments := issueRowReadForm(ctx, issue, false)
	result.Issue, _, err = issuekit.LoadIssueForm(ctx, tx, issue, form, arguments[1:]...)
	if err != nil {
		return result, err
	}
	projection := core.IssueKeyProjection{
		Lists: []*[]string{&result.BlockedBy, &result.Needs, &result.UnmetBlockers},
	}
	if err := projection.Apply(ctx, tx, false); err != nil {
		return result, err
	}
	core.NameNeedsOnce(ctx, &result.BlockedBy)
	records, err := workflowstore.IssueMilestones(ctx, tx, issue, nil)
	if err != nil {
		return result, err
	}
	keys, err := milestoneTaskKeys(ctx, tx, issue)
	if err != nil {
		return result, err
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		return result, err
	}
	now = now.UTC()
	before := make(map[string]*workflowstore.Milestone, len(records))
	existing := make([]string, 0, len(records))
	assigned := map[string]string{}
	for i := range records {
		record := &records[i]
		before[record.ID] = record
		existing = append(existing, record.ID)
		if input, changed := changes[record.ID]; changed && (input == nil || input.Tasks != nil) {
			continue
		}
		for _, task := range record.Tasks {
			assigned[task] = record.ID
		}
	}
	result.MilestonesChange = make(map[string]MilestoneWritten, len(ids))
	var events []model.Event
	for _, id := range ids {
		input := changes[id]
		prior := before[id]
		if !milestoneIDForm.MatchString(id) || len(id) > 128 {
			return result, core.Errorf(apicode.MilestoneInput, "milestone id must be a lowercase slug such as first-eval, at most 128 characters")
		}
		var due *string
		var setsDue bool
		if input != nil {
			if input.planChange() == "" && input.DueDate == nil {
				return result, core.Errorf(apicode.MilestoneInput, "give at least one field to change")
			}
			due, setsDue, err = issuekit.ParseIssueDueDate(input.DueDate)
			if err != nil {
				return result, err
			}
		}
		if prior == nil && (input == nil || input.Name == nil) {
			return result, milestoneNotFound(issue, id, existing, input == nil)
		}
		record := workflowstore.Milestone{ID: id, Tasks: []string{}}
		if prior != nil {
			record = *prior
		}
		var answer MilestoneWritten
		if input != nil {
			created := prior == nil
			answer.Created = &created
			if err := checkMilestoneTasks(keys, assigned, id, input.Tasks); err != nil {
				return result, err
			}
			answer.DroppedTasks, err = input.apply(&record, writer.Actor, now, due, setsDue)
			if err != nil {
				return result, err
			}
		}
		record.UpdatedAt, record.UpdatedBy = now, writer.Actor
		changed, err := workflowstore.PutMilestone(ctx, tx, issue, prior, record, input == nil)
		if err != nil {
			return result, err
		}
		if changed {
			event, err := s.AppendEvent(ctx, tx, model.MilestoneRecorded.New(model.Event{}, writer.Actor,
				model.MilestoneRecordedEventPayload{Issue: issue, ID: id, Removed: input == nil}))
			if err != nil {
				return result, err
			}
			events = append(events, event)
		} else {
			record = *prior
		}
		answer.MilestoneRead = visibleMilestone(ctx, record, keys)
		result.MilestonesChange[id] = answer
	}
	if len(events) > 0 {
		records, err = workflowstore.IssueMilestones(ctx, tx, issue, nil)
		if err != nil {
			return result, err
		}
		if err := tx.Commit(ctx); err != nil {
			return result, err
		}
		s.Publish(ctx, events...)
	}
	result.Milestones = milestoneMembers(ctx, records, keys)
	return result, nil
}

func requireMilestonePlanWriter(ctx context.Context, tx pgx.Tx, issue string, writer core.IssueWriter, change string) error {
	held, err := core.TaskPlanHasCustody(ctx, tx, issue)
	if err != nil || !held {
		return err
	}
	err = core.RequireTaskPlanSelection(ctx, tx, writer, issue, "", "", "")
	if errors.Is(err, core.ErrReportStale) {
		return core.Errorf(apicode.RunReportConflict, "%s. Read the workflow and retry after Legion takes the plan task again", err)
	}
	var refused *apicode.Refused
	if errors.As(err, &refused) {
		return core.Errorf(apicode.RunReportForbidden,
			"cannot %s. While Legion holds the plan, only Legion's architect of this issue may write the name, order, tasks and done. "+
				"The command dispatch milestone due is still available to whoever may set the issue's due date", change)
	}
	return err
}

func milestoneNotFound(issue, id string, ids []string, remove bool) error {
	existing := strings.Join(ids, ", ")
	if existing == "" {
		existing = "none"
	}
	remedy := ""
	if !remove {
		remedy = ". Use dispatch milestone set with --name to make a new one"
	}
	return core.Errorf(apicode.MilestoneNotFound, "no milestone %q of %s. Existing milestone IDs: %s%s", id, issue, existing, remedy)
}

func (input *MilestoneInput) planChange() string {
	if input == nil {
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

func (input *MilestoneInput) apply(record *workflowstore.Milestone, writer model.Actor, now time.Time, due *string, setsDue bool) ([]string, error) {
	if input.Name != nil {
		record.Name = strings.TrimSpace(*input.Name)
	}
	if record.Name == "" || strings.ContainsRune(record.Name, 0) {
		return nil, core.Errorf(apicode.MilestoneInput, "name must contain text and no NUL")
	}
	if utf8.RuneCountInString(record.Name) > milestoneNameLimit {
		return nil, core.Errorf(apicode.MilestoneInput, "milestone names can have at most %d characters", milestoneNameLimit)
	}
	if input.Order != nil {
		record.Order = *input.Order
	}
	var dropped []string
	if input.Tasks != nil {
		for _, task := range record.Tasks {
			if !slices.Contains(*input.Tasks, task) {
				dropped = append(dropped, task)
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
		record.DueDate, record.DueDateBy, record.DueDateSetAt = due, &writer, &now
	}
	return dropped, nil
}

func milestoneMembers(ctx context.Context, records []workflowstore.Milestone, keys []string) []MilestoneRead {
	members := make([]MilestoneRead, 0, len(records))
	for _, record := range records {
		members = append(members, visibleMilestone(ctx, record, keys))
	}
	return members
}

func visibleMilestone(ctx context.Context, held workflowstore.Milestone, keys []string) MilestoneRead {
	held.UpdatedBy = core.VisibleActor(ctx, "", held.UpdatedBy)
	if held.DueDateBy != nil {
		visible := core.VisibleActor(ctx, "", *held.DueDateBy)
		held.DueDateBy = &visible
	}
	answer := MilestoneRead{Milestone: held, MissingTasks: []string{}}
	for _, task := range held.Tasks {
		if !slices.Contains(keys, task) {
			answer.MissingTasks = append(answer.MissingTasks, task)
		}
	}
	return answer
}

func checkMilestoneTasks(keys []string, assigned map[string]string, id string, tasks *[]string) error {
	if tasks == nil {
		return nil
	}
	for _, key := range *tasks {
		if !slices.Contains(keys, key) {
			listed := strings.Join(keys, ", ")
			if listed == "" {
				listed = "none"
			}
			return core.Errorf(apicode.MilestoneInput, "task %q is not in the current plan. Current task keys: %s", key, listed)
		}
		if other := assigned[key]; other == id {
			return core.Errorf(apicode.MilestoneInput, "task %q occurs more than once", key)
		} else if other != "" {
			return core.Errorf(apicode.MilestoneTaskConflict, "task %q is already in milestone %q. First set that milestone's --task list without it. Use --clear-tasks if no tasks remain", key, other)
		}
		assigned[key] = id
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
