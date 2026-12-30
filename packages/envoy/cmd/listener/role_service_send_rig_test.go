package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nats.go/micro"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolelease"
)

type roleServiceCall struct {
	caller  native.RoleServiceCaller
	request native.RoleSendRequest
}

type roleServiceRig struct {
	machine  string
	adminURL string
	owner    listenerDeliveryHarness
	deps     *listenerDeps
	handler  http.Handler
	broker   *ciphertokentest.StubBroker
	caller   *ciphertokentest.Caller
	calls    chan roleServiceCall
}

func calloutGrant(t *testing.T, kind config.NATSServiceKind, machine string) natsgrant.Permissions {
	t.Helper()
	const account = "system:serviceaccount:example-ns:example-listener"
	services, err := config.ParseNATSServices(string(kind)+"/"+machine+"/*="+account, boot.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	decision, err := natscallout.Decide(t.Context(), natscallout.Deps{
		ServiceToken: func(context.Context, string) (identity.Caller, error) {
			return identity.Caller{Account: services[0].Account, IssuedAt: now, Expiry: now.Add(time.Hour)}, nil
		},
	}, services, natscallout.Request{User: natscred.ServiceUser, Password: "example-token"})
	if err != nil {
		t.Fatal(err)
	}
	return decision.Grant
}

func newRoleServiceRig(t *testing.T, kind config.NATSServiceKind, cutover bool) *roleServiceRig {
	t.Helper()
	r := &roleServiceRig{machine: "example." + string(kind), calls: make(chan roleServiceCall, 16)}
	grant := calloutGrant(t, kind, r.machine)
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	r.adminURL = server.AdminURL
	bustest.ProvisionURL(t, r.adminURL, 1)
	owner := setupPublishTestClientOn(t, r.adminURL, bus.WithEnvironment(testnats.SeedOnly("")))
	r.owner = newListenerDeliveryHarnessOn(t, owner)
	client, err := bus.Connect([]string{server.URL()}, heldClient(t, bus.WithReplicas(1), bus.WithName(r.machine), bus.WithEnvironment(testnats.SeedOnly(seed)))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	harness := newListenerDeliveryHarnessOn(t, client)
	harness.config.machineID = r.machine
	harness.config.roleControlCutover = cutover
	r.deps = harness.publishDeps(t)
	r.deps.roleControlCutover = cutover
	r.deps.dispatchListener = kind == config.NATSDispatch

	r.broker, r.caller = ciphertokentest.NewStubBroker(t), ciphertokentest.NewCaller(t)
	account := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(account, []byte("listener-account-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tokens := newBrokerTokens(listenerBrokerConfig{BrokerURL: r.broker.Server.URL, AccountTokenFile: account, Origin: listenerBrokerOrigin})
	if err := tokens.open(t.Context(), client.Conn, 1, withSpentProofRequestWait(untilGiveUp(t))); err != nil {
		t.Fatal(err)
	}
	logger := logging.New("role-service-rig")
	routes := http.NewServeMux()
	routes.HandleFunc(publishRoute, publishHandler(r.deps, logger))
	routes.HandleFunc(sendRoute, sendHandler(r.deps, logger))
	r.handler = apiAuth(listenerAPIAuth{brokers: tokens, logger: logger}, routes)
	return r
}

func (r *roleServiceRig) admit(answer ciphertoken.Introspection, scope string, projects ...string) (token string) {
	token = "access-token-of-" + answer.Session
	answer.ProjectScope, answer.Projects = scope, projects
	r.broker.Says(token, answer)
	return token
}

func (r *roleServiceRig) publish(t *testing.T, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	r.handler.ServeHTTP(recorder, brokerTokenRequest(t, r.caller, http.MethodPost, publishRoute, token, body))
	return recorder
}

func (r *roleServiceRig) answeredCall(t *testing.T) roleServiceCall {
	t.Helper()
	select {
	case call := <-r.calls:
		return call
	default:
		t.Fatal("the publish was answered and the role service was asked for nothing")
		return roleServiceCall{}
	}
}

func (r *roleServiceRig) noCall(t *testing.T) {
	t.Helper()
	select {
	case call := <-r.calls:
		t.Fatalf("the role service was asked to send %+v", call)
	default:
	}
}

func (r *roleServiceRig) nothingStored(t *testing.T, subjects ...string) {
	t.Helper()
	for _, subject := range subjects {
		if stored, err := r.owner.client.LastStoredMessage(testwait.Context(t), subject); !errors.Is(err, nats.ErrMsgNotFound) {
			t.Fatalf("%s holds %s at %d (%v), want nothing", subject, stored.Data, stored.Sequence, err)
		}
	}
}

type servingRoleGeneration struct{}

func (servingRoleGeneration) State() (generation.Result, bool) {
	return generation.Result{Answer: rolelease.StartServe, Copy: rolelease.GenerationCopy{
		Body: rolelease.GenerationBody{Generation: 1, State: rolelease.GenerationServing}, Token: "serving-role-lease",
	}}, true
}

func (servingRoleGeneration) RightToAnswer(context.Context, generation.Result, uint64) (rolelease.RightToAnswer, error) {
	return rolelease.AnswerPermitted, nil
}

type noRolePresence struct{}

func (noRolePresence) Read(context.Context, string, string) (rolelease.PresenceRecord, error) {
	return rolelease.PresenceRecord{}, rolelease.ErrNotFound
}

func (r *roleServiceRig) serve(t *testing.T) {
	t.Helper()
	provisionServingRoleLease(t, r.adminURL)
	ctx := testwait.Context(t)
	storage := testnats.Connect(t, r.adminURL, nats.NoReconnect(), nats.ReconnectBufSize(-1), nats.CustomInboxPrefix(natsgrant.RoleStorageInbox))
	t.Cleanup(storage.Close)
	js, err := jetstream.New(storage)
	if err != nil {
		t.Fatal(err)
	}
	leases, err := js.Stream(ctx, "KV_"+rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	leaseConfig := leases.CachedInfo().Config
	leaseConfig.AllowAtomicPublish = true
	if _, err := js.UpdateStream(ctx, leaseConfig); err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name: native.MailboxStream, Subjects: []string{native.RoleMailboxPrefix + ">"}, Storage: jetstream.MemoryStorage,
		AllowMsgTTL: true, MaxBytes: 1 << 20, Metadata: map[string]string{bus.StreamIDMetadataKey: "0123456789abcdef0123456789abcdef"},
	}); err != nil {
		t.Fatal(err)
	}
	store, err := jsstore.NewBucket(ctx, storage, rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	mailbox, err := jsstore.NewMailbox(ctx, storage, native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	notifications, err := jsstore.NewMailbox(ctx, storage, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	forward, err := rolelease.StartForward(1, time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Apply(ctx, *forward); err != nil {
		t.Fatal(err)
	}
	cfg := r.owner.config
	cfg.roleControlCutover = true
	clk := clocktest.New(time.Now())
	cfg.clock, cfg.now = clk, clk.Now
	holder := executorHolderPolicy(r.owner.client, cfg)
	engine, err := roleservice.New(roleservice.Config{
		Attempt: ctx, Generation: servingRoleGeneration{}, Store: store, Mailbox: mailbox, Notifications: notifications,
		Presence: noRolePresence{}, Clock: clock.Real(),
		Legacy: func(ctx context.Context, role string) (*rolelease.HolderSnapshot, error) {
			resolved, err := holder(ctx, role)
			if err != nil || resolved.State == roles.Unclaimed {
				return nil, err
			}
			return &rolelease.HolderSnapshot{Session: resolved.Holder, Process: resolved.HolderClientInstanceID, State: rolelease.HolderState(resolved.HolderState)}, nil
		},
		Budget: func(context.Context, string) (bool, time.Duration, error) { return true, 0, nil },
		Execute: func(ctx context.Context, action native.RoleExecuteRequest) error {
			body, err := native.EncodeRoleExecuteRequest(action)
			if err != nil {
				return err
			}
			reply, err := bus.RequestConfirmedOnConn(ctx, storage, native.RoleExecuteSubject, body)
			if err != nil {
				return err
			}
			if len(reply.Data) != 0 || reply.Header.Get("Status") != "" {
				return errors.New("the executor answered " + reply.Header.Get("Status") + string(reply.Data))
			}
			return nil
		},
		Wake: func(context.Context, rolelease.SendRecord) (string, []byte, error) {
			return bus.LegionWakeTopic, []byte(`{"wake":true}`), nil
		},
		StoreTimeout: time.Second, LegacyRoleRoute: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.respond(t, func(caller native.RoleServiceCaller, verified native.VerifiedDelegatedCaller, request native.RoleSendRequest) (native.RoleSendAnswer, error) {
		return engine.HandleSend(ctx, roleservice.Caller{Outer: caller, Effective: verified}, request)
	}, func(caller native.RoleServiceCaller, verified native.VerifiedDelegatedCaller, request native.RoleCompletionRequest) (native.RoleCompletionAnswer, error) {
		return engine.HandleCompletion(ctx, roleservice.Caller{Outer: caller, Effective: verified}, request)
	})
	(&executorRetainedRig{uri: r.adminURL, harness: r.owner, cfg: cfg, clock: clk}).executor(t, nil)
}

type roleSendAnswerer func(native.RoleServiceCaller, native.VerifiedDelegatedCaller, native.RoleSendRequest) (native.RoleSendAnswer, error)

type roleCompletionAnswerer func(native.RoleServiceCaller, native.VerifiedDelegatedCaller, native.RoleCompletionRequest) (native.RoleCompletionAnswer, error)

func (r *roleServiceRig) respond(t *testing.T, send roleSendAnswerer, complete roleCompletionAnswerer) {
	t.Helper()
	conn := testnats.Connect(t, r.adminURL)
	t.Cleanup(conn.Close)
	service, err := micro.AddService(conn, micro.Config{Name: native.RoleServiceName, Version: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Stop() })
	answered := func(request micro.Request, body []byte, err error) {
		var refused *roleservice.RequestError
		switch {
		case errors.As(err, &refused):
			_ = request.Error(strconv.Itoa(refused.Status), refused.Message, nil)
		case err != nil:
			_ = request.Error("503", err.Error(), nil)
		default:
			_ = request.Respond(body)
		}
	}
	endpoint := func(name string, handle func(native.RoleServiceCaller, micro.Request)) {
		if err := service.AddEndpoint(name, micro.HandlerFunc(func(request micro.Request) {
			verb, caller, ok := native.ParseRoleServiceSubject(request.Subject())
			if !ok || verb != name || !native.ValidRoleServiceReply(request.Reply(), caller) {
				return
			}
			handle(caller, request)
		}), micro.WithEndpointSubject(native.RoleServicePrefix+name+".>")); err != nil {
			t.Fatal(err)
		}
	}
	endpoint(native.RoleSendVerb, func(caller native.RoleServiceCaller, request micro.Request) {
		sent, err := native.DecodeRoleSendRequest(request.Data())
		if err != nil {
			_ = request.Error("400", err.Error(), nil)
			return
		}
		r.calls <- roleServiceCall{caller: caller, request: sent}
		verified, err := native.ValidateRoleAuthority(caller, sent.Authority, nil)
		if err != nil {
			_ = request.Error("403", err.Error(), nil)
			return
		}
		answer, err := send(caller, verified, sent)
		if err != nil {
			answered(request, nil, err)
			return
		}
		body, err := native.EncodeRoleSendAnswer(answer)
		answered(request, body, err)
	})
	if complete != nil {
		endpoint(native.RoleCompleteVerb, func(caller native.RoleServiceCaller, request micro.Request) {
			completion, err := native.DecodeRoleCompletionRequest(request.Data())
			if err != nil {
				answered(request, nil, err)
				return
			}
			verified, err := native.ValidateRoleAuthority(caller, completion.Authority, nil)
			if err != nil {
				answered(request, nil, err)
				return
			}
			answer, err := complete(caller, verified, completion)
			if err != nil {
				answered(request, nil, err)
				return
			}
			body, err := native.EncodeRoleCompletionAnswer(answer)
			answered(request, body, err)
		})
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
}

func roleServiceBody(t *testing.T, fields map[string]any) string {
	t.Helper()
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}
