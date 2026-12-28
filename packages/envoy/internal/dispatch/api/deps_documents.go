package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type documentsDeps struct {
	// SpecForm is the form of The Spec the API judges with (spec_form.go): the roots that
	// DISPATCH_SPEC_ROOTS names, under which the form gate judges the spec and the Verification
	// document of each issue, and each root's terms.md. The zero SpecForm names no root and covers
	// no document.
	SpecForm           SpecForm
	DocumentDeleteFile string
}

type DocumentsDepsInput struct {
	// SpecForm is the form of The Spec the process built (NewSpecForm), which set the gate of Docs.
	// Nil builds one that names no root, through NewSpecForm, on Docs.
	SpecForm           *SpecForm
	DocumentDeleteFile string
}

func newDocumentsDeps(input DocumentsDepsInput, origins text.Origins, documents docs.API) (documentsDeps, error) {
	specForm := input.SpecForm
	if specForm == nil {
		built, err := NewSpecForm("", origins, documents)
		if err != nil {
			return documentsDeps{}, err
		}
		specForm = &built
	}
	return documentsDeps{SpecForm: *specForm, DocumentDeleteFile: input.DocumentDeleteFile}, nil
}
