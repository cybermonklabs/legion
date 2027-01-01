package core

import (
	"context"
	"encoding/json"

	"slices"
	"strconv"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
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

type AsksAtTheCut struct {
	Moved, WordingUnknown map[string]bool `json:"-" dispatch:"private"`
}

func (r *AsksAtTheCut) LeaveOut(ctx context.Context, results []displaymodel.SearchResult, asks []string, trees bool) {
	for index, result := range results {
		if result.Kind != "ask" {
			continue
		}
		place := "/results/" + strconv.Itoa(index)
		lost := !slices.Contains(asks, result.ID)
		if lost || r.Moved[result.ID] {
			asof.LeaveOut(ctx, place+"/href")
		}
		if lost || r.WordingUnknown[result.ID] {
			asof.LeaveOut(ctx, place+"/snippet")
			if trees {
				asof.LeaveOut(ctx, place+"/snippet_tree")
				asof.LeaveOut(ctx, place+"/snippet_tree_task_comments")
			}
		}
	}
}
