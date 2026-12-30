package api

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/push"
	"github.com/sjawhar/envoy/internal/dispatch/push/webpush"
	"github.com/sjawhar/envoy/internal/dispatch/push/webpush/webpushtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	groupRevokeProjectRemovesGroup = "project_removes_group"
	groupRevokeGroupRemovesMember  = "group_removes_member"
)

var groupRevocationModes = []string{
	groupRevokeProjectRemovesGroup,
	groupRevokeGroupRemovesMember,
}

func seedGroupLimitedProject(t *testing.T, database *store.Store, broker *events.Broker, vaultKey, keepKey string) {
	t.Helper()
	ctx := testwait.Context(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := database.Pool.Exec(ctx, `update people set member_kind = 'restricted' where email = 'bob@example.com'`); err != nil {
		t.Fatalf("make bob a restricted member: %v", err)
	}
	accessWrite(t, database, "grant private project through group alone", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(ctx, tx, broker, vaultKey, "alice", alice); err != nil {
			return err
		}
		if _, _, err := access.SetVisibility(ctx, tx, broker, vaultKey, model.ProjectPrivate, alice, noWaitRestriction); err != nil {
			return err
		}
		if _, _, err := access.AddPrincipal(ctx, tx, broker, vaultKey, access.PrincipalPerson, "carol@example.com", alice); err != nil {
			return err
		}
		if _, _, err := access.PutGroup(ctx, tx, broker, "crew", "alice", []string{"bob@example.com"}, alice); err != nil {
			return err
		}
		if _, _, err := access.AddPrincipal(ctx, tx, broker, vaultKey, access.PrincipalGroup, "crew", alice); err != nil {
			return err
		}
		if keepKey != "" {
			if _, _, err := access.SetOwner(ctx, tx, broker, keepKey, "alice", alice); err != nil {
				return err
			}
			if _, _, err := access.AddPrincipal(ctx, tx, broker, keepKey, access.PrincipalPerson, "bob@example.com", alice); err != nil {
				return err
			}
			if _, _, err := access.AddPrincipal(ctx, tx, broker, keepKey, access.PrincipalPerson, "carol@example.com", alice); err != nil {
				return err
			}
		}
		return nil
	})
	var direct int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from project_access
		where project_key = $1 and principal_kind = 'person' and principal = 'bob@example.com'
	`, vaultKey).Scan(&direct); err != nil || direct != 0 {
		t.Fatalf("bob direct grants on %s = %d (%v), want 0", vaultKey, direct, err)
	}
	viewer, err := access.Resolve(ctx, database.Pool, model.BrowserActor("bob@example.com"))
	if err != nil || !viewer.Restricted || !slices.Contains(viewer.Sees, vaultKey) {
		t.Fatalf("bob viewer before revocation = %+v (%v), want restricted member seeing %s through group", viewer, err, vaultKey)
	}
}

func revokeGroupLimitedProject(t *testing.T, database *store.Store, broker *events.Broker, vaultKey, mode string) {
	t.Helper()
	ctx := testwait.Context(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	accessWrite(t, database, "revoke group access via "+mode, func(tx pgx.Tx) error {
		switch mode {
		case groupRevokeProjectRemovesGroup:
			_, _, err := access.RemovePrincipal(ctx, tx, broker, vaultKey, access.PrincipalGroup, "crew", alice)
			return err
		case groupRevokeGroupRemovesMember:
			_, _, err := access.PutGroup(ctx, tx, broker, "crew", "alice", nil, alice)
			return err
		default:
			t.Fatalf("unknown revocation mode %q", mode)
			return nil
		}
	})
}

func TestLimitedMemberGroupAccessAcrossTransports(t *testing.T) {
	t.Parallel()

	t.Run("live_events", func(t *testing.T) {
		t.Parallel()
		for _, mode := range groupRevocationModes {
			for _, noticeLost := range []bool{false, true} {
				name := mode + "/notice_delivered"
				if noticeLost {
					name = mode + "/notice_lost"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					database := storetest.Open(t)
					seedPeople(t, database, "alice", "bob@example.com", "carol@example.com")
					fake := clocktest.New(time.Now().UTC().Truncate(time.Second))
					var notices *noticeHub
					var hub *pglisten.Hub
					if !noticeLost {
						notices = newNoticeHub(database)
						hub = notices.hub
					}
					rig := newLiveSocketRig(t, testServerOptions{
						store: database, notices: hub, clock: fake,
						liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
					}, nil)
					vaultIssue := createPlainIssue(t, rig.handler, "VAULT")
					keepIssue := createPlainIssue(t, rig.handler, "KEEP")
					seedGroupLimitedProject(t, database, rig.served.deps.Events, "VAULT", "KEEP")
					if notices != nil {
						ready := make(chan struct{}, 1)
						notices.hub.OnConnected(func() { signalOnce(ready) })
						notices.run(t)
						testwait.Receive(t, "access notice hub connected", ready)
					}

					bobClient := rig.dialBuild(t, "dev", asUser("bob@example.com"))
					carolClient := rig.dialBuild(t, "dev", asUser("carol@example.com"))
					subscribeEvents(t, bobClient, "events", nil)
					subscribeEvents(t, carolClient, "events", nil)

					first := seedEvents(t, database, vaultIssue, 1, 0)
					if got := nextEventID(t, bobClient, "events"); got != first {
						t.Fatalf("bob event before revocation = %d, want %d", got, first)
					}
					if got := nextEventID(t, carolClient, "events"); got != first {
						t.Fatalf("carol event before revocation = %d, want %d", got, first)
					}

					epoch := rig.served.socketAccess.Epoch()
					revokeGroupLimitedProject(t, database, rig.served.deps.Events, "VAULT", mode)
					if noticeLost {
						refreshAt := fake.Now().Add(socketAccessRefreshInterval)
						awaitArmedAt(t, fake, "independent socket access refresh", refreshAt)
						fake.Set(refreshAt)
						testwait.Receive(t, "independent socket access refresh within 10s", epoch)
					} else {
						testwait.Receive(t, "access change notice", epoch)
					}

					revokedID := seedEvents(t, database, vaultIssue, 1, 0)
					keepID := seedEvents(t, database, keepIssue, 1, 0)
					for {
						_, event := nextEvent(t, bobClient, "events")
						if event.ID == revokedID || event.IssueKey != nil && *event.IssueKey == vaultIssue {
							t.Fatalf("bob received revoked VAULT event %d after %s", event.ID, mode)
						}
						if event.ID == keepID {
							break
						}
					}
					sawRevoked := false
					for {
						_, event := nextEvent(t, carolClient, "events")
						if event.ID == revokedID {
							sawRevoked = true
						}
						if event.ID == keepID {
							break
						}
					}
					if !sawRevoked {
						t.Fatalf("retained member carol missed VAULT event %d after %s", revokedID, mode)
					}
				})
			}
		}
	})

	t.Run("document_socket", func(t *testing.T) {
		t.Parallel()
		for _, mode := range groupRevocationModes {
			for _, noticeLost := range []bool{false, true} {
				name := mode + "/notice_delivered"
				if noticeLost {
					name = mode + "/notice_lost"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					database := storetest.Open(t)
					seedPeople(t, database, "alice", "bob@example.com", "carol@example.com")
					fake := clocktest.New(time.Now().UTC().Truncate(time.Second))
					opened := fake.Now()
					var notices *noticeHub
					var hub *pglisten.Hub
					if !noticeLost {
						notices = newNoticeHub(database)
						hub = notices.hub
					}
					rig := newLiveSocketRig(t, testServerOptions{
						store: database, notices: hub, documentSocket: true,
						clock: fake, credentialCheck: time.Second,
					}, nil)
					vaultIssue := createPlainIssue(t, rig.handler, "VAULT")
					document := createIssueDocument(t, rig.handler, vaultIssue, "notes", "# Private notes\n")
					seedGroupLimitedProject(t, database, rig.served.deps.Events, "VAULT", "")
					if notices != nil {
						ready := make(chan struct{}, 1)
						notices.hub.OnConnected(func() { signalOnce(ready) })
						notices.run(t)
						testwait.Receive(t, "access notice hub connected", ready)
					}
					server := httptest.NewServer(rig.handler)
					testcleanup.Add(t, server.Close)

					bobPeer := openRigRoom(t, server, document.ID, asUser("bob@example.com"), "limited group member")
					carolPeer := openRigRoom(t, server, document.ID, asUser("carol@example.com"), "retained member")
					testwait.Receive(t, "bob initial room state", bobPeer.Answers)
					testwait.Receive(t, "carol initial room state", carolPeer.Answers)
					if text := renderDocument(t, bobPeer.Doc); !strings.Contains(text, "Private notes") {
						t.Fatalf("bob initial document text = %q, want Private notes", text)
					}
					if text := renderDocument(t, carolPeer.Doc); !strings.Contains(text, "Private notes") {
						t.Fatalf("carol initial document text = %q, want Private notes", text)
					}

					epoch := rig.served.socketAccess.Epoch()
					revokeGroupLimitedProject(t, database, rig.served.deps.Events, "VAULT", mode)
					if noticeLost {
						next := checkedThrough(t, rig.served, fake, opened.Add(time.Second), int(roomReadInterval/time.Second)-1, time.Second, 2)
						awaitArmedCountAt(t, fake, "document sockets room check at five seconds", next, 2)
						fake.Set(next)
						awaitRoomDropped(t, "bob lost-notice document socket within 10s", bobPeer)
					} else {
						testwait.Receive(t, "access change notice", epoch)
						awaitRoomDropped(t, "bob document socket on access notice", bobPeer)
					}

					if err := carolPeer.AskForDocument(); err != nil {
						t.Fatalf("carol room sync after revocation: %v", err)
					}
					testwait.Receive(t, "carol room state after revocation", carolPeer.Answers)
					requireRoomOpen(t, "carol document socket stays open after "+mode, carolPeer)

					wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + document.ID + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
					if status, _, _ := documentSocketAnswer(t, wsURL, asUser("bob@example.com")); status != http.StatusNotFound {
						t.Fatalf("bob reconnect after %s answered %d, want 404", mode, status)
					}
				})
			}
		}
	})

	t.Run("agent_delivery", func(t *testing.T) {
		t.Parallel()
		for _, mode := range groupRevocationModes {
			t.Run(mode, func(t *testing.T) {
				t.Parallel()
				const (
					bobSession   = "bob-group-agent"
					carolSession = "carol-direct-agent"
				)
				listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/") && r.URL.Query().Get("view") == listenerwire.SessionAccessView {
						sessionID := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
						switch sessionID {
						case bobSession:
							WriteJSON(w, http.StatusOK, envoybus.SessionAccessRegistration{
								SessionID:    bobSession,
								Registration: "reg-bob",
								Credential:   &envoybus.SessionCredential{Person: "bob@example.com", Projects: []string{"VAULT"}, Broker: true, HeldTo: "VAULT"},
							})
							return
						case carolSession:
							WriteJSON(w, http.StatusOK, envoybus.SessionAccessRegistration{
								SessionID:    carolSession,
								Registration: "reg-carol",
								Credential:   &envoybus.SessionCredential{Person: "carol@example.com", Projects: []string{"VAULT"}, Broker: true, HeldTo: "VAULT"},
							})
							return
						}
					}
					w.WriteHeader(http.StatusNotFound)
				}))
				testcleanup.Add(t, listener.Close)

				handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
					envoyURL: listener.URL, envoyTimeout: time.Second,
				})
				seedPeople(t, database, "alice", "bob@example.com", "carol@example.com")
				bobIssue := createPlainIssue(t, handler, "VAULT")
				carolCreated := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
					"project": "VAULT", "title": "Carol issue",
				}, "alice")
				if carolCreated.Code != http.StatusCreated {
					t.Fatalf("create carol issue: status=%d body=%s", carolCreated.Code, carolCreated.Body.String())
				}
				carolIssue := decodeBody[struct {
					Key string `json:"key"`
				}](t, carolCreated).Key
				seedGroupLimitedProject(t, database, deps.Events, "VAULT", "")
				seedExec(t, database, "record receiving agent sessions", `
					insert into agent_sessions (id, person, project_key, placed_by_broker, target_project_keys)
					values ($1, 'bob@example.com', 'VAULT', true, array['VAULT']),
					       ($2, 'carol@example.com', 'VAULT', true, array['VAULT'])
				`, bobSession, carolSession)

				for issueKey, sessionID := range map[string]string{bobIssue: bobSession, carolIssue: carolSession} {
					patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issueKey, map[string]any{
						"route": "session:" + sessionID,
					}, "alice")
					if patched.Code != http.StatusOK {
						t.Fatalf("route %s to %s: status=%d body=%s", issueKey, sessionID, patched.Code, patched.Body.String())
					}
				}

				publisher := &recordingOutboxPublisher{}
				outboxCtx, stopOutbox := context.WithCancel(store.WithSystemWork(context.Background()))
				outboxDone := make(chan struct{})
				go func() {
					defer close(outboxDone)
					outbox.New(withRecipientAccess(outbox.Deps{
						Store:               database,
						Publisher:           publisher,
						Broker:              deps.Events,
						Listen:              database.Pool.Listener,
						RoleClaims:          claimedRole{},
						Sessions:            claimedRole{},
						RecipientCredential: served.receivingActor,
					})).Run(outboxCtx)
				}()
				testcleanup.Add(t, func() {
					stopOutbox()
					testwait.Receive(t, "outbox stopped", outboxDone)
				})

				postComment := func(issueKey, body string) string {
					t.Helper()
					response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{
						"body": body,
					}, "alice")
					if response.Code != http.StatusCreated {
						t.Fatalf("post comment on %s: status=%d body=%s", issueKey, response.Code, response.Body.String())
					}
					return decodeBody[struct {
						ID string `json:"id"`
					}](t, response).ID
				}
				awaitPublished := func(commentIDs ...string) {
					t.Helper()
					testwait.Until(t, "comment events published by outbox", func() (int, bool) {
						var published int
						if err := database.Pool.QueryRow(testwait.Context(t), `
							select count(*) from events
							where type = 'comment.created' and payload->>'id' = any($1::text[]) and published_at is not null
						`, commentIDs).Scan(&published); err != nil {
							t.Fatal(err)
						}
						return published, published == len(commentIDs)
					})
				}

				beforeBob := postComment(bobIssue, "Before revocation for Bob's agent")
				beforeCarol := postComment(carolIssue, "Before revocation for Carol's agent")
				awaitPublished(beforeBob, beforeCarol)
				if topics := publisher.topicsAbout(t, beforeBob); !slices.Contains(topics, contracts.LegacyAgentSubject(bobSession)) {
					t.Fatalf("bob's agent missed delivery before revocation: topics=%v", topics)
				}
				if topics := publisher.topicsAbout(t, beforeCarol); !slices.Contains(topics, contracts.LegacyAgentSubject(carolSession)) {
					t.Fatalf("carol's agent missed delivery before revocation: topics=%v", topics)
				}

				revokeGroupLimitedProject(t, database, deps.Events, "VAULT", mode)

				afterBob := postComment(bobIssue, "After revocation for Bob's agent")
				afterCarol := postComment(carolIssue, "After revocation for Carol's agent")
				awaitPublished(afterBob, afterCarol)
				if topics := publisher.topicsAbout(t, afterBob); slices.Contains(topics, contracts.LegacyAgentSubject(bobSession)) {
					t.Fatalf("bob's agent received revoked delivery after %s: topics=%v", mode, topics)
				}
				if topics := publisher.topicsAbout(t, afterCarol); !slices.Contains(topics, contracts.LegacyAgentSubject(carolSession)) {
					t.Fatalf("carol's agent missed delivery after %s: topics=%v", mode, topics)
				}
			})
		}
	})

	t.Run("push", func(t *testing.T) {
		t.Parallel()
		for _, mode := range groupRevocationModes {
			t.Run(mode, func(t *testing.T) {
				t.Parallel()
				database := storetest.Open(t)
				seedPeople(t, database, "alice", "bob@example.com", "carol@example.com")
				ctx := testwait.Context(t)
				var now time.Time
				if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
					t.Fatal(err)
				}
				pushSQL(t, database, `update people set last_request_at = $1 where email in ('alice', 'bob@example.com', 'carol@example.com')`, now)
				pushSQL(t, database, `insert into projects (key, name, owner, visibility, default_assignee)
					values ('VAULT', 'Vault project', 'alice', 'public', 'alice')`)
				pushSQL(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
					values ('VAULT-1', 'VAULT', 1, 'Private plan', '{"kind":"user","id":"alice"}', 'U')`)

				var scalar [32]byte
				scalar[31] = 1
				encryptionKey, key, err := webpush.ParsePrivateKey(base64.RawURLEncoding.EncodeToString(scalar[:]))
				if err != nil {
					t.Fatal(err)
				}
				sessions := peoplestore.NewPgSessionStore(database.Pool)
				cookies := make(map[string]*http.Cookie, 3)
				for _, login := range []string{"alice", "bob@example.com", "carol@example.com"} {
					generation, err := sessions.EnsureSession(ctx, login)
					if err != nil {
						t.Fatal(err)
					}
					cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, testSigningKey, true))
					if err != nil {
						t.Fatal(err)
					}
					cookies[login] = cookie
				}
				service := webpushtest.New(t)
				handler, _, deps := newTestServer(t, testServerOptions{
					store: database, pushPublicKey: webpush.PublicKey(encryptionKey),
					pushEndpointOrigins: []string{service.URL()},
					identity:            identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
				})
				seedGroupLimitedProject(t, database, deps.Events, "VAULT", "")

				enroll := func(login string) webpushtest.Subscription {
					t.Helper()
					device := service.Subscribe(t)
					body := pushTestBody(device.Endpoint, "Phone")
					body["keys"] = map[string]string{
						"p256dh": base64.RawURLEncoding.EncodeToString(device.P256dh),
						"auth":   base64.RawURLEncoding.EncodeToString(device.Auth),
					}
					request := newDispatchRequest(t, http.MethodPost, pushSubscriptionsPath, body, "")
					request.Header.Set("Origin", testServerURL)
					request.AddCookie(cookies[login])
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					requirePushAnswer(t, response, http.StatusOK, "")
					if decodeBody[pushSubscriptionRegistration](t, response).ID == "" {
						t.Fatalf("enrollment for %s returned no subscription id", login)
					}
					return device
				}
				bobDevice := enroll("bob@example.com")
				carolDevice := enroll("carol@example.com")

				fake := clocktest.New(now)
				wake := make(chan struct{}, 4)
				cfg := push.Config{
					DB: database.Pool, Leases: database.Pool, Clock: fake, Events: wake,
					WaitingPairs: func(ctx context.Context, q store.Queryer, logins []string, at time.Time) ([]push.WaitingPair, error) {
						pairs, err := WaitingPairs(ctx, q, logins, at)
						out := make([]push.WaitingPair, len(pairs))
						for i, pair := range pairs {
							out[i] = push.WaitingPair{
								AskID: pair.AskID, Login: pair.Login, ProjectKey: pair.ProjectKey,
								IssueKey: pair.IssueKey, IssueTitle: pair.IssueTitle,
								DocumentSlug: pair.DocumentSlug, DocumentName: pair.DocumentName,
								Question: pair.Question, AsOf: pair.AsOf,
							}
						}
						return out, err
					},
					Key: key, Client: service.Client(),
					CanonicalOrigin: testServerURL, EndpointOrigins: []string{service.URL()},
				}
				senderCtx, stopSender := context.WithCancel(ctx)
				senderDone := make(chan struct{})
				go func() {
					defer close(senderDone)
					push.NewSender(cfg).Run(senderCtx)
				}()
				var stopOnce sync.Once
				stop := func() {
					stopOnce.Do(func() {
						stopSender()
						testwait.Receive(t, "push sender stopped", senderDone)
					})
				}
				testcleanup.Add(t, stop)
				fake.AwaitArmedAt(t, "initial push compare", now.Add(time.Minute))

				const (
					bobBefore   = "80000000-0000-4000-8000-000000000001"
					carolBefore = "80000000-0000-4000-8000-000000000002"
					bobAfter    = "80000000-0000-4000-8000-000000000003"
					carolAfter  = "80000000-0000-4000-8000-000000000004"
				)
				pushSQL(t, database, `insert into asks (id, issue_key, author, question, asked_of)
					values ($1, 'VAULT-1', '{"kind":"user","id":"alice"}', 'Review the private draft?', 'bob@example.com'),
					       ($2, 'VAULT-1', '{"kind":"user","id":"alice"}', 'Approve the private draft?', 'carol@example.com')`,
					bobBefore, carolBefore)
				wake <- struct{}{}
				t1 := now.Add(2 * time.Second)
				fake.AwaitArmedAt(t, "first push compare after ask", t1)
				fake.Set(t1)
				fake.AwaitArmedAt(t, "idle after initial pushes", t1.Add(time.Minute))

				requestsByEndpoint := func() (bobReqs, carolReqs []webpushtest.Request) {
					for _, req := range service.Requests() {
						if req.Err != nil {
							t.Fatalf("push receiver rejected request: %v", req.Err)
						}
						switch req.Endpoint {
						case bobDevice.Endpoint:
							bobReqs = append(bobReqs, req)
						case carolDevice.Endpoint:
							carolReqs = append(carolReqs, req)
						default:
							t.Fatalf("push reached unexpected endpoint %q", req.Endpoint)
						}
					}
					return bobReqs, carolReqs
				}
				bobInitial, carolInitial := requestsByEndpoint()
				if len(bobInitial) != 1 || len(carolInitial) != 1 {
					t.Fatalf("initial pushes: bob=%d carol=%d, want 1 and 1", len(bobInitial), len(carolInitial))
				}
				requirePushTransportPayload(t, bobInitial[0], bobBefore, "VAULT-1: Private plan",
					"Review the private draft?", testServerURL+"/issues/VAULT-1/asks/"+bobBefore, []string{bobBefore})
				requirePushTransportPayload(t, carolInitial[0], carolBefore, "VAULT-1: Private plan",
					"Approve the private draft?", testServerURL+"/issues/VAULT-1/asks/"+carolBefore, []string{carolBefore})

				revokeGroupLimitedProject(t, database, deps.Events, "VAULT", mode)

				pushSQL(t, database, `insert into asks (id, issue_key, author, question, asked_of)
					values ($1, 'VAULT-1', '{"kind":"user","id":"alice"}', 'Should Bob still be pushed?', 'bob@example.com'),
					       ($2, 'VAULT-1', '{"kind":"user","id":"alice"}', 'Should Carol still be pushed?', 'carol@example.com')`,
					bobAfter, carolAfter)
				wake <- struct{}{}
				t2 := t1.Add(2 * time.Second)
				fake.AwaitArmedAt(t, "revoked push compare within 10s", t2)
				fake.Set(t2)
				fake.AwaitArmedAt(t, "idle after revoked push pass", t2.Add(time.Minute))

				bobFinal, carolFinal := requestsByEndpoint()
				if len(bobFinal) != 1 {
					t.Fatalf("bob received %d total pushes after %s, want only the 1 pre-revocation push", len(bobFinal), mode)
				}
				if len(carolFinal) != 2 {
					t.Fatalf("carol received %d total pushes after %s, want 2", len(carolFinal), mode)
				}
				requirePushTransportPayload(t, carolFinal[1], carolAfter, "VAULT-1: Private plan",
					"Should Carol still be pushed?", testServerURL+"/issues/VAULT-1/asks/"+carolAfter,
					[]string{carolBefore, carolAfter})

				pairs, err := WaitingPairs(ctx, database.Pool, []string{"bob@example.com", "carol@example.com"}, t2)
				if err != nil {
					t.Fatalf("WaitingPairs after %s: %v", mode, err)
				}
				var bobCount, carolCount int
				for _, pair := range pairs {
					switch pair.Login {
					case "bob@example.com":
						bobCount++
					case "carol@example.com":
						carolCount++
					}
				}
				if bobCount != 0 || carolCount != 2 {
					t.Fatalf("WaitingPairs after %s: bob=%d carol=%d, want 0 and 2", mode, bobCount, carolCount)
				}
				stop()
			})
		}
	})
}
