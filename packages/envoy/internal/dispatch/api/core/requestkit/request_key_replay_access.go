package requestkit

import (
	"bytes"
	"cmp"

	"encoding/json"
	"fmt"

	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type keptReader int

const (
	OfferReader keptReader = iota
	NearCopyReader
)

type KeptName struct {
	Kind, Id   string     `json:"-" dispatch:"private"`
	Reader     keptReader `json:"-" dispatch:"private"`
	Start, End int        `json:"-" dispatch:"private"`
}

type KeptSpan struct {
	Start, End int `json:"-" dispatch:"private"`
}

type KeptPlace struct {
	Names      []KeptName `json:"-" dispatch:"private"`
	Text       KeptSpan   `json:"-" dispatch:"private"`
	Unreadable []byte     `json:"-" dispatch:"private"`
	Member     KeptSpan   `json:"-" dispatch:"private"`
}

var KeptMembers = map[string]bool{
	"outcome": true, "code": true, "error": true,
	"related": true, "other_projects": true, "title_matches": true, "likely_duplicate": true, "candidates": true,
	"near_copy_check": true, "design_gates": true,
}

func AfterComma(stored []byte, at int) int {
	next := at
	for next < len(stored) && (stored[next] == ' ' || stored[next] == '\t' || stored[next] == '\r' || stored[next] == '\n') {
		next++
	}
	if next < len(stored) && stored[next] == ',' {
		return next + 1
	}
	return at
}

func KeptNameList(list []byte, at int, reader keptReader) []KeptName {
	decoder := json.NewDecoder(bytes.NewReader(list))
	if opened, err := decoder.Token(); err != nil || opened != json.Delim('[') {
		return nil
	}
	var names []KeptName
	for decoder.More() {
		var element json.RawMessage
		if err := decoder.Decode(&element); err != nil {
			return nil
		}
		named, ok := KeptNameOf(element, reader)
		if !ok {
			return nil
		}
		named.End = at + int(decoder.InputOffset())
		named.Start = named.End - len(element)
		names = append(names, named)
	}
	return names
}

func KeptNameOf(value []byte, reader keptReader) (KeptName, bool) {
	var item struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
		Key  string `json:"key"`
		// A design gate names its issue so.
		Issue string `json:"issue"`
	}
	if json.Unmarshal(value, &item) != nil {
		return KeptName{}, false
	}
	if reader == NearCopyReader {
		key := cmp.Or(item.Key, item.Issue)
		return KeptName{Kind: "issue", Id: key, Reader: reader}, key != ""
	}
	return KeptName{Kind: item.Kind, Id: item.ID, Reader: reader}, item.Kind != "" && item.ID != ""
}

var possibleDuplicateUnreadableText = fmt.Sprintf(
	"possible duplicate of an issue the caller may no longer read: this request wrote nothing, so it may be sent again under a new %s",
	contracts.IdempotencyKeyHeader)

func AnswerLessNames(stored []byte, places []KeptPlace, readable []bool) []byte {
	type edit struct {
		span KeptSpan
		with []byte
	}
	var edits []edit
	at := 0
	for _, place := range places {
		marks := readable[at : at+len(place.Names)]
		at += len(place.Names)
		if !slices.Contains(marks, false) {
			continue
		}
		if place.Unreadable != nil {
			edits = append(edits, edit{KeptSpan{place.Names[0].Start, place.Names[0].End}, place.Unreadable})
			continue
		}
		if place.Member != (KeptSpan{}) && !slices.Contains(marks, true) {
			edits = append(edits, edit{place.Member, nil})
			continue
		}
		var kept [][]byte
		first := -1
		for index, name := range place.Names {
			if marks[index] {
				kept = append(kept, stored[name.Start:name.End])
				if first < 0 {
					first = index
				}
			}
		}
		edits = append(edits, edit{KeptSpan{place.Names[0].Start, place.Names[len(place.Names)-1].End}, bytes.Join(kept, []byte(","))})
		if place.Text != (KeptSpan{}) && !marks[0] {
			text := possibleDuplicateUnreadableText
			var candidate model.DuplicateCandidate
			if first >= 0 && json.Unmarshal(stored[place.Names[first].Start:place.Names[first].End], &candidate) == nil {
				text = core.PossibleDuplicateText(candidate)
			}
			encoded, _ := json.Marshal(text)
			edits = append(edits, edit{place.Text, encoded})
		}
	}
	slices.SortFunc(edits, func(a, b edit) int { return a.span.Start - b.span.Start })
	answer := make([]byte, 0, len(stored))
	copied := 0
	for _, change := range edits {
		answer = append(append(answer, stored[copied:change.span.Start]...), change.with...)
		copied = change.span.End
	}
	return append(answer, stored[copied:]...)
}
