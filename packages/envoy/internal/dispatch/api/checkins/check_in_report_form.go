package checkins

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var checkInReportFormMissingRefusal = apicode.Refusal{Condition: apicode.CheckInMissing, Code: apicode.CheckInNotFound}

type checkInReportFormView struct {
	CheckInID string                  `json:"check_in_id" description:"The issue's check-in that is not removed."`
	Title     string                  `json:"title" description:"The issue's title."`
	Person    string                  `json:"person" description:"The name that people see of the check-in's owner, the person who reads the report, or the owner's login where that person has no name."`
	SessionID string                  `json:"session_id" description:"The agent session that the check-in names, the one session that sends its report."`
	State     string                  `json:"state" enum:"active,paused" description:"The check-in's state."`
	IssueOpen bool                    `json:"issue_open" description:"Whether the issue is open. A closed issue's check-in takes no report."`
	DueAt     time.Time               `json:"due_at" description:"The due time that a report sent now counts for: that of the newest reminder to the session, and before its first reminder the next due time."`
	ReportID  *string                 `json:"report_id" description:"The comment that is the check-in's report for due_at, or null while there is none. PATCH /api/v2/comments/{id} changes that report."`
	Tasks     []checkInReportFormTask `json:"tasks" description:"The tasks under way that every reader of the issue sees, in the order of the issue's tasks: the report gives each a line, or names it in blocked."`
	ThreadURL string                  `json:"thread_url" description:"The address of the check-in's thread, where the report goes and where the person asks."`
	Questions []checkInFormQuestion   `json:"questions" description:"Each reply that the check-in's owner wrote in its thread, not the comment that opens it, after the session's last comment there and that no comment answers, the newest five, oldest first: the overall line answers each."`
}

type checkInFormQuestion struct {
	ID   string `json:"id" description:"The comment's id."`
	URL  string `json:"url" description:"The comment's address in the check-in's thread."`
	Text string `json:"text" description:"The comment's text on one line. A text longer than 2,000 characters is cut at a space before that, and then ends with where the whole reply is."`
}

type checkInReportFormTask struct {
	Task      string              `json:"task" description:"The task's id in the issue's plan, which fields.tasks[].task and fields.blocked[].what name."`
	Name      string              `json:"name" description:"The first line of the task's text in the plan, or empty where the plan gives none that the caller may read."`
	StateFrom *issues.TimelineRun `json:"state_from" description:"The record that the task's state comes from: its newest run past planning that began. The issue's timeline (include=timeline) marks the same task under_way, as it is not done."`
}

var visibleCheckInOfIssue = checkins.RowFrom + ` where ci.issue_key = $2 and ci.state <> '` + model.CheckInStateRemoved + `' and ` +
	access.ProjectClause("i.project_key", access.ResolveArgumentSQL("$1"))

func (s *Server) readCheckInReportForm(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx, issueKey := r.Context(), r.PathValue("key")
	var reminded *time.Time
	var title string
	row, err := checkins.ScanRow(pool.QueryRow(ctx, `select `+checkins.RowColumns+`, `+checkins.RemindedDueSQL+`, i.title `+visibleCheckInOfIssue,
		credential, issueKey), &reminded, &title)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		err = findVisibleIssue(ctx, pool, issueKey, credential)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			err = missingCheckInIssue()
		case err == nil:
			core.MarkReadCheckPassed(ctx)
			err = core.Errorf(apicode.CheckInNotFound, "issue %s has no check-in", issueKey)
		}
	case err != nil:
		err = fmt.Errorf("read the check-in of %s: %w", issueKey, err)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.MarkReadCheckPassed(ctx)
	person, err := personName(ctx, pool, row.OwnerLogin)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	view := checkInReportFormView{
		CheckInID: row.ID, Title: title, Person: person, SessionID: row.SessionID, State: row.State,
		IssueOpen: row.IssueOpen, DueAt: checkins.ReportDue(row, reminded), Tasks: []checkInReportFormTask{},
		ThreadURL: checkins.ThreadURL(issueKey, row.ThreadID), Questions: []checkInFormQuestion{},
	}
	questions, err := checkins.OpenQuestions(ctx, pool, row.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	for _, question := range questions {
		view.Questions = append(view.Questions, checkInFormQuestion{ID: question.ID, URL: checkins.ThreadURL(issueKey, question.ID), Text: question.Text})
	}
	var report string
	err = pool.QueryRow(ctx, `select id::text from public.comments
		where check_in_id = $1 and check_in_due_at = $2 and deleted_at is null order by created_at, id limit 1`, row.ID, view.DueAt).Scan(&report)
	switch {
	case err == nil:
		view.ReportID = &report
	case !errors.Is(err, pgx.ErrNoRows):
		s.WriteHandlerError(w, r, fmt.Errorf("read the report of check-in %s: %w", row.ID, err))
		return
	}
	tasks, _, err := s.reportTasks(r, issueKey)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	for _, task := range tasks {
		if task.underWay {
			view.Tasks = append(view.Tasks, checkInReportFormTask{Task: task.id, Name: task.name, StateFrom: task.from})
		}
	}
	routing.WriteJSON(w, http.StatusOK, view)
}

// personName is the name that people see of login, or login where that person has none.
func personName(ctx context.Context, q core.Queryer, login string) (string, error) {
	name := login
	if err := q.QueryRow(ctx, `select coalesce((select nullif(btrim(name), '') from public.people where email = $1), $1)`, login).
		Scan(&name); err != nil {
		return "", fmt.Errorf("read the name of %s: %w", login, err)
	}
	return name, nil
}
