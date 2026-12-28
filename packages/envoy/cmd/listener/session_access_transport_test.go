package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	dispatchstoretest "github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func withRecipientAccess(deps outbox.Deps) outbox.Deps {
	deps.RecipientAccessRequired = access.RecipientAccessRequired
	deps.RecipientMayReadStored = access.RecipientMayReadStored
	return deps
}

func listenerCredentialToken(t *testing.T, rig *privateRig, sessionID, person string, projects ...string) string {
	t.Helper()
	token := sessionID + ":" + person + ":" + strings.Join(projects, ",")
	answer := sessionAnswer(sessionID, person, rig.caller.JKT())
	answer.Projects = slices.Sorted(slices.Values(projects))
	rig.broker.Says(token, answer)
	return token
}

func serveListenerAccess(t *testing.T, uri string, database *dispatchstore.Store, authorize dispatchapi.ListenerRecipientAuthorization) {
	t.Helper()
	serveListenerAccessAs(t, uri, "", uri, database, authorize)
}

// serveListenerAccessAs connects Dispatch with seed. The connection of adminURI sees every subscription of the server.
func serveListenerAccessAs(t *testing.T, uri, seed, adminURI string, database *dispatchstore.Store, authorize dispatchapi.ListenerRecipientAuthorization) {
	t.Helper()
	requests := dispatchstoretest.Request(t, database)
	service, err := envoybus.ConnectSessionAccess(t.Name(), []string{uri}, testnats.SeedOnly(seed))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the session-access connection to close", service.Close) })
	stop, err := dispatchapi.ServeListenerSessionAccess(t.Context(), service, database, requests, authorize, outbox.ProjectedSummary)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	observer := testnats.Connect(t, adminURI)
	t.Cleanup(observer.Close)
	testwait.Until(t, "Dispatch's session-access subscription to reach the hub", func() ([]string, bool) {
		subscriptions := testnats.Subscriptions(t, observer, bus.DispatchSessionAccessSubject)
		return subscriptions, slices.ContainsFunc(subscriptions, func(subscription string) bool {
			return strings.HasPrefix(subscription, "dispatch.session-access.> (connection ")
		})
	})
}

func canonicalListenerAccess(t *testing.T, rig *privateRig, database *dispatchstore.Store) {
	t.Helper()
	serveListenerAccess(t, rig.url, database, withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope)
	useListenerAccess(t, rig, bus.PrivacyAnswerRestricted)
}

func useListenerAccess(t *testing.T, rig *privateRig, answer string) {
	t.Helper()
	access := bus.NewDispatchSessionAccess(rig.harness.client)
	rig.deps.sessionAccess, rig.deps.delivery.sessionAccess, rig.relays.cfg.sessionAccess = access, access, access
	rigPrivacyAnswer(t, rig, answer)
}

func requireRefusedFrames(t *testing.T, rig *privateRig, want int64) {
	t.Helper()
	if got := rig.withheld(t, withheldRecipientRefused); got != want {
		t.Fatalf("envoy_private_frames_withheld_total{reason=%q} = %d, want %d", withheldRecipientRefused, got, want)
	}
}

func seedListenerAccess(t *testing.T) *dispatchstore.Store {
	t.Helper()
	database := migratedDispatchDatabase(t)
	for _, statement := range []string{
		`insert into people(email, member_kind) values ('outside@example.com', 'restricted')`,
		`insert into projects(key, name, default_assignee) values ('INFRA', 'Infra', 'alice'), ('PRIV', 'Private', 'alice')`,
		`insert into project_access(project_key, principal_kind, principal, added_by) values ('INFRA', 'person', 'outside@example.com', '{"kind":"user","id":"alice"}')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	return database
}

func listenerStoredMessage(t *testing.T, database *dispatchstore.Store, topic, target string, issue *string) contracts.Envelope {
	t.Helper()
	var messageID string
	if err := database.Pool.QueryRow(t.Context(), `insert into messages(issue_key, author, body, target)
		values ($1, '{"kind":"user","id":"alice"}', 'A private message', $2) returning id::text`, issue, target).Scan(&messageID); err != nil {
		t.Fatal(err)
	}
	post := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: messageID}
	item := listenerTestEnvelope(topic, bus.PublishDedupePrefix+"recipient-"+messageID)
	item.Source, item.SourceEventID = "dispatch", bus.DispatchPostEventID(post)
	event := model.Event{IssueKey: issue, Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: messageID, IssueKey: issue, Target: &target, Body: "A private message"}}}
	if issue != nil {
		event.Project, _, _ = strings.Cut(*issue, "-")
	}
	item.Payload = payloadJSON(t, event)
	return item
}

func TestSessionTransportListenerHolderOnlyCountsAsSessionUser(t *testing.T) {
	t.Parallel()
	const holder = "00000000-0000-4000-8000-000000001021"
	rig := newPrivateRig(t)
	database := seedListenerAccess(t)
	dispatchstoretest.CompleteSessionHistory(t, database)
	if _, err := database.Pool.Exec(t.Context(), `update people set member_kind = 'restricted' where email = 'alice';
		insert into project_access(project_key, principal_kind, principal, added_by) values ('INFRA', 'person', 'alice', '{"kind":"user","id":"alice"}')`); err != nil {
		t.Fatal(err)
	}
	canonicalListenerAccess(t, rig, database)
	token := listenerCredentialToken(t, rig, holder, "outside@example.com", "INFRA")
	requireStatus(t, rig.subscribe(t, token, holder), http.StatusOK, "the listener-only registration")
	testwait.Until(t, "the listener holder's committed credential use", func() (bool, bool) {
		var recorded bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (
			select from agent_sessions where id = $1 and person = 'outside@example.com'
				and target_project_keys @> array['INFRA']::text[])`, holder).Scan(&recorded); err != nil {
			t.Fatal(err)
		}
		return recorded, recorded
	})
	const page = `{"v":1,"kind":"history","session_id":"` + holder + `","frames":[{"kind":"opaque","seq":1}]}`
	source := agentstream.NewMemory()
	source.SetHistory(holder, "cursor", agentstream.Frame(page))
	handler, _, _ := dispatchMux(t, database, "", nil, nil, func(input *dispatchapi.DepsInput) { input.AgentStream = source })
	for _, viewer := range []struct {
		person string
		status int
	}{
		{"outside@example.com", http.StatusOK},
		{"alice", http.StatusConflict},
	} {
		request := httptest.NewRequest(http.MethodGet, "/api/v2/agents/"+holder+"/stream/history?before=cursor", nil)
		request.Header.Set(rigUserHeader, viewer.person)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		requireStatus(t, response, viewer.status, viewer.person+" reading the listener holder's conversation")
		if viewer.status == http.StatusOK && response.Body.String() != page {
			t.Fatalf("the holder's page = %s, want %s", response.Body.String(), page)
		}
	}
	var written int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where actor ->> 'id' = $1`, holder).Scan(&written); err != nil || written != 0 {
		t.Fatalf("the listener holder wrote %d content events (%v), want none", written, err)
	}
}

func TestAStaleUseReportCannotReplaceANewerReceivingRegistration(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"registration", "claim"} {
		t.Run(path, func(t *testing.T) {
			rig := newPrivateRig(t)
			firstArrived, nextArrived := make(chan struct{}, 1), make(chan struct{}, 4)
			release := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			listenerAccessService(t, rig, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				if request.Item != nil {
					return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
				}
				if len(request.Credential.Projects) == 1 {
					firstArrived <- struct{}{}
					select {
					case <-release:
						return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
					case <-ctx.Done():
						return bus.DispatchSessionAccessAnswer{}, ctx.Err()
					}
				}
				nextArrived <- struct{}{}
				return bus.DispatchSessionAccessAnswer{}, errors.New("the newer credential's report failed")
			})
			first := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA")
			requireStatus(t, rig.subscribe(t, first, privIntruder), http.StatusOK, "registration before its report finishes")
			testwait.Receive(t, "the first replica's delayed report", firstArrived)
			second := *rig.deps
			second.receivingReports = nil
			routes := http.NewServeMux()
			registerV1Routes(routes, &second, "test-machine", rig.harness.config.logger)
			handler := apiAuth(listenerAPIAuth{brokers: rig.brokers, logger: rig.harness.config.logger}, routes)
			changed := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA", "PRIV")
			call := func(endpoint, body string) *httptest.ResponseRecorder {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, brokerTokenRequest(t, rig.caller, http.MethodPost, endpoint, changed, body))
				return response
			}
			if path == "claim" {
				requireStatus(t, call("/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":"stale-report-role"}`, privIntruder)),
					http.StatusOK, "the newer credential's claim")
			} else {
				requireStatus(t, call("/v1/interests/subscribe", consumerRegistration(privIntruder, "epoch-1")),
					http.StatusOK, "the newer credential's registration")
			}
			testwait.Receive(t, "the second replica's failed report", nextArrived)
			waitForSecond := func() {
				t.Helper()
				testwait.Eventually(t, "the second replica's report to finish", func() bool {
					second.receivingReports.mu.Lock()
					defer second.receivingReports.mu.Unlock()
					return len(second.receivingReports.pending) == 0
				})
			}
			waitForSecond()
			expected := listenerwire.SessionCredential{Person: "outside@example.com", Projects: []string{"INFRA", "PRIV"}, Broker: true}
			before, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), privIntruder)
			credential, known := before.ReceivingCredential()
			if err != nil || !found || !known || !credential.Equal(expected) || before.Receiving.Settled {
				t.Fatalf("the newer operation lost or settled its credential: %+v found=%t known=%t err=%v", before, found, known, err)
			}
			revision := testnats.LastSequence(t, rig.harness.client.Conn, bus.SessionBucket, privIntruder)
			unblock()
			awaitReceivingReports(t, rig)
			after, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), privIntruder)
			credential, known = after.ReceivingCredential()
			if err != nil || !found || !known || !credential.Equal(expected) || after.Receiving.Settled ||
				after.AdmissionToken != before.AdmissionToken || testnats.LastSequence(t, rig.harness.client.Conn, bus.SessionBucket, privIntruder) != revision {
				t.Fatalf("the earlier report changed the newer registration: %+v found=%t known=%t err=%v", after, found, known, err)
			}
			requireStatus(t, call("/v1/interests/subscribe", consumerRegistration(privIntruder, "epoch-1")),
				http.StatusOK, "the newer credential's next registration")
			testwait.Receive(t, "the newer credential's retried report", nextArrived)
			waitForSecond()
		})
	}
}

func TestAFailedSessionUseReportRecoversThroughTheExistingReplay(t *testing.T) {
	t.Parallel()
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
	var unavailable atomic.Bool
	judged := make(chan struct{}, 8)
	listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		if unavailable.Load() {
			if request.Item != nil {
				judged <- struct{}{}
			}
			return bus.DispatchSessionAccessAnswer{}, errors.New("the database is unavailable")
		}
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
	})
	receiver := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	first := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA")
	requireStatus(t, rig.subscribe(t, first, privIntruder, infraEvent), http.StatusOK, "the first registration")
	unavailable.Store(true)
	changed := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA", "PRIV")
	requireStatus(t, rig.subscribe(t, changed, privIntruder, infraEvent), http.StatusOK, "registration despite the failed credential report")
	item := listenerTestEnvelope(infraEvent, "recover-unacknowledged-frame")
	item.Source = "dispatch"
	if _, err := rig.harness.client.JS().Publish(infraEvent, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the relay's unanswered item authorization", judged)
	marker, _ := rig.storeEvent(t, infraEvent)
	receiver.noneBefore(t, marker)
	unavailable.Store(false)
	requireStatus(t, rig.subscribe(t, changed, privIntruder, infraEvent), http.StatusOK, "the recovered credential report")
	if frame := receiveFrames(t, receiver, 1)[0]; frame.item.EventID != item.EventID {
		t.Fatalf("replay after recovery delivered %s, want retained frame %s", frame.item.EventID, item.EventID)
	}
}

func TestAKeptNoProjectCopyDoesNotPassToANonpartyHolder(t *testing.T) {
	t.Parallel()
	const role = "kept-no-project-party"
	rig := newPrivateRig(t)
	database := seedListenerAccess(t)
	canonicalListenerAccess(t, rig, database)
	receiver := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	token := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA")
	requireStatus(t, rig.subscribe(t, token, privIntruder, infraEvent), http.StatusOK, "the nonparty's receiving registration")
	cfg := *rig.deps.delivery
	item := listenerStoredMessage(t, database, contracts.RoleTopicPrefix+role, "role:"+role, nil)
	kept, err := keepRoleMessage(cfg, role, item, bus.Keep{})
	if err != nil {
		t.Fatal(err)
	}
	requireStatus(t, rig.claimAs(t, token, privIntruder, role), http.StatusOK, "the nonparty's role takeover")
	awaitKeptHandoversIdle(t, &cfg, role)
	if err := drainKeptRole(testwait.Context(t), cfg, role, time.Now); err != nil {
		t.Fatal(err)
	}
	marker, _ := rig.storeEvent(t, infraEvent)
	receiver.noneBefore(t, marker)
	cursor, err := rig.harness.client.ReadKeptRoleCursor(testwait.Context(t), role)
	if err != nil || cursor.Cursor.Kept >= kept.sequence || cursor.Cursor.Claiming != 0 {
		t.Fatalf("the nonparty consumed or claimed the no-project copy: %+v err=%v", cursor.Cursor, err)
	}
	if forwards := storedForwards(t, rig.harness.client, contracts.LegacyAgentSubject(privIntruder)); forwards != 0 {
		t.Fatalf("the nonparty's private lane holds %d protected forwards, want none", forwards)
	}
	if _, err := database.Pool.Exec(t.Context(), `update people set member_kind = 'full' where email = 'outside@example.com'`); err != nil {
		t.Fatal(err)
	}
	if err := drainKeptRole(testwait.Context(t), cfg, role, time.Now); err != nil {
		t.Fatal(err)
	}
	if frame := receiveFrames(t, receiver, 1)[0]; frame.item.EventID != item.EventID {
		t.Fatalf("the party received %s, want the retained no-project copy %s", frame.item.EventID, item.EventID)
	}
}

func TestRevokingTheSameCredentialsGrantBeforeFinalRelayWithholdsWithoutConsuming(t *testing.T) {
	t.Parallel()
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
	database := seedListenerAccess(t)
	for _, statement := range []string{
		`update projects set visibility = 'private' where key = 'PRIV'`,
		`insert into project_access(project_key, principal_kind, principal, added_by) values ('PRIV', 'person', 'outside@example.com', '{"kind":"user","id":"alice"}')`,
		`insert into issues(key, project_key, number, title, created_by, rank) values ('PRIV-1', 'PRIV', 1, 'Private issue', '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	rig.makePrivate(t, "PRIV")
	revoked := make(chan struct{})
	var checks atomic.Int32
	serveListenerAccess(t, rig.url, database, func(ctx context.Context, q dispatchstore.Queryer, actor model.Actor, item contracts.Envelope) (bool, error) {
		allowed, err := withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope(ctx, q, actor, item)
		if checks.Add(1) == 1 && allowed && err == nil {
			if _, revokeErr := database.Pool.Exec(ctx, `delete from project_access where project_key = 'PRIV' and principal = 'outside@example.com'`); revokeErr != nil {
				return false, revokeErr
			}
			close(revoked)
		}
		return allowed, err
	})
	access := bus.NewDispatchSessionAccess(rig.harness.client)
	rig.deps.sessionAccess, rig.deps.delivery.sessionAccess, rig.relays.cfg.sessionAccess = access, access, access
	rigPrivacyAnswer(t, rig, bus.PrivacyAnswerRestricted)
	receiver := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	token := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA", "PRIV")
	requireStatus(t, rig.subscribe(t, token, privIntruder, infraEvent, privEvent), http.StatusOK, "the initially granted registration")
	issue, own := "PRIV-1", contracts.LegacyAgentSubject(privIntruder)
	item := listenerStoredMessage(t, database, own, "session:"+privIntruder, &issue)
	if _, err := rig.harness.client.JS().Publish(own, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the grant revocation between judge and final relay", revoked)
	marker, _ := rig.storeEvent(t, infraEvent)
	receiver.noneBefore(t, marker)
	if _, err := database.Pool.Exec(t.Context(), `insert into project_access(project_key, principal_kind, principal, added_by) values ('PRIV', 'person', 'outside@example.com', '{"kind":"user","id":"alice"}')`); err != nil {
		t.Fatal(err)
	}
	if frame := receiveFrames(t, receiver, 1)[0]; frame.item.EventID != item.EventID {
		t.Fatalf("redelivery after grant restoration delivered %s, want unconsumed frame %s", frame.item.EventID, item.EventID)
	}
}

func TestAllPublicRegistrationAndKeptRoleHandoverBehaveAsMain(t *testing.T) {
	t.Parallel()
	const role = "all-public-baseline"
	rig := newPrivateRig(t)
	database := migratedDispatchDatabase(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into projects(key, name, default_assignee) values ('INFRA', 'Infra', 'alice');
		insert into issues(key, project_key, number, title, created_by, rank) values ('INFRA-1', 'INFRA', 1, 'Public issue', '{"kind":"user","id":"alice"}', 'U')`); err != nil {
		t.Fatal(err)
	}
	canonicalListenerAccess(t, rig, database)
	rigPrivacyAnswer(t, rig, bus.PrivacyAnswerOpen)
	receiver := startSessionStandIn(t, rig.url, privOwner, answerDone)
	token := listenerCredentialToken(t, rig, privOwner, "alice", "INFRA")
	requireStatus(t, rig.subscribe(t, token, privOwner, infraEvent), http.StatusOK, "the public registration")
	issue := "INFRA-1"
	item := listenerStoredMessage(t, database, contracts.RoleTopicPrefix+role, "role:"+role, &issue)
	cfg := *rig.deps.delivery
	kept, err := keepRoleMessage(cfg, role, item, bus.Keep{})
	if err != nil {
		t.Fatal(err)
	}
	requireStatus(t, rig.claimAs(t, token, privOwner, role), http.StatusOK, "the public role handover")
	awaitKeptHandoversIdle(t, &cfg, role)
	if err := drainKeptRole(testwait.Context(t), cfg, role, time.Now); err != nil {
		t.Fatal(err)
	}
	if frame := receiveFrames(t, receiver, 1)[0]; frame.item.EventID != item.EventID {
		t.Fatalf("all-public role handover delivered %s, want %s", frame.item.EventID, item.EventID)
	}
	testwait.Eventually(t, "the all-public kept cursor to advance", func() bool {
		cursor, err := rig.harness.client.ReadKeptRoleCursor(testwait.Context(t), role)
		return err == nil && cursor.Cursor.Kept >= kept.sequence
	})
}

func TestKnownPublicListenerDeliverySurvivesItemAuthorizerFailure(t *testing.T) {
	t.Parallel()
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
	database := migratedDispatchDatabase(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into projects(key, name, default_assignee) values ('INFRA', 'Infra', 'alice');
		insert into issues(key, project_key, number, title, created_by, rank) values ('INFRA-1', 'INFRA', 1, 'Public issue', '{"kind":"user","id":"alice"}', 'U')`); err != nil {
		t.Fatal(err)
	}
	var itemChecks atomic.Int32
	serveListenerAccess(t, rig.url, database, func(context.Context, dispatchstore.Queryer, model.Actor, contracts.Envelope) (bool, error) {
		itemChecks.Add(1)
		return false, errors.New("item authorizer unavailable")
	})
	access := bus.NewDispatchSessionAccess(rig.harness.client)
	rig.deps.sessionAccess, rig.deps.delivery.sessionAccess, rig.relays.cfg.sessionAccess = access, access, access
	rigPrivacyAnswer(t, rig, bus.PrivacyAnswerOpen)
	receiver := startSessionStandIn(t, rig.url, privOwner, answerDone)
	token := listenerCredentialToken(t, rig, privOwner, "alice", "INFRA")
	requireStatus(t, rig.subscribe(t, token, privOwner, infraEvent), http.StatusOK, "the public receiving registration")
	issue := "INFRA-1"
	for range 3 {
		item := listenerStoredMessage(t, database, infraEvent, "session:"+privOwner, &issue)
		if _, err := rig.harness.client.JS().Publish(infraEvent, marshalListenerEnvelope(t, item)); err != nil {
			t.Fatal(err)
		}
		if got := receiveFrames(t, receiver, 1)[0].item.EventID; got != item.EventID {
			t.Fatalf("public frame = %s, want %s", got, item.EventID)
		}
	}
	const role = "public-authorizer-outage"
	item := listenerStoredMessage(t, database, contracts.RoleTopicPrefix+role, "role:"+role, &issue)
	cfg := *rig.deps.delivery
	if _, err := keepRoleMessage(cfg, role, item, bus.Keep{}); err != nil {
		t.Fatal(err)
	}
	requireStatus(t, rig.claimAs(t, token, privOwner, role), http.StatusOK, "the public role takeover during the item outage")
	awaitKeptHandoversIdle(t, &cfg, role)
	if err := drainKeptRole(testwait.Context(t), cfg, role, time.Now); err != nil {
		t.Fatal(err)
	}
	if got := receiveFrames(t, receiver, 1)[0].item.EventID; got != item.EventID {
		t.Fatalf("kept public frame = %s, want %s", got, item.EventID)
	}
	if got := itemChecks.Load(); got != 0 {
		t.Fatalf("known public batches made %d item-authorizer calls, want zero", got)
	}
}

func TestAStoredAnswerThatCannotAuthorizeAnItemKeepsItForRecovery(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"refused", "expired", "restricted"} {
		t.Run(mode, func(t *testing.T) {
			rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
			var available atomic.Bool
			var checks atomic.Int32
			listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				if request.Item == nil {
					return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
				}
				checks.Add(1)
				if available.Load() {
					return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
				}
				return bus.DispatchSessionAccessAnswer{}, errors.New("item authorizer unavailable")
			})
			answer := listenerPrivacyAnswer(t, rig.harness.client, bus.PrivacyAnswerOpen)
			var wallOffset atomic.Int64
			answer.wallNow = func() time.Time { return time.Now().Add(time.Duration(wallOffset.Load())) }
			attachPrivacyAnswer(rig, answer)
			receiver := startSessionStandIn(t, rig.url, privOwner, answerDone)
			token := listenerCredentialToken(t, rig, privOwner, "alice", "INFRA")
			requireStatus(t, rig.subscribe(t, token, privOwner, infraEvent), http.StatusOK, "the receiving registration")
			switch mode {
			case "refused":
				losePrivacyAnswer(t, answer)
			case "expired":
				wallOffset.Store(int64(31 * time.Second))
			case "restricted":
				if _, err := bus.WritePrivacyAnswer(t.Context(), rig.harness.client, bus.PrivacyAnswerRestricted, nil); err != nil {
					t.Fatal(err)
				}
				answer.refresh(t.Context())
			}
			item := listenerTestEnvelope(infraEvent, "withheld-"+mode)
			item.Source = "dispatch"
			allowed, err := rig.deps.delivery.recipientAllows(testwait.Context(t), privOwner, item)
			if allowed || err == nil {
				t.Fatalf("%s authorization = %t, %v, want unread and held", mode, allowed, err)
			}
			if _, err := rig.harness.client.JS().Publish(infraEvent, marshalListenerEnvelope(t, item)); err != nil {
				t.Fatal(err)
			}
			marker, _ := rig.storeEvent(t, infraEvent)
			receiver.noneBefore(t, marker)
			if mode != "restricted" && checks.Load() != 0 {
				t.Fatal("an unknown stored answer made a per-item question to Dispatch")
			}
			available.Store(true)
			answer.read = bus.ReadPrivacyAnswer
			answer.refresh(t.Context())
			if got := receiveFrames(t, receiver, 1)[0].item.EventID; got != item.EventID {
				t.Fatalf("recovery delivered %s, want retained %s", got, item.EventID)
			}
		})
	}
}

func TestAReplacementReceivingCredentialControlsProtectedListenerReplay(t *testing.T) {
	t.Parallel()
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
	database := seedListenerAccess(t)
	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'PRIV';
		insert into project_access(project_key, principal_kind, principal, added_by) values ('PRIV', 'person', 'outside@example.com', '{"kind":"user","id":"alice"}');
		insert into issues(key, project_key, number, title, created_by, rank) values ('PRIV-1', 'PRIV', 1, 'Private issue', '{"kind":"user","id":"alice"}', 'U')`); err != nil {
		t.Fatal(err)
	}
	canonicalListenerAccess(t, rig, database)
	receiver := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	first := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA", "PRIV")
	requireStatus(t, rig.subscribe(t, first, privIntruder, infraEvent, privEvent), http.StatusOK, "the original protected registration")
	issue, own := "PRIV-1", contracts.LegacyAgentSubject(privIntruder)
	item := listenerStoredMessage(t, database, own, "session:"+privIntruder, &issue)
	replacement := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA")
	requireStatus(t, rig.subscribe(t, replacement, privIntruder, infraEvent, privEvent), http.StatusOK, "the narrower receiving credential")
	if allowed, err := rig.deps.delivery.recipientAllows(testwait.Context(t), privIntruder, item); err != nil || allowed {
		t.Fatalf("replacement credential authorization = %t, %v; want unread", allowed, err)
	}
	if _, err := rig.harness.client.JS().Publish(own, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatal(err)
	}
	marker, _ := rig.storeEvent(t, infraEvent)
	receiver.noneBefore(t, marker)
	requireStatus(t, rig.subscribe(t, first, privIntruder, infraEvent, privEvent), http.StatusOK, "the restored protected receiving credential")
	if got := receiveFrames(t, receiver, 1)[0].item.EventID; got != item.EventID {
		t.Fatalf("protected delivery to replacement registration = %s, want retained %s", got, item.EventID)
	}
}

type publicTransportSurface struct {
	call  func(*testing.T, string, string, string, string) *httptest.ResponseRecorder
	token func(*testing.T, string, ...string) string
}

type publicTransportFault struct {
	mode      atomic.Pointer[string]
	release   chan struct{}
	unblock   func()
	arrived   chan struct{}
	requested chan string
	stalled   chan string
	active    atomic.Int32
	timedOut  atomic.Bool
	database  *dispatchstore.Store
	completed chan string
}

func (f *publicTransportFault) set(mode string) {
	f.mode.Store(&mode)
}

func servePublicTransportFaults(t *testing.T, rig *privateRig, backend *bus.DispatchSessionAccess) *publicTransportFault {
	t.Helper()
	fault := &publicTransportFault{
		release: make(chan struct{}), arrived: make(chan struct{}, 16),
		requested: make(chan string, 128), completed: make(chan string, 128), stalled: make(chan string, 128),
	}
	initialRelease := fault.release
	fault.unblock = sync.OnceFunc(func() { close(initialRelease) })
	fault.set("healthy")
	service := setupPublishTestClientOn(t, rig.url)
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), service, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		if request.Item == nil && (strings.HasSuffix(request.Session, "-new") ||
			strings.HasPrefix(request.Session, "occupied-report-") || request.Credential != nil && len(request.Credential.Projects) == 3) {
			switch *fault.mode.Load() {
			case "failed":
				fault.completed <- request.Session
				return bus.DispatchSessionAccessAnswer{}, errors.New("injected use-record failure")
			case "timeout":
				fault.active.Add(1)
				defer fault.active.Add(-1)
				fault.stalled <- request.Session
				release := fault.release
				<-ctx.Done()
				fault.timedOut.Store(true)
				fault.completed <- request.Session
				<-release
				return bus.DispatchSessionAccessAnswer{}, ctx.Err()
			case "busy":
				select {
				case fault.arrived <- struct{}{}:
				default:
				}
				release := fault.release
				<-release
				return bus.DispatchSessionAccessAnswer{}, errors.New("injected occupied report")
			}
		}
		return backend.Request(ctx, request)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	t.Cleanup(fault.unblock)
	tap, err := rig.harness.client.Connection().Subscribe(bus.DispatchSessionAccessSubject, func(message *natsgo.Msg) {
		var request bus.DispatchSessionAccessRequest
		if json.Unmarshal(message.Data, &request) == nil && request.Item == nil {
			select {
			case fault.requested <- request.Session:
			default:
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tap.Unsubscribe() })
	access := bus.NewDispatchSessionAccess(rig.harness.client)
	rig.deps.sessionAccess, rig.deps.delivery.sessionAccess, rig.relays.cfg.sessionAccess = access, access, access
	rigPrivacyAnswer(t, rig, bus.PrivacyAnswerOpen)
	if err := service.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
	return fault
}

func occupyPublicTransportReports(t *testing.T, rig *privateRig, fault *publicTransportFault) func() {
	t.Helper()
	fault.set("busy")
	ctx, cancel := context.WithCancel(t.Context())
	completed := make(chan struct{}, 16)
	for index := range 16 {
		go func() {
			defer func() { completed <- struct{}{} }()
			// A report that began before can hold a slot still, and the service then turns one of these away.
			for {
				_, err := rig.deps.sessionAccess.Request(ctx, bus.DispatchSessionAccessRequest{
					Session: fmt.Sprintf("occupied-report-%d", index), Credential: &listenerwire.SessionCredential{Person: "alice"},
				})
				if err == nil || err.Error() != "session access busy" {
					return
				}
			}
		}()
	}
	for range 16 {
		testwait.Receive(t, "one of sixteen occupied use-report slots", fault.arrived)
	}
	if _, err := rig.deps.sessionAccess.Request(testwait.Context(t), bus.DispatchSessionAccessRequest{
		Session: "busy-probe", Credential: &listenerwire.SessionCredential{Person: "alice"},
	}); err == nil || err.Error() != "session access busy" {
		t.Errorf("saturated report service answered %v, want session access busy", err)
	}
	release := sync.OnceFunc(func() {
		fault.unblock()
		cancel()
		for range 16 {
			testwait.Receive(t, "an occupied report request to finish", completed)
		}
	})
	t.Cleanup(release)
	return release
}

func seedKnownPublicTransport(t *testing.T, database *dispatchstore.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into people(email, member_kind) values ('alice', 'full') on conflict (email) do update set member_kind = 'full';
		insert into projects(key, name, default_assignee) values
			('INFRA', 'Public transport', 'alice'), ('PUBL', 'Public transport peers', 'alice'),
			('NEXT', 'Public transport replacement', 'alice') on conflict (key) do nothing`); err != nil {
		t.Fatal(err)
	}
	var restricted bool
	if err := database.Pool.QueryRow(t.Context(), `select
		exists (select from projects where visibility <> 'public')
		or exists (select from people where member_kind <> 'full')`).Scan(&restricted); err != nil || restricted {
		t.Fatalf("known-public/full fixture: restricted=%t err=%v", restricted, err)
	}
}

func knownPublicTransportAnswer(t *testing.T, answer *privacyAnswer, stage string) {
	t.Helper()
	if got := answer.current(); got != bus.PrivacyAnswerOpen {
		t.Errorf("%s: stored privacy answer = %q, want open", stage, got)
	}
}

func publicTransportFaultObserved(t *testing.T, fault *publicTransportFault, mode, prefix string) {
	t.Helper()
	channel := fault.requested
	if mode == "failed" || mode == "timeout" {
		channel = fault.completed
	}
	wanted := map[string]bool{prefix + "-new": true, prefix + "-receiver": true}
	for len(wanted) != 0 {
		delete(wanted, testwait.Receive(t, "the "+mode+" use-report outcome for the new registration and changed claim", channel))
	}
}

func publicTransportFrame(t *testing.T, rig *privateRig, receiver *sessionStandIn, topic, event, payload string) {
	t.Helper()
	marker := listenerTestEnvelope(topic, event+"-after")
	if _, err := rig.harness.client.JS().Publish(topic, marshalListenerEnvelope(t, marker)); err != nil {
		t.Fatal(err)
	}
	found := false
	for {
		frame := testwait.Receive(t, "the operation's delivered frame or its following public marker", receiver.frames)
		if frame.item.EventID == marker.EventID {
			break
		}
		if frame.item.EventID == event {
			found = true
			if frame.seq == 0 || frame.item.PayloadSummary != payload {
				t.Errorf("delivered seq=%d payload=%q, want a durable frame with %q", frame.seq, frame.item.PayloadSummary, payload)
			}
		} else {
			t.Errorf("delivered unrelated frame %s while waiting for %s", frame.item.EventID, event)
		}
	}
	if !found {
		t.Errorf("main-compatible delivery omitted event %s with payload %q before its following public marker", event, payload)
	}
}

func publicDispatchDelivery(t *testing.T, rig *privateRig, receiver *sessionStandIn, topic, prefix string) {
	t.Helper()
	item := listenerTestEnvelope(topic, prefix+"-producer")
	item.Source, item.PayloadSummary = "dispatch", "known-public durable producer frame"
	if err := receiver.conn.Publish(topic, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatal(err)
	}
	if err := receiver.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	publicTransportFrame(t, rig, receiver, topic, item.EventID, item.PayloadSummary)
}

func publicMountedSurface(rig *privateRig) publicTransportSurface {
	return publicTransportSurface{
		call: rig.call,
		token: func(t *testing.T, sessionID string, projects ...string) string {
			return listenerCredentialToken(t, rig, sessionID, "alice", projects...)
		},
	}
}

func exerciseKnownPublicTransport(t *testing.T, rig *privateRig, setup, surface publicTransportSurface, prefix string, fault *publicTransportFault) (*sessionStandIn, string) {
	t.Helper()
	receiverID, registeringID, senderID := prefix+"-receiver", prefix+"-new", prefix+"-sender"
	role, claimedRole := prefix+"-held", prefix+"-claim"
	topic := "notifications.dispatch.issue.INFRA.INFRA-1." + prefix
	receiver := startSessionStandIn(t, rig.url, receiverID, answerDone)
	setupToken := setup.token(t, receiverID, "INFRA", "PUBL")
	requireStatus(t, setup.call(t, http.MethodPost, setupToken, "/v1/interests/subscribe",
		consumerRegistration(receiverID, "epoch-1", topic)), http.StatusOK, "the independent public receiving control")
	requireStatus(t, setup.call(t, http.MethodPost, setupToken, "/v1/roles/set",
		fmt.Sprintf(`{"session_id":%q,"role":%q}`, receiverID, role)), http.StatusOK, "the independent public role control")
	type operationAnswer struct {
		response *httptest.ResponseRecorder
		timedOut bool
	}
	registered := make(chan operationAnswer, 1)
	claimed := make(chan operationAnswer, 1)
	newToken := surface.token(t, registeringID, "INFRA", "PUBL")
	claimToken := surface.token(t, receiverID, "INFRA", "NEXT", "PUBL")
	go func() {
		defer close(registered)
		response := surface.call(t, http.MethodPost, newToken, "/v1/interests/subscribe",
			consumerRegistration(registeringID, "epoch-1", topic))
		registered <- operationAnswer{response: response, timedOut: fault != nil && fault.timedOut.Load()}
	}()
	go func() {
		defer close(claimed)
		response := surface.call(t, http.MethodPost, claimToken, "/v1/roles/set",
			fmt.Sprintf(`{"session_id":%q,"role":%q}`, receiverID, claimedRole))
		claimed <- operationAnswer{response: response, timedOut: fault != nil && fault.timedOut.Load()}
	}()
	if fault != nil && *fault.mode.Load() == "timeout" {
		wanted := map[string]bool{registeringID: true, receiverID: true}
		for len(wanted) != 0 {
			delete(wanted, testwait.Receive(t, "the deliberately stalled use reports", fault.stalled))
		}
	}
	senderToken := surface.token(t, senderID, "INFRA", "PUBL")
	t.Run("send", func(t *testing.T) {
		response := surface.call(t, http.MethodPost, senderToken, "/v1/messages/send",
			fmt.Sprintf(`{"target_session":%q,"source_session":%q,"source":"agent","message":"known-public direct message"}`, receiverID, senderID))
		if response.Code != http.StatusOK {
			t.Errorf("send = %d %s, want main's 200", response.Code, response.Body.String())
			return
		}
		var answer listenerwire.SendResponse
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		if answer.Recipient != receiverID || answer.EventID == "" {
			t.Errorf("send answer=%+v, want an event sent to %s", answer, receiverID)
		}
		publicTransportFrame(t, rig, receiver, topic, answer.EventID, "known-public direct message")
	})
	t.Run("publish", func(t *testing.T) {
		response := surface.call(t, http.MethodPost, senderToken, "/v1/messages/publish",
			fmt.Sprintf(`{"topic":%q,"source_session":%q,"source":"agent","message":"known-public role message"}`, contracts.RoleTopicPrefix+role, senderID))
		if response.Code != http.StatusOK {
			t.Errorf("publish = %d %s, want main's 200", response.Code, response.Body.String())
			return
		}
		var answer listenerwire.PublishResponse
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		if answer.Holder != receiverID || answer.EventID == "" {
			t.Errorf("publish answer=%+v, want the role message at %s", answer, receiverID)
		}
		publicTransportFrame(t, rig, receiver, topic, answer.EventID, "known-public role message")
	})
	t.Run("producer-live-frame", func(t *testing.T) {
		source := agentstream.NewNATS(rig.harness.client.Connection())
		frames := make(chan agentstream.Frame, 1)
		stop, err := source.Subscribe(senderID, func(frame agentstream.Frame) { frames <- frame })
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		if err := rig.harness.client.Connection().Flush(); err != nil {
			t.Fatal(err)
		}
		const page = `{"v":1,"kind":"live","frames":[{"kind":"opaque","seq":1,"text":"known-public producer output"}]}`
		if err := receiver.conn.Publish(contracts.AgentStreamFramesSubject(senderID), []byte(page)); err != nil {
			t.Fatal(err)
		}
		if frame := testwait.Receive(t, "the real NATS producer's usable live frame", frames); string(frame) != page {
			t.Errorf("producer live output=%s, want %s", frame, page)
		}
	})
	t.Run("registration", func(t *testing.T) {
		answer := testwait.Receive(t, "the new public registration answer", registered)
		response := answer.response
		if response == nil {
			t.Error("the public registration returned no HTTP answer")
			return
		}
		if fault != nil && *fault.mode.Load() == "timeout" && answer.timedOut {
			t.Error("the registration did not answer before the stalled use report's timeout")
		}
		if response.Code != http.StatusOK {
			t.Errorf("registration = %d %s, want main's 200", response.Code, response.Body.String())
			return
		}
		var registration subscribeAnswer
		if err := json.Unmarshal(response.Body.Bytes(), &registration); err != nil || registration.Delivery == nil ||
			registration.Delivery.Mode != "consumer" || registration.Delivery.Subject != bus.DeliverSubject(registeringID) {
			t.Errorf("registration = %s (%v), want consumer delivery for %s", response.Body.String(), err, registeringID)
		}
	})
	t.Run("role-claim", func(t *testing.T) {
		answer := testwait.Receive(t, "the public role claim answer", claimed)
		response := answer.response
		if response == nil {
			t.Error("the role claim returned no HTTP answer")
			return
		}
		if fault != nil && *fault.mode.Load() == "timeout" && answer.timedOut {
			t.Error("the role claim did not answer before the stalled use report's timeout")
		}
		if response.Code != http.StatusOK {
			t.Errorf("role claim = %d %s, want main's 200", response.Code, response.Body.String())
			return
		}
		claim, err := rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), claimedRole)
		if err != nil || claim.HolderSessionID != receiverID {
			t.Errorf("claimed role holder=%q err=%v, want %s", claim.HolderSessionID, err, receiverID)
		}
	})
	t.Run("wrong-session", func(t *testing.T) {
		response := surface.call(t, http.MethodPost, senderToken, "/v1/roles/set",
			fmt.Sprintf(`{"session_id":%q,"role":%q}`, receiverID, prefix+"-forged"))
		if response.Code != http.StatusForbidden {
			t.Errorf("claim as another authenticated session = %d %s, want 403", response.Code, response.Body.String())
		}
	})
	return receiver, topic
}

func publicTransportBackend(t *testing.T) (*bus.DispatchSessionAccess, *dispatchstore.Store) {
	t.Helper()
	database := migratedDispatchDatabase(t)
	seedKnownPublicTransport(t, database)
	_, uri := testnats.Start(t)
	client := setupPublishTestClientOn(t, uri)
	serveListenerAccess(t, uri, database, withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope)
	return bus.NewDispatchSessionAccess(client), database
}

func exercisePublicTransportFault(t *testing.T, rig *privateRig, setup, surface publicTransportSurface, fault *publicTransportFault, mode, prefix string) {
	t.Helper()
	fault.set("healthy")
	gate := make(chan struct{})
	fault.release = gate
	fault.unblock = sync.OnceFunc(func() { close(gate) })
	fault.timedOut.Store(false)
	t.Cleanup(fault.unblock)
	control := setup
	var once sync.Once
	var release func()
	control.call = func(t *testing.T, method, token, path, body string) *httptest.ResponseRecorder {
		response := setup.call(t, method, token, path, body)
		if path == "/v1/roles/set" {
			once.Do(func() {
				if mode == "busy" {
					release = occupyPublicTransportReports(t, rig, fault)
				} else {
					fault.set(mode)
				}
				knownPublicTransportAnswer(t, rig.deps.privacy, "during "+mode)
			})
		}
		return response
	}
	receiver, topic := exerciseKnownPublicTransport(t, rig, control, surface, prefix, fault)
	publicDispatchDelivery(t, rig, receiver, topic, prefix)
	publicTransportFaultObserved(t, fault, mode, prefix)
	if release != nil {
		release()
	}
	if mode == "timeout" {
		fault.unblock()
	}
	fault.set("healthy")
	knownPublicTransportAnswer(t, rig.deps.privacy, "after "+mode)
	if fault.database != nil {
		t.Run("same-session-recovery", func(t *testing.T) {
			for _, suffix := range []string{"-new", "-receiver"} {
				projects := []string{"INFRA", "PUBL"}
				if suffix == "-receiver" {
					projects = []string{"INFRA", "NEXT", "PUBL"}
				}
				sessionID := prefix + suffix
				token := surface.token(t, sessionID, projects...)
				var recorded bool
				testwait.Until(t, "the same receiving session's canonical use after recovery", func() (bool, bool) {
					response := surface.call(t, http.MethodPost, token, "/v1/interests/subscribe",
						consumerRegistration(sessionID, "epoch-1"))
					if response.Code != http.StatusOK {
						t.Errorf("recovery registration=%d %s, want 200", response.Code, response.Body.String())
						return false, true
					}
					err := fault.database.Pool.QueryRow(t.Context(), `select exists (
						select from agent_sessions where id = $1 and person = 'alice'
							and project_key is null and target_project_keys = $2::text[])`, sessionID, projects).Scan(&recorded)
					if err != nil {
						t.Fatal(err)
					}
					return recorded, recorded
				})
				if !recorded {
					t.Errorf("session %s never persisted alice and projects %v after recovery", sessionID, projects)
				}
			}
		})
	}
}

func TestSessionTransportUseFailureKeepsKnownPublicBehavior(t *testing.T) {
	t.Parallel()
	t.Run("mounted-canonical-use-failures", func(t *testing.T) {
		rig := newPrivateRig(t)
		backend, database := publicTransportBackend(t)
		fault := servePublicTransportFaults(t, rig, backend)
		fault.database = database
		setup := publicMountedSurface(rig)
		for _, mode := range []string{"failed", "timeout", "busy"} {
			t.Run(mode, func(t *testing.T) {
				exercisePublicTransportFault(t, rig, setup, setup, fault, mode, "mounted-"+mode)
				t.Run("public-recovery", func(t *testing.T) {
					fault.set("healthy")
					receiver, topic := exerciseKnownPublicTransport(t, rig, setup, setup, "recovery-"+mode, nil)
					publicDispatchDelivery(t, rig, receiver, topic, "recovery-"+mode)
				})
			})
		}
	})
	t.Run("private-project-report-failure", func(t *testing.T) {
		for _, mode := range []string{"failed", "timeout"} {
			t.Run(mode, func(t *testing.T) {
				rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
				backend, database := publicTransportBackend(t)
				if _, err := database.Pool.Exec(t.Context(), `
					insert into people(email, member_kind) values ('private-owner', 'full');
					insert into projects(key, name, default_assignee, visibility)
					values ('PRIV', 'Private report fixture', 'private-owner', 'private')`); err != nil {
					t.Fatal(err)
				}
				rig.makePrivate(t, "PRIV")
				fault := servePublicTransportFaults(t, rig, backend)
				rigPrivacyAnswer(t, rig, bus.PrivacyAnswerRestricted)
				exercisePrivateReportFailure(t, rig, database, fault, mode)
			})
		}
	})
	t.Run("an-open-answer-needs-no-Dispatch", func(t *testing.T) {
		rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
		access := bus.NewDispatchSessionAccess(rig.harness.client)
		rig.deps.sessionAccess, rig.deps.delivery.sessionAccess, rig.relays.cfg.sessionAccess = access, access, access
		rigPrivacyAnswer(t, rig, bus.PrivacyAnswerOpen)
		const holder, role = "open-without-dispatch", "open-without-dispatch-role"
		receiver := startSessionStandIn(t, rig.url, holder, answerDone)
		token := listenerCredentialToken(t, rig, holder, "alice", "INFRA", "PUBL")
		requireStatus(t, rig.subscribe(t, token, holder, infraEvent), http.StatusOK, "registration with no Dispatch")
		requireStatus(t, rig.claimAs(t, token, holder, role), http.StatusOK, "role claim with no Dispatch")
		direct := listenerTestEnvelope(contracts.LegacyAgentSubject(holder), "open-direct")
		direct.Source = "dispatch"
		if _, err := rig.harness.client.JS().Publish(direct.Topic, marshalListenerEnvelope(t, direct)); err != nil {
			t.Fatal(err)
		}
		if got := receiveFrames(t, receiver, 1)[0].item.EventID; got != direct.EventID {
			t.Fatalf("with no Dispatch the session received %s, want its own item %s", got, direct.EventID)
		}
		cfg := rig.harness.config
		cfg.sessionAccess, cfg.privacy = access, rig.deps.privacy
		cfg = wireTestRoleForwarder(t, cfg)
		routed := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "open-role")
		routed.Source = "dispatch"
		coreNATSDeliveryHandler(cfg)(&natsgo.Msg{Subject: routed.Topic, Data: marshalListenerEnvelope(t, routed)})
		cfg.roleForwards.settled(t)
		if got := receiveFrames(t, receiver, 1)[0].item.EventID; got != routed.EventID {
			t.Fatalf("with no Dispatch the role's holder received %s, want the role's item %s", got, routed.EventID)
		}
		assertNothingKept(t, rig.harness.client, role)
	})
	t.Run("restricted-answer-keeps-session-and-same-role-holder-until-Dispatch-returns", func(t *testing.T) {
		rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
		database := migratedDispatchDatabase(t)
		seedKnownPublicTransport(t, database)
		access := bus.NewDispatchSessionAccess(rig.harness.client)
		rig.deps.sessionAccess, rig.deps.delivery.sessionAccess, rig.relays.cfg.sessionAccess = access, access, access
		rigPrivacyAnswer(t, rig, bus.PrivacyAnswerRestricted)
		const holder, role = "public-responder-outage", "public-responder-outage-role"
		receiver := startSessionStandIn(t, rig.url, holder, answerDone)
		token := listenerCredentialToken(t, rig, holder, "alice", "INFRA", "PUBL")
		requireStatus(t, rig.subscribe(t, token, holder, infraEvent), http.StatusOK, "registration with no Dispatch")
		requireStatus(t, rig.claimAs(t, token, holder, role), http.StatusOK, "role claim with no Dispatch")
		before, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), holder)
		if err != nil || !found {
			t.Fatalf("read the registered holder: found=%t err=%v", found, err)
		}
		var issue string
		if err := database.Pool.QueryRow(t.Context(), `insert into issues(key, project_key, number, title, created_by, rank)
			values ('INFRA-1', 'INFRA', 1, 'Public recovery', '{"kind":"user","id":"alice"}', 'U') returning key`).Scan(&issue); err != nil {
			t.Fatal(err)
		}
		direct := listenerStoredMessage(t, database, contracts.LegacyAgentSubject(holder), "session:"+holder, &issue)
		if allowed, err := rig.deps.delivery.recipientAllows(testwait.Context(t), holder, direct); err == nil || allowed {
			t.Fatalf("missing authority answered allowed=%t err=%v, want unread and held", allowed, err)
		}
		if _, err := rig.harness.client.JS().Publish(direct.Topic, marshalListenerEnvelope(t, direct)); err != nil {
			t.Fatal(err)
		}
		cfg := rig.harness.config
		cfg.sessionAccess, cfg.privacy = access, rig.deps.privacy
		cfg = wireTestRoleForwarder(t, cfg)
		kept := listenerStoredMessage(t, database, contracts.RoleTopicPrefix+role, "role:"+role, &issue)
		coreNATSDeliveryHandler(cfg)(&natsgo.Msg{Subject: kept.Topic, Data: marshalListenerEnvelope(t, kept)})
		waitForKeptRoleMessage(t, rig.harness.client, role, kept.EventID)
		awaitKeptHandoversIdle(t, &cfg, role)
		sweepOnce(testwait.Context(t), cfg)
		marker, _ := rig.storeEvent(t, infraEvent)
		receiver.noneBefore(t, marker)

		serveListenerAccess(t, rig.url, database, withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope)
		sweepOnce(testwait.Context(t), cfg)
		want := map[string]bool{direct.EventID: true, kept.EventID: true}
		for range 2 {
			frame := receiveFrames(t, receiver, 1)[0]
			if !want[frame.item.EventID] || frame.seq == 0 {
				t.Fatalf("recovery delivered event=%s seq=%d, want each held durable item once; remaining=%v", frame.item.EventID, frame.seq, want)
			}
			delete(want, frame.item.EventID)
		}
		after, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), holder)
		if err != nil || !found || !before.SameReceivingRegistration(after) {
			t.Fatalf("recovery changed the receiving registration: found=%t err=%v", found, err)
		}
		claim, err := rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), role)
		if err != nil || claim.HolderSessionID != holder {
			t.Fatalf("recovery holder=%q err=%v, want unchanged %s", claim.HolderSessionID, err, holder)
		}
		marker, _ = rig.storeEvent(t, infraEvent)
		receiver.noneBefore(t, marker)
	})
}

func exercisePrivateReportFailure(t *testing.T, rig *privateRig, database *dispatchstore.Store, fault *publicTransportFault, mode string) {
	t.Helper()
	receiverID := "private-report-" + mode + "-new"
	fault.set(mode)
	gate := make(chan struct{})
	fault.release = gate
	fault.unblock = sync.OnceFunc(func() { close(gate) })
	fault.timedOut.Store(false)
	t.Cleanup(fault.unblock)
	receiver := startSessionStandIn(t, rig.url, receiverID, answerDone)
	token := listenerCredentialToken(t, rig, receiverID, "alice", "INFRA", "PRIV", "PUBL")
	response := rig.subscribe(t, token, receiverID, infraEvent)
	if response.Code != http.StatusOK {
		t.Errorf("private-deployment registration during %s=%d %s, want 200", mode, response.Code, response.Body.String())
	}
	if mode == "timeout" && fault.timedOut.Load() {
		t.Error("private-deployment registration waited for its use report to time out")
	}
	changed := listenerCredentialToken(t, rig, receiverID, "alice", "INFRA", "NEXT", "PRIV", "PUBL")
	response = rig.claimAs(t, changed, receiverID, "private-report-role")
	if response.Code != http.StatusOK {
		t.Errorf("private-deployment role claim during %s=%d %s, want 200", mode, response.Code, response.Body.String())
	}
	if mode == "timeout" && fault.timedOut.Load() {
		t.Error("private-deployment role claim waited for its use report to time out")
	}
	entry, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), receiverID)
	credential, known := entry.ReceivingCredential()
	if err != nil || !found || !known || credential == nil || credential.Person != "alice" || len(credential.Projects) != 4 {
		t.Errorf("receiving credential after failed report=%+v found=%t known=%t err=%v", credential, found, known, err)
	}
	useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
	request := httptest.NewRequest(http.MethodGet, "/v1/registry/"+receiverID+"?view="+listenerwire.SessionAccessView, nil)
	request = request.WithContext(withVerifiedPrincipal(request.Context(), rigDispatchPrincipal))
	response = httptest.NewRecorder()
	rig.mux.ServeHTTP(response, request)
	requireStatus(t, response, http.StatusOK, "Dispatch reading the receiving credential during a failed use report")
	var registration listenerwire.SessionAccessRegistration
	if err := json.Unmarshal(response.Body.Bytes(), &registration); err != nil {
		t.Fatal(err)
	}
	if registration.Credential == nil || !registration.Credential.Equal(*credential) || registration.Registration == "" {
		t.Fatalf("Dispatch read receiving registration=%+v, want failed report's current credential=%+v", registration, credential)
	}
	var publicIssue string
	if err := database.Pool.QueryRow(t.Context(), `insert into issues(key, project_key, number, title, created_by, rank)
		values ('INFRA-1', 'INFRA', 1, 'Permitted during report failure', '{"kind":"user","id":"alice"}', 'U') returning key`).Scan(&publicIssue); err != nil {
		t.Fatal(err)
	}
	permitted := listenerStoredMessage(t, database, infraEvent, "session:"+receiverID, &publicIssue)
	if _, err := rig.harness.client.JS().Publish(contracts.LegacyAgentSubject(receiverID), marshalListenerEnvelope(t, permitted)); err != nil {
		t.Fatal(err)
	}
	if got := receiveFrames(t, receiver, 1)[0].item.EventID; got != permitted.EventID {
		t.Fatalf("permitted delivery during failed report=%s, want %s", got, permitted.EventID)
	}
	var issue string
	if err := database.Pool.QueryRow(t.Context(), `insert into issues(key, project_key, number, title, created_by, rank)
		values ('PRIV-1', 'PRIV', 1, 'Private report control', '{"kind":"user","id":"alice"}', 'U') returning key`).Scan(&issue); err != nil {
		t.Fatal(err)
	}
	protected := listenerStoredMessage(t, database, privEvent, "session:"+receiverID, &issue)
	if allowed, err := rig.deps.delivery.recipientAllows(testwait.Context(t), receiverID, protected); err != nil || allowed {
		t.Errorf("private item's final authorization=%t err=%v, want denied under the stored receiving credential", allowed, err)
	}
	if _, err := rig.harness.client.JS().Publish(contracts.LegacyAgentSubject(receiverID), marshalListenerEnvelope(t, protected)); err != nil {
		t.Fatal(err)
	}
	marker := listenerTestEnvelope(contracts.LegacyAgentSubject(receiverID), "private-report-public-marker")
	if _, err := rig.harness.client.JS().Publish(marker.Topic, marshalListenerEnvelope(t, marker)); err != nil {
		t.Fatal(err)
	}
	if response.Code == http.StatusOK {
		receiver.noneBefore(t, marker)
	}
	if mode == "timeout" {
		testwait.Receive(t, "the private registration's failed timed-out report", fault.completed)
	}
	fault.unblock()
	fault.set("healthy")
	testwait.Until(t, "the same private-deployment holder's recovered canonical use", func() (bool, bool) {
		response := rig.subscribe(t, changed, receiverID, infraEvent)
		if response.Code != http.StatusOK {
			t.Errorf("private-deployment recovery=%d %s, want 200", response.Code, response.Body.String())
			return false, true
		}
		var recorded bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select from agent_sessions
			where id = $1 and person = 'alice' and target_project_keys = array['INFRA','NEXT','PRIV','PUBL'])`, receiverID).Scan(&recorded); err != nil {
			t.Fatal(err)
		}
		return recorded, recorded
	})
	if _, err := database.Pool.Exec(t.Context(), `insert into project_access(project_key, principal_kind, principal, added_by)
		values ('PRIV', 'person', 'alice', '{"kind":"user","id":"alice"}')`); err != nil {
		t.Fatal(err)
	}
	allowedToken := listenerCredentialToken(t, rig, receiverID, "alice", "INFRA", "NEXT", "PRIV", "PUBL")
	requireStatus(t, rig.subscribe(t, allowedToken, receiverID, infraEvent), http.StatusOK, "the same holder's authorized private recovery")
	testwait.Until(t, "the retained private frame to become readable by its authorized credential", func() (bool, bool) {
		allowed, err := rig.deps.delivery.recipientAllows(testwait.Context(t), receiverID, protected)
		return allowed, err == nil && allowed
	})
	if got := receiveFrames(t, receiver, 1)[0].item.EventID; got != protected.EventID {
		t.Errorf("authorized private recovery delivered %s, want retained %s", got, protected.EventID)
	}
}

func seedPrivateItems(t *testing.T) *dispatchstore.Store {
	t.Helper()
	database := seedListenerAccess(t)
	for _, statement := range []string{
		`update projects set visibility = 'private' where key = 'PRIV'`,
		`insert into project_access(project_key, principal_kind, principal, added_by) values ('PRIV', 'person', 'alice', '{"kind":"user","id":"alice"}')`,
		`insert into issues(key, project_key, number, title, created_by, rank) values ('INFRA-1', 'INFRA', 1, 'Readable issue', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into issues(key, project_key, number, title, created_by, rank) values ('PRIV-1', 'PRIV', 1, 'Private issue', '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	return database
}

func listenerStoredEvent(t *testing.T, database *dispatchstore.Store, issue, kind string, payload map[string]any) contracts.Envelope {
	t.Helper()
	return listenerStoredEventBy(t, database, model.Actor{Kind: "user", ID: "alice"}, issue, kind, payload)
}

func listenerStoredEventBy(t *testing.T, database *dispatchstore.Store, actor model.Actor, issue, kind string, payload map[string]any) contracts.Envelope {
	t.Helper()
	project, _, _ := strings.Cut(issue, "-")
	event := model.Event{IssueKey: &issue, Project: project, Type: kind, Notify: true, Actor: actor, Payload: payload}
	if err := database.Pool.QueryRow(t.Context(), `insert into events(issue_key, seq, type, actor, payload, notify)
		values ($1::text, (select coalesce(max(seq), 0) + 1 from events where issue_key = $1::text), $2::text, $3::jsonb, $4::jsonb, true)
		returning id, seq, created_at`, issue, kind, payloadJSON(t, actor), payloadJSON(t, payload)).Scan(&event.ID, &event.Seq, &event.CreatedAt); err != nil {
		t.Fatal(err)
	}
	item, _, err := outbox.Envelope(event, "")
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func publishItem(t *testing.T, rig *privateRig, subject string, item contracts.Envelope) uint64 {
	t.Helper()
	ack, err := rig.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatal(err)
	}
	return ack.Sequence
}

func referencesBoth() map[string]any {
	return map[string]any{"key": "INFRA-1", "references_changed": []map[string]string{{"kind": "issue", "id": "INFRA-1"}, {"kind": "issue", "id": "PRIV-1"}}}
}

func TestARefusedEventOfAFollowedTopicEndsAfterOneDelivery(t *testing.T) {
	t.Parallel()
	t.Run("a hidden event is handed over once and the next frame arrives", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
		database := seedPrivateItems(t)
		var asked atomic.Int32
		serveListenerAccess(t, rig.url, database, func(ctx context.Context, q dispatchstore.Queryer, actor model.Actor, item contracts.Envelope) (bool, error) {
			asked.Add(1)
			return withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope(ctx, q, actor, item)
		})
		useListenerAccess(t, rig, bus.PrivacyAnswerRestricted)
		subject := contracts.DispatchIssueSubject("INFRA", "INFRA-1", contracts.DispatchChildAdded)
		receiver := startSessionStandIn(t, rig.url, privIntruder, answerDone)
		token := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA")
		requireStatus(t, rig.subscribe(t, token, privIntruder, infraEvent, subject), http.StatusOK, "the receiving registration")

		hidden := listenerStoredEvent(t, database, "INFRA-1", contracts.DispatchChildAdded, map[string]any{contracts.DispatchChildKeyField: "PRIV-1"})
		publishItem(t, rig, subject, hidden)
		marker, markerSeq := rig.storeEvent(t, infraEvent)
		receiver.noneBefore(t, marker)
		requireRefusedFrames(t, rig, 1)
		requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeRefused): 1, refusalSeries(withheldRecipientRefused): 1})
		testwait.Until(t, "the consumer to have both messages acknowledged", func() (*natsgo.ConsumerInfo, bool) {
			info := consumerInfo(t, rig, privIntruder)
			return info, info.AckFloor.Stream >= markerSeq && info.NumAckPending == 0
		})
		if got := asked.Load(); got != 1 {
			t.Fatalf("Dispatch was asked about the hidden event %d times, want once", got)
		}
		visible := listenerStoredEvent(t, database, "INFRA-1", contracts.DispatchChildAdded, map[string]any{contracts.DispatchChildKeyField: "INFRA-1"})
		publishItem(t, rig, subject, visible)
		receiver.noneBefore(t, visible)
	})

	t.Run("with Dispatch away it comes again and arrives once Dispatch answers", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
		database := seedPrivateItems(t)
		useListenerAccess(t, rig, bus.PrivacyAnswerRestricted)
		subject := contracts.DispatchIssueSubject("INFRA", "INFRA-1", "issue.updated")
		receiver := startSessionStandIn(t, rig.url, privIntruder, answerDone)
		token := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA")
		requireStatus(t, rig.subscribe(t, token, privIntruder, infraEvent, subject), http.StatusOK, "the registration while Dispatch is away")

		item := listenerStoredEvent(t, database, "INFRA-1", "issue.updated", map[string]any{"key": "INFRA-1"})
		seq := publishItem(t, rig, subject, item)
		marker, _ := rig.storeEvent(t, infraEvent)
		receiver.noneBefore(t, marker)
		testwait.Until(t, "the consumer to be handed the waiting frame again", func() (*natsgo.ConsumerInfo, bool) {
			info := consumerInfo(t, rig, privIntruder)
			return info, info.AckFloor.Stream < seq && info.NumRedelivered > 0
		})
		requireRefusedFrames(t, rig, -1)

		serveListenerAccess(t, rig.url, database, withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope)
		receiver.noneBefore(t, item)
		requireRefusedFrames(t, rig, -1)
	})

	t.Run("a session whose credential is recorded later still gets its frame", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
		database := seedPrivateItems(t)
		canonicalListenerAccess(t, rig, database)
		subject := contracts.DispatchIssueSubject("PRIV", "PRIV-1", "issue.updated")
		receiver := startSessionStandIn(t, rig.url, privOwner, answerDone)
		token := listenerCredentialToken(t, rig, privOwner, "alice", "INFRA", "PRIV")
		requireStatus(t, rig.subscribe(t, token, privOwner, infraEvent, subject), http.StatusOK, "the receiving registration")
		entry, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), privOwner)
		if err != nil || !found {
			t.Fatalf("read the registration: found=%t err=%v", found, err)
		}
		entry.Receiving = nil
		record := rig.deps.sessions.SetStoredByWriterSeamForTest(privOwner, entry, true, nil)

		item := listenerStoredEvent(t, database, "PRIV-1", "issue.updated", map[string]any{"key": "PRIV-1"})
		publishItem(t, rig, subject, item)
		marker, _ := rig.storeEvent(t, infraEvent)
		receiver.noneBefore(t, marker)
		requireRefusedFrames(t, rig, -1)
		record()
		receiver.noneBefore(t, item)
	})
}

func TestAFrameHoldsNoMoreThanItsReceiverMayRead(t *testing.T) {
	t.Parallel()
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
	database := seedPrivateItems(t)
	canonicalListenerAccess(t, rig, database)
	subject := contracts.DispatchIssueSubject("INFRA", "INFRA-1", "issue.updated")
	receiver := func(sessionID, person string, projects ...string) *sessionStandIn {
		standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
		token := listenerCredentialToken(t, rig, sessionID, person, projects...)
		requireStatus(t, rig.subscribe(t, token, sessionID, subject), http.StatusOK, "the registration of "+sessionID)
		return standIn
	}
	inside, outside := receiver(privOwner, "alice", "INFRA", "PRIV"), receiver(privIntruder, "outside@example.com", "INFRA")
	const writer = "ses_infra_writer"
	if _, err := database.Pool.Exec(t.Context(), `insert into agent_sessions(id, person, project_key, placed_by_broker, target_project_keys)
		values ($1, 'alice', 'INFRA', true, array['INFRA'])`, writer); err != nil {
		t.Fatal(err)
	}
	item := listenerStoredEventBy(t, database, model.Actor{Kind: "session", ID: writer, Project: new("INFRA")}, "INFRA-1", "issue.updated", referencesBoth())
	if item.SourceSession != writer {
		t.Fatalf("control: the envelope names %q as its writer, want %s", item.SourceSession, writer)
	}
	stored := marshalListenerEnvelope(t, item)
	publishItem(t, rig, subject, item)

	if whole := inside.noneBefore(t, item); !bytes.Equal(whole.msg.Data, stored) {
		t.Errorf("the inside receiver's frame = %s, want the stored bytes %s", whole.msg.Data, stored)
	}
	projected := outside.noneBefore(t, item).msg.Data
	if bytes.Contains(projected, []byte("PRIV-1")) || !bytes.Contains(projected, []byte(`{\"id\":\"INFRA-1\",\"kind\":\"issue\"}`)) {
		t.Errorf("the outside receiver's frame = %s, want the reference to INFRA-1 alone", projected)
	}
	if restored, err := replaceFrameField(projected, "payload", item.Payload); err != nil || !bytes.Equal(restored, stored) {
		t.Errorf("the outside receiver's frame differs beside its payload (%v): %s, want %s", err, restored, stored)
	}
}

// TestALimitedMembersFrameLeavesOutAParentOfAProjectTheyMayNotSee: no project is private, and one person is held to INFRA.
func TestALimitedMembersFrameLeavesOutAParentOfAProjectTheyMayNotSee(t *testing.T) {
	t.Parallel()
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
	database := seedListenerAccess(t)
	for _, statement := range []string{
		`insert into issues(key, project_key, number, title, created_by, rank) values ('PRIV-1', 'PRIV', 1, 'The parent', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into issues(key, project_key, number, title, created_by, rank, parent_key) values ('INFRA-1', 'INFRA', 1, 'The child', '{"kind":"user","id":"alice"}', 'U', 'PRIV-1')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	if restricted, err := privacyanswer.Required(t.Context(), database.Pool); err != nil || !restricted {
		t.Fatalf("with one limited member and no private project the stored answer is restricted=%t (%v), want true", restricted, err)
	}
	canonicalListenerAccess(t, rig, database)
	subject := contracts.DispatchIssueSubject("INFRA", "INFRA-1", "issue.updated")
	receivers := map[string]*sessionStandIn{}
	for sessionID, person := range map[string]string{privOwner: "alice", privIntruder: "outside@example.com"} {
		receivers[sessionID] = startSessionStandIn(t, rig.url, sessionID, answerDone)
		token := listenerCredentialToken(t, rig, sessionID, person, "INFRA")
		requireStatus(t, rig.subscribe(t, token, sessionID, subject), http.StatusOK, "the registration of "+sessionID)
	}
	item := listenerStoredEvent(t, database, "INFRA-1", "issue.updated",
		map[string]any{"key": "INFRA-1", "title": "The child", "parent": "PRIV-1", "ancestors": []string{"PRIV-1"}})
	stored := marshalListenerEnvelope(t, item)
	publishItem(t, rig, subject, item)

	if whole := receivers[privOwner].noneBefore(t, item).msg.Data; !bytes.Equal(whole, stored) {
		t.Errorf("the full member's frame = %s, want the stored bytes %s", whole, stored)
	}
	limited := receivers[privIntruder].noneBefore(t, item).msg.Data
	if bytes.Contains(limited, []byte("PRIV")) || !bytes.Contains(limited, []byte(`\"title\":\"The child\"`)) {
		t.Errorf("the limited member's frame = %s, want the issue without its parent", limited)
	}
}

// Dispatch judges a frame when the listener takes it and again before it goes out, so each of the two reads fails once.
func TestAFrameWhoseReceiverCannotBeReadOnceArrivesWhole(t *testing.T) {
	t.Parallel()
	for failed, name := range map[int32]string{1: "as the listener takes it", 2: "before it goes out"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
			database := seedPrivateItems(t)
			var judged atomic.Int32
			serveListenerAccess(t, rig.url, database, func(ctx context.Context, q dispatchstore.Queryer, actor model.Actor, item contracts.Envelope) (bool, error) {
				attempt := judged.Add(1)
				if attempt == failed+1 {
					if _, err := database.Pool.Exec(ctx, `alter table people_away rename to people`); err != nil {
						return false, err
					}
				}
				allowed, err := withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope(ctx, q, actor, item)
				if err != nil || !allowed || attempt != failed {
					return allowed, err
				}
				// The item is allowed, and the read of its receiver that comes next finds no table.
				_, err = database.Pool.Exec(ctx, `alter table people rename to people_away`)
				return err == nil, err
			})
			useListenerAccess(t, rig, bus.PrivacyAnswerRestricted)
			subject := contracts.DispatchIssueSubject("INFRA", "INFRA-1", "issue.updated")
			receiver := startSessionStandIn(t, rig.url, privOwner, answerDone)
			token := listenerCredentialToken(t, rig, privOwner, "alice", "INFRA", "PRIV")
			requireStatus(t, rig.subscribe(t, token, privOwner, subject), http.StatusOK, "the receiving registration")
			awaitReceivingReports(t, rig)

			item := listenerStoredEvent(t, database, "INFRA-1", "issue.updated", referencesBoth())
			publishItem(t, rig, subject, item)
			if got, want := receiver.noneBefore(t, item).msg.Data, marshalListenerEnvelope(t, item); !bytes.Equal(got, want) {
				t.Errorf("the frame after a failed read of its receiver = %s, want the stored bytes %s", got, want)
			}
			if got := judged.Load(); got <= failed {
				t.Errorf("Dispatch judged the frame %d times, want it judged again after the failed read", got)
			}
		})
	}
}

func TestAFrameLosesTheInReplyToThatItsReceiverMayNotRead(t *testing.T) {
	t.Parallel()
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
	listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true, OmitInReplyTo: request.Item != nil && request.Session == privIntruder}, nil
	})
	receiver := func(sessionID, person string, projects ...string) *sessionStandIn {
		standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
		token := listenerCredentialToken(t, rig, sessionID, person, projects...)
		requireStatus(t, rig.subscribe(t, token, sessionID, infraEvent), http.StatusOK, "the registration of "+sessionID)
		return standIn
	}
	inside, outside := receiver(privOwner, "alice", "INFRA", "PRIV"), receiver(privIntruder, "outside@example.com", "INFRA")
	item := listenerTestEnvelope(infraEvent, "a-reply-to-a-hidden-message")
	item.Source, item.InReplyTo = "dispatch", "the-hidden-message"
	publishItem(t, rig, infraEvent, item)

	if got, want := inside.noneBefore(t, item).msg.Data, marshalListenerEnvelope(t, item); !bytes.Equal(got, want) {
		t.Errorf("the frame that Dispatch says nothing about = %s, want the stored bytes %s", got, want)
	}
	unnamed := item
	unnamed.InReplyTo = ""
	if got, want := outside.noneBefore(t, item).msg.Data, marshalListenerEnvelope(t, unnamed); !bytes.Equal(got, want) {
		t.Errorf("the frame of a receiver who may not read the parent = %s, want %s", got, want)
	}
}

func TestAFrameFieldLeavesFromEveryPlace(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, frame, want string }{
		{"first", `{"in_reply_to":"a" , "topic":"t"}`, `{ "topic":"t"}`},
		{"between others", `{"topic":"t", "in_reply_to":"a","role":"r"}`, `{"topic":"t","role":"r"}`},
		{"last", `{"topic":"t","in_reply_to":"a"}`, `{"topic":"t"}`},
		{"alone", `{"in_reply_to":"a"}`, `{}`},
		{"absent", `{"topic":"t"}`, `{"topic":"t"}`},
		{"only inside another field", `{"payload":{"in_reply_to":"a"}}`, `{"payload":{"in_reply_to":"a"}}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got, err := removeFrameField([]byte(row.frame), "in_reply_to"); err != nil || string(got) != row.want {
				t.Errorf("%s without its in_reply_to = %s, %v; want %s", row.frame, got, err, row.want)
			}
		})
	}
	if got, err := removeFrameField([]byte(`{"in_reply_to":"a","In_Reply_To":"b"}`), "in_reply_to"); err == nil {
		t.Errorf("a frame that names in_reply_to twice loses one of them: %s", got)
	}
}

// citingRig is a listener and a Dispatch with an issue of INFRA, and a project PRIV that is private where the test asks.
type citingRig struct {
	*privateRig
	database *dispatchstore.Store
	issue    string
	post     func(path string, body map[string]any) *httptest.ResponseRecorder
	publish  func()
}

func newCitingRig(t *testing.T, private bool) *citingRig {
	t.Helper()
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
	database := migratedDispatchDatabase(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into people(email, member_kind) values ('outside@example.com', 'full')`); err != nil {
		t.Fatal(err)
	}
	dispatch, broker, background := dispatchMux(t, database, "", nil, nil, nil)
	post := func(path string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		dispatch.ServeHTTP(response, dispatchRequest(t, http.MethodPost, path, body, rigUserHeader, rigHuman))
		requireStatus(t, response, http.StatusCreated, path)
		return response
	}
	for _, project := range []string{"INFRA", "PRIV"} {
		post("/api/v1/projects", map[string]any{"key": project, "name": "Project " + strings.ToLower(project)})
	}
	issue := decodeRigBody[struct{ Key string }](t, post("/api/v1/issues", map[string]any{"project": "INFRA", "title": "Readable issue", "force": true})).Key
	answer := bus.PrivacyAnswerOpen
	if private {
		if result, err := database.Pool.Exec(t.Context(), `update projects set owner = $1, visibility = 'private' where key = 'PRIV'`, rigHuman); err != nil || result.RowsAffected() != 1 {
			t.Fatalf("make PRIV private: %v (%v)", result, err)
		}
		rig.makePrivate(t, "PRIV")
		answer = bus.PrivacyAnswerRestricted
	}
	serveListenerAccess(t, rig.url, database, withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope)
	useListenerAccess(t, rig, answer)
	return &citingRig{privateRig: rig, database: database, issue: issue, post: post, publish: func() {
		runOutboxThrough(t, rig.harness, database, broker, rig.harness.client, background.RelayIntent)
	}}
}

func (rig *citingRig) follow(t *testing.T, sessionID, person string, projects ...string) *sessionStandIn {
	t.Helper()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	token := listenerCredentialToken(t, rig.privateRig, sessionID, person, projects...)
	requireStatus(t, rig.subscribe(t, token, sessionID, contracts.DispatchIssueSubject("INFRA", rig.issue, "comment.created")), http.StatusOK, "the registration of "+sessionID)
	return standIn
}

// TestAFrameSaysThatAKindWasCutAndHoldsNoCount: a comment names more public issues than an event lists. Each session is told
// so, as on a deployment where nothing is private, and no frame holds the counts that decide it.
func TestAFrameSaysThatAKindWasCutAndHoldsNoCount(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{false, true} {
		t.Run(fmt.Sprintf("with a private project: %t", private), func(t *testing.T) {
			t.Parallel()
			rig := newCitingRig(t, private)
			const named = contracts.CountedReferenceLimit + 1
			if _, err := rig.database.Pool.Exec(t.Context(), `insert into issues (key, project_key, number, title, created_by, rank)
				select 'INFRA-' || n, 'INFRA', n, 'Survey ' || n, '{"kind":"user","id":"alice"}', 'U' || n from generate_series(1001, 1000 + $1::int) n`, named); err != nil {
				t.Fatal(err)
			}
			keys := make([]string, named)
			for index := range keys {
				keys[index] = fmt.Sprintf("INFRA-%d", 1001+index)
			}
			readers := map[string]*sessionStandIn{
				"a session that sees everything":  rig.follow(t, privOwner, rigHuman, "INFRA", "PRIV"),
				"a full member's session outside": rig.follow(t, privIntruder, "outside@example.com", "INFRA"),
			}
			rig.publish()
			rig.post("/api/v1/issues/"+rig.issue+"/comments", map[string]any{"body": "Read " + strings.Join(keys, " and ") + "."})
			for name, reader := range readers {
				frame := receiveFrames(t, reader, 1)[0]
				var event struct {
					Payload map[string]json.RawMessage `json:"payload"`
				}
				if err := json.Unmarshal([]byte(frame.item.Payload), &event); err != nil {
					t.Fatal(err)
				}
				if kinds := string(event.Payload["references_changed_truncated_kinds"]); kinds != `["issue"]` {
					t.Errorf("%s is told of the cut kinds %s, want the issues", name, kinds)
				}
				if bytes.Contains(frame.msg.Data, []byte(contracts.ReferenceCountsField)) {
					t.Errorf("the frame of %s holds the counts: %s", name, event.Payload[contracts.ReferenceCountsField])
				}
			}
		})
	}
}

func TestAReferenceToAHiddenItemLeavesNoKeyInTheFrame(t *testing.T) {
	t.Parallel()
	type reference struct {
		Kind    string `json:"kind"`
		ID      string `json:"id"`
		Project string `json:"project"`
	}
	cite := func(t *testing.T, private bool) (ask string, inside, outside relayedFrame) {
		t.Helper()
		rig := newCitingRig(t, private)
		document := decodeRigBody[struct{ Artifact struct{ ID, Slug string } }](t, rig.post("/api/v1/projects/PRIV/artifacts", map[string]any{
			"name": "Design notes", "content": "# Design notes\n",
		})).Artifact
		ask = decodeRigBody[struct{ ID string }](t, rig.post("/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
			"question": "Which way?", "anchor": map[string]string{"artifact": document.Slug, "quote": "Design notes"},
		})).ID
		sees, seesNot := rig.follow(t, privOwner, rigHuman, "INFRA", "PRIV"), rig.follow(t, privIntruder, "outside@example.com", "INFRA")
		rig.publish()
		// A full id finds its question under any issue's address, so the words of the comment do not hold the hidden key.
		rig.post("/api/v1/issues/"+rig.issue+"/comments", map[string]any{"body": "Waits on dispatch://" + rig.issue + "/ask/" + ask + "."})
		return ask, receiveFrames(t, sees, 1)[0], receiveFrames(t, seesNot, 1)[0]
	}
	references := func(t *testing.T, frame relayedFrame) []reference {
		t.Helper()
		var event struct {
			Payload struct {
				References []reference `json:"references_changed"`
			} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(frame.item.Payload), &event); err != nil {
			t.Fatalf("decode the frame's event: %v", err)
		}
		return event.Payload.References
	}

	t.Run("while its project is private", func(t *testing.T) {
		t.Parallel()
		ask, inside, outside := cite(t, true)
		if !slices.ContainsFunc(references(t, inside), func(named reference) bool { return named.Kind == "ask" && named.ID == ask }) {
			t.Errorf("the frame of a session that sees the question = %s, want its entry", inside.msg.Data)
		}
		if named := references(t, outside); len(named) != 0 {
			t.Errorf("the frame of a session outside holds the entries %+v, want none", named)
		}
		if bytes.Contains(outside.msg.Data, []byte("PRIV")) {
			t.Errorf("the frame of a session outside names the hidden project: %s", outside.msg.Data)
		}
	})
	t.Run("while everything is public", func(t *testing.T) {
		t.Parallel()
		ask, inside, outside := cite(t, false)
		for _, frame := range []relayedFrame{inside, outside} {
			if !slices.Contains(references(t, frame), reference{Kind: "ask", ID: ask, Project: "PRIV"}) {
				t.Errorf("a public frame = %s, want the question's entry with its project", frame.msg.Data)
			}
		}
	})
}

func TestAProjectedSummaryKeepsItsDocumentsName(t *testing.T) {
	t.Parallel()
	artifact := "6f1c1b5e-0000-4000-8000-000000010021"
	event := model.Event{ID: 7, ArtifactID: &artifact, Project: "INFRA", Type: "thread.follower_added", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: map[string]any{"session_id": "ses_of_the_private_project"}}
	item, _, err := outbox.Envelope(event, "spec")
	if err != nil {
		t.Fatal(err)
	}
	projected := event
	projected.Payload = json.RawMessage(`{}`)
	if got, err := outbox.ProjectedSummary(item, event, projected); err != nil || got != "INFRA/spec thread follower_added" {
		t.Errorf("the projected summary = %q, %v; want the document's name without the session", got, err)
	}
	if got, err := outbox.ProjectedSummary(item, event, event); err != nil || got != "" {
		t.Errorf("an unchanged event's summary = %q, %v; want none", got, err)
	}
}

func TestEveryUndecidedRecipientAnswerGivesItsFrameBack(t *testing.T) {
	t.Parallel()
	const role = "judged-role"
	type rigState struct {
		rig    *privateRig
		answer *privacyAnswer
		entry  session.SessionEntry
	}
	stored := func(change func(*session.SessionEntry), found bool, err error) func(rigState) {
		return func(state rigState) {
			entry := state.entry
			if change != nil {
				change(&entry)
			}
			state.rig.deps.sessions.SetStoredByWriterSeamForTest(privOwner, entry, found, err)
		}
	}
	answered := func(value string) func(rigState) {
		return func(state rigState) {
			started, wall := state.answer.times()
			state.answer.view.Store(&privacySnapshot{value: value, started: started, wall: wall})
		}
	}
	unread := errors.New("the session store cannot answer")
	replaced := func(entry *session.SessionEntry) { entry.AdmissionToken = id.New() }
	allows := bus.DispatchSessionAccessAnswer{Allowed: true, Payload: `{}`, PayloadSummary: "projected"}
	partHidden := bus.DispatchSessionAccessAnswer{PartHidden: true}
	for _, row := range []struct {
		name           string
		answer         bus.DispatchSessionAccessAnswer
		err            error
		before, during func(rigState)
		away, own      bool
		form           bool
		holder         string
		outcome        recipientOutcome
		action         frameAction
	}{
		{name: "a refused event of a followed topic (control)", outcome: recipientRefused, action: frameDrop},
		{name: "a refused item on the session's own subject", own: true, outcome: recipientRefused, action: frameGiveBack},
		{name: "a refused item on the session's own Dispatch form", form: true, outcome: recipientRefused, action: frameGiveBack},
		{name: "a refused copy of a role that the session holds", own: true, holder: privOwner, outcome: recipientRefused, action: frameGiveBack},
		{name: "an allowed item (control)", answer: allows, outcome: recipientAllowed, action: framePass},
		{name: "Dispatch fails", answer: allows, err: errors.New("the database is unavailable"), action: frameGiveBack},
		{name: "nothing answers", away: true, action: frameGiveBack},
		{name: "the privacy answer is unknown", answer: allows, before: func(state rigState) { state.answer.view.Store(nil) }, action: frameGiveBack},
		{name: "the registration cannot be read", answer: allows, before: stored(nil, false, unread), action: frameGiveBack},
		{name: "no registration is stored", answer: allows, before: stored(nil, false, nil), action: frameGiveBack},
		{name: "a refusal without a recorded credential", before: stored(func(entry *session.SessionEntry) { entry.Receiving = nil }, true, nil), action: frameGiveBack},
		{name: "a refusal whose registration cannot be read again", during: stored(nil, false, unread), action: frameGiveBack},
		{name: "a refusal whose registration ended", during: stored(nil, false, nil), action: frameGiveBack},
		{name: "a refusal of an earlier registration", during: stored(replaced, true, nil), action: frameGiveBack},
		{name: "an allowed item of an earlier registration", answer: allows, during: stored(replaced, true, nil), action: frameGiveBack},
		{name: "a refusal once the privacy answer opened", during: answered(bus.PrivacyAnswerOpen), action: frameGiveBack},
		{name: "an allowed item once the privacy answer is unknown", answer: allows, during: func(state rigState) { state.answer.view.Store(nil) }, action: frameGiveBack},
		{name: "a refusal of a role that another session holds", holder: privIntruder, action: frameGiveBack},
		{name: "an allowed item of a role that another session holds", answer: allows, holder: privIntruder, action: frameGiveBack},
		{name: "an item with a hidden part on the session's own subject", answer: partHidden, own: true, outcome: recipientPartHidden, action: frameDrop},
		{name: "an item with a hidden part for an earlier registration", answer: partHidden, during: stored(replaced, true, nil), action: frameGiveBack},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			state := rigState{rig: newPrivateRig(t)}
			var during atomic.Pointer[func()]
			listenerAccessService(t, state.rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				if request.Item == nil {
					return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
				}
				if change := during.Load(); change != nil {
					(*change)()
				}
				return row.answer, row.err
			})
			state.answer = listenerPrivacyAnswer(t, state.rig.harness.client, bus.PrivacyAnswerRestricted)
			attachPrivacyAnswer(state.rig, state.answer)
			token := listenerCredentialToken(t, state.rig, privOwner, "alice", "INFRA", "PRIV")
			requireStatus(t, state.rig.subscribe(t, token, privOwner), http.StatusOK, "the receiving registration")
			awaitReceivingReports(t, state.rig)
			item := listenerTestEnvelope(infraEvent, "undecided")
			item.Source, item.Payload = "dispatch", `{"key":"INFRA-1"}`
			if row.holder != "" {
				claimer := token
				if row.holder != privOwner {
					claimer = listenerCredentialToken(t, state.rig, row.holder, "outside@example.com", "INFRA")
					requireStatus(t, state.rig.subscribe(t, claimer, row.holder), http.StatusOK, "the role holder's registration")
				}
				requireStatus(t, state.rig.claimAs(t, claimer, row.holder, role), http.StatusOK, "the role claim of "+row.holder)
				awaitReceivingReports(t, state.rig)
				item.Topic = contracts.RoleTopicPrefix + role
			}
			entry, found, err := state.rig.deps.sessions.StoredByWriter(testwait.Context(t), privOwner)
			if err != nil || !found {
				t.Fatalf("read the registration: found=%t err=%v", found, err)
			}
			state.entry = entry
			if row.during != nil {
				change := func() { row.during(state) }
				during.Store(&change)
			}
			cfg := *state.rig.deps.delivery
			if row.away {
				_, elsewhere := testnats.Start(t)
				cfg.sessionAccess = bus.NewDispatchSessionAccess(setupPublishTestClientOn(t, elsewhere))
			}
			relays := &sessionRelays{cfg: cfg, sessions: cfg.sessions, logger: cfg.logger}
			arrange := func() {
				state.rig.deps.sessions.SetStoredByWriterSeamForTest(privOwner, session.SessionEntry{}, false, nil)()
				answered(bus.PrivacyAnswerRestricted)(state)
				if row.before != nil {
					row.before(state)
				}
			}
			arrange()
			if recipient, err := cfg.judgeRecipient(testwait.Context(t), privOwner, item); recipient.outcome != row.outcome {
				t.Errorf("the recipient's outcome = %d (%v), want %d", recipient.outcome, err, row.outcome)
			}
			arrange()
			message := bus.SessionMessage{Subject: infraEvent, Data: marshalListenerEnvelope(t, item)}
			if row.own {
				message.Subject = contracts.LegacyAgentSubject(privOwner)
			}
			if row.form {
				message.Subject = "notifications.dispatch.agent.INFRA." + privOwner
			}
			verdict := relays.recipientWithholds(testwait.Context(t), privOwner, message)
			if verdict.action != row.action {
				t.Fatalf("the frame's verdict = %d (%q), want %d", verdict.action, verdict.reason, row.action)
			}
			if row.action == framePass {
				var passed contracts.Envelope
				if err := json.Unmarshal(verdict.data(message.Data), &passed); err != nil || passed.Payload != row.answer.Payload || passed.PayloadSummary != row.answer.PayloadSummary {
					t.Errorf("the frame holds the payload %q and the summary %q (%v), want Dispatch's answer", passed.Payload, passed.PayloadSummary, err)
				}
			}
		})
	}
}

// The connection that sends frames is lost while Dispatch allows one, and the session loses the item meanwhile.
func TestAFrameThatALostConnectionHeldBackIsJudgedAgain(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	rig := newPrivateRigWith(t, privateRigOptions{url: url, deliveryURL: hold.URL()})
	const withdrawn = "an-item-that-the-session-loses"
	sending := rig.deps.consumers.consumers
	var judged atomic.Int32
	cut := make(chan struct{})
	listenerAccessService(t, rig, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		allowed := bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}
		if request.Item == nil || request.Item.DedupeKey != withdrawn {
			return allowed, nil
		}
		// The first question is the relay's when it takes the message, and the second the one before it sends.
		switch judged.Add(1) {
		case 1:
			return allowed, nil
		case 2:
			hold.Cut()
			for sending.Connected() && ctx.Err() == nil {
				time.Sleep(time.Millisecond)
			}
			close(cut)
			return allowed, nil
		}
		return bus.DispatchSessionAccessAnswer{Settled: true}, nil
	})
	receiver := startSessionStandIn(t, url, privOwner, answerDone)
	token := listenerCredentialToken(t, rig, privOwner, "alice", "INFRA", "PRIV")
	requireStatus(t, rig.subscribe(t, token, privOwner, infraEvent), http.StatusOK, "the receiving registration")
	awaitReceivingReports(t, rig)
	publish := func(key string) contracts.Envelope {
		item := listenerTestEnvelope(infraEvent, key)
		item.Source, item.Payload = "dispatch", `{"key":"INFRA-1"}`
		publishItem(t, rig, infraEvent, item)
		return item
	}
	publish(withdrawn)
	testwait.Receive(t, "the connection to be cut while Dispatch allows the frame", cut)
	hold.Restore()
	receiver.noneBefore(t, publish("a-later-item"))
	if got := judged.Load(); got < 3 {
		t.Errorf("Dispatch judged the frame %d times, want once more after the connection was lost", got)
	}
}

func TestAnAllPublicFrameKeepsItsBytesAndAsksDispatchNothing(t *testing.T) {
	t.Parallel()
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
	database := migratedDispatchDatabase(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into projects(key, name, default_assignee) values ('INFRA', 'Infra', 'alice'), ('PRIV', 'Public too', 'alice');
		insert into issues(key, project_key, number, title, created_by, rank) values ('INFRA-1', 'INFRA', 1, 'Public issue', '{"kind":"user","id":"alice"}', 'U')`); err != nil {
		t.Fatal(err)
	}
	var asked atomic.Int32
	serveListenerAccess(t, rig.url, database, func(ctx context.Context, q dispatchstore.Queryer, actor model.Actor, item contracts.Envelope) (bool, error) {
		asked.Add(1)
		return withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope(ctx, q, actor, item)
	})
	useListenerAccess(t, rig, bus.PrivacyAnswerOpen)
	subject := contracts.DispatchIssueSubject("INFRA", "INFRA-1", "issue.updated")
	receiver := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	token := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA")
	requireStatus(t, rig.subscribe(t, token, privIntruder, subject), http.StatusOK, "the public registration")
	item := listenerStoredEvent(t, database, "INFRA-1", "issue.updated", referencesBoth())
	publishItem(t, rig, subject, item)
	if frame, stored := receiver.noneBefore(t, item), marshalListenerEnvelope(t, item); !bytes.Equal(frame.msg.Data, stored) {
		t.Errorf("the public frame = %s, want the stored bytes %s", frame.msg.Data, stored)
	}
	if got := asked.Load(); got != 0 {
		t.Errorf("Dispatch was asked about a public item %d times, want never", got)
	}
}

func TestTheBuildAnnouncementArrivesWhileSomethingIsPrivate(t *testing.T) {
	t.Parallel()
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
	useListenerAccess(t, rig, bus.PrivacyAnswerRestricted)
	receiver := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	token := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA")
	requireStatus(t, rig.subscribe(t, token, privIntruder, startup.Subject), http.StatusOK, "the registration for the announcement")
	item, err := startup.Envelope("abc1234", 1, time.Now(), startup.BuildLists{})
	if err != nil {
		t.Fatal(err)
	}
	publishItem(t, rig, startup.Subject, item)
	receiver.noneBefore(t, item)
}

func TestSessionAccessAnswersReadBetweenBuildsWithAndWithoutAPayload(t *testing.T) {
	t.Parallel()
	type earlierAnswer struct {
		Allowed bool   `json:"allowed"`
		Settled bool   `json:"settled"`
		Error   string `json:"error,omitempty"`
	}
	var earlier earlierAnswer
	projected := payloadJSON(t, bus.DispatchSessionAccessAnswer{Allowed: true, Payload: `{"type":"issue.updated"}`, PayloadSummary: "INFRA-1 issue updated", OmitInReplyTo: true})
	if err := json.Unmarshal([]byte(projected), &earlier); err != nil || earlier != (earlierAnswer{Allowed: true}) {
		t.Errorf("an earlier listener reads %s as %+v, %v; want it allowed", projected, earlier, err)
	}
	unchanged := payloadJSON(t, earlierAnswer{Allowed: true})
	if got := payloadJSON(t, bus.DispatchSessionAccessAnswer{Allowed: true}); got != unchanged {
		t.Errorf("an answer that changes nothing = %s, want the earlier build's %s", got, unchanged)
	}
	partHidden := payloadJSON(t, bus.DispatchSessionAccessAnswer{PartHidden: true})
	if err := json.Unmarshal([]byte(partHidden), &earlier); err != nil || earlier != (earlierAnswer{}) {
		t.Errorf("an earlier listener reads %s as %+v, %v; want it refused", partHidden, earlier, err)
	}
	for name, answer := range map[string]string{
		"an earlier Dispatch": unchanged,
		"a later Dispatch":    `{"allowed":true,"settled":false,"a_later_field":{"holds":1}}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, uri := testnats.Start(t)
			client := setupPublishTestClientOn(t, uri)
			service, err := client.Connection().Subscribe(bus.DispatchSessionAccessSubject, func(message *natsgo.Msg) { _ = message.Respond([]byte(answer)) })
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = service.Unsubscribe() })
			got, err := bus.NewDispatchSessionAccess(client).Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: "receiving", Item: &contracts.Envelope{Source: "dispatch"}})
			if err != nil || got != (bus.DispatchSessionAccessAnswer{Allowed: true}) {
				t.Errorf("the listener reads %s as %+v, %v; want it allowed with no payload", answer, got, err)
			}
		})
	}
}

// newEdgeAccessRig is an edge listener of the projects INFRA and PRIV that asks Dispatch at its own address while
// something is private. Its met holds the delivery series, and its edgeRig's met the edge's own.
func newEdgeAccessRig(t *testing.T) *privateRig {
	t.Helper()
	met := metrics.New()
	edge := newEdgeRigServing(t, []string{"INFRA", "PRIV"}, func(relays *sessionRelays) {
		relays.nakDelay = time.Millisecond
		outcomes := newDeliveryOutcomes(met)
		relays.delivery.outcomes = outcomes
		outcomes.follow(relays)
	})
	access := bus.NewEdgeDispatchSessionAccess(edge.harness.client, "test-machine")
	edge.deps.sessionAccess, edge.deps.delivery.sessionAccess, edge.relays.cfg.sessionAccess = access, access, access
	answer := listenerPrivacyAnswer(t, edge.harness.client, bus.PrivacyAnswerRestricted)
	pollPrivacyAnswer(t, answer)
	edge.deps.privacy, edge.deps.delivery.privacy, edge.relays.cfg.privacy = answer, answer, answer
	return &privateRig{edgeRig: edge, met: met}
}

func TestAnEdgeSessionGetsAnEventWhoseHiddenPartsItsListenerTakesAway(t *testing.T) {
	t.Parallel()
	rig := newEdgeAccessRig(t)
	database := seedPrivateItems(t)
	const pullRequest = "acme/private#7"
	var judged atomic.Int32
	serveListenerAccess(t, rig.url, database, func(ctx context.Context, q dispatchstore.Queryer, actor model.Actor, item contracts.Envelope) (bool, error) {
		if strings.Contains(item.Payload, pullRequest) {
			judged.Add(1)
		}
		return withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope(ctx, q, actor, item)
	})
	receiver := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	token := rig.personToken(privIntruder, "INFRA", "PRIV")
	requireStatus(t, rig.subscribe(t, token, privIntruder, contracts.DispatchIssueSubject("INFRA", "INFRA-1", ">")), http.StatusOK, "the edge session's registration")
	publish := func(kind string, payload map[string]any) contracts.Envelope {
		t.Helper()
		subject := contracts.DispatchIssueSubject("INFRA", "INFRA-1", kind)
		item := listenerStoredEvent(t, database, "INFRA-1", kind, payload)
		item.Topic = subject
		publishItem(t, rig, subject, item)
		return item
	}

	for _, event := range []struct {
		name, kind string
		payload    map[string]any
		hidden     []string
		shown      string
	}{
		{"a hidden follower and the hidden writer who added it", "ask.follower_added", map[string]any{
			"session_id": "ses_hidden_follower", "by": map[string]string{"kind": "session", "id": "legion-daemon-OTHER", "project": "OTHER"},
		}, []string{"ses_hidden_follower", "OTHER"}, "INFRA-1"},
		{"a delivery to a hidden session", "comment.created", map[string]any{
			"id": "00000000-0000-4000-8000-000000010021", "body": "Read this", "deliveries": []map[string]any{{
				"comment_id": "00000000-0000-4000-8000-000000010021", "target": "role:reviewer", "attempt": 1, "delivery": "steer",
				"session_id": "ses_hidden_recipient", "envelope_id": "evt_hidden_recipient", "duplicate": false, "state": "failed",
				"error": "ses_hidden_recipient did not answer", "resolve_error": nil, "reply_id": nil, "created_at": "2026-12-27T00:00:00Z",
			}},
		}, []string{"hidden_recipient"}, "Read this"},
		{"a reference to an issue of a project the edge does not serve", "issue.updated", map[string]any{
			"key": "INFRA-1", "references_changed": []map[string]string{{"kind": "issue", "id": "OTHER-1"}},
		}, []string{"OTHER"}, "INFRA-1"},
		{"a person's reply to a message that its receiver may not read", "message.created", map[string]any{
			"id": "00000000-0000-4000-8000-000000010022", "body": "Then ship it", "in_reply_to": "00000000-0000-4000-8000-00000000dead",
			"reply_body": "the hidden question",
		}, []string{"00000000dead", "the hidden question"}, "Then ship it"},
	} {
		item := publish(event.kind, event.payload)
		frame := receiver.noneBefore(t, item).msg.Data
		for _, hidden := range event.hidden {
			if bytes.Contains(frame, []byte(hidden)) {
				t.Errorf("the frame of an event with %s names %q: %s", event.name, hidden, frame)
			}
		}
		if !bytes.Contains(frame, []byte(event.shown)) {
			t.Errorf("the frame of an event with %s is %s, want %q in it", event.name, frame, event.shown)
		}
	}
	requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeRefused): 0})

	// The session's token lists PRIV, so its listener keeps the reference. Its person lost PRIV, which only Dispatch knows.
	hidden := publish("issue.updated", map[string]any{
		"key": "INFRA-1", "references_changed": []map[string]string{{"kind": "pull_request", "id": pullRequest, "project": "PRIV"}},
	})
	marker := publish("issue.updated", map[string]any{"key": "INFRA-1"})
	receiver.noneBefore(t, marker)
	testwait.Until(t, "the consumer to have every message acknowledged", func() (*natsgo.ConsumerInfo, bool) {
		info := consumerInfo(t, rig, privIntruder)
		return info, info.NumPending == 0 && info.NumAckPending == 0
	})
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeRefused): 1, refusalSeries("recipient_part_hidden"): 1})
	if got := rig.edgeRig.withheld(t, "recipient_part_hidden"); got != 1 {
		t.Errorf("the edge counted %d events with a hidden part, want one", got)
	}
	if got := judged.Load(); got != 1 {
		t.Errorf("Dispatch judged the event with a hidden part %d times, want once", got)
	}
	logged := rig.harness.logs.String()
	lines := edgeLogLines(logged, "INFO", "edge listener withheld a frame from a session")
	if len(lines) != 1 || lines[0]["event_id"] != hidden.EventID || lines[0]["event_type"] != "issue.updated" {
		t.Errorf("the edge logged %v, want one line with the event's id %s and its type", lines, hidden.EventID)
	}
	if strings.Contains(logged, pullRequest) {
		t.Errorf("the log names the hidden pull request: %s", logged)
	}
}

// A message on the session's own subject ends as well, where an ordinary refusal would be given back.
func recipientPartHiddenRow(t *testing.T) {
	rig := newEdgeAccessRig(t)
	var judged atomic.Int32
	service := setupPublishTestClientOn(t, rig.url)
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), service, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		answer := bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}
		if request.Item != nil && strings.HasPrefix(request.Item.EventID, "hidden-") {
			judged.Add(1)
			answer.Payload = `{}`
		}
		return answer, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	if err := service.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
	const sessionID = "ses_outcome_part_hidden"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.subscribe(t, rig.personToken(sessionID, "PRIV"), sessionID), http.StatusOK, "the registration of "+sessionID)
	storePRIVEvent(t, rig.relayRig, sessionID, "hidden-")
	marker := storePRIVEvent(t, rig.relayRig, sessionID, "done-")
	standIn.noneBefore(t, marker)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeRefused): 1, refusalSeries("recipient_part_hidden"): 1})
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): 1})
	if got := judged.Load(); got != 1 {
		t.Errorf("Dispatch judged the message with a hidden part %d times, want once", got)
	}
}

func TestDispatchProjectsContentOnlyIntoClusterSessionAccessAnswers(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	database := seedPrivateItems(t)
	canonicalListenerAccess(t, rig, database)
	item := listenerStoredEvent(t, database, "INFRA-1", "ask.follower_added", map[string]any{
		"session_id": "private-follower", "by": map[string]string{"kind": "session", "id": "private-follower", "project": "PRIV"},
	})
	item.PayloadSummary = "INFRA-1 private session title"
	request := bus.DispatchSessionAccessRequest{Session: "someone-elses-session",
		Credential: &listenerwire.SessionCredential{Person: "outside@example.com", Projects: []string{"INFRA"}, Broker: true}, Item: &item}
	for _, row := range []struct {
		name, subject, reply string
		allowed              bool
	}{
		{"cluster", "dispatch.session-access.v1", "_INBOX_envoy._session_access.content", true},
		{"edge", "dispatch.session-access.edge.test-machine.v1", "_INBOX_envoy._session_access_edge.test-machine.content", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn := rig.harness.client.Connection()
			sub, err := conn.SubscribeSync(row.reply)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = sub.Unsubscribe() }()
			if err := conn.PublishRequest(row.subject, row.reply, []byte(payloadJSON(t, request))); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			message, err := sub.NextMsgWithContext(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var answer map[string]any
			if err := json.Unmarshal(message.Data, &answer); err != nil {
				t.Fatal(err)
			}
			if answer["allowed"] != row.allowed {
				t.Fatalf("%s answer = %s; want allowed %t", row.name, message.Data, row.allowed)
			}
			if row.allowed {
				if answer["payload"] == nil || answer["payload_summary"] == nil {
					t.Errorf("cluster answer lost its projected content: %s", message.Data)
				}
			} else if len(answer) != 3 || answer["part_hidden"] != true {
				t.Errorf("edge answer holds more than a hidden-part refusal: %s", message.Data)
			}
		})
	}
}
