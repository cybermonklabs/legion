package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// If this test fails because it is brittle, delete it.
func TestAPublishWhoseKeepFailedIsAnsweredAsAtMain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		err  error
	}{
		{"control: the keep's publish went out and was never acknowledged: 404, as at main",
			fmt.Errorf("%w: %w", bus.ErrUnacknowledged, errors.New("nats: connection closed"))},
		{"control: a keep that stored nothing: 404, as at main",
			errors.New("nats: no responders available for request")},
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
			if recorder.Code != http.StatusNotFound || body.Code != "" {
				t.Fatalf("answered %d with code %q (%s); want 404 with no code, as at main", recorder.Code, body.Code, recorder.Body.String())
			}
		})
	}
}

func TestARepeatOfAKeptMessageThatCannotBeReadBackIsNotAnsweredAsNoHolder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		fail func(reads *bustest.UnreadableReads, role string, kept uint64)
	}{
		{name: "the lane's cursor", fail: func(reads *bustest.UnreadableReads, role string, _ uint64) {
			reads.Fail(bustest.LastRead, bus.KeptRoleCursorSubject(role), -1)
		}},
		// A repeat reads the kept copy at the sequence the stream's duplicate answer names.
		{name: "the kept copy", fail: func(reads *bustest.UnreadableReads, _ string, kept uint64) {
			reads.FailSequence(kept, -1)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads, harness := unreadableHarness(t)
			deps := harness.publishDeps(t)
			const role = "keep-repeat-unread"
			writeCursor(t, harness.client, role, bus.KeptRoleCursor{}, 0)
			exceptions, err := harness.client.Conn.SubscribeSync(bus.ExceptionTopicPrefix + ">")
			if err != nil {
				t.Fatalf("subscribe to the exception lanes: %v", err)
			}
			body := `{"topic":"` + contracts.RoleTopicPrefix + role + `","source":"agent","source_session":"ses_keep_repeat_sender","message":"for whoever holds the role next","idempotency_key":"` + id.New() + `"}`
			if first, _ := publishThrough(deps, body); first.Code != http.StatusAccepted {
				t.Fatalf("the first publish answered %d (%s), want 202: the role's lane keeps it", first.Code, first.Body.String())
			}
			copied, err := harness.client.LastStoredMessage(testwait.Context(t), bus.KeptRoleSubject(role))
			if err != nil {
				t.Fatalf("read role %s's kept copy: %v", role, err)
			}

			row.fail(reads, role, copied.Sequence)
			repeat, _ := publishThrough(deps, body)
			var refusal listenerwire.APIError
			_ = json.Unmarshal(repeat.Body.Bytes(), &refusal)
			if repeat.Code != http.StatusServiceUnavailable || repeat.Header().Get("Retry-After") != "1" || !strings.HasPrefix(refusal.Error, storedCopyUnreadablePrefix) {
				t.Errorf("the repeat whose read of %s failed answered %d, Retry-After %q (%s); want 503 to try again: the message is kept", row.name, repeat.Code, repeat.Header().Get("Retry-After"), repeat.Body.String())
			}
			noException(t, exceptions)

			reads.Heal()
			again, _ := publishThrough(deps, body)
			var kept listenerwire.PublishResponse
			if err := json.Unmarshal(again.Body.Bytes(), &kept); err != nil || again.Code != http.StatusAccepted || !kept.Duplicate {
				t.Errorf("the repeat once %s reads again answered %d (%s), want 202 for the copy the first publish kept", row.name, again.Code, again.Body.String())
			}
		})
	}
}
