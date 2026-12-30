//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// DeliveryReaderContext reads as alice reads through a live subscription. A read under no viewer admits no session
// group, and no subscription reads under none.
func DeliveryReaderContext(t *testing.T, served *api.ServerForTest) context.Context {
	t.Helper()
	reader := model.BrowserActor("alice")
	viewer, err := served.ViewerOf(t.Context(), reader)
	if err != nil {
		t.Fatalf("read what the subscriber of a delivery view sees: %v", err)
	}
	reader.Viewer = &viewer
	return served.RequestContext(core.SocketReaderContextForTest(t.Context(), reader))
}

func ReadDeliveryBody(t *testing.T, database *store.Store, kind, query string) json.RawMessage {
	t.Helper()
	values, err := url.ParseQuery(query)
	if err != nil {
		t.Fatalf("parse the %s query %q: %v", kind, query, err)
	}
	now := *api.NewHubClockOfForTest(api.HubClockOfFieldsForTest{Clock: clock.Real()})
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
	served := DirectServer(core.Deps{Store: database})
	hub := api.NewDeliveryHubForTest(served, t.Context(), now)
	var read core.DeliveryViewReadForTest
	body, err := core.DeliveryLiveClassesReadOfForTest(core.DeliveryLiveSpecClassesForTest(spec))(hub, DeliveryReaderContext(t, served), spec, now.Now(), &read)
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
