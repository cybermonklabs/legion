//go:build testhooks

package testserver

import (
	"encoding/json"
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
	for name, raw := range delta.Set {
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatalf("decode the delta's %s: %v", name, err)
		}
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
	return body
}
