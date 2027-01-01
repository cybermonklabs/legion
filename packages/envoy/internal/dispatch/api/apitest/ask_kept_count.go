//go:build testhooks

package apitest

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func ListedCounts(t *testing.T, body []byte, asks []string) map[string][]int {
	t.Helper()
	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	counts := map[string][]int{}
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			id, _ := value["id"].(string)
			if count, ok := value[model.ReferencedByCountKey].(float64); ok && slices.Contains(asks, id) {
				counts[id] = append(counts[id], int(count))
			}
			for _, member := range value {
				walk(member)
			}
		case []any:
			for _, member := range value {
				walk(member)
			}
		}
	}
	walk(decoded)
	return counts
}
