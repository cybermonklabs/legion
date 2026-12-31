package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiMoveDocuments "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

type DocumentsDepsInput struct {
	// SpecForm is the form of The Spec the process built (NewSpecForm), which set the gate of Docs.
	// Nil builds one that names no root, through NewSpecForm, on Docs.
	SpecForm *core.SpecForm
}

func newDocumentsDeps(input DocumentsDepsInput, origins text.Origins, documents docs.API) (core.DocumentsDeps, error) {
	specForm := input.SpecForm
	if specForm == nil {
		built, err := apiMoveDocuments.NewSpecForm("", origins, documents)
		if err != nil {
			return core.DocumentsDeps{}, err
		}
		specForm = &built
	}
	return core.DocumentsDeps{SpecForm: *specForm}, nil
}
