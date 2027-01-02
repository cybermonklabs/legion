package legion

import (
	"context"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"log/slog"
	"net/http"
)

// WithFencedWrite marks ctx as a write that the fence of project let through at epoch.
func WithFencedWrite(ctx context.Context, project string, epoch int64) context.Context {
	return context.WithValue(ctx, core.FencedWriteKey{}, &core.FencedWrite{Project: project, Epoch: epoch})
}

func (s *Server) FenceDaemonWrites(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	name := route.Method + " " + route.Pattern
	s.Hooks.RunBeforeFenceMount(name)
	if refuses := core.CallerKindFactsOf(route.Caller.Kind).FenceRefuses; refuses != nil {
		return requestkit.Of(s.Server).RefusingGate(route, refuses, handler)
	}
	admitted := s.RecordBorrowedSession(handler)
	judgedTransaction := func(ctx context.Context, outcome string, stale *legion.StaleEpochError) {
		requestkit.Of(s.Server).CountFenceCheck(requestkit.FenceCheckTransaction, outcome)
		if stale != nil {
			core.KeepFenceRefusal(ctx, stale)
			slog.Info(requestkit.LegionFenceRefusedMessage, "route", name, "project", stale.Project, "epoch", stale.Epoch, "named", stale.Epoch > 0,
				"fence", stale.Fence, "code", apicode.StaleEpoch.Name(), "check", requestkit.FenceCheckTransaction)
		}
	}
	return func(w http.ResponseWriter, r *http.Request) {
		project, daemon, err := requestkit.Of(s.Server).LegionDaemonProject(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !daemon {
			if len(r.Header.Values(contracts.LegionEpochHeader)) > 0 {
				requestkit.Of(s.Server).CountFenceCheck(requestkit.FenceCheckRequest, requestkit.CheckOutcomeIgnored)
			}
			handler(w, r)
			return
		}
		fence, err := legion.ReadFence(r.Context(), s.Deps.Store.Pool, project)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		epoch, named, err := requestkit.ParseLegionEpoch(r.Header, project)
		if err != nil {
			requestkit.Of(s.Server).CountFenceCheck(requestkit.FenceCheckRequest, requestkit.CheckOutcomeEpochInput)
			slog.Info(requestkit.LegionFenceRefusedMessage, "route", name, "project", project,
				"field_lines", len(r.Header.Values(contracts.LegionEpochHeader)), "fence", fence.Epoch, "code", apicode.EpochInput.Name())
			s.WriteHandlerError(w, r, err)
			return
		}
		outcome, refusal := requestkit.JudgeLegionEpoch(project, epoch, named, fence.Epoch)
		requestkit.Of(s.Server).CountFenceCheck(requestkit.FenceCheckRequest, outcome)
		if refusal != nil {
			slog.Info(requestkit.LegionFenceRefusedMessage, "route", name, "project", project, "epoch", epoch, "named", named,
				"fence", fence.Epoch, "code", refusal.Code.Name())
			if _, err := s.Deps.Store.Pool.Exec(store.WithSystemWork(r.Context()), `insert into delivery_rank_order_wakes (project_key) values ($1) on conflict do nothing`, project); err != nil {
				slog.Error("the broken fence staged nothing", "err", err)
			}
			s.WriteHandlerError(w, r, refusal)
			return
		}
		write := WithFencedWrite(r.Context(), project, epoch)
		fenced := r.WithContext(store.WithFenceStep(write, legion.TransactionStep(project, epoch, func(outcome string, stale *legion.StaleEpochError) {
			judgedTransaction(write, outcome, stale)
		}, s.FenceStepHooks)))
		s.Hooks.RunAfterFenceCheck()
		admitted(w, fenced)
	}
}
