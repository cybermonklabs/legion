//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/url"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func ReadDeliveryBody(t *testing.T, database *store.Store, kind, query string) json.RawMessage {
	t.Helper()
	values, err := url.ParseQuery(query)
	if err != nil {
		t.Fatalf("parse the %s query %q: %v", kind, query, err)
	}
	now := *requestkit.NewHubClockOfForTest(requestkit.HubClockOfFieldsForTest{Clock: clock.Real()})
	spec := *core.NewDeliveryLiveSpecForTest(core.DeliveryLiveSpecFieldsForTest{Kind: kind, Query: values})
	if kind == core.DeliveryLivePipelineForTest {
		at, err := core.ParseOptionalRFC3339ForTest(values, "at", now.Now())
		if err != nil {
			t.Fatalf("the %s query %q: %v", kind, query, err)
		}
		at = at.UTC()
		(*core.DeliveryLiveSpecAtForTest(&spec)) = &at
	} else {
		if (*core.DeliveryLiveSpecFromForTest(&spec)), (*core.DeliveryLiveSpecToForTest(&spec)), err = core.ParseDeliveryWindowForTest(values); err != nil {
			t.Fatalf("the %s query %q: %v", kind, query, err)
		}
		values.Del("from")
		values.Del("to")
	}
	hub := api.NewDeliveryHubForTest(DirectServer(core.Deps{Store: database}), t.Context(), now)
	var read core.DeliveryViewReadForTest
	body, err := core.DeliveryLiveClassesReadOfForTest(core.DeliveryLiveSpecClassesForTest(spec))(hub, poolguard.WithTransactionTracking(t.Context()), spec, now.Now(), &read)
	if err != nil {
		t.Fatalf("read the %s view of %q: %v", kind, query, err)
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the %s view of %q: %v", kind, query, err)
	}
	return encoded
}

func DecodeDeliveryBody[T any](t *testing.T, database *store.Store, kind, query string) T {
	t.Helper()
	raw := ReadDeliveryBody(t, database, kind, query)
	var body T
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode the %s view of %q: %v, body=%s", kind, query, err, raw)
	}
	return body
}
