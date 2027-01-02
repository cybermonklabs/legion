package core

import "github.com/sjawhar/envoy/internal/dispatch/doctext"

type DocumentsDeps struct {
	// SpecForm is the form of The Spec the API judges with (spec_form.go): the roots that
	// DISPATCH_SPEC_ROOTS names, under which the form gate judges the spec and the Verification
	// document of each issue, and each root's terms.md. The zero SpecForm names no root and covers
	// no document.
	SpecForm SpecForm
	Text     doctext.Codec
	// Texts reads the texts of comments, questions and messages with Text.
	Texts *doctext.Texts
	// Display reads what is only shown with Text.
	Display *doctext.Display
}
