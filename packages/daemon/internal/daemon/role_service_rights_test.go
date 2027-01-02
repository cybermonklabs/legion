package daemon

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/natsauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify/rolestandin"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnkeys"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/testnatscallout"
)

const (
	signInProject     = "CAPTURE"
	signInToken       = "capture"
	signInMachine     = "example-hub"
	signInWideAccount = "system:serviceaccount:legion-example:legion-daemon-of-every-project"
	signInListener    = "system:serviceaccount:legion-example:envoy-listener"
)

type signInRig struct {
	project  string
	hub      *testnatscallout.Hub
	admin    *nats.Conn
	stream   jetstream.JetStream
	socket   *os.File
	port     int
	listener *idleRigListener
}

func newSignInRig(t *testing.T, project string, services ...string) *signInRig {
	t.Helper()
	hub := testnatscallout.Start(t, strings.Join(append(services,
		"daemon/-/-="+tokenAccount, "daemon/-/*="+signInWideAccount, "listener/"+signInMachine+"/*="+signInListener,
	), " "), readServiceToken, testnatscallout.DaemonProjects(tokenAccount, project))
	r := &signInRig{project: project, hub: hub, admin: hub.Admin(t)}
	r.socket, r.port = heldSocket(t)
	err := envoybustest.Provision(r.admin, 1)
	if err != nil {
		t.Fatalf("give the hub the buckets that a listener copies: %v", err)
	}
	if r.stream, err = jetstream.New(r.admin); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *signInRig) startListener(t *testing.T, env ...string) {
	t.Helper()
	r.listener = startProvisionedListener(t, r.hub.URL(), signInMachine, r.socket, r.port,
		append(env, natscred.ServiceTokenFileEnvVar+"="+r.token(t, signInListener))...)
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

func (r *signInRig) givesTheRoleRightsOfItsOwnProjectAlone(t *testing.T) {
	t.Helper()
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

func TestTheScopedSignInGivesTheRoleRightsOfItsOwnProject(t *testing.T) {
	t.Parallel()
	r := newSignInRig(t, signInProject)
	r.startListener(t)
	r.givesTheRoleRightsOfItsOwnProjectAlone(t)
	const (
		role, holder, key = "legion-" + signInToken + "-capture-1-architect", "ses_holder", "legion-outbox:1"
		epoch             = 7
	)
	service := rolestandin.Between(t, r.admin, r.daemon(t, tokenAccount, true), signInProject, rolestandin.Delivers(holder, epoch))
	service.Holds(role, holder, notify.StateLive, epoch)
	roles := plan{project: signInProject, roleService: service.Client()}.roles(r.listener.url, isolatedOutboxPool(t), quietLogger())
	publish := func(topic, text string) (notify.Published, error) {
		return roles.Publish(t.Context(), topic, text, map[string]string{"kind": "example"}, key)
	}

	t.Run("a send to a role", func(t *testing.T) {
		const text = "words for a role"
		if taken, err := publish(notify.RoleTopicPrefix+role, text); err != nil || taken != (notify.Published{Holder: holder, Epoch: epoch}) {
			t.Fatalf("the send = %+v, %v; want it delivered to %s with the epoch %d", taken, err, holder, epoch)
		}
		if reached, listener := service.KeysThatReached(holder), r.stored(t, text); !slices.Equal(reached, []string{key}) || listener != 0 {
			t.Fatalf("the role service passed on %q and the listener stored the message %d times, want %q and none", reached, listener, key)
		}
	})
	t.Run("the question who holds the role", func(t *testing.T) {
		if held, err := roles.RoleHolder(t.Context(), role); err != nil || held.Session != holder || held.Epoch != epoch || held.State != notify.StateLive {
			t.Fatalf("the holder = %+v, %v; want %s live with the epoch %d", held, err, holder, epoch)
		}
	})
	t.Run("a message to no role", func(t *testing.T) {
		const text = "words for a team"
		if taken, err := publish("notifications.team.example", text); err != nil {
			t.Fatalf("the message = %+v, %v; want it taken by the listener", taken, err)
		}
		if sent, listener := len(service.Sends()), r.stored(t, text); sent != 1 || listener != 1 {
			t.Fatalf("the role service got %d sends and the listener stored the message %d times, want the one send to the role, and once", sent, listener)
		}
	})
}
