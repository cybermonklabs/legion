package graphkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

type LensKindRead struct {
	ID        string                   `json:"id"`
	Ref       string                   `json:"ref"`
	Words     string                   `json:"words"`
	WordsTree displaymodel.DisplayTree `json:"words_tree,omitempty"`
	Sources   []lensKindSourceRead     `json:"sources"`
}

type lensKindSourceRead struct {
	ID            string                   `json:"id"`
	Ref           string                   `json:"ref"`
	Standard      string                   `json:"standard"`
	StandardTree  displaymodel.DisplayTree `json:"standard_tree,omitempty"`
	Reference     string                   `json:"reference"`
	ReferenceTree displaymodel.DisplayTree `json:"reference_tree,omitempty"`
}

func ReadLensKinds(catalogue []refs.CatalogueKind, reader *texttrees.Reader) []LensKindRead {
	answer := make([]LensKindRead, len(catalogue))
	for index, kind := range catalogue {
		read := &answer[index]
		*read = LensKindRead{
			ID: kind.ID, Ref: refs.StoreRef(graphstore.KindLensKind, kind.ID), Words: kind.Words,
			Sources: make([]lensKindSourceRead, len(kind.Sources)),
		}
		reader.Text(&read.WordsTree, read.Words)
		for at, source := range kind.Sources {
			held := &read.Sources[at]
			*held = lensKindSourceRead{
				ID: source.ID, Ref: refs.StoreRef(graphstore.KindConstraint, source.ID),
				Standard: source.Standard, Reference: source.Reference,
			}
			reader.Text(&held.StandardTree, held.Standard)
			reader.Text(&held.ReferenceTree, held.Reference)
		}
	}
	return answer
}
