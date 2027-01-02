package asks

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

var ErrNodeAnswerUnreadable = errors.New("the node holds an answer that does not parse")

func IsAnswerKind(kind string) bool {
	switch kind {
	case graphstore.TupleAnswerState, graphstore.TupleAnswer, graphstore.TupleSelected,
		graphstore.TupleAnsweredAt, graphstore.TupleAnswerAct, graphstore.TupleAnsweredBy, graphstore.TupleResolution:
		return true
	}
	return false
}

type NodeFact struct {
	Kind   string `json:"kind"`
	ToKind string `json:"to_kind"`
	ToID   string `json:"to_id"`
}

func readNodeAnswer(encoded []byte) (NodeAnswer, error) {
	if encoded == nil {
		return NodeAnswer{}, nil
	}
	var facts []NodeFact
	if err := json.Unmarshal(encoded, &facts); err != nil {
		return NodeAnswer{}, fmt.Errorf("the node's answer: %w", err)
	}
	node := NodeAnswer{Named: true}
	for _, fact := range facts {
		if err := node.Read(fact.Kind, fact.ToID); err != nil {
			return NodeAnswer{}, err
		}
	}
	return node, nil
}

func ReadAnswer(askID, state string, answer, nodeAnswer []byte) (Ask, error) {
	ask, node, err := rowAndNode(askID, state, answer, nodeAnswer)
	node.ApplyTo(&ask)
	return ask, err
}

// PersonsOwn says whether the answer that ReadAnswer reads from the same columns is one that its
// person gave themselves, and not a session or a token for them. An older answer's node holds no act
// even where an agent gave it, so ReadAnswer takes the act from the row alone. So where the ask has a
// node, the row has to hold the node's answer: where it does not, ReadAnswer leaves the act out, and
// an agent's answer would look like the person's own.
func PersonsOwn(askID, state string, answer, nodeAnswer []byte) (bool, error) {
	ask, node, err := rowAndNode(askID, state, answer, nodeAnswer)
	row := ask.Answer
	node.ApplyTo(&ask)
	return ask.Answer != nil && ask.Answer.Act == nil && (!node.Named || row != nil && node.Gave(*row)), err
}

func rowAndNode(askID, state string, answer, nodeAnswer []byte) (Ask, NodeAnswer, error) {
	ask := Ask{ID: askID, State: state}
	if len(answer) > 0 {
		ask.Answer = new(model.AskAnswer)
		if err := json.Unmarshal(answer, ask.Answer); err != nil {
			return Ask{}, NodeAnswer{}, fmt.Errorf("decode the answer of ask %s: %w", askID, err)
		}
	}
	node, err := readNodeAnswer(nodeAnswer)
	if err != nil {
		return Ask{}, NodeAnswer{}, fmt.Errorf("read ask %s: %w", askID, err)
	}
	return ask, node, nil
}
