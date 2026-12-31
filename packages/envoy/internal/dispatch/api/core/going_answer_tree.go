package core

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
)

const goingAnswerTreeMember = "text_tree"

type GoingAnswerTree struct{ text going.AnswerText }

func (a *GoingAnswerTree) endingWithTree(event string, data map[string]json.RawMessage) (map[string]json.RawMessage, bool) {
	a.text.Add(event, roleframe.JSONText(data["text"]))
	if !(going.Event{Name: event}).Terminal() || roleframe.JSONText(data["code"]) == contracts.GoingErrorAnswerWithdrawn {
		return nil, false
	}
	text := a.text.String()
	tree := texttrees.Build(pmdoc.TextSum(text), text, pmdoc.DisplayAnswer)
	if tree == nil {
		return nil, false
	}
	ending := maps.Clone(data)
	ending[goingAnswerTreeMember] = tree
	return ending, true
}

func (a *GoingAnswerTree) Streamed(frames []GoingEvent) error {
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
		if ending, ok := a.endingWithTree(event.Name, data); ok {
			event.Data = ending
		}
	}
	return nil
}

func framesWithAnswerTree(frames []model.GraphFrame) []model.GraphFrame {
	var answer GoingAnswerTree
	for index, frame := range frames {
		if ending, ok := answer.endingWithTree(frame.Name, frame.Data); ok {
			frames = slices.Clone(frames)
			frames[index].Data = ending
		}
	}
	return frames
}
