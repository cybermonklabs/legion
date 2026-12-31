//go:build testhooks

package testserver

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func MustEncodeLive(t *testing.T, kind string, body any) core.DeliveryLiveEncodedForTest {
	t.Helper()
	encoded, _, err := core.EncodeDeliveryBodyForTest(kind, body)
	if err != nil {
		t.Fatalf("encode %s body: %v", kind, err)
	}
	return encoded
}

func liveDecoded(t *testing.T, encoded core.DeliveryLiveEncodedForTest) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(core.DeliveryLiveEncodedBodyForTest(&encoded), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	return body
}

func LiveApply(t *testing.T, held core.DeliveryLiveEncodedForTest, delta core.DeliveryLiveDelta) apitest.LiveApplied {
	t.Helper()
	body := liveDecoded(t, held)
	var wire struct {
		Set   map[string]any `json:"set"`
		Items map[string]struct {
			Upsert []any
			Remove []string
		} `json:"items"`
		Maps   map[string]map[string]any            `json:"maps"`
		Counts map[string]map[string]map[string]any `json:"counts"`
	}
	raw, err := json.Marshal(delta)
	if err != nil {
		t.Fatalf("encode delta: %v", err)
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("decode delta: %v", err)
	}
	for list, changes := range wire.Items {
		byID := apitest.LiveByID(t, body[list])
		for _, id := range changes.Remove {
			delete(byID, id)
		}
		for _, item := range changes.Upsert {
			byID[apitest.LiveID(t, item)] = item
		}
		items := []any{}
		for _, id := range slices.Sorted(maps.Keys(byID)) {
			items = append(items, byID[id])
		}
		body[list] = items
	}
	for name, entries := range wire.Maps {
		held, _ := body[name].(map[string]any)
		for key, value := range entries {
			if value == nil {
				delete(held, key)
			} else {
				held[key] = value
			}
		}
	}
	for name, facets := range wire.Counts {
		held, _ := body[name].(map[string]any)
		for facet, counts := range facets {
			values, _ := held[facet].(map[string]any)
			if values == nil {
				values = map[string]any{}
				held[facet] = values
			}
			for key, count := range counts {
				if count == nil {
					delete(values, key)
				} else {
					values[key] = count
				}
			}
		}
	}
	for name, value := range wire.Set {
		body[name] = value
	}
	return apitest.LiveApplied{Kind: core.DeliveryLiveEncodedKindForTest(&held), Body: body}
}

func LiveComparable(t *testing.T, of any) map[string]any {
	t.Helper()
	var kind string
	var body map[string]any
	switch of := of.(type) {
	case core.DeliveryLiveEncodedForTest:
		kind, body = core.DeliveryLiveEncodedKindForTest(&of), liveDecoded(t, of)
	case apitest.LiveApplied:
		kind, body = of.Kind, of.Body
	}
	classes := core.DeliveryLiveKindsForTest[kind]
	for _, name := range core.DeliveryLiveClassesOutForTest(&classes) {
		delete(body, name)
	}
	for name, excluded := range core.DeliveryLiveClassesWholeForTest(&classes) {
		if object, ok := body[name].(map[string]any); ok {
			for _, left := range excluded {
				delete(object, left)
			}
		}
	}
	for _, list := range core.DeliveryLiveClassesListsForTest(&classes) {
		body[list] = apitest.LiveByID(t, body[list])
	}
	return body
}

func LiveUpsertIDs(t *testing.T, delta core.DeliveryLiveDelta, list string) []string {
	t.Helper()
	ids := []string{}
	for _, raw := range delta.Items[list].Upsert {
		id, err := core.DeliveryLiveItemIDForTest(raw)
		if err != nil {
			t.Fatalf("%s upsert: %v", list, err)
		}
		ids = append(ids, id)
	}
	return ids
}
