package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

func guardedUnsubscribeHandler(d *listenerDeps, logger *logging.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if d.dispatchPrincipal == "" || verifiedPrincipal(r) != d.dispatchPrincipal {
			writeJSONError(w, http.StatusForbidden, "only Dispatch can remove a subscription by pending event")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		var body listenerwire.GuardedUnsubscribeRequest
		if !decodeAPIBody(w, r, &body) {
			return
		}
		removal := store.DispatchInterestRemoval{
			OperationID:      body.OperationID,
			SessionID:        body.SessionID,
			Topics:           body.Topics,
			ScopeRevision:    body.ScopeRevision,
			InterestRevision: body.InterestRevision,
		}
		if !removal.Valid() {
			writeJSONError(w, http.StatusBadRequest, "the pending removal must name a session, both revisions and exact Dispatch subscriptions")
			return
		}

		ctx, cancel := clock.WithShownTimeout(d.clk(), r.Context(), listenerSendRequestBudget)
		defer cancel()
		proof, err := readDispatchReach(ctx, d, removal.SessionID)
		switch {
		case errors.Is(err, errDispatchReachNotFound):
			answerGuardedUnsubscribe(w, removal, false)
			return
		case err != nil:
			writeJSON(w, http.StatusNotFound, listenerwire.APIError{
				Code: listenerwire.CodeDispatchReachUnproved, Error: errDispatchReachUnread.Error(),
			})
			return
		case proof.view.SessionID != removal.SessionID || proof.view.Revision != removal.ScopeRevision:
			answerGuardedUnsubscribe(w, removal, false)
			return
		}
		sent := sentSeries(d.checkCounters.RecordWrites, "term", "unsubscribe")
		applied, err := d.registry.ApplyDispatchInterestRemoval(ctx, removal, proof.scopeGeneration, sent)
		if err != nil {
			writeGuardedUnsubscribeUnavailable(w, logger, err)
			return
		}
		if !applied {
			answerGuardedUnsubscribe(w, removal, false)
			return
		}

		rowRevision, err := d.consumers.repairGuardedUnsubscribe(ctx, d.registry, removal, proof.scopeGeneration)
		if err != nil {
			writeGuardedUnsubscribeUnavailable(w, logger, err)
			return
		}
		if rowRevision == 0 {
			answerGuardedUnsubscribe(w, removal, false)
			return
		}
		recordFollowedTopics(ctx, d, removal.SessionID, sent, logger)
		if d.beforeUnsubscribeAnswer != nil {
			d.beforeUnsubscribeAnswer(removal.SessionID)
		}
		current, err := readDispatchReach(ctx, d, removal.SessionID)
		switch {
		case errors.Is(err, errDispatchReachNotFound):
			answerGuardedUnsubscribe(w, removal, false)
		case err != nil:
			writeGuardedUnsubscribeUnavailable(w, logger, err)
		case current.view.SessionID != removal.SessionID || current.view.Revision != removal.ScopeRevision || current.scopeGeneration != proof.scopeGeneration:
			answerGuardedUnsubscribe(w, removal, false)
		case current.view.InterestRevision != rowRevision:
			writeGuardedUnsubscribeUnavailable(w, logger, errFilterOlderRow)
		default:
			answerGuardedUnsubscribe(w, removal, true)
		}
	}
}

func answerGuardedUnsubscribe(w http.ResponseWriter, removal store.DispatchInterestRemoval, applied bool) {
	writeJSON(w, http.StatusOK, listenerwire.GuardedUnsubscribeResponse{
		Applied:       applied,
		OperationID:   removal.OperationID,
		ScopeRevision: removal.ScopeRevision,
	})
}

func writeGuardedUnsubscribeUnavailable(w http.ResponseWriter, logger *logging.Logger, err error) {
	logger.Warn("listener could not confirm the pending subscription removal", slog.String("error", err.Error()))
	w.Header().Set("Retry-After", "1")
	writeJSONError(w, http.StatusServiceUnavailable, "the subscription removal could not be confirmed")
}

func (m *sessionDelivery) repairGuardedUnsubscribe(ctx context.Context, registry *store.Registry, removal store.DispatchInterestRemoval, generation string) (uint64, error) {
	if m == nil || m.consumers == nil {
		return 0, errNoSessionConsumers
	}
	unlock, err := m.locks.lockWithin(ctx, removal.SessionID)
	if err != nil {
		return 0, err
	}
	defer unlock()
	locked := bus.WithLockHeld(ctx)
	read := func(ctx context.Context) (store.Interest, uint64, bool, error) {
		return registry.AppliedDispatchInterestRemoval(ctx, removal, generation)
	}
	for range filterFenceAttempts {
		item, revision, applied, err := read(locked)
		if err != nil || !applied {
			return 0, err
		}
		_, outcome, err := m.storedFilterStep(locked, registry, removal.SessionID, filterAfterUnsubscribe,
			func(context.Context) ([]string, uint64, rebuildRead, error) {
				return item.Topics, revision, rebuildStored, nil
			})
		if err != nil {
			m.filterUnconfirmed(removal.SessionID)
			return 0, err
		}
		if outcome != filterWriteLanded && outcome != filterWriteSettled {
			m.filterUnconfirmed(removal.SessionID)
			return 0, errFilterNotWritten
		}
		_, newest, applied, err := read(locked)
		if err != nil || !applied {
			return 0, err
		}
		if newest == revision {
			return revision, nil
		}
	}
	m.filterUnconfirmed(removal.SessionID)
	return 0, errFilterOlderRow
}
