package api

import (
	"cmp"
	"net/http"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// The bounds of a project's Pipeline read: the UTC days it shows, ending on at's day, how many
// of the slowest jobs over them it lists, and how far before at it reads the failing jobs.
const (
	projectPipelineDays        = 7
	projectPipelineSlowestJobs = 5
	projectPipelineFailingSpan = 24 * time.Hour
)

// projectPipelineQuery is GET /api/v2/projects/{key}/pipeline's query.
type projectPipelineQuery struct {
	// At fixes the day the seven shown days end on and the end of the 24 hours the failing jobs
	// are read over, RFC3339; absent it is now.
	At *string `query:"at"`
}

// atOr is the query's at, or now where the request names none, read as parseOptionalRFC3339 reads
// a time: an at it gave empty is refused, not read as absent.
func (query projectPipelineQuery) atOr(now time.Time) (time.Time, error) {
	if query.At == nil {
		return now, nil
	}
	return parseRFC3339("at", *query.At)
}

// projectPipelineResponse is GET /api/v2/projects/{key}/pipeline: the project's Pipeline tab over
// the seven UTC days ending on at's day, each number as the telemetry store's views compute it,
// which Dispatch serves as it reads it, picking and ordering rows but computing none. Every list
// is empty where telemetry says the store was not read. The contracts package generates
// ProjectPipelineResponse from this Go type (packages/contracts/scripts/gen-api.ts).
type projectPipelineResponse struct {
	Project string `json:"project"`
	// Days are the shown days, YYYY-MM-DD, oldest first.
	Days       []string        `json:"days" nullable:"false"`
	ComputedAt time.Time       `json:"computed_at"`
	Telemetry  telemetryStatus `json:"telemetry"`
	// CIRuns are events.project_ci_runs' rows for the shown days: for each repository, workflow
	// and event, one for each day a run started on and one for the whole of them.
	CIRuns []telemetry.CIRun `json:"ci_runs" nullable:"false"`
	// SlowestJobs are the projectPipelineSlowestJobs rows of events.project_ci_jobs over the shown
	// days with the highest p50_minutes, highest first; a job with no timed result is left out.
	SlowestJobs []telemetry.CIJob `json:"slowest_jobs" nullable:"false"`
	// FailingJobs are the rows of events.project_ci_jobs over the 24 hours before at that hold a
	// failure, most failures first.
	FailingJobs []telemetry.CIJob `json:"failing_jobs" nullable:"false"`
	// LeadTimes are events.project_lead_times' rows for the shown days: one for each merge day
	// and one for the whole of them.
	LeadTimes []telemetry.LeadTime `json:"lead_times" nullable:"false"`
}

// getProjectPipeline answers GET /api/v2/projects/{key}/pipeline. Its clock is at (RFC3339,
// default now): the shown days end on at's UTC day, read whole, and the failing jobs are those of
// the 24 hours before at, so a test or a screenshot pins "today" to a fixture's day. Without a
// reader it reads nothing and answers telemetry not_configured; a failed read answers telemetry
// failed with its error, both with empty lists.
func (s *server) getProjectPipeline(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	now := s.clock().Now().UTC()
	at, err := v2Query[projectPipelineQuery](r).atOr(now)
	if err != nil {
		writeError(w, r, apicode.InvalidQuery, err.Error())
		return
	}
	at = at.UTC()
	key := r.PathValue("key")
	scope, ok := s.projectTelemetryScope(w, r, key)
	if !ok {
		return
	}
	from := time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1-projectPipelineDays)
	to := from.AddDate(0, 0, projectPipelineDays)
	answer := projectPipelineResponse{
		Project:     key,
		Days:        make([]string, 0, projectPipelineDays),
		CIRuns:      []telemetry.CIRun{},
		SlowestJobs: []telemetry.CIJob{},
		FailingJobs: []telemetry.CIJob{},
		LeadTimes:   []telemetry.LeadTime{},
	}
	for day := from; day.Before(to); day = day.AddDate(0, 0, 1) {
		answer.Days = append(answer.Days, day.Format(time.DateOnly))
	}
	var readErr error
	if s.telemetry != nil {
		var runs []telemetry.CIRun
		var weekJobs, dayJobs []telemetry.CIJob
		var leadTimes []telemetry.LeadTime
		group, ctx := errgroup.WithContext(r.Context())
		group.Go(func() (err error) {
			runs, err = s.telemetry.CIRuns(ctx, scope, from, to)
			return err
		})
		group.Go(func() (err error) {
			weekJobs, err = s.telemetry.CIJobs(ctx, scope, from, to)
			return err
		})
		group.Go(func() (err error) {
			dayJobs, err = s.telemetry.CIJobs(ctx, scope, at.Add(-projectPipelineFailingSpan), at)
			return err
		})
		group.Go(func() (err error) {
			leadTimes, err = s.telemetry.LeadTimes(ctx, scope, from, to)
			return err
		})
		if readErr = group.Wait(); readErr == nil {
			answer.CIRuns = append(answer.CIRuns, runs...)
			answer.SlowestJobs = append(answer.SlowestJobs, slowestJobs(weekJobs)...)
			answer.FailingJobs = append(answer.FailingJobs, failingJobs(dayJobs)...)
			answer.LeadTimes = append(answer.LeadTimes, leadTimes...)
		} else {
			s.logTelemetryReadFailure(r.Context(), "GET /api/v2/projects/{key}/pipeline", key, readErr)
		}
	}
	answer.Telemetry = telemetryStatusOf(s.telemetry, readErr)
	answer.ComputedAt = now
	WriteJSON(w, http.StatusOK, answer)
}

// slowestJobs are the projectPipelineSlowestJobs of jobs with the highest p50_minutes, highest
// first, each as the view served it; a job with no p50_minutes, none of whose results was timed,
// is left out.
func slowestJobs(jobs []telemetry.CIJob) []telemetry.CIJob {
	timed := slices.DeleteFunc(slices.Clone(jobs), func(job telemetry.CIJob) bool { return job.P50Minutes == nil })
	slices.SortFunc(timed, func(a, b telemetry.CIJob) int {
		return cmp.Or(cmp.Compare(*b.P50Minutes, *a.P50Minutes), compareCIJobNames(a, b))
	})
	return timed[:min(len(timed), projectPipelineSlowestJobs)]
}

// failingJobs are the jobs that hold a failure, most failures first, as the view served them.
func failingJobs(jobs []telemetry.CIJob) []telemetry.CIJob {
	failing := slices.DeleteFunc(slices.Clone(jobs), func(job telemetry.CIJob) bool { return job.Failure == 0 })
	slices.SortFunc(failing, func(a, b telemetry.CIJob) int {
		return cmp.Or(cmp.Compare(b.Failure, a.Failure), compareCIJobNames(a, b))
	})
	return failing
}

// compareCIJobNames orders two jobs by repository, workflow and job name, so jobs that tie on
// what a list ranks by keep one order from read to read.
func compareCIJobNames(a, b telemetry.CIJob) int {
	return cmp.Or(
		strings.Compare(a.Repository, b.Repository),
		strings.Compare(a.Workflow, b.Workflow),
		strings.Compare(a.Job, b.Job),
	)
}
