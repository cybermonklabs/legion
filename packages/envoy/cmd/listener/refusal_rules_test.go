package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// streamAnswered is a forward's wait answered by the stream with the JetStream error of status,
// code and description, with each of names wrapped around it as the bus names that answer
// (storedRefusal) and bus.ErrForwardNotStored around them all, as bus.PendingForward.Wait returns
// it.
func streamAnswered(status, code int, description string, names ...error) error {
	var err error = &natsgo.APIError{Code: status, ErrorCode: natsgo.ErrorCode(code), Description: description}
	for _, name := range names {
		err = fmt.Errorf("%w: %w", name, err)
	}
	return fmt.Errorf("%w: %w", bus.ErrForwardNotStored, err)
}

// Every path that decides whether NATS refused a publish for good reads one list
// (busRefusesForGood), so the paths agree on every refusal class: the role lane ends a forward on
// it (roleForwardEnded), ends a keep on it rather than holding the message (keepFailureHolds), and
// the publish route answers it with a 4xx rather than the 5xx it gives a failure that another
// attempt can get past (writeBusUnavailable). Each sender of ours ends on a final 4xx, the phase
// reminder settling its run's notice with one ERROR line, including for 409 stream_refused.
// A no-holder 404 is different: the phase reminder publishes the same notice again under the same
// key at its next delivered reminder (roleUnheld). A session's registration meets a refusal again
// at its next heartbeat. Each class is wrapped as the bus returns it. A stream's refusal of a
// resend after an unanswered send (bus.ErrUnacknowledged, which bus.sendStored keeps), or of a
// later send after the stream
// said an earlier publish under the same id was still in process (errEarlierAttemptInProcess,
// which publishPastInProcess wraps), is no refusal for good: the earlier publish may have stored
// the message, so the keep holds it and the route answers the maybe-stored 503. A role token no
// claim can name and an edge listener's keep are the keep's own rules: each ends a keep and is no
// refusal of NATS's. The rows that need a read of the deployed stream (no responders, no
// acknowledgement) are the forward's alone and are in its own table
// (TestListenerDeliveryHandler_RoleForwardFailureEndsOnlyUnderARule).
func TestTheRoleLanesRefusalRulesAgree(t *testing.T) {
	t.Parallel()
	subject := contracts.LegacyAgentSubject("ses_refusal_rules")
	cases := []struct {
		name    string
		err     error
		refused bool
	}{
		{"a message past the server's max payload", fmt.Errorf("forward: %w", bus.ErrTooLarge), true},
		{"a subject NATS does not accept", fmt.Errorf("forward: %w", bus.ErrInvalidSubject), true},
		{"a forward with no message id", fmt.Errorf("forward: %w", bus.ErrNoForwardMsgID), true},
		{"a subject the listener's grant denies", fmt.Errorf("forward: %w", bus.ErrPublishDenied), true},
		{"a message past the stream's maximum size", streamAnswered(400, 10054, "message size exceeds maximum allowed"), true},
		{"headers past 64 KiB", streamAnswered(400, 10097, "header size exceeds maximum allowed of 64k"), true},
		{"a message too large for the store", streamAnswered(503, 10077, "message too large"), true},
		{"a sealed stream", streamAnswered(400, 10109, "invalid operation on sealed stream"), true},
		{"an unanswered send, then a sealed stream's refusal of the resend", fmt.Errorf("%w: %w", bus.ErrUnacknowledged,
			&natsgo.APIError{Code: 400, ErrorCode: 10109, Description: "invalid operation on sealed stream"}), false},
		{"an earlier attempt in process, then a sealed stream's refusal of a later send", fmt.Errorf("%w: %w", errEarlierAttemptInProcess,
			streamAnswered(400, 10109, "invalid operation on sealed stream")), false},
		{"an earlier attempt in process followed by a denied publish", fmt.Errorf("%w: %w", errEarlierAttemptInProcess,
			fmt.Errorf("forward: %w", bus.ErrPublishDenied)), false},
		{"an earlier attempt in process followed by a message too large to publish", fmt.Errorf("%w: %w", errEarlierAttemptInProcess,
			fmt.Errorf("forward: %w", bus.ErrTooLarge)), false},
		{"an unacknowledged send followed by a refused resend", fmt.Errorf("%w: %w", bus.ErrUnacknowledged,
			fmt.Errorf("forward: %w", bus.ErrRefused)), false},
		{"a full stream", streamAnswered(503, 10077, "maximum bytes exceeded", bus.ErrStreamFull), false},
		{"an id still in process", streamAnswered(409, 10158, "duplicate message id is in process", bus.ErrDuplicateInProcess), false},
		{"a closed store", streamAnswered(503, 10077, "store is closed"), false},
		{"insufficient resources", streamAnswered(503, 10023, "insufficient resources"), false},
		{"an account past its limits", streamAnswered(400, 10002, "resource limits exceeded for account"), false},
		{"a publish not known to have been accepted", fmt.Errorf("%w: %w", bus.ErrForwardNotStored, bus.ErrPublishUnconfirmed), false},
		{"a flush that ran out", fmt.Errorf("bus: flush publish: %w", natsgo.ErrTimeout), false},
		{"a connection that closed", errors.New("nats: connection closed"), false},
		{"earlier_in_process_uncaptured_no_responders", fmt.Errorf("%w: %w: %w", errEarlierAttemptInProcess, bus.ErrForwardNotStored, natsgo.ErrNoResponders), false},
		{"earlier_in_process_uncaptured_zero_sequence", fmt.Errorf("%w: %w: %w", errEarlierAttemptInProcess, bus.ErrForwardNotStored, bus.ErrDuplicateWithoutSequence), false},
		// Synthetic wrapper: PendingForward.Wait does not itself return ErrUnacknowledged.
		{"unacknowledged_uncaptured_no_responders", fmt.Errorf("%w: %w: %w", bus.ErrUnacknowledged, bus.ErrForwardNotStored, natsgo.ErrNoResponders), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := busRefusesForGood(tc.err); got != tc.refused {
				t.Errorf("busRefusesForGood = %v, want %v", got, tc.refused)
			}
			uncaptured := func(context.Context, string, time.Duration) (bool, bool) { return false, true }
			if got := roleForwardEnded(context.Background(), uncaptured, subject, tc.err, roleForwardTimeout); got != tc.refused {
				t.Errorf("%s: roleForwardEnded = %v, want %v: an uncaptured read cannot disprove an earlier copy", tc.name, got, tc.refused)
			}
			if got := keepFailureHolds(tc.err); got == tc.refused {
				t.Errorf("keepFailureHolds = %v, want %v: the keep and the list disagree", got, !tc.refused)
			}
			recorder := httptest.NewRecorder()
			status := writeBusUnavailable(recorder, tc.err)
			if refusedByRoute := status < http.StatusInternalServerError; refusedByRoute != tc.refused {
				t.Errorf("the route answers %d, a refusal %v, want a refusal %v: the route and the list disagree", status, refusedByRoute, tc.refused)
			}
			if !tc.refused && (earlierAttemptInProcess(tc.err) || mayHaveStored(tc.err)) {
				var answer listenerwire.APIError
				if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil ||
					status != http.StatusServiceUnavailable || answer.Code != listenerwire.CodeMaybeStored ||
					recorder.Header().Get("Retry-After") != "1" {
					t.Errorf("the route answers %d %s with Retry-After %q, want 503 maybe_stored with Retry-After 1",
						status, recorder.Body.String(), recorder.Header().Get("Retry-After"))
				}
			}
		})
	}
	for _, rule := range []struct {
		name string
		err  error
	}{
		{"a role token no claim can name", fmt.Errorf("keep: %w", errRoleNotKeepable)},
		{"an edge listener's keep", fmt.Errorf("keep: %w", errEdgeKeepsNothing)},
	} {
		t.Run(rule.name, func(t *testing.T) {
			if keepFailureHolds(rule.err) {
				t.Error("keepFailureHolds holds a keep the keep's own rule refuses, which no attempt can keep")
			}
			if busRefusesForGood(rule.err) {
				t.Error("busRefusesForGood counts the keep's own rule as a refusal of NATS's")
			}
		})
	}
}
