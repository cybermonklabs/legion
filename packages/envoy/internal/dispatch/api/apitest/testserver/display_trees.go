//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func EventDisplayTrees(event model.Event) map[string]json.RawMessage {
	reader := core.BuiltDisplayTreesForTest(context.Background(), true)
	events := []model.Event{event}
	core.AttachEventTreesForTest(events, reader)
	core.DisplayTreeReaderResolveForTest(reader)
	return events[0].Trees
}
