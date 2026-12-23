//go:build testhooks

// The holder epoch at each Envoy route on the list of role effects: an effect a holder's request
// makes on a role it names in holder_epochs is refused superseded where the claim its conditional
// write would be made over carries a later epoch, and writes nothing for that role, while the
// request's other effects go on.

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

// I-E, the Envoy routes on the list. For each, one subtest named by its row id, whose rows are: an
// effect stating the claim's epoch commits; one stating an older epoch is refused superseded in a
// 200 and writes nothing for the role, whose lane topic stays; in one request, a second role at
// its own epoch and an ordinary topic go on beside the refused role; an effect stating no epoch,
// one stating an epoch above the claim's and one stating an epoch for a claim that carries none
// get today's checks; and five rows that change the claim between the effect's read and its
// write (a to e), each landed by another listener's store through a hook in the effect's own read
// of the claim (claimReadInterleave).
func TestEveryListedEnvoyRouteRefusesAnOlderEpochAsSuperseded(t *testing.T) {
	t.Parallel()
	for _, effect := range epochRouteEffects() {
		t.Run(effect.id, func(t *testing.T) {
			t.Parallel()
			runEpochRouteRows(t, effect)
		})
	}
	t.Run("edge: an unsubscribe stating an epoch for another project's role gets today's answer", func(t *testing.T) {
		t.Parallel()
		runEdgeUnsubscribeOfAnotherProjectsRole(t)
	})
	t.Run("edge: a stated epoch over a claim of the token's own project whose holder the edge hides gets the answer of no statement", func(t *testing.T) {
		t.Parallel()
		runEdgeStatedEpochOverAHiddenHolder(t)
	})
	t.Run("a broker token off the edge: a stated epoch over a claim the private rule hides from it gets the answer of no statement", func(t *testing.T) {
		t.Parallel()
		runPrivateStatedEpochOverAHiddenHolder(t)
	})
}

// At an edge listener a stated holder epoch is weighed only against a claim whose holder the edge
// shows the request (epochHolderShown): the request's own session, or a session whose record the
// stream's leader holds as a registration under one of the token's projects. A role of the token's
// own project whose holder the edge hides - a session registered under another project here - is
// one GET /v1/roles/<role> answers unclaimed, with no epoch; a refusal as superseded, or none, at a
// stated epoch below the claim's and at one above it, would tell the reader whether that claim
// exists and, stated at value after value, its epoch. So the reader's unsubscribe naming the
// role's lane answers byte for byte what the same request stating no epoch answers, its
// registration naming the lane answers no role_refusals and the same topics, and the claim stands
// as it was. A holder whose record the edge cannot confirm, because the leader's read does not
// answer, counts as one it hides (epochHolderShown fails closed): the same answers, no 503, and no
// renewal failure recorded against the reader for a claim it never held. Control: over the claim
// of a holder the edge shows, the same unsubscribe and registration stating the older epoch are
// refused superseded.
//
// It runs as an edge subtest of TestEveryListedEnvoyRouteRefusesAnOlderEpochAsSuperseded.
func runEdgeStatedEpochOverAHiddenHolder(t *testing.T) {
	const reader, role = "ses_epoch_route_edge_reader", "legion-priv-priv-9-tester"
	lane := contracts.RoleTopicPrefix + role
	for _, row := range []struct {
		name, holder       string
		shown, unconfirmed bool
	}{
		{name: "a holder the edge hides", holder: "ses_epoch_route_edge_hidden"},
		{name: "a holder whose record the edge's leader read does not confirm", holder: "ses_epoch_route_edge_unconfirmed", unconfirmed: true},
		{name: "control: a holder the edge shows", holder: "ses_epoch_route_edge_shown", shown: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRigServing(t, []string{"PRIV"})
			token := rig.personToken(reader, "PRIV")
			requireStatus(t, rig.subscribe(t, token, reader, lane), http.StatusOK, "the reader's registration")
			switch {
			case row.shown:
				requireStatus(t, rig.subscribe(t, rig.personToken(row.holder, "PRIV"), row.holder), http.StatusOK, "the shown holder's registration")
			case row.unconfirmed:
				// The cache shows the holder to a PRIV token, so the edge asks the stream's
				// leader, and that read does not answer.
				rig.placeElsewhere(t, row.holder, "PRIV")
				t.Cleanup(rig.deps.sessions.SetStoredByWriterSeamForTest(row.holder, session.SessionEntry{}, false,
					fmt.Errorf("read session %s from the bucket's stream leader: %w", row.holder, errors.New("nats: no responders available for request"))))
			default:
				rig.placeElsewhere(t, row.holder, "PUB")
			}
			standing := mustGrantEpochRole(t, rig.deps.registry, row.holder, holdingProcess, role)
			if standing.HolderEpoch() <= 1 {
				t.Fatalf("UNKNOWN: %s's claim carries epoch %d, so no stated epoch lies below it and the row tests nothing", role, standing.HolderEpoch())
			}
			unsubscribe := func(epochs map[string]uint64) *httptest.ResponseRecorder {
				t.Helper()
				body, err := json.Marshal(listenerwire.UnsubscribeRequest{SessionID: reader, Topics: []string{lane}, HolderEpochs: epochs})
				if err != nil {
					t.Fatal(err)
				}
				return rig.call(t, http.MethodPost, token, "/v1/interests/unsubscribe", string(body))
			}
			register := func(epochs map[string]uint64) listenerwire.SubscribeResponse {
				t.Helper()
				var body map[string]any
				if err := json.Unmarshal([]byte(consumerRegistration(reader, "epoch-1", lane)), &body); err != nil {
					t.Fatal(err)
				}
				body["holder_epochs"] = epochs
				encoded, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				answer := rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", string(encoded))
				requireStatus(t, answer, http.StatusOK, "the reader's registration stating "+string(encoded))
				var registered listenerwire.SubscribeResponse
				if err := json.Unmarshal(answer.Body.Bytes(), &registered); err != nil {
					t.Fatalf("decode the registration's answer %s: %v", answer.Body.String(), err)
				}
				return registered
			}
			older := map[string]uint64{role: standing.HolderEpoch() - 1}

			if row.shown {
				refused := unsubscribe(older)
				var answer listenerwire.UnsubscribeResponse
				if err := json.Unmarshal(refused.Body.Bytes(), &answer); err != nil || refused.Code != http.StatusOK ||
					!slices.Equal(answer.RoleRefusals, []listenerwire.RoleEffectRefusal{{Role: role, Reason: supersededReason}}) {
					t.Fatalf("the edge's unsubscribe stating epoch %d over %s's claim at %d answered %d %s, want 200 refusing %s as superseded",
						older[role], row.holder, standing.HolderEpoch(), refused.Code, refused.Body.String(), role)
				}
				if registered := register(older); !slices.Equal(registered.RoleRefusals, []listenerwire.RoleEffectRefusal{{Role: role, Reason: supersededReason}}) {
					t.Fatalf("the edge's registration stating epoch %d over %s's claim answered role_refusals %+v, want %s refused as superseded",
						older[role], row.holder, registered.RoleRefusals, role)
				}
			} else {
				none := unsubscribe(nil)
				requireStatus(t, none, http.StatusOK, "the edge's unsubscribe stating no epoch")
				unstated := register(nil)
				for _, epochs := range []map[string]uint64{older, {role: standing.HolderEpoch() + 1}} {
					if answer := unsubscribe(epochs); answer.Code != none.Code || answer.Body.String() != none.Body.String() {
						t.Fatalf("the edge's unsubscribe stating %v over the claim of %s, a holder it hides, answered %d %s, want %d %s, the answer of the same request stating no epoch",
							epochs, row.holder, answer.Code, answer.Body.String(), none.Code, none.Body.String())
					}
					if registered := register(epochs); registered.RoleRefusals != nil || !slices.Equal(registered.Interest.Topics, unstated.Interest.Topics) {
						t.Fatalf("the edge's registration stating %v over the claim of %s, a holder it hides, answered role_refusals %+v and topics %v, want none and %v, the answer stating no epoch",
							epochs, row.holder, registered.RoleRefusals, registered.Interest.Topics, unstated.Interest.Topics)
					}
				}
				if failure, failed := rig.deps.registry.RenewalFailedWithin(role, reader, time.Hour); failed {
					t.Fatalf("the reader's registrations recorded a renewal failure of %s, %+v, for a claim of %s it never held", role, failure, row.holder)
				}
			}
			if after := epochLeaderClaim(t, rig.deps.registry, role); !reflect.DeepEqual(after, standing) {
				t.Fatalf("after the reader's requests the leader holds %+v for %s, want %s's claim %+v at its revision: they write nothing over another session's claim", after, role, row.holder, standing)
			}
		})
	}
}
