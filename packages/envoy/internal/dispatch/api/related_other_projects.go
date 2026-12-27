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

var relatedOtherProjectsBeforeFillSQL = relatedOtherProjectsStatement()

var relatedOtherProjectsBoundSQL = `with ` + relatedOtherProjectsArm.name + ` as (
  select * from jsonb_to_recordset($1::jsonb) as a(` + meaningArmColumns + `)
)
` + relatedOtherProjectsAnswer("$2")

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

func relatedOtherProjectsStatement() string {
	p := meaningVectorParams{first: 2, arms: searchMeaningVectorArms}
	ask := meaningVectorAskArm
	if !slices.Contains(p.arms, ask) {
		panic("the cross-project leg binds the ask arm's reach, and the ask arm is not among searchMeaningVectorArms")
	}
	arm := searchMeaningVectorArmAt(relatedOtherProjectsArm, searchSince, 12, p.exact(ask), p)
	return `with q as materialized (select $1::text as asking_project, $13::jsonb as viewer),
` + meaningVectorGraphs(p) + strings.TrimSuffix(arm, ",\n") + "\n" + relatedOtherProjectsAnswer("$8")
}

func relatedOtherProjectsArguments(reach meaningVectorReach, vector []float32, project, identity string, viewer model.Viewer) []any {
	return slices.Concat([]any{project}, reach.argumentsOf(searchMeaningVectorArms), []any{contracts.SearchKindDepth, embed.Literal(vector),
		searchMeaningFloor, identity, refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer)})
}

func relatedOtherProjectsScope(viewer model.Viewer) searchParameters {
	return searchParameters{kinds: searchNoKind &^ (1 << searchAskKind), viewer: viewer}
}

func relatedOtherProjectsReachOf(ctx context.Context, q store.Queryer, project string, viewer model.Viewer) (meaningVectorReach, error) {
	reach, err := meaningVectorReachBeforeFill(ctx, q, relatedOtherProjectsScope(viewer))
	if err != nil {
		return meaningVectorReach{}, err
	}
	return relatedOtherProjectsLeftOut(reach, project), nil
}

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

func (s *server) relatedOtherProjects(
	ctx context.Context, vector []float32, project, identity string, viewer model.Viewer, leg *crossProjectLeg,
) ([]displaymodel.SearchResult, error) {
	if err := requireSearchViewer(viewer); err != nil {
		return nil, err
	}
	slot := relatedMeaningSlot{slots: s.meaningSearchSlots()}
	defer slot.release()
	if err := slot.take(ctx); err != nil {
		return nil, err
	}
	if leg != nil {
		leg.reading.Store(true)
	}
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
		result.Href = searchHref(result.Kind, result.Owner, result.Artifact, primary, result.ID, blockID, nil, "")
		results = append(results, result)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the answered questions of other projects: %w", err)
	}
	return results, nil
}
