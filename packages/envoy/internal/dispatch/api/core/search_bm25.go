package core

const SearchBM25NameGap = `''' '':100'::tsvector`

func SearchBM25ConditionAfter(scan, condition string) string {
	return `(select t.kind, t.id, t.written_at, t.item, t.name, t.body, t.score
   from ` + scan + ` t
   join search_items s on s.ctid = t.item
  where ` + condition + `)`
}
