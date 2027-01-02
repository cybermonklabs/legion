package main

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/editorengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func startEditorCode(ctx context.Context, setting string, memory, goLimit int64) (*editorengine.Engine, error) {
	switch setting {
	case "", "off":
		return nil, nil
	case "on":
	default:
		return nil, fmt.Errorf("DISPATCH_EDITOR_CODE is %q, and it takes on or off", setting)
	}
	began := time.Now()
	instances, err := editorInstances(memory, goLimit, runtime.GOMAXPROCS(0))
	if err != nil {
		return nil, err
	}
	engine, err := editorengine.New(editorengine.Config{Instances: instances})
	if err != nil {
		return nil, err
	}
	if err = engine.Install(pmdoc.SchemaJSON()); err == nil {
		err = engine.Warm(ctx)
	}
	if err != nil {
		engine.Close()
		return nil, err
	}
	slog.Info("dispatch: the editor's code reads, edits and writes the fixed text as Bun does",
		"instances", instances, "memory_limit_bytes", editorengine.DefaultHeapLimit,
		"together_bytes", instances*editorInstanceBytes, "took", time.Since(began))
	return engine, nil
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
