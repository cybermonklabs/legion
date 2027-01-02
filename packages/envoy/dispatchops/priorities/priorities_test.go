package priorities_test

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/priorities"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestTheBoundsThatTheDocumentStatesAreTheServersOwn: a tag holds each bound as a number, and the
// server refuses by the contract's.
func TestTheBoundsThatTheDocumentStatesAreTheServersOwn(t *testing.T) {
	registry := routing.NewRegistry(nil)
	for _, bound := range []struct {
		body   any
		member string
		most   int
	}{
		{priorities.CreatePriorityInput{}, "title", contracts.IssueTitleMax},
		{priorities.PatchPriorityInput{}, "title", contracts.IssueTitleMax},
		{priorities.CreatePriorityInput{}, "id", contracts.PriorityIDMax},
	} {
		schema := registry.Schema(reflect.TypeOf(bound.body), false, "")
		if stated := schema.Properties[bound.member].MaxLength; stated == nil || *stated != bound.most {
			t.Errorf("the document states another most for %s of %T than %d", bound.member, bound.body, bound.most)
		}
	}
}
