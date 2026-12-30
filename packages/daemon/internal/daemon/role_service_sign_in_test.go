package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolecaller"
	"github.com/sjawhar/envoy/testnatscallout"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	signInProject     = "CAPTURE"
	signInToken       = "capture"
	signInServed      = "legion-capture-capture-1-architect"
	signInMachine     = "example-hub"
	signInWideAccount = "system:serviceaccount:legion-example:legion-daemon-of-every-project"
	signInRoleService = "system:serviceaccount:legion-example:envoy-role-service"
	signInListener    = "system:serviceaccount:legion-example:envoy-listener"
	signInShared      = "the-token-that-every-caller-shares"
)

type signInRig struct {
	project  string
	hub      *testnatscallout.Hub
	admin    *nats.Conn
	stream   jetstream.JetStream
	listener *idleRigListener
	holders  int
}

func newSignInRig(t *testing.T) *signInRig {
	t.Helper()
	return newSignInRigFor(t, signInProject, nil, signInServed)
}

func newSignInRigFor(t *testing.T, project string, broker *ciphertest.Rig, served ...string) *signInRig {
	t.Helper()
	hub := testnatscallout.Start(t, strings.Join([]string{
		"daemon/-/-=" + tokenAccount, "daemon/-/*=" + signInWideAccount,
		"role-service/-/*=" + signInRoleService, "role-storage/-/*=" + signInRoleService,
		"listener/" + signInMachine + "/*=" + signInListener,
	}, " "), readServiceToken, testnatscallout.DaemonProjects(tokenAccount, project))
	r := &signInRig{project: project, hub: hub, admin: hub.Admin(t)}
	err := envoybustest.Provision(r.admin, 1)
	if err != nil {
		t.Fatalf("give the hub the buckets that a listener copies: %v", err)
	}
	hub.ProvisionRoleStores(t, r.admin, project, served...)
	if r.stream, err = jetstream.New(r.admin); err != nil {
		t.Fatal(err)
	}
	row, err := os.ReadFile("testdata/role-service-daemon-row.json")
	if err != nil {
		t.Fatal(err)
	}
	row = []byte(strings.NewReplacer(signInProject, project, signInToken, strings.ToLower(project)).Replace(string(row)))
	free, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("find a free port for the role service: %v", err)
	}
	address := free.Addr().String()
	_ = free.Close()
	service := exec.CommandContext(t.Context(), testbuild.EnvoyBinary(t, "./cmd/role-service"))
	logs := &syncBuffer{}
	service.Stdout, service.Stderr = logs, logs
	service.Env = []string{
		"NATS_URLS=" + hub.URL(), natscred.ServiceTokenFileEnvVar + "=" + r.token(t, signInRoleService),
		"ENVOY_ROLE_LISTEN_ADDR=" + address,
		"ENVOY_ROLE_TRUSTED_SCOPES=[" + string(row) + "]",
	}
	if err := service.Start(); err != nil {
		t.Fatalf("start the role service: %v", err)
	}
	t.Cleanup(func() {
		_ = service.Process.Kill()
		_ = service.Wait()
		if t.Failed() {
			t.Logf("the role service logged:\n%s\nthe auth service logged:\n%s", logs, hub.ServiceLog())
		}
	})
	listenerSocket, listenerPort := heldSocket(t)
	env := []string{natscred.ServiceTokenFileEnvVar + "=" + r.token(t, signInListener), "ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION=1"}
	if broker != nil {
		env = append(env, "ENVOY_API_TOKEN="+signInShared, "ENVOY_AGENT_SECRETS_URL="+broker.URL,
			"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+tokenFile(t, broker.ListenerToken), "ENVOY_PUBLIC_URL=http://127.0.0.1:"+strconv.Itoa(listenerPort))
	}
	r.listener = startProvisionedListener(t, hub.URL(), signInMachine, listenerSocket, listenerPort, env...)
	if broker != nil {
		r.listener.bearer = signInShared
	}
	testwait.Eventually(t, "the role service to be ready", func() bool {
		response, err := http.Get("http://" + address + "/readyz")
		if err != nil {
			return false
		}
		_ = response.Body.Close()
		return response.StatusCode == http.StatusOK
	})
	return r
}

func (r *signInRig) token(t *testing.T, account string) string {
	t.Helper()
	return tokenFile(t, testnkeys.ServiceToken(account, time.Now().Add(time.Hour)))
}

func (r *signInRig) daemon(t *testing.T, account string, scoped bool) *nats.Conn {
	t.Helper()
	cfg := config.Config{Project: r.project, NatsURLs: []string{r.hub.URL()}, ScopedNATSIntake: scoped}
	credential, err := natsauth.DaemonCredential("", r.token(t, account), cfg.NatsURLs, "", lookup(nil))
	if err != nil {
		t.Fatal(err)
	}
	nc, err := chooseNATSConnection(credential, "")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := (&workflowRuntime{log: quietLogger()}).dial(cfg, nc, natsauth.ConnectionName("legion-daemon "+r.project, "test"))
	if err != nil {
		t.Fatalf("sign the daemon in: %v\n%s", err, r.hub.ServiceLog())
	}
	t.Cleanup(conn.Close)
	return conn
}

func (r *signInRig) holds(t *testing.T, role string) string {
	t.Helper()
	r.holders++
	session := "ses_holder_" + strconv.Itoa(r.holders)
	if _, err := r.admin.Subscribe(idleRigDeliverSubjectPrefix+session, func(msg *nats.Msg) { _ = msg.Respond([]byte(idleRigRelayDone)) }); err != nil {
		t.Fatal(err)
	}
	if err := r.admin.Flush(); err != nil {
		t.Fatal(err)
	}
	for _, call := range []struct {
		path string
		body map[string]any
	}{
		{"/v1/interests/subscribe", map[string]any{"session_id": session, "topics": []string{}, "self_subscribed": true, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}}},
		{"/v1/roles/set", map[string]any{"session_id": session, "role": role}},
	} {
		if status, body := r.listener.call(call.path, call.body); status != http.StatusOK {
			t.Fatalf("%s of %s = %d %s", call.path, session, status, body)
		}
	}
	return session
}

func (r *signInRig) callerOf(t *testing.T, session string) (scope native.CanonicalScope, contextID string) {
	t.Helper()
	scope = native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{r.project}, Owner: "owner-1", OnBehalfOf: "person:ada@example.com"}
	contextID, err := scope.ContextID(session)
	if err != nil {
		t.Fatal(err)
	}
	return scope, contextID
}

func (r *signInRig) calls(t *testing.T, session, verb string, request []byte) []byte {
	t.Helper()
	scope, contextID := r.callerOf(t, session)
	subject, err := native.RoleCallSubject(verb, session, contextID)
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
	answers, err := r.admin.SubscribeSync(replies + "." + verb)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = answers.Unsubscribe() }()
	var said []byte
	testwait.Eventually(t, "the role service to answer the "+verb+" of "+session, func() bool {
		if err := r.admin.PublishMsg(&nats.Msg{Subject: subject, Reply: answers.Subject, Header: nats.Header{rolecaller.AuthorityHeader: {string(authority)}}, Data: request}); err != nil {
			t.Fatal(err)
		}
		message, err := answers.NextMsg(2 * time.Second)
		if err != nil {
			return false
		}
		said = message.Data
		return true
	})
	return said
}

func (r *signInRig) claims(t *testing.T, role string) (session string, epoch uint64) {
	t.Helper()
	r.holders++
	session = "ses_claims_" + strconv.Itoa(r.holders)
	const process = "process-1"
	request, err := native.EncodeRoleClaimRequest(native.RoleClaimRequest{Role: role, Project: r.project, ClientInstanceID: process, Mode: native.RoleClaimModeSoft})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := presence.Write(t.Context(), r.admin, session, native.Presence{SessionID: session, ClientInstanceID: process,
		Plugin: "example", PluginVersion: "1", MachineID: signInMachine, Host: "example", Dir: "/", Title: "example"}); err != nil {
		t.Fatalf("say that %s is live: %v", session, err)
	}
	testwait.Eventually(t, "the role service to give "+role+" to "+session, func() bool {
		said := r.calls(t, session, native.RoleCallVerbClaim, request)
		answer, err := native.DecodeRoleClaimAnswer(said)
		if err != nil || answer.Result == native.RoleClaimResultRefused {
			t.Fatalf("%s claims %s and hears %q: %+v, %v", session, role, said, answer, err)
		}
		epoch = answer.HolderEpoch
		return answer.Result == native.RoleClaimResultHeld
	})
	return session, epoch
}

func (r *signInRig) silences(t *testing.T, session string) {
	t.Helper()
	sessions, err := r.stream.KeyValue(t.Context(), "envoy_sessions")
	if err != nil {
		t.Fatal(err)
	}
	entry, err := sessions.Get(t.Context(), session)
	if err != nil {
		t.Fatal(err)
	}
	var registration map[string]json.RawMessage
	if err := json.Unmarshal(entry.Value(), &registration); err != nil {
		t.Fatal(err)
	}
	registration["updated_at"] = json.RawMessage(strconv.FormatInt(time.Now().Add(-10*time.Minute).UnixMilli(), 10))
	aged, err := json.Marshal(registration)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sessions.Update(t.Context(), session, aged, entry.Revision()); err != nil {
		t.Fatal(err)
	}
}

func (r *signInRig) stored(t *testing.T, text string) int {
	t.Helper()
	return r.storedIn(t, "ENVOY_NOTIFICATIONS", text)
}

func (r *signInRig) storedIn(t *testing.T, name, text string) int {
	t.Helper()
	stream, err := r.stream.Stream(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	info, err := stream.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for sequence := max(info.State.FirstSeq, 1); sequence <= info.State.LastSeq; sequence++ {
		message, err := stream.GetMsg(t.Context(), sequence)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(message.Data), text) {
			count++
		}
	}
	return count
}

func TestAMessageSentAgainTheOtherWayReachesItsHolderOnce(t *testing.T) {
	t.Parallel()
	broker := newBrokerRig(t)
	r := newSignInRigFor(t, ciphertest.ExchangeProject, broker)
	conn := r.daemon(t, tokenAccount, true)
	service, err := notify.NewRoleService(r.project, func() *nats.Conn { return conn })
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Project: r.project, EnvoyURL: r.listener.url, Runtime: config.Runtime{Name: "kubernetes",
		Kubernetes: &config.Kubernetes{AgentSecrets: &config.AgentSecretsConfig{ExchangeAudience: "https://broker.example"}}}}
	getenv := getenvOf(map[string]string{cipherclient.BrokerURLVar: broker.URL, cipherclient.IdentityVar: cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: tokenFile(t, broker.MintSubjectToken(t, ciphertest.DaemonExchangeAccount, "the-daemons-pod"))})
	settled, err := settleCredentials(t.Context(), cfg, "", "", contractDeclarationEvery, getenv, quietLogger())
	if err != nil {
		t.Fatalf("settle the credentials of a daemon with a broker token: %v", err)
	}
	pool := isolatedOutboxPool(t)
	issue := 0
	for token, credential := range map[string]listenerCredential{"the shared token": {bearer: signInShared}, "the daemon's broker token": settled.listener} {
		for _, serviceFirst := range []bool{true, false} {
			issue++
			role := fmt.Sprintf("legion-%s-%s-%d-implementer", strings.ToLower(r.project), strings.ToLower(r.project), issue)
			key := fmt.Sprintf("legion-outbox:%d:1", issue)
			t.Run(fmt.Sprintf("%s at the listener, first to the role service: %t", token, serviceFirst), func(t *testing.T) {
				session, text := r.holds(t, role), "words for "+role
				ways := []plan{{listener: credential, roleService: service}, {listener: credential}}
				if !serviceFirst {
					slices.Reverse(ways)
				}
				for attempt, way := range ways {
					taken, err := way.roles(r.listener.url, pool, quietLogger()).Publish(t.Context(), notify.RoleTopicPrefix+role, text, map[string]string{"kind": "example"}, key)
					if err != nil || taken.Kept || taken.Holder != session {
						t.Fatalf("attempt %d = %+v, %v; want the message with %s", attempt+1, taken, err, session)
					}
				}
				if n := r.stored(t, text); n != 1 {
					t.Fatalf("the stream holds the message %d times, want one copy for its holder", n)
				}
			})
		}
	}
}

func TestADaemonSignsInWithTheRightsOfItsOwnProjectAlone(t *testing.T) {
	t.Parallel()
	r := newSignInRig(t)
	conn := r.daemon(t, tokenAccount, true)
	service, err := notify.NewRoleService(signInProject, func() *nats.Conn { return conn })
	if err != nil {
		t.Fatal(err)
	}
	role := func(name string) string { return "legion-" + signInToken + "-capture-1-" + name }
	send := func(t *testing.T, service *notify.RoleServiceClient, role string) (notify.Published, error) {
		t.Helper()
		return service.Publish(t.Context(), notify.RoleTopicPrefix+role, "words for "+role, map[string]string{"kind": "example"}, "legion-outbox:"+role)
	}

	t.Run("a role with a live holder", func(t *testing.T) {
		session := r.holds(t, role("implementer"))
		if taken, err := send(t, service, role("implementer")); err != nil || taken.Kept || taken.Holder != session {
			t.Fatalf("the send = %+v, %v; want it delivered to %s", taken, err, session)
		}
		if n := r.stored(t, "words for "+role("implementer")); n != 1 {
			t.Fatalf("the stream holds the message %d times, want once", n)
		}
	})
	t.Run("a role that nobody holds", func(t *testing.T) {
		if taken, err := send(t, service, role("tester")); !errors.Is(err, notify.ErrNoHolder) {
			t.Fatalf("the send = %+v, %v; want a refusal that nobody holds the role", taken, err)
		}
		if n := r.stored(t, "words for "+role("tester")); n != 0 {
			t.Fatalf("the stream holds a refused message %d times", n)
		}
	})
	t.Run("a role whose holder is unresponsive", func(t *testing.T) {
		r.silences(t, r.holds(t, role("reviewer")))
		if taken, err := send(t, service, role("reviewer")); !errors.Is(err, notify.ErrHolderUnresponsive) {
			t.Fatalf("the send = %+v, %v; want a refusal that names its unresponsive holder", taken, err)
		}
		if n := r.stored(t, "words for "+role("reviewer")); n != 0 {
			t.Fatalf("the stream holds a refused message %d times", n)
		}
	})
	t.Run("a role that the service serves, from the question to the receipt", func(t *testing.T) {
		asks := func() (holder notify.Holder) {
			t.Helper()
			testwait.Eventually(t, "the role service to say who holds "+signInServed, func() bool {
				var err error
				var undecided *notify.UndecidedError
				if holder, err = service.RoleHolder(t.Context(), signInServed); err != nil && !errors.As(err, &undecided) {
					t.Fatal(err)
				}
				return err == nil
			})
			return holder
		}
		if nobody := asks(); nobody.Session != "" || nobody.Epoch != 0 {
			t.Fatalf("before any claim the holder = %+v, want nobody", nobody)
		}
		const first = "legion-outbox:1:1"
		text := "words for " + signInServed
		publish := func(key string) (notify.Published, error) {
			return service.Publish(t.Context(), notify.RoleTopicPrefix+signInServed, text, map[string]string{"kind": "example"}, key)
		}
		wantCopies := func(when string, want int) {
			t.Helper()
			if mailbox, listener := r.storedIn(t, native.RoleMailboxStream, text), r.stored(t, text); mailbox != want || listener != 0 {
				t.Fatalf("%s the role's mailbox holds the message %d times and the listener's stream %d times, want %d and 0", when, mailbox, listener, want)
			}
		}
		if taken, err := publish(first); !errors.Is(err, notify.ErrNoHolder) {
			t.Fatalf("the send before any claim = %+v, %v; want a refusal that nobody holds the role", taken, err)
		}
		wantCopies("after that refusal", 0)
		session, epoch := r.claims(t, signInServed)
		if holder := asks(); holder.Session != session || holder.Epoch != epoch || epoch == 0 || holder.State != notify.StateLive {
			t.Fatalf("the holder = %+v; want %s live with the epoch %d of its claim", holder, session, epoch)
		}
		_, contextID := r.callerOf(t, session)
		live, err := native.SessionLiveSubject(session, contextID)
		if err != nil {
			t.Fatal(err)
		}
		pushes, err := r.admin.SubscribeSync(live)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.admin.Flush(); err != nil {
			t.Fatal(err)
		}
		for attempt := range 2 {
			if taken, err := publish(record.AfterRefusals(first, 1)); err != nil || taken != (notify.Published{Holder: session, Epoch: epoch}) {
				t.Fatalf("send %d under the next id = %+v, %v; want it delivered to %s with the epoch %d", attempt+1, taken, err, session, epoch)
			}
		}
		wantCopies("after two sends under one id", 1)
		push, err := pushes.NextMsg(5 * time.Second)
		if err != nil {
			t.Fatalf("%s hears of no message: %v", session, err)
		}
		if told, err := native.DecodeRolePush(push.Data); err != nil || told.Role != signInServed || told.HolderEpoch != epoch {
			t.Fatalf("%s hears %+v, %v; want its role with the epoch %d", session, told, err, epoch)
		}
		held := native.HeldRole{Role: signInServed, Project: r.project, HolderEpoch: epoch}
		request, err := native.EncodeRoleCatchupRequest(native.RoleCatchupRequest{HeldRole: held})
		if err != nil {
			t.Fatal(err)
		}
		page, err := native.DecodeRoleCatchupAnswer(r.calls(t, session, native.RoleCallVerbCatchup, request))
		if err != nil || page.Result != native.RoleCatchupResultPage || len(page.Copies) != 1 || !strings.Contains(page.Copies[0].Body, text) {
			t.Fatalf("%s reads %+v, %v; want a page with the one message", session, page, err)
		}
		request, err = native.EncodeRoleReceiptRequest(native.RoleReceiptRequest{HeldRole: held, Copy: page.Copies[0].Copy, Seq: page.Copies[0].Seq})
		if err != nil {
			t.Fatal(err)
		}
		if done, err := native.DecodeRoleEndAnswer(r.calls(t, session, native.RoleCallVerbReceipt, request)); err != nil || done.Result != native.RoleEndResultDone {
			t.Fatalf("the receipt of %s is answered %+v, %v; want it done", session, done, err)
		}
		wantCopies("after the receipt", 0)
	})
	t.Run("the question who holds a role that the listener serves", func(t *testing.T) {
		var undecided *notify.UndecidedError
		if holder, err := service.RoleHolder(t.Context(), role("implementer")); !errors.As(err, &undecided) ||
			undecided.Answer != string(native.LeaseResultUnavailable) || undecided.AfterMS != 5000 {
			t.Fatalf("the holder = %+v, %v; want unavailable for 5 seconds, and not the 60 seconds of a question that the service cannot read", holder, err)
		}
		p := plan{project: signInProject, roleService: service}
		if err := p.askRoleService(t.Context(), "", isolatedOutboxPool(t), quietLogger()); err != nil {
			t.Fatalf("the start check = %v, want it passed", err)
		}
	})

	rights := func(kind, identity, contextID string) map[string]func(*nats.Conn) error {
		subject := func(build func() (string, error)) string {
			built, err := build()
			if err != nil {
				t.Fatal(err)
			}
			return built
		}
		publish := func(verb string) func(*nats.Conn) error {
			to := subject(func() (string, error) { return native.RoleServiceSubject(verb, kind, identity, contextID) })
			return func(conn *nats.Conn) error { return conn.Publish(to, nil) }
		}
		replies := subject(func() (string, error) { return native.RoleServiceReplyPrefix(kind, identity, contextID) })
		return map[string]func(*nats.Conn) error{
			"the send": publish(native.RoleSendVerb), "the question": publish(native.RoleCallVerbRead),
			"the answers": func(conn *nats.Conn) error {
				_, err := conn.SubscribeSync(replies + ".>")
				return err
			},
		}
	}
	for _, caller := range []struct {
		name, account             string
		scoped, has               bool
		kind, identity, contextID string
	}{
		{"control: its own project", tokenAccount, true, true, native.RoleCallerDaemon, signInToken, ""},
		{"another project", tokenAccount, true, false, native.RoleCallerDaemon, "other", ""},
		{"a session", tokenAccount, true, false, native.RoleCallerSession, signInToken, strings.Repeat("0", 64)},
		{"Dispatch", tokenAccount, true, false, native.RoleCallerDispatch, signInToken, ""},
		{"its own project, with an entry for every project", signInWideAccount, false, false, native.RoleCallerDaemon, signInToken, ""},
	} {
		for right, use := range rights(caller.kind, caller.identity, caller.contextID) {
			t.Run(fmt.Sprintf("%s, %s", caller.name, right), func(t *testing.T) {
				conn := r.daemon(t, caller.account, caller.scoped)
				if err := use(conn); err != nil {
					t.Fatal(err)
				}
				if err := conn.Flush(); err != nil {
					t.Fatal(err)
				}
				if refused := errors.Is(conn.LastError(), nats.ErrPermissionViolation); refused == caller.has {
					t.Fatalf("the server refused the right: %t (%v), want %t", refused, conn.LastError(), !caller.has)
				}
			})
		}
	}
}
