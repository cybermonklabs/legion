package core

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func EventPageAtTheCut(ctx context.Context, events []model.Event) error {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut {
		return nil
	}
	at := ElementsOf("")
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
				LeaveOut(ctx, place+"/body")
			}
			continue
		}
		var ask struct {
			Options []struct{} `json:"options"`
			Answer  *struct{}  `json:"answer"`
		}
		if err := json.Unmarshal(raw, &ask); err != nil {
			return fmt.Errorf("decode %s payload: %w", kind, err)
		}
		LeaveOut(ctx, place+"/"+model.ReferencedByCountKey)
		leaveOutAskParts(ctx, place, len(ask.Options), ask.Answer != nil)
	}
	return nil
}

func leaveOutAskParts(ctx context.Context, place string, options int, answered bool) {
	LeaveOut(ctx, place+"/revision")
	option := ElementsOf(place + "/options")
	for index := range options {
		LeaveOut(ctx, option(index)+"/id")
	}
	if answered {
		LeaveOut(ctx, place+"/answer/id")
	}
}
