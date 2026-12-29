//go:build testhooks

package apitest

import (
	"encoding/json"
	"testing"
)

const AgentSession = "01a1058e-f14f-7684-87eb-3dc885955551"

func PlanReadsIndex(t *testing.T, planJSON json.RawMessage, index string) bool {
	t.Helper()
	var node struct {
		IndexName string            `json:"Index Name"`
		Plans     []json.RawMessage `json:"Plans"`
	}
	if err := json.Unmarshal(planJSON, &node); err != nil {
		t.Fatalf("decode plan node: %v", err)
	}
	if node.IndexName == index {
		return true
	}
	for _, child := range node.Plans {
		if PlanReadsIndex(t, child, index) {
			return true
		}
	}
	return false
}
