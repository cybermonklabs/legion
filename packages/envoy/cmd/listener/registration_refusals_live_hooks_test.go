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
	"github.com/cybermonklabs/legion/packages/envoy/internal/refusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	natsgo "github.com/nats-io/nats.go"
)

// Every cause of the docs list is refused once under its own label: the process rows run on
// listener processes of this head's build and each fault-only cause on the listener's handler
// chain in this process, each behind the wrapper of the route's writer that v1API mounts right
// under checkRefusalCodes (registrationRefusals.countUncaused), which counts under other an error
// answer written before its cause is counted. A cause the code names with no row fails, as does a
// row made by a mechanism its fault-only mark does not name. After each row the listener's
// /metrics has grown, under each cause, by exactly the refusals the row counted from the answers
// it read, and under other by nothing.
func TestEachRegistrationRefusalCountsItsCause(t *testing.T) {
	t.Parallel()
	groups := []refusalGroup{
		{name: "a listener whose NATS refuses", causes: []refusal.Cause{refusal.NotReady}, run: notReadyRefusals},
		{name: "an open listener and an edge listener beside it", causes: []refusal.Cause{
			refusal.HostNotAllowed, refusal.ContentTypeNotJSON, refusal.Method, refusal.BodyTooLarge, refusal.InvalidJSON,
			refusal.SessionIDMissing, refusal.SessionIDReserved, refusal.Port, refusal.NotRequested, refusal.InvalidSessionID,
			refusal.CallerAddressMissing, refusal.ProxiedWithoutBrokerToken, refusal.EdgeCredential, refusal.TokenNotAdmitted, refusal.TopicNotInProject,
			refusal.RepositoryNotInProject, refusal.RepositoriesUnknown, refusal.EdgeReleaseFailed,
		}, run: openAndEdgeRefusals},
		{name: "a listener under the stub broker", causes: []refusal.Cause{
			refusal.TokenNotActive, refusal.TokenRefused, refusal.MembershipHeld, refusal.MembershipLapsed, refusal.DelegationOnly,
			refusal.SessionNotBound, refusal.PathTooOld, refusal.PathElsewhere, refusal.PathUnknown, refusal.RegistrationNotProven, refusal.RegistrationMoveRefused, refusal.BrokerUnreachable, refusal.TokenCheckFailed, refusal.KnownRecordUnreadable,
			refusal.RateLimited,
		}, run: brokerRefusals},
		{name: "a listener taking an issuer's identity tokens", causes: []refusal.Cause{
			refusal.Unauthorized, refusal.IdentityIssuerUnavailable, refusal.IdentityToken,
		}, run: identityRefusals},
		{name: "a listener whose only credential is a broker token it requires", causes: []refusal.Cause{refusal.BrokerTokenRequired}, run: brokerRequiredRefusals},
		{name: "a listener whose grant manages no session consumer", causes: []refusal.Cause{refusal.NoGrant}, run: grantRefusals},
		{name: "a listener on a server with a small max payload", causes: []refusal.Cause{refusal.TooLarge}, run: payloadRefusals},
		{name: "the listener's handler chain", chain: true, causes: []refusal.Cause{
			refusal.TokensOpening, refusal.ConsumerError, refusal.RegistryUnavailable, refusal.StoreUnavailable,
			refusal.InterestPlanConflict, refusal.AnswerUnrecorded, refusal.AnswerStoreError, refusal.ConsumerLimit,
			refusal.EdgeBusUnavailable, refusal.PrivateProjectsUnknown, refusal.RegistrationRepairFailed,
		}, run: chainRefusals},
	}
	rowOf := map[refusal.Cause]string{}
	for _, group := range groups {
		for _, cause := range group.causes {
			if earlier, twice := rowOf[cause]; twice {
				t.Errorf("cause %s has a row on %q and on %q", cause, earlier, group.name)
			}
			rowOf[cause] = group.name
			if cause.FaultOnly() != group.chain {
				t.Errorf("cause %s is made on %q, but its fault-only mark is %t: a fault-only cause is made on the handler chain and every other on a process", cause, group.name, cause.FaultOnly())
			}
		}
	}
	causes := refusal.Causes()
	for _, cause := range causes {
		if _, made := rowOf[cause]; !made {
			t.Errorf("cause %s has no row", cause)
		}
	}
	for cause, group := range rowOf {
		if !slices.Contains(causes, cause) {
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
	rows.row(t, refusal.TokensOpening, func(t *testing.T) map[refusal.Cause]int {
		tokens := newBrokerTokens(listenerBrokerConfig{BrokerURL: "http://" + testport.Refused(t), AccountTokenFile: "/var/run/secrets/broker/token", Origin: listenerBrokerOrigin})
		front := refusals.countUncaused(logger, apiAuth(listenerAPIAuth{brokers: tokens, logger: logger, refusals: refusals}, http.NotFoundHandler()))
		recorder := httptest.NewRecorder()
		front.ServeHTTP(recorder, brokerTokenRequest(t, ciphertokentest.NewCaller(t), http.MethodPost, subscribeRoute, "access-token-too-early", consumerRegistration("ses_refused_early", "epoch-1")))
		requireRecorded(t, "a broker token before the spent-proof bucket opens", recorder, http.StatusServiceUnavailable, "service starting")
		rows.requireCode(t, "a broker token before the spent-proof bucket opens", recorder.Body.String())
		return oneRefusal(refusal.TokensOpening)
	})

	rig := newGateRig(t)
	rig.deps.registrationRefusals = refusals
	rig.front = refusals.countUncaused(logger, rig.front)
	routeOver := func(deps *listenerDeps, sessionID string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		refusals.countUncaused(logger, subscribeHandler(holdRouteBounds(deps), "test-machine", logger)).ServeHTTP(recorder, postJSON(subscribeRoute, consumerRegistration(sessionID, "epoch-1")))
		return recorder
	}
	rows.row(t, refusal.ConsumerError, func(t *testing.T) map[refusal.Cause]int {
		deps := &listenerDeps{client: rig.harness.client, registry: rig.harness.registry, sessions: rig.harness.sessions, registrationRefusals: refusals}
		recorder := routeOver(deps, "ses_refused_no_connection")
		requireRecorded(t, "a registration on a listener with no session-consumer connection", recorder, http.StatusServiceUnavailable, `"reason":"consumer_error"`)
		rows.requireCode(t, "a registration on a listener with no session-consumer connection", recorder.Body.String())
		return oneRefusal(refusal.ConsumerError)
	})
	rows.row(t, refusal.RegistryUnavailable, func(t *testing.T) map[refusal.Cause]int {
		sessions, err := session.OpenSessionRegistry(t.Context(), rig.harness.client.Conn, session.WithSessionReplicas(1))
		if err != nil {
			t.Fatalf("open the session registry: %v", err)
		}
		sessions.StopWatch()
		swapSessionBucket(t, rig.deps.consumers, sessions, func(kv natsgo.KeyValue) natsgo.KeyValue {
			return refusingEntryKV{KeyValue: kv, before: func() {}}
		})
		deps := &listenerDeps{client: rig.harness.client, registry: rig.harness.registry, sessions: sessions, consumers: rig.deps.consumers, registrationRefusals: refusals}
		recorder := routeOver(deps, "ses_refused_entry")
		requireRecorded(t, "a registration whose entry cannot be written", recorder, http.StatusServiceUnavailable, "injected session entry write failure")
		rows.requireCode(t, "a registration whose entry cannot be written", recorder.Body.String())
		return oneRefusal(refusal.RegistryUnavailable)
	})
	rows.row(t, refusal.StoreUnavailable, func(t *testing.T) map[refusal.Cause]int {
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
		return oneRefusal(refusal.StoreUnavailable)
	})
	rows.row(t, refusal.InterestPlanConflict, func(t *testing.T) map[refusal.Cause]int {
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
		refusals.countUncaused(logger, rig.mux).ServeHTTP(recorder, postJSON(subscribeRoute, consumerRegistration(sessionID, "epoch-1", "notifications.team.outrun")))
		requireRecorded(t, "a registration every plan of which is outrun", recorder, http.StatusServiceUnavailable, store.ErrInterestPlanConflict.Error())
		rows.requireCode(t, "a registration every plan of which is outrun", recorder.Body.String())
		if passes != registrationPlanAttempts {
			t.Fatalf("the registration made %d plans, want %d", passes, registrationPlanAttempts)
		}
		return oneRefusal(refusal.InterestPlanConflict)
	})
	rows.row(t, refusal.AnswerUnrecorded, func(t *testing.T) map[refusal.Cause]int {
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
		return oneRefusal(refusal.AnswerUnrecorded)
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
	rows.row(t, refusal.AnswerStoreError, func(t *testing.T) map[refusal.Cause]int {
		const sessionID = "ses_refused_first_record"
		recorder := rig.registerTitled(t, rig.serviceToken(sessionID, gateService), sessionID, "a first registration")
		requireRecorded(t, "a first registration whose record the bucket refuses", recorder, http.StatusRequestEntityTooLarge, "")
		t.Run("a move whose known-session bucket is gone since its admission", func(t *testing.T) {
			const sessionID, account = "019a0000-0000-7000-8000-00000000ca02", "system:serviceaccount:example-legacy:runner"
			moved := newGateRig(t)
			moved.deps.registrationRefusals = refusals
			moved.front = refusals.countUncaused(logger, moved.front)
			moved.registerOn(t, moved.serviceToken(sessionID, account), sessionID)
			mover := ciphertokentest.NewCaller(t)
			moved.broker.Says("access-token-of-the-move", moveAnswer(sessionID, "service:"+account, moved.caller.JKT(), mover))
			moved.deps.afterRegistrationUnlock = func(string) {
				if err := moved.harness.client.JS().DeleteKeyValue(bus.KnownSessionBucket); err != nil {
					t.Errorf("delete the known-session bucket after the move's admission: %v", err)
				}
			}
			recorder := httptest.NewRecorder()
			moved.front.ServeHTTP(recorder, brokerTokenRequest(t, mover, http.MethodPost, subscribeRoute, "access-token-of-the-move", consumerRegistration(sessionID, "epoch-of-the-move")))
			requireRecorded(t, "a move whose known-session bucket is gone since its admission", recorder, http.StatusServiceUnavailable, session.ErrKnownSessionsUnavailable.Error())
		})
		return map[refusal.Cause]int{refusal.AnswerStoreError: 2}
	})

	rows.row(t, refusal.ConsumerLimit, func(t *testing.T) map[refusal.Cause]int {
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
			refused := refusedThrough(t, refusals.countUncaused(logger, capped.mux), consumerRegistration("ses_refused_capped", "epoch-1"))
			refused.requireRefused(t, http.StatusServiceUnavailable, "consumer_limit")
			rows.requireCode(t, "a registration on a stream at its consumer cap", refused.raw)
		})
		return oneRefusal(refusal.ConsumerLimit)
	})
	rows.row(t, refusal.EdgeBusUnavailable, func(t *testing.T) map[refusal.Cause]int {
		t.Run("an edge listener whose claim read does not answer", func(t *testing.T) {
			edge := newEdgeRig(t)
			edge.deps.registrationRefusals = refusals
			edge.handler = refusals.countUncaused(logger, edge.handler)
			onStillClock(edge.deps, edge.harness.sessionClock)
			const sessionID, infraRole = "ses_refused_release_unanswered", "legion-infra-infra-6-reviewer"
			edge.placeElsewhereFollowing(t, sessionID, []string{}, contracts.RoleTopicPrefix+infraRole)
			setRegistryRoleKV(t, edge.deps.registry, bucketThatFails{KeyValue: registryRoleKV(t, edge.deps.registry), err: errors.New("nats: timeout")})
			recorder := edge.subscribe(t, edge.personToken(sessionID, edgeProject), sessionID)
			requireRecorded(t, "a registration at the edge whose role release the bus does not answer", recorder, http.StatusServiceUnavailable, busUnansweredPrefix)
			rows.requireCode(t, "a registration at the edge whose role release the bus does not answer", recorder.Body.String())
		})
		return oneRefusal(refusal.EdgeBusUnavailable)
	})
	rows.row(t, refusal.PrivateProjectsUnknown, func(t *testing.T) map[refusal.Cause]int {
		t.Run("a listener that has read no list of private projects", func(t *testing.T) {
			private := newPrivateRigWith(t, privateRigOptions{unread: true})
			private.deps.registrationRefusals = refusals
			private.handler = refusals.countUncaused(logger, private.handler)
			const sessionID = "ses_refused_private_unread"
			recorder := private.subscribe(t, private.namedToken(sessionID, "INFRA"), sessionID, privTopic)
			requireRecorded(t, "a registration of a project's topic its token does not name while the listener holds no list of private projects", recorder, http.StatusServiceUnavailable, `"reason":"`+refusal.PrivateProjectsUnknown.String()+`"`)
			rows.requireCode(t, "a registration of a project's topic its token does not name while the listener holds no list of private projects", recorder.Body.String())
		})
		return oneRefusal(refusal.PrivateProjectsUnknown)
	})
	rows.row(t, refusal.RegistrationRepairFailed, func(t *testing.T) map[refusal.Cause]int {
		t.Run("a listener whose repair of a refused registration's filter is denied", func(t *testing.T) {
			private := newPrivateRig(t)
			private.deps.registrationRefusals = refusals
			private.handler = refusals.countUncaused(logger, private.handler)
			const sessionID = "ses_refused_repair_denied"
			token := private.namedToken(sessionID, "INFRA")
			requireStatus(t, private.subscribe(t, token, sessionID, "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"), http.StatusOK, "the registration of PRIV's topic while PRIV is public")
			private.makePrivate(t, "PRIV")
			private.deps.consumers.consumers.SetUpdateFault(func(string) error {
				return fmt.Errorf("%w: %w", bus.ErrConsumerNotGranted, fmt.Errorf("%w: nats: Permissions Violation for Publish to %q", bus.ErrPublishDenied, "$JS.API.CONSUMER.CREATE."+bus.Stream))
			})
			recorder := private.subscribe(t, token, sessionID, "notifications.dispatch.issue.PRIV.PRIV-2.comment.created")
			requireRecorded(t, "a registration refused for PRIV's topic whose filter repair is denied", recorder, http.StatusServiceUnavailable, `"reason":"`+refusal.RegistrationRepairFailed.String()+`"`)
			rows.requireCode(t, "a registration refused for PRIV's topic whose filter repair is denied", recorder.Body.String())
		})
		return oneRefusal(refusal.RegistrationRepairFailed)
	})
}
