package goingkit

import (
	"encoding/json"
	"fmt"
	"maps"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const goingAnswerTreeMember = "text_tree"

type GoingAnswerTree struct{ text going.AnswerText }

func (a *GoingAnswerTree) EndingWithTree(event string, data map[string]json.RawMessage) (map[string]json.RawMessage, bool) {
	a.text.Add(event, jsonText(data["text"]))
	if !(going.Event{Name: event}).Terminal() || jsonText(data["code"]) == contracts.GoingErrorAnswerWithdrawn {
		return nil, false
	}
	text := a.text.String()
	tree := pmdoc.DisplayJSONOf(pmdoc.TextSum(text), text, pmdoc.DisplayAnswer)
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
		if ending, ok := a.EndingWithTree(event.Name, data); ok {
			event.Data = ending
		}
	}
	return nil
}

func jsonText(raw json.RawMessage) string {
	var text string
	if raw == nil || json.Unmarshal(raw, &text) != nil {
		return ""
	}
	return text
}
