package core

import (
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const searchMeaningAuthorItems = searchWindowCandidates

func searchMeaningAuthorItemsAround(missing store.SearchIndexSet) int {
	if missing.Has(store.SearchAuthorIndex) {
		return 0
	}
	return searchMeaningAuthorItems
}

var searchMeaningAuthorSources = map[refs.ItemKind]struct{ owners, rule string }{
	refs.ItemAsk: {owners: `
    select e.id, k.issue_key, k.artifact_id, k.block_artifact_id, p.key as owner_project
      from search_items e
      join lateral (select * from asks k where k.id = ` + store.CanonicalUUID("e.id") + ` limit 1) k on true
      left join issues i on i.key = k.issue_key
      left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
      left join projects p on p.key = a.project_key, q`, rule: searchMeaningAskOwnerRule},
	refs.ItemMessage: {owners: `
    select e.id
      from search_items e
      join lateral (select * from messages m where m.id = ` + store.CanonicalUUID("e.id") + ` limit 1) m on true
      join issues i on i.key = m.issue_key, q`},
}

func searchMeaningPostCandidates(kind refs.ItemKind, authorItems int, windows, tests string) string {
	const distance = "e.embedding <=> $9::vector"
	name, depth, selection := "meaning_"+string(kind), strconv.Itoa(searchWindowCandidates), windows+tests
	if authorItems == 0 {
		return searchMeaningCandidates(name, selection, distance, depth)
	}
	source, items, whole := searchMeaningAuthorSources[kind], name+"_author_items", name+"_author_whole"
	return items + ` as materialized (
  select '` + kind.WindowOwnerKey("") + `' || id as owner from (` + source.owners + `
     where e.kind = '` + string(kind) + `' and q.author_filter <> '' and e.author->>'id' = q.author_filter` + tests + `
  ) readable
   where true` + source.rule + `
   limit ` + strconv.Itoa(authorItems+1) + `
),
` + whole + ` as materialized (
  select q.author_filter <> '' and (select count(*) from ` + items + `) <= ` + strconv.Itoa(authorItems) + ` as complete from q
),
` + searchMeaningCandidates(name+"_walked", selection+`
     and not (select complete from `+whole+`)`, distance, depth) +
		name + `_candidates as (
  select * from ` + name + `_walked_candidates
  union all
(select scored.* from (` + selection + `
     and split_part(e.id, '#', 1) = any(array(select owner from ` + items + `))
     and (select complete from ` + whole + `)
     offset 0
  ) scored
   order by scored.distance + 0
   limit ` + depth + `)
),
`
}
