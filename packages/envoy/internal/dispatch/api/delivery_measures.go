package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
)

type deliveryFlagsSource string

const deliveryFlagsSourceNone deliveryFlagsSource = "none"

type deliveryMeasuresResponse struct {
	Window      delivery.DeliveryWindowView    `json:"window"`
	ComputedAt  time.Time                      `json:"computed_at"`
	Measures    measures.Result                `json:"measures"`
	FlagsSource deliveryFlagsSource            `json:"flags_source"`
	UnownedP0   []delivery.UnownedIssue        `json:"unowned_p0"`
	Targets     measures.Targets               `json:"targets"`
	Status      measures.Status                `json:"status"`
	Freshness   delivery.DeliveryFreshnessView `json:"freshness"`
}

func (s *server) getDeliveryMeasures(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := r.URL.Query()
	from, to, err := parseDeliveryWindow(query)
	if err != nil {
		writeError(w, r, apicode.InvalidQuery, err.Error())
		return
	}
	settings, ok := s.deliverySettings(w, r)
	if !ok {
		return
	}
	population, err := s.readDeliveryPopulation(r.Context(), settings, from, to, query, false)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	population, err = s.projectDeliverySelection(r.Context(), population)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer, err := s.projectDeliveryMeasures(r.Context(), deliveryMeasuresCompute(settings, population, from, to, s.clock().Now().UTC()))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (d deliveryDerived) measuresPRs() []measures.PR {
	prs := make([]measures.PR, 0, len(d.rows))
	for _, row := range d.rows {
		view := row.view
		if !row.matches(d.selection, "") || view.CreatedAt == nil || view.MergedAt == nil {
			continue
		}
		prs = append(prs, measures.PR{
			ID: view.ID, CreatedAt: *view.CreatedAt, MergedAt: *view.MergedAt, FirstCommitAt: view.FirstCommitAt,
			DeployRunID: view.DeployRun, DeployedAt: view.DeployedAt, LeadTimed: view.LeadTimed != nil && *view.LeadTimed, Rework: view.Rework,
		})
	}
	return prs
}

func deliveryMeasuresCompute(settings delivery.DeliverySettings, pop deliveryPopulation, from, to, now time.Time) deliveryMeasuresResponse {
	return deliveryMeasuresOver(settings, pop, pop.derive(settings), from, to, now)
}

func deliveryMeasuresOver(settings delivery.DeliverySettings, pop deliveryPopulation, derived deliveryDerived, from, to, now time.Time) deliveryMeasuresResponse {
	applies := delivery.ProductionApplies(pop.windowRuns, pop.windowJobs, settings.Production()).Applies
	reached := map[int64]bool{}
	for _, apply := range applies {
		reached[apply.RunID] = true
	}
	runs := make([]measures.Run, len(pop.windowRuns))
	for i, run := range pop.windowRuns {
		runs[i] = measures.Run{
			ID: run.RunID, StartedAt: run.StartedAt, Conclusion: run.Conclusion,
			ReachedProduction: reached[run.RunID], ShippedPRs: pop.windowShipped[run.RunID],
		}
	}
	unowned := pop.unownedP0
	if unowned == nil {
		unowned = []delivery.UnownedIssue{}
	}
	result := measures.Compute(derived.measuresPRs(), runs, nil, measures.Window{From: from, To: to})
	return deliveryMeasuresResponse{
		Window:      delivery.DeliveryWindowView{From: from, To: to},
		ComputedAt:  now,
		Measures:    result,
		FlagsSource: deliveryFlagsSourceNone,
		UnownedP0:   unowned,
		Targets:     measures.DefaultTargets,
		Status:      measures.KPIStatus(result, len(unowned), measures.DefaultTargets),
		Freshness:   derived.freshness,
	}
}
