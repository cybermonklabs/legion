package api

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// projectDeliveryQuery is GET /api/v2/projects/{key}/delivery's query: the window, read as the
// global delivery reads read theirs (parseDeliveryWindow).
type projectDeliveryQuery struct {
	// From is the window's start, RFC3339; absent it is seven days before To.
	From *string `query:"from"`
	// To is the window's end, RFC3339, exclusive; absent it is now.
	To *string `query:"to"`
}

// window is the query as parseDeliveryWindow reads a window: each bound the request gave, under
// its key, so a bound it gave empty is refused, as the global delivery reads refuse it, and not
// read as absent.
func (query projectDeliveryQuery) window() url.Values {
	window := url.Values{}
	if query.From != nil {
		window.Set("from", *query.From)
	}
	if query.To != nil {
		window.Set("to", *query.To)
	}
	return window
}

// projectDeliveryResponse is GET /api/v2/projects/{key}/delivery: the project's Delivery tab, each
// number as the telemetry store's views compute it, which Dispatch serves as it reads it. Both
// lists are empty where telemetry says the store was not read. The contracts package generates
// ProjectDeliveryResponse from this Go type (packages/contracts/scripts/gen-api.ts).
type projectDeliveryResponse struct {
	Project    string                      `json:"project"`
	Window     delivery.DeliveryWindowView `json:"window"`
	ComputedAt time.Time                   `json:"computed_at"`
	Telemetry  telemetryStatus             `json:"telemetry"`
	// LeadTimes are events.project_lead_times' rows for the window: one for each merge day and
	// one for the whole window.
	LeadTimes []telemetry.LeadTime `json:"lead_times" nullable:"false"`
	// CIRuns are events.project_ci_runs' window rows for the window: one for each repository,
	// workflow and event.
	CIRuns []telemetry.CIRun `json:"ci_runs" nullable:"false"`
}

// ciRunWindow is the period of an events.project_ci_runs row that covers the whole window.
const ciRunWindow = "window"

// getProjectDelivery answers GET /api/v2/projects/{key}/delivery: the project's lead times and
// its workflow runs over the window, read from the telemetry store as the caller may see them.
// Without a reader it reads nothing and answers telemetry not_configured; a failed read answers
// telemetry failed with its error, both with empty lists.
func (s *server) getProjectDelivery(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	from, to, err := parseDeliveryWindow(v2Query[projectDeliveryQuery](r).window(), s.clock().Now().UTC())
	if err != nil {
		writeError(w, r, apicode.InvalidQuery, err.Error())
		return
	}
	key := r.PathValue("key")
	scope, ok := s.projectTelemetryScope(w, r, key)
	if !ok {
		return
	}
	answer := projectDeliveryResponse{
		Project:   key,
		Window:    delivery.DeliveryWindowView{From: from.UTC(), To: to.UTC()},
		LeadTimes: []telemetry.LeadTime{},
		CIRuns:    []telemetry.CIRun{},
	}
	var readErr error
	if s.telemetry != nil {
		var leadTimes []telemetry.LeadTime
		var runs []telemetry.CIRun
		group, ctx := errgroup.WithContext(r.Context())
		group.Go(func() (err error) {
			leadTimes, err = s.telemetry.LeadTimes(ctx, scope, from, to)
			return err
		})
		group.Go(func() (err error) {
			runs, err = s.telemetry.CIRuns(ctx, scope, from, to)
			return err
		})
		if readErr = group.Wait(); readErr == nil {
			answer.LeadTimes = append(answer.LeadTimes, leadTimes...)
			for _, run := range runs {
				if run.Period == ciRunWindow {
					answer.CIRuns = append(answer.CIRuns, run)
				}
			}
		} else {
			s.logTelemetryReadFailure(r.Context(), "GET /api/v2/projects/{key}/delivery", key, readErr)
		}
	}
	answer.Telemetry = telemetryStatusOf(s.telemetry, readErr)
	answer.ComputedAt = s.clock().Now().UTC()
	WriteJSON(w, http.StatusOK, answer)
}

// projectTelemetryScope is the scope of a read of project's numbers for the request's viewer, or
// false once it has answered the request: 404 PROJECT_NOT_FOUND for a project that does not exist
// or that the viewer does not see (telemetryScope), alike, so the answer says nothing of which
// hidden projects exist. A project's Delivery and Pipeline reads both take it.
func (s *server) projectTelemetryScope(w http.ResponseWriter, r *http.Request, project string) (telemetry.Scope, bool) {
	// Ahead of the project check, which reads the pool too: a server with no store is answered
	// DATABASE_UNAVAILABLE rather than a read of a pool it does not have.
	if _, err := s.readyPool(); err != nil {
		s.writeHandlerError(w, r, err)
		return telemetry.Scope{}, false
	}
	if !s.requireProjectV2(w, r, project) {
		return telemetry.Scope{}, false
	}
	scope, err := s.telemetryScope(r.Context(), r, project)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return telemetry.Scope{}, false
	}
	return scope, true
}

// logTelemetryReadFailure logs a project's telemetry read that failed, which the route answers as
// telemetry failed rather than as an error, so the page shows the read's note in place of the
// numbers.
func (s *server) logTelemetryReadFailure(ctx context.Context, route, project string, err error) {
	s.log().WarnContext(ctx, "dispatch: a project's telemetry read failed; the answer says telemetry failed",
		"route", route, "project", project, "error", err)
}
