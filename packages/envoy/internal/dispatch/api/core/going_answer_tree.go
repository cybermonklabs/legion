package core

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/roleframe"
)

const goingAnswerTreeMember = "text_tree"

type GoingAnswerTree struct{ text going.AnswerText }

func (a *GoingAnswerTree) endingWithTree(ctx context.Context, event string, data map[string]json.RawMessage) (map[string]json.RawMessage, bool, error) {
	a.text.Add(event, roleframe.JSONText(data["text"]))
	if !(going.Event{Name: event}).Terminal() || roleframe.JSONText(data["code"]) == contracts.GoingErrorAnswerWithdrawn {
		return nil, false, nil
	}
	text := a.text.String()
	var tree displaymodel.DisplayTree
	reader := texttrees.Built(ctx, true)
	reader.TextIn(pmdoc.DisplayAnswer, &tree, text)
	reader.Resolve()
	if reader.Err() != nil {
		return nil, false, reader.Err()
	}
	if tree == nil {
		return nil, false, nil
	}
	ending := maps.Clone(data)
	ending[goingAnswerTreeMember] = json.RawMessage(tree)
	return ending, true, nil
}

func (a *GoingAnswerTree) Streamed(ctx context.Context, frames []GoingEvent) error {
	if a == nil {
		return nil
	}
	for index := range frames {
		event := &frames[index].Event
		stored, err := json.Marshal(event.Data)
		if err != nil {
			return err
		}
		var data map[string]json.RawMessage
		if err := json.Unmarshal(stored, &data); err != nil {
			return fmt.Errorf("decode frame %d: %w", frames[index].Sequence, err)
		}
		ending, ok, err := a.endingWithTree(ctx, event.Name, data)
		if err != nil {
			return err
		}
		if ok {
			event.Data = ending
		}
	}
	return nil
}

func framesWithAnswerTree(ctx context.Context, frames []model.GraphFrame) []model.GraphFrame {
	var answer GoingAnswerTree
	for index, frame := range frames {
		ending, ok, err := answer.endingWithTree(ctx, frame.Name, frame.Data)
		if err != nil {
			texttrees.DisplayFailure(ctx, err)
			return nil
		}
		if ok {
			frames = slices.Clone(frames)
			frames[index].Data = ending
		}
	}
	return frames
}
