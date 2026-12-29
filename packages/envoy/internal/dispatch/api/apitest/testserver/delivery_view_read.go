//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

func ReadDeliveryBody(t *testing.T, database *store.Store, kind, query string) json.RawMessage {
	t.Helper()
	values, err := url.ParseQuery(query)
	if err != nil {
		t.Fatalf("parse the %s query %q: %v", kind, query, err)
	}
	now := *api.NewHubClockOfForTest(api.HubClockOfFieldsForTest{Clock: clock.Real()})
	spec := *api.NewDeliveryLiveSpecForTest(api.DeliveryLiveSpecFieldsForTest{Kind: kind, Query: values})
	if kind == api.DeliveryLivePipelineForTest {
		at, err := api.ParseOptionalRFC3339ForTest(values, "at", now.Now())
		if err != nil {
			t.Fatalf("the %s query %q: %v", kind, query, err)
		}
		at = at.UTC()
		(*api.DeliveryLiveSpecAtForTest(&spec)) = &at
	} else {
		if (*api.DeliveryLiveSpecFromForTest(&spec)), (*api.DeliveryLiveSpecToForTest(&spec)), err = api.ParseDeliveryWindowForTest(values); err != nil {
			t.Fatalf("the %s query %q: %v", kind, query, err)
		}
		values.Del("from")
		values.Del("to")
	}
	hub := api.NewDeliveryHubForTest(DirectServer(api.Deps{Store: database}), t.Context(), now)
	var read api.DeliveryViewReadForTest
	body, err := api.DeliveryLiveClassesReadOfForTest(api.DeliveryLiveSpecClassesForTest(spec))(hub, poolguard.WithTransactionTracking(t.Context()), spec, now.Now(), &read)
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
