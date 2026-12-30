package api

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var relatedOtherProjectsSQL = `with ` + searchMeaningCandidates("other_project", `
  select k.id, k.issue_key,
         case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) end as owner_artifact_id,
         coalesce(k.artifact_id, k.block_artifact_id, `+store.CastableUUID(`k.anchor->>'artifact_id'`)+`) as artifact_id,
         `+askBlockNodeSQL+` as block_id,
         i.title as issue_title, i.status as issue_status,
         coalesce(i.project_key, a.project_key) as project,
         a.slug as owner_slug, a.name as owner_name,
         e.id as window_id,
         e.embedding <=> $1::vector as distance
    from embeddings e
    join asks k on k.id = `+windowItemUUID+`
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
   where e.kind = 'ask_part' and e.embedding is not null and e.model = $3
     and k.kind = 'question' and `+asks.NodeStateOf("k")+` = '`+asks.StateAnswered+`'
     and btrim(coalesce(`+asks.NodeAnswerTextOf("k")+`, '')) <> ''
     and coalesce(i.project_key, a.project_key) is not null
     and coalesce(i.project_key, a.project_key) <> $2
     and `+searchPlanNeutral(access.ProjectClause("coalesce(i.project_key, a.project_key)", "$7"))+`
     and `+searchPlanNeutral(refs.VisibleKind("ask", "(case when e.id is not null then k.id end)::text", "$6"))+``,
	"e.embedding <=> $1::vector", fmt.Sprint(searchWindowCandidates)) + `best as (
  select distinct on (other_project_candidates.id) *, 1 - distance as r from other_project_candidates
   where 1 - distance >= $4
   order by other_project_candidates.id, r desc, window_id
)
select b.issue_key, b.issue_title, b.issue_status, b.owner_artifact_id::text, b.owner_slug, b.owner_name,
       b.project, ar.slug, ar.name, coalesce(ar.is_primary, false), b.id::text, b.block_id,
       b.r
  from best b
  left join artifacts ar on ar.id = b.artifact_id
 order by b.r desc, b.id
 limit $5
`

func relatedOtherProjectsArguments(vector []float32, project, identity string, viewer model.Viewer) []any {
	return []any{embed.Literal(vector), project, identity, searchMeaningFloor, contracts.SearchKindDepth,
		refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer)}
}

func (s *server) relatedOtherProjects(
	ctx context.Context, vector []float32, project, identity string, viewer model.Viewer,
) ([]displaymodel.SearchResult, error) {
	if ctx.Value("v131-related-phases") != nil {
		ctx = context.WithValue(ctx, "v131-related-cross", true)
	}
	v131RelatedPhase(ctx, "cross_start", 0, nil)
	defer func() { v131RelatedPhase(ctx, "cross_return", 0, nil) }()
	if err := requireSearchViewer(viewer); err != nil {
		return nil, err
	}
	slot := relatedMeaningSlot{slots: s.meaningSearchSlots()}
	defer slot.release()
	v131RelatedPhase(ctx, "cross_slot_start", 0, nil)
	if err := slot.take(ctx); err != nil {
		v131RelatedPhase(ctx, "cross_slot_return", 0, err)
		return nil, err
	}
	v131RelatedPhase(ctx, "cross_slot_return", 0, nil)
	if s.beforeCrossProjectRead != nil {
		if err := s.beforeCrossProjectRead(ctx); err != nil {
			return nil, err
		}
	}
	v131RelatedPhase(ctx, "cross_begin_start", 0, nil)
	tx, err := s.beginMeaningScan(ctx)
	if err != nil {
		v131RelatedPhase(ctx, "cross_begin_return", 0, err)
		return nil, err
	}
	pid := tx.Conn().PgConn().PID()
	v131RelatedPhase(ctx, "cross_begin_return", pid, nil)
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	v131RelatedPhase(ctx, "cross_viewer_start", pid, nil)
	if ctx, viewer, err = snapshotViewerOf(ctx, tx); err != nil {
		v131RelatedPhase(ctx, "cross_viewer_return", pid, err)
		return nil, err
	}
	v131RelatedPhase(ctx, "cross_viewer_return", pid, nil)
	v131RelatedPhase(ctx, "cross_sql_start", pid, nil)
	rows, err := tx.Query(ctx, relatedOtherProjectsSQL, relatedOtherProjectsArguments(vector, project, identity, viewer)...)
	v131RelatedPhase(ctx, "cross_sql_return", pid, err)
	if err != nil {
		return nil, fmt.Errorf("search the answered questions of other projects: %w", err)
	}
	defer rows.Close()
	results := []displaymodel.SearchResult{}
	for rows.Next() {
		var issueKey, issueTitle, issueStatus, ownerArtifactID, ownerSlug, ownerName *string
		var slug, name, blockID *string
		var rowProject, id string
		var primary bool
		var rank float64
		if err := rows.Scan(
			&issueKey, &issueTitle, &issueStatus, &ownerArtifactID, &ownerSlug, &ownerName,
			&rowProject, &slug, &name, &primary, &id, &blockID, &rank,
		); err != nil {
			v131RelatedPhase(ctx, "cross_scan_failed", pid, err)
			return nil, fmt.Errorf("scan an answered question of another project: %w", err)
		}
		result := displaymodel.SearchResult{Kind: "ask", ID: id, Rank: rank}
		if issueKey != nil {
			result.Owner = model.SearchOwner{
				Kind:    "issue",
				Key:     *issueKey,
				Title:   deref(issueTitle),
				Status:  deref(issueStatus),
				Project: rowProject,
			}
		} else {
			result.Owner = model.SearchOwner{
				Kind:       "document",
				Project:    rowProject,
				Slug:       deref(ownerSlug),
				ArtifactID: deref(ownerArtifactID),
				Name:       deref(ownerName),
			}
		}
		if slug != nil {
			result.Artifact = &model.SearchArtifact{Slug: *slug, Name: deref(name)}
		}
		result.Href = searchHref(result.Kind, result.Owner, result.Artifact, primary, result.ID, blockID, nil, "")
		results = append(results, result)
	}
	err = rows.Err()
	v131RelatedPhase(ctx, "cross_rows_done", pid, err)
	if err != nil {
		return nil, fmt.Errorf("read the answered questions of other projects: %w", err)
	}
	return results, nil
}

func v131RelatedPhase(ctx context.Context, phase string, pid uint32, err error) {
	if ctx == nil {
		return
	}
	if note, ok := ctx.Value("v131-related-phases").(func(context.Context, string, uint32, error)); ok {
		note(ctx, phase, pid, err)
	}
}
