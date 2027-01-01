package core

import (
	"encoding/json"

	"slices"
)

const SearchAsOfTextsOfProject = `
             and ($2 = '' or v.issue_key is null or v.project_key = $2)`

type RankedWords struct {
	Standing, Bounds, Documents, Others json.RawMessage `json:"-" dispatch:"private"`
}

func (w RankedWords) With(other RankedWords) RankedWords {
	return RankedWords{JoinedJSON(w.Standing, other.Standing), JoinedJSON(w.Bounds, other.Bounds), JoinedJSON(w.Documents, other.Documents), JoinedJSON(w.Others, other.Others)}
}

func (w RankedWords) Encoded() json.RawMessage {
	return slices.Concat([]byte(`{"standing":`), w.Standing, []byte(`,"bounds":`), w.Bounds, []byte(`,"documents":`), w.Documents, []byte(`,"others":`), w.Others, []byte(`}`))
}

func JoinedJSON(a, b json.RawMessage) json.RawMessage {
	const empty = len(`[]`)
	switch {
	case b == nil:
		return a
	case len(a) <= empty:
		return b
	case len(b) <= empty:
		return a
	}
	return slices.Concat(a[:len(a)-1], []byte(","), b[1:])
}

const (
	SearchWordsMemory      = `set local work_mem = '64MB'`
	SearchWordsMemoryReset = `set local work_mem to default`
)

func SearchAsOfIssueOf(row string) string {
	return `
    cross join lateral (select (select k.issues from text_issues_by_key k) -> ` + row + `.issue_key as at_cut offset 0) held
    cross join lateral (select held.at_cut ->> 0 as project_key, held.at_cut ->> 1 as title, held.at_cut ->> 2 as status,
                               (held.at_cut ->> 3)::timestamptz as updated_at) i`
}
