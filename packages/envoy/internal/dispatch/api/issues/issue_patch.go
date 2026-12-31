package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

func (s *Server) patchIssue(w http.ResponseWriter, r *http.Request) {
	var input core.UpdateIssueInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.answerIssueWrite(w, r, core.IssueWriteCall{Fields: input})
}

func (s *Server) answerIssueWrite(w http.ResponseWriter, r *http.Request, call core.IssueWriteCall) {
	writer, err := s.RequestWriter(r, call.Fields.Actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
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
	core.WriteJSON(w, http.StatusOK, displaymodel.WithAdvice(core.IssuePatchAnswer{Issue: written.Issue, NeedsChange: written.NeedsChange,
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
	reply, err := core.ProjectKeptIssueAnswer(ctx, s.Deps.Store.Pool, r.PathValue("key"), http.StatusOK, []byte(point.Reply), apirefusal.V2)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reply, err = core.ProjectAdmissionLinks(ctx, s.Deps.Store.Pool, reply)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	eventIDs, err := s.VisibleIssueEventIDs(ctx, point.EventIDs, false)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.RecipientJSON{Body: reply, Recipients: s.WriteRecipients(ctx, eventIDs)})
}
