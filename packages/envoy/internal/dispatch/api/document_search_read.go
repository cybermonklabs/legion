package api

// The readers of a document's keyword vector after migration 20261220224510. A document is read from
// document_search_state while the state's number is at least its document_search row's, else from
// that row; the view document_search_current is that rule for a reader that reads no GIN. A GIN
// reader takes candidates from the chunks each document's state names by digest, union the legacy
// GIN filtered to the documents read there, and tests and ranks on artifact_versions.search at the
// state's number, the bytes document_search.search holds for that version.

// documentSearchChunkCandidates is the documents whose complete state names a chunk holding a lexeme
// of words, a tsquery: a chunk is read only through the digest its document's complete state names
// for its bucket, so a chunk a build in flight wrote is never a candidate.
func documentSearchChunkCandidates(words string) string {
	return `select s.artifact_id from document_search_chunks c
  join document_search_state s on s.artifact_id = c.artifact_id and s.buckets = c.buckets and s.digests[c.bucket + 1] = c.digest
 where c.lexemes @@ ` + words
}

// documentSearchChunkArm is documentSearchChunkCandidates of the documents read from their state.
func documentSearchChunkArm(words string) string {
	return documentSearchChunkCandidates(words) + `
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

// documentSearchCurrent is document_search_current written out, for a statement a read at a past
// time binds: the view names artifact_versions inside its own definition, where the shadow of a cut
// never reaches. It is the relation (artifact_id, number, created_at) of every document by the
// reading rule, with the version's vector as search where withSearch, read through the statement's
// artifact_versions.
func documentSearchCurrent(withSearch bool) string {
	state, legacy := `s.artifact_id, s.number, s.created_at`, `d.artifact_id, d.number, d.created_at`
	versions := ""
	if withSearch {
		state, legacy = state+`, sv.search`, legacy+`, d.search`
		versions = `
    join artifact_versions sv on sv.artifact_id = s.artifact_id and sv.number = s.number`
	}
	return `(select ` + state + ` from document_search_state s` + versions + `
   where not exists (select 1 from document_search d where d.artifact_id = s.artifact_id and d.number > s.number)
  union all
  ` + documentSearchLegacyArm(legacy, "true") + `)`
}

// documentSearchMatching is the relation (artifact_id, number, created_at, search) of each document
// whose read vector the tsquery tsq, an expression of no column of the statement's FROM list, may
// match, with that vector, which its reader tests the query on and ranks. A chunk holds a share of
// its document's lexemes, so the chunk arm takes a document holding any word of the query: its
// querytree, which reads a negated part as true, with each & and phrase operator made |. A query
// whose querytree is T has no word an index can answer, and every state is read, as the legacy GIN
// reads every row for it. The state arm tests the reading rule once for each document, so its chunk
// candidates are read without it.
func documentSearchMatching(tsq string) string {
	tree := `querytree(` + tsq + `)`
	words := `regexp_replace(` + tree + `, ' (&|<[0-9]*-?>) ', ' | ', 'g')::tsquery`
	state := `select s.artifact_id, s.number, s.created_at, sv.search
    from document_search_state s
    join artifact_versions sv on sv.artifact_id = s.artifact_id and sv.number = s.number
   where not exists (select 1 from document_search d where d.artifact_id = s.artifact_id and d.number > s.number)`
	return `(` + state + `
     and ` + tree + ` <> 'T'
     and s.artifact_id in (` + documentSearchChunkCandidates(words) + `)
  union all
  ` + state + `
     and ` + tree + ` = 'T'
  union all
  ` + documentSearchLegacyArm("d.artifact_id, d.number, d.created_at, d.search", "d.search @@ "+tsq) + `)`
}
