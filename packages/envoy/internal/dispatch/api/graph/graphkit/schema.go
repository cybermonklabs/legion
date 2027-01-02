package graphkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func ReadLensKinds(catalogue []refs.CatalogueKind, reader *texttrees.Reader) []displaymodel.LensKindRead {
	answer := make([]displaymodel.LensKindRead, len(catalogue))
	for index, kind := range catalogue {
		read := &answer[index]
		*read = displaymodel.LensKindRead{
			ID: kind.ID, Ref: refs.StoreRef(graphstore.KindLensKind, kind.ID), Words: kind.Words,
			Sources: make([]displaymodel.LensKindSourceRead, len(kind.Sources)),
		}
		reader.Text(&read.WordsTree, read.Words)
		for at, source := range kind.Sources {
			held := &read.Sources[at]
			*held = displaymodel.LensKindSourceRead{
				ID: source.ID, Ref: refs.StoreRef(graphstore.KindConstraint, source.ID),
				Standard: source.Standard, Reference: source.Reference,
			}
			reader.Text(&held.StandardTree, held.Standard)
			reader.Text(&held.ReferenceTree, held.Reference)
		}
	}
	return answer
}
