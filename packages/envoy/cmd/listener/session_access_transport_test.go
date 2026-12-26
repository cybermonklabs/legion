package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/session"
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
	answer.Projects = projects
	rig.broker.Says(token, answer)
	return token
}

func canonicalListenerAccess(t *testing.T, rig *privateRig, database *dispatchstore.Store, notices ...*pglisten.Hub) {
	t.Helper()
	service := setupPublishTestClientOn(t, rig.url)
	stop, err := dispatchapi.ServeListenerSessionAccess(t.Context(), service, database, withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope, notices...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	access := bus.NewDispatchSessionAccess(rig.harness.client)
	rig.deps.sessionAccess, rig.deps.delivery.sessionAccess, rig.relays.cfg.sessionAccess = access, access, access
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
	canonicalListenerAccess(t, rig, database)
	token := listenerCredentialToken(t, rig, holder, "outside@example.com", "INFRA")
	requireStatus(t, rig.subscribe(t, token, holder), http.StatusOK, "the listener-only registration")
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
			arrived, release := make(chan struct{}, 1), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			var delay atomic.Bool
			listenerAccessService(t, rig, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				if request.Item == nil && delay.Load() {
					arrived <- struct{}{}
					select {
					case <-release:
					case <-ctx.Done():
						return bus.DispatchSessionAccessAnswer{}, ctx.Err()
					}
				}
				return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
			})
			first := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA")
			requireStatus(t, rig.subscribe(t, first, privIntruder), http.StatusOK, "the first registration")
			delay.Store(true)
			changed := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA", "PRIV")
			answered := make(chan int, 1)
			go func() {
				if path == "claim" {
					answered <- rig.claimAs(t, changed, privIntruder, "stale-report-role").Code
				} else {
					answered <- rig.subscribe(t, changed, privIntruder).Code
				}
			}()
			testwait.Receive(t, "the delayed credential report", arrived)
			newer, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), privIntruder)
			if err != nil || !found {
				t.Fatalf("read the registration to replace: found=%t err=%v", found, err)
			}
			credential := listenerwire.SessionCredential{Person: "newer@example.com", Projects: []string{"INFRA"}, Broker: true}
			newer.AdmissionToken = "newer-admission"
			newer.Receiving = &session.ReceivingCredential{Credential: credential, Settled: true}
			if _, _, err := rig.deps.sessions.PutWithin(testwait.Context(t), privIntruder, newer, nil); err != nil {
				t.Fatal(err)
			}
			unblock()
			if status := testwait.Receive(t, "the stale request's refusal", answered); status != http.StatusServiceUnavailable {
				t.Fatalf("the stale %s answered %d, want 503", path, status)
			}
			current, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), privIntruder)
			held, known := current.ReceivingCredential()
			if err != nil || !found || !known || current.AdmissionToken != "newer-admission" || !held.Equal(credential) {
				t.Fatalf("the stale %s replaced the current registration: %+v known=%t err=%v", path, current, known, err)
			}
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
	requireStatus(t, rig.subscribe(t, changed, privIntruder, infraEvent), http.StatusServiceUnavailable, "the failed credential report")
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

func TestASuccessfulRoleClaimReplacesTheReceivingCredentialOnlyAfterItsUseReport(t *testing.T) {
	t.Parallel()
	const role = "reported-claim-credential"
	rig := newPrivateRig(t)
	reports := make(chan listenerwire.SessionCredential, 4)
	listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		if request.Item == nil {
			reports <- request.Credential.Clone()
		}
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
	})
	first := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA")
	requireStatus(t, rig.subscribe(t, first, privIntruder), http.StatusOK, "the first registration")
	testwait.Receive(t, "the first credential's use report", reports)
	next := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA", "PRIV")
	requireStatus(t, rig.claimAs(t, next, privIntruder, role), http.StatusOK, "the claim with the replacement credential")
	reported := testwait.Receive(t, "the claim credential's use report", reports)
	entry, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), privIntruder)
	credential, known := entry.ReceivingCredential()
	if err != nil || !found || !known || !credential.Equal(reported) || len(credential.Projects) != 2 {
		t.Fatalf("the successful claim did not install its reported credential: %+v known=%t err=%v", entry, known, err)
	}
	requireStatus(t, rig.subscribe(t, next, privIntruder), http.StatusOK, "the same credential's next heartbeat")
	select {
	case extra := <-reports:
		t.Fatalf("the settled claim credential was reported again on its heartbeat: %+v", extra)
	default:
	}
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
	if err := service.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
	receiver := startSessionStandIn(t, rig.url, privOwner, answerDone)
	token := listenerCredentialToken(t, rig, privOwner, "alice", "INFRA")
	requireStatus(t, rig.subscribe(t, token, privOwner, infraEvent), http.StatusOK, "the public receiving registration")
	status, err := access.Status(testwait.Context(t))
	if err != nil || !status.Public() {
		t.Fatalf("authoritative public status = %+v, %v", status, err)
	}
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

func TestUnknownOrExpiredListenerStatusDoesNotBypassFailedItemAuthorization(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"unknown", "expired", "scoped"} {
		t.Run(mode, func(t *testing.T) {
			rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
			service := setupPublishTestClientOn(t, rig.url)
			judged := make(chan struct{}, 64)
			stop, err := bus.ServeDispatchSessionAccess(t.Context(), service, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				if request.Item == nil {
					return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
				}
				select {
				case judged <- struct{}{}:
				default:
				}
				return bus.DispatchSessionAccessAnswer{}, errors.New("item authorizer unavailable")
			}, func(context.Context) (bus.DispatchSessionAccessStatus, error) {
				switch mode {
				case "expired":
					return bus.DispatchSessionAccessStatus{Mode: bus.DispatchSessionAccessPublic, ObservedAt: time.Now().Add(-10 * time.Second)}, nil
				case "scoped":
					return bus.DispatchSessionAccessStatus{Mode: bus.DispatchSessionAccessScoped, ObservedAt: time.Now()}, nil
				default:
					return bus.DispatchSessionAccessStatus{}, errors.New("status unavailable")
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(stop)
			access := bus.NewDispatchSessionAccess(rig.harness.client)
			rig.deps.sessionAccess, rig.deps.delivery.sessionAccess, rig.relays.cfg.sessionAccess = access, access, access
			if err := service.Connection().Flush(); err != nil {
				t.Fatal(err)
			}
			receiver := startSessionStandIn(t, rig.url, privOwner, answerDone)
			token := listenerCredentialToken(t, rig, privOwner, "alice", "INFRA")
			requireStatus(t, rig.subscribe(t, token, privOwner, infraEvent), http.StatusOK, "the receiving registration")
			item := listenerTestEnvelope(infraEvent, "withheld-"+mode)
			item.Source = "dispatch"
			if _, err := rig.harness.client.JS().Publish(infraEvent, marshalListenerEnvelope(t, item)); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the withheld item's canonical authorization attempt", judged)
			marker, _ := rig.storeEvent(t, infraEvent)
			receiver.noneBefore(t, marker)
		})
	}
}

func TestFirstRestrictionRetiresPublicListenerStatusEvenWhenItsNoticeIsLost(t *testing.T) {
	t.Parallel()
	for _, notice := range []bool{true, false} {
		t.Run(map[bool]string{true: "notice", false: "lost_notice"}[notice], func(t *testing.T) {
			rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
			database := migratedDispatchDatabase(t)
			if _, err := database.Pool.Exec(t.Context(), `insert into projects(key, name, default_assignee) values ('INFRA', 'Infra', 'alice');
				insert into issues(key, project_key, number, title, created_by, rank) values ('INFRA-1', 'INFRA', 1, 'Public issue', '{"kind":"user","id":"alice"}', 'U')`); err != nil {
				t.Fatal(err)
			}
			canonicalListenerAccess(t, rig, database)
			receiver := startSessionStandIn(t, rig.url, privOwner, answerDone)
			token := listenerCredentialToken(t, rig, privOwner, "outside@example.com", "INFRA")
			requireStatus(t, rig.subscribe(t, token, privOwner, infraEvent), http.StatusOK, "the public registration")
			access := rig.deps.sessionAccess
			status, err := access.Status(testwait.Context(t))
			if err != nil || !status.Public() {
				t.Fatalf("initial public status = %+v, %v", status, err)
			}
			issue := "INFRA-1"
			before := listenerStoredMessage(t, database, infraEvent, "session:"+privOwner, &issue)
			if _, err := rig.harness.client.JS().Publish(infraEvent, marshalListenerEnvelope(t, before)); err != nil {
				t.Fatal(err)
			}
			if got := receiveFrames(t, receiver, 1)[0].item.EventID; got != before.EventID {
				t.Fatalf("positive public delivery = %s, want %s", got, before.EventID)
			}
			changedAt := time.Now()
			if _, err := database.Pool.Exec(t.Context(), `insert into people(email, member_kind) values ('outside@example.com', 'restricted') on conflict(email) do update set member_kind = 'restricted';
				delete from project_access where project_key = 'INFRA' and principal = 'outside@example.com'`); err != nil {
				t.Fatal(err)
			}
			if notice {
				if err := bus.InvalidateDispatchSessionAccessStatus(rig.harness.client); err != nil {
					t.Fatal(err)
				}
				if err := rig.harness.client.Connection().Flush(); err != nil {
					t.Fatal(err)
				}
			}
			testwait.Eventually(t, "the old public status to end within the lost-notice bound", func() bool {
				return !access.StatusCurrent(status)
			})
			if elapsed := time.Since(changedAt); elapsed > 10*time.Second {
				t.Fatalf("public status survived its first restriction for %s", elapsed)
			}
			after := listenerStoredMessage(t, database, infraEvent, "session:"+privOwner, &issue)
			if allowed, err := rig.deps.delivery.recipientAllows(testwait.Context(t), privOwner, after); err != nil || allowed {
				t.Fatalf("first restriction authorization = %t, %v; want unread", allowed, err)
			}
			if _, err := rig.harness.client.JS().Publish(infraEvent, marshalListenerEnvelope(t, after)); err != nil {
				t.Fatal(err)
			}
			marker, _ := rig.storeEvent(t, infraEvent)
			receiver.noneBefore(t, marker)
			if _, err := database.Pool.Exec(t.Context(), `insert into project_access(project_key, principal_kind, principal, added_by) values ('INFRA', 'person', 'outside@example.com', '{"kind":"user","id":"alice"}')`); err != nil {
				t.Fatal(err)
			}
			if got := receiveFrames(t, receiver, 1)[0].item.EventID; got != after.EventID {
				t.Fatalf("protected positive replay = %s, want %s", got, after.EventID)
			}
		})
	}
}

func TestPrivacyPreparationNoticeRetiresPublicListenerDeliveryBeforeItsNextSend(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	database := migratedDispatchDatabase(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into projects(key, name, default_assignee) values ('INFRA', 'Infra', 'alice')`); err != nil {
		t.Fatal(err)
	}
	hub := &pglisten.Hub{Owner: "listener-access-test", Dial: func(ctx context.Context) (*pgx.Conn, error) {
		return database.Pool.Dedicated(ctx, "listener-access-test")
	}}
	service := setupPublishTestClientOn(t, rig.url)
	var itemChecks atomic.Int32
	stop, err := dispatchapi.ServeListenerSessionAccess(t.Context(), service, database, func(context.Context, dispatchstore.Queryer, model.Actor, contracts.Envelope) (bool, error) {
		itemChecks.Add(1)
		return false, errors.New("item authorization unavailable")
	}, hub)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	access := bus.NewDispatchSessionAccess(rig.harness.client)
	rig.deps.sessionAccess, rig.deps.delivery.sessionAccess, rig.relays.cfg.sessionAccess = access, access, access
	if err := service.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
	connected := make(chan struct{}, 1)
	hub.OnConnected(func() { connected <- struct{}{} })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		hub.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the shared notification hub to stop", done)
	})
	testwait.Receive(t, "the shared notification hub to listen", connected)
	receiver := startSessionStandIn(t, rig.url, privOwner, answerDone)
	token := listenerCredentialToken(t, rig, privOwner, "alice", "INFRA")
	requireStatus(t, rig.subscribe(t, token, privOwner, infraEvent), http.StatusOK, "the public registration")
	var status bus.DispatchSessionAccessStatus
	testwait.Eventually(t, "a stable public status after hub connection", func() bool {
		var err error
		status, err = access.Status(testwait.Context(t))
		return err == nil && status.Public()
	})
	before := listenerTestEnvelope(infraEvent, "before-preparing-notice")
	before.Source = "dispatch"
	if _, err := rig.harness.client.JS().Publish(infraEvent, marshalListenerEnvelope(t, before)); err != nil {
		t.Fatal(err)
	}
	if got := receiveFrames(t, receiver, 1)[0].item.EventID; got != before.EventID {
		t.Fatalf("public delivery before preparation = %s, want %s", got, before.EventID)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into project_privacy_preparations(project_key, revision, state, asked_by, asked_at) values ('INFRA', 1, 'preparing', 'alice', now())`); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the preparation's real database notice to retire the public status", func() bool {
		return !access.StatusCurrent(status)
	})
	if !status.Public() {
		t.Fatal("public evidence expired before its notice was observed; the notice path was not proved")
	}
	testwait.Eventually(t, "a settled scoped status after the preparation notice", func() bool {
		next, err := access.Status(testwait.Context(t))
		return err == nil && next.Mode == bus.DispatchSessionAccessScoped
	})
	after := listenerTestEnvelope(infraEvent, "after-preparing-notice")
	after.Source = "dispatch"
	if _, err := rig.harness.client.JS().Publish(infraEvent, marshalListenerEnvelope(t, after)); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the first preparing batch to use canonical item authorization", func() bool {
		return itemChecks.Load() > 0
	})
	marker, _ := rig.storeEvent(t, infraEvent)
	receiver.noneBefore(t, marker)
	if _, err := database.Pool.Exec(t.Context(), `insert into project_privacy_preparations(project_key, revision, state, asked_by, asked_at) values ('INFRA', 2, 'cancelled', 'alice', now())`); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the latest cancelled preparation to restore authoritative public status", func() bool {
		current, err := access.Status(testwait.Context(t))
		return err == nil && current.Public()
	})
	if got := receiveFrames(t, receiver, 1)[0].item.EventID; got != after.EventID {
		t.Fatalf("delivery after cancellation = %s, want retained %s", got, after.EventID)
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
