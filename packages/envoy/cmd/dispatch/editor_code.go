package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/editorcode"
	"github.com/sjawhar/envoy/internal/dispatch/editorengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func startEditorCode(ctx context.Context, instances int) (doctext.Codec, error) {
	if err := editorCodeRefusal(true); err != nil {
		return nil, err
	}
	began := time.Now()
	engine, err := editorengine.New(editorengine.Config{Instances: instances})
	if err != nil {
		return nil, err
	}
	codec := editorcode.New(engine, pmdoc.ServedSchema)
	if _, err = codec.Read(ctx, nil); err == nil {
		err = engine.Warm(ctx)
	}
	if err != nil {
		engine.Close()
		return nil, err
	}
	slog.Info("dispatch: the editor's code reads, edits and writes the fixed text as Bun does",
		"instances", engine.Instances(), "memory_limit_bytes", editorengine.DefaultHeapLimit,
		"together_bytes", engine.Instances()*editorInstanceBytes, "took", time.Since(began))
	return codec, nil
}

const editorInstanceBytes = editorengine.HeapGrowth * editorengine.DefaultHeapLimit

func editorInstances(memory, goLimit int64, processors int) (int, error) {
	room := int64(editorengine.RoomBytes)
	if memory > goLimit {
		room = min(room, memory-goLimit)
	}
	instances := min(int(room/editorInstanceBytes), processors)
	if instances == 0 {
		return 0, fmt.Errorf("the editor's code needs %d bytes of memory, and Go's limit of %d bytes leaves %d of the container's %d", editorInstanceBytes, goLimit, room, memory)
	}
	return instances, nil
}
