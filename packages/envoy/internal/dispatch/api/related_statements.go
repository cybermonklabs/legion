package api

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// This file holds the related-item check's own SQL: the statements it runs (relatedKeywordQuery
// and relatedKeywordExcludingQuery, relatedMeaningQuery and relatedMeaningExcludingQuery and the
// two project-scoped counterparts of each, paired into relatedStatements' four statements, each in
// the two forms relatedOverPostIndex and relatedOverLiveTables) and the fragments below that they
// are built from. Two fragments they also read live elsewhere: relatedQOpener, which every one of
// them opens with (related_terms.go), and relatedExcludedOwners, which the excluding statements
// take (related_excluded_owners.go). They sit here together, apart from the Go of the check that
// runs them (suggestions.go), so that each can be read, measured and compared with search's own
// statements (search.go) on its own.
//
// Each statement ranks every kind's matches by idf-weighted coordination (relatedCoordinationRank),
// and reads no item's vector to do it but where the vector can change a page. Each kind's rows
// come from one probe of a GIN index for each chosen lexeme (relatedCoordination): an item holds a
// lexeme exactly when that lexeme's probe finds it, so the probes give every match and the
// coordination sum C of each, summed in term_weights' order as the head's per-item sum is, to the
// last bit. The head's rank is C + 0.001 * T, T = ts_rank_cd(vector, q.tsq, 32) in [0, 1); a page
// reads a kind's first K places (relatedKeywordDepth, relatedMeaningDepth), which come from the
// band of rows whose C is within relatedTieGap of the K-th largest C; band rows whose C differ by
// relatedTieGap or more keep their order whatever T is, so only a row with another band row that
// close (tied) needs T, and reads its vector (relatedTieStep). Rows outside the band keep r = C:
// their places past K can move, and total and reachable count rows alone.

const (
	relatedKeywordSeen          = 11
	relatedKeywordExcludingSeen = 12
	relatedMeaningSeen          = 14
	relatedMeaningExcludingSeen = 15
)

// relatedKeywordDepth and relatedMeaningDepth are K, the deepest place of each kind's keyword list
// that changes a statement's page: the keyword statement's page is $3 rows from $6, and a row at a
// kind's place p has p - 1 rows of its kind above it; the meaning statement fuses each list's first
// $7 places (contracts.SearchKindDepth), so a tied item's keyword place to $7 can move its score,
// and the scores of the rows whose places it takes.
const (
	relatedKeywordDepth = `($3::bigint + $6::bigint)`
	relatedMeaningDepth = `$7::bigint`
)

// relatedTieGap is how far apart two coordination sums may be and still have T decide their order:
// 0.001 is T's weight, and the rest covers float8 rounding of C and float4 rounding of T.
const relatedTieGap = `0.0011`

// relatedTieBound bounds the keyword statement's tie step (relatedTieStep): the tied rows read their
// vectors in band order while they number at most rows and their stored sizes (pg_column_size, read
// from the TOAST pointer without a detoast) sum to at most bytes. A tied row past it keeps r = C, so
// within its C it goes after the tied rows that read theirs, by recency then id, and the statement
// marks its answer capped (relatedCappedSQL).
//
// The meaning statements take no bound and read every tied row's vector. Cut at $7 places, some
// kind's tied rows outran 32 rows or 1 MiB on each of the recipe fixture's nine inputs, and a tied
// row that keeps r = C moves the fused scores of rows the head does not tie with it. The head reads
// every matching row's vector there, and the meaning stage runs under its deadline, past which the
// check answers by keywords.
type relatedTieBound struct {
	rows, bytes int
}

// relatedTieLimit is the keyword statement's tie bound. On the copy of production, cold, on a node
// of 1.55 ms a random read, the step read at most 418 blocks in 0.35 s at it, against 2,886 blocks
// in 2.0 s at 200 rows and 8 MB, the step that held the related keyword statement past 5 s on the
// single-word ties; tied documents' vectors are 130-225 KB compressed, so 1 MiB reads 1 to 23 of
// them.
var relatedTieLimit = relatedTieBound{rows: 32, bytes: 1 << 20}

// relatedStatement is one of the check's two searches in both its shapes: the statement itself,
// and the same statement with the exclusion filter over one further parameter. A check that
// leaves nothing out runs the plain one, so a read with nothing to exclude never tests every
// candidate row the arms match against an empty list. A meaning search is two statements, its
// walks and then plain or excluding over the walks' rows (relatedMeaningRead), and walks is the
// first of them; a keyword search has none.
type relatedStatement struct {
	plain     string
	excluding string
	walks     relatedWalks
}

// relatedWalks is a meaning search's first statement: search's meaning arms over q alone, which
// answer their rows as one jsonb array for the second statement to read (relatedWalkedArms). Its
// text numbers its parameters from $1, and of holds, in their order, the number each has in the
// plain shape of the meaning statement: Postgres types each parameter from the text that names it
// and refuses a statement whose text leaves a number below its last unnamed, and the arms name
// nine of the seventeen.
type relatedWalks struct {
	text string
	of   []int
}

// arguments is what the walks bind of plain, the arguments of the plain shape of their meaning
// statement.
func (w relatedWalks) arguments(plain []any) []any {
	arguments := make([]any, len(w.of))
	for index, number := range w.of {
		arguments[index] = plain[number-1]
	}
	return arguments
}

// relatedStatements is the check's four statements in one form: the keyword statement
// (relatedKeywordStatementFor) and the three meaning statements, scoped on the candidate row's own
// `e.project_key = $2`, scoped on the owner each meaning arm joins, and unscoped, with no project
// predicate in any arm (relatedMeaningStatementFor, meaningProjectScope).
type relatedStatements struct {
	keyword, meaningEvery, meaningScoped, meaningJoined relatedStatement
}

// newRelatedStatements is the four statements, whose comment, ask and message arms read
// search_items through its post index where posts holds (relatedPostArms) and the live tables as
// search's arms read them otherwise, the keyword statement's tie step under bound.
//
// The keyword statement is the check's stage 1. Parameters: searchQueryBody's $1-$8, then $9 the
// lexemes, $10 their idf, $11 the acting credential (refs.VisibilityArg), $12 the caller's viewer
// (q.viewer, access.VisibilityArgument), and searchOriginLateral's two at $13 and $14; its
// excluding shape takes $11 the owners the check leaves out (relatedExcludedOwners), which moves
// the credential to $12, the viewer to $13 and searchOriginLateral's two to $14 and $15.
//
// A meaning statement is stage 2: search's meaning arms fused with the same keyword legs, over the
// same lexemes and the text's embedding, as two statements in one transaction (relatedMeaningRead):
// the arms' walks first (relatedWalks), then the keyword CTEs and the page over the walks' rows.
// Parameters of the second: searchQueryMeaningBody's $1-$11, then $12 the lexemes, $13 their idf,
// $14 the acting credential, $15 the caller's viewer, searchOriginLateral's two at $16 and $17, and
// the walks' rows at $18; its excluding shape takes $14 the owners, which moves the credential to
// $15, the viewer to $16, searchOriginLateral's two to $17 and $18 and the walks' rows to $19.
func newRelatedStatements(posts bool, bound relatedTieBound) relatedStatements {
	page := relatedStatement{plain: relatedMeaningText(posts, false), excluding: relatedMeaningText(posts, true)}
	meaning := func(scope meaningProjectScope) relatedStatement {
		page.walks = relatedMeaningWalks(scope)
		return page
	}
	// Assigned, not keyed in a literal, as searchStatements.build assigns its own: the only code
	// that then names a meaning field is the code that reads it for a meaning search, which is the
	// evidence the meaning catalog takes that its statements run only there.
	var statements relatedStatements
	statements.keyword = relatedStatement{plain: relatedKeywordText(posts, bound, false), excluding: relatedKeywordText(posts, bound, true)}
	statements.meaningEvery = meaning(meaningEveryProject)
	statements.meaningScoped = meaning(meaningOneProject)
	statements.meaningJoined = meaning(meaningOneProjectJoined)
	return statements
}

// relatedOverPostIndex is the form a check runs once search_items is filled and its post index is
// valid (relatedPostsIndexed), and relatedOverLiveTables the form it runs until then.
var (
	relatedOverPostIndex  = newRelatedStatements(true, relatedTieLimit)
	relatedOverLiveTables = newRelatedStatements(false, relatedTieLimit)
)

// relatedStatementsFor is the form a check runs, posts being what relatedPostsIndexed answered.
func relatedStatementsFor(posts bool) relatedStatements {
	if posts {
		return relatedOverPostIndex
	}
	return relatedOverLiveTables
}

// relatedKeywordText is the keyword statement of newRelatedStatements' form, in its excluding
// shape where excluding holds.
func relatedKeywordText(posts bool, bound relatedTieBound, excluding bool) string {
	seen, exclude := relatedKeywordSeen, ""
	if excluding {
		seen, exclude = relatedKeywordExcludingSeen, relatedExcludedOwners(11)
	}
	return relatedQOpener(seen) + relatedTermWeights(9) + relatedCoordination(relatedKeywordDepth, exclude, posts, &bound) +
		searchRankedBody(relatedKindsCTE(relatedKeywordLegs(posts), exclude, seen), relatedFusedSQL, searchPresentTexts, "", seen,
			relatedCappedSQL(posts))
}

// relatedMeaningText is the second statement of a meaning search of newRelatedStatements' form:
// search's own-window legs and page (buildSearchMeaningBody's) over the same CTEs the keyword
// statement reads, with each kind's band cut at relatedMeaningDepth and every tied row ranked by
// its vector (relatedTieBound), so its answer is never capped, and over the meaning arms' rows the
// walks answered (relatedWalkedArms) in place of the arms. Every scope's walks answer the arms'
// rows in one shape, so the three scopes share it.
func relatedMeaningText(posts, excluding bool) string {
	seen, exclude := relatedMeaningSeen, ""
	if excluding {
		seen, exclude = relatedMeaningExcludingSeen, relatedExcludedOwners(14)
	}
	arms := searchMeaningUnindexedKinds
	return relatedQOpener(seen) + relatedTermWeights(12) + relatedCoordination(relatedMeaningDepth, exclude, posts, nil) +
		relatedWalkedArms(seen+4, arms) +
		searchMeaningRankedPageOf(relatedKindsCTE(searchMeaningKindArms(relatedKeywordLegs(posts), arms), exclude, seen), relatedFusedSQL,
			searchPresentTexts, "", seen, searchOwnWindowLegs(0, seen), "false")
}

// relatedMeaningWalks is the first statement of a meaning search over scope (relatedWalks):
// search's meaning arms, their walks, the checks of a short walk and the exact sorts after one,
// over q alone, and none of the keyword CTEs, behind the walks' gates (relatedMeaningWalk). It
// answers the arms' rows and whether every gate was open. pgvector runs a walk's first call, and
// each call that resumes it, as one call that checks for no interrupt. Run after the keyword
// CTEs, the meaning deadline can fall inside that call, and the transaction then ends that long
// past it; run first, the walks end that call long before the deadline, and a cancel at the
// deadline lands in a read that checks for it.
func relatedMeaningWalks(scope meaningProjectScope) relatedWalks {
	arms := searchMeaningUnindexedKinds
	gates := make([]string, 0, len(relatedWalkFirstCalls))
	for _, name := range slices.Sorted(maps.Keys(relatedWalkFirstCalls)) {
		gates = append(gates, `select open from `+name+`_walk_gate`)
	}
	return relatedNumbered(relatedQOpener(relatedMeaningSeen) +
		searchMeaningArms(relatedMeaningSeen, scope, searchSince, arms, relatedMeaningWalk) + `meaning_walked as (
  ` + strings.TrimPrefix(searchMeaningKindArms("", arms), "\n  union all ") + `
)
select coalesce(jsonb_agg(meaning_walked), '[]'::jsonb),
       (select bool_and(open) from (` + strings.Join(gates, " union all ") + `) gates)
  from meaning_walked`)
}

// relatedWalkFirstCalls bounds the cold first call of each walk the check gates, by its candidates'
// name (searchMeaningCandidates): the longest cold first call of the walk's HNSW scan on the
// recipe's fixture, times 2.4, the largest ratio of production's sizes to the fixture's. The issue
// walk on embeddings_cosine_issue (16,424 pages, 15,083 tuples) took 1,232 to 1,797 ms to its first
// row, so 4.31 s; the message walk on embeddings_cosine_message_block (34,552 pages, 32,771
// tuples) 1,009 to 1,199 ms, so 2.88 s; on a node of 1.341 ms a read, nine inputs. The ask walk
// read no HNSW index on any input and takes no gate.
var relatedWalkFirstCalls = map[string]time.Duration{
	"meaning_issue":   4310 * time.Millisecond,
	"meaning_message": 2880 * time.Millisecond,
}

// relatedTransactionEnd is how long after its start the check's meaning transaction is held to end,
// the 5 s within which the server ends each of its transactions, and relatedWalkGateMargin what a
// gate keeps of it besides a walk's first call: the cancel that call delays and the rollback
// after it, which ended the transaction 4 to 8 ms after the call returned on the fixture.
const (
	relatedTransactionEnd = 5 * time.Second
	relatedWalkGateMargin = 100 * time.Millisecond
)

// relatedMeaningWalk is how the check's meaning arms walk: searchMeaningWalkOfTheCheck's windows,
// each walk of relatedWalkFirstCalls behind a gate that opens only while its first call, at its
// bound, can end before relatedTransactionEnd less relatedWalkGateMargin, on Postgres's clock
// from the transaction's start. A shut gate makes no call of the index (searchMeaningCandidates),
// and relatedMeaningRead answers errRelatedWalkGateShut for the walks it shut.
var relatedMeaningWalk = func() searchMeaningWalk {
	walk := searchMeaningWalkOfTheCheck
	walk.gates = map[string]string{}
	for name, firstCall := range relatedWalkFirstCalls {
		walk.gates[name] = `clock_timestamp() < transaction_timestamp() + interval '` +
			strconv.FormatInt((relatedTransactionEnd-relatedWalkGateMargin-firstCall).Milliseconds(), 10) + ` milliseconds'`
	}
	return walk
}()

var relatedPlaceholder = regexp.MustCompile(`\$[0-9]+`)

// relatedNumbered is text as relatedWalks holds it: each parameter it names numbered from $1 in
// the order of the numbers text gives them, and those numbers.
func relatedNumbered(text string) relatedWalks {
	var of []int
	number := func(placeholder string) int {
		n, _ := strconv.Atoi(placeholder[1:])
		return n
	}
	for _, placeholder := range relatedPlaceholder.FindAllString(text, -1) {
		if n := number(placeholder); !slices.Contains(of, n) {
			of = append(of, n)
		}
	}
	slices.Sort(of)
	return relatedWalks{of: of, text: relatedPlaceholder.ReplaceAllStringFunc(text, func(placeholder string) string {
		return "$" + strconv.Itoa(slices.Index(of, number(placeholder))+1)
	})}
}

// relatedWalkedArms is the second statement's meaning_<kind> CTE of each kind kinds leaves in, in
// the arms' own columns (searchMeaningArms), read from the walks' rows bound at param: the arms'
// rows by value, read in the walks' snapshot, the transaction's. Each r reads back as the float8
// the walks answered: jsonb holds float8out's text of it, the shortest that reads back so.
func relatedWalkedArms(param int, kinds searchKinds) string {
	var sql strings.Builder
	sql.WriteString(`meaning_walked as materialized (
  select * from jsonb_to_recordset($` + strconv.Itoa(param) + `::jsonb) as walked(kind text, list text, issue_key text,
         owner_artifact_id uuid, artifact_id uuid, id text, block_id text, window_id text, covers text[], issue_title text,
         issue_status text, owner_project text, owner_slug text, owner_name text, updated_at timestamptz, own boolean, r float8)
),
`)
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) == 0 {
			sql.WriteString(`meaning_` + kind + ` as (select * from meaning_walked where kind = '` + kind + `'),
`)
		}
	}
	return sql.String()
}

// relatedKindsCTE is the check's kinds CTE: search's (searchKindsCTEOver), with the visibility
// predicate behind refs' gate (refs.GatedVisibleEnd). Every row is an issue, a document, a comment,
// an ask or a message, none of a kind the store admits `author` for, so the gate reads no
// graph_nodes row and answers what the ungated predicate answers.
func relatedKindsCTE(arms, exclude string, seen int) string {
	return searchKindsCTEOver(arms, exclude, refs.GatedVisibleEnd(searchRowKinds, searchRowKindSQL, `arms.id::text`, false, searchParam(seen)))
}

// relatedCoordinationRank ranks a keyword arm's item, searchColumn its search vector, by
// idf-weighted coordination in place of search's ts_rank_cd: the sum of the idf of every chosen
// lexeme the item holds, so an item holding three of the text's rare words outranks one
// repeating one of them, which cover density favours. On a project's closed duplicates it listed
// more of the issues they were closed into than ts_rank_cd over the same terms or the old
// 40-word OR query (TestRelatedRecallOnDuplicates). ts_rank_cd, normalised into [0, 1) and scaled
// by a thousandth, only orders items holding the same lexemes. Each lexeme is tested with @@
// against a tsquery of its own (relatedTermWeights), a binary search of the item's sorted vector,
// not by unnesting the vector, which costs a document's whole length. The comment, ask and message
// arms of relatedOverLiveTables rank by it; every other arm takes the same sum from its probes
// (relatedCoordination).
func relatedCoordinationRank(searchColumn string) string {
	return "((select sum(w.idf) from term_weights w where " + searchColumn + " @@ w.tq) + 0.001 * ts_rank_cd(" + searchColumn + ", q.tsq, 32))"
}

// relatedTermWeights is the term_weights CTE the coordination sums read: each chosen lexeme as a
// tsquery of its own, its idf and its place, from $lexemes the chosen lexemes and $lexemes+1 their
// idf, in one order.
func relatedTermWeights(lexemes int) string {
	return fmt.Sprintf(`term_weights as (
  select quote_literal(w.lexeme)::tsquery as tq, w.idf, w.ord from unnest($%d::text[], $%d::float8[]) with ordinality w(lexeme, idf, ord)
),
`, lexemes, lexemes+1)
}

// relatedCommentsByID, relatedAsksByID, relatedMessagesByID and relatedIssuesByKey are the
// functions the check reads an array of keys of one table through (migration
// 20261221131500_related_rows_by_key). The check builds each array in its own statement, and the
// planner, which reckons an array it cannot see at ten keys, reads one by an index scan: one heap
// page after another in key order, each read waiting on the last. Each function turns plain index
// scans off for its own statement, which PostgreSQL plans apart from the check's, since it never
// inlines a function that sets a setting; so the array is read by one bitmap heap scan, the same
// pages in page order with reads in flight ahead of it, and every other read of the check keeps
// its plan (TestTheRelatedReadsByKeyTurnIndexScansOffForTheirOwnStatementAlone).
const (
	relatedCommentsByID = "related_comments_by_id"
	relatedAsksByID     = "related_asks_by_id"
	relatedMessagesByID = "related_messages_by_id"
	relatedIssuesByKey  = "related_issues_by_key"
)

// relatedCoordination is the CTEs the keyword legs (relatedKeywordLegs) read: each kind's rows,
// each carrying its coordination sum, with the excluded owners left out of them (exclude), its band
// at depth and its tie step, under bound where bound is not nil. The comment, ask and message rows
// are here where posts holds; otherwise those arms are search's own.
//
// Documents. doc_chunk_hits is one probe of the chunk GIN for each lexeme, which reads no vector:
// a complete state names one chunk for each of its buckets and a lexeme lies in one bucket, so a
// chunk the state names by digest holds the lexeme exactly when the version's vector does
// (documentSearchHolding's argument). The project's documents (one scan of its artifacts) and the
// hits' states are joined by hash, a chunk a build in flight wrote matches no digest, and the
// legacy rows come from document_search's GIN where the reading rule can still read one
// (documentSearchLegacyRead); otherwise both its arm and its probe of each state are skipped. The
// issues of the documents that reach the band are read by one array (doc_issues, relatedIssuesByKey).
//
// Issues. issue_own probes the project's issues for each lexeme and issue_spec the spec rows for
// each lexeme the issue's own row lacks, kept only where that row is narrowed: their union is the
// effective vector issue_search_effective reads. An issue whose own vector is null ranks null, as
// the head's does.
//
// Comments, asks and messages (where posts holds). Each lexeme is one probe of the post index
// (store.SearchItemsPostSearchIndex) inside the project, shared by the three kinds. The matches'
// live rows are read by one array of ids a kind (<kind>_live, relatedCommentsByID and its
// siblings), and each match is joined to its live row and its owners, which decide its columns,
// its project and the caller's access as search's arm does, before anything counts or bands it: a
// match whose live row is gone, or a comment or message deleted (searchBM25OwnerFilter), is left
// out though search_items still holds it. The owners are read once for all the posts: their issues
// by one array (post_issues), their artifacts from doc_project where it holds them, since its scan
// has read them already, and the rest by one array (post_artifacts). search_items holds what the
// search items worker last wrote: a post written, edited or moved since its last drain is read as
// it stood then until the worker drains it. The tied rows' vectors are read by one array of ids a
// kind (<kind>_tied_rows).
//
// q's status, author and date filters are no filter here: relatedQOpener binds all three empty.
func relatedCoordination(depth, exclude string, posts bool, bound *relatedTieBound) string {
	var sql strings.Builder
	sql.WriteString(`doc_legacy as materialized (
  select ` + documentSearchLegacyRead + ` as read
),
doc_chunk_hits as materialized (
  select c.artifact_id, c.buckets, c.bucket, c.digest, w.ord, w.idf, (select q.tsq from q) @> w.tq as in_q
    from term_weights w join document_search_chunks c on c.lexemes @@ w.tq
),
doc_legacy_hits as materialized (
  select d.artifact_id, d.number, d.created_at, w.ord, w.idf, (select q.tsq from q) @> w.tq as in_q
    from term_weights w join document_search d on d.search @@ w.tq
   where (select l.read from doc_legacy l)
     and not exists (select 1 from document_search_state s where s.artifact_id = d.artifact_id and s.number >= d.number)
),
doc_project as materialized (
  select a.id, a.issue_key, a.slug, a.name, a.project_key, a.session_id
    from artifacts a
   where ` + searchOneProject.of("a.project_key") + ` and a.kind = 'doc'
     and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
),
doc_hits_proj as materialized (
  select h.artifact_id, h.buckets, h.bucket, h.digest, h.ord, h.idf, h.in_q
    from doc_chunk_hits h join doc_project p on p.id = h.artifact_id
),
doc_state as materialized (
  select s.artifact_id, s.number, s.created_at, s.buckets, s.digests
    from document_search_state s
   where s.artifact_id in (select h.artifact_id from doc_hits_proj h)
),
doc_coord as materialized (
  select h.artifact_id, 'state'::text as src, s.number, s.created_at, sum(h.idf order by h.ord) as coord, bool_or(h.in_q) as in_q
    from doc_hits_proj h
    join doc_state s on s.artifact_id = h.artifact_id and s.buckets = h.buckets and s.digests[h.bucket + 1] = h.digest
   where not (select l.read from doc_legacy l)
      or not exists (select 1 from document_search d where d.artifact_id = s.artifact_id and d.number > s.number)
   group by h.artifact_id, s.number, s.created_at
  union all
  select l.artifact_id, 'legacy', l.number, l.created_at, sum(l.idf order by l.ord), bool_or(l.in_q)
    from doc_legacy_hits l join doc_project p on p.id = l.artifact_id
   group by l.artifact_id, l.number, l.created_at
),
`)
	sql.WriteString(relatedRowsCTE("doc", `select 'document'::text as kind, a.id::text as id, a.id as artifact, a.issue_key,
           case when a.issue_key is null then a.id end as owner_artifact_id,
           a.slug, a.name, p.key as project, x.created_at, x.src, x.number, x.coord
      from doc_coord x
      join doc_project a on a.id = x.artifact_id
      join projects p on p.key = a.project_key
     where x.in_q and `+searchOneProject.ofReadable("p.key"), exclude))
	sql.WriteString(`doc_issues as materialized (
  select i.key, i.title, i.status, i.updated_at
    from public.` + relatedIssuesByKey + `(array(select x.issue_key from doc_rows x where x.coord >= ` + relatedBandFloor("doc", depth) + `)) i
),
`)
	sql.WriteString(relatedBand("doc", depth, ` x.artifact, x.src, x.number, i.title, i.status, coalesce(i.updated_at, x.created_at) as updated_at,`,
		"doc_rows x left join doc_issues i on i.key = x.issue_key", "coalesce(i.updated_at, x.created_at)"))
	documentVector := `coalesce(sv.search, case when b.src = 'legacy' then (select d.search from document_search d where d.artifact_id = b.artifact) end)`
	sql.WriteString(relatedTieStep("doc", `
    left join artifact_versions sv on b.src = 'state' and sv.artifact_id = b.artifact and sv.number = b.number`,
		documentVector, "pg_column_size("+documentVector+")", bound))

	sql.WriteString(`issue_own as materialized (
  select h.key, w.ord, w.idf, (select q.tsq from q) @> w.tq as in_q, h.title, h.status, h.updated_at, h.project_key
    from term_weights w join issues h on h.search @@ w.tq and ` + searchOneProject.of("h.project_key") + `
),
issue_spec as materialized (
  select hs.issue_key as key, w.ord, w.idf, (select q.tsq from q) @> w.tq as in_q
    from term_weights w join issue_spec_search hs on hs.search @@ w.tq
   where not exists (select 1 from issue_own o where o.key = hs.issue_key and o.ord = w.ord)
),
issue_coord as materialized (
  select x.key, sum(x.idf order by x.ord) as coord, any_value(x.title) as title, any_value(x.status) as status,
         any_value(x.updated_at) as updated_at, any_value(x.project_key) as project_key, bool_or(x.no_search) as no_search
    from (select o.key, o.ord, o.idf, o.in_q, o.title, o.status, o.updated_at, o.project_key, false as no_search from issue_own o
          union all
          select s.key, s.ord, s.idf, s.in_q, h.title, h.status, h.updated_at, h.project_key, h.search is null
            from issue_spec s join issues h on h.key = s.key
           where ` + searchOneProject.of("h.project_key") + ` and not issue_search_whole(h.search)) x
   group by x.key
  having bool_or(x.in_q)
),
`)
	sql.WriteString(relatedRowsCTE("issue", `select 'issue'::text as kind, x.key as id, x.key as issue_key, null::uuid as owner_artifact_id,
           x.title, x.status, x.updated_at, case when x.no_search then null else x.coord end as coord
      from issue_coord x
     where `+searchOneProject.ofReadable("x.project_key"), exclude))
	sql.WriteString(relatedBand("issue", depth, "", "issue_rows x", "x.updated_at"))
	sql.WriteString(relatedTieStep("issue", `
    join issues i on i.key = b.id left join issue_spec_search s on s.issue_key = b.id`,
		"issue_search_effective(i.search, s.search)", "pg_column_size(i.search) + coalesce(pg_column_size(s.search), 0)", bound))

	if !posts {
		return sql.String()
	}
	sql.WriteString(`post_hits as materialized (
  select s.kind, s.id, w.ord, w.idf, (select q.tsq from q) @> w.tq as in_q
    from term_weights w
    join search_items s on s.search @@ w.tq and s.kind in ('comment', 'ask', 'message') and ` + searchOneProject.of("s.project_key") + `
),
post_coord as materialized (
  select h.kind, h.id, sum(h.idf order by h.ord) as coord
    from post_hits h
   group by h.kind, h.id
  having bool_or(h.in_q)
),
`)
	for _, live := range []struct{ kind, function, columns string }{
		{"comment", relatedCommentsByID, "l.id, l.issue_key, l.artifact_id, l.anchor, l.created_at, l.deleted_at"},
		{"ask", relatedAsksByID, "l.id, l.issue_key, l.artifact_id, l.block_artifact_id, l.block_id, l.anchor, l.created_at"},
		{"message", relatedMessagesByID, "l.id, l.issue_key, l.deleted_at"},
	} {
		sql.WriteString(live.kind + `_live as materialized (
  select ` + live.columns + `
    from public.` + live.function + `(array(select ` + store.CastableUUID("x.id") + ` from post_coord x where x.kind = '` + live.kind + `')) l
),
`)
	}
	postArtifacts := `select c.artifact_id from comment_live c union select coalesce(k.artifact_id, k.block_artifact_id) from ask_live k`
	sql.WriteString(`post_issues as materialized (
  select i.key, i.title, i.status, i.updated_at, i.project_key
    from public.` + relatedIssuesByKey + `(array(select c.issue_key from comment_live c union select k.issue_key from ask_live k union select m.issue_key from message_live m)) i
),
post_artifacts as materialized (
  select d.id, d.slug, d.name, d.project_key, d.session_id from doc_project d
   where d.id in (` + postArtifacts + `)
  union all
  select a.id, a.slug, a.name, a.project_key, a.session_id from artifacts a
   where a.id = any(array(` + postArtifacts + ` except select d.id from doc_project d))
),
`)
	owned := searchOneProject.ofOwnedReadable("coalesce(i.project_key, p.key)", "a.session_id")
	sql.WriteString(relatedRowsCTE("comment", `select 'comment'::text as kind, c.id::text as id, c.issue_key, c.artifact_id as owner_artifact_id,
           coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid) as artifact_id,
           i.title, i.status, p.key as project, a.slug, a.name, coalesce(i.updated_at, c.created_at) as updated_at, x.coord
      from post_coord x
      join comment_live c on c.id::text = x.id
      left join post_issues i on i.key = c.issue_key
      left join post_artifacts a on a.id = c.artifact_id
      left join projects p on p.key = a.project_key
     where x.kind = 'comment' and c.deleted_at is null and `+owned, exclude))
	sql.WriteString(relatedRowsCTE("ask", `select 'ask'::text as kind, k.id::text as id, k.issue_key,
           case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) end as owner_artifact_id,
           coalesce(k.artifact_id, k.block_artifact_id, `+store.CastableUUID(`k.anchor->>'artifact_id'`)+`) as artifact_id,
           `+askBlockNodeSQL+` as block_id,
           i.title, i.status, p.key as project, a.slug, a.name, coalesce(i.updated_at, k.created_at) as updated_at, x.coord
      from post_coord x
      join ask_live k on k.id::text = x.id
      left join post_issues i on i.key = k.issue_key
      left join post_artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
      left join projects p on p.key = a.project_key
     where x.kind = 'ask' and `+owned, exclude))
	sql.WriteString(relatedRowsCTE("message", `select 'message'::text as kind, m.id::text as id, m.issue_key, null::uuid as owner_artifact_id,
           i.title, i.status, i.updated_at, x.coord
      from post_coord x
      join message_live m on m.id::text = x.id
      join post_issues i on i.key = m.issue_key
     where x.kind = 'message' and m.deleted_at is null and `+searchOneProject.ofReadable("i.project_key"), exclude))
	for _, kind := range relatedPostKinds {
		sql.WriteString(relatedBand(kind, depth, "", kind+"_rows x", "x.updated_at"))
		within := ""
		if bound != nil {
			within = fmt.Sprintf(" order by b.band_pos limit %d", bound.rows)
		}
		sql.WriteString(fmt.Sprintf(`%[1]s_tied_rows as materialized (
  select s.id, s.search from search_items s
   where s.kind = '%[1]s' and s.id = any(array(select b.id from %[1]s_band b where b.tied%[2]s))
),
`, kind, within))
		sql.WriteString(relatedTieStep(kind, `
    join `+kind+`_tied_rows s on s.id = b.id`, "s.search", "pg_column_size(s.search)", bound))
	}
	return sql.String()
}

// relatedPostKinds are the kinds whose rows relatedCoordination reads from search_items.
var relatedPostKinds = []string{"comment", "ask", "message"}

// relatedRowsCTE is the CTE <name>_rows over the select rows, less the rows exclude, a predicate
// over the arms' owner columns, names: the check leaves them out before the band, so that they
// take no place among a kind's first K.
func relatedRowsCTE(name, rows, exclude string) string {
	if exclude != "" {
		rows = `select * from (
    ` + rows + `
    ) r where not (` + exclude + `)`
	}
	return name + `_rows as materialized (
    ` + rows + `
),
`
}

// relatedBand is the CTE <name>_band: the rows of <name>_rows whose C reaches relatedBandFloor,
// numbered in the kind's order (C, then updatedAt newest first, then id, as ranked orders r), each
// tied where a neighbour's C is within relatedTieGap, with columns and from naming what else it
// reads.
func relatedBand(name, depth, columns, from, updatedAt string) string {
	return fmt.Sprintf(`%[1]s_band as materialized (
  select x.id, x.coord,%[2]s row_number() over w as band_pos,
         coalesce(lag(x.coord) over w - x.coord < %[5]s, false) or coalesce(x.coord - lead(x.coord) over w < %[5]s, false) as tied
    from %[3]s
   where x.coord >= %[6]s
  window w as (order by x.coord desc, %[4]s desc, x.id)
),
`, name, columns, from, updatedAt, relatedTieGap, relatedBandFloor(name, depth))
}

// relatedBandFloor is the C a row of <name>_rows reaches to be in <name>_band: the depth-th largest
// C of <name>_rows less relatedTieGap, or -infinity where fewer rows hold one.
func relatedBandFloor(name, depth string) string {
	return fmt.Sprintf(`coalesce((select y.coord from %[1]s_rows y where y.coord is not null order by y.coord desc offset greatest(%[2]s - 1, 0) limit 1),
                             '-infinity'::float8) - %[3]s`, name, depth, relatedTieGap)
}

// relatedTieStep is the CTEs <name>_tied, the band's tied rows, and <name>_tie, the rank
// C + 0.001 * T of each, T read from vector, which join reads for band row b. Under bound,
// <name>_tied holds the tied rows within bound's rows in band order with the running sum of bytes,
// the stored size of each one's vector, and <name>_tie those within bound's bytes; with no bound,
// every tied row.
func relatedTieStep(name, join, vector, bytes string, bound *relatedTieBound) string {
	if bound == nil {
		return fmt.Sprintf(`%[1]s_tied as materialized (
  select b.* from %[1]s_band b where b.tied
),
%[1]s_tie as materialized (
  select b.id, b.coord + 0.001 * ts_rank_cd(%[3]s, q.tsq, 32) as r
    from %[1]s_tied b%[2]s, q
),
`, name, join, vector)
	}
	return fmt.Sprintf(`%[1]s_tied as materialized (
  select b.*, sum(%[4]s) over (order by b.band_pos) as running_bytes
    from (select * from %[1]s_band where tied order by band_pos limit %[5]d) b%[2]s
),
%[1]s_tie as materialized (
  select b.id, b.coord + 0.001 * ts_rank_cd(%[3]s, q.tsq, 32) as r
    from %[1]s_tied b%[2]s, q
   where b.running_bytes <= %[6]d
),
`, name, join, vector, bytes, bound.rows, bound.bytes)
}

// relatedCappedSQL is the totals row's capped column: true where a kind's tied band rows outran
// its tie bound, so some of them kept r = C.
func relatedCappedSQL(posts bool) string {
	kinds := []string{"doc", "issue"}
	if posts {
		kinds = append(kinds, relatedPostKinds...)
	}
	tests := make([]string, len(kinds))
	for i, kind := range kinds {
		tests[i] = fmt.Sprintf(`(select count(*) from %[1]s_band where tied) > (select count(*) from %[1]s_tie)`, kind)
	}
	return strings.Join(tests, "\n         or ")
}

// relatedKeywordLegs is the check's keyword legs, in buildSearchKeywordLegs' column shape: each
// kind's rows of relatedCoordination ranked C, or C + 0.001 * T where its tie step read T; and,
// where posts does not hold, search's own comment, ask and message arms under
// relatedCoordinationRank.
func relatedKeywordLegs(posts bool) string {
	legs := `
  select 'issue' as kind, 'keyword' as list, x.issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, x.id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         x.title as issue_title, x.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, x.updated_at,
         false as own, coalesce(t.r, x.coord) as r
    from issue_rows x left join issue_tie t on t.id = x.id
  union all
  select 'document', 'keyword', x.issue_key, x.owner_artifact_id, x.artifact, x.id, null::text,
         null::text, null::text[],
         b.title, b.status, x.project, x.slug, x.name, coalesce(b.updated_at, x.created_at),
         false, coalesce(t.r, x.coord)
    from doc_rows x left join doc_band b on b.id = x.id left join doc_tie t on t.id = x.id
  union all`
	if !posts {
		return legs + `
  ` + buildSearchKeywordLegs(relatedCoordinationRank, searchOneProject, searchSince, searchKinds(1<<searchIssueKind|1<<searchDocumentKind))
	}
	return legs + `
  select 'comment', 'keyword', x.issue_key, x.owner_artifact_id, x.artifact_id, x.id, null::text,
         null::text, null::text[],
         x.title, x.status, x.project, x.slug, x.name, x.updated_at,
         false, coalesce(t.r, x.coord)
    from comment_rows x left join comment_tie t on t.id = x.id
  union all
  select 'ask', 'keyword', x.issue_key, x.owner_artifact_id, x.artifact_id, x.id, x.block_id,
         null::text, null::text[],
         x.title, x.status, x.project, x.slug, x.name, x.updated_at,
         false, coalesce(t.r, x.coord)
    from ask_rows x left join ask_tie t on t.id = x.id
  union all
  select 'message', 'keyword', x.issue_key, null::uuid, null::uuid, x.id, null::text,
         null::text, null::text[],
         x.title, x.status, null::text, null::text, null::text, x.updated_at,
         false, coalesce(t.r, x.coord)
    from message_rows x left join message_tie t on t.id = x.id`
}

// relatedFusedSQL is the "fused" CTE the check's statements pass the two shared bodies
// (searchRankedBody, searchMeaningRankedPageOf) in place of search's own searchFusedSQL: reciprocal
// rank fusion over pos, the position ranked already numbered each leg's rows by, so a row is
// worth 1 / (searchFusionK + pos) on the leg that found it and a row both legs found is worth
// the sum of its two places.
//
// The check cannot use search's weighted sum, because under this check the two legs' r are not
// on one scale. The keyword leg here is ranked by relatedCoordinationRank, a sum of the chosen
// lexemes' BM25 idf - about 2.3 for one matched lexeme of a small project and higher for more -
// while a meaning leg's r is a cosine similarity, at most 1 and so at most searchMeaningWeight
// (0.4) once weighted. searchMeaningWeight was fitted against search's own keyword rank,
// ts_rank_cd with the length normalisation that maps it onto [0, 1) (searchKeywordRank),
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
