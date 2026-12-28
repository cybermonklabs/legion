package api

import (
	"context"
	"encoding/json"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// deliveryReader is alice as a live subscription carries her. A read under no viewer admits no session group, and no
// subscription reads under none.
func deliveryReader(t *testing.T, served *server) model.Actor {
	t.Helper()
	reader := model.BrowserActor("alice")
	viewer, err := served.viewerOf(t.Context(), reader)
	if err != nil {
		t.Fatalf("read what the subscriber of a delivery view sees: %v", err)
	}
	reader.Viewer = &viewer
	return reader
}

func deliveryReaderContext(t *testing.T, served *server) context.Context {
	t.Helper()
	return served.requestContext(socketReaderContext(t.Context(), deliveryReader(t, served)))
}

func readDeliveryBody(t *testing.T, database *store.Store, kind, query string) json.RawMessage {
	t.Helper()
	values, err := url.ParseQuery(query)
	if err != nil {
		t.Fatalf("parse the %s query %q: %v", kind, query, err)
	}
	now := hubClockOf{clock.Real()}
	spec := deliveryLiveSpec{kind: kind, query: values}
	if kind == deliveryLivePipeline {
		at, err := parseOptionalRFC3339(values, "at", now.Now())
		if err != nil {
			t.Fatalf("the %s query %q: %v", kind, query, err)
		}
		at = at.UTC()
		spec.at = &at
	} else {
		if spec.from, spec.to, err = parseDeliveryWindow(values); err != nil {
			t.Fatalf("the %s query %q: %v", kind, query, err)
		}
		values.Del("from")
		values.Del("to")
	}
	served := directServer(Deps{Store: database})
	hub := newDeliveryHub(served, t.Context(), now)
	ctx := deliveryReaderContext(t, served)
	var read deliveryViewRead
	body, err := spec.classes().read(hub, ctx, spec, now.Now(), &read)
	if err != nil {
		t.Fatalf("read the %s view of %q: %v", kind, query, err)
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the %s view of %q: %v", kind, query, err)
	}
	return encoded
}

func decodeDeliveryBody[T any](t *testing.T, database *store.Store, kind, query string) T {
	t.Helper()
	raw := readDeliveryBody(t, database, kind, query)
	var body T
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode the %s view of %q: %v, body=%s", kind, query, err, raw)
	}
	return body
}
