package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A keyed write's kept answer can name items its caller could read when the write was answered
// and may not read when it repeats the write: the offers of a related-item check
// (model.Suggestions' related and other_projects), wherever a check's result rides in the answer
// - a create's advice, a document edit's decision-block checks, the whole answer of the related
// routes - and the near copies the near-copy gate named, in a create's title_matches and
// likely_duplicate, in the near_copy_check note of a create it let in unchecked
// (nearCopyCheckUnrecorded) and in a 409 POSSIBLE_DUPLICATE's candidates. A replay answers its
// caller as a read does now, so it leaves out each such item the caller may not read now
// (heldLessUnreadableNames), and answers every other byte as the key kept it.

// keptReader is whose reading of an item a kept answer's name of it is held to: the reading of the
// step that named it.
type keptReader int

const (
	// offerReader reads an item as the related-item check reads it: as a reader who proves no
	// author (relatedSearch), in the projects the caller may read now (relatedInput.viewer).
	offerReader keptReader = iota
	// nearCopyReader reads an issue as the near-copy gate reads it: as the caller, in the projects
	// it may read now.
	nearCopyReader
)

// keptName is one item a kept answer names: its kind and its id as the answer names them, the
// reading it is held to, and the bytes of the answer that name it, stored[start:end].
type keptName struct {
	kind, id   string
	reader     keptReader
	start, end int
}

// keptSpan is the bytes stored[start:end] of a kept answer.
type keptSpan struct{ start, end int }

// keptPlace is one place of a kept answer that names items: a list, each element of which names one
// and is that name's bytes, or an object member whose value names one, whose name's bytes are the
// whole member with the comma that parts it from a neighbour, so that cutting out a name of either
// leaves the answer whole. text, set on a refusal's candidates alone, is the bytes of the
// refusal's error text, which names its first candidate (possibleDuplicateText). unreadable, set
// on a note that names its one near copy in its text alone, is the bytes that stand in for the
// note's own where its caller may not read that near copy, since the note says more than the name.
type keptPlace struct {
	names      []keptName
	text       keptSpan
	unreadable []byte
}

// keptPlacesOf is every place of stored, a kept answer's bytes, that names items. A check's result
// is an object that carries an outcome text beside its lists, as every model.Suggestions does; a
// near copies' refusal is an object whose code is POSSIBLE_DUPLICATE (issueDuplicateError). The
// lists of an object that is neither are no names of these, and are left as they are. An answer
// that is no JSON, none kept included, names nothing.
func keptPlacesOf(stored []byte) []keptPlace {
	var places []keptPlace
	if holdKeptPlaces(json.NewDecoder(bytes.NewReader(stored)), stored, &places) != nil {
		return nil
	}
	return places
}

// keptMembers is each member holdKeptPlaces reads whole rather than walks: those that say what an
// object is, and those that name items.
var keptMembers = map[string]bool{
	"outcome": true, "code": true, "error": true,
	"related": true, "other_projects": true, "title_matches": true, "likely_duplicate": true, "candidates": true,
	"near_copy_check": true,
}

// holdKeptPlaces reads the next value of decoder, a part of stored, and adds to places each place
// of it that names items.
func holdKeptPlaces(decoder *json.Decoder, stored []byte, places *[]keptPlace) error {
	opened, err := decoder.Token()
	if err != nil {
		return err
	}
	switch opened {
	case json.Delim('['):
		for decoder.More() {
			if err := holdKeptPlaces(decoder, stored, places); err != nil {
				return err
			}
		}
	case json.Delim('{'):
		var result, refusal bool
		var offers, nearCopies []keptPlace
		var candidates *keptPlace
		var text keptSpan
		for first := true; decoder.More(); first = false {
			// The end of the token before the member's name: the object's opening brace, or the
			// value before it, which the comma that parts the two follows.
			before := int(decoder.InputOffset())
			token, err := decoder.Token()
			if err != nil {
				return err
			}
			name, _ := token.(string)
			if !keptMembers[name] {
				if err := holdKeptPlaces(decoder, stored, places); err != nil {
					return err
				}
				continue
			}
			var member json.RawMessage
			if err := decoder.Decode(&member); err != nil {
				return err
			}
			// The decoder stands at the member's last byte, and member is its bytes exactly.
			end := int(decoder.InputOffset())
			start := end - len(member)
			switch name {
			case "outcome":
				result = len(member) > 0 && member[0] == '"'
			case "code":
				var code string
				refusal = json.Unmarshal(member, &code) == nil && code == apicode.PossibleDuplicate.Name()
			case "error":
				text = keptSpan{start, end}
			case "related", "other_projects":
				if names := keptNameList(member, start, offerReader); len(names) > 0 {
					offers = append(offers, keptPlace{names: names})
				}
			case "title_matches":
				if names := keptNameList(member, start, nearCopyReader); len(names) > 0 {
					nearCopies = append(nearCopies, keptPlace{names: names})
				}
			case "candidates":
				if names := keptNameList(member, start, nearCopyReader); len(names) > 0 {
					candidates = &keptPlace{names: names}
				}
			case "likely_duplicate":
				if named, ok := keptNameOf(member, nearCopyReader); ok {
					named.start, named.end = before, end
					if first {
						named.end = afterComma(stored, end)
					}
					nearCopies = append(nearCopies, keptPlace{names: []keptName{named}})
				}
			case "near_copy_check":
				var note string
				if json.Unmarshal(member, &note) != nil {
					break
				}
				if key, ok := nearCopyCheckUnrecordedKey(note); ok {
					// A string marshals with no error.
					stand, _ := json.Marshal(nearCopyCheckUnrecordedUnreadable)
					nearCopies = append(nearCopies, keptPlace{
						names:      []keptName{{kind: "issue", id: key, reader: nearCopyReader, start: start, end: end}},
						unreadable: stand,
					})
				}
			}
		}
		if result {
			*places = append(append(*places, offers...), nearCopies...)
		}
		if refusal && candidates != nil {
			candidates.text = text
			*places = append(*places, *candidates)
		}
	default:
		// A text, a number, a boolean or null: it names nothing, and has no end to read.
		return nil
	}
	_, err = decoder.Token()
	return err
}

// afterComma is the place past the comma that follows stored[at:], and any space before it, or at
// itself where no comma follows: the end of a first member that leaves its object whole once it is
// cut out.
func afterComma(stored []byte, at int) int {
	next := at
	for next < len(stored) && (stored[next] == ' ' || stored[next] == '\t' || stored[next] == '\r' || stored[next] == '\n') {
		next++
	}
	if next < len(stored) && stored[next] == ',' {
		return next + 1
	}
	return at
}

// keptNameList is the names of list, one member of a kept answer that stands at byte at of it,
// each element held to reader: each with its kind, its id and the bytes it takes there. A member
// that is no list, or whose elements do not each name an item, names nothing, so nothing of it is
// ever left out.
func keptNameList(list []byte, at int, reader keptReader) []keptName {
	decoder := json.NewDecoder(bytes.NewReader(list))
	if opened, err := decoder.Token(); err != nil || opened != json.Delim('[') {
		return nil
	}
	var names []keptName
	for decoder.More() {
		var element json.RawMessage
		if err := decoder.Decode(&element); err != nil {
			return nil
		}
		named, ok := keptNameOf(element, reader)
		if !ok {
			return nil
		}
		named.end = at + int(decoder.InputOffset())
		named.start = named.end - len(element)
		names = append(names, named)
	}
	return names
}

// keptNameOf is the item value names, held to reader: an offer names its kind and its id
// (model.WriteSuggestion), and a near copy is an issue it names by its key
// (model.DuplicateCandidate). ok is false for a value that names no item so.
func keptNameOf(value []byte, reader keptReader) (keptName, bool) {
	var item struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
		Key  string `json:"key"`
	}
	if json.Unmarshal(value, &item) != nil {
		return keptName{}, false
	}
	if reader == nearCopyReader {
		return keptName{kind: "issue", id: item.Key, reader: reader}, item.Key != ""
	}
	return keptName{kind: item.Kind, id: item.ID, reader: reader}, item.Kind != "" && item.ID != ""
}

// possibleDuplicateText is the error text of a 409 POSSIBLE_DUPLICATE, which names the first issue
// its candidates hold.
func possibleDuplicateText(candidate model.DuplicateCandidate) string {
	return fmt.Sprintf("possible duplicate of %s: %s", candidate.Key, candidate.Title)
}

// possibleDuplicateUnreadableText is the error text of a replayed 409 POSSIBLE_DUPLICATE whose
// candidates its caller may read none of now: the refusal stands, as the key kept it, and names no
// issue.
var possibleDuplicateUnreadableText = fmt.Sprintf(
	"possible duplicate of an issue the caller may no longer read: this request wrote nothing, so it may be sent again under a new %s",
	contracts.IdempotencyKeyHeader)

// answerLessNames is stored, a kept answer's bytes, with each name of places that readable marks
// false left out; readable holds one mark a name, in the places' order. A place whose every name is
// readable keeps its bytes. A list that loses any is written again from its first name to its last
// as the names it keeps, each its own kept bytes, with a comma between two, so a list that keeps
// none is the empty list; a member that loses its one name is cut out whole; a note that names its
// near copy in its text alone is answered as its stand-in (keptPlace.unreadable); and a refusal
// that loses its first candidate names its first kept one in its error text instead
// (possibleDuplicateText), or none (possibleDuplicateUnreadableText). Everything else is copied as
// it stands.
func answerLessNames(stored []byte, places []keptPlace, readable []bool) []byte {
	type edit struct {
		span keptSpan
		with []byte
	}
	var edits []edit
	at := 0
	for _, place := range places {
		marks := readable[at : at+len(place.names)]
		at += len(place.names)
		if !slices.Contains(marks, false) {
			continue
		}
		if place.unreadable != nil {
			edits = append(edits, edit{keptSpan{place.names[0].start, place.names[0].end}, place.unreadable})
			continue
		}
		var kept [][]byte
		first := -1
		for index, name := range place.names {
			if marks[index] {
				kept = append(kept, stored[name.start:name.end])
				if first < 0 {
					first = index
				}
			}
		}
		edits = append(edits, edit{keptSpan{place.names[0].start, place.names[len(place.names)-1].end}, bytes.Join(kept, []byte(","))})
		if place.text != (keptSpan{}) && !marks[0] {
			text := possibleDuplicateUnreadableText
			var candidate model.DuplicateCandidate
			if first >= 0 && json.Unmarshal(stored[place.names[first].start:place.names[first].end], &candidate) == nil {
				text = possibleDuplicateText(candidate)
			}
			// A string marshals with no error.
			encoded, _ := json.Marshal(text)
			edits = append(edits, edit{place.text, encoded})
		}
	}
	slices.SortFunc(edits, func(a, b edit) int { return a.span.start - b.span.start })
	answer := make([]byte, 0, len(stored))
	copied := 0
	for _, change := range edits {
		answer = append(append(answer, stored[copied:change.span.start]...), change.with...)
		copied = change.span.end
	}
	return append(answer, stored[copied:]...)
}

// keptNamesReadableQuery answers which items a kept answer names (keptPlacesOf) its caller may read
// now: $1, $2 and $3 are each name's kind, id and whether it is a near copy, pairwise, $4 the
// credential of a reader who proves no author and $5 the caller's (refs.VisibilityArg), and $6 the
// caller's viewer (access.VisibilityArgument). It answers the place in those lists, from 1, of each
// item that passes the tests of the step that named it. An offer passes the two the related-item
// check makes of every row it ranks: the registry's predicate over the item's node for a reader
// who proves no author (refs.VisibleEnd, as searchKindsCTE binds it), and the rule of project
// access over the item's own row, by its primary key (access's IssueProjectClause,
// DocumentClause, ItemOwnerClause and MessageClause). A near copy, which the gate names by its key,
// passes the issue's predicate for the caller (refs.VisibleKind) and the rule over the issue's
// project.
var keptNamesReadableQuery = `
select named.place
  from unnest($1::text[], $2::text[], $3::boolean[]) with ordinality as named (kind, id, near, place)
 where case when named.near
       then named.kind = 'issue'
            and ` + refs.VisibleKind("issue", "named.id", "$5") + `
            and ` + access.IssueProjectClause("named.id", "$6") + `
       else ` + refs.VisibleEnd(searchRowKinds, `case named.kind when 'document' then 'artifact' else named.kind end`, "named.id", false, "$4") + `
            and case named.kind
              when 'issue' then ` + access.IssueProjectClause("named.id", "$6") + `
              when 'document' then exists (select from artifacts a
                where a.id = ` + store.CastableUUID("named.id") + ` and ` + access.DocumentClause("a", "$6") + ` offset 0)
              when 'comment' then exists (select from comments c
                where c.id = ` + store.CastableUUID("named.id") + ` and ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$6") + ` offset 0)
              when 'ask' then exists (select from asks k
                where k.id = ` + store.CastableUUID("named.id") + `
                  and ` + access.ItemOwnerClause("k.issue_key", "coalesce(k.artifact_id, k.block_artifact_id)", "$6") + ` offset 0)
              when 'message' then exists (select from messages m
                where m.id = ` + store.CastableUUID("named.id") + ` and ` + access.MessageClause("m", "$6") + ` offset 0)
              else false end
       end`

// heldLessUnreadableNames is held with its kept answer less each item it names that r's caller
// may not read now (keptPlacesOf, answerLessNames), and held as it is where its caller may read
// every one, or it names none, so such a replay is its first answer byte for byte.
func (s *server) heldLessUnreadableNames(r *http.Request, held heldRequestKey) (heldRequestKey, error) {
	if !held.kept {
		return held, nil
	}
	places := keptPlacesOf(held.response)
	if len(places) == 0 {
		return held, nil
	}
	readable, err := s.readableKeptNames(r, places)
	if err != nil {
		return held, err
	}
	if !slices.Contains(readable, false) {
		return held, nil
	}
	held.response = answerLessNames(held.response, places, readable)
	return held, nil
}

// readableKeptNames marks each name of places, in their order, that r's caller may read now
// (keptNamesReadableQuery). The caller is resolved as callerViewer resolves it, on a context its
// access-log line is masked from.
func (s *server) readableKeptNames(r *http.Request, places []keptPlace) ([]bool, error) {
	var kinds, ids []string
	var near []bool
	for _, place := range places {
		for _, name := range place.names {
			kinds, ids, near = append(kinds, name.kind), append(ids, name.id), append(near, name.reader == nearCopyReader)
		}
	}
	caller, _, err := s.optionalActor(r.WithContext(accesslog.Detached(r.Context())))
	if err != nil {
		return nil, err
	}
	viewer, err := s.viewerOf(r.Context(), caller)
	if err != nil {
		return nil, err
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), keptNamesReadableQuery, kinds, ids, near,
		refs.VisibilityArg(model.Actor{}), refs.VisibilityArg(caller), access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which items a kept answer names its caller may read now: %w", err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("read which items a kept answer names its caller may read now: %w", err)
	}
	readable := make([]bool, len(kinds))
	for _, place := range read {
		readable[place-1] = true
	}
	return readable, nil
}
