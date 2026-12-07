package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// A store write the stream refuses for the message itself reaches every store write route's answer
// as the 409 a send or publish gets (writeStoreError, writeBusUnavailable): the bucket the route
// writes has its stream sealed, which a server refuses every write to, and the route answers 409
// under streamRefusedPrefix with listenerwire.CodeStreamRefused and no Retry-After, not the
// bus-unavailable 503 that asks its sender to send it again. One row for each route whose handler
// answers a store write through writeStoreError: a role claim (POST /v1/roles/set,
// roleSetHandler), a session's clean stop (DELETE /v1/sessions/<id>, deleteSessionHandler), the
// administrator's removal of a session's interests (DELETE /v1/interests/<id>,
// adminInterestsHandler), a session's registration (POST /v1/interests/subscribe,
// subscribeHandler and answerRegistration), and its unsubscribe (POST /v1/interests/unsubscribe,
// registerV1Routes). Each route's reads still answer, so the refusal is its write's.
func TestAStoreWriteASealedBucketRefusesIsAnsweredAsARefusal(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_sealed_writer"
		topic     = "notifications.team.sealed"
	)
	logger := logging.New("test")
	// registered registers sessionID through d, as a role set's claimant and a clean stop's session
	// must be.
	registered := func(t *testing.T, d *listenerDeps) {
		t.Helper()
		if err := d.sessions.Put(sessionID, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
			t.Fatalf("register %s: %v", sessionID, err)
		}
	}
	// subscribed stores sessionID's interest row through d, naming topic, as a removal's row must
	// be stored.
	subscribed := func(t *testing.T, d *listenerDeps) {
		t.Helper()
		if _, err := d.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{topic}); err != nil {
			t.Fatalf("store %s's interest row: %v", sessionID, err)
		}
	}
	routes := func(d *listenerDeps) http.Handler {
		mux := http.NewServeMux()
		registerV1Routes(mux, d, "test-machine", logger)
		return mux
	}
	for _, tc := range []struct {
		name string
		// bucket is the bucket whose stream is sealed before the request: the one the route writes.
		bucket string
		setup  func(t *testing.T, d *listenerDeps)
		route  func(d *listenerDeps) http.Handler
		method string
		path   string
		body   string
	}{
		{
			name: "POST /v1/roles/set", bucket: bus.RoleClaimBucket, setup: registered,
			route:  func(d *listenerDeps) http.Handler { return roleSetHandler(d, "test-machine", logger) },
			method: http.MethodPost, path: "/v1/roles/set", body: `{"session_id":"` + sessionID + `","role":"sealed-claim"}`,
		},
		{
			name: "DELETE /v1/sessions/<id>", bucket: bus.SessionBucket, setup: registered,
			route:  func(d *listenerDeps) http.Handler { return deleteSessionHandler(d, logger) },
			method: http.MethodDelete, path: "/v1/sessions/" + sessionID,
		},
		{
			name: "DELETE /v1/interests/<id>", bucket: bus.InterestBucket, setup: subscribed,
			route: func(d *listenerDeps) http.Handler {
				return adminInterestsHandler(clock.Real(), d.registry, d.sessions, nil, nil, logger)
			},
			method: http.MethodDelete, path: "/v1/interests/" + sessionID,
		},
		{
			name: "POST /v1/interests/subscribe", bucket: bus.InterestBucket,
			setup: func(t *testing.T, d *listenerDeps) {
				// A registration asks for the session's own consumer, so the pod serves session
				// consumers.
				d.consumers = setupSessionConsumers(t, d.client)
			},
			route:  func(d *listenerDeps) http.Handler { return subscribeHandler(d, "test-machine", logger) },
			method: http.MethodPost, path: "/v1/interests/subscribe",
			body: `{"session_id":"` + sessionID + `","topics":["` + topic + `"],"dir":"/work","delivery":{"consumer":true,"epoch":"e"}}`,
		},
		{
			name: "POST /v1/interests/unsubscribe", bucket: bus.InterestBucket, setup: subscribed, route: routes,
			method: http.MethodPost, path: "/v1/interests/unsubscribe", body: `{"session_id":"` + sessionID + `","topics":["` + topic + `"]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _ := trailingListeners(t)
			tc.setup(t, d)
			stream := "KV_" + tc.bucket
			info, err := d.client.JS().StreamInfo(stream)
			if err != nil {
				t.Fatalf("read the %s bucket's stream %s: %v", tc.bucket, stream, err)
			}
			config := info.Config
			config.Sealed = true
			if _, err := d.client.JS().UpdateStream(&config); err != nil {
				t.Fatalf("seal %s: %v", stream, err)
			}

			recorder := httptest.NewRecorder()
			tc.route(d).ServeHTTP(recorder, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))

			if recorder.Code != http.StatusConflict || recorder.Header().Get("Retry-After") != "" {
				t.Fatalf("%s the sealed %s bucket refuses: status %d, Retry-After %q, body %s; want 409 with no Retry-After",
					tc.name, tc.bucket, recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
			}
			var refusal listenerwire.APIError
			if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil || refusal.Code != listenerwire.CodeStreamRefused ||
				!strings.HasPrefix(refusal.Error, streamRefusedPrefix) {
				t.Fatalf("the 409's body %q (%v) is not the stream's refusal: want code %q, which every client reads it by, and words opening with %q",
					recorder.Body.String(), err, listenerwire.CodeStreamRefused, streamRefusedPrefix)
			}
		})
	}
}
