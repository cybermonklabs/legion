package api

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// This file holds the related-item check's own SQL: relatedKeywordMatchesQuery, the match of the
// chosen lexemes both of the check's stages read, the eight statements the stages run over its
// rows (relatedKeywordQuery and relatedKeywordExcludingQuery, relatedMeaningQuery and
// relatedMeaningExcludingQuery and the two project-scoped counterparts of each, paired into
// relatedKeywordStatement, relatedMeaningStatement, relatedMeaningScopedStatement and
// relatedMeaningJoinedStatement) and the fragments below that they are built from. Two
// fragments the eight also read live elsewhere: relatedQOpener, which every one of them opens with
// (related_terms.go), and relatedExcludedOwners, which the four excluding statements take
// (related_excluded_owners.go). They sit here together, apart from the Go of the check that
// runs them (suggestions.go), so that each can be read, measured and compared with search's own
// statements (search.go) on its own.
//
// The keyword side of each statement is the check's own: its legs (relatedKeywordLegs) read the
// rows of search_items one match of the chosen lexemes found (relatedKeywordMatches), ranked by
// the check's own rank (relatedKeywordCoordination) and scored by its own fused CTE
// (relatedFusedSQL), so the keyword list search ranks its own page by can change and leave the
// check's score as it is. What the statements share with search is the bodies around those legs
// (searchQueryBody, searchQueryMeaningBody): the kinds CTE that binds the reader's visibility and
// the check's exclusion, the meaning arms, the totals and the page.
//
// The match is a statement of its own, run once for a check and bound into both stages'
// statements (relatedOpener): the two stages run on two connections at once, so a match written
// into each of their statements would be read twice, and it is most of a keyword statement's time.

const (
	relatedMatchesSeen          = 5
	relatedKeywordSeen          = 13
	relatedKeywordExcludingSeen = 14
	relatedMeaningSeen          = 16
	relatedMeaningExcludingSeen = 17
)

var (
	// relatedKeywordMatchesQuery is the check's match of the chosen lexemes (relatedKeywordMatches),
	// whose rows both stages' statements read (relatedOpener). Parameters: $1 the chosen lexemes as
	// a tsquery (relatedTerms.TSQuery), $2 the project, $3 the lexemes, $4 their idf, $5 the acting
	// credential (refs.VisibilityArg), $6 the caller's viewer (access.VisibilityArgument). It
	// answers each matched row's kind, id, written time and rank.
	relatedKeywordMatchesQuery = relatedMatchesQOpener(relatedMatchesSeen) + relatedTermWeights(3) +
		relatedKeywordMatches(relatedMatchesSeen) + `select kind, id, written_at, r from keyword_matches`
	// relatedKeywordQuery is the check's stage 1: search's keyword query (searchQueryBody) over the
	// matched rows, with relatedKeywordLegs and relatedFusedSQL. Parameters: searchQueryBody's
	// $1-$8, then $9-$12 the matched rows (relatedOpener), $13 the acting credential
	// (refs.VisibilityArg), $14 the caller's viewer (q.viewer, access.VisibilityArgument), and
	// searchOriginLateral's two at $15 and $16.
	relatedKeywordQuery = relatedOpener(9, relatedKeywordSeen) + searchQueryBody(relatedKeywordLegs, relatedFusedSQL, "", relatedKeywordSeen)
	// relatedKeywordExcludingQuery is relatedKeywordQuery with the exclusion filter over one more
	// parameter, $13 the owners the check leaves out (relatedExcludedOwners), which moves the
	// acting credential to $14, the viewer to $15 and searchOriginLateral's two to $16 and $17.
	relatedKeywordExcludingQuery = relatedOpener(9, relatedKeywordExcludingSeen) +
		searchQueryBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(13), relatedKeywordExcludingSeen)
	// relatedMeaningQuery is the check's stage 2: search's meaning query, which fuses the same
	// keyword legs with the meaning arms, over the same matched rows and the text's embedding.
	// Parameters: searchQueryMeaningBody's $1-$11, then $12-$15 the matched rows (relatedOpener),
	// $16 the acting credential, $17 the caller's viewer, searchOriginLateral's two at $18 and
	// $19, and the vector arms' reach from $20 (relatedMeaningVectors). It is composed three
	// times, as search's own is: scoped on the candidate row's own `e.project_key = $2`, scoped on
	// the owner each meaning arm joins, and unscoped, with no project predicate in any arm
	// (meaningProjectScope).
	relatedMeaningQuery = relatedOpener(12, relatedMeaningSeen) +
		searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, "", relatedMeaningSeen, meaningEveryProject, relatedMeaningVectors(relatedMeaningSeen))
	relatedMeaningScopedQuery = relatedOpener(12, relatedMeaningSeen) +
		searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, "", relatedMeaningSeen, meaningOneProject, relatedMeaningVectors(relatedMeaningSeen))
	relatedMeaningJoinedQuery = relatedOpener(12, relatedMeaningSeen) +
		searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, "", relatedMeaningSeen, meaningOneProjectJoined, relatedMeaningVectors(relatedMeaningSeen))
	// relatedMeaningExcludingQuery is relatedMeaningQuery with the same filter, here over $16,
	// which moves the acting credential to $17, the viewer to $18, searchOriginLateral's two to
	// $19 and $20 and the vector arms' reach to $21, and its two scoped counterparts.
	relatedMeaningExcludingQuery = relatedOpener(12, relatedMeaningExcludingSeen) +
		searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(16), relatedMeaningExcludingSeen, meaningEveryProject, relatedMeaningVectors(relatedMeaningExcludingSeen))
	relatedMeaningScopedExcludingQuery = relatedOpener(12, relatedMeaningExcludingSeen) +
		searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(16), relatedMeaningExcludingSeen, meaningOneProject, relatedMeaningVectors(relatedMeaningExcludingSeen))
	relatedMeaningJoinedExcludingQuery = relatedOpener(12, relatedMeaningExcludingSeen) +
		searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(16), relatedMeaningExcludingSeen, meaningOneProjectJoined, relatedMeaningVectors(relatedMeaningExcludingSeen))
	// relatedKeywordStatement and relatedMeaningStatement are what relatedSearch runs; a check
	// that names a project runs relatedMeaningScopedStatement in place of the second once the
	// embeddings project_key fill has finished, and relatedMeaningJoinedStatement until it has
	// (relatedMeaningStatementFor).
	relatedKeywordStatement       = relatedStatement{plain: relatedKeywordQuery, excluding: relatedKeywordExcludingQuery}
	relatedMeaningStatement       = relatedStatement{plain: relatedMeaningQuery, excluding: relatedMeaningExcludingQuery}
	relatedMeaningScopedStatement = relatedStatement{plain: relatedMeaningScopedQuery, excluding: relatedMeaningScopedExcludingQuery}
	relatedMeaningJoinedStatement = relatedStatement{plain: relatedMeaningJoinedQuery, excluding: relatedMeaningJoinedExcludingQuery}
	// relatedMeaningBeforeFillStatement and its scoped and joined counterparts are the three
	// meaning statements with the vector arms' exact read over embeddings, which a check runs until
	// meaning_vectors_fill records itself done (meaningVectorsFilled, meaningVectorParams.beforeFill).
	relatedMeaningBeforeFillStatement = relatedStatement{
		plain: relatedOpener(12, relatedMeaningSeen) +
			searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, "", relatedMeaningSeen, meaningEveryProject, relatedMeaningVectorsBeforeFill(relatedMeaningSeen)),
		excluding: relatedOpener(12, relatedMeaningExcludingSeen) +
			searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(16), relatedMeaningExcludingSeen, meaningEveryProject, relatedMeaningVectorsBeforeFill(relatedMeaningExcludingSeen)),
	}
	relatedMeaningScopedBeforeFillStatement = relatedStatement{
		plain: relatedOpener(12, relatedMeaningSeen) +
			searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, "", relatedMeaningSeen, meaningOneProject, relatedMeaningVectorsBeforeFill(relatedMeaningSeen)),
		excluding: relatedOpener(12, relatedMeaningExcludingSeen) +
			searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(16), relatedMeaningExcludingSeen, meaningOneProject, relatedMeaningVectorsBeforeFill(relatedMeaningExcludingSeen)),
	}
	relatedMeaningJoinedBeforeFillStatement = relatedStatement{
		plain: relatedOpener(12, relatedMeaningSeen) +
			searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, "", relatedMeaningSeen, meaningOneProjectJoined, relatedMeaningVectorsBeforeFill(relatedMeaningSeen)),
		excluding: relatedOpener(12, relatedMeaningExcludingSeen) +
			searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(16), relatedMeaningExcludingSeen, meaningOneProjectJoined, relatedMeaningVectorsBeforeFill(relatedMeaningExcludingSeen)),
	}
)

// relatedMeaningVectors places the vector arms' reach of a check's meaning statement that binds
// the acting credential at seen: after the credential, the viewer and searchOriginLateral's two
// (relatedSearch).
func relatedMeaningVectors(seen int) meaningVectorParams {
	return meaningVectorParams{first: seen + 4}
}

// relatedMeaningVectorsBeforeFill is relatedMeaningVectors with the vector arms' exact read over
// embeddings, for the check's statements before meaning_vectors_fill records itself done.
func relatedMeaningVectorsBeforeFill(seen int) meaningVectorParams {
	return meaningVectorParams{first: seen + 4, beforeFill: true}
}

// relatedOpener is what each of the check's eight statements opens with: its q (relatedQOpener)
// and keyword_matches, the rows relatedKeywordMatchesQuery answered for the check, bound as four
// arrays from $matches on, in one order: their kinds, ids, written times and ranks (relatedSearch
// binds a relatedMatches so). A null array, which pgx sends for no rows, unnests to none. It is for
// a statement that binds the acting credential at seen and the caller's viewer after it.
func relatedOpener(matches, seen int) string {
	return relatedQOpener(seen) + fmt.Sprintf(`keyword_matches as materialized (
  select m.kind, m.id, m.written_at, m.r
    from unnest($%d::text[], $%d::text[], $%d::timestamptz[], $%d::float8[]) m(kind, id, written_at, r)
),
`, matches, matches+1, matches+2, matches+3)
}

// relatedMatchesQOpener is relatedKeywordMatchesQuery's q: the caller's viewer at $seen+1, following
// the acting credential at $seen, which relatedKeywordMatches reads, and the chosen lexemes as a
// tsquery at $1 (relatedTerms.TSQuery), which it does not read but binds where the check's other
// statements bind it.
func relatedMatchesQOpener(seen int) string {
	return fmt.Sprintf(`
with q as (select $1::tsquery as tsq, $%d::jsonb as viewer),
`, seen+1)
}

// relatedKeywordMatches is the keyword_matches CTE of relatedKeywordMatchesQuery: every row of
// search_items of the project $2 names that holds a chosen lexeme, with its rank r, the sum of the
// idf of the chosen lexemes it holds (relatedKeywordCoordination), kept by the tests a search of
// the present makes of each row it reads before a limit or a count: the live item and owner the
// caller may read (searchBM25OwnerFilter, over q's viewer), and the visibility of its node to the
// acting credential bound at seen, which the check binds as a reader who proves no author
// (relatedSearch). Rows of equal r are ordered by the window that numbers each kind's rows, on
// the item's updated_at, then its id (searchQueryBody).
//
// The rank reads no row's vector. A vector of an issue or a document is mostly held out of line
// in TOAST: on the production-sized seed, copying the kept rows' vectors out of it for a
// ts_rank_cd tie-break took 313.6 ms of the match's 376.3 ms.
//
// The search items worker writes the row after the write's commit (RunSearchItemsWorker), so the
// check finds by keyword only a write the worker has taken. It reads no table's own `search`
// column, no document_search vector and no term statistics: the weights are bound
// (relatedTermWeights).
func relatedKeywordMatches(seen int) string {
	return `keyword_matches as (
  select s.kind, s.id, s.written_at, s.c as r
    from (` + relatedKeywordCoordination() + `) s, q
   where ` + searchBM25OwnerFilter(searchOneProject, searchViewer) + `
     and ` + refs.VisibleEnd(searchRowKinds, "s.node_kind", "s.node_id", true, searchParam(seen)) + `
)
`
}

// relatedKeywordCoordination is each row of the project $2 names that holds a chosen lexeme, with
// its idf-weighted coordination, the check's rank in place of search's ts_rank_cd: the sum of the
// idf of every chosen lexeme the row holds, so a row holding three of the text's rare words
// outranks one repeating one of them, which cover density favours. On a project's closed
// duplicates it lists more of the issues they were closed into than the old 40-word OR query
// (TestRelatedRecallOnDuplicates). The sum is one probe of the GIN index (searchBM25CountIndex)
// for each lexeme, which reads no row's vector, added in term_weights' order, which a change to
// the order could change in its last bit. It tests the project as the scope writes it
// (searchProjectScope.of) and not through search's label (searchBM25Label), whose `is true` keeps
// the test out of the index: in the plan for its values, which every run of the match gets
// (relatedMatchKeywords), the test that $2 is empty folds to false for a project, so the project,
// the first key of the GIN index, is a condition of each probe, which then reads that project's
// entries of the lexeme alone, and to true for every project, leaving no test of it. Its offset
// keeps the filters above it from being pushed under the grouping, where they would run once for
// each lexeme a row holds.
func relatedKeywordCoordination() string {
	return `select s.kind, s.id, s.written_at, s.node_kind, s.node_id, sum(w.idf order by w.at) as c
      from term_weights w
      join search_items s on s.search @@ w.tq
     where ` + searchOneProject.of("s.project_key") + `
     group by s.kind, s.id, s.written_at, s.node_kind, s.node_id
    offset 0`
}

// relatedKeywordLegs is the check's keyword legs: one arm for each of the five kinds, in the
// column shape search's keyword and meaning arms answer (joinKeywordSearchArms lists it), which the
// bodies the check shares with search read. Each arm takes its kind's rows of keyword_matches and
// joins the item and its owner live, by primary key, for everything the row does not hold: the
// issue's title, status and updated_at, the owning document's project, slug and name, and an ask's
// document and block, so a status change, a retitle and a rename reach the check's answer with no
// write to search_items. A document of no issue is dated by its row's written time, the time its
// latest version with markdown was written (store's searchItemSources).
//
// No arm carries q's three filters or an arm for an issue the text names by key: no check narrows
// by status, author or date or names an issue (relatedQOpener binds them empty), so own is false
// in every arm.
var relatedKeywordLegs = `
  select 'issue' as kind, 'keyword' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, s.r
    from keyword_matches s
    join issues i on i.key = s.id
   where s.kind = 'issue'
  union all
  select 'document', 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, s.written_at),
         false, s.r
    from keyword_matches s
    join artifacts a on a.id = ` + store.CastableUUID("s.id") + `
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key
   where s.kind = 'document' and a.kind = 'doc'
  union all
  select 'comment', 'keyword', c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, s.r
    from keyword_matches s
    join comments c on c.id = ` + store.CastableUUID("s.id") + `
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key
   where s.kind = 'comment'
  union all
  select 'ask', 'keyword', k.issue_key, case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) else null::uuid end,
         coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `), k.id::text, ` + askBlockNodeSQL + `,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name, coalesce(i.updated_at, k.created_at),
         false, s.r
    from keyword_matches s
    join asks k on k.id = ` + store.CastableUUID("s.id") + `
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key
   where s.kind = 'ask'
  union all
  select 'message', 'keyword', m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, s.r
    from keyword_matches s
    join messages m on m.id = ` + store.CastableUUID("s.id") + `
    join issues i on i.key = m.issue_key
   where s.kind = 'message'`

// relatedStatement is one of the check's two searches in both its shapes: the statement itself,
// and the same statement with the exclusion filter over one further parameter. A check that
// leaves nothing out runs the plain one, so a read with nothing to exclude never tests every
// candidate row the arms match against an empty list.
type relatedStatement struct {
	plain     string
	excluding string
}

// relatedTermWeights is the term_weights CTE relatedKeywordCoordination reads: each chosen lexeme
// as a tsquery of its own, its idf and its place, from $lexemes the chosen lexemes and
// $lexemes+1 their idf, in one order. It is materialized, so each tsquery is built once for the
// statement and not again for each probe.
func relatedTermWeights(lexemes int) string {
	return fmt.Sprintf(`term_weights as materialized (
  select quote_literal(w.lexeme)::tsquery as tq, w.idf, w.at from unnest($%d::text[], $%d::float8[]) with ordinality w(lexeme, idf, at)
),
`, lexemes, lexemes+1)
}

// relatedFusedSQL is the "fused" CTE the check's four statements pass the two shared bodies
// (searchQueryBody, searchQueryMeaningBody) in place of search's own searchFusedSQL: reciprocal
// rank fusion over pos, the position ranked already numbered each leg's rows by, so a row is
// worth 1 / (searchFusionK + pos) on the leg that found it and a row both legs found is worth
// the sum of its two places.
//
// The check cannot use search's weighted sum, because under this check the two legs' r are not
// on one scale. The keyword leg here is ranked by its coordination (relatedKeywordCoordination),
// a sum of the chosen lexemes' BM25 idf - about 2.3 for one matched lexeme of a small project and
// higher for more - while a meaning leg's r is a cosine similarity, at most 1 and so at most
// searchMeaningWeight (0.4) once weighted. searchMeaningWeight was fitted against search's own
// keyword rank, ts_rank_cd with the length normalisation that maps it onto [0, 1)
// (searchKeywordRank), never against a sum of idf. Summed that way, every keyword match outscores
// every meaning-only match by a factor of five or more, and the check's page is only
// suggestionSearchDepth rows deep: ten items each holding one chosen word fill it, and an item
// that means the same but shares no word reaches neither the related suggestions nor the
// related_checks outcome. Ranks have no such scales - a leg's first row is its first row whatever
// its r is worth - so the meaning leg's best row is fused level with the keyword leg's best row.
//
// Grouping by (kind, id) is right for the keyword-only body too, which has one list and so one
// row per item in legs: each group is that single row, and the group's score is that row's own
// 1 / (searchFusionK + pos), which is strictly decreasing in pos and so orders the page exactly
// as pos does.
//
// own_lead is carried although it is always false here: relatedQOpener binds own_keys as the
// empty array, since no issue key is the whole of a check's text, so no arm's own column is ever
// true. The page orders by it (searchPageAndTailReading reads f.own_lead), and the bodies are shared
// with search, which does set it, so the column has to be here for those statements to run at
// all.
const relatedFusedSQL = `fused as (
  select kind, id, bool_or(own) as own_lead, sum(1.0 / ($8 + pos)) as score
    from legs group by kind, id
),
`
