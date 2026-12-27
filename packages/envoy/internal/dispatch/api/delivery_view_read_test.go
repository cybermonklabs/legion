package api

import (
	"context"
	"encoding/json"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/poolguard"
)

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
	requests := database
	if !database.Pool.IsRequest() {
		requests = storetest.Request(t, database)
	}
	hub := newDeliveryHub(directServer(Deps{Store: requests, System: database}), t.Context(), now)
	var read deliveryViewRead
	body, err := spec.classes().read(hub, asDeliveryReader(t, database), spec, now.Now(), &read)
	if err != nil {
		t.Fatalf("read the %s view of %q: %v", kind, query, err)
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the %s view of %q: %v", kind, query, err)
	}
	return encoded
}

// asDeliveryReader is the context a live view reads in for a full member.
func asDeliveryReader(t *testing.T, database *store.Store) context.Context {
	t.Helper()
	return poolguard.WithTransactionTracking(socketReaderContext(t.Context(), deliveryReader(t, database)))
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
