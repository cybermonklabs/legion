package api

import (
	"context"
	"fmt"
	"slices"
	"strings"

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

// The cross-project leg reads the answered questions of the other projects for a related-item
// check whose own write is a question (relatedInput.question). Each of its reads is one statement
// of its own, not an arm of the check's fused statement, and it searches by meaning alone. The
// keyword leg weighs each word against the document counts of one project (pickRelatedTerms counts
// them over that project's rows), so a word weighed against no corpus ranks nothing; a cosine needs
// no such counts.
//
// Its arm (relatedOtherProjectsArm) reads the copies of ask_part in meaning_vectors as the ask arm
// of a search reads them. Once meaning_vectors_fill has recorded itself done (meaningVectorsFilled)
// with DISPATCH_MEANING_VECTOR_ARMS on, it runs as a meaning queue of its own over the asks of each
// project the check's caller may read but the one that asks (relatedOtherProjectsQueued), a search of
// several projects' items, on the leg's one connection, and relatedOtherProjectsBoundSQL reads back
// what its candidate statement answered. Otherwise relatedOtherProjectsBeforeFillSQL holds the arm
// inline and reads every such project exactly, from embeddings (searchMeaningVectorArmAt), with
// the reach of relatedOtherProjectsReachOf. A project is read only where the caller may read it, so
// the leg reads no copy of a project its caller may not read, and no copy of the project that asks.
//
// relatedOtherProjectsBeforeFillSQL's parameters: $1 to $7 the reach in meaningVectorParams' order
// from $1, the walked and exact projects of the arms every meaning statement holds
// (searchMeaningVectorArms) and the no-project flag, of which the leg reads the ask arm's exact
// projects; $8 the project that asks, $9 the question's embedding (a vector literal), $10
// searchMeaningFloor, $11 the embedder's identity (embed.Embedder.Identity), $12 the acting
// credential (refs.VisibilityArg), $13 the caller's viewer (access.VisibilityArgument) and $14
// contracts.SearchKindDepth. The vector at $9 and the identity at $11 are where the arm's reads
// read them, so the reach before them binds those three arms alone: every arm's reach
// (meaningVectorArmKinds), the vector forms' arms with them, would take $1 to $11.
//
// The candidates are searchWindowCandidates windows, as the same-project ask arm takes: one ask
// holds more than one window. The rows at or above searchMeaningFloor are then folded to the best
// window of each ask (relatedOtherProjectsProjection), ordered by the score and cut to the depth
// every other leg is read to (contracts.SearchKindDepth).
//
// Columns: the owner (an issue's key, title and status, or an owning project document's id, slug
// and name), the project of the row, the document the ask stands on (its slug, its name and
// whether it is the issue's primary document, which the href reads), the ask's id, the ask's
// typed block while that block is a node of the reference graph (askBlockNodeSQL), and its cosine score.
var relatedOtherProjectsBeforeFillSQL = relatedOtherProjectsStatement()

// relatedOtherProjectsBoundSQL is the leg's read of the rows its meaning queue's candidate statement
// answered, bound as jsonb at $1 in the meaning arms' row shape (meaningArmRow), cut to the depth at
// $2, contracts.SearchKindDepth.
var relatedOtherProjectsBoundSQL = `with ` + relatedOtherProjectsArm.name + ` as (
  select * from jsonb_to_recordset($1::jsonb) as a(` + meaningArmColumns + `)
)
` + relatedOtherProjectsAnswer("$2")

// relatedOtherProjectsArm is the cross-project leg's arm over meaning_vectors: the ask arm's owners
// (meaningVectorAskOwners), read by the copy's owner_id, with the leg's tests inside the walk and
// the exact read, before their limits. A copy qualifies when its ask's project is the partition's
// (live, as the ask arm's), the ask is a question, somebody answered it and the answer carries
// text, the partition is of a project the check's caller may read now (q's viewer,
// searchReadable), and the ask is no node reserved for its author that the check's acting
// credential is not (refs.VisibleKind), bound as the check's other statements bind it
// (relatedSearch), as one that proves no author. Whether somebody answered it and what the answer
// says are the ask's node's (asks.NodeStateOf, asks.NodeAnswerTextOf), read from graph_tuples. The
// result does not include answer content. Its slices are the ask graph's (store.MeaningGraphKinds),
// read as the ask arm reads them: a slice whose graph is not walkable is read exactly, and a walk
// that comes back short gives way to an exact read.
//
// The author test is written as searchPlanNeutral writes search's. It reads the ask's id through the
// copy's source row (`case when e.id is not null then k.id end`, which is k.id), so the planner tests
// it on a joined row and not on each ask its scan reads.
var relatedOtherProjectsArm = &meaningVectorArmKind{
	name: "other_project", kind: "ask_part", search: searchAskKind, exactWhenUnwalkable: true, exactWhenShort: true,
	graph: meaningGraphKind("ask"), relations: []string{"asks", "issues", "artifacts", "projects", "document_blocks", "graph_tuples"},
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
	readable:   searchReadable("v.project_key"),
	filters:    func(searchWindow) string { return "" },
	projection: relatedOtherProjectsProjection,
}

// relatedOtherProjectsProjection is the leg's arm's rows in the meaning arms' row shape
// (meaningArmRow), which its candidate statement answers and its bound read reads back: each
// candidate at or above the floor ($10) at its ask's nearest window, scored as every meaning arm
// scores (searchMeaningSimilarity), its project the owner's.
const relatedOtherProjectsProjection = `other_project as (
  select distinct on (other_project_candidates.id) 'ask' as kind, 'meaning' as list, issue_key, owner_artifact_id, artifact_id,
         id::text, block_id, window_id, null::text[] as covers,
         issue_title, issue_status, project as owner_project, owner_slug, owner_name, null::timestamptz as updated_at,
         false as own, ` + searchMeaningSimilarity + ` as r
    from other_project_candidates where ` + searchMeaningSimilarity + ` >= $10
   order by other_project_candidates.id, r desc, window_id
),
`

// relatedOtherProjectsAnswer is what each of the leg's reads answers of its arm's rows
// (relatedOtherProjectsProjection): the asks by their score, cut to the depth at the parameter
// depth.
func relatedOtherProjectsAnswer(depth string) string {
	return `select b.issue_key, b.issue_title, b.issue_status, b.owner_artifact_id::text, b.owner_slug, b.owner_name,
       b.owner_project, ar.slug, ar.name, coalesce(ar.is_primary, false), b.id, b.block_id,
       b.r
  from other_project b
  left join artifacts ar on ar.id = b.artifact_id
 order by b.r desc, b.id::uuid
 limit ` + depth + `
`
}

// relatedOtherProjectsStatement writes relatedOtherProjectsBeforeFillSQL at the ask arm's places in
// the reach of the arms every meaning statement holds (meaningVectorParams.arms). Its q names the
// project that asks, which no part of it reads, since its reach leaves that project out, and gives
// it its type. An ask arm missing from them stops the process here.
func relatedOtherProjectsStatement() string {
	p := meaningVectorParams{first: 1, arms: searchMeaningVectorArms}
	ask := meaningVectorAskArm
	if !slices.Contains(p.arms, ask) {
		panic("the cross-project leg binds the ask arm's reach, and the ask arm is not among searchMeaningVectorArms")
	}
	// The arm's projection ends its CTE with a comma, since an item's candidate statement writes a
	// CTE after it (meaningArmsUnreadSQL); here the answer follows it.
	arm := searchMeaningVectorArmAt(relatedOtherProjectsArm, searchSince, 12, p.exact(ask), p.noProject(), p)
	return `with q as materialized (select $8::text as asking_project, $13::jsonb as viewer),
` + meaningVectorGraphs(p) + strings.TrimSuffix(arm, ",\n") + "\n" + relatedOtherProjectsAnswer("$14")
}

// relatedOtherProjectsArguments is what relatedOtherProjectsBeforeFillSQL binds for a check of
// project read for viewer, reach being its leg's (relatedOtherProjectsReachOf): the same credential
// and viewer as the check's other reads. The check has no credential proving its writer is the
// author of a reserved question.
func relatedOtherProjectsArguments(reach meaningVectorReach, vector []float32, project, identity string, viewer model.Viewer) []any {
	return append(reach.argumentsOf(searchMeaningVectorArms), project, embed.Literal(vector), searchMeaningFloor, identity,
		refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer), contracts.SearchKindDepth)
}

// relatedOtherProjectsScope is the search whose ask arm reaches what the leg reads for viewer: one
// of the asks alone of every project viewer may read.
func relatedOtherProjectsScope(viewer model.Viewer) searchParameters {
	return searchParameters{kinds: searchNoKind &^ (1 << searchAskKind), viewer: viewer}
}

// relatedOtherProjectsReachOf reads, on q, how the leg's arm held inline reaches the other projects'
// copies of ask_part for a check of project, read for viewer: every project viewer may read
// exactly, from embeddings (meaningVectorReachBeforeFill), but project
// (relatedOtherProjectsLeftOut).
func relatedOtherProjectsReachOf(ctx context.Context, q store.Queryer, project string, viewer model.Viewer) (meaningVectorReach, error) {
	reach, err := meaningVectorReachBeforeFill(ctx, q, relatedOtherProjectsScope(viewer))
	if err != nil {
		return meaningVectorReach{}, err
	}
	return relatedOtherProjectsLeftOut(reach, project), nil
}

// relatedOtherProjectsLeftOut is reach with project, and the rows of no project, left out.
func relatedOtherProjectsLeftOut(reach meaningVectorReach, project string) meaningVectorReach {
	others := func(reached map[int][]string) map[int][]string {
		var kept map[int][]string
		for kind, projects := range reached {
			if projects = slices.DeleteFunc(slices.Clone(projects), func(reached string) bool { return reached == project }); len(projects) > 0 {
				if kept == nil {
					kept = map[int][]string{}
				}
				kept[kind] = projects
			}
		}
		return kept
	}
	return meaningVectorReach{walked: others(reach.walked), exact: others(reach.exact), skipped: others(reach.skipped)}
}

// relatedOtherProjectsOf is the projects whose asks the leg of a check of project reads for viewer,
// read on q: each project viewer may read, every project for a viewer of every project, but project.
func relatedOtherProjectsOf(ctx context.Context, q store.Queryer, project string, viewer model.Viewer) ([]string, error) {
	projects := meaningVectorReadProjects(relatedOtherProjectsScope(viewer))
	if projects != nil {
		return slices.DeleteFunc(projects, func(other string) bool { return other == project }), nil
	}
	rows, err := q.Query(ctx, `select key from public.projects where key <> $1 order by key`, project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// relatedOtherProjects reads the answered questions of the other projects that stand closest in
// meaning to the text of a check whose write is a question. vector is the embedding the check has
// already made of that text, project is the project that asks, and identity is the embedder's own
// identity (embed.Embedder.Identity), which keeps the rows to the vectors of the one model: a
// vector another model wrote lives in another space, and its cosine distance to this one means
// nothing. viewer is the read the check made before it began (relatedInput.viewer), held to be a
// resolved one (requireSearchViewer); the reads bind instead what the check's caller sees read first
// in this leg's own transaction (snapshotViewerOf; beginSearchScan says why), so a question of a
// project the caller may not read in the snapshot the leg reads is no candidate. leg, nil for a
// caller that waits for no leg, is the check's record of this read, told once the read holds its
// meaning-search slot (crossProjectLeg.reading).
//
// It runs in a read transaction of its own (beginMeaningScan, rolled back at the end, since it
// writes nothing), under the settings, the bound and the connection check every other meaning
// query runs under (searchMeaningScan): its meaning queue once the fill is done with
// DISPATCH_MEANING_VECTOR_ARMS on (relatedOtherProjectsQueued), and otherwise its read with the arm
// held inline over embeddings.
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
	if vectorsFilled && s.deps.MeaningVectors != nil {
		return s.relatedOtherProjectsQueued(ctx, tx, vector, project, identity, viewer)
	}
	reach, err := relatedOtherProjectsReachOf(ctx, tx, project, viewer)
	if err != nil {
		return nil, fmt.Errorf("read the projects the cross-project leg reaches: %w", err)
	}
	return relatedOtherProjectsRead(ctx, tx, relatedOtherProjectsBeforeFillSQL, relatedOtherProjectsArguments(reach, vector, project, identity, viewer))
}

// relatedOtherProjectsQueued is the leg's read on tx once the fill is done with
// DISPATCH_MEANING_VECTOR_ARMS on: its arm's items for the asks of each project viewer may read but
// project, as a search of those projects queues them, run on tx alone (runRelatedMeaningQueue), then
// the read of what its candidate statement answered (relatedOtherProjectsBoundSQL).
func (s *server) relatedOtherProjectsQueued(
	ctx context.Context, tx pgx.Tx, vector []float32, project, identity string, viewer model.Viewer,
) ([]displaymodel.SearchResult, error) {
	others, err := relatedOtherProjectsOf(ctx, tx, project, viewer)
	if err != nil {
		return nil, fmt.Errorf("read the projects the cross-project leg reaches: %w", err)
	}
	if len(others) == 0 {
		return []displaymodel.SearchResult{}, nil
	}
	parameters := relatedOtherProjectsScope(viewer)
	parameters.projects, parameters.clock = others, s.clock()
	arms := []*meaningVectorArmKind{relatedOtherProjectsArm}
	queue, err := s.runRelatedMeaningQueue(ctx, tx, parameters, arms, others, vector, identity)
	if err != nil {
		return nil, err
	}
	return relatedOtherProjectsRead(ctx, tx, relatedOtherProjectsBoundSQL, append(queue.answers(arms), contracts.SearchKindDepth))
}

// relatedOtherProjectsRead runs statement, one of the leg's reads, on tx with arguments. Each row
// becomes one displaymodel.SearchResult of kind "ask". Owner.Project carries the project of the
// row for every row, an issue's as well as a project document's, so that a reader of the item
// knows which project answered the question; the shared scan (scanSearchRows) fills it for a
// document owner alone, and the items of the asking project keep that shape.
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
