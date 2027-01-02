package issues

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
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
	"Order defaults to zero and tasks, issues and waits default to empty lists. Done true records the server time and done false clears it. " +
	"While Legion holds the plan, only its architect may write name, order, tasks, issues, waits_for, hours_left or done, or remove a milestone. " +
	"Each task must be in the plan. Member issue keys are ordered, can name visible issues in any tree, and cannot name the milestone's issue. " +
	"A task or member issue belongs to at most one milestone of this issue. An unseen or missing issue gets the same refusal. " +
	"waits_for replaces both lists of dependencies, milestones and issues. Milestone dependencies cannot form a circle. " +
	"hours_left gives from and to as hours of work left. Null clears it. It is available when no named task has an estimate, and its time is set by the server. " +
	"Whoever may set the issue's due date can set a milestone's due_date (YYYY-MM-DD) or clear it with null. A due date alone cannot create a milestone. " +
	"The answer holds the issue, the milestone list, and milestones_change, keyed by the ids sent. " +
	"Each change gives the record as written or removed, created for a write, and any tasks or visible member issues it dropped. " +
	"The write appends a milestone.recorded event for each change and leaves the issue's unread marks and update time as they were."

// MilestoneInput is the change of one milestone in the issue's milestones member.
type MilestoneInput struct {
	Name      *string              `json:"name,omitempty" maxLength:"200" description:"A plain-text name, required to make a milestone."`
	Order     *int                 `json:"order,omitempty"`
	Tasks     *[]string            `json:"tasks,omitempty" nullable:"false"`
	Done      *bool                `json:"done,omitempty"`
	DueDate   json.RawMessage      `json:"due_date,omitempty"`
	Issues    *[]string            `json:"issues,omitempty" nullable:"false"`
	WaitsFor  *MilestoneWaitsInput `json:"waits_for,omitempty" nullable:"false"`
	HoursLeft json.RawMessage      `json:"hours_left,omitempty"`
}

// MilestoneHoursInput supplies both ends of a milestone's work estimate.
type MilestoneHoursInput struct {
	From *float64 `json:"from" required:"true" nullable:"false" minimum:"0"`
	To   *float64 `json:"to" required:"true" nullable:"false" minimum:"0"`
}

// ValidateJSONBody refuses fields a milestone write does not take.
func (input *MilestoneInput) ValidateJSONBody(body []byte) error {
	if unknown := core.UndeclaredMembers(input, body); len(unknown) > 0 {
		return core.Errorf(apicode.MilestoneInput, "unknown milestone fields: %s", strings.Join(unknown, ", "))
	}
	var sent struct {
		Tasks    json.RawMessage `json:"tasks"`
		Issues   json.RawMessage `json:"issues"`
		WaitsFor json.RawMessage `json:"waits_for"`
	}
	if err := json.Unmarshal(body, &sent); err != nil {
		return core.Errorf(apicode.MilestoneInput, "give a JSON object with fields to change")
	}
	if string(sent.Tasks) == "null" {
		return core.Errorf(apicode.MilestoneInput, "tasks must be an array of task keys. Give [] to clear the tasks")
	}
	if string(sent.Issues) == "null" {
		return core.Errorf(apicode.MilestoneInput, "issues must be an array of issue keys. Give [] to clear the issues")
	}
	if input.Issues != nil {
		if err := checkMilestoneIssueNames(*input.Issues); err != nil {
			return err
		}
	}
	return input.checkWaitInput(sent.WaitsFor)
}

// MilestoneRead includes visible issue members and the task keys no longer in the plan.
type MilestoneRead struct {
	workflowstore.Milestone
	MissingTasks  []string           `json:"missing_tasks" nullable:"false"`
	IssueDetails  []MilestoneIssue   `json:"issue_details" nullable:"false"`
	OmittedIssues int                `json:"omitted_issues" required:"true"`
	WaitsFor      MilestoneWaitsRead `json:"waits_for"`
}

// MilestoneWritten is the result of one item of a milestone write.
type MilestoneWritten struct {
	MilestoneRead
	Created       *bool    `json:"created,omitempty"`
	DroppedTasks  []string `json:"dropped_tasks,omitempty" nullable:"false"`
	DroppedIssues []string `json:"dropped_issues,omitempty" nullable:"false"`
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
	issuesHidden, err := projectKeptMilestoneIssues(ctx, s.Deps.Store.Pool, members)
	if err != nil {
		return nil, err
	}
	if !changed && !issuesHidden {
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
	tasks, err := readMilestoneTasks(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	summaries, err := milestoneIssueSummaries(ctx, tx, milestoneIssueKeys(records, nil))
	if err != nil {
		return nil, err
	}
	return milestoneMembers(ctx, records, tasks, summaries), nil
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
	records, err := workflowstore.IssueMilestones(ctx, tx, issue, nil)
	if err != nil {
		return result, err
	}
	tasks, err := readMilestoneTasks(ctx, tx, issue)
	if err != nil {
		return result, err
	}
	summaries, err := milestoneIssueSummaries(ctx, tx, milestoneIssueKeys(records, changes))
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
	assignedIssues := map[string]string{}
	for i := range records {
		record := &records[i]
		before[record.ID] = record
		existing = append(existing, record.ID)
		input, changed := changes[record.ID]
		if !changed || input != nil && input.Tasks == nil {
			for _, task := range record.Tasks {
				assigned[task] = record.ID
			}
		}
		if !changed || input != nil && input.Issues == nil {
			for _, key := range record.Issues {
				assignedIssues[key] = record.ID
			}
		}
	}
	type dueChange struct {
		day *string
		set bool
	}
	dueDates := make(map[string]dueChange, len(ids))
	for _, id := range ids {
		input := changes[id]
		if !milestoneIDForm.MatchString(id) || len(id) > 128 {
			return result, core.Errorf(apicode.MilestoneInput, "milestone id must be a lowercase slug such as first-eval, at most 128 characters")
		}
		if input != nil {
			if input.planChange() == "" && input.DueDate == nil {
				return result, core.Errorf(apicode.MilestoneInput, "give at least one field to change")
			}
			day, set, err := issuekit.ParseIssueDueDate(input.DueDate)
			if err != nil {
				return result, err
			}
			dueDates[id] = dueChange{day, set}
		}
		if before[id] == nil && (input == nil || input.Name == nil) {
			return result, milestoneNotFound(issue, id, existing, input == nil)
		}
		if input != nil {
			if err := input.checkIssueLinks(issue, id, assignedIssues, summaries); err != nil {
				return result, err
			}
		}
	}
	if err := checkMilestoneWaitGraph(records, changes); err != nil {
		return result, err
	}
	result.MilestonesChange = make(map[string]MilestoneWritten, len(ids))
	var events []model.Event
	for _, id := range ids {
		input := changes[id]
		prior := before[id]
		record := workflowstore.Milestone{ID: id, Tasks: []string{}}
		if prior != nil {
			record = *prior
		}
		var answer MilestoneWritten
		if input != nil {
			created := prior == nil
			answer.Created = &created
			if err := checkMilestoneTasks(tasks.keys, assigned, id, input.Tasks); err != nil {
				return result, err
			}
			due := dueDates[id]
			answer.DroppedTasks, err = input.apply(&record, writer.Actor, now, due.day, due.set)
			if err != nil {
				return result, err
			}
			answer.DroppedIssues = input.applyIssueLinks(&record, summaries)
			if err := input.applyHoursLeft(&record, tasks, now); err != nil {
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
		answer.MilestoneRead = visibleMilestone(ctx, record, tasks, summaries)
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
	result.Milestones = milestoneMembers(ctx, records, tasks, summaries)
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
			"cannot %s. While Legion holds the plan, only Legion's architect of this issue may write its milestones except their due dates. "+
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
	if input.Issues != nil {
		fields = append(fields, "issues")
	}
	if input.WaitsFor != nil {
		fields = append(fields, "waits_for")
	}
	if input.HoursLeft != nil {
		fields = append(fields, "hours_left")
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

func (input *MilestoneInput) applyHoursLeft(record *workflowstore.Milestone, tasks milestonePlanTasks, now time.Time) error {
	if input.HoursLeft == nil {
		return nil
	}
	if string(input.HoursLeft) == "null" {
		record.HoursLeft, record.HoursLeftAt = nil, nil
		return nil
	}
	var bounds MilestoneHoursInput
	if err := json.Unmarshal(input.HoursLeft, &bounds); err != nil ||
		bounds.From == nil || bounds.To == nil || *bounds.From < 0 || *bounds.To < *bounds.From ||
		len(core.UndeclaredMembers(bounds, input.HoursLeft)) != 0 {
		return core.Errorf(apicode.MilestoneInput, "hours_left needs from and to as nonnegative hours, with from at most to. Give null to clear the estimate")
	}
	if key := tasks.firstEstimated(record.Tasks); key != "" {
		return core.Errorf(apicode.MilestoneInput, "task %q already has an estimate. Give estimates on the milestone's tasks instead", key)
	}
	hours := workflowstore.MilestoneHours{From: *bounds.From, To: *bounds.To}
	if record.HoursLeft == nil || *record.HoursLeft != hours {
		record.HoursLeft, record.HoursLeftAt = &hours, &now
	}
	return nil
}

func milestoneMembers(ctx context.Context, records []workflowstore.Milestone, tasks milestonePlanTasks, summaries map[string]MilestoneIssue) []MilestoneRead {
	members := make([]MilestoneRead, 0, len(records))
	for _, record := range records {
		members = append(members, visibleMilestone(ctx, record, tasks, summaries))
	}
	return members
}

func visibleMilestone(ctx context.Context, held workflowstore.Milestone, tasks milestonePlanTasks, summaries map[string]MilestoneIssue) MilestoneRead {
	held.UpdatedBy = core.VisibleActor(ctx, "", held.UpdatedBy)
	if held.DueDateBy != nil {
		visible := core.VisibleActor(ctx, "", *held.DueDateBy)
		held.DueDateBy = &visible
	}
	if tasks.firstEstimated(held.Tasks) != "" {
		held.HoursLeft, held.HoursLeftAt = nil, nil
	}
	visibleIssues := visibleMilestoneIssues(held.Issues, summaries)
	visibleWaits := visibleMilestoneIssues(held.WaitsFor.Issues, summaries)
	answer := MilestoneRead{
		Milestone: held, MissingTasks: []string{}, IssueDetails: make([]MilestoneIssue, 0, len(visibleIssues)),
		OmittedIssues: len(held.Issues) - len(visibleIssues),
		WaitsFor: MilestoneWaitsRead{
			MilestoneWaits: workflowstore.MilestoneWaits{Milestones: append([]string{}, held.WaitsFor.Milestones...), Issues: visibleWaits},
			OmittedIssues:  len(held.WaitsFor.Issues) - len(visibleWaits),
		},
	}
	answer.Issues = visibleIssues
	for _, key := range visibleIssues {
		answer.IssueDetails = append(answer.IssueDetails, summaries[key])
	}
	for _, task := range held.Tasks {
		if !slices.Contains(tasks.keys, task) {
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

type milestonePlanTasks struct {
	keys      []string
	estimated map[string]bool
}

func (tasks milestonePlanTasks) firstEstimated(keys []string) string {
	for _, key := range keys {
		if tasks.estimated[key] {
			return key
		}
	}
	return ""
}

func readMilestoneTasks(ctx context.Context, q store.Queryer, issue string) (milestonePlanTasks, error) {
	tasks := milestonePlanTasks{estimated: map[string]bool{}}
	plan, err := workflowstore.NewestPlan(ctx, q, issue)
	if err != nil {
		return tasks, err
	}
	var selected string
	if plan != nil && plan.Document != nil {
		selected = plan.Document.ArtifactID
	}
	document, err := documentkit.ReadIssuePlanDocument(ctx, q, issue, selected)
	if err != nil {
		return tasks, err
	}
	if document != nil {
		for _, block := range document.Blocks {
			if block.Type != "plan_task" {
				continue
			}
			tasks.keys = append(tasks.keys, block.ID)
			for _, attr := range block.Attributes {
				if attr.Name == "size" {
					if minutes, err := strconv.Atoi(attr.Minutes); err == nil && minutes >= 1 && minutes <= contracts.MinutesAttributeMax {
						tasks.estimated[block.ID] = true
					}
				}
			}
		}
	} else if plan != nil {
		for _, task := range plan.Tasks {
			tasks.keys = append(tasks.keys, task.ID)
		}
	}
	return tasks, nil
}
