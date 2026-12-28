package main

import (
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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	dispatchstoretest "github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

func canonicalListenerAccess(t *testing.T, rig *privateRig, database *dispatchstore.Store) {
	t.Helper()
	service := setupPublishTestClientOn(t, rig.url)
	stop, err := dispatchapi.ServeListenerSessionAccess(t.Context(), service, database, withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	access := bus.NewDispatchSessionAccess(rig.harness.client)
	rig.deps.sessionAccess, rig.deps.delivery.sessionAccess, rig.relays.cfg.sessionAccess = access, access, access
	rigPrivacyAnswer(t, rig, bus.PrivacyAnswerRestricted)
	if err := service.Connection().Flush(); err != nil {
		t.Fatal(err)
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
	if _, err := database.Pool.Exec(t.Context(), `update people set member_kind = 'restricted' where email = 'alice';
		insert into project_access(project_key, principal_kind, principal, added_by) values ('INFRA', 'person', 'alice', '{"kind":"user","id":"alice"}')`); err != nil {
		t.Fatal(err)
	}
	dispatchstoretest.CompleteSessionHistory(t, database)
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
	service := setupPublishTestClientOn(t, rig.url)
	stop, err := dispatchapi.ServeListenerSessionAccess(t.Context(), service, database, func(ctx context.Context, q dispatchstore.Queryer, actor model.Actor, item contracts.Envelope) (bool, error) {
		allowed, err := withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope(ctx, q, actor, item)
		if checks.Add(1) == 1 && allowed && err == nil {
			if _, revokeErr := database.Pool.Exec(ctx, `delete from project_access where project_key = 'PRIV' and principal = 'outside@example.com'`); revokeErr != nil {
				return false, revokeErr
			}
			close(revoked)
		}
		return allowed, err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	access := bus.NewDispatchSessionAccess(rig.harness.client)
	rig.deps.sessionAccess, rig.deps.delivery.sessionAccess, rig.relays.cfg.sessionAccess = access, access, access
	rigPrivacyAnswer(t, rig, bus.PrivacyAnswerRestricted)
	if err := service.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
	receiver := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	token := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA", "PRIV")
	requireStatus(t, rig.subscribe(t, token, privIntruder, infraEvent, privEvent), http.StatusOK, "the initially granted registration")
	issue := "PRIV-1"
	item := listenerStoredMessage(t, database, privEvent, "session:"+privIntruder, &issue)
	if _, err := rig.harness.client.JS().Publish(privEvent, marshalListenerEnvelope(t, item)); err != nil {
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
	service := setupPublishTestClientOn(t, rig.url)
	var itemChecks atomic.Int32
	stop, err := dispatchapi.ServeListenerSessionAccess(t.Context(), service, database, func(context.Context, dispatchstore.Queryer, model.Actor, contracts.Envelope) (bool, error) {
		itemChecks.Add(1)
		return false, errors.New("item authorizer unavailable")
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	access := bus.NewDispatchSessionAccess(rig.harness.client)
	rig.deps.sessionAccess, rig.deps.delivery.sessionAccess, rig.relays.cfg.sessionAccess = access, access, access
	rigPrivacyAnswer(t, rig, bus.PrivacyAnswerOpen)
	if err := service.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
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
	issue := "PRIV-1"
	item := listenerStoredMessage(t, database, privEvent, "session:"+privIntruder, &issue)
	replacement := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA")
	requireStatus(t, rig.subscribe(t, replacement, privIntruder, infraEvent, privEvent), http.StatusOK, "the narrower receiving credential")
	if allowed, err := rig.deps.delivery.recipientAllows(testwait.Context(t), privIntruder, item); err != nil || allowed {
		t.Fatalf("replacement credential authorization = %t, %v; want unread", allowed, err)
	}
	if _, err := rig.harness.client.JS().Publish(privEvent, marshalListenerEnvelope(t, item)); err != nil {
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
			_, _ = rig.deps.sessionAccess.Request(ctx, bus.DispatchSessionAccessRequest{
				Session: fmt.Sprintf("occupied-report-%d", index), Credential: &listenerwire.SessionCredential{Person: "alice"},
			})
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
	service := setupPublishTestClientOn(t, uri)
	stop, err := dispatchapi.ServeListenerSessionAccess(t.Context(), service, database, withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	if err := service.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
	return bus.NewDispatchSessionAccess(setupPublishTestClientOn(t, uri)), database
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

		service := setupPublishTestClientOn(t, rig.url)
		stop, err := dispatchapi.ServeListenerSessionAccess(t.Context(), service, database, withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
		if err := service.Connection().Flush(); err != nil {
			t.Fatal(err)
		}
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
