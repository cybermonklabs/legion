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

type projectDeliveryQuery struct {
	From *string `query:"from"`
	To   *string `query:"to"`
}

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

type projectDeliveryResponse struct {
	Project    string                      `json:"project"`
	Window     delivery.DeliveryWindowView `json:"window"`
	ComputedAt time.Time                   `json:"computed_at"`
	Telemetry  telemetryStatus             `json:"telemetry"`
	LeadTimes  []telemetry.LeadTime        `json:"lead_times" nullable:"false"`
	CIRuns     []telemetry.CIRun           `json:"ci_runs" nullable:"false"`
}

const ciRunWindow = "window"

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

func (s *server) projectTelemetryScope(w http.ResponseWriter, r *http.Request, project string) (telemetry.Scope, bool) {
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

func (s *server) logTelemetryReadFailure(ctx context.Context, route, project string, err error) {
	s.log().WarnContext(ctx, "dispatch: a project's telemetry read failed; the answer says telemetry failed",
		"route", route, "project", project, "error", err)
}
