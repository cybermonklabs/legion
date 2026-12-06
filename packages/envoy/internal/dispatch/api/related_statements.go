package api

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// This file holds the related-item check's own SQL: the eight statements it runs
// (relatedKeywordQuery and relatedKeywordExcludingQuery, relatedMeaningQuery and
// relatedMeaningExcludingQuery and the two project-scoped counterparts of each, paired into
// relatedKeywordStatement, relatedMeaningStatement, relatedMeaningScopedStatement and
// relatedMeaningJoinedStatement) and the fragments below that they are built from. Two
// fragments they also read live elsewhere: relatedQOpener, which every one of them opens with
// (related_terms.go), and relatedExcludedOwners, which the four excluding statements take
// (related_excluded_owners.go). They sit here together, apart from the Go of the check that
// runs them (suggestions.go), so that each can be read, measured and compared with search's own
// statements (search.go) on its own.
//
// The keyword side of each statement is the check's own: its legs (relatedKeywordLegs) read the
// search table through one match of it (relatedKeywordMatches), ranked by the check's own rank
// (relatedCoordinationRank) over the weights the check binds (relatedTermWeights), and scored by
// its own fused CTE (relatedFusedSQL). None of them is search's, so the keyword list search ranks
// its own page by can change and leave the check's score as it is. What the statements still
// share with search is the bodies around those legs (searchQueryBody, searchQueryMeaningBody):
// the kinds CTE that binds the reader's visibility, the caller's projects and the check's
// exclusion, the meaning arms, the totals and the page.
//
// The check reads as nobody for the visibility of a node (relatedSearch says why), and from the
// projects its caller may read (relatedInput.viewer): every statement binds them last, after the
// acting credential (searchSees), over the search table's rows it matches
// (relatedKeywordMatches) and over every row the bodies rank, as search binds its own reader's.

var (
	// relatedKeywordQuery is the check's stage 1: the keyword body (searchQueryBody) over the
	// chosen lexemes, with relatedKeywordLegs and relatedFusedSQL. Parameters: searchQueryBody's
	// $1-$8, then $9 the lexemes, $10 their idf, $11 the acting credential
	// (refs.VisibilityArg) and $12 the caller's projects (searchSees).
	relatedKeywordQuery = relatedOpener(9, 11) + searchQueryBody(relatedKeywordLegs, relatedFusedSQL, "", 11)
	// relatedKeywordExcludingQuery is relatedKeywordQuery with the exclusion filter over one more
	// parameter, $11 the owners the check leaves out (relatedExcludedOwners), which moves the
	// acting credential to $12 and the caller's projects to $13.
	relatedKeywordExcludingQuery = relatedOpener(9, 12) +
		searchQueryBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(11), 12)
	// relatedMeaningQuery is the check's stage 2: the meaning body (searchQueryMeaningBody), which
	// fuses the same keyword legs with search's meaning arms, over the same lexemes and the
	// text's embedding. Parameters: searchQueryMeaningBody's $1-$11, then $12 the lexemes, $13
	// their idf, $14 the acting credential and $15 the caller's projects. It is composed three
	// times, as search's own is: scoped on the candidate row's own `e.project_key = $2`, scoped on
	// the owner each meaning arm joins, and unscoped, with no project predicate in any meaning arm
	// (meaningProjectScope).
	relatedMeaningQuery = relatedOpener(12, 14) +
		searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, "", 14, meaningEveryProject)
	relatedMeaningScopedQuery = relatedOpener(12, 14) +
		searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, "", 14, meaningOneProject)
	relatedMeaningJoinedQuery = relatedOpener(12, 14) +
		searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, "", 14, meaningOneProjectJoined)
	// relatedMeaningExcludingQuery is relatedMeaningQuery with the same filter, here over $14,
	// which moves the acting credential to $15 and the caller's projects to $16, and its two
	// scoped counterparts.
	relatedMeaningExcludingQuery = relatedOpener(12, 15) +
		searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(14), 15, meaningEveryProject)
	relatedMeaningScopedExcludingQuery = relatedOpener(12, 15) +
		searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(14), 15, meaningOneProject)
	relatedMeaningJoinedExcludingQuery = relatedOpener(12, 15) +
		searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(14), 15, meaningOneProjectJoined)
	// relatedKeywordStatement and relatedMeaningStatement are what relatedSearch runs; a check
	// that names a project runs relatedMeaningScopedStatement in place of the second once the
	// embeddings project_key fill has finished, and relatedMeaningJoinedStatement until it has
	// (relatedMeaningStatementFor).
	relatedKeywordStatement       = relatedStatement{plain: relatedKeywordQuery, excluding: relatedKeywordExcludingQuery}
	relatedMeaningStatement       = relatedStatement{plain: relatedMeaningQuery, excluding: relatedMeaningExcludingQuery}
	relatedMeaningScopedStatement = relatedStatement{plain: relatedMeaningScopedQuery, excluding: relatedMeaningScopedExcludingQuery}
	relatedMeaningJoinedStatement = relatedStatement{plain: relatedMeaningJoinedQuery, excluding: relatedMeaningJoinedExcludingQuery}
)

// relatedOpener is what each of the check's statements opens with: its q (relatedQOpener), the
// chosen lexemes' weights at $lexemes and $lexemes+1 (relatedTermWeights), and the rows of the
// search table those lexemes match (relatedKeywordMatches) for a statement that binds the acting
// credential at seen and the caller's projects after it (searchSees).
func relatedOpener(lexemes, seen int) string {
	return relatedQOpener + relatedTermWeights(lexemes) + relatedKeywordMatches(searchSees(seen))
}

// relatedKeywordMatches is the keyword_matches CTE the check's keyword legs read
// (relatedKeywordLegs): every row of the search table (search_items, 20261201082431) whose vector
// holds a chosen lexeme, of the project $2 names or of every project where $2 is empty, and of a
// project the caller may read (searchItemAccess over the row's own project_key, bound at sees),
// with the check's rank of it (relatedCoordinationRank). It is the statement's one read of a
// keyword index. q.tsq is the chosen lexemes ORed (relatedTerms.TSQuery), so the match is one scan
// of the table's GIN index (search_items_search, 20261202203343) for all five kinds, where a leg
// of each kind matching its own rows would scan that one index five times. It is materialized, so
// a row's rank is computed once, over the vector the scan has in hand, and the legs read from it
// the kind, the id, the written time and the rank and never a vector.
//
// The row gives the match, the project and the rank, which change only with the item's text. The
// worker writes the row after the write's commit (store's SearchItemsIndex), so a write the
// worker has not taken yet is one the check does not match by keyword until it has: the check
// reads no item live in the row's place, where the near-copy gate, which must miss no copy, does
// (duplicateScoreQuery). It reads no table's own `search` column, no document_search and no term
// statistics: the weights are bound (relatedTermWeights).
func relatedKeywordMatches(sees string) string {
	return `keyword_matches as materialized (
  select s.kind, s.id, s.written_at, ` + relatedCoordinationRank("s.search") + ` as r
    from search_items s, q
   where s.search @@ q.tsq and ($2 = '' or s.project_key = $2)
     and ` + searchItemAccess("s.kind", "s.id", "null::text", "s.project_key", sees) + `
),
`
}

// relatedMatchItem is the uuid a row of keyword_matches names, for the four kinds whose id is one
// (a document's artifact, a comment, an ask, a message), so each leg joins its item by primary
// key. The cast is guarded (store.CanonicalUUID): the table keys an issue by its key, which is no
// uuid, and a guarded cast answers null for it wherever the planner evaluates the join.
var relatedMatchItem = store.CanonicalUUID(`s.id`)

// relatedKeywordLegs is the check's keyword legs: one arm for each of the five kinds, in the
// column shape search's keyword and meaning arms answer (searchKeywordLegs lists it), which the
// bodies the check shares with search read. Each arm takes its kind's rows of keyword_matches
// (relatedKeywordMatches) and joins the item and its owner live, by primary key, for everything
// the row does not hold: the issue's title, status and updated_at, the owning document's
// project, slug and name, and an ask's document and block. So a status change, a retitle and a
// rename reach the check's answer with no write to the search table, as they reach search's.
//
// A comment and a message are matched only while they are not deleted. A delete clears the
// post's body, and its row here holds the old body's vector until the worker takes the delete,
// so the arm reads the delete's mark live and a deleted post is never offered for words it no
// longer holds.
//
// The arms carry none of q's three filters and no arm for an issue the text names by key: no
// check narrows by status, author or date or names an issue (relatedQOpener binds them empty),
// so own is false in every arm. The reader's visibility, the caller's projects and the check's
// exclusion are bound over these arms' rows by the kinds CTE (searchKindsCTE), as they are over
// search's.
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
         i.title, i.status, a.project_key, a.slug, a.name,
         coalesce(i.updated_at, s.written_at),
         false, s.r
    from keyword_matches s
    join artifacts a on a.id = ` + relatedMatchItem + `
    left join issues i on i.key = a.issue_key
   where s.kind = 'document' and a.kind = 'doc'
  union all
  select 'comment', 'keyword', c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, a.project_key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, s.r
    from keyword_matches s
    join comments c on c.id = ` + relatedMatchItem + `
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
   where s.kind = 'comment' and c.deleted_at is null
  union all
  select 'ask', 'keyword', k.issue_key, case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) else null::uuid end,
         coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `), k.id::text, ` + askBlockNodeSQL + `,
         null::text, null::text[],
         i.title, i.status, a.project_key, a.slug, a.name, coalesce(i.updated_at, k.created_at),
         false, s.r
    from keyword_matches s
    join asks k on k.id = ` + relatedMatchItem + `
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
   where s.kind = 'ask'
  union all
  select 'message', 'keyword', m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, s.r
    from keyword_matches s
    join messages m on m.id = ` + relatedMatchItem + `
    join issues i on i.key = m.issue_key
   where s.kind = 'message' and m.deleted_at is null`

// relatedStatement is one of the check's two searches in both its shapes: the statement itself,
// and the same statement with the exclusion filter over one further parameter. A check that
// leaves nothing out runs the plain one, so a read with nothing to exclude never tests every
// candidate row the arms match against an empty list.
type relatedStatement struct {
	plain     string
	excluding string
}

// relatedCoordinationRank ranks a keyword arm's item, searchColumn its search vector, by
// idf-weighted coordination in place of search's ts_rank_cd: the sum of the idf of every chosen
// lexeme the item holds, so an item holding three of the text's rare words outranks one
// repeating one of them, which cover density favours. On a project's closed duplicates it listed
// more of the issues they were closed into than ts_rank_cd over the same terms or the old
// 40-word OR query (TestRelatedRecallOnDuplicates). ts_rank_cd, normalised into [0, 1) and scaled
// by a thousandth, only orders items holding the same lexemes. Each lexeme is tested with @@
// against a tsquery of its own (relatedTermWeights), a binary search of the item's sorted vector,
// not by unnesting the vector, which costs a document's whole length.
func relatedCoordinationRank(searchColumn string) string {
	return "((select sum(w.idf) from term_weights w where " + searchColumn + " @@ w.tq) + 0.001 * ts_rank_cd(" + searchColumn + ", q.tsq, 32))"
}

// relatedTermWeights is the term_weights CTE relatedCoordinationRank reads: each chosen lexeme
// as a tsquery of its own and its idf, from $lexemes the chosen lexemes and $lexemes+1 their idf,
// in one order.
func relatedTermWeights(lexemes int) string {
	return fmt.Sprintf(`term_weights as (
  select quote_literal(w.lexeme)::tsquery as tq, w.idf from unnest($%d::text[], $%d::float8[]) w(lexeme, idf)
),
`, lexemes, lexemes+1)
}

// relatedFusedSQL is the "fused" CTE the check's four statements pass the two shared bodies
// (searchQueryBody, searchQueryMeaningBody) in place of the one search passes them
// (searchRankFusedSQL, and at a cut searchFusedSQL): reciprocal rank fusion over pos, the
// position ranked already numbered each leg's rows by within its kind, so a row is worth
// 1 / (searchFusionK + pos) on the leg that found it and a row both legs found is worth the sum
// of its two places.
//
// The check cannot use main's weighted sum, because under this check the two legs' r are not
// on one scale. The keyword leg here is ranked by relatedCoordinationRank, a sum of the chosen
// lexemes' BM25 idf - about 2.3 for one matched lexeme of a small project and higher for more -
// while a meaning leg's r is a cosine similarity, at most 1 and so at most searchMeaningWeight
// (0.4) once weighted. searchMeaningWeight was fitted against search's own keyword rank,
// ts_rank_cd with the length normalisation that maps it onto [0, 1) (searchKeywordLegsSQL),
// never against a sum of idf. Summed that way, every keyword match outscores every meaning-only
// match by a factor of five or more, and the check's page is only suggestionSearchDepth rows
// deep: ten items each holding one chosen word fill it, and an item that means the same but
// shares no word reaches neither the related suggestions nor the related_checks outcome. Ranks
// have no such scales - a leg's first row is its first row whatever its r is worth - so the
// meaning leg's best row is fused level with the keyword leg's best row.
//
// Grouping by (kind, id) is right for the keyword-only body too, which has one list and so one
// row per item in legs: each group is that single row, and the group's score is that row's own
// 1 / (searchFusionK + pos), which is strictly decreasing in pos and so orders the page exactly
// as pos does.
//
// own_lead is carried although it is always false here: relatedQOpener binds own_keys as the
// empty array, since no issue key is the whole of a check's text, so no arm's own column is ever
// true. The page orders by it (searchPageAndTailSQL reads f.own_lead), and the bodies are shared
// with search, which does set it, so the column has to be here for those statements to run at
// all.
const relatedFusedSQL = `fused as (
  select kind, id, bool_or(own) as own_lead, sum(1.0 / ($8 + pos)) as score
    from legs group by kind, id
),
`
