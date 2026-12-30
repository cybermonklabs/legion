package api

import (
	"context"

	"fmt"

	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const searchRoutePatchText = " `search_route` assigns the configured Search session. " +
	"Send it without `route`. A changed destination, a controller claim, or a claim change in progress returns " +
	"409 PRECONDITION_FAILED. An unavailable controller claim authority returns 503 ENVOY_UNAVAILABLE."

func (s *server) patchIssue(w http.ResponseWriter, r *http.Request) {
	var input core.UpdateIssueInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.answerIssueWrite(w, r, core.IssueWriteCall{Fields: input})
}

func (s *server) answerIssueWrite(w http.ResponseWriter, r *http.Request, call core.IssueWriteCall) {
	writer, err := s.RequestWriter(r, call.Fields.Actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if session := call.Fields.SearchRoute; session != nil {
		if call.Fields.Route != nil {
			core.WriteError(w, r, apicode.RouteInvalid, "route and search_route cannot both be set")
			return
		}
		route := "session:" + *session
		if _, err := model.ParseRoute(route); err != nil {
			core.WriteError(w, r, apicode.RouteInvalid, "search_route needs a session id")
			return
		}
		call.Fields.Route = &route
	}
	if call.Fields.Labels != nil {
		core.WarnOfALoneCR(r, "labels", (*call.Fields.Labels)...)
	}
	if call.Fields.LabelsAdd != nil {
		core.WarnOfALoneCR(r, "labels_add", (*call.Fields.LabelsAdd)...)
	}
	if call.Fields.ExternalLinks != nil {
		for _, link := range *call.Fields.ExternalLinks {
			core.WarnOfALoneCR(r, "external_links.url", link.URL)
		}
	}
	call.Writer, call.Key = writer, r.PathValue("key")
	call.Outliving, call.AdviceRoute = core.OutlivingTheClient(r), core.RouteName(r.Context())
	written, err := s.WriteIssue(r.Context(), call)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if written.AdmissionReply != nil {
		core.WriteJSON(w, http.StatusOK, written.AdmissionReply)
		return
	}
	core.ProjectWrittenIssue(r.Context(), s.Deps.Store.Pool, &written.Issue)
	core.WriteJSON(w, http.StatusOK, core.WithAdvice(core.IssuePatchAnswer{Issue: written.Issue, NeedsChange: written.NeedsChange,
		AdmissionChecked: call.Fields.CheckAdmission}, written.Advice))
}

func (s *server) replayIssueAdmission(w http.ResponseWriter, r *http.Request, point core.IssueAdmissionRecovery, _ []byte) {
	ctx := r.Context()
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !writer.ProvesProjectDaemon(point.Project) {
		s.WriteHandlerError(w, r, core.Errorf(apicode.StatusWriteNotPermitted, "only the issue project's daemon can recover its admission receipt"))
		return
	}
	reply, _, err := core.ProjectKeptIssueAnswer(ctx, s.Deps.Store.Pool, http.StatusOK, []byte(point.Reply))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reply, err = core.ProjectAdmissionLinks(ctx, s.Deps.Store.Pool, reply)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	eventIDs, err := s.visibleAdmissionEventIDs(ctx, point.EventIDs)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.RecipientJSON{Body: reply, Recipients: s.WriteRecipients(ctx, eventIDs)})
}

func (s *server) visibleAdmissionEventIDs(ctx context.Context, ids []int64) ([]int64, error) {
	if !core.ViewerHidesRows(ctx) || len(ids) == 0 {
		return ids, nil
	}
	viewer, _ := core.ViewerFrom(ctx)
	rows, err := s.Deps.Store.Pool.Query(ctx, `
		select e.id from unnest($1::bigint[]) with ordinality r(id, place)
		join events e on e.id = r.id
		where e.issue_key is not null and `+access.IssueProjectClause("e.issue_key", "$2")+`
		order by r.place`, ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read visible admission receipt events: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}
