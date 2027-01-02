package graphkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// NodeTitleRunes is how much of its first line a node's title holds.
const NodeTitleRunes = 240

type ReasoningAuthor struct {
	Kind string `json:"kind" enum:"person,session"`
	ID   string `json:"id"`
}

type StoredEnd struct {
	Kind, Id string `json:"-" dispatch:"private"`
}

func (e StoredEnd) Stored() StoredEnd {
	e.Kind = refs.StoredKindOf(e.Kind)
	return e
}

func FarEndOf(node model.GraphNode, address string) StoredEnd {
	end := StoredEnd{Kind: node.Kind, Id: node.ID}
	switch node.Kind {
	case graphstore.KindArtifact:
		_, end.Id, _ = DecodeNodeAddress(address)
	case refs.BlockNodeKind:
		end.Kind, _, _ = DecodeNodeAddress(address)
	}
	return end
}

func LensAddress(id string) string { return refs.StoreRef(graphstore.KindLens, id) }
