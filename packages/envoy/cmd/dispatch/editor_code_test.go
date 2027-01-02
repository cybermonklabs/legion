package main

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/editorengine"
)

func TestABuildWithoutTheEditorsCodeStartsWithItOffAndNotOn(t *testing.T) {
	t.Parallel()
	if err := startEditorCode(false); err != nil {
		t.Errorf("off: %v", err)
	}
	if err := startEditorCode(true); !errors.Is(err, editorengine.ErrUnavailable) {
		t.Errorf("on: %v, want %v", err, editorengine.ErrUnavailable)
	}
}
