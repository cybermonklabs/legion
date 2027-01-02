package main

import (
	"context"
	"fmt"
	"runtime"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/editorengine"
)

var errNoEditorCode = fmt.Errorf("DISPATCH_EDITOR_CODE is on: %w", editorengine.ErrUnavailable)

func editorCodeRefusal(on bool) error {
	if on && !editorengine.Linked {
		return errNoEditorCode
	}
	return nil
}

func startDocumentCodec(ctx context.Context, on bool, memory, goLimit int64) (doctext.Codec, error) {
	if !on {
		return doctext.Go(), nil
	}
	instances, err := editorInstances(memory, goLimit, runtime.GOMAXPROCS(0))
	if err != nil {
		return nil, err
	}
	return startEditorCode(ctx, instances)
}

func commandDocumentCodec(ctx context.Context, on bool) (doctext.Codec, error) {
	if !on {
		return doctext.Go(), nil
	}
	return startEditorCode(ctx, 1)
}

func envDocumentCodec(ctx context.Context, env settingValues) (doctext.Codec, error) {
	on, err := settingOn(env, "DISPATCH_EDITOR_CODE")
	if err != nil {
		return nil, err
	}
	return commandDocumentCodec(ctx, on)
}
