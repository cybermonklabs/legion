package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

const goingAnswerTreeMember = "text_tree"

type goingAnswerTree struct{ text going.AnswerText }

func (a *goingAnswerTree) endingWithTree(event string, data map[string]any) (map[string]any, bool) {
	piece, _ := data["text"].(string)
	a.text.Add(event, piece)
	if !(going.Event{Name: event}).Terminal() || data["code"] == contracts.GoingErrorAnswerWithdrawn {
		return nil, false
	}
	text := a.text.String()
	tree := builtDisplayTree(pmdoc.TextSum(text), text, pmdoc.DisplayAnswer)
	if tree == nil {
		return nil, false
	}
	ending := maps.Clone(data)
	ending[goingAnswerTreeMember] = tree
	return ending, true
}

func (a *goingAnswerTree) streamed(frames []goingEvent) error {
	if a == nil {
		return nil
	}
	for index := range frames {
		event := &frames[index].Event
		stored, err := json.Marshal(event.Data)
		if err != nil {
			return err
		}
		var data map[string]any
		decoder := json.NewDecoder(bytes.NewReader(stored))
		decoder.UseNumber()
		if err := decoder.Decode(&data); err != nil {
			return fmt.Errorf("decode frame %d: %w", frames[index].Sequence, err)
		}
		if ending, ok := a.endingWithTree(event.Name, data); ok {
			event.Data = ending
		}
	}
	return nil
}

func framesWithAnswerTree(frames []model.GraphFrame) []model.GraphFrame {
	var answer goingAnswerTree
	for index, frame := range frames {
		if ending, ok := answer.endingWithTree(frame.Name, frame.Data); ok {
			frames = slices.Clone(frames)
			frames[index].Data = ending
		}
	}
	return frames
}
