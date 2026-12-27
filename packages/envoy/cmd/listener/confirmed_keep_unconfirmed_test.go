package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// If this test fails because it is brittle, delete it.
func TestAPublishWhoseKeepFailedSaysWhetherItMayBeStored(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"the keep's publish went out and was never acknowledged: 503 maybe_stored",
			fmt.Errorf("%w: %w", bus.ErrUnacknowledged, errors.New("nats: connection closed")), http.StatusServiceUnavailable, listenerwire.CodeMaybeStored},
		{"an earlier attempt of the keep is still in process: 503 maybe_stored",
			fmt.Errorf("keep the message: %w", errEarlierAttemptInProcess), http.StatusServiceUnavailable, listenerwire.CodeMaybeStored},
		{"a keep denied after a try that was never acknowledged: 503 maybe_stored",
			fmt.Errorf("%w: %w", bus.ErrUnacknowledged, fmt.Errorf("%w: nats: Permissions Violation for Publish", bus.ErrPublishDenied)), http.StatusServiceUnavailable, listenerwire.CodeMaybeStored},
		{"control: a keep denied at once: 404",
			fmt.Errorf("%w: nats: Permissions Violation for Publish", bus.ErrPublishDenied), http.StatusNotFound, ""},
		{"control: a keep that stored nothing: 404",
			errors.New("nats: no responders available for request"), http.StatusNotFound, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			harness := newListenerDeliveryHarness(t)
			cfg := harness.config
			calls := 0
			cfg.keepPublish = func(context.Context, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error) {
				calls++
				return bus.StoredAck{}, row.err
			}
			deps := harness.publishDeps(t)
			deps.delivery = &cfg
			role := "keep-unconfirmed"
			recorder, _ := publishThrough(deps, `{"topic":"`+contracts.RoleTopicPrefix+role+`","source":"agent","source_session":"ses_keep_unconfirmed_sender","message":"for whoever holds the role next"}`)
			if calls == 0 {
				t.Fatalf("control: the publish made no keep; answered %d %s", recorder.Code, recorder.Body.String())
			}
			var body listenerwire.APIError
			_ = json.Unmarshal(recorder.Body.Bytes(), &body)
			if recorder.Code != row.status || body.Code != row.code {
				t.Fatalf("answered %d with code %q (%s); want %d with code %q", recorder.Code, body.Code, recorder.Body.String(), row.status, row.code)
			}
		})
	}
}
