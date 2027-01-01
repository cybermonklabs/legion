package legion

import (
	"context"

	"net/http"
	"net/url"

	"strings"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func (s *Server) listProjectPlans(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	window, err := parsePlansWindow(query)
	if err != nil {
		core.WriteError(w, r, apicode.InvalidQuery, err.Error())
		return
	}
	filter, err := parsePlansFilter(query)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	finished, err := s.readProjectFinished(r.Context(), key, window, filter)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	read := model.ProjectPlans{Project: key, Issues: finished.Issues}
	if filter.Limit > 0 {
		read.Total, read.FinishedTotal = &finished.Total, &finished.FinishedTotal
	}
	if texttrees.Wanted(r) {
		core.WriteTreesJSON(w, r, ProjectPlansRead{
			Project: read.Project, Issues: finishedIssueReads(read.Issues), Total: read.Total, FinishedTotal: read.FinishedTotal,
		})
		return
	}
	routing.WriteJSON(w, http.StatusOK, read)
}

type finishedIssuesRead struct {
	Issues               []model.FinishedIssue
	Total, FinishedTotal int
}

// readProjectFinished checks that the caller sees the project and reads its finished issues in one
// snapshot, so an answer holds no issue written after the moment its access was checked.
func (s *Server) readProjectFinished(ctx context.Context, project string, window workflowstore.Window, filter workflowstore.PlansFilter) (finishedIssuesRead, error) {
	var read finishedIssuesRead
	err := legionkit.Of(s.Server).InReadSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, _, err := core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		if !core.ProjectSeen(ctx)(project) {
			return core.ErrProjectNotFound()
		}
		if _, err := s.LoadProject(ctx, tx, project); err != nil {
			return err
		}
		filter.VisibleProjects = core.SeenProjects(ctx, nil)
		read, err = projectFinishedIssues(ctx, tx, project, window, filter)
		return err
	})
	return read, err
}

func projectFinishedIssues(ctx context.Context, q store.Queryer, project string, window workflowstore.Window, filter workflowstore.PlansFilter) (finishedIssuesRead, error) {
	finished, err := workflowstore.ProjectPlans(ctx, q, project, window, filter)
	if err != nil {
		return finishedIssuesRead{}, err
	}
	facts, err := legionkit.PlanFactsOf(ctx, q, finished.Issues)
	if err != nil {
		return finishedIssuesRead{}, err
	}
	read := finishedIssuesRead{
		Issues:        make([]model.FinishedIssue, len(finished.Issues)),
		Total:         finished.Total,
		FinishedTotal: finished.FinishedTotal,
	}
	for index, issue := range finished.Issues {
		listed := model.FinishedIssue{
			Issue: issue.Issue, Title: issue.Title, ClosedAt: issue.ClosedAt, FailedSteps: issue.FailedSteps,
			PlanFacts: facts[index],
		}
		if len(listed.Plans) != 0 {
			listed.Plan = &listed.Plans[0]
		}
		if issue.StartedAt != nil && issue.EndedAt != nil && !issue.EndedAt.Before(*issue.StartedAt) {
			seconds := int64(issue.EndedAt.Sub(*issue.StartedAt) / time.Second)
			listed.DurationSeconds = &seconds
		}
		read.Issues[index] = listed
	}
	return read, nil
}

const projectPlansLimitMax = 100

func parsePlansWindow(query url.Values) (workflowstore.Window, error) {
	since, until, err := core.ParseWindow(core.WindowBound{Name: "since", Text: query.Get("since")}, core.WindowBound{Name: "until", Text: query.Get("until")})
	return workflowstore.Window{Since: since, Until: until}, err
}

func parsePlansFilter(query url.Values) (workflowstore.PlansFilter, error) {
	plannedOrRated, present, valid := apiform.QueryBool(query, "planned_or_rated", false, true)
	if present && !valid {
		return workflowstore.PlansFilter{}, core.Errorf(apicode.InvalidQuery, "planned_or_rated must be true or false")
	}
	filter := workflowstore.PlansFilter{PlannedOrRated: plannedOrRated}
	if raw := query.Get("limit"); strings.TrimSpace(raw) != "" {
		limit, err := core.ParseEventLimit(raw, projectPlansLimitMax)
		if err != nil {
			return workflowstore.PlansFilter{}, err
		}
		filter.Limit = limit
	}
	return filter, nil
}
