package core

import (
	"slices"

	"github.com/jackc/pgx/v5"
)

// The ways in which a search at a past time compares the vectors of one kind: the rounded copy, or
// the full vectors, with the reason why the copy may not be read.
const (
	SearchVectorsCopy          = "copy"
	SearchVectorsCopyNotReady  = "full_copy_not_ready"
	SearchVectorsQueryUnrounds = "full_query_vector"
	SearchVectorsTextUnrounds  = "full_text_vector"
)

const searchVectorsReadQuery = `select k.kind, case
         when public.search_vectors_hold(k.embedded, $1::public.vector) then '` + SearchVectorsCopy + `'
         when not public.search_vectors_ready() then '` + SearchVectorsCopyNotReady + `'
         when public.search_vectors_rounded($1::public.vector) is null then '` + SearchVectorsQueryUnrounds + `'
         else '` + SearchVectorsTextUnrounds + `' end
  from unnest($2::text[], $3::text[]) as k(kind, embedded)`

var searchEmbeddedKinds = map[string]string{"issue": "issue", "ask": "ask_part", "message": "message_block"}

func searchVectorsReadArguments(vector any, kinds []string) []any {
	embedded := make([]string, len(kinds))
	for at, kind := range kinds {
		embedded[at] = searchEmbeddedKinds[kind]
	}
	return []any{vector, kinds, embedded}
}

func scanSearchVectorsRead(rows pgx.Rows, err error) (map[string]string, error) {
	if err != nil {
		return nil, err
	}
	read := map[string]string{}
	var kind, how string
	_, err = pgx.ForEachRow(rows, []any{&kind, &how}, func() error {
		read[kind] = how
		return nil
	})
	return read, err
}

func searchComparedKinds(kinds SearchKinds) []string {
	return slices.Concat(searchNearestParts(kinds)...)
}
