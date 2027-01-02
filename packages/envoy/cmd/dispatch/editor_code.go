package main

import (
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/editorengine"
)

func startEditorCode(on bool) error {
	if !on {
		return nil
	}
	started, err := editorengine.Started()
	if err != nil {
		return fmt.Errorf("DISPATCH_EDITOR_CODE is on: %w", err)
	}
	slog.Info("dispatch: the editor's code runs", "engine", started)
	return nil
}
