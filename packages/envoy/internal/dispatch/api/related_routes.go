package api

import (
	"context"

	"fmt"
	"net/http"

	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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
	core.WriteJSON(w, http.StatusOK, report)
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
