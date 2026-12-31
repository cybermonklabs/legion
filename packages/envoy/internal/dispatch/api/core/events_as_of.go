package core

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// EventPageAtTheCut leaves out of a page of events read at a past time what the records of that time
// do not give. The events are the elements of the array at prefix in the answer.
func EventPageAtTheCut(ctx context.Context, events []model.Event, prefix string) error {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut {
		return nil
	}
	at := asof.ElementsOf(prefix)
	for index := range events {
		kind := events[index].Type
		_, carriesBody := refs.EventPostKinds[kind]
		if !carriesBody && !askEventKinds[kind] {
			continue
		}
		raw, ok := events[index].Payload.(json.RawMessage)
		if !ok {
			return fmt.Errorf("decode %s payload: expected raw JSON", kind)
		}
		place := at(index) + "/payload"
		if carriesBody {
			var mark struct {
				DeletedAt *time.Time `json:"deleted_at"`
			}
			if err := json.Unmarshal(raw, &mark); err != nil {
				return fmt.Errorf("decode %s payload: %w", kind, err)
			}
			if DeletedSinceTheCut(mark.DeletedAt, cut) {
				asof.LeaveOut(ctx, place+"/body")
			}
			continue
		}
		options, answered := storedAskParts(raw)
		asof.LeaveOut(ctx, place+"/"+model.ReferencedByCountKey)
		asks.LeaveOutParts(ctx, place, options, answered)
	}
	return nil
}

func storedAskParts(stored json.RawMessage) (options int, answered bool) {
	members := model.StoredPayloadMembers(stored)
	var listed []json.RawMessage
	_ = json.Unmarshal(members["options"], &listed)
	return len(listed), members["answer"] != nil && string(members["answer"]) != "null"
}
