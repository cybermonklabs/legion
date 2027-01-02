package main

import (
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
)

var errNoEditorCode = errors.New("DISPATCH_EDITOR_CODE is on, and this build does not hold the document editor's code")

func editorCodeRefusal(on bool) error {
	if on {
		return errNoEditorCode
	}
	return nil
}

func documentCodec(on bool) (doctext.Codec, error) {
	if err := editorCodeRefusal(on); err != nil {
		return nil, err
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
