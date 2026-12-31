package issues

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) WriteStatusChangeAnswer(w http.ResponseWriter, r *http.Request, answer core.StatusChangeAnswer) {
	answer.Changed = s.projectStatusChange(r.Context(), answer.Issue.Key, &answer.Issue, answer.Changed)
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) WriteIssueStateAnswer(w http.ResponseWriter, r *http.Request, answer core.IssueStateAnswer) {
	answer.Changed = s.projectStatusChange(r.Context(), answer.Issue.Key, &answer.Issue, answer.Changed)
	core.WriteJSON(w, http.StatusOK, answer)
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
	keys := make([]*string, len(changed))
	fields := make([]**string, 0, 2+4*len(changed))
	lists := make([]*[]string, 0, 1+len(changed))
	if issue != nil {
		fields = append(fields, &issue.Parent, &issue.PriorityFrom)
		lists = append(lists, &issue.UnmetBlockers)
	}
	for i := range changed {
		entry := &changed[i]
		keys[i] = &entry.Key
		if issue == nil || entry.Key != issue.Key {
			fields = append(fields, &keys[i])
		}
		fields = append(fields, &entry.Parent)
		if entry.Issue != nil {
			fields = append(fields, &entry.Issue.Parent, &entry.Issue.PriorityFrom)
			lists = append(lists, &entry.Issue.UnmetBlockers)
		}
	}
	below, err := core.BelowHiddenIssues(ctx, s.Deps.Store.Pool, named)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: omit unverified issues from a status change's reply", "route", core.RouteName(ctx), "error", err)
	}
	core.ProjectIssueKeys(ctx, s.Deps.Store.Pool, lists, fields...)
	seen := make([]core.StatusChangeEntry, 0, len(changed))
	for i, entry := range changed {
		if keys[i] != nil && (entry.Key == named || err == nil && !below[entry.Key]) {
			seen = append(seen, entry)
		}
	}
	return seen
}

// It shapes the handler's refusals and the keyed layer's (refuseStatusChangeKey); every other
func (s *Server) WriteStatusChangeRefusal(w http.ResponseWriter, r *http.Request, err error, changed []core.StatusChangeEntry) {
	changed = s.projectStatusChange(r.Context(), r.PathValue("key"), nil, changed)
	if changed == nil {
		changed = []core.StatusChangeEntry{}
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
