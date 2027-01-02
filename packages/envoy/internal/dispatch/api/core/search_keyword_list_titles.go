package core

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SearchKeywordListTitlesListed is the number of titles that hold every word of a search up to which
// DISPATCH_SEARCH_KEYWORD_TITLES=listed lists and ranks them one by one.
const SearchKeywordListTitlesListed = 2000

const (
	searchKeywordListTitlesCTE  = "title_names"
	searchKeywordListTitlesHeld = "(select count(*) from " + searchKeywordListTitlesCTE + ")"
)

func searchKeywordListTitleNames(nameQuery string, most int) string {
	return searchKeywordListTitlesCTE + ` as materialized (
  ` + searchBM25EveryWordNames(nameQuery, "n.ctid as item", most) + `)`
}

func searchKeywordListListedTitles(named []string, label, filters, nameQuery, listed string) string {
	scores := ""
	for _, kind := range named {
		scores += fmt.Sprintf("\n                  when %s then s.name <@> to_bm25query(%s, %s)", store.QuoteLiteral(kind), nameQuery, store.QuoteLiteral(searchBM25KindNameIndex(kind)))
	}
	return fmt.Sprintf(`(select s.kind, s.id, s.written_at, s.item, s.name, false as body, null::float8 as score
   from (select s.*, row_number() over (partition by s.kind order by s.score, s.written_at desc, s.id) as place
           from (select s.kind, s.id, s.written_at, s.ctid as item, s.name, case when %[1]s > %[2]d then case s.kind%[3]s end end as score
                   from search_items s
                  where s.ctid = any(array(select item from %[4]s))
                    and %[5]s
                    and %[6]s%[7]s and s.name <> ''%[8]s
                 offset 0) s) s
  where s.place <= %[2]d)`,
		searchKeywordListTitlesHeld, contracts.SearchKindDepth, scores, searchKeywordListTitlesCTE, listed, searchBM25TitleKinds(named), label, filters)
}

func searchKeywordListRankedTitles(kind, label, filters, nameQuery, ranked string) string {
	score := "s.name <@> to_bm25query(" + nameQuery + " || '', " + store.QuoteLiteral(searchBM25KindNameIndex(kind)) + ")"
	return fmt.Sprintf(`(select s.kind, s.id, s.written_at, s.item, s.name, false as body, null::float8 as score
   from (select s.*, row_number() over (order by s.score, s.written_at desc, s.id) as place
           from (select s.kind, s.id, s.written_at, s.ctid as item, s.name, %[1]s as score, rank() over (order by %[1]s) as better
                   from search_items s
                  where s.kind = %[2]s and %[3]s and s.name <> ''
                    and %[4]s
                    and to_tsvector('english', s.name) @@ plainto_tsquery('english', %[5]s)%[6]s) s
          where s.better <= %[7]d) s
  where s.place <= %[7]d)`, score, store.QuoteLiteral(kind), label, ranked, nameQuery, filters, contracts.SearchKindDepth)
}
