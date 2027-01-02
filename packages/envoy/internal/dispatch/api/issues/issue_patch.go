package issues

import (
	"context"

	"fmt"

	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const searchRoutePatchText = " `search_route` assigns the configured Search session. " +
	"Send it without `route`. A changed destination, a controller claim, or a claim change in progress returns " +
	"409 PRECONDITION_FAILED. An unavailable controller claim authority returns 503 ENVOY_UNAVAILABLE."

func (s *Server) patchIssue(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.IssueAdmissionRecovery]) {
	var input core.UpdateIssueInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.answerIssueWrite(w, r, core.IssueWriteCall{Fields: input, Admission: recovery})
}

func (s *Server) answerIssueWrite(w http.ResponseWriter, r *http.Request, call core.IssueWriteCall) {
	writer, err := s.RequestWriter(r, call.Fields.Actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if call.Gates != nil {
		if err := refuseDesignGateWriter(r.Context(), s.Deps.Store.Pool, writer, r.PathValue("key")); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		core.MarkReadCheckPassed(r.Context())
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
		apiform.WarnLoneCR(r.Context(), "labels", (*call.Fields.Labels)...)
	}
	if call.Fields.LabelsAdd != nil {
		apiform.WarnLoneCR(r.Context(), "labels_add", (*call.Fields.LabelsAdd)...)
	}
	if call.Fields.ExternalLinks != nil {
		for _, link := range *call.Fields.ExternalLinks {
			apiform.WarnLoneCR(r.Context(), "external_links.url", link.URL)
		}
	}
	call.Writer, call.Key = writer, r.PathValue("key")
	call.Outliving, call.AdviceRoute = core.OutlivingTheClient(r), core.RouteName(r.Context())
	written, err := issuekit.Of(s.Server).WriteIssue(r.Context(), call)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if written.AdmissionReply != nil {
		routing.WriteJSON(w, http.StatusOK, written.AdmissionReply)
		return
	}
	issuekit.ProjectWrittenIssue(r.Context(), s.Deps.Store.Pool, &written.Issue)
	routing.WriteJSON(w, http.StatusOK, displaymodel.WithAdvice(core.IssuePatchAnswer{Issue: written.Issue, NeedsChange: written.NeedsChange,
		AdmissionChecked: call.Fields.CheckAdmission}, written.Advice))
}

func (s *Server) replayIssueAdmission(w http.ResponseWriter, r *http.Request, point core.IssueAdmissionRecovery, _ []byte) {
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
	reply, err := core.ProjectKeptIssueAnswer(ctx, s.Deps.Store.Pool, r.PathValue("key"), http.StatusOK, []byte(point.Reply), refusalform.V2)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	eventIDs, err := s.visibleAdmissionEventIDs(ctx, point.EventIDs)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.RecipientJSON{Body: reply, Recipients: s.WriteRecipients(ctx, eventIDs)})
}

func (s *Server) visibleAdmissionEventIDs(ctx context.Context, ids []int64) ([]int64, error) {
	if !core.ViewerHidesRows(ctx) || len(ids) == 0 {
		return ids, nil
	}
	defer core.AuthTimeOf(ctx).Span()()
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
