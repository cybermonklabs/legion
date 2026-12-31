package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type keptReader int

const (
	offerReader keptReader = iota
	nearCopyReader
	everyProjectReader
)

type keptName struct {
	kind, id   string
	reader     keptReader
	start, end int
}

type keptSpan struct{ start, end int }

type keptPlace struct {
	names      []keptName
	text       keptSpan
	unreadable []byte
	member     keptSpan
}

func keptPlacesOf(stored []byte) []keptPlace {
	var places []keptPlace
	if holdKeptPlaces(json.NewDecoder(bytes.NewReader(stored)), stored, &places) != nil {
		return nil
	}
	return places
}

var keptMembers = map[string]bool{
	"outcome": true, "code": true, "error": true,
	"related": true, "other_projects": true, "title_matches": true, "likely_duplicate": true, "candidates": true,
	"near_copy_check": true, "design_gates": true, "spec_form": true,
}

func holdKeptPlaces(decoder *json.Decoder, stored []byte, places *[]keptPlace) error {
	opened, err := decoder.Token()
	if err != nil {
		return err
	}
	opening, outer, specForm := int(decoder.InputOffset())-1, len(*places), false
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
			end := int(decoder.InputOffset())
			start := end - len(member)
			whole := keptSpan{before, end}
			if first {
				whole.end = afterComma(stored, end)
			}
			switch name {
			case "spec_form":
				named := keptName{reader: everyProjectReader, start: before, end: end}
				if first {
					named.end = afterComma(stored, end)
				}
				*places = append(*places, keptPlace{names: []keptName{named}})
			case "outcome":
				result = len(member) > 0 && member[0] == '"'
			case "code":
				var code string
				_ = json.Unmarshal(member, &code)
				refusal, specForm = code == apicode.PossibleDuplicate.Name(), code == apicode.SpecForm.Name()
			case "error":
				text = keptSpan{start, end}
			case "related", "other_projects":
				if names := keptNameList(member, start, offerReader); len(names) > 0 {
					offers = append(offers, keptPlace{names: names})
				}
			case "design_gates":
				if names := keptNameList(member, start, nearCopyReader); len(names) > 0 {
					*places = append(*places, keptPlace{names: names, member: whole})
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
					named.start, named.end = whole.start, whole.end
					nearCopies = append(nearCopies, keptPlace{names: []keptName{named}})
				}
			case "near_copy_check":
				var note string
				if json.Unmarshal(member, &note) != nil {
					break
				}
				if key, ok := nearCopyCheckUnrecordedKey(note); ok {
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
		return nil
	}
	if _, err = decoder.Token(); err != nil || !specForm {
		return err
	}
	end := int(decoder.InputOffset())
	*places = append((*places)[:outer], keptPlace{
		names:      []keptName{{reader: everyProjectReader, start: opening, end: end}},
		unreadable: specFormLessFindings(stored[opening:end]),
	})
	return nil
}

var specFormUnlisted = specform.Words{
	Refusal: "Dispatch refused this request when it was first sent, because a text breaks the form of The Spec. " +
		"This repeat lists no finding, because you may not read every project.",
	NextStep: "Send the request again under a new " + contracts.IdempotencyKeyHeader +
		". Dispatch then checks the form again and names what you may read.",
}

func specFormLessFindings(refusal []byte) []byte {
	members, _ := apirefusal.ObjectMembers(refusal)
	less := make([]apirefusal.Member, 0, len(members))
	for _, member := range members {
		switch member.Name {
		case "error", "detail":
			member.Value, _ = json.Marshal(specFormUnlisted.String())
		case "refusal":
			member.Value, _ = json.Marshal(specFormUnlisted.Refusal)
		case "next_step":
			member.Value, _ = json.Marshal(specFormUnlisted.NextStep)
		case "findings":
			member.Value = json.RawMessage("[]")
		case "changes_reason":
			continue
		}
		less = append(less, member)
	}
	return apirefusal.JoinMembers(less)
}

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

func keptNameOf(value []byte, reader keptReader) (keptName, bool) {
	var item struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
		Key  string `json:"key"`
		// A design gate names its issue so.
		Issue string `json:"issue"`
	}
	if json.Unmarshal(value, &item) != nil {
		return keptName{}, false
	}
	if reader == nearCopyReader {
		key := cmp.Or(item.Key, item.Issue)
		return keptName{kind: "issue", id: key, reader: reader}, key != ""
	}
	return keptName{kind: item.Kind, id: item.ID, reader: reader}, item.Kind != "" && item.ID != ""
}

var possibleDuplicateUnreadableText = fmt.Sprintf(
	"possible duplicate of an issue the caller may no longer read: this request wrote nothing, so it may be sent again under a new %s",
	contracts.IdempotencyKeyHeader)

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
		if place.member != (keptSpan{}) && !slices.Contains(marks, true) {
			edits = append(edits, edit{place.member, nil})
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
				text = core.PossibleDuplicateText(candidate)
			}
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

var keptNamesReadableQuery = `
select named.place
  from unnest($1::text[], $2::text[], $3::boolean[], $7::boolean[]) with ordinality as named (kind, id, near, every, place)
 where case when named.every
       then ` + access.EveryProjectClause("$6") + `
       when named.near
       then named.kind = 'issue'
            and ` + refs.VisibleKind("issue", "named.id", "$5") + `
            and ` + access.IssueProjectClause("named.id", "$6") + `
       else ` + refs.VisibleEnd(core.SearchRowKinds, `case named.kind when 'document' then 'artifact' else named.kind end`, "named.id", false, "$4") + `
            and case named.kind
              when 'issue' then ` + access.IssueProjectClause("named.id", "$6") + `
              when 'document' then exists (select from artifacts a
                where a.id = ` + store.CastableUUID("named.id") + ` and ` + access.DocumentClause("a", "$6") + ` offset 0)
              when 'comment' then exists (select from comments c
                where c.id = ` + store.CastableUUID("named.id") + ` and ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$6") + `
                  and ` + refs.StatusCommentBodySQL("c.body", "c.author", "$6") + ` = c.body offset 0)
              when 'ask' then exists (select from ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID) + ` k
                where k.id = ` + store.CastableUUID("named.id") + `
                  and ` + access.ItemOwnerClause("k.issue_key", "coalesce(k.artifact_id, k.block_artifact_id)", "$6") + ` offset 0)
              when 'message' then exists (select from messages m
                where m.id = ` + store.CastableUUID("named.id") + ` and ` + access.MessageClause("m", "$6") + ` offset 0)
              else false end
       end`

// heldAnswerNow is the answer that a key holds less each item it names that its caller may not read
// now, and less its spec_form, or the findings of its SPEC_FORM refusal, for a caller who does not
// see every project, since neither a count of terms nor the words of a finding name a project to
// judge them by. It also answers whether the delete of an item that the answer still holds ended it.
// One snapshot reads the caller's access, the items and the deletes, so an item that the caller loses
// while they run is left out or is not yet deleted: the answer never tells the caller of its delete.
func (s *server) heldAnswerNow(r *http.Request, held core.HeldRequestKey) (now core.HeldRequestKey, ended bool, err error) {
	ctx := asof.WithoutCut(r.Context())
	var places []keptPlace
	if held.Kept {
		places = keptPlacesOf(held.Response)
	}
	if viewer, read := core.ViewerFrom(ctx); read && access.SeesEveryRow(viewer) {
		places = slices.DeleteFunc(places, func(place keptPlace) bool { return place.member != (keptSpan{}) })
	}
	if len(places) == 0 {
		ended, err = answerEndedByDelete(ctx, s.Deps.Store.Pool, held)
		return held, ended, err
	}
	caller, _, ok := core.AdmittedCallerOf(r)
	if !ok {
		return held, false, core.ErrNoAdmittedCaller
	}
	err = s.InReadSnapshot(ctx, func(tx pgx.Tx) error {
		readable, err := readableKeptNames(ctx, tx, caller, places)
		if err != nil {
			return err
		}
		if slices.Contains(readable, false) {
			held.Response = answerLessNames(held.Response, places, readable)
		}
		ended, err = answerEndedByDelete(ctx, tx, held)
		return err
	})
	return held, ended, err
}

func readableKeptNames(ctx context.Context, tx pgx.Tx, caller model.Actor, places []keptPlace) ([]bool, error) {
	defer core.AuthTimeOf(ctx).Span()()
	var kinds, ids []string
	var near, every []bool
	for _, place := range places {
		for _, name := range place.names {
			kinds, ids, near = append(kinds, name.kind), append(ids, name.id), append(near, name.reader == nearCopyReader)
			every = append(every, name.reader == everyProjectReader)
		}
	}
	viewer, err := access.Resolve(ctx, tx, caller)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, keptNamesReadableQuery, kinds, ids, near,
		refs.VisibilityArg(model.Actor{}), refs.VisibilityArg(caller), access.VisibilityArgument(viewer), every)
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

// keptAnswerFor is a kept answer less the hidden issues that its own members name. What the stored answer has behind its
// last brace stays, since the encoder of a cut one leaves it out and the repeat would tell by that that it was cut.
func (s *server) keptAnswerFor(r *http.Request, held core.HeldRequestKey) ([]byte, error) {
	ctx, stored := r.Context(), held.StoredSuccess()
	route, mounted := core.MountedRoute(ctx)
	if stored == nil || !mounted || !core.ViewerHidesRows(ctx) {
		return held.Response, nil
	}
	var cut []byte
	var err error
	if _, plan := route.Shape.Response.(model.PlanRecord); plan {
		cut, err = core.ProjectKeptPlan(ctx, s.Deps.Store.Pool, stored)
	} else {
		cut, err = (&documents.Server{Server: s.Server}).ProjectKeptApprovalRequest(ctx, *route, stored)
	}
	if err != nil || bytes.Equal(cut, stored) {
		return cut, err
	}
	return slices.Concat(cut, stored[bytes.LastIndexByte(stored, '}')+1:]), nil
}
