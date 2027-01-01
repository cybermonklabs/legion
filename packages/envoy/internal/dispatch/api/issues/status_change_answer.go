package issues

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) WriteStatusChangeAnswer(w http.ResponseWriter, r *http.Request, answer core.StatusChangeAnswer) {
	answer.Changed = s.projectStatusChange(r.Context(), answer.Issue.Key, &answer.Issue, answer.Changed)
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) projectStatusChange(ctx context.Context, named string, issue *model.Issue, changed []core.StatusChangeEntry) []core.StatusChangeEntry {
	if core.ContextAPIVersion(ctx) == core.ApiV1 {
		if issue != nil {
			issue.IssueEligibility = model.IssueEligibility{}
		}
		for _, entry := range changed {
			if entry.Issue != nil {
				entry.Issue.IssueEligibility = model.IssueEligibility{}
			}
		}
	}
	if (issue == nil && len(changed) == 0) || !core.ViewerHidesRows(ctx) {
		return changed
	}
	changed = slices.Clone(changed)
	var projection core.IssueKeyProjection
	if issue != nil {
		projection.Issue(issue)
		core.WithholdPriorities(ctx, &issue.Advances, &issue.AdvancesRevision)
	}
	keys := make([]string, 0, len(changed))
	for i := range changed {
		entry := &changed[i]
		keys = append(keys, entry.Key)
		projection.Fields = append(projection.Fields, &entry.Parent)
		if entry.Issue != nil {
			projection.Issue(entry.Issue)
			core.WithholdPriorities(ctx, &entry.Issue.Advances, &entry.Issue.AdvancesRevision)
		}
	}
	withheld := core.WithheldIssueKeys(ctx, s.Deps.Store.Pool, append(keys, projection.Keys()...))
	projection.Withhold(withheld)
	below, err := core.BelowHiddenIssues(ctx, s.Deps.Store.Pool, named)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: omit unverified issues from a status change's reply", "route", core.RouteName(ctx), "error", err)
	}
	return slices.DeleteFunc(changed, func(entry core.StatusChangeEntry) bool {
		answered := issue != nil && entry.Key == issue.Key
		return !answered && withheld(entry.Key) || entry.Key != named && (err != nil || below[entry.Key])
	})
}

// It shapes the handler's refusals and the keyed layer's (refuseStatusChangeKey); every other
func (s *Server) WriteStatusChangeRefusal(w http.ResponseWriter, r *http.Request, err error, changed []core.StatusChangeEntry) {
	if _, waited := apirefusal.WaitRefusalOf(r, err); waited && core.ViewerHidesRows(r.Context()) {
		changed = nil
	}
	changed = s.projectStatusChange(r.Context(), r.PathValue("key"), nil, changed)
	if changed == nil {
		changed = []core.StatusChangeEntry{}
	}
	if refused := core.FenceRefusal(r.Context()); refused != nil {
		err = refused
	}
	var conflict *core.ParentStatusConflict
	if errors.As(err, &conflict) {
		core.WriteBody(w, r, apicode.ParentStatusConflict, 0, func(name string) any {
			body := conflict.Body(name)
			return core.StatusChangeConflict{Code: body.Code, Error: body.Error, Issues: body.Issues, Changed: changed}
		})
		return
	}
	refused := &core.ErrorAnswer{Outer: w, HeaderForAPI: http.Header{}, Status: http.StatusOK}
	s.WriteHandlerError(refused, r, err)
	var body core.ErrorBody
	if decodeErr := json.Unmarshal(refused.Body.Bytes(), &body); decodeErr != nil {
		s.WriteStatusChangeRefusal(w, r, fmt.Errorf("read the refusal of a status change: %w", decodeErr), changed)
		return
	}
	if refused.Code == apicode.WriteConflict {
		body.Error = "another write of the dependency graph was in the way of this one; the changes that this answer lists stand. Send the request again to go on after them. If it has an expected_sequence and no Idempotency-Key, read the issue first and send its new last_seq"
	}
	maps.Copy(w.Header(), refused.HeaderForAPI)
	core.WriteBody(w, r, refused.Code, refused.CallStatus, func(name string) any {
		return core.StatusChangeRefusal{Code: name, Error: body.Error, Changed: changed}
	})
}

// refuseStatusChangeKey is the route's keyedRoute.refuse: a refusal the request-key layer decides
func (s *Server) RefuseStatusChangeKey(w http.ResponseWriter, r *http.Request, err error, recovery json.RawMessage) {
	var point core.StatusChangeRecovery
	if recovery != nil {
		if decodeErr := json.Unmarshal(recovery, &point); decodeErr != nil {
			s.WriteStatusChangeRefusal(w, r, fmt.Errorf("read the recovery point of a status change: %w", decodeErr), nil)
			return
		}
	}
	s.WriteStatusChangeRefusal(w, r, err, point.Changed)
}
