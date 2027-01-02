package graphkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type ReasoningAuthor = displaymodel.ReasoningAuthor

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
		kind, _, _ := DecodeNodeAddress(address)
		end.Kind, _ = refs.MovedPostTarget(kind, "")
	}
	return end
}

func LensAddress(id string) string { return refs.StoreRef(graphstore.KindLens, id) }
