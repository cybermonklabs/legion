package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const relatedExcludeLimit = 50

func (s *server) getRelated(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	keywordsOnly, present, valid := core.ParseQueryBool(query, "keywords_only", false, true)
	if present && !valid {
		core.WriteError(w, r, apicode.InvalidQuery, "keywords_only must be true or false")
		return
	}
	request := core.RelatedRequest{
		Title:         query.Get("title"),
		Text:          query.Get("text"),
		ExcludeIssue:  query.Get("exclude_issue"),
		ExcludeIssues: query["exclude_issues"],
		KeywordsOnly:  keywordsOnly,
	}
	if length := text.Units16(request.CheckText()); length > contracts.SearchQueryMax {
		tooLong := core.CapExceededError("title and text", length, contracts.SearchQueryMax)
		core.WriteError(w, r, tooLong.Code, tooLong.Message+"; send a longer text with POST")
		return
	}
	s.answerRelated(w, r, request, false)
}

func (s *server) postRelated(w http.ResponseWriter, r *http.Request) {
	var request core.RelatedRequest
	if err := core.DecodeJSON(r, &request); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if length := text.Units16(request.Title); length > contracts.IssueTitleMax {
		core.CapExceeded(w, r, "title", length, contracts.IssueTitleMax)
		return
	}
	s.answerRelated(w, r, request, true)
}

func (s *server) answerRelated(w http.ResponseWriter, r *http.Request, request core.RelatedRequest, question bool) {
	project := r.PathValue("key")
	if !core.ProjectKeyPattern.MatchString(project) {
		core.WriteError(w, r, apicode.InvalidProject, core.ProjectKeyProblem("key", project))
		return
	}
	viewer, err := s.CallerViewer(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !slices.Contains(viewer.Sees, project) {
		s.WriteHandlerError(w, r, core.ErrProjectNotFound())
		return
	}
	request.ExcludeIssue = strings.TrimSpace(request.ExcludeIssue)
	if request.ExcludeIssue != "" {
		if err := s.requireProjectIssue(r, project, request.ExcludeIssue); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	excluded := make([]string, 0, len(request.ExcludeIssues))
	for _, key := range request.ExcludeIssues {
		if key = strings.TrimSpace(key); key != "" {
			excluded = append(excluded, key)
		}
	}
	if err := s.requireProjectIssues(r, project, excluded); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	suggestions := s.RelatedCheck(r.Context(), core.RelatedInput{
		Project:       project,
		Text:          request.CheckText(),
		Title:         request.Title,
		ExcludeIssue:  request.ExcludeIssue,
		ExcludeIssues: excluded,
		KeywordsOnly:  request.KeywordsOnly,
		Question:      question,
		Trees:         core.WantsDisplayTrees(r),
		Viewer:        fixedRelatedViewer(viewer),
	})
	routing.WriteJSON(w, http.StatusOK, suggestions)
}

func (s *server) requireProjectIssue(r *http.Request, project, key string) error {
	if !text.IsIssueKey(key) {
		return core.Errorf(apicode.ExcludeIssueInput, "exclude_issue %q is not an issue key", key)
	}
	var issueProject string
	err := s.Deps.Store.Pool.QueryRow(r.Context(), `select project_key from issues where key = $1`, key).Scan(&issueProject)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && issueProject != project && !core.ProjectSeen(r.Context())(issueProject) {
		return core.Errorf(apicode.ExcludeIssueInput, "exclude_issue issue %s not found", key)
	}
	if err != nil {
		return err
	}
	if issueProject != project {
		return core.Errorf(apicode.ExcludeIssueInput, "exclude_issue %s is not an issue of project %s", key, project)
	}
	return nil
}

func (s *server) requireProjectIssues(r *http.Request, project string, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	if len(keys) > relatedExcludeLimit {
		return core.Errorf(apicode.ExcludeIssueInput,
			"exclude_issues takes at most %d issues; %d were sent", relatedExcludeLimit, len(keys))
	}
	for _, key := range keys {
		if !text.IsIssueKey(key) {
			return core.Errorf(apicode.ExcludeIssueInput, "exclude_issues %q is not an issue key", key)
		}
	}
	var missing []string
	if err := s.Deps.Store.Pool.QueryRow(r.Context(), `
		select coalesce(array_agg(k.key order by k.ordinality), '{}')
		  from unnest($1::text[]) with ordinality k(key, ordinality)
		 where not exists (select 1 from issues i where i.key = k.key and i.project_key = $2)
	`, keys, project).Scan(&missing); err != nil {
		return err
	}
	if len(missing) > 0 {
		return core.Errorf(apicode.ExcludeIssueInput,
			"exclude_issues %s is not an issue of project %s", missing[0], project)
	}
	return nil
}

const relatedChecksReportQuery = `
with checks as (
  select source_kind, outcome, search, reason, keyword_ms, total_ms
    from related_checks
   where ($1::text[] is null or project_key = any($1))
     and ($2::timestamptz is null or created_at >= $2)
     and ($3::timestamptz is null or created_at < $3)
     and ($4::text is null or source_kind = $4)
)
select
  (select count(*) from checks),
  (select coalesce(jsonb_object_agg(source_kind, n), '{}') from (select source_kind, count(*) as n from checks group by 1) c),
  (select coalesce(jsonb_object_agg(outcome, n), '{}') from (select outcome, count(*) as n from checks group by 1) c),
  (select coalesce(jsonb_object_agg(mode, n), '{}') from (select coalesce(search, 'not_made') as mode, count(*) as n from checks group by 1) c),
  (select coalesce(jsonb_object_agg(reason, n), '{}') from (select reason, count(*) as n from checks where reason is not null group by 1) c),
  (select count(*) from checks where outcome in ('found', 'none')),
  (select count(*) from checks where reason = 'timeout'),
  count(keyword_ms), percentile_disc(0.5) within group (order by keyword_ms),
  percentile_disc(0.95) within group (order by keyword_ms), max(keyword_ms), count(*) filter (where keyword_ms > 300),
  count(total_ms), percentile_disc(0.5) within group (order by total_ms),
  percentile_disc(0.95) within group (order by total_ms), max(total_ms), count(*) filter (where total_ms > 300)
from checks`

const relatedChecksOffersQuery = `
select count(distinct ws.source_ask_id)
  from write_suggestions ws
  left join issues i on i.key = ws.source_issue_key
  left join artifacts a on a.id = ws.source_artifact_id
 where ws.role = 'other_project'
   and ($1::text[] is null or coalesce(i.project_key, a.project_key) = any($1))
   and ($2::timestamptz is null or ws.created_at >= $2)
   and ($3::timestamptz is null or ws.created_at < $3)
   and ($4::text is null or ws.source_kind = $4)`

var relatedSourceKinds = map[string]bool{"issue": true, "ask": true, "decision_block": true}

var (
	RelatedCheckOutcomes    = []string{core.RelatedFound, core.RelatedNone, core.RelatedNotMade}
	RelatedCheckSearchModes = []string{core.RelatedMeaningAndKeywords, core.RelatedKeywordsOnly}
)

var RelatedCheckReasons = []string{
	core.RelatedReasonBlankText, core.RelatedReasonTimeout, core.RelatedReasonCancelled, core.RelatedReasonSearchFailed,
	core.RelatedReasonAlreadyExists, core.RelatedReasonProjectUnresolved, core.RelatedReasonNoEmbedder, core.RelatedReasonMeaningTimeout,
	core.RelatedReasonEmbedFailed, core.RelatedReasonMeaningFailed, core.RelatedReasonKeywordsRequested, core.RelatedReasonTooManyBlocks,
}

func (s *server) getRelatedChecks(w http.ResponseWriter, r *http.Request) {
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
	if err := s.relatedChecksReportOf(r.Context(), &report, projects); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, report)
}

func (s *server) relatedChecksReportOf(ctx context.Context, report *model.RelatedChecksReport, projects []string) error {
	keyword, total := &report.KeywordMS, &report.TotalMS
	if err := s.Deps.Store.Pool.QueryRow(ctx, relatedChecksReportQuery,
		projects, report.From, report.To, report.SourceKind,
	).Scan(
		&report.Total, &report.BySourceKind, &report.ByOutcome, &report.BySearch, &report.ByReason,
		&report.Completed, &report.SkippedForTime,
		&keyword.Count, &keyword.P50, &keyword.P95, &keyword.Max, &keyword.Over300MS,
		&total.Count, &total.P50, &total.P95, &total.Max, &total.Over300MS,
	); err != nil {
		return err
	}
	return s.Deps.Store.Pool.QueryRow(ctx, relatedChecksOffersQuery,
		projects, report.From, report.To, report.SourceKind,
	).Scan(&report.OtherProjectOffers)
}
