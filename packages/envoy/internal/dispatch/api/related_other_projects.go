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

// relatedOtherProjectsSQL reads the answered questions of the other projects for a related-item
// check whose own write is a question (relatedInput.question). It is one statement of its own,
// not an arm of the check's fused statement, and it searches by meaning alone. The keyword leg
// weighs each word against the document counts of one project, which search_term_stats holds per
// project, so a word weighed against no corpus ranks nothing; a cosine needs no such counts.
//
// It reads the windows of embeddings of kind ask_part and joins asks as the same-project ask arm
// joins them (meaning_ask_candidates in search.go), then issues and artifacts for the owner. A
// row qualifies when the ask is a question, somebody answered it, the answer carries text, the ask
// belongs to another project than the one that asks, one the check's caller may read now ($6, its
// viewer, access.ProjectClause), and the ask is no node reserved for its author that the check's
// acting credential is not ($7, refs.VisibleKind), bound as the check's other statements bind it
// (relatedSearch), as one that proves no author. Whether somebody answered it and what the answer
// says are the ask's node's (asks.NodeStateOf, asks.NodeAnswerTextOf).
// The result does not include answer content.
// The project test has two parts, and the `is not null` part is necessary: `null <> $2` is unknown,
// so an ask that belongs to no project would drop out of the answer and nothing would say so.
//
// Those tests sit inside the candidate read, before its LIMIT. A short per-kind HNSW walk
// is reused when it covers all qualifying rows, or replaced by an exact sort otherwise
// (searchMeaningCandidates), so neither the index's graph nor a narrow filter can silently
// reduce the candidate set.
//
// The asks are joined as the statement joined them before it read the caller's access, and the
// answered tests stand beside the window's own in the select; the project and author tests are
// written as searchPlanNeutral writes search's, and the author test reads the ask's id through the
// joined window (`case when e.id is not null then k.id end`, which is k.id), so the planner tests
// it on a joined row and not on each ask its scan reads. Priced as passing half the rows, as they
// are written plain, the planner ran the author test's probe of graph_nodes for each ask before
// the answered test that keeps a handful, and read embeddings, artifacts and issues whole beside
// it - 3,027 shared buffers where the statement without the two tests read 171; written neutral
// but on the ask alone, it still probed graph_nodes for every ask, 2,588
// (TestTheProjectAccessTestsKeepEachStatementsPlan); and a subquery of the asks fenced with
// `offset 0` read asks whole where the vector order needed every table read through an index
// (TestTheCrossProjectQuestionStatementReadsTheHNSWIndex).
//
// The candidate CTE takes searchWindowCandidates windows, as the same-project ask arm does: one
// ask holds more than one window. The rows at or above searchMeaningFloor are then folded to the
// best window of each ask (distinct on), ordered by the score and cut to the depth every other
// leg is read to (contracts.SearchKindDepth).
//
// Parameters: $1 the question's embedding (a vector literal), $2 the project that asks, $3 the
// embedder's identity (embed.Embedder.Identity), $4 searchMeaningFloor, $5
// contracts.SearchKindDepth, $6 the caller's viewer (access.VisibilityArgument), $7 the acting
// credential (refs.VisibilityArg).
//
// Columns: the owner (an issue's key, title and status, or an owning project document's id, slug
// and name), the project of the row, the document the ask stands on (its slug, its name and
// whether it is the issue's primary document, which the href reads), the ask's id, the ask's
// typed block while that block is a node of the reference graph (askBlockNodeSQL), and its cosine score.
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
     and `+searchPlanNeutral(access.ProjectClause("coalesce(i.project_key, a.project_key)", "$6"))+`
     and `+searchPlanNeutral(refs.VisibleKind("ask", "(case when e.id is not null then k.id end)::text", "$7"))+``,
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

// relatedOtherProjects reads the answered questions of the other projects that stand closest in
// meaning to the text of a check whose write is a question. vector is the embedding the check has
// already made of that text, project is the project that asks, and identity is the embedder's own
// identity (embed.Embedder.Identity), which keeps the rows to the vectors of the one model: a
// vector another model wrote lives in another space, and its cosine distance to this one means
// nothing. viewer is what the check's caller may read now (relatedInput.viewer): a question of a
// project it may not read is no candidate.
//
// It runs in a read transaction of its own (beginMeaningScan, rolled back at the end, since it
// writes nothing), so it reads the index on the settings every other meaning query reads it on:
// searchMeaningScan says what each setting is for, and this statement needs
// hnsw.iterative_scan most of all, because its filters are narrow.
//
// Each row becomes one displaymodel.SearchResult of kind "ask". Owner.Project carries the project of the
// row for every row, an issue's as well as a project document's, so that a reader of the item
// knows which project answered the question; the shared scan (scanSearchRows) fills it for a
// document owner alone, and the items of the asking project keep that shape.
func (s *server) relatedOtherProjects(
	ctx context.Context, vector []float32, project, identity string, viewer model.Viewer,
) ([]displaymodel.SearchResult, error) {
	if err := requireSearchViewer(viewer); err != nil {
		return nil, err
	}
	// The cross-project read takes its own related slot within ctx, which ends at the grace.
	slot := relatedMeaningSlot{slots: s.meaningSearchSlots()}
	defer slot.release()
	if err := slot.take(ctx); err != nil {
		return nil, err
	}
	// The test seam: a case holds this leg past its grace, in its slot as a read still running
	// holds it, or makes it fail, here (server beforeCrossProjectRead). Nothing but a test sets it.
	if s.beforeCrossProjectRead != nil {
		if err := s.beforeCrossProjectRead(ctx); err != nil {
			return nil, err
		}
	}
	tx, err := s.beginMeaningScan(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// The acting credential, as relatedSearch binds it: the check holds no credential of its
	// writer's that proves an author, so a question reserved for its author is offered to nobody.
	rows, err := tx.Query(ctx, relatedOtherProjectsSQL,
		embed.Literal(vector), project, identity, searchMeaningFloor, contracts.SearchKindDepth, access.VisibilityArgument(viewer),
		refs.VisibilityArg(model.Actor{}))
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
		// The href of an ask, as the same-project ask rows build it. The query text is empty
		// because an ask's href holds none (searchHref writes it for a document alone), and the
		// matched block is nil because this leg ranks no block of the window it found: it offers
		// the ask, and a reader of the href lands on the ask or on its typed block.
		result.Href = searchHref(result.Kind, result.Owner, result.Artifact, primary, result.ID, blockID, nil, "")
		results = append(results, result)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the answered questions of other projects: %w", err)
	}
	return results, nil
}
