package asks

import (
	"fmt"
	"net/http"

	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var relatedSourceKinds = map[string]bool{"issue": true, "ask": true, "decision_block": true}

var (
	RelatedCheckOutcomes    = []string{searchkit.RelatedFound, searchkit.RelatedNone, searchkit.RelatedNotMade}
	RelatedCheckSearchModes = []string{searchkit.RelatedMeaningAndKeywords, searchkit.RelatedKeywordsOnly}
)

var RelatedCheckReasons = []string{
	searchkit.RelatedReasonBlankText, searchkit.RelatedReasonTimeout, searchkit.RelatedReasonCancelled, searchkit.RelatedReasonSearchFailed,
	searchkit.RelatedReasonAlreadyExists, searchkit.RelatedReasonProjectUnresolved, searchkit.RelatedReasonNoEmbedder, searchkit.RelatedReasonMeaningTimeout,
	searchkit.RelatedReasonEmbedFailed, searchkit.RelatedReasonMeaningFailed, searchkit.RelatedReasonKeywordsRequested, searchkit.RelatedReasonTooManyBlocks,
}

func (s *Server) getRelatedChecks(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	var report model.RelatedChecksReport
	var projects []string
	if project := strings.TrimSpace(query.Get("project")); project != "" {
		if !core.ProjectKeyPattern.MatchString(project) {
			core.WriteError(w, r, apicode.InvalidProject, core.ProjectKeyProblem("project", project))
			return
		}
		report.Project = &project
		projects = []string{project}
	}
	if kind := strings.TrimSpace(query.Get("source_kind")); kind != "" {
		if !relatedSourceKinds[kind] {
			core.WriteError(w, r, apicode.InvalidQuery, fmt.Sprintf("source_kind %q is not issue, ask or decision_block", kind))
			return
		}
		report.SourceKind = &kind
	}
	from, to, err := core.ParseOptionalWindow(query)
	if err != nil {
		core.WriteError(w, r, apicode.InvalidQuery, err.Error())
		return
	}
	report.From, report.To = from, to
	if err := asks.ReportRelatedChecksUnchecked(r.Context(), s.Deps.Store.Pool, &report, core.SeenProjects(r.Context(), projects)); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, report)
}
