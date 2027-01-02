package core

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
   from (select s.kind, s.id, s.written_at, s.ctid as item, s.name,
                row_number() over (partition by s.kind order by case when %[1]s > %[2]d then case s.kind%[3]s end end, s.written_at desc, s.id) as place
           from search_items s
          where s.ctid = any(array(select item from %[4]s))
            and %[5]s
            and %[6]s%[7]s and s.name <> ''%[8]s) s
  where s.place <= %[2]d)`,
		searchKeywordListTitlesHeld, contracts.SearchKindDepth, scores, searchKeywordListTitlesCTE, listed, searchBM25TitleKinds(named), label, filters)
}
