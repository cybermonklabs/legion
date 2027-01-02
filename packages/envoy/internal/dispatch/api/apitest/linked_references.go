package apitest

import (
	"bytes"
	"encoding/json"
	"testing"
)

// AsGraphReferences is an answer of GET /api/v2/references in the form of GET /api/v1/references,
// so that a test of the links reads both by one rule: the thing asked about is node, and each link
// of each item is an edge.
func AsGraphReferences(t testing.TB, body []byte) []byte {
	t.Helper()
	var answer struct {
		To    any `json:"to"`
		From  any `json:"from"`
		Items []struct {
			Links []map[string]any `json:"links"`
		} `json:"items"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&answer); err != nil {
		t.Fatalf("decode the references %s: %v", body, err)
	}
	node, direction := answer.To, "in"
	if node == nil {
		node, direction = answer.From, "out"
	}
	edges := []map[string]any{}
	for _, item := range answer.Items {
		for _, link := range item.Links {
			link["direction"] = direction
			if at, held := link["at"]; held {
				link["block"] = at
				delete(link, "at")
			}
			edges = append(edges, link)
		}
	}
	encoded, err := json.Marshal(map[string]any{"node": node, "edges": edges})
	if err != nil {
		t.Fatalf("encode the references %s: %v", body, err)
	}
	return encoded
}
