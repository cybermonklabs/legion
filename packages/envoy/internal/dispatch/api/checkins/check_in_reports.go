package checkins

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/checkinreport"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var (
	checkInReportIDUnknownRefusal    = apicode.Refusal{Condition: apicode.CheckInMissing, Code: apicode.CheckInNotFound}
	checkInReportOtherSessionRefusal = apicode.Refusal{Condition: apicode.CheckInReportOfAnotherSession, Code: apicode.CheckInOtherSession}
	checkInReportRemovedRefusal      = apicode.Refusal{Condition: apicode.CheckInReportOfRemoved, Code: apicode.CheckInRemoved}
	checkInReportedRefusal           = apicode.Refusal{Condition: apicode.CheckInReportedAlready, Code: apicode.CheckInReported}
	checkInReportFieldsRefusal       = apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput}
)

type checkInReportInput struct {
	CheckInID string               `json:"check_in_id" required:"true" description:"The ID of the check-in of the issue in the path."`
	Fields    checkinreport.Report `json:"fields" required:"true"`
	Actor     *model.Actor         `json:"actor,omitempty"`
}

type checkInReportedBody struct {
	Code      string    `json:"code" enum:"CHECK_IN_REPORTED"`
	Error     string    `json:"error"`
	CommentID string    `json:"comment_id" description:"The comment that is the check-in's report for the due time."`
	DueAt     time.Time `json:"due_at" description:"The due time that the report counts for."`
}

type reportTask struct {
	id, name string
	underWay bool
}

const reportWordLimit = 150

const taskLineWordLimit = 25

// itemWordLimit and itemLimit are what one item of Finished or Doing, and the count of them, may
// reach before the advice says so: a page draws one line for each item.
const (
	itemWordLimit = 25
	itemLimit     = 5
)

func (s *Server) recordCheckInReport(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.CommentRecovery]) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	input := core.V2Body[checkInReportInput](r)
	supplied := input.Actor
	session, noted, err := s.ResolveSessionOfAnyLength(r, caller, supplied)
	if err == nil {
		err = s.WriteAsSession(r, caller, noted, supplied)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx, issueKey := r.Context(), r.PathValue("key")
	row, err := s.reportedCheckIn(ctx, issueKey, input.CheckInID, credential)
	if err == nil {
		err = reportRowRefusal(row, session.ID)
	}
	var tasks, hidden []reportTask
	if err == nil {
		tasks, hidden, err = s.reportTasks(ctx, issueKey)
	}
	fields := taskIDsOf(checkinreport.Clean(input.Fields), slices.Concat(tasks, hidden))
	if err == nil {
		err = reportFieldsRefusal(fields, tasks, hidden)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	names := make(map[string]string, len(tasks))
	for _, task := range tasks {
		names[task.id] = task.name
	}
	var comment core.CommentInput
	comment.Body, comment.ReplyTo, comment.Actor = checkinreport.Text(issueKey, fields, names), &row.ThreadID, supplied
	conversationkit.Of(s.Server).ValidateAndWriteReport(w, r, core.IssueOwner(issueKey), comment, &conversationkit.CommentReport{
		Mark:   reportMark(issueKey, row.ID, session.ID, credential),
		Advice: reportAdvice(issueKey, row.OwnerLogin, fields, tasks),
	}, recovery)
}

func (s *Server) reportedCheckIn(ctx context.Context, issueKey, id string, credential []byte) (checkins.Row, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return checkins.Row{}, err
	}
	canonical, valid := canonicalCheckInReminderID(id)
	if !valid {
		return checkins.Row{}, reminderTargetMissing(ctx, pool, issueKey, id, credential)
	}
	row, err := checkins.ScanRow(pool.QueryRow(ctx, `select `+checkins.RowColumns+` `+visibleCheckInReminder, canonical, credential, issueKey))
	if errors.Is(err, pgx.ErrNoRows) {
		return checkins.Row{}, reminderTargetMissing(ctx, pool, issueKey, id, credential)
	}
	if err != nil {
		return checkins.Row{}, fmt.Errorf("read check-in %s: %w", id, err)
	}
	core.MarkReadCheckPassed(ctx)
	return row, nil
}

func (s *Server) canReplayCheckInReport(w http.ResponseWriter, r *http.Request) bool {
	input := core.V2Body[checkInReportInput](r)
	return s.checkInNamesCaller(w, r, input.CheckInID, input.Actor, checkInReportOtherSession)
}

func checkInReportOtherSession(id string) error {
	return core.Errorf(apicode.CheckInOtherSession, "check-in %s names another session, and only that session reports at it", id)
}

func reportRowRefusal(row checkins.Row, session string) error {
	switch {
	case row.SessionID != session:
		return checkInReportOtherSession(row.ID)
	case row.State == model.CheckInStateRemoved:
		return core.Errorf(apicode.CheckInRemoved, "check-in %s is removed", row.ID)
	case !row.IssueOpen:
		return core.ErrIssueClosed
	}
	return nil
}

func reportMark(issueKey, id, session string, credential []byte) func(context.Context, pgx.Tx) (*model.CheckInReportMark, error) {
	return func(ctx context.Context, tx pgx.Tx) (*model.CheckInReportMark, error) {
		var reminded *time.Time
		row, err := checkins.ScanRow(tx.QueryRow(ctx, `select `+checkins.RowColumns+`, `+checkins.RemindedDueSQL+` `+visibleCheckInReminder+` for update of ci`,
			id, credential, issueKey), &reminded)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, reminderTargetMissing(ctx, tx, issueKey, id, credential)
		}
		if err != nil {
			return nil, fmt.Errorf("lock check-in %s: %w", id, err)
		}
		if err := reportRowRefusal(row, session); err != nil {
			return nil, err
		}
		due := checkins.ReportDue(row, reminded)
		var existing string
		err = tx.QueryRow(ctx, `select id::text from public.comments
			where check_in_id = $1 and check_in_due_at = $2 and deleted_at is null order by created_at, id limit 1`, row.ID, due).Scan(&existing)
		switch {
		case err == nil:
			message := fmt.Sprintf("check-in %s has its report for the due time %s: comment %s; PATCH /api/v2/comments/%s changes it",
				row.ID, due.Format(time.RFC3339Nano), existing, existing)
			return nil, &core.BodyRefusal{Code: apicode.CheckInReported, Message: message, Body: func(name string) any {
				return checkInReportedBody{Code: name, Error: message, CommentID: existing, DueAt: due}
			}}
		case !errors.Is(err, pgx.ErrNoRows):
			return nil, fmt.Errorf("read the report of check-in %s: %w", row.ID, err)
		}
		return &model.CheckInReportMark{CheckInID: row.ID, DueAt: due}, nil
	}
}

// reportTasks reads the issue's tasks by the steps route's rule twice: as the caller sees them, and
// as every reader of the issue sees them (issueAudience). A report names only the second; hidden is
// each task of the first that the second lacks.
func (s *Server) reportTasks(ctx context.Context, issueKey string) (tasks, hidden []reportTask, err error) {
	seen, err := s.tasksSeen(ctx, issueKey)
	if err != nil {
		return nil, nil, err
	}
	audience, err := s.issueAudience(ctx, issueKey)
	if err != nil {
		return nil, nil, err
	}
	if tasks, err = s.tasksSeen(core.WithHeldViewer(ctx, audience), issueKey); err != nil {
		return nil, nil, err
	}
	for _, task := range seen {
		if !slices.ContainsFunc(tasks, func(shown reportTask) bool { return shown.id == task.id }) {
			hidden = append(hidden, task)
		}
	}
	return tasks, hidden, nil
}

// issueAudience is the narrowest reader of the issue: one who sees the public projects where the
// issue's project is public, and that project alone where it is private.
func (s *Server) issueAudience(ctx context.Context, issueKey string) (model.Viewer, error) {
	var audience model.Viewer
	err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		project, _, err := core.IssueProject(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		public, err := access.RecordedViewer(ctx, tx, model.Actor{})
		if err != nil {
			return err
		}
		if slices.Contains(public.Sees, project) {
			audience = public
		} else {
			audience = model.Viewer{Restricted: true, AnyPrivate: true, Sees: []string{project}}
		}
		return nil
	})
	if err != nil {
		return model.Viewer{}, fmt.Errorf("read who reads %s: %w", issueKey, err)
	}
	return audience, nil
}

func (s *Server) tasksSeen(ctx context.Context, issueKey string) ([]reportTask, error) {
	steps, err := issues.Of(s.Server).ReadIssueSteps(ctx, issueKey)
	if err != nil {
		return nil, fmt.Errorf("read the tasks of %s: %w", issueKey, err)
	}
	names := map[string]string{}
	err = s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, _, err := core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		plans, err := workflowstore.IssuesPlans(ctx, tx, []string{issueKey})
		if err != nil {
			return err
		}
		versions := plans[issueKey].Versions
		if err := issues.RedactVisiblePlanVersions(ctx, tx, versions); err != nil {
			return err
		}
		for _, made := range versions {
			for _, task := range made.Plan.Tasks {
				if label := contracts.FirstNonEmptyLine(task.Text); label != "" {
					names[task.ID] = label
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the task names of %s: %w", issueKey, err)
	}
	tasks := make([]reportTask, 0, len(steps.Tasks))
	for _, task := range steps.Tasks {
		tasks = append(tasks, reportTask{id: task.Task, name: names[task.Task], underWay: underWay(task)})
	}
	return tasks, nil
}

func underWay(task model.StepTask) bool {
	// Under way: a run of a step past planning began, and not every step that the plan gives the
	// task passed. The timeline's rule replaces this one once both stand on main.
	done := len(task.Planned) > 0
	for _, step := range task.Planned {
		done = done && step.State == "passed"
	}
	if done {
		return false
	}
	for _, step := range task.Steps {
		if phase := workflowstore.StepPhase(step.Kind, step.Role, step.Type); phase != "" && phase != "plan" && step.StartedAt != nil {
			return true
		}
	}
	return false
}

func taskOf(tasks []reportTask, said string) (reportTask, bool) {
	for _, task := range tasks {
		if strings.EqualFold(said, task.id) || task.name != "" && strings.EqualFold(said, task.name) {
			return task, true
		}
	}
	return reportTask{}, false
}

func taskIDsOf(fields checkinreport.Report, tasks []reportTask) checkinreport.Report {
	for i, line := range fields.Tasks {
		if task, ok := taskOf(tasks, line.Task); ok {
			fields.Tasks[i].Task = task.id
		}
	}
	for i, item := range fields.Blocked {
		if task, ok := taskOf(tasks, item.What); ok && item.What != "" {
			fields.Blocked[i].What = task.id
		}
	}
	return checkinreport.Clean(fields)
}

func reportFieldsRefusal(fields checkinreport.Report, tasks, hidden []reportTask) error {
	var missing []string
	for _, task := range hidden {
		named := func(said string) bool { return said == task.id }
		if slices.ContainsFunc(fields.Tasks, func(line checkinreport.TaskLine) bool { return named(line.Task) }) ||
			slices.ContainsFunc(fields.Blocked, func(item checkinreport.Blocked) bool { return named(item.What) }) {
			missing = append(missing, fmt.Sprintf("Not every reader of this issue may see task %s. Leave its line out.", task.id))
		}
	}
	if checkinreport.Empty(fields.Overall) {
		missing = append(missing, "The overall line is empty. Say in fields.overall whether the work meets its deadline.")
	}
	told := map[string]bool{}
	for _, line := range fields.Tasks {
		told[line.Task] = told[line.Task] || !checkinreport.Empty(line.Line)
	}
	for _, item := range fields.Blocked {
		told[item.What] = told[item.What] || !checkinreport.Empty(item.Cause)
		if item.What != "" && checkinreport.Empty(item.Cause) {
			missing = append(missing, fmt.Sprintf("The blocked item %q does not say what it waits for. Write it in its cause. "+
				"If you do not know the cause, say what you know and what you do to find it.", item.What))
		}
	}
	anyUnderWay := false
	for _, task := range tasks {
		if !task.underWay {
			continue
		}
		anyUnderWay = true
		if !told[task.id] {
			missing = append(missing, fmt.Sprintf("Task %s (%q) is under way and has no line. Write one in fields.tasks, "+
				"or name the task in fields.blocked if it waits.", task.id, task.name))
		}
	}
	if anyUnderWay && !slices.ContainsFunc(fields.Doing, func(item string) bool { return !checkinreport.Empty(item) }) {
		missing = append(missing, "Doing is empty while a task is under way. Say in fields.doing what is being made now, and your next step.")
	}
	if len(missing) == 0 {
		return nil
	}
	return core.InputErrorf("fields", apicode.InvalidInput, "the report is not written: %s", strings.Join(missing, " "))
}

var internalWords = []struct {
	form *regexp.Regexp
	what string
}{
	{regexp.MustCompile(`\b(?:[0-9a-f]*[0-9][0-9a-f]*[a-f][0-9a-f]*|[0-9a-f]*[a-f][0-9a-f]*[0-9][0-9a-f]*)\b`), "a commit or other hex id"},
	{regexp.MustCompile(`\b\w+_\w+\b`), "a name with an underscore"},
	{regexp.MustCompile(`\b[\w/-]+\.(?:rs|py|go|ts|js|v|md|json|sh|yaml|yml|toml|sql|txt)\b`), "a file name"},
	{regexp.MustCompile(`(?i)\b(?:implementer|reviewer|tester|planner|architect|helper)-\d+\b`), "an agent's name"},
	{regexp.MustCompile(`\b[A-Z][A-Z0-9]+-\d+\b`), "an issue key"},
	{regexp.MustCompile("`[^`]+`"), "text in backticks"},
}

var wellKnownKeys = regexp.MustCompile(`^(?:SHA|UTF|ISO|RFC|AES|TLS|HTTP|IPV|MD)-`)

func words(text string) int { return len(strings.Fields(text)) }

func reportAdvice(issueKey, person string, fields checkinreport.Report, tasks []reportTask) []string {
	var advice []string
	for _, part := range []struct {
		name  string
		items []string
	}{{"Finished", fields.Finished}, {"Doing", fields.Doing}, {"From you", fields.FromYou}} {
		if len(part.items) > itemLimit {
			advice = append(advice, fmt.Sprintf("%s has %d items. Name at most %d.", part.name, len(part.items), itemLimit))
		}
		for i, item := range part.items {
			if n := words(checkinreport.Words(item)); n > itemWordLimit {
				advice = append(advice, fmt.Sprintf("Item %d of %s has %d words. Keep each item short.", i+1, part.name, n))
			}
		}
	}
	top := append(append(append([]string{fields.Overall}, fields.Finished...), fields.Doing...), fields.FromYou...)
	for _, item := range fields.Blocked {
		top = append(top, item.Cause)
	}
	for i := range top {
		top[i] = checkinreport.Words(top[i])
	}
	if n := words(strings.Join(top, " ")); n > reportWordLimit {
		advice = append(advice, fmt.Sprintf("The part above the task lines has %d words. The reminder asks for under %d.", n, reportWordLimit))
	}
	lines := make([]string, 0, len(fields.Tasks))
	for _, line := range fields.Tasks {
		shown := checkinreport.Words(line.Line)
		lines = append(lines, shown)
		if n := words(shown); n > taskLineWordLimit {
			advice = append(advice, fmt.Sprintf("The line of %s has %d words. Keep each task line short.", line.Task, n))
		}
	}
	text := strings.Join(append(top, lines...), " ")
	seen := map[string]bool{}
	for _, internal := range internalWords {
		for _, found := range internal.form.FindAllString(text, -1) {
			if len(found) < 7 && internal.what == "a commit or other hex id" || internal.what == "an issue key" && (found == issueKey || wellKnownKeys.MatchString(found)) {
				continue
			}
			if bare := strings.Trim(found, "`"); !seen[found] && !seen[bare] {
				seen[found] = true
				advice = append(advice, fmt.Sprintf("%q is %s. %s may not know it: say what it is or does.", found, internal.what, person))
			}
		}
	}
	for _, task := range tasks {
		if strings.ContainsAny(task.id, "-_") && !seen[task.id] && regexp.MustCompile(`(?i)(?:^|[^\w-])`+regexp.QuoteMeta(task.id)+`(?:$|[^\w-])`).MatchString(text) {
			seen[task.id] = true
			advice = append(advice, fmt.Sprintf("%q is a task id. %s sees task names, not ids: say what it does.", task.id, person))
		}
	}
	for _, line := range fields.Tasks {
		switch task, ok := taskOf(tasks, line.Task); {
		case !ok:
			advice = append(advice, fmt.Sprintf("\"Task %s\" is no task of this issue. Its line shows under that word.", line.Task))
		case !task.underWay:
			advice = append(advice, fmt.Sprintf("\"Task %s\" is not under way. Its line shows anyway.", line.Task))
		}
	}
	return advice
}
