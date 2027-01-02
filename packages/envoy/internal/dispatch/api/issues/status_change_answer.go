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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) WriteStatusChangeAnswer(w http.ResponseWriter, r *http.Request, answer core.StatusChangeAnswer) {
	routing.WriteJSON(w, http.StatusOK, projectedStatusChange(r.Context(), s.Database(), answer))
}

func projectedStatusChange(ctx context.Context, q store.Queryer, answer core.StatusChangeAnswer) core.StatusChangeAnswer {
	answer.Changed = projectStatusChange(ctx, q, answer.Issue.Key, &answer.Issue, answer.Changed)
	return answer
}

func projectStatusChange(ctx context.Context, q store.Queryer, named string, issue *model.Issue, changed []core.StatusChangeEntry) []core.StatusChangeEntry {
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
	var issues []*model.Issue
	if issue != nil {
		issues = append(issues, issue)
	}
	keys := make([]string, 0, len(changed))
	for i := range changed {
		entry := &changed[i]
		keys = append(keys, entry.Key)
		projection.Fields = append(projection.Fields, &entry.Parent)
		if entry.Issue != nil {
			issues = append(issues, entry.Issue)
		}
	}
	for _, answered := range issues {
		projection.Issue(answered)
		core.WithholdPriorities(ctx, &answered.Advances, &answered.AdvancesRevision)
	}
	core.WithholdHiddenAdvances(ctx, q, issues...)
	withheld := core.WithheldIssueKeys(ctx, q, append(keys, projection.Keys()...))
	projection.Withhold(withheld)
	below, err := core.BelowHiddenIssues(ctx, q, named)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: omit unverified issues from a status change's reply", "route", core.RouteName(ctx), "error", err)
	}
	return slices.DeleteFunc(changed, func(entry core.StatusChangeEntry) bool {
		answered := issue != nil && entry.Key == issue.Key
		return !answered && withheld(entry.Key) || entry.Key != named && (err != nil || below[entry.Key])
	})
}

const statusChangeConflict = "another write was in the way of this one; the changes that this answer lists stand. " +
	"Send the request again to go on after them. " +
	"If it has an expected_sequence and no Idempotency-Key, read the issue first and send its new last_seq"

// WriteStatusChangeRefusal answers a status change that err ended, and lists the changes that stand. The
// handler and the request's key (RefuseStatusChangeKey) refuse through it.
func (s *Server) WriteStatusChangeRefusal(w http.ResponseWriter, r *http.Request, err error, changed []core.StatusChangeEntry) {
	changed = projectStatusChange(r.Context(), s.Database(), r.PathValue("key"), nil, changed)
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
	if core.AnswersConflict(r, err) {
		err = core.ConflictRefusal(err, statusChangeConflict)
	}
	refused := &core.ErrorAnswer{Outer: w, HeaderForAPI: http.Header{}, Status: http.StatusOK}
	s.WriteHandlerError(refused, r, err)
	var body core.ErrorBody
	if decodeErr := json.Unmarshal(refused.Body.Bytes(), &body); decodeErr != nil {
		s.WriteStatusChangeRefusal(w, r, fmt.Errorf("read the refusal of a status change: %w", decodeErr), changed)
		return
	}
	if refused.Code == apicode.WriteConflict {
		body.Error = statusChangeConflict
	}
	maps.Copy(w.Header(), refused.HeaderForAPI)
	core.WriteBody(w, r, refused.Code, refused.CallStatus, func(name string) any {
		return core.StatusChangeRefusal{Code: name, Error: body.Error, Changed: changed}
	})
}

func (s *Server) RefuseStatusChangeKey(w http.ResponseWriter, r *http.Request, err error, point *core.StatusChangeRecovery) {
	var changed []core.StatusChangeEntry
	if point != nil {
		changed = point.Changed
	}
	s.WriteStatusChangeRefusal(w, r, err, changed)
}
