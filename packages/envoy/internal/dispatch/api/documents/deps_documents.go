package documents

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var displayLimits = doctext.DisplayLimits{Calls: 2, Wait: 150 * time.Millisecond, Text: 256 << 10, Bytes: 512 << 10}

type DocumentsDepsInput struct {
	// SpecForm is the form of The Spec the process built (NewSpecForm), which set the gate of Docs.
	// Nil builds one that names no root, through NewSpecForm, on Docs.
	SpecForm *core.SpecForm
	Text     doctext.Codec
}

// NewDocumentsDeps gives the API the Codec that the document service reads and writes with. A test
// that leaves input.Text nil gets the server's Go code.
func NewDocumentsDeps(input DocumentsDepsInput, origins text.Origins, documents docs.API) (core.DocumentsDeps, error) {
	specForm := input.SpecForm
	if specForm == nil {
		built, err := NewSpecForm("", origins, documents)
		if err != nil {
			return core.DocumentsDeps{}, err
		}
		specForm = &built
	}
	codec := input.Text
	if codec == nil {
		codec = doctext.Go()
	}
	return core.DocumentsDeps{
		SpecForm: *specForm, Text: codec, Texts: doctext.NewTexts(codec), Display: doctext.NewDisplay(codec, displayLimits),
	}, nil
}
