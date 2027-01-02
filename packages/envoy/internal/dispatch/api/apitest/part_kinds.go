//go:build testhooks

package apitest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// PartKindsNamed are the places of an answer that name a block of a question, of a comment or of a lens by a kind of
// its own (graphstore.PartFactKinds), each as the path to the member and its value. Every one of them is a block to a
// reader. The name of a member is no kind, in an answer and in the list that a schema requires. A body that is no JSON
// names none.
func PartKindsNamed(body []byte) []string {
	decoder := json.NewDecoder(bytes.NewReader(body))
	var answer any
	if decoder.Decode(&answer) != nil {
		return nil
	}
	var named []string
	var walk func(value any, steps []string)
	walk = func(value any, steps []string) {
		switch value := value.(type) {
		case map[string]any:
			_, schema := value["properties"].(map[string]any)
			for _, member := range slices.Sorted(maps.Keys(value)) {
				if schema && member == "required" {
					continue
				}
				walk(value[member], append(steps[:len(steps):len(steps)], member))
			}
		case []any:
			for _, item := range value {
				walk(item, append(steps[:len(steps):len(steps)], "[]"))
			}
		case string:
			if slices.Contains(graphstore.PartFactKinds(), value) {
				if place := fmt.Sprintf("%s = %s", strings.Join(steps, "."), value); !slices.Contains(named, place) {
					named = append(named, place)
				}
			}
		}
	}
	walk(answer, nil)
	return named
}

// RequireNoPartKinds fails where the answer of what was asked names a part by a kind of its own (PartKindsNamed).
func RequireNoPartKinds(t *testing.T, asked string, answer *httptest.ResponseRecorder) {
	t.Helper()
	if named := PartKindsNamed(answer.Body.Bytes()); len(named) > 0 {
		t.Errorf("%s names a block by another kind at %s", asked, strings.Join(named, ", "))
	}
}
