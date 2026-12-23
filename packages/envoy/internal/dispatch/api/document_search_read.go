package api

import "github.com/sjawhar/envoy/internal/dispatch/versions"

// The readers of a document's keyword vector after migration 20261221070000. A document is read from
// document_search_state while the state's number is at least its document_search row's, else from
// that row; the view document_search_current is that rule for a reader that reads no GIN. A GIN
// reader takes the documents read from their states through the chunks each state names by digest,
// and the rest through the legacy GIN, and ranks on the vector of the version at the state's number
// (versions.SearchOf), the bytes document_search.search holds for that version.

// documentSearchChunkArm is the documents read from their states whose complete state names a chunk
// holding a lexeme of words, a tsquery: a chunk is read only through the digest its document's
// complete state names for its bucket, so a chunk a build in flight wrote is never read.
func documentSearchChunkArm(words string) string {
	return `select s.artifact_id from document_search_chunks c
  join document_search_state s on s.artifact_id = c.artifact_id and s.buckets = c.buckets and s.digests[c.bucket + 1] = c.digest
 where c.lexemes @@ ` + words + `
   and not exists (select 1 from document_search d where d.artifact_id = s.artifact_id and d.number > s.number)`
}

// documentSearchLegacyArm is the reading rule's legacy half of the documents whose document_search
// row the condition match holds of.
func documentSearchLegacyArm(columns, match string) string {
	return `select ` + columns + ` from document_search d
 where ` + match + `
   and not exists (select 1 from document_search_state s where s.artifact_id = d.artifact_id and s.number >= d.number)`
}

// documentSearchHolding is the id of each document whose read vector holds the lexeme of tq, a
// tsquery of one lexeme, as artifact_id: one row a document, since a lexeme lies in one bucket of
// its state.
func documentSearchHolding(tq string) string {
	return documentSearchChunkArm(tq) + `
union all
` + documentSearchLegacyArm("d.artifact_id", "d.search @@ "+tq)
}

// documentSearchLegacyRead is whether the reading rule can read any document from its
// document_search row: false only while the cutover row records the fill done and the cutover made
// and no rollback's rebuild begun. Then no document_search row is newer than its document's state:
// the fill built every document whose state was behind, after the cutover the version trigger
// writes no document_search row, and a swap only raises a state's number. A reader that skips the
// legacy rows and the reading rule's probe of them on it rests on that, and must change with the
// fill, the cutover or the rebuild (store.StepDocumentSearchRebuild). A database with no cutover row
// reads them.
const documentSearchLegacyRead = `coalesce((select c.cut_at is null or c.filled_at is null or c.rebuild_started_at is not null
    from document_search_cutover c), true)`

// documentSearchCurrent is document_search_current written out, for a statement a read at a past
// time binds: the view names artifact_versions inside its own definition, where the shadow of a cut
// never reaches. It is the relation (artifact_id, number, created_at) of every document by the
// reading rule, with the version's vector as search where withSearch, read through the statement's
// artifact_versions.
func documentSearchCurrent(withSearch bool) string {
	state, legacy := `s.artifact_id, s.number, s.created_at`, `d.artifact_id, d.number, d.created_at`
	join := ""
	if withSearch {
		state, legacy = state+`, `+versions.SearchOf("sv")+` as search`, legacy+`, d.search`
		join = `
    join artifact_versions sv on sv.artifact_id = s.artifact_id and sv.number = s.number`
	}
	return `(select ` + state + ` from document_search_state s` + join + `
   where not exists (select 1 from document_search d where d.artifact_id = s.artifact_id and d.number > s.number)
  union all
  ` + documentSearchLegacyArm(legacy, "true") + `)`
}

// documentSearchMatching is the relation (artifact_id, number, created_at, search) of each document
// whose read vector the tsquery tsq, an expression of no column of the statement's FROM list,
// matches, with that vector, which its reader ranks. Of the documents read from their states it reads
// those whose states name chunks holding every word document_search_words gives tsq: each word is
// read once in the chunk GIN, and only the documents holding them all are read further. Where those
// words decide the match it reads no version unless its reader reads search; else it tests tsq on
// each such document's version. A query whose querytree is T has no word, and every state is tested,
// as the legacy GIN reads every row for it.
func documentSearchMatching(tsq string) string {
	words := `document_search_words(` + tsq + `) w`
	search := versions.SearchOf("sv")
	return `(select s.artifact_id, s.number, s.created_at, ` + search + ` as search
    from ` + documentSearchStatesHolding(words, "w.exact") + `
    left join artifact_versions sv on sv.artifact_id = s.artifact_id and sv.number = s.number
  union all
  select s.artifact_id, s.number, s.created_at, ` + search + `
    from ` + documentSearchStatesHolding(words, "not w.exact") + `
    join artifact_versions sv on sv.artifact_id = s.artifact_id and sv.number = s.number
   where ` + search + ` @@ ` + tsq + `
  union all
  select s.artifact_id, s.number, s.created_at, ` + search + `
    from document_search_state s
    join artifact_versions sv on sv.artifact_id = s.artifact_id and sv.number = s.number
   where (select w.words is null from ` + words + `)
     and not exists (select 1 from document_search d where d.artifact_id = s.artifact_id and d.number > s.number)
     and ` + search + ` @@ ` + tsq + `
  union all
  ` + documentSearchLegacyArm("d.artifact_id, d.number, d.created_at, d.search", "d.search @@ "+tsq) + `)`
}

// documentSearchStatesHolding is the FROM items, aliased s (artifact_id, number, created_at), of the
// documents read from their states whose states name chunks holding every word of words, a
// document_search_words call aliased w, read where gate, a condition on w, holds. Each word is read
// once in the chunk GIN; a chunk a build in flight wrote may hold a word too, so a document holding
// every word in some chunk is held to its state's digests afterwards, and its state and its
// document_search row are read for those documents alone, one probe each.
func documentSearchStatesHolding(words, gate string) string {
	return `(select h.artifact_id, h.n, array_agg(h.i) as i, array_agg(h.buckets) as buckets, array_agg(h.bucket) as bucket, array_agg(h.digest) as digest
       from (select c.artifact_id, c.buckets, c.bucket, c.digest, x.i, cardinality(w.words) as n
               from ` + words + `
               cross join lateral unnest(w.words) with ordinality x(word, i)
               join document_search_chunks c on c.lexemes @@ x.word
              where ` + gate + `) h
      group by h.artifact_id, h.n
     having count(distinct h.i) = h.n) k
    cross join lateral (
      select s.artifact_id, s.number, s.created_at from document_search_state s
       where s.artifact_id = k.artifact_id
         and (select count(distinct y.i) from unnest(k.i, k.buckets, k.bucket, k.digest) y(i, buckets, bucket, digest)
               where y.buckets = s.buckets and y.digest = s.digests[y.bucket + 1]) = k.n
         and not exists (select 1 from document_search d where d.artifact_id = s.artifact_id and d.number > s.number)
      offset 0) s`
}
