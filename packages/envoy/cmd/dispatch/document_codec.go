package main

import (
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
)

var errNoEditorCode = errors.New("DISPATCH_EDITOR_CODE is on, and this build does not hold the document editor's code")

// documentCodec is the code that this process reads and writes Markdown with, by the setting
// DISPATCH_EDITOR_CODE. A process takes it once, at its start, and gives it to each part that needs
// one.
func documentCodec(on bool) (doctext.Codec, error) {
	if on {
		return nil, errNoEditorCode
	}
	return doctext.Go(), nil
}

func commandDocumentCodec(env settingValues) (doctext.Codec, error) {
	on, err := settingOn(env, "DISPATCH_EDITOR_CODE")
	if err != nil {
		return nil, err
	}
	return documentCodec(on)
}
