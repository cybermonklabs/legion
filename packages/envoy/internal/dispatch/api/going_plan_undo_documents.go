package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

// The kinds of record a Record row acts on, as goingRecordTargets names them and as the row's
// landing records so that an Undo knows which route puts the value back.
const (
	goingRecordDocument = "document"
	goingRecordThread   = "thread"
	goingRecordAsk      = "ask"
)

// goingRecordVisible answers whether the person running the Undo still reads the record a
// Record row changed.
func goingRecordVisible(ctx context.Context, reader *planBackend, effect *goingplan.Effect) error {
	_, err := reader.recordNow(ctx, effect)
	return err
}

// recordNow reads, through the person's own visibility, the record a landing names and the
// values of the fields that landing changed.
func (b *planBackend) recordNow(ctx context.Context, effect *goingplan.Effect) (map[string]json.RawMessage, error) {
	var snapshot goingRecordSnapshot
	var err error
	switch goingRecordKindOf(effect) {
	case goingRecordDocument:
		snapshot, err = b.recordDocument(ctx, "", effect.Item)
	case goingRecordThread:
		snapshot, err = b.recordThread(ctx, effect.Item)
	default:
		snapshot, err = b.recordAsk(ctx, effect.Item)
	}
	if err != nil {
		return nil, err
	}
	return map[string]json.RawMessage{
		"name":     goingValue(snapshot.Name),
		"body":     goingValue(snapshot.Body),
		"question": goingValue(snapshot.Question),
		"state":    goingValue(snapshot.State),
	}, nil
}

// goingRecordKindOf is the kind of record a landing names: a document and a thread each name
// themselves in the landing, and an ask names neither.
func goingRecordKindOf(effect *goingplan.Effect) string {
	switch {
	case effect.Artifact != "":
		return goingRecordDocument
	case effect.Comment != "":
		return goingRecordThread
	default:
		return goingRecordAsk
	}
}

// prepareGoingRecordUndo builds the call that puts a Record row's change back, through the
// same route a person would use. A value somebody else has changed since is kept as it stands
// and named in the receipt, never written over, and a change Dispatch offers no way back from
// is kept with the reason.
func (s *server) prepareGoingRecordUndo(ctx context.Context, reader *planBackend, effect *goingplan.Effect,
	line *goingplan.UndoLine) (goingplan.Call, *goingRouteMutation, error) {
	m := &goingRouteMutation{item: effect.Item, fields: effect.Fields}
	now, err := reader.recordNow(ctx, effect)
	if err != nil {
		return goingplan.Call{}, nil, err
	}
	if len(effect.Fields) != 1 {
		return goingplan.Call{}, nil, errGoingMutation
	}
	field := effect.Fields[0]
	call, undoable := goingRecordUndoCall(effect, field)
	switch {
	case !undoable:
		line.Fields = append(line.Fields, keptGoingField(field, nil))
		return goingplan.Call{}, m, nil
	case !goingplan.SameValue(now[field], effect.After[field]):
		line.Fields = append(line.Fields, keptGoingField(field, nil))
		return goingplan.Call{}, m, nil
	}
	m.recordBefore = now
	line.Fields = append(line.Fields, undoneGoingField(field))
	return call, m, nil
}

// goingRecordUndoCall is the call that writes a record's old value back, and whether Dispatch
// offers one at all: an ask that was answered, resolved, retracted or declined does not reopen,
// and a suggestion that was accepted or rejected is not undecided again.
func goingRecordUndoCall(effect *goingplan.Effect, field string) (goingplan.Call, bool) {
	id := url.PathEscape(effect.Item)
	body := func(member string) json.RawMessage {
		return goingValue(map[string]json.RawMessage{member: effect.Before[field]})
	}
	switch {
	case field == "name" && goingRecordKindOf(effect) == goingRecordDocument:
		return goingplan.Call{Method: http.MethodPatch, Path: "/api/v2/artifacts/" + id, Body: body("name")}, true
	case field == "body" && goingRecordKindOf(effect) == goingRecordThread:
		return goingplan.Call{Method: http.MethodPatch, Path: "/api/v2/comments/" + id, Body: body("body")}, true
	case field == "question" && goingRecordKindOf(effect) == goingRecordAsk:
		return goingplan.Call{Method: http.MethodPatch, Path: "/api/v2/asks/" + id, Body: body("question")}, true
	case field == "state" && goingRecordKindOf(effect) == goingRecordThread:
		var was string
		if err := json.Unmarshal(effect.Before[field], &was); err != nil || was != "open" && was != "resolved" {
			return goingplan.Call{}, false
		}
		var now string
		if err := json.Unmarshal(effect.After[field], &now); err != nil || now != "open" && now != "resolved" {
			return goingplan.Call{}, false
		}
		return goingplan.Call{Method: http.MethodPut, Path: "/api/v2/comments/" + id + "/state", Body: body("state")}, true
	}
	return goingplan.Call{}, false
}
