//go:build testhooks

package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
)

// Every cause of the docs list is refused once under its own label: the process rows run on
// listener processes of this head's build and each fault-only cause on the listener's handler
// chain in this process. A cause the code names with no row fails, as does a row made by a
// mechanism its fault-only mark does not name. After each row the listener's
// /metrics has grown, under each cause, by exactly the refusals the row counted from the answers
// it read, and under other by nothing.
func TestEachRegistrationRefusalCountsItsCause(t *testing.T) {
	t.Parallel()
	groups := []refusalGroup{
		{name: "a listener whose NATS refuses", causes: []registrationRefusal{refusedNotReady}, run: notReadyRefusals},
		{name: "an open listener and an edge listener beside it", causes: []registrationRefusal{
			refusedHostNotAllowed, refusedContentTypeNotJSON, refusedMethod, refusedBodyTooLarge, refusedInvalidJSON,
			refusedSessionIDMissing, refusedSessionIDReserved, refusedPort, refusedNotRequested, refusedInvalidSessionID,
			refusedCallerAddressMissing, refusedProxiedWithoutBrokerToken, refusedEdgeCredential, refusedTokenNotAdmitted, refusedTopicNotInProject,
			refusedRepositoryNotInProject, refusedRepositoriesUnknown, refusedEdgeReleaseFailed,
		}, run: openAndEdgeRefusals},
		{name: "a listener under the stub broker", causes: []registrationRefusal{
			refusedTokenNotActive, refusedTokenRefused, refusedMembershipHeld, refusedMembershipLapsed, refusedDelegationOnly,
			refusedSessionNotBound, refusedRegistrationNotProven, refusedRegistrationMoveRefused, refusedBrokerUnreachable, refusedTokenCheckFailed, refusedKnownRecordUnreadable,
			refusedRateLimited,
		}, run: brokerRefusals},
		{name: "a listener taking an issuer's identity tokens", causes: []registrationRefusal{
			refusedUnauthorized, refusedIdentityIssuerUnavailable, refusedIdentityToken,
		}, run: identityRefusals},
		{name: "a listener whose only credential is a broker token it requires", causes: []registrationRefusal{refusedBrokerTokenRequired}, run: brokerRequiredRefusals},
		{name: "a listener whose grant manages no session consumer", causes: []registrationRefusal{refusedNoGrant}, run: grantRefusals},
		{name: "a listener on a server with a small max payload", causes: []registrationRefusal{refusedTooLarge}, run: payloadRefusals},
		{name: "the listener's handler chain", chain: true, causes: []registrationRefusal{
			refusedTokensOpening, refusedConsumerError, refusedRegistryUnavailable, refusedStoreUnavailable,
			refusedInterestPlanConflict, refusedAnswerUnrecorded, refusedAnswerStoreError, refusedConsumerLimit,
			refusedEdgeBusUnavailable, refusedPrivateProjectsUnknown, refusedRegistrationRepairFailed,
		}, run: chainRefusals},
	}
	rowOf := map[registrationRefusal]string{}
	for _, group := range groups {
		for _, cause := range group.causes {
			if earlier, twice := rowOf[cause]; twice {
				t.Errorf("cause %s has a row on %q and on %q", cause, earlier, group.name)
			}
			rowOf[cause] = group.name
			if cause.faultOnly() != group.chain {
				t.Errorf("cause %s is made on %q, but its fault-only mark is %t: a fault-only cause is made on the handler chain and every other on a process", cause, group.name, cause.faultOnly())
			}
		}
	}
	for _, cause := range registrationRefusalCauses {
		if _, made := rowOf[cause]; !made {
			t.Errorf("cause %s has no row", cause)
		}
	}
	for cause, group := range rowOf {
		if !slices.Contains(registrationRefusalCauses, cause) {
			t.Errorf("the row of %s on %q makes a cause the code does not name", cause, group)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	binary := listenertest.Binary(t, listenertest.Build{})
	for _, group := range groups {
		t.Run(group.name, func(t *testing.T) {
			t.Parallel()
			rows := &refusalRows{}
			group.run(t, binary, rows)
			if !slices.Equal(rows.done, group.causes) {
				t.Fatalf("the rows made %v, want %v", rows.done, group.causes)
			}
		})
	}
}

func chainRefusals(t *testing.T, _ string, rows *refusalRows) {
	met := metrics.New()
	refusals := newRegistrationRefusals(met)
	logger := logging.NewWithWriter("test", io.Discard)
	rows.on(t, chainMetrics(met))
	rows.row(t, refusedTokensOpening, func(t *testing.T) map[registrationRefusal]int {
		tokens := newBrokerTokens(listenerBrokerConfig{BrokerURL: "http://" + testport.Refused(t), AccountTokenFile: "/var/run/secrets/broker/token", Origin: listenerBrokerOrigin})
		front := apiAuth(listenerAPIAuth{brokers: tokens, logger: logger, refusals: refusals}, http.NotFoundHandler())
		recorder := httptest.NewRecorder()
		front.ServeHTTP(recorder, brokerTokenRequest(t, ciphertokentest.NewCaller(t), http.MethodPost, subscribeRoute, "access-token-too-early", consumerRegistration("ses_refused_early", "epoch-1")))
		requireRecorded(t, "a broker token before the spent-proof bucket opens", recorder, http.StatusServiceUnavailable, "service starting")
		rows.requireCode(t, "a broker token before the spent-proof bucket opens", recorder.Body.String())
		return oneRefusal(refusedTokensOpening)
	})

	rig := newGateRig(t)
	rig.deps.registrationRefusals = refusals
	routeOver := func(deps *listenerDeps, sessionID string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		subscribeHandler(holdRouteBounds(deps), "test-machine", logger).ServeHTTP(recorder, postJSON(subscribeRoute, consumerRegistration(sessionID, "epoch-1")))
		return recorder
	}
	rows.row(t, refusedConsumerError, func(t *testing.T) map[registrationRefusal]int {
		deps := &listenerDeps{client: rig.harness.client, registry: rig.harness.registry, sessions: rig.harness.sessions, registrationRefusals: refusals}
		recorder := routeOver(deps, "ses_refused_no_connection")
		requireRecorded(t, "a registration on a listener with no session-consumer connection", recorder, http.StatusServiceUnavailable, `"reason":"consumer_error"`)
		rows.requireCode(t, "a registration on a listener with no session-consumer connection", recorder.Body.String())
		return oneRefusal(refusedConsumerError)
	})
	rows.row(t, refusedRegistryUnavailable, func(t *testing.T) map[registrationRefusal]int {
		connection, err := bus.ConnectOwningStream([]string{rig.url}, bus.WithReplicas(1))
		if err != nil {
			t.Fatalf("connect the session registry: %v", err)
		}
		sessions, err := session.OpenSessionRegistry(t.Context(), connection.Conn, session.WithSessionReplicas(1))
		if err != nil {
			t.Fatalf("open the session registry: %v", err)
		}
		connection.Close()
		deps := &listenerDeps{client: rig.harness.client, registry: rig.harness.registry, sessions: sessions, consumers: rig.deps.consumers, registrationRefusals: refusals}
		recorder := routeOver(deps, "ses_refused_entry")
		requireRecorded(t, "a registration whose entry cannot be written", recorder, http.StatusServiceUnavailable, "session registry unavailable")
		rows.requireCode(t, "a registration whose entry cannot be written", recorder.Body.String())
		return oneRefusal(refusedRegistryUnavailable)
	})
	rows.row(t, refusedStoreUnavailable, func(t *testing.T) map[registrationRefusal]int {
		connection, err := bus.ConnectOwningStream([]string{rig.url}, bus.WithReplicas(1))
		if err != nil {
			t.Fatalf("connect the interest registry: %v", err)
		}
		registry, err := store.Open(t.Context(), connection.Conn, store.WithReplicas(1))
		if err != nil {
			t.Fatalf("open the interest registry: %v", err)
		}
		t.Cleanup(registry.StopWatch)
		connection.Close()
		deps := &listenerDeps{client: rig.harness.client, registry: registry, sessions: rig.harness.sessions, consumers: rig.deps.consumers, registrationRefusals: refusals}
		recorder := routeOver(deps, "ses_refused_row")
		requireRecorded(t, "a registration whose interest row cannot be stored", recorder, http.StatusServiceUnavailable, busUnansweredPrefix)
		rows.requireCode(t, "a registration whose interest row cannot be stored", recorder.Body.String())
		return oneRefusal(refusedStoreUnavailable)
	})
	rows.row(t, refusedInterestPlanConflict, func(t *testing.T) map[registrationRefusal]int {
		const sessionID = "ses_refused_outrun"
		passes := 0
		rig.deps.consumers.beforeRegister = func() {
			passes++
			if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{fmt.Sprintf("notifications.dispatch.issue.OUTRUN-%d.>", passes)}); err != nil {
				t.Errorf("store the session's row under the registration's plan: %v", err)
			}
		}
		defer func() { rig.deps.consumers.beforeRegister = nil }()
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, postJSON(subscribeRoute, consumerRegistration(sessionID, "epoch-1", "notifications.team.outrun")))
		requireRecorded(t, "a registration every plan of which is outrun", recorder, http.StatusServiceUnavailable, store.ErrInterestPlanConflict.Error())
		rows.requireCode(t, "a registration every plan of which is outrun", recorder.Body.String())
		if passes != registrationPlanAttempts {
			t.Fatalf("the registration made %d plans, want %d", passes, registrationPlanAttempts)
		}
		return oneRefusal(refusedInterestPlanConflict)
	})
	rows.row(t, refusedAnswerUnrecorded, func(t *testing.T) map[registrationRefusal]int {
		const sessionID = "ses_refused_unrecorded"
		kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
		if err != nil {
			t.Fatalf("open the known-session bucket: %v", err)
		}
		var once sync.Once
		rig.deps.consumers.beforeRegister = func() {
			once.Do(func() {
				if _, err := kv.Put(sessionID, []byte(`{"session_id":"`+sessionID+`","title":"written since the admission"}`)); err != nil {
					t.Errorf("write the session's known-session record under the registration: %v", err)
				}
			})
		}
		defer func() { rig.deps.consumers.beforeRegister = nil }()
		recorder := rig.registerTitled(t, rig.serviceToken(sessionID, gateService), sessionID, "registered as a service")
		requireRecorded(t, "a registration whose record another write beat", recorder, http.StatusServiceUnavailable, session.ErrRecordWrittenSince.Error())
		rows.requireCode(t, "a registration whose record another write beat", recorder.Body.String())
		return oneRefusal(refusedAnswerUnrecorded)
	})
	js := rig.harness.client.JS()
	known, err := js.StreamInfo("KV_" + bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("read the known-session stream: %v", err)
	}
	known.Config.MaxMsgSize = 1
	if _, err := js.UpdateStream(&known.Config); err != nil {
		t.Fatalf("make the known-session stream take no write: %v", err)
	}
	rows.row(t, refusedAnswerStoreError, func(t *testing.T) map[registrationRefusal]int {
		const sessionID = "ses_refused_first_record"
		recorder := rig.registerTitled(t, rig.serviceToken(sessionID, gateService), sessionID, "a first registration")
		requireRecorded(t, "a first registration whose record the bucket refuses", recorder, http.StatusRequestEntityTooLarge, "")
		return oneRefusal(refusedAnswerStoreError)
	})

	rows.row(t, refusedConsumerLimit, func(t *testing.T) map[registrationRefusal]int {
		t.Run("a stream at its consumer cap", func(t *testing.T) {
			const limit = 8
			url := testnats.URL(t)
			cappedNotificationStream(t, url, limit)
			client, err := bus.Connect([]string{url})
			if err != nil {
				t.Fatalf("connect the listener: %v", err)
			}
			t.Cleanup(client.Close)
			capped := newSessionConsumerRigOn(t, client, url)
			capped.deps.registrationRefusals = refusals
			fillConsumerLimit(t, client, limit)
			refusal := capped.refusedSubscribe(t, consumerRegistration("ses_refused_capped", "epoch-1"))
			refusal.requireRefused(t, http.StatusServiceUnavailable, "consumer_limit")
			rows.requireCode(t, "a registration on a stream at its consumer cap", refusal.raw)
		})
		return oneRefusal(refusedConsumerLimit)
	})
	rows.row(t, refusedEdgeBusUnavailable, func(t *testing.T) map[registrationRefusal]int {
		t.Run("an edge listener whose claim read does not answer", func(t *testing.T) {
			edge := newEdgeRig(t)
			edge.deps.registrationRefusals = refusals
			onStillClock(edge.deps, edge.harness.sessionClock)
			const sessionID, infraRole = "ses_refused_release_unanswered", "legion-infra-infra-6-reviewer"
			edge.placeElsewhereFollowing(t, sessionID, []string{}, contracts.RoleTopicPrefix+infraRole)
			setRegistryRoleKV(t, edge.deps.registry, bucketThatFails{KeyValue: registryRoleKV(t, edge.deps.registry), err: errors.New("nats: timeout")})
			recorder := edge.subscribe(t, edge.personToken(sessionID, edgeProject), sessionID)
			requireRecorded(t, "a registration at the edge whose role release the bus does not answer", recorder, http.StatusServiceUnavailable, busUnansweredPrefix)
			rows.requireCode(t, "a registration at the edge whose role release the bus does not answer", recorder.Body.String())
		})
		return oneRefusal(refusedEdgeBusUnavailable)
	})
	rows.row(t, refusedPrivateProjectsUnknown, func(t *testing.T) map[registrationRefusal]int {
		t.Run("a listener that has read no list of private projects", func(t *testing.T) {
			private := newPrivateRigWith(t, privateRigOptions{unread: true})
			private.deps.registrationRefusals = refusals
			const sessionID = "ses_refused_private_unread"
			recorder := private.subscribe(t, private.namedToken(sessionID, "INFRA"), sessionID, privTopic)
			requireRecorded(t, "a registration of a project's topic its token does not name while the listener holds no list of private projects", recorder, http.StatusServiceUnavailable, `"reason":"`+privateProjectsUnknown+`"`)
			rows.requireCode(t, "a registration of a project's topic its token does not name while the listener holds no list of private projects", recorder.Body.String())
		})
		return oneRefusal(refusedPrivateProjectsUnknown)
	})
	rows.row(t, refusedRegistrationRepairFailed, func(t *testing.T) map[registrationRefusal]int {
		t.Run("a listener whose repair of a refused registration's filter is denied", func(t *testing.T) {
			private := newPrivateRig(t)
			private.deps.registrationRefusals = refusals
			const sessionID = "ses_refused_repair_denied"
			token := private.namedToken(sessionID, "INFRA")
			requireStatus(t, private.subscribe(t, token, sessionID, "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"), http.StatusOK, "the registration of PRIV's topic while PRIV is public")
			private.makePrivate(t, "PRIV")
			private.deps.consumers.consumers.SetUpdateFault(func(string) error {
				return fmt.Errorf("%w: %w", bus.ErrConsumerNotGranted, fmt.Errorf("%w: nats: Permissions Violation for Publish to %q", bus.ErrPublishDenied, "$JS.API.CONSUMER.CREATE."+bus.Stream))
			})
			recorder := private.subscribe(t, token, sessionID, "notifications.dispatch.issue.PRIV.PRIV-2.comment.created")
			requireRecorded(t, "a registration refused for PRIV's topic whose filter repair is denied", recorder, http.StatusServiceUnavailable, `"reason":"`+registrationRepairFailed+`"`)
			rows.requireCode(t, "a registration refused for PRIV's topic whose filter repair is denied", recorder.Body.String())
		})
		return oneRefusal(refusedRegistrationRepairFailed)
	})
}
