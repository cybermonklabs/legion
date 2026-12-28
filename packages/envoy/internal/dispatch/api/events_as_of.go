package api

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func (s *server) newestEventIDAtTheCut(ctx context.Context) (int64, error) {
	var newest *int64
	if err := s.deps.Store.Pool.QueryRow(ctx, asof.NewestEventIDStatement).Scan(&newest); err != nil {
		return 0, fmt.Errorf("read the newest event id at the cut: %w", err)
	}
	if newest == nil {
		return 0, nil
	}
	return *newest, nil
}

func eventPageAtTheCut(ctx context.Context, events []model.Event) error {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut {
		return nil
	}
	at := elementsOf("")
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
			if deletedSinceTheCut(mark.DeletedAt, cut) {
				leaveOut(ctx, place+"/body")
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
		leaveOut(ctx, place+"/"+model.ReferencedByCountKey)
		leaveOutAskParts(ctx, place, len(ask.Options), ask.Answer != nil)
	}
	return nil
}

func leaveOutAskParts(ctx context.Context, place string, options int, answered bool) {
	leaveOut(ctx, place+"/revision")
	option := elementsOf(place + "/options")
	for index := range options {
		leaveOut(ctx, option(index)+"/id")
	}
	if answered {
		leaveOut(ctx, place+"/answer/id")
	}
}
