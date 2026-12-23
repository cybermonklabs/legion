package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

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
// check whose own write is a question (relatedInput.question), and relatedOtherProjectsBeforeFillSQL
// is the same read until meaning_vectors_fill has recorded itself done (meaningVectorsFilled). Each
// is one statement of its own, not an arm of the check's fused statement, and it searches by
// meaning alone. The keyword leg weighs each word against the document counts of one project
// (pickRelatedTerms counts them over that project's rows), so a word weighed against no corpus
// ranks nothing; a cosine needs no such counts.
//
// Its arm (relatedOtherProjectsArm) reads the copies of ask_part in meaning_vectors through the
// shared walk (searchMeaningVectorArmAt), as the ask arm of present search reads them: it walks the
// partition graph of each project the reach walks and reads exactly each project the reach reads
// exactly (relatedOtherProjectsReachOf), the projects the check's caller may read but the one that
// asks, and a walk that comes back short gives way to an exact read (exactWhenShort). Until the
// fill is done it reads every such project exactly, from embeddings (meaningVectorParams.beforeFill).
// So only copies a reader of the walked project may read take places in a walk, and the statement
// reads no partition of a project its caller may not read.
//
// Parameters: $1 to $7 the reach in meaningVectorParams' order from $1, the walked and exact
// projects of the arms every meaning statement holds (searchMeaningVectorArms) and the no-project
// flag, of which the leg reads the ask arm's; $8 the project that asks, $9 the question's
// embedding (a vector literal), $10 searchMeaningFloor, $11 the embedder's identity
// (embed.Embedder.Identity), $12 the acting credential (refs.VisibilityArg), $13 the caller's
// viewer (access.VisibilityArgument) and $14 contracts.SearchKindDepth. The vector at $9 and the
// identity at $11 are where the shared walk reads them, so the reach before them binds those three
// arms alone: every arm's reach (meaningVectorArmKinds), the vector forms' arms with them, would
// take $1 to $11.
//
// The candidates are searchWindowCandidates windows, as the same-project ask arm takes: one ask
// holds more than one window. The rows at or above searchMeaningFloor are then folded to the best
// window of each ask (distinct on), ordered by the score and cut to the depth every other leg is
// read to (contracts.SearchKindDepth).
//
// Columns: the owner (an issue's key, title and status, or an owning project document's id, slug
// and name), the project of the row, the document the ask stands on (its slug, its name and
// whether it is the issue's primary document, which the href reads), the ask's id, the ask's
// typed block while that block is a node of the reference graph (askBlockNodeSQL), and its cosine score.
var relatedOtherProjectsSQL, relatedOtherProjectsBeforeFillSQL = relatedOtherProjectsStatement(false), relatedOtherProjectsStatement(true)

// relatedOtherProjectsArm is the cross-project leg's arm over meaning_vectors: the ask arm's owners
// (meaningVectorAskOwners), read by the copy's owner_id, with the leg's tests inside the walk and
// the exact read, before their limits. A copy qualifies when its ask's project is the partition's
// (live, as the ask arm's), the ask is a question, somebody answered it and the answer carries
// text, the partition is of a project other than the one that asks ($8), one the check's caller
// may read now ($13, its viewer, access.ProjectClause), and the ask is no node reserved for its
// author that the check's acting credential is not (refs.VisibleKind), bound as the check's other
// statements bind it (relatedSearch), as one that proves no author. Whether somebody answered it
// and what the answer says are the ask's node's (asks.NodeStateOf, asks.NodeAnswerTextOf). The
// result does not include answer content.
//
// The project and author tests are written as searchPlanNeutral writes search's. The author test
// reads the ask's id through the copy's source row (`case when e.id is not null then k.id end`,
// which is k.id), so the planner tests it on a joined row and not on each ask its scan reads.
var relatedOtherProjectsArm = &meaningVectorArmKind{
	name: "other_project", kind: "ask_part", search: searchAskKind, exactWhenShort: true,
	selection: `k.id, k.issue_key,
         case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) end as owner_artifact_id,
         coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `) as artifact_id,
         ` + askBlockNodeSQL + ` as block_id,
         i.title as issue_title, i.status as issue_status, v.project_key as project,
         a.slug as owner_slug, a.name as owner_name, e.id as window_id`,
	reads: meaningVectorAskOwners(`v.owner_id::uuid`),
	live: func(credential string) string {
		return `coalesce(i.project_key, a.project_key) = v.project_key
     and k.kind = 'question' and ` + asks.NodeStateOf("k") + ` = '` + asks.StateAnswered + `'
     and btrim(coalesce(` + asks.NodeAnswerTextOf("k") + `, '')) <> ''
     and ` + searchPlanNeutral(refs.VisibleKind("ask", "(case when e.id is not null then k.id end)::text", credential))
	},
	readable: `v.project_key <> $8 and ` + searchPlanNeutral(access.ProjectClause("v.project_key", "$13")),
	filters:  func(searchWindow) string { return "" },
}

// relatedOtherProjectsStatement writes relatedOtherProjectsSQL, or with beforeFill
// relatedOtherProjectsBeforeFillSQL, at the ask arm's places in the reach of the arms every meaning
// statement holds (meaningVectorParams.arms). An ask arm missing from them stops the process here.
func relatedOtherProjectsStatement(beforeFill bool) string {
	p := meaningVectorParams{first: 1, arms: searchMeaningVectorArms, beforeFill: beforeFill}
	ask := meaningVectorAskArm
	if !slices.Contains(p.arms, ask) {
		panic("the cross-project leg binds the ask arm's reach, and the ask arm is not among searchMeaningVectorArms")
	}
	return `with q as materialized (select $8::text as asking_project),
` + meaningVectorGraphs(p) + searchMeaningVectorArmAt(relatedOtherProjectsArm, searchSince, 12, p.walked(ask), p.exact(ask), p.noProject(), p) + `best as (
  select distinct on (other_project_candidates.id) *, 1 - distance as r from other_project_candidates
   where 1 - distance >= $10
   order by other_project_candidates.id, r desc, window_id
)
select b.issue_key, b.issue_title, b.issue_status, b.owner_artifact_id::text, b.owner_slug, b.owner_name,
       b.project, ar.slug, ar.name, coalesce(ar.is_primary, false), b.id::text, b.block_id,
       b.r
  from best b
  left join artifacts ar on ar.id = b.artifact_id
 order by b.r desc, b.id
 limit $14
`
}

// relatedOtherProjectsArguments is what relatedOtherProjectsSQL binds for a check of project read
// for viewer, reach being its leg's (relatedOtherProjectsReachOf): the same credential and viewer
// as the check's other reads. The check has no credential proving its writer is the author of a
// reserved question.
func relatedOtherProjectsArguments(reach meaningVectorReach, vector []float32, project, identity string, viewer model.Viewer) []any {
	return append(reach.argumentsOf(searchMeaningVectorArms), project, embed.Literal(vector), searchMeaningFloor, identity,
		refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer), contracts.SearchKindDepth)
}

// relatedOtherProjectsReachOf reads, on q, how the cross-project leg of a check of project, read
// for viewer, reaches the other projects' copies of ask_part: as the ask arm of a search of every
// project viewer may read reaches them, with exact the bound of an exact read
// (meaningVectorReachOf), or until vectorsFilled, what meaningVectorsFilled answered, every one of
// them exactly (meaningVectorReachBeforeFill); and project, and the rows of no project, left out.
func relatedOtherProjectsReachOf(ctx context.Context, q store.Queryer, project string, viewer model.Viewer, exact int64, vectorsFilled bool) (meaningVectorReach, error) {
	scope := searchParameters{kinds: searchNoKind &^ (1 << searchAskKind), viewer: viewer}
	var reach meaningVectorReach
	var err error
	if vectorsFilled {
		reach, err = meaningVectorReachOf(ctx, q, scope, exact, func(string) bool { return true })
	} else {
		reach, err = meaningVectorReachBeforeFill(ctx, q, scope)
	}
	if err != nil {
		return meaningVectorReach{}, err
	}
	others := func(reached map[int][]string) map[int][]string {
		var kept map[int][]string
		for kind, projects := range reached {
			if projects = slices.DeleteFunc(projects, func(reached string) bool { return reached == project }); len(projects) > 0 {
				if kept == nil {
					kept = map[int][]string{}
				}
				kept[kind] = projects
			}
		}
		return kept
	}
	return meaningVectorReach{walked: others(reach.walked), exact: others(reach.exact), skipped: others(reach.skipped)}, nil
}

// relatedOtherProjects reads the answered questions of the other projects that stand closest in
// meaning to the text of a check whose write is a question. vector is the embedding the check has
// already made of that text, project is the project that asks, and identity is the embedder's own
// identity (embed.Embedder.Identity), which keeps the rows to the vectors of the one model: a
// vector another model wrote lives in another space, and its cosine distance to this one means
// nothing. viewer is the read the check made before it began (relatedInput.viewer), held to be a
// resolved one (requireSearchViewer); the reach and the statement bind instead what the check's
// caller sees read first in this leg's own transaction (snapshotViewerOf; beginSearchScan says
// why), so a question of a project the caller may not read in the snapshot the leg reads is no
// candidate. leg, nil for a caller that waits for no leg, is the check's record of this read, told
// once the read holds its meaning-search slot (crossProjectLeg.reading).
//
// It runs in a read transaction of its own (beginMeaningScan, rolled back at the end, since it
// writes nothing), under the settings, the bound and the connection check every other meaning
// query runs under (searchMeaningScan). It reads its reach in that transaction
// (relatedOtherProjectsReachOf), locks the partitions it walks, and, where a walked graph no longer
// matches the transaction's snapshot after the read, reads again with every project read exactly,
// as search's arms do (runMeaningSearch).
func (s *server) relatedOtherProjects(
	ctx context.Context, vector []float32, project, identity string, viewer model.Viewer, leg *crossProjectLeg,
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
	if leg != nil {
		leg.reading.Store(true)
	}
	// The test seam: a case holds this leg past its grace, in its slot as a read still running
	// holds it, or makes it fail, here (server beforeCrossProjectRead). Nothing but a test sets it.
	if s.beforeCrossProjectRead != nil {
		if err := s.beforeCrossProjectRead(ctx); err != nil {
			return nil, err
		}
	}
	// The fill's record is read on a pooled connection of its own, before the leg's transaction
	// takes its connection, as search reads it (runMeaningSearch).
	vectorsFilled := s.meaningVectorsFilled(ctx)
	tx, err := s.beginMeaningScan(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if ctx, viewer, err = snapshotViewerOf(ctx, tx); err != nil {
		return nil, err
	}
	reach, err := relatedOtherProjectsReachOf(ctx, tx, project, viewer, s.meaningVectorExactBound(), vectorsFilled)
	if err != nil {
		return nil, fmt.Errorf("read the projects the cross-project leg reaches: %w", err)
	}
	if err := lockMeaningVectorGraphs(ctx, tx, reach.walkedProjects()); err != nil {
		return nil, err
	}
	if err := s.applyMeaningStatementSettings(ctx, tx); err != nil {
		return nil, err
	}
	statement := relatedOtherProjectsSQL
	if !vectorsFilled {
		statement = relatedOtherProjectsBeforeFillSQL
	}
	results, err := relatedOtherProjectsRead(ctx, tx, statement, relatedOtherProjectsArguments(reach, vector, project, identity, viewer))
	if err == nil && meaningVectorGraphsMoved(ctx, tx, reach) {
		results, err = relatedOtherProjectsRead(ctx, tx, statement, relatedOtherProjectsArguments(meaningVectorReachExactly(reach), vector, project, identity, viewer))
	}
	return results, err
}

// relatedOtherProjectsRead runs statement, relatedOtherProjectsSQL or its form before the fill, on
// tx with arguments. Each row becomes one displaymodel.SearchResult of kind "ask". Owner.Project
// carries the project of the row for every row, an issue's as well as a project document's, so
// that a reader of the item knows which project answered the question; the shared scan
// (scanSearchRows) fills it for a document owner alone, and the items of the asking project keep
// that shape.
func relatedOtherProjectsRead(ctx context.Context, tx pgx.Tx, statement string, arguments []any) ([]displaymodel.SearchResult, error) {
	rows, err := tx.Query(ctx, statement, arguments...)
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
