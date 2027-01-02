//go:build multiprocess

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice/server"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/calloutinventory"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolecaller"
	"github.com/sjawhar/envoy/topology"
)

const (
	renderedNewServer  = "../../infra/core/testdata/authorization-native.golden"
	roleServiceAccount = "system:serviceaccount:envoy:role-service"
	dispatchToken      = "dispatch-platform-token"
	roleServiceToken   = "role-service-platform-token"
)

type newServer struct {
	url    string
	stores []string
}

func (s *newServer) in(t *testing.T, account string, options ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	conn, err := natsgo.Connect(s.url, append(options, natsgo.UserInfo(testUserOf(account), testUserOf(account)))...)
	if err != nil {
		t.Fatalf("connect to the new server in its account %s: %v", account, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

func testUserOf(account string) string { return "test-" + account }

func startNewServer(t *testing.T) *newServer {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	rendered, err := os.ReadFile(renderedNewServer)
	if err != nil {
		t.Fatal(err)
	}
	text := string(rendered)
	for pattern, key := range map[string]string{
		`auth_users: \["(U[A-Z2-7]{55})"\]`: keys.ServicePublic,
		`issuer: "(A[A-Z2-7]{55})"`:         keys.IssuerPublic,
		`xkey: "(X[A-Z2-7]{55})"`:           keys.XKeyPublic,
	} {
		found := regexp.MustCompile(pattern).FindStringSubmatch(text)
		if found == nil {
			t.Fatalf("%s holds no key of the form %s", renderedNewServer, pattern)
		}
		text = strings.ReplaceAll(text, found[1], key)
	}
	options, err := natsserver.ProcessConfigFile(writeFile(t, "nats.conf", text))
	if err != nil {
		t.Fatalf("read the configuration of the new servers: %v", err)
	}
	options.Host, options.Port, options.NoSigs = testport.LoopbackIP().String(), natsserver.RANDOM_PORT, true
	options.JetStream, options.StoreDir = true, t.TempDir()
	for _, account := range options.Accounts {
		user := testUserOf(account.Name)
		options.Users = append(options.Users, &natsserver.User{Username: user, Password: user, Account: account})
		options.AuthCallout.AuthUsers = append(options.AuthCallout.AuthUsers, user)
	}
	running, _ := testnats.StartOptions(t, options)
	s := &newServer{url: running.ClientURL()}
	s.makeStores(t)
	s.startAuthService(t, keys)
	return s
}

func (s *newServer) makeStores(t *testing.T) {
	t.Helper()
	declared := map[string]topology.Store{}
	for _, store := range topology.Declared() {
		declared[store.Name()] = store
	}
	for _, account := range reviewed.Native().Accounts {
		if len(account.Stores) == 0 {
			continue
		}
		conn := s.in(t, account.Name)
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		for _, store := range account.Stores {
			config := natsgo.StreamConfig{AllowDirect: true}
			known, found := declared[store.Stream]
			if found {
				config = known.Config()
			} else if strings.HasPrefix(store.Stream, "KV_") {
				config.AllowRollup, config.DenyDelete, config.MaxMsgsPerSubject = true, true, 1
			}
			config.Name, config.Subjects, config.Replicas, config.MaxBytes = store.Stream, store.Subjects, 1, -1
			config.Metadata = map[string]string{bus.StreamIDMetadataKey: uuid.NewString()}
			testnats.CreateStreamOn(t, conn, config)
			for _, consumer := range known.Consumers {
				consumer.Config.Replicas = 1
				if _, err := js.AddConsumer(store.Stream, &consumer.Config); err != nil {
					t.Fatalf("make the consumer %s of %s: %v", consumer.Config.Durable, store.Stream, err)
				}
			}
			s.stores = append(s.stores, store.Stream)
		}
	}
}

func (s *newServer) startAuthService(t *testing.T, keys testnats.CalloutKeys) {
	t.Helper()
	services, err := config.ParseNATSServices("dispatch/"+rightMachine+"/*="+rightAccount+" role-service/-/*="+roleServiceAccount, identityboot.Settings{})
	if err != nil {
		t.Fatalf("read the services that sign in at the new servers: %v", err)
	}
	protected, err := calloutinventory.Of(services, nil)
	if err != nil {
		t.Fatalf("read the protected consumers: %v", err)
	}
	log := &logtest.Buffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the auth service wrote:\n%s", log)
		}
	})
	service, err := natscallout.StartDeciding(t.Context(), natscallout.Settings{
		URLs:     []string{s.url},
		SeedFile: writeFile(t, "service.seed", keys.ServiceSeed), IssuerSeedFile: writeFile(t, "issuer.seed", keys.IssuerSeed),
		XKeySeedFile: writeFile(t, "xkey.seed", keys.XKeySeed), Services: services, Protected: protected,
	}, natscallout.Deps{
		ServiceToken: func(_ context.Context, raw string) (identity.Caller, error) {
			account, known := map[string]string{dispatchToken: rightAccount, roleServiceToken: roleServiceAccount}[raw]
			if !known {
				return identity.Caller{}, errors.New("no platform token of this test")
			}
			now := time.Now()
			return identity.Caller{Account: identity.Account{Kind: "kubernetes", Address: account}, IssuedAt: now, Expiry: now.Add(50 * time.Minute)}, nil
		},
		Log: slog.New(slog.NewTextHandler(log, nil)), NeedsLayout: true, StreamsOperatorMade: true,
	}, natscallout.Decide)
	if err != nil {
		t.Fatalf("start the auth service of the new servers: %v", err)
	}
	t.Cleanup(service.Close)
	if err := service.Ready(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the auth service of the new servers: %v", err)
	}
}

func (s *newServer) startRoleService(t *testing.T) *natsgo.Conn {
	t.Helper()
	_, storesURL := testnats.Start(t)
	stores := testnats.Connect(t, storesURL)
	js, err := stores.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := rolestoretest.ProvisionOn(js); err != nil {
		t.Fatalf("make the role service's stores: %v", err)
	}
	rolestoretest.Private(t, stores)
	rolestoretest.Serve(t, stores, roles.Group{Side: roles.GroupService}, roles.Group{Side: roles.GroupService})

	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	log := &logtest.Buffer{}
	ctx, stop := context.WithCancel(context.WithoutCancel(t.Context()))
	ended := make(chan error, 1)
	go func() {
		ended <- server.RunOn(ctx, listener, &server.Shifts{
			Calls: func() (*natsgo.Conn, error) {
				return natsgo.Connect(s.url, natsgo.NoReconnect(), natsgo.UserInfo(natscred.RoleServiceUser, roleServiceToken),
					natsgo.CustomInboxPrefix(natsgrant.RoleServiceInbox))
			},
			Stores: func() (*natsgo.Conn, error) { return natsgo.Connect(storesURL, natsgo.NoReconnect()) },
			Open:   rolestore.Open,
			Left: func(ctx context.Context, conn *natsgo.Conn) (time.Duration, error) {
				_, err := conn.RequestWithContext(ctx, natsgrant.LoginSubject, nil)
				return time.Hour, err
			},
		}, slog.New(slog.NewJSONHandler(log, nil)))
	}()
	t.Cleanup(func() {
		stop()
		if err := testwait.Receive(t, "the role service to stop", ended); err != nil {
			t.Errorf("the role service ended with %v", err)
		}
		if t.Failed() {
			t.Logf("the role service wrote:\n%s", log)
		}
	})
	testwait.Until(t, "the role service to be ready", func() (string, bool) {
		answer, err := http.Get("http://" + listener.Addr().String() + "/readyz")
		if err != nil {
			return err.Error(), false
		}
		_ = answer.Body.Close()
		return answer.Status, answer.StatusCode == http.StatusOK
	})
	return stores
}

func (s *newServer) claimRole(t *testing.T, stores *natsgo.Conn, session, project, role string) {
	t.Helper()
	ctx := testwait.Context(t)
	const process = "process-1"
	for _, conn := range []*natsgo.Conn{stores, s.in(t, natslayout.StoreAccount)} {
		if _, err := presence.Write(ctx, conn, session, native.Presence{
			SessionID: session, ClientInstanceID: process, Plugin: "test", PluginVersion: "1", MachineID: "machine", Host: "host", Dir: "/", Title: "agent",
			Capabilities: []string{"steer"},
		}); err != nil {
			t.Fatalf("write the presence of %s: %v", session, err)
		}
	}
	scope := native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{project}, OnBehalfOf: "person:alice@example.com"}
	contextID, err := scope.ContextID(session)
	if err != nil {
		t.Fatal(err)
	}
	subject, err := native.RoleCallSubject(native.RoleCallVerbClaim, session, contextID)
	if err != nil {
		t.Fatal(err)
	}
	replies, err := native.RoleServiceReplyPrefix(native.RoleCallerSession, session, contextID)
	if err != nil {
		t.Fatal(err)
	}
	authority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &scope})
	if err != nil {
		t.Fatal(err)
	}
	request, err := native.EncodeRoleClaimRequest(native.RoleClaimRequest{Role: role, Project: project, ClientInstanceID: process, Mode: native.RoleClaimModeSoft})
	if err != nil {
		t.Fatal(err)
	}
	conn := s.in(t, natslayout.SessionAccount, natsgo.CustomInboxPrefix(replies))
	testwait.Until(t, "the role service to give "+session+" the role "+role, func() (string, bool) {
		answered, err := conn.RequestMsg(&natsgo.Msg{Subject: subject, Data: request, Header: natsgo.Header{rolecaller.AuthorityHeader: {string(authority)}}}, 5*time.Second)
		if err != nil {
			return subject + ": " + err.Error(), false
		}
		answer, err := native.DecodeRoleClaimAnswer(answered.Data)
		return fmt.Sprintf("%+v, %v", answer, err), err == nil && answer.Result == native.RoleClaimResultHeld
	})
}

func roleMailHolding(t *testing.T, stores *natsgo.Conn, text string) int {
	t.Helper()
	js, err := stores.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(native.RoleMailboxStream)
	if err != nil {
		t.Fatalf("read the role service's mail: %v", err)
	}
	found := 0
	for sequence := info.State.FirstSeq; sequence <= info.State.LastSeq; sequence++ {
		stored, err := js.GetMsg(native.RoleMailboxStream, sequence)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatalf("read message %d of the role service's mail: %v", sequence, err)
		}
		if strings.Contains(string(stored.Data), text) {
			found++
		}
	}
	return found
}

// TestDispatchSendsToRolesWithoutTheOldStores runs Dispatch on a server with the accounts and the stores of the
// layout native, which has neither of the buckets in which the listeners keep who holds a role and which session
// runs. The role service takes its calls there and keeps its stores on a server of its own, since it opens a
// stream that the layout does not place.
func TestDispatchSendsToRolesWithoutTheOldStores(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	servers := startNewServer(t)
	for _, old := range []string{bus.RoleClaimBucket, bus.SessionBucket} {
		if slices.Contains(servers.stores, "KV_"+old) {
			t.Fatalf("the layout native places the bucket %s", old)
		}
	}
	stores := servers.startRoleService(t)
	project := uniqueProjectKey(t, "NEW")
	roleOf := func(name string) string { return "legion-" + strings.ToLower(project) + "-" + name }
	servers.claimRole(t, stores, "ses_holder", project, roleOf("reviewer"))

	database := storetest.Open(t)
	p := startTaggedRole(t, database, "new-servers", "", dispatchOptions{
		NATSURL: servers.url, SkipProvision: true,
		Env: map[string]string{
			"NATS_SERVICE_TOKEN_FILE":     writeFile(t, "nats-token", dispatchToken+"\n"),
			"ENVOY_STREAMS_OPERATOR_MADE": "1",
			roleDeliverySetting:           roleDeliveryService,
			sessionDeliverySetting:        sessionDeliveryEnvoy,
			machineIDSetting:              rightMachine,
		},
	})
	p.waitHealthy(t)
	waitReadyz(t, p)

	p.createProject(t, project, "On the new servers")
	type written struct{ text, query, settled string }
	const (
		ofComment = `select case when published_at is null then 'pending' else 'published' end, attempt_count, publish_error from event_delivery
			where type = 'comment.created' and strpos(payload::text, $1) > 0`
		ofPost = `select i.state, i.attempt_count, i.last_error from delivery_intents i join comments c on c.id = i.post_id where c.body = $1`
	)
	var writes []written
	askRecipients := asUser(dispatchTestLogin)
	askRecipients.Set("Prefer", routing.RecipientPreference)
	for _, role := range []struct{ name, recipient, settled string }{
		{"reviewer", `"state":"routed","session_id":"ses_holder"`, "sent"},
		{"nobody", `"state":"will_keep"`, "queued"},
	} {
		issue, _ := p.createIssueIn(t, project, "For the role "+role.name, "Text.")
		path, target := "/api/v1/issues/"+issue, "role:"+roleOf(role.name)
		byPerson, byAgent, toRole := "A person writes to "+role.name, "An agent writes to "+role.name, "A message for "+role.name
		p.call(t, http.MethodPatch, path, fmt.Sprintf(`{"route":%q}`, target), http.StatusOK)
		answer := p.send(t, http.MethodPost, path+"/comments", fmt.Sprintf(`{"body":%q}`, byPerson), askRecipients)
		var named struct {
			Recipients model.WriteRecipients `json:"write_recipients"`
		}
		if err := json.Unmarshal(answer.body, &named); err != nil || answer.status != http.StatusCreated {
			t.Fatalf("the person's comment: %v: %s", err, answer)
		}
		if got, want := censusBody(t, named.Recipients.Items), fmt.Sprintf(`[{"kind":"role","id":%q,%s}]`, roleOf(role.name), role.recipient); got != want {
			t.Errorf("the API names the recipients %s of the person's comment, want %s", got, want)
		}
		if answer := p.send(t, http.MethodPost, path+"/comments",
			fmt.Sprintf(`{"body":%q,"mentions":[{"target":%q}],"actor":{"kind":"session","id":"ses_writer"}}`, byAgent, target), agentBearer()); answer.status != http.StatusCreated {
			t.Fatalf("the agent's comment: %s", answer)
		}
		p.call(t, http.MethodPost, path+"/messages", fmt.Sprintf(`{"body":%q,"target":%q,"delivery":"steer"}`, toRole, target), http.StatusCreated)
		writes = append(writes, written{byPerson, ofComment, "published"}, written{byAgent, ofComment, "published"},
			written{byAgent, ofPost, role.settled}, written{toRole, ofPost, role.settled})
	}

	waitForEveryEventPublished(t, database)
	for _, write := range writes {
		type delivery struct {
			state    string
			failures int
			lastSaid string
		}
		got := testwait.Until(t, fmt.Sprintf("%q to leave Dispatch", write.text), func() (read delivery, settled bool) {
			var said *string
			if err := database.Pool.QueryRow(testwait.ReadingContext(t), write.query, write.text).Scan(&read.state, &read.failures, &said); err != nil {
				t.Fatalf("read the delivery of %q: %v", write.text, err)
			}
			read.lastSaid = *cmp.Or(said, new(string))
			return read, read.state != "pending"
		})
		if want := (delivery{state: write.settled}); got != want {
			t.Errorf("the delivery of %q is %+v, want %+v: stored at the first try", write.text, got, want)
		}
		if copies := roleMailHolding(t, stores, write.text); copies != 1 {
			t.Errorf("the role service stored %q %d times, want once", write.text, copies)
		}
	}
	for _, line := range p.serverLines() {
		if slices.ContainsFunc([]string{bus.RoleClaimBucket, bus.SessionBucket, "controller claim watch"}, func(old string) bool { return strings.Contains(line.Raw, old) }) {
			t.Errorf("Dispatch wrote a line about a store that the servers lack: %s", line.Raw)
		}
	}
}
