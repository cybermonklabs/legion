package documents

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type DocumentsDepsInput struct {
	// SpecForm is the form of The Spec the process built (NewSpecForm), which set the gate of Docs.
	// Nil builds one that names no root, through NewSpecForm, on Docs.
	SpecForm *core.SpecForm
}

// NewDocumentsDeps gives the API the code that the document service reads and writes with, and the one
// memory of the texts that it has read.
func NewDocumentsDeps(input DocumentsDepsInput, origins text.Origins, documents docs.API) (core.DocumentsDeps, error) {
	specForm := input.SpecForm
	if specForm == nil {
		built, err := NewSpecForm("", origins, documents)
		if err != nil {
			return core.DocumentsDeps{}, err
		}
		specForm = &built
	}
	return core.DocumentsDeps{SpecForm: *specForm, Text: documents.Codec(), Texts: documents.Texts()}, nil
}
