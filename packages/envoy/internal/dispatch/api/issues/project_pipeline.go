package issues

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apiroute"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

const (
	projectPipelineDays        = 7
	projectPipelineSlowestJobs = 5
	projectPipelineFailingSpan = 24 * time.Hour
)

type ProjectPipelineQuery struct {
	At *string `query:"at"`
}

func (query ProjectPipelineQuery) atOr(now time.Time, parseRFC3339 func(string, string) (time.Time, error)) (time.Time, error) {
	if query.At == nil {
		return now, nil
	}
	return parseRFC3339("at", *query.At)
}

type projectPipelineResponse struct {
	Project     string                    `json:"project"`
	Days        []string                  `json:"days" nullable:"false"`
	ComputedAt  time.Time                 `json:"computed_at"`
	Telemetry   telemetry.TelemetryStatus `json:"telemetry"`
	CIRuns      []telemetry.CIRun         `json:"ci_runs" nullable:"false"`
	SlowestJobs []telemetry.CIJob         `json:"slowest_jobs" nullable:"false"`
	FailingJobs []telemetry.CIJob         `json:"failing_jobs" nullable:"false"`
	LeadTimes   []telemetry.LeadTime      `json:"lead_times" nullable:"false"`
}

func (s *ProjectPipeline) Get(w http.ResponseWriter, r *http.Request) {
	if !s.deps.RequireAuthenticated(w, r) {
		return
	}
	now := s.deps.Now().UTC()
	at, err := s.deps.Query(r).atOr(now, s.deps.ParseRFC3339)
	if err != nil {
		s.deps.WriteError(w, r, apicode.InvalidQuery, err.Error())
		return
	}
	at = at.UTC()
	key := r.PathValue("key")
	scope, ok := s.deps.ProjectTelemetryScope(w, r, key)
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
	if s.deps.Reader != nil {
		var runs []telemetry.CIRun
		var weekJobs, dayJobs []telemetry.CIJob
		var leadTimes []telemetry.LeadTime
		group, ctx := errgroup.WithContext(r.Context())
		group.Go(func() (err error) {
			runs, err = s.deps.Reader.CIRuns(ctx, scope, from, to)
			return err
		})
		group.Go(func() (err error) {
			weekJobs, err = s.deps.Reader.CIJobs(ctx, scope, from, to)
			return err
		})
		group.Go(func() (err error) {
			dayJobs, err = s.deps.Reader.CIJobs(ctx, scope, at.Add(-projectPipelineFailingSpan), at)
			return err
		})
		group.Go(func() (err error) {
			leadTimes, err = s.deps.Reader.LeadTimes(ctx, scope, from, to)
			return err
		})
		if readErr = group.Wait(); readErr == nil {
			answer.CIRuns = append(answer.CIRuns, runs...)
			answer.SlowestJobs = append(answer.SlowestJobs, slowestJobs(weekJobs)...)
			answer.FailingJobs = append(answer.FailingJobs, failingJobs(dayJobs)...)
			answer.LeadTimes = append(answer.LeadTimes, leadTimes...)
		} else {
			s.deps.LogReadFailure(r.Context(), "GET /api/v2/projects/{key}/pipeline", key, readErr)
		}
	}
	answer.Telemetry = telemetry.StatusOf(s.deps.Reader, readErr)
	answer.ComputedAt = now
	s.deps.WriteJSON(w, http.StatusOK, answer)
}

func slowestJobs(jobs []telemetry.CIJob) []telemetry.CIJob {
	timed := slices.DeleteFunc(slices.Clone(jobs), func(job telemetry.CIJob) bool { return job.P50Minutes == nil })
	slices.SortFunc(timed, func(a, b telemetry.CIJob) int {
		return cmp.Or(cmp.Compare(*b.P50Minutes, *a.P50Minutes), compareCIJobNames(a, b))
	})
	return timed[:min(len(timed), projectPipelineSlowestJobs)]
}

func failingJobs(jobs []telemetry.CIJob) []telemetry.CIJob {
	failing := slices.DeleteFunc(slices.Clone(jobs), func(job telemetry.CIJob) bool { return job.Failure == 0 })
	slices.SortFunc(failing, func(a, b telemetry.CIJob) int {
		return cmp.Or(cmp.Compare(b.Failure, a.Failure), compareCIJobNames(a, b))
	})
	return failing
}

func compareCIJobNames(a, b telemetry.CIJob) int {
	return cmp.Or(
		strings.Compare(a.Repository, b.Repository),
		strings.Compare(a.Workflow, b.Workflow),
		strings.Compare(a.Job, b.Job),
	)
}

type ProjectPipelineDeps struct {
	Reader                *telemetry.Reader
	Now                   func() time.Time
	Query                 func(*http.Request) ProjectPipelineQuery
	ParseRFC3339          func(string, string) (time.Time, error)
	ProjectTelemetryScope func(http.ResponseWriter, *http.Request, string) (telemetry.Scope, bool)
	RequireAuthenticated  apiroute.RequireAuthenticated
	WriteError            func(http.ResponseWriter, *http.Request, apicode.Code, string)
	WriteJSON             apiroute.WriteJSON
	LogReadFailure        func(context.Context, string, string, error)
}

type ProjectPipeline struct {
	deps ProjectPipelineDeps
}

func NewProjectPipeline(deps ProjectPipelineDeps) ProjectPipeline { return ProjectPipeline{deps: deps} }
