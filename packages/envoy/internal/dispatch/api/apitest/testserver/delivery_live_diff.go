//go:build testhooks

package testserver

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func MustEncodeLive(t *testing.T, kind string, body any) core.DeliveryLiveEncodedForTest {
	t.Helper()
	encoded, _, err := core.EncodeDeliveryBodyForTest(kind, body)
	if err != nil {
		t.Fatalf("encode %s body: %v", kind, err)
	}
	return encoded
}

func LiveDecoded(t *testing.T, encoded core.DeliveryLiveEncodedForTest) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(core.DeliveryLiveEncodedBodyForTest(&encoded), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	return body
}

func LiveApply(t *testing.T, held core.DeliveryLiveEncodedForTest, delta core.DeliveryLiveDelta) map[string]any {
	t.Helper()
	body := LiveDecoded(t, held)
	for name, raw := range delta.Set {
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatalf("decode the delta's %s: %v", name, err)
		}
		body[name] = value
	}
	return body
}

func LiveComparable(kind string, body map[string]any) map[string]any {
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
	return body
}
