package checkins

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var checkInReportFormMissingRefusal = apicode.Refusal{Condition: apicode.CheckInMissing, Code: apicode.CheckInNotFound}

type checkInReportFormView struct {
	CheckInID string                  `json:"check_in_id" description:"The issue's check-in that is not removed."`
	Title     string                  `json:"title" description:"The issue's title."`
	Person    string                  `json:"person" description:"The login of the check-in's owner, the person who reads the report."`
	SessionID string                  `json:"session_id" description:"The agent session that the check-in names, the one session that sends its report."`
	State     string                  `json:"state" enum:"active,paused" description:"The check-in's state."`
	IssueOpen bool                    `json:"issue_open" description:"Whether the issue is open. A closed issue's check-in takes no report."`
	DueAt     time.Time               `json:"due_at" description:"The due time that a report sent now counts for: that of the newest reminder to the session, and before its first reminder the next due time."`
	ReportID  *string                 `json:"report_id" description:"The comment that is the check-in's report for due_at, or null while there is none. PATCH /api/v2/comments/{id} changes that report."`
	Tasks     []checkInReportFormTask `json:"tasks" description:"The tasks under way, in the order of the issue's tasks: the report gives each a line, or names it in blocked."`
}

type checkInReportFormTask struct {
	Task string `json:"task" description:"The task's id in the issue's plan, which fields.tasks[].task and fields.blocked[].what name."`
	Name string `json:"name" description:"The first line of the task's text in the plan, or empty where the plan gives none that the caller may read."`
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
	view := checkInReportFormView{
		CheckInID: row.ID, Title: title, Person: row.OwnerLogin, SessionID: row.SessionID, State: row.State,
		IssueOpen: row.IssueOpen, DueAt: checkins.ReportDue(row, reminded), Tasks: []checkInReportFormTask{},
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
	tasks, err := s.reportTasks(ctx, issueKey)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	for _, task := range tasks {
		if task.underWay {
			view.Tasks = append(view.Tasks, checkInReportFormTask{Task: task.id, Name: task.name})
		}
	}
	routing.WriteJSON(w, http.StatusOK, view)
}
