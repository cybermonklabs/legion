package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/testnatscallout"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	signInProject     = "CAPTURE"
	signInToken       = "capture"
	signInMachine     = "example-hub"
	signInWideAccount = "system:serviceaccount:legion-example:legion-daemon-of-every-project"
	signInRoleService = "system:serviceaccount:legion-example:envoy-role-service"
	signInListener    = "system:serviceaccount:legion-example:envoy-listener"
)

// signInRig is the auth service's callout before a NATS server, with the built role service and the built listener
// signed in through it as their own accounts.
type signInRig struct {
	hub      *testnatscallout.Hub
	admin    *nats.Conn
	stream   jetstream.JetStream
	listener *idleRigListener
	holders  int
}

func newSignInRig(t *testing.T) *signInRig {
	t.Helper()
	hub := testnatscallout.Start(t, strings.Join([]string{
		"daemon/-/-=" + tokenAccount, "daemon/-/*=" + signInWideAccount,
		"role-service/-/*=" + signInRoleService, "listener/" + signInMachine + "/*=" + signInListener,
	}, " "), readServiceToken, testnatscallout.DaemonProjects(tokenAccount, signInProject))
	hub.Provision(t)
	r := &signInRig{hub: hub, admin: hub.Admin(t)}
	var err error
	if r.stream, err = jetstream.New(r.admin); err != nil {
		t.Fatal(err)
	}
	socket, port := heldSocket(t)
	service := exec.CommandContext(t.Context(), testbuild.EnvoyBinary(t, "./cmd/role-service"))
	logs := &syncBuffer{}
	service.Stdout, service.Stderr = logs, logs
	_ = socket.Close()
	service.Env = []string{
		"NATS_URLS=" + hub.URL(), natscred.ServiceTokenFileEnvVar + "=" + r.token(t, signInRoleService),
		"ENVOY_ROLE_LISTEN_ADDR=127.0.0.1:" + strconv.Itoa(port),
		`ENVOY_ROLE_TRUSTED_SCOPES=[{"kind":"daemon","identity":"` + signInToken + `","scope":{"scope":"named","read_only":false,"approve_only":false,"projects":["` +
			signInProject + `"],"binding_generation":0}}]`,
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
	r.listener = startProvisionedListener(t, hub.URL(), signInMachine, listenerSocket, listenerPort,
		natscred.ServiceTokenFileEnvVar+"="+r.token(t, signInListener), "ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION=1")
	testwait.Eventually(t, "the role service to be ready", func() bool {
		response, err := http.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/readyz")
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

// daemon is a daemon's own connection, as its workflow dials it.
func (r *signInRig) daemon(t *testing.T, account string, scoped bool) *nats.Conn {
	t.Helper()
	cfg := config.Config{Project: signInProject, NatsURLs: []string{r.hub.URL()}, ScopedNATSIntake: scoped}
	credential, err := natsauth.DaemonCredential("", r.token(t, account), cfg.NatsURLs, "", lookup(nil))
	if err != nil {
		t.Fatal(err)
	}
	nc, err := chooseNATSConnection(credential, "")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := (&workflowRuntime{log: quietLogger()}).dial(cfg, nc, natsauth.ConnectionName("legion-daemon "+signInProject, "test"))
	if err != nil {
		t.Fatalf("sign the daemon in: %v\n%s", err, r.hub.ServiceLog())
	}
	t.Cleanup(conn.Close)
	return conn
}

// holds makes a session of its own the live holder of role.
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

// silences ages the registration of session, by which alone the listener judges its state.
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

// stored is how many messages with text the stream holds.
func (r *signInRig) stored(t *testing.T, text string) int {
	t.Helper()
	stream, err := r.stream.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	info, err := stream.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for sequence := info.State.FirstSeq; sequence <= info.State.LastSeq; sequence++ {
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

// answersQuestions stands in for the release of the role service that says who holds a role. It answers with the
// session "ses_asked" where a question comes from the caller that it is for.
func (r *signInRig) answersQuestions(t *testing.T) {
	t.Helper()
	if _, err := r.admin.Subscribe(native.RoleServicePrefix+native.RoleCallVerbRead+".>", func(msg *nats.Msg) {
		if msg.Reply == "" {
			return
		}
		_, caller, ok := native.ParseRoleServiceSubject(msg.Subject)
		if !ok || caller.Kind != native.RoleCallerDaemon || caller.Identity != signInToken || !native.ValidRoleServiceReply(msg.Reply, caller) {
			t.Errorf("a question came on %s with the reply subject %s", msg.Subject, msg.Reply)
			return
		}
		body, err := native.EncodeRoleLeaseRead(native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 7,
			Holder: &native.RoleLeaseHolder{Session: "ses_asked", HolderState: native.RoleHolderLive}})
		if err != nil {
			t.Errorf("encode the answer: %v", err)
			return
		}
		_ = msg.Respond(body)
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.admin.Flush(); err != nil {
		t.Fatal(err)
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
	r.answersQuestions(t)
	t.Run("the question who holds a role", func(t *testing.T) {
		if holder, err := service.RoleHolder(t.Context(), role("implementer")); err != nil || holder.Session != "ses_asked" || holder.Epoch != 7 {
			t.Fatalf("the holder = %+v, %v; want ses_asked with epoch 7", holder, err)
		}
		if err := askRoleService(t.Context(), service, signInProject, quietLogger()); err != nil {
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
