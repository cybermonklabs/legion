package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAPublishWhoseKeepMayBeStoredSaysSoAndItsRepeatKeepsOneCopy(t *testing.T) {
	t.Parallel()
	unanswered := fmt.Errorf("%w: %w", bus.ErrUnacknowledged, natsgo.ErrTimeout)
	for _, row := range []struct {
		name   string
		stored bool
		err    error
	}{
		{"the stream stored the copy and its answer was lost", true, unanswered},
		{"the stream stored nothing and gave no answer", false, unanswered},
		{"an earlier attempt of the message is still being stored", true, fmt.Errorf("%w: %w", errEarlierAttemptInProcess, context.DeadlineExceeded)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			cfg := harness.config
			keeps := 0
			cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
				keeps++
				if keeps > 1 {
					return harness.config.keepPublish(ctx, subject, item, msgID, keep)
				}
				if row.stored {
					if _, err := harness.config.keepPublish(ctx, subject, item, msgID, keep); err != nil {
						t.Errorf("store the copy whose answer is lost: %v", err)
					}
				}
				return bus.StoredAck{}, row.err
			}
			deps := harness.publishDeps(t)
			deps.delivery = &cfg
			exceptions, err := harness.client.Conn.SubscribeSync(bus.ExceptionTopicPrefix + ">")
			if err != nil {
				t.Fatalf("subscribe to the exception lanes: %v", err)
			}
			const role = "keep-unconfirmed"
			body := `{"topic":"` + contracts.RoleTopicPrefix + role + `","source":"agent","source_session":"ses_keep_unconfirmed_sender","message":"for whoever holds the role next","idempotency_key":"` + id.New() + `"}`

			first, _ := publishThrough(deps, body)
			var refusal listenerwire.APIError
			_ = json.Unmarshal(first.Body.Bytes(), &refusal)
			if first.Code != http.StatusServiceUnavailable || first.Header().Get("Retry-After") != "1" || refusal.Code != listenerwire.CodeMaybeStored {
				t.Errorf("the publish answered %d, Retry-After %q (%s); want 503 with code %s, to try again", first.Code, first.Header().Get("Retry-After"), first.Body.String(), listenerwire.CodeMaybeStored)
			}
			noException(t, exceptions)

			repeat, _ := publishThrough(deps, body)
			var kept listenerwire.PublishResponse
			if err := json.Unmarshal(repeat.Body.Bytes(), &kept); err != nil || repeat.Code != http.StatusAccepted || !kept.Kept {
				t.Errorf("the repeat under the same key answered %d (%s), want 202: the role's lane keeps it", repeat.Code, repeat.Body.String())
			}
			if copies := keptRoleCopies(t, harness.client, role); len(copies) != 1 {
				t.Errorf("the role's lane keeps %d copies after the repeat, want 1", len(copies))
			}
		})
	}
}

func TestAPublishWhoseKeepStoredNothingIsRefusedAsNoHolder(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	cfg := harness.config
	keeps := 0
	cfg.keepPublish = func(context.Context, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error) {
		keeps++
		return bus.StoredAck{}, natsgo.ErrNoResponders
	}
	deps := harness.publishDeps(t)
	deps.delivery = &cfg
	const role = "keep-stored-nothing"
	exceptions := subscribeExceptionFrames(t, harness.client, bus.ExceptionTopicPrefix+contracts.RoleTopicPrefix+role)
	recorder, _ := publishThrough(deps, `{"topic":"`+contracts.RoleTopicPrefix+role+`","source":"agent","source_session":"ses_keep_stored_nothing_sender","message":"for whoever holds the role next"}`)
	var body listenerwire.APIError
	_ = json.Unmarshal(recorder.Body.Bytes(), &body)
	if keeps != 1 || recorder.Code != http.StatusNotFound || body.Code != "" {
		t.Fatalf("after %d keeps the publish answered %d with code %q (%s); want one keep and 404 with no code", keeps, recorder.Code, body.Code, recorder.Body.String())
	}
	testwait.Receive(t, "the refused publish's exception", exceptions)
}

func TestARepeatOfAKeptMessageThatCannotBeReadBackIsNotAnsweredAsNoHolder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		fail func(reads *bustest.UnreadableReads, role string)
	}{
		{name: "the lane's cursor", fail: func(reads *bustest.UnreadableReads, role string) {
			reads.Fail(bustest.LastRead, bus.KeptRoleCursorSubject(role), -1)
		}},
		{name: "the kept copy", fail: func(reads *bustest.UnreadableReads, _ string) {
			reads.Fail(bustest.NextRead, bus.KeptTopicPrefix+">", -1)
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

			row.fail(reads, role)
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
