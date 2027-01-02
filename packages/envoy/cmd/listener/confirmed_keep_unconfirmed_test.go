package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
)

// If this test fails because it is brittle, delete it.
func TestAPublishWhoseKeepFailedSaysWhetherItMayBeStored(t *testing.T) {
	t.Parallel()
	denied := fmt.Errorf("%w: nats: Permissions Violation for Publish", bus.ErrPublishDenied)
	var notKnown bus.StoredAck
	const several = -1
	copyEnded, noSequence := bus.StoredAck{Duplicate: true, Sequence: 1 << 40}, bus.StoredAck{Duplicate: true}
	for _, row := range []struct {
		name   string
		first  bus.StoredAck
		keeps  int
		err    error
		status int
		code   string
	}{
		{"the keep's publish went out and was never acknowledged: 503 maybe_stored", notKnown, 1,
			fmt.Errorf("%w: %w", bus.ErrUnacknowledged, errors.New("nats: connection closed")), http.StatusServiceUnavailable, listenerwire.CodeMaybeStored},
		{"an earlier attempt of the keep is still in process: 503 maybe_stored", notKnown, 1,
			fmt.Errorf("keep the message: %w", errEarlierAttemptInProcess), http.StatusServiceUnavailable, listenerwire.CodeMaybeStored},
		{"a keep denied after a try that was never acknowledged: 503 maybe_stored", notKnown, 1,
			fmt.Errorf("%w: %w", bus.ErrUnacknowledged, denied), http.StatusServiceUnavailable, listenerwire.CodeMaybeStored},
		{"a keep that failed and does not say that nothing was stored: 503 bus_unanswered", notKnown, 1,
			errors.New("nats: an answer nobody expected"), http.StatusServiceUnavailable, listenerwire.CodeBusUnanswered},
		{"the stream knows the message, its copy has ended, and the next keep is denied: 503 stored_copy_unread", copyEnded, 2,
			denied, http.StatusServiceUnavailable, listenerwire.CodeStoredCopyUnread},
		{"the stream knows the message and names no sequence for it: 503 stored_copy_unread after one keep", noSequence, 1,
			denied, http.StatusServiceUnavailable, listenerwire.CodeStoredCopyUnread},
		{"a keep that no stream answered while the connection began to reconnect: 503 bus_unanswered", notKnown, 1,
			fmt.Errorf("%w: %w", bus.ErrReconnecting, natsgo.ErrNoStreamResponse), http.StatusServiceUnavailable, listenerwire.CodeBusUnanswered},
		{"control: a keep denied at once: 404", notKnown, 1,
			denied, http.StatusNotFound, ""},
		{"control: a keep the bus refused: 404", notKnown, 1,
			fmt.Errorf("%w: a b", bus.ErrInvalidSubject), http.StatusNotFound, ""},
		{"a keep that a full stream refused until the request's wait ended: 503 stream_full", notKnown, several,
			fmt.Errorf("%w: %w", bus.ErrStreamFull, &natsgo.APIError{Code: 503, ErrorCode: 10077, Description: "maximum bytes exceeded"}), http.StatusServiceUnavailable, listenerwire.CodeStreamFull},
		{"a keep that never left, without a NATS connection: 503 bus_unanswered", notKnown, 1,
			fmt.Errorf("bus: %w", bus.ErrReconnecting), http.StatusServiceUnavailable, listenerwire.CodeBusUnanswered},
		{"control: a role no claim can name: 404", notKnown, 1,
			errRoleNotKeepable, http.StatusNotFound, ""},
		{"control: an edge listener, which keeps nothing: 404", notKnown, 1,
			errEdgeKeepsNothing, http.StatusNotFound, ""},
		{"control: a keep too large at once with its origin: 413", notKnown, 1,
			&bus.OriginTooLargeError{MessageTooLargeError: bus.MessageTooLargeError{Size: 2, MaxPayload: 1}, Origin: contracts.RoleTopicPrefix + "keep-unconfirmed"}, http.StatusRequestEntityTooLarge, ""},
		{"control: a keep too large at once: 413", notKnown, 1,
			fmt.Errorf("%w: past the server's max payload", bus.ErrTooLarge), http.StatusRequestEntityTooLarge, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			harness := newListenerDeliveryHarness(t)
			cfg := harness.config
			calls := 0
			cfg.keepPublish = func(context.Context, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error) {
				calls++
				if row.first.Duplicate && calls == 1 {
					return row.first, nil
				}
				return bus.StoredAck{}, row.err
			}
			deps := harness.publishDeps(t)
			deps.delivery = &cfg
			role := "keep-unconfirmed"
			recorder, _ := publishThrough(deps, `{"topic":"`+contracts.RoleTopicPrefix+role+`","source":"agent","source_session":"ses_keep_unconfirmed_sender","message":"for whoever holds the role next"}`)
			if row.keeps == several && calls < 2 || row.keeps != several && calls != row.keeps {
				t.Fatalf("control: the publish made %d keeps, want %d; answered %d %s", calls, row.keeps, recorder.Code, recorder.Body.String())
			}
			var body listenerwire.APIError
			_ = json.Unmarshal(recorder.Body.Bytes(), &body)
			if recorder.Code != row.status || body.Code != row.code {
				t.Fatalf("answered %d with code %q (%s); want %d with code %q", recorder.Code, body.Code, recorder.Body.String(), row.status, row.code)
			}
		})
	}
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
			reads.Fail(bustest.SequenceRead, "", -1)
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
