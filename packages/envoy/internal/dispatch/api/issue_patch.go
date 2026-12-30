package api

import (
	"context"

	"net/http"

	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) patchIssue(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.IssueAdmissionRecovery]) {
	var input core.UpdateIssueInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.answerIssueWrite(w, r, core.IssueWriteCall{Fields: input, Admission: recovery})
}

func (s *server) answerIssueWrite(w http.ResponseWriter, r *http.Request, call core.IssueWriteCall) {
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
	projectNeedsChange(r.Context(), s.Deps.Store.Pool, written.NeedsChange)
	core.WriteJSON(w, http.StatusOK, displaymodel.WithAdvice(core.IssuePatchAnswer{Issue: written.Issue, NeedsChange: written.NeedsChange,
		AdmissionChecked: call.Fields.CheckAdmission}, written.Advice))
}

func projectNeedsChange(ctx context.Context, q store.Queryer, change *core.IssueNeedsChange) {
	if change == nil || !core.ViewerHidesRows(ctx) || (len(change.Added) == 0 && len(change.Removed) == 0) {
		return
	}
	keys := append(slices.Clone(change.Added), change.Removed...)
	drop := core.WithheldIssueKeys(ctx, q, keys)
	change.Added = slices.DeleteFunc(slices.Clone(change.Added), drop)
	change.Removed = slices.DeleteFunc(slices.Clone(change.Removed), drop)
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
	core.WriteJSON(w, http.StatusOK, core.RecipientJSON{Body: reply, Recipients: s.WriteRecipients(ctx, point.EventIDs)})
}
