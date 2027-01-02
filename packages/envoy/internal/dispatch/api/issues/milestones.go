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
const milestoneStatusNoteLimit = 200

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
	hideRows := core.ViewerHidesRows(ctx)
	changed := false
	if hideRows {
		sees := core.ReferenceSeen(ctx)
		for _, member := range []string{"milestones", "milestones_change"} {
			projected, hidden, err := contracts.RedactDispatchActors(members[member], "", sees, func(string) bool { return true })
			if err != nil {
				return nil, err
			}
			members[member] = projected
			changed = changed || hidden
		}
	}
	rowsChanged, err := projectKeptMilestoneRows(ctx, s.Deps.Store.Pool, members, hideRows)
	if err != nil {
		return nil, err
	}
	if !changed && !rowsChanged {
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
	tasks, err := milestoneTaskKeys(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	summaries, err := readMilestoneSummaries(ctx, tx, records, nil)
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
		if change := milestonePlanChange(changes[id]); change != "" {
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
	tasks, err := milestoneTaskKeys(ctx, tx, issue)
	if err != nil {
		return result, err
	}
	summaries, err := readMilestoneSummaries(ctx, tx, records, changes)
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
		if changed && input == nil {
			continue
		}
		if input == nil || input.Tasks == nil {
			for _, task := range record.Tasks {
				assigned[task] = record.ID
			}
		}
		for _, key := range record.Issues {
			if _, visible := summaries.issues[key]; input == nil || input.Issues == nil || !visible {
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
			if milestonePlanChange(input) == "" && input.DueDate == nil {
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
			if err := checkMilestoneIssueLinks(input, issue, id, assignedIssues, summaries.issues); err != nil {
				return result, err
			}
			if err := checkMilestoneAskWaits(input, summaries.asks); err != nil {
				return result, err
			}
		}
	}
	waitGraph, err := checkMilestoneWaitGraph(records, changes)
	if err != nil {
		return result, err
	}
	writeIDs := slices.Clone(ids)
	for _, record := range records {
		if _, requested := changes[record.ID]; !requested && !slices.Equal(record.WaitsFor.Milestones, waitGraph[record.ID]) {
			writeIDs = append(writeIDs, record.ID)
		}
	}
	result.MilestonesChange = make(map[string]MilestoneWritten, len(ids))
	var events []model.Event
	for _, id := range writeIDs {
		input, requested := changes[id]
		remove := requested && input == nil
		prior := before[id]
		record := workflowstore.Milestone{ID: id, Tasks: []string{}}
		if prior != nil {
			record = *prior
		}
		var answer MilestoneWritten
		var expectedChange *model.MilestoneExpectedChange
		var statusChange *model.MilestoneStatusChange
		if input != nil {
			created := prior == nil
			answer.Created = &created
			if err := checkMilestoneTasks(tasks, assigned, id, input.Tasks); err != nil {
				return result, err
			}
			due := dueDates[id]
			answer.DroppedTasks, err = applyMilestone(input, &record, writer.Actor, now, due.day, due.set)
			if err != nil {
				return result, err
			}
			answer.DroppedIssues = applyMilestoneIssueLinks(input, &record, summaries)
			expectedChange, err = applyMilestoneExpectedTime(input, &record, writer.Actor, now)
			if err != nil {
				return result, err
			}
			statusChange, err = applyMilestoneStatus(input, &record, writer.Actor, now)
			if err != nil {
				return result, err
			}
		} else if remove {
			if record.ExpectedAt != nil {
				expectedChange = &model.MilestoneExpectedChange{Before: record.ExpectedAt}
			}
			statusChange = (workflowstore.Milestone{}).StatusChangeFrom(prior)
		}
		if !remove {
			record.WaitsFor.Milestones = waitGraph[id]
		}
		record.UpdatedAt, record.UpdatedBy = now, writer.Actor
		changed, err := workflowstore.PutMilestone(ctx, tx, issue, prior, record, remove)
		if err != nil {
			return result, err
		}
		if changed {
			event, err := s.AppendEvent(ctx, tx, model.MilestoneRecorded.New(model.Event{}, writer.Actor,
				model.MilestoneRecordedEventPayload{
					Issue: issue, ID: id, Removed: remove, ExpectedChange: expectedChange, StatusChange: statusChange,
				}))
			if err != nil {
				return result, err
			}
			events = append(events, event)
		} else {
			record = *prior
		}
		if requested {
			answer.MilestoneRead = visibleMilestone(ctx, record, tasks, summaries)
			result.MilestonesChange[id] = answer
		}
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

func milestonePlanChange(input *MilestoneInput) string {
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
	if input.ExpectedAt != nil {
		fields = append(fields, "expected_at")
	}
	if input.Status != nil {
		fields = append(fields, "status")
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

func applyMilestone(input *MilestoneInput, record *workflowstore.Milestone, writer model.Actor, now time.Time, due *string, setsDue bool) ([]string, error) {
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

func applyMilestoneExpectedTime(input *MilestoneInput, record *workflowstore.Milestone, writer model.Actor, now time.Time) (*model.MilestoneExpectedChange, error) {
	if input.ExpectedAt == nil {
		return nil, nil
	}
	var expected *time.Time
	if err := json.Unmarshal(input.ExpectedAt, &expected); err != nil {
		return nil, core.Errorf(apicode.MilestoneInput, "expected_at must give an RFC 3339 delivery time. Give null to clear the estimate")
	}
	if expected != nil {
		expected = new(expected.UTC())
		if expected.Year() < 1 || expected.Year() > 9999 {
			return nil, core.Errorf(apicode.MilestoneInput, "expected_at must have a UTC year from 0001 to 9999")
		}
	}
	before := record.ExpectedAt
	if before == expected || (before != nil && expected != nil && before.Equal(*expected)) {
		return nil, nil
	}
	if expected == nil {
		record.ExpectedAt, record.ExpectedFirstAt, record.ExpectedSetAt, record.ExpectedSetBy = nil, nil, nil, nil
	} else {
		record.ExpectedAt = expected
		if record.ExpectedFirstAt == nil {
			record.ExpectedFirstAt = record.ExpectedAt
		}
		record.ExpectedSetAt, record.ExpectedSetBy = &now, &writer
	}
	return &model.MilestoneExpectedChange{Before: before, After: record.ExpectedAt}, nil
}

func applyMilestoneStatus(input *MilestoneInput, record *workflowstore.Milestone, writer model.Actor, now time.Time) (*model.MilestoneStatusChange, error) {
	var status, note *string
	if input.Status != nil {
		if err := json.Unmarshal(input.Status, &status); err != nil ||
			(status != nil && *status != "not_started" && *status != "under_way" && *status != "blocked") {
			return nil, core.Errorf(apicode.MilestoneInput, "status must be not_started, under_way, blocked, or null to clear it")
		}
	}
	done := input.Done != nil && *input.Done
	if status != nil && record.DoneAt != nil {
		return nil, core.Errorf(apicode.MilestoneInput, "cannot set status on a done milestone. Give done: false to reopen it in the same write")
	}
	if status != nil && *status == "blocked" {
		if input.StatusNote == nil || json.Unmarshal(input.StatusNote, &note) != nil || note == nil ||
			strings.TrimSpace(*note) == "" || strings.ContainsRune(*note, 0) || utf8.RuneCountInString(*note) > milestoneStatusNoteLimit {
			return nil, core.Errorf(apicode.MilestoneInput, "blocked requires a non-blank status_note of at most %d characters", milestoneStatusNoteLimit)
		}
	} else if input.StatusNote != nil {
		return nil, core.Errorf(apicode.MilestoneInput, "status_note is only allowed when setting the milestone to blocked")
	}
	if !done && input.Status == nil {
		return nil, nil
	}
	before := *record
	record.Status, record.StatusNote = status, note
	change := record.StatusChangeFrom(&before)
	if change == nil {
		return nil, nil
	}
	if status == nil {
		record.StatusSetAt, record.StatusSetBy = nil, nil
	} else {
		record.StatusSetAt, record.StatusSetBy = &now, &writer
	}
	return change, nil
}

func milestoneMembers(ctx context.Context, records []workflowstore.Milestone, tasks []string, summaries milestoneSummaries) []MilestoneRead {
	members := make([]MilestoneRead, 0, len(records))
	for _, record := range records {
		members = append(members, visibleMilestone(ctx, record, tasks, summaries))
	}
	return members
}

func visibleMilestone(ctx context.Context, held workflowstore.Milestone, tasks []string, summaries milestoneSummaries) MilestoneRead {
	held.UpdatedBy = core.VisibleActor(ctx, "", held.UpdatedBy)
	if held.DueDateBy != nil {
		visible := core.VisibleActor(ctx, "", *held.DueDateBy)
		held.DueDateBy = &visible
	}
	if held.ExpectedSetBy != nil {
		visible := core.VisibleActor(ctx, "", *held.ExpectedSetBy)
		held.ExpectedSetBy = &visible
	}
	if held.StatusSetBy != nil {
		visible := core.VisibleActor(ctx, "", *held.StatusSetBy)
		held.StatusSetBy = &visible
	}
	visibleIssues := visibleMilestoneIssues(held.Issues, summaries.issues)
	visibleWaits := visibleMilestoneIssues(held.WaitsFor.Issues, summaries.issues)
	visibleAsks, askDetails := visibleMilestoneAsks(held.WaitsFor.Asks, summaries.asks)
	answer := MilestoneRead{
		Milestone: held, MissingTasks: []string{}, IssueDetails: make([]MilestoneIssue, 0, len(visibleIssues)),
		AskDetails:    askDetails,
		OmittedIssues: len(held.Issues) - len(visibleIssues),
		WaitsFor: MilestoneWaitsRead{
			MilestoneWaits: workflowstore.MilestoneWaits{Milestones: append([]string{}, held.WaitsFor.Milestones...), Issues: visibleWaits, Asks: visibleAsks},
			OmittedIssues:  len(held.WaitsFor.Issues) - len(visibleWaits),
			OmittedAsks:    len(held.WaitsFor.Asks) - len(visibleAsks),
		},
	}
	answer.Issues = visibleIssues
	for _, key := range visibleIssues {
		answer.IssueDetails = append(answer.IssueDetails, summaries.issues[key])
	}
	for _, task := range held.Tasks {
		if !slices.Contains(tasks, task) {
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
	var tasks []string
	if document != nil {
		for _, block := range document.Blocks {
			if block.Type == "plan_task" {
				tasks = append(tasks, block.ID)
			}
		}
	} else if plan != nil {
		for _, task := range plan.Tasks {
			tasks = append(tasks, task.ID)
		}
	}
	return tasks, nil
}
