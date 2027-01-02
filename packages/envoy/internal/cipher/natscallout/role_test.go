//go:build unix

package natscallout

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	roleServiceAccount    = "system:serviceaccount:example-ns:example-role-service"
	roleDispatchAccount   = "system:serviceaccount:example-ns:example-dispatch"
	secondDispatchAccount = "system:serviceaccount:example-ns:example-second-dispatch"
)

func roleServices(t testing.TB) []config.NATSService {
	t.Helper()
	services, err := config.ParseNATSServices(strings.Join([]string{
		"role-service/-/*=" + roleServiceAccount,
		"listener/example-hub/*=" + listenerAccount,
		"webhook-listener/example-webhook/*=" + webhookListenerAccount,
		"dispatch/example-dispatch/*=" + roleDispatchAccount,
		"dispatch/example-dispatch/*=" + secondDispatchAccount,
		"dispatch-listener/example-dispatch/*=" + dispatchListenerAccount,
		"daemon/-/*=" + daemonAccount,
		"edge-listener/example-edge/PRIV=" + edgeAccount,
	}, " "), boot.Settings{})
	require.NoError(t, err)
	return services
}

func roleContextID(t testing.TB, s *session) string {
	t.Helper()
	authority, err := native.DecodeTokenAnswer(s.answer.Authority)
	require.NoError(t, err)
	contextID, err := authority.ContextID(s.id)
	require.NoError(t, err)
	return contextID
}

func sessionAnswer(t testing.TB, s *session) natsgrant.Permissions {
	t.Helper()
	grant, err := natsgrant.Session(s.id)
	require.NoError(t, err)
	return joined(grant, roleSends(t, s))
}

func roleSends(t testing.TB, s *session) natsgrant.Permissions {
	t.Helper()
	sends, err := natsgrant.RoleSession(s.id, roleContextID(t, s))
	require.NoError(t, err)
	return sends
}

func roleSubjects(t testing.TB, s *session) (send, reply string) {
	t.Helper()
	send, err := native.RoleSendSubject(native.RoleCallerSession, s.id, roleContextID(t, s))
	require.NoError(t, err)
	reply, err = native.RoleServiceReplyPrefix(native.RoleCallerSession, s.id, roleContextID(t, s))
	require.NoError(t, err)
	return send, reply
}

type roleHub struct {
	url      string
	admin    *nats.Conn
	hostSeed string
	oldSeed  string
}

func startRoleHub(t *testing.T, widened natsgrant.Permissions, sessions ...*session) roleHub {
	t.Helper()
	return startChangedRoleHub(t, func(grant natsgrant.Permissions) natsgrant.Permissions {
		if len(widened.Publish)+len(widened.Subscribe) == 0 {
			return grant
		}
		wide := joined(grant, widened)
		wide.Publish = slices.DeleteFunc(slices.Clone(wide.Publish), func(entry string) bool { return entry == natsgrant.LoginSubject })
		return wide
	}, sessions...)
}

func startChangedRoleHub(t *testing.T, change func(natsgrant.Permissions) natsgrant.Permissions, sessions ...*session) roleHub {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	hostSeed, hostKey := testnats.User(t)
	oldSeed, oldKey := testnats.User(t)
	host, old := change(natsgrant.Host("example-host-a")), change(natsgrant.SessionPattern())
	url := startPatientCallout(t, keys,
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: hostKey, Publish: host.Publish, Subscribe: host.Subscribe},
		testnats.StaticUser{NKey: oldKey, Publish: old.Publish, Subscribe: old.Subscribe},
	)
	settings := serviceSettings(t, url, keys).withReplica(replicaBudget(patientTimeout(t)))
	settings.Services = roleServices(t)
	deps := Deps{Introspect: introspector(sessions...), ServiceToken: readUnsignedToken}
	if slices.ContainsFunc(sessions, func(s *session) bool { return s.answer.Path.Path == string(sessionpath.Native) }) {
		deps.Paths, deps.Lists, deps.NativeGrant = onPath(sessionpath.Native), listAnswer("a-list", nil, nil), natsgrant.NativeSession
	}
	startServiceWith(t, settings, deps,
		func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
			decision, err := Decide(ctx, deps, services, req)
			if err == nil {
				granted := decision.Grant.Publish
				decision.Grant = change(decision.Grant)
				if slices.ContainsFunc(decision.Grant.Publish, func(entry string) bool { return !slices.Contains(granted, entry) }) {
					decision.Families = natsgrant.FamilyGrantNone
				}
			}
			return decision, err
		})
	admin, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	return roleHub{url: url, admin: admin, hostSeed: hostSeed, oldSeed: oldSeed}
}

func (h roleHub) roleService(t *testing.T) *nats.Conn {
	t.Helper()
	option, _ := natscred.RoleService(hourLong(roleServiceAccount))
	return connectWith(t, h.url, option, natsgrant.RoleServiceInbox).Conn
}

func (h roleHub) service(t *testing.T, account string) *nats.Conn {
	t.Helper()
	return connectService(t, h.url, hourLong(account), "").Conn
}

func (h roleHub) session(t *testing.T, s *session) *nats.Conn {
	t.Helper()
	conn, err := connectSession(t, h.url, s, make(chan error, 64))
	require.NoError(t, err)
	return conn
}

func (h roleHub) host(t *testing.T) *nats.Conn {
	t.Helper()
	return h.static(t, h.hostSeed)
}

func (h roleHub) oldSharedLogin(t *testing.T) *nats.Conn {
	t.Helper()
	return h.static(t, h.oldSeed)
}

func (h roleHub) static(t *testing.T, seed string) *nats.Conn {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, h.url, seed, nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

func flushed(t *testing.T, conns ...*nats.Conn) {
	t.Helper()
	for _, conn := range conns {
		require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	}
}

func (h roleHub) publishes(t *testing.T, conn *nats.Conn, subject string) bool {
	t.Helper()
	before := conn.LastError()
	sub, err := h.admin.SubscribeSync(subject)
	require.NoError(t, err)
	flushed(t, h.admin)
	require.NoError(t, conn.Publish(subject, []byte("probe")))
	flushed(t, conn, h.admin)
	arrived, _, err := sub.Pending()
	require.NoError(t, err)
	require.NoError(t, sub.Unsubscribe())
	if arrived == 0 {
		requireRefusedSince(t, conn, before, `Permissions Violation for Publish to "`+subject+`"`)
	}
	return arrived > 0
}

func (h roleHub) receives(t *testing.T, conn *nats.Conn, subject, queue, probe string) bool {
	t.Helper()
	before := conn.LastError()
	got := make(chan *nats.Msg, 1)
	sub, err := conn.ChanQueueSubscribe(subject, queue, got)
	require.NoError(t, err)
	flushed(t, conn)
	require.NoError(t, h.admin.Publish(probe, []byte("probe")))
	flushed(t, h.admin, conn)
	require.NoError(t, sub.Unsubscribe())
	flushed(t, conn)
	if len(got) == 0 {
		requireRefusedSince(t, conn, before, `Permissions Violation for Subscription to "`+subject+`"`)
	}
	return len(got) > 0
}

func requireRefusedSince(t *testing.T, conn *nats.Conn, before error, violation string) {
	t.Helper()
	after := conn.LastError()
	if bus.SameError(after, before) {
		t.Fatalf("nothing arrived and the hub refused nothing, so another subscription took the message or it is late; want %s", violation)
	}
	require.ErrorContains(t, after, violation)
}

type roleTarget struct{ name, subject string }

func TestASessionPublishesItsOwnRoleSendAndNoOthers(t *testing.T) {
	t.Parallel()
	a, b := newJobSession(t, "ses_a", time.Hour, "named", "INFRA"), newJobSession(t, "ses_b", time.Hour, "named", "INFRA")
	own, _ := roleSubjects(t, a)
	others, _ := roleSubjects(t, b)
	otherProjects, _ := roleSubjects(t, newJobSession(t, "ses_a", time.Hour, "named", "INFRA", "LEGION"))
	targets := []roleTarget{
		{"another-session", others},
		{"dispatch", "envoy.roles.v1.send.dispatch.example-dispatch"},
		{"daemon", "envoy.roles.v1.send.daemon.infra"},
		{"its-own-with-other-projects", otherProjects},
		{"below-its-own", own + ".extra"},
	}
	publishesItsOwnSendAlone(t, a, func(t *testing.T, hub roleHub) *nats.Conn { return hub.session(t, a) }, own, targets)
	t.Run("native", func(t *testing.T) {
		t.Parallel()
		moved := *a
		moved.answer.Path.Path = string(sessionpath.Native)
		publishesItsOwnSendAlone(t, &moved, func(t *testing.T, hub roleHub) *nats.Conn { return hub.session(t, &moved) }, own, targets)
	})
}

func TestASessionGetsInWithTheRoleSendOfItsOwnWord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		by   func(testing.TB) *session
	}{
		{"person", func(t testing.TB) *session { return newSession(t, "ses_a", 15*time.Minute) }},
		{"program", func(t testing.TB) *session { return newJobSession(t, "ses_a", 15*time.Minute, "named", "INFRA") }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sends := map[string]string{}
			for _, word := range []string{native.TokenMemberFull, native.TokenMemberLimited, ""} {
				s := row.by(t).saysMember(t, word)
				decision, err := Decide(t.Context(), Deps{Introspect: introspector(s)}, nil, s.request(t, "nonce"))
				require.NoError(t, err, "the word %q", word)
				require.Equal(t, sessionAnswer(t, s), decision.Grant, "the word %q", word)
				own, _ := roleSubjects(t, s)
				require.NotContains(t, sends, own, "two words have one role send")
				sends[own] = word
			}
		})
	}
}

func TestDispatchPublishesItsOwnRoleSendAndNoOthers(t *testing.T) {
	t.Parallel()
	a := newJobSession(t, "ses_a", time.Hour, "named", "INFRA")
	sessions, _ := roleSubjects(t, a)
	const own = "envoy.roles.v1.send.dispatch.example-dispatch"
	publishesItsOwnSendAlone(t, a, func(t *testing.T, hub roleHub) *nats.Conn { return hub.service(t, roleDispatchAccount) }, own, []roleTarget{
		{"session", sessions},
		{"another-dispatch", "envoy.roles.v1.send.dispatch.other-dispatch"},
		{"daemon", "envoy.roles.v1.send.daemon.infra"},
		{"below-its-own", own + ".extra"},
	})
}

func TestDispatchAsksWhoHoldsARoleInItsOwnNameAlone(t *testing.T) {
	t.Parallel()
	a := newJobSession(t, "ses_a", time.Hour, "named", "INFRA")
	const own = "envoy.roles.v1.read.dispatch.example-dispatch"
	publishesItsOwnSendAlone(t, a, func(t *testing.T, hub roleHub) *nats.Conn { return hub.service(t, roleDispatchAccount) }, own, []roleTarget{
		{"another-dispatch", "envoy.roles.v1.read.dispatch.other-dispatch"},
		{"session", "envoy.roles.v1.read.session.ses_a." + roleContextID(t, a)},
		{"daemon", "envoy.roles.v1.read.daemon.infra"},
		{"listener", "envoy.roles.v1.read.listener.example-hub." + hubContext},
		{"below-its-own", own + ".extra"},
	})
}

func TestTwoAccountsOfOneDispatchLoadAndEachGetsItsRights(t *testing.T) {
	t.Parallel()
	services, err := config.ParseNATSServices("dispatch/dispatch/*="+roleDispatchAccount+" dispatch/dispatch/*="+secondDispatchAccount, boot.Settings{})
	require.NoError(t, err)
	require.Len(t, services, 2)
	for _, entry := range services {
		require.Equal(t, dispatchAnswer("dispatch"), serviceGrant(entry), entry.Text)
	}
}

func TestTwoAccountsOfOneDispatchEachSendAndHearTheirAnswer(t *testing.T) {
	t.Parallel()
	const send, replies = "envoy.roles.v1.send.dispatch.example-dispatch", "_INBOX_envoy.dispatch.example-dispatch.roles"
	hub := startRoleHub(t, natsgrant.Permissions{})
	role := hub.roleService(t)
	_, err := role.QueueSubscribe(native.RoleServicePrefix+native.RoleSendVerb+".>", native.RoleServiceName, func(msg *nats.Msg) {
		_ = msg.Respond([]byte("answer to " + string(msg.Data)))
	})
	require.NoError(t, err)
	flushed(t, role)
	for name, account := range map[string]string{"first": roleDispatchAccount, "second": secondDispatchAccount} {
		conn := hub.service(t, account)
		answers := make(chan *nats.Msg, 1)
		_, err := conn.ChanSubscribe(replies+"."+name+".>", answers)
		require.NoError(t, err)
		require.NoError(t, conn.PublishRequest(send, replies+"."+name+".1", []byte(name)))
		require.Equal(t, "answer to "+name, string(testwait.Receive(t, "the answer to the "+name+" account", answers).Data))
		require.NoError(t, conn.LastError())
	}
	require.True(t, hub.receives(t, hub.service(t, secondDispatchAccount), replies+".>", "", replies+".first.1"), "one Dispatch, so its second account may hear the first one's answers")
}

func publishesItsOwnSendAlone(t *testing.T, a *session, connect func(*testing.T, roleHub) *nats.Conn, own string, others []roleTarget) {
	t.Helper()
	verb, _, ok := native.ParseRoleServiceSubject(own)
	require.True(t, ok)
	for _, row := range []struct {
		name    string
		widened natsgrant.Permissions
		reaches bool
	}{
		{"as-answered", natsgrant.Permissions{}, false},
		{"control-every-send-subject", natsgrant.Permissions{Publish: []string{native.RoleServicePrefix + verb + ".>"}}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startRoleHub(t, row.widened, a)
			conn := connect(t, hub)
			require.True(t, hub.publishes(t, conn, own), "its own send")
			for _, target := range others {
				t.Run(target.name, func(t *testing.T) {
					require.Equal(t, row.reaches, hub.publishes(t, conn, target.subject), target.subject)
				})
			}
		})
	}
}

func TestDispatchReceivesItsOwnRoleRepliesAlone(t *testing.T) {
	t.Parallel()
	const own, others = "_INBOX_envoy.dispatch.example-dispatch.roles", "_INBOX_envoy.dispatch.other-dispatch.roles.reply"
	for _, row := range []struct {
		name    string
		widened natsgrant.Permissions
		reaches bool
	}{
		{"as-answered", natsgrant.Permissions{}, false},
		{"control-every-reply", natsgrant.Permissions{Subscribe: []string{"_INBOX_envoy.dispatch.>"}}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startRoleHub(t, row.widened)
			conn := hub.service(t, roleDispatchAccount)
			require.True(t, hub.receives(t, conn, own+".>", "", own+".reply"), "its own reply")
			require.Equal(t, row.reaches, hub.receives(t, conn, others, "", others), "another's reply")
		})
	}
}

func TestADispatchWhoseMachineIDNoRoleSubjectTakesKeepsItsGrant(t *testing.T) {
	t.Parallel()
	entry := config.NATSService{Kind: config.NATSDispatch, MachineID: "example.dispatch", AllProjects: true}
	static, staged := natsgrant.Dispatch("example.dispatch", natslayout.StoreAccountWords()), natsgrant.DispatchStaged()
	want := static
	want.Publish = slices.Concat(static.Publish, natsgrant.PrivateProjectsWrite(), staged.Publish)
	want.Subscribe = slices.Concat(static.Subscribe, staged.Subscribe)
	require.Equal(t, want, serviceGrant(entry))
}

func TestASessionReachesItsOwnRepliesAndNoHandOver(t *testing.T) {
	t.Parallel()
	a, b := newJobSession(t, "ses_a", time.Hour, "named", "INFRA"), newJobSession(t, "ses_b", time.Hour, "named", "INFRA")
	own, ownReplies := roleSubjects(t, a)
	_, othersReplies := roleSubjects(t, b)
	_, otherProjects := roleSubjects(t, newJobSession(t, "ses_a", time.Hour, "named", "INFRA", "LEGION"))
	publishes := []roleTarget{
		{"the-hand-over", native.RolePassSubject},
		{"an-answer-to-a-hand-over", natsgrant.RoleServiceInbox + ".reply"},
		{"another-sessions-reply", othersReplies + ".reply"},
	}
	subscribes := []roleTarget{
		{"its-own-send", own},
		{"the-hand-over", native.RolePassSubject},
		{"an-answer-to-a-hand-over", natsgrant.RoleServiceInbox + ".reply"},
		{"another-sessions-reply", othersReplies + ".reply"},
		{"its-own-reply-with-other-projects", otherProjects + ".reply"},
	}
	var wide natsgrant.Permissions
	for _, target := range publishes {
		wide.Publish = append(wide.Publish, target.subject)
	}
	for _, target := range subscribes {
		wide.Subscribe = append(wide.Subscribe, target.subject)
	}
	for _, row := range []struct {
		name    string
		widened natsgrant.Permissions
		reaches bool
	}{
		{"as-answered", natsgrant.Permissions{}, false},
		{"control-a-wider-grant", wide, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startRoleHub(t, row.widened, a)
			conn := hub.session(t, a)
			require.True(t, hub.receives(t, conn, ownReplies+".>", "", ownReplies+".reply"), "its own reply")
			for _, target := range publishes {
				t.Run("publish/"+target.name, func(t *testing.T) {
					require.Equal(t, row.reaches, hub.publishes(t, conn, target.subject), target.subject)
				})
			}
			for _, target := range subscribes {
				t.Run("subscribe/"+target.name, func(t *testing.T) {
					require.Equal(t, row.reaches, hub.receives(t, conn, target.subject, "", target.subject), target.subject)
				})
			}
		})
	}
}

func TestTheRoleServiceReachesNoStoreAndNoNotification(t *testing.T) {
	t.Parallel()
	a := newJobSession(t, "ses_a", time.Hour, "named", "INFRA")
	send, replies := roleSubjects(t, a)
	const allSends = native.RoleServicePrefix + native.RoleSendVerb + ".>"
	refusedPublishes := []string{
		"$JS.API.INFO", "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.role", "$KV.envoy_role_claims.INFRA.controller",
		"notifications.role.INFRA.controller", "notifications.envoy.kept.INFRA.controller", "notifications.agent.ses_a",
		send, natsgrant.RoleServiceInbox + ".reply", "_INBOX.other.reply", "_INBOX_envoy.listener.example-hub.store.reply",
	}
	refusedSubscribes := []string{allSends, native.RolePassSubject, native.RolePassReadSubject, native.RolePassMailSubject, "notifications.role.INFRA.controller", replies + ".reply", "$SRV.PING.other"}
	for _, row := range []struct {
		name    string
		widened natsgrant.Permissions
		reaches bool
	}{
		{"as-answered", natsgrant.Permissions{}, false},
		{"control-a-wider-grant", natsgrant.Permissions{Publish: refusedPublishes, Subscribe: refusedSubscribes}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startRoleHub(t, row.widened, a)
			conn := hub.roleService(t)
			for _, subject := range []string{native.RolePassSubject, native.RolePassReadSubject, replies + ".reply", "_INBOX_envoy.listener.example-hub.roles.reply", "_INBOX_envoy.dispatch.dispatch-a.roles.reply", "_INBOX_envoy.daemon.infra.roles.reply", "_INBOX_envoy.operator.operator-a.roles.reply"} {
				require.True(t, hub.publishes(t, conn, subject), "a publish on %s", subject)
			}
			require.True(t, hub.receives(t, conn, allSends, native.RoleServiceName, send), "the sends in the service's queue")
			require.True(t, hub.receives(t, conn, natsgrant.RoleServiceInbox+".>", "", natsgrant.RoleServiceInbox+".reply"), "its own reply")
			for _, subject := range refusedPublishes {
				require.Equal(t, row.reaches, hub.publishes(t, conn, subject), "a publish on %s", subject)
			}
			for _, subject := range refusedSubscribes {
				probe := subject
				if subject == allSends {
					probe = send
				}
				require.Equal(t, row.reaches, hub.receives(t, conn, subject, "", probe), "a plain subscription to %s", subject)
			}
		})
	}
}

// TestAPushReachesTheSessionFromTheLoginForCallsAlone runs on a hub of one account, and on one that names each
// step of the account layout, where the stores' login has an account of its own and nothing crosses out of it.
func TestAPushReachesTheSessionFromTheLoginForCallsAlone(t *testing.T) {
	t.Parallel()
	a := newJobSession(t, "ses_a", time.Hour, "named", "INFRA")
	live, err := native.SessionLiveSubject(a.id, roleContextID(t, a))
	require.NoError(t, err)
	services, err := config.ParseNATSServices("role-service/-/*="+roleServiceAccount+" role-storage/-/*="+roleServiceAccount, boot.Settings{})
	require.NoError(t, err)
	for _, row := range []struct{ name, tag, clients, stores string }{
		{"one-account", "", config.GlobalNATSAccount, config.GlobalNATSAccount},
		{"first-hold", firstHoldTag, "CLIENTS", natslayout.RoleAccount},
		{"containment", containmentTag, "CLIENTS", natslayout.RoleAccount},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			keys := testnats.NewCalloutKeys(t)
			hub := testnats.CalloutConfig(keys)
			if row.tag != "" {
				hub = fmt.Sprintf("server_tags: [%q]\n", row.tag) + testnats.CalloutAccountsConfig(keys, testnats.CalloutAccounts{JetStream: row.stores, Clients: row.clients})
			}
			_, url := testnats.StartConfig(t, withHubTimeout(t, hub, patientTimeout(t)), []string{"-js"}, false, testnats.AwaitSeed(keys.ServiceSeed))
			settings := serviceSettings(t, url, keys)
			settings.Services, settings.Account = services, config.GlobalNATSAccount
			startServiceWith(t, settings, Deps{Introspect: introspector(a), ServiceToken: readUnsignedToken}, Decide)

			callsLogin, _ := natscred.RoleService(hourLong(roleServiceAccount))
			calls := connectWith(t, url, callsLogin, natsgrant.RoleServiceInbox).Conn
			storesLogin, _ := natscred.RoleStorage(hourLong(roleServiceAccount))
			stores := connectWith(t, url, storesLogin, natsgrant.RoleStorageInbox).Conn
			session, err := connectSession(t, url, a, nil)
			require.NoError(t, err)
			require.Equal(t, []string{row.clients, row.stores, row.clients},
				[]string{testnats.ConnAccount(t, calls), testnats.ConnAccount(t, stores), testnats.ConnAccount(t, session)})

			heard, err := session.SubscribeSync(live)
			require.NoError(t, err)
			flushed(t, session)
			require.NoError(t, stores.Publish(live, []byte("from the stores")))
			flushed(t, stores)
			require.ErrorContains(t, stores.LastError(), `Permissions Violation for Publish to "`+live+`"`)
			require.NoError(t, calls.Publish(live, []byte("from the calls")))
			push, err := heard.NextMsgWithContext(testnats.Context(t))
			require.NoError(t, err)
			require.Equal(t, "from the calls", string(push.Data))
		})
	}
}

func TestTheRoleServiceAnswersOnNoOtherInboxOfACaller(t *testing.T) {
	t.Parallel()
	const inbox = ".WbYkPz0Vj6w3Q2s1Lx9RtA"
	a := newJobSession(t, "ses_a", time.Hour, "named", "INFRA")
	for _, row := range []struct {
		name    string
		widened natsgrant.Permissions
		reaches bool
	}{
		{"as-answered", natsgrant.Permissions{}, false},
		{"control-every-reply-of-a-caller", natsgrant.Permissions{Publish: []string{
			"_INBOX_envoy.session.*.*.>", "_INBOX_envoy.listener.*.>", "_INBOX_envoy.dispatch.*.>", "_INBOX_envoy.daemon.*.>", "_INBOX_envoy.operator.*.>",
		}}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startRoleHub(t, row.widened)
			role := hub.roleService(t)
			for _, target := range []roleTarget{
				{"dispatch-outbox", "_INBOX_envoy.dispatch.example-dispatch" + inbox},
				{"dispatch-outbox-confirmation", "_INBOX_envoy.dispatch.example-dispatch" + inbox + ".7"},
				{"session-inbox", "_INBOX_envoy.session.ses_a" + inbox + ".7"},
				{"session-inbox-under-its-context", "_INBOX_envoy.session.ses_a." + roleContextID(t, a) + inbox},
				{"listener-store-account", "_INBOX_envoy.listener.example-hub.store" + inbox},
				{"listener-inbox-under-its-context", "_INBOX_envoy.listener.example-hub." + hubContext + ".roles.7"},
				{"daemon-inbox", "_INBOX_envoy.daemon.infra" + inbox},
				{"operator-inbox", "_INBOX_envoy.operator.example-operator" + inbox},
			} {
				t.Run(target.name, func(t *testing.T) {
					require.Equal(t, row.reaches, hub.publishes(t, role, target.subject), target.subject)
				})
			}
		})
	}
}

func TestOnlyAnAllProjectListenerTakesAHandOver(t *testing.T) {
	t.Parallel()
	const answer = natsgrant.RoleServiceInbox + ".reply"
	a := newJobSession(t, "ses_a", time.Hour, "named", "INFRA")
	passed := map[string]string{native.RolePassSubject: native.RolePassQueue, native.RolePassReadSubject: native.RolePassQueue, native.RolePassMailSubject: ""}
	wide := natsgrant.Permissions{Publish: []string{answer}}
	for handOver, queue := range passed {
		wide.Publish = append(wide.Publish, handOver)
		wide.Subscribe = append(wide.Subscribe, strings.TrimSpace(handOver+" "+queue))
	}
	for _, row := range []struct {
		name    string
		widened natsgrant.Permissions
		reaches bool
	}{
		{"as-answered", natsgrant.Permissions{}, false},
		{"control-a-wider-grant", wide, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startRoleHub(t, row.widened, a)
			for name, account := range map[string]string{"listener": listenerAccount, "webhook-listener": webhookListenerAccount} {
				t.Run(name, func(t *testing.T) {
					conn := hub.service(t, account)
					require.True(t, hub.publishes(t, conn, answer), "it answers no hand-over")
					for handOver, queue := range passed {
						require.True(t, hub.receives(t, conn, handOver, queue, handOver), "it takes no %s", handOver)
						require.Equal(t, row.reaches, hub.publishes(t, conn, handOver), "it publishes %s", handOver)
					}
				})
			}
			for name, conn := range map[string]*nats.Conn{
				"edge-listener":     hub.service(t, edgeAccount),
				"dispatch":          hub.service(t, roleDispatchAccount),
				"dispatch-listener": hub.service(t, dispatchListenerAccount),
				"daemon":            hub.service(t, daemonAccount),
				"host":              hub.host(t),
				"old-shared-login":  hub.oldSharedLogin(t),
				"session":           hub.session(t, a),
			} {
				t.Run(name, func(t *testing.T) {
					require.Equal(t, row.reaches, hub.publishes(t, conn, answer), "it answers a hand-over")
					for handOver, queue := range passed {
						require.Equal(t, row.reaches, hub.receives(t, conn, handOver, queue, handOver), "it takes %s", handOver)
						require.Equal(t, row.reaches, hub.publishes(t, conn, handOver), "it publishes %s", handOver)
					}
				})
			}
		})
	}
}

func TestAWebhookListenerTakesAHandOverAndStoresItsRoleMessage(t *testing.T) {
	t.Parallel()
	const stored, forward = "notifications.role.INFRA.controller", "notifications.agent.INFRA.ses_a"
	for _, row := range []struct {
		name   string
		change func(natsgrant.Permissions) natsgrant.Permissions
		takes  bool
	}{
		{"as-answered", func(grant natsgrant.Permissions) natsgrant.Permissions { return grant }, true},
		{"control-without-the-hand-overs", func(grant natsgrant.Permissions) natsgrant.Permissions {
			handOvers := natsgrant.RolePassListener()
			grant.Publish = slices.DeleteFunc(grant.Publish, func(entry string) bool { return slices.Contains(handOvers.Publish, entry) })
			grant.Subscribe = slices.DeleteFunc(grant.Subscribe, func(entry string) bool { return slices.Contains(handOvers.Subscribe, entry) })
			return grant
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startChangedRoleHub(t, row.change)
			role, webhook := hub.roleService(t), hub.service(t, webhookListenerAccount)
			_, err := webhook.QueueSubscribe(native.RolePassSubject, native.RolePassQueue, func(msg *nats.Msg) {
				_ = webhook.Publish(stored, msg.Data)
				_ = webhook.Publish(forward, msg.Data)
				_ = msg.Respond([]byte("answer to " + string(msg.Data)))
			})
			require.NoError(t, err)
			messages := make(chan *nats.Msg, 4)
			for _, subject := range []string{stored, forward} {
				_, err := hub.admin.ChanSubscribe(subject, messages)
				require.NoError(t, err)
			}
			flushed(t, webhook, hub.admin)
			answer, err := role.RequestWithContext(testnats.Context(t), native.RolePassSubject, []byte("send"))
			if !row.takes {
				require.ErrorIs(t, err, nats.ErrNoResponders)
				require.ErrorContains(t, webhook.LastError(), `Permissions Violation for Subscription to "`+native.RolePassSubject+`"`)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "answer to send", string(answer.Data))
			for _, subject := range []string{stored, forward} {
				msg := testwait.Receive(t, "the webhook listener's publish on "+subject, messages)
				require.Equal(t, subject, msg.Subject)
				require.Equal(t, "send", string(msg.Data))
			}
			require.NoError(t, webhook.LastError())
		})
	}
}

func TestTheHandOverGrantsNoLaterOperation(t *testing.T) {
	t.Parallel()
	const later = "envoy.roles.v1.pass.holder"
	for _, row := range []struct {
		name    string
		widened natsgrant.Permissions
		reaches bool
	}{
		{"as-answered", natsgrant.Permissions{}, false},
		{"control-every-operation", natsgrant.Permissions{
			Publish:   []string{"envoy.roles.v1.pass.*"},
			Subscribe: []string{"envoy.roles.v1.pass.* " + native.RolePassQueue},
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startRoleHub(t, row.widened)
			require.Equal(t, row.reaches, hub.publishes(t, hub.roleService(t), later), "the role service publishes it")
			require.Equal(t, row.reaches, hub.receives(t, hub.service(t, listenerAccount), later, native.RolePassQueue, later), "a listener takes it")
		})
	}
}

func TestAListenerTakesNoSecondCopyOfAHandOver(t *testing.T) {
	t.Parallel()
	const inQueue = " " + native.RolePassQueue
	for _, row := range []struct {
		name   string
		queue  string
		copies bool
	}{
		{"as-answered", inQueue, false},
		{"control-without-the-queue", "", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startChangedRoleHub(t, func(grant natsgrant.Permissions) natsgrant.Permissions {
				for _, handOver := range handOvers {
					if at := slices.Index(grant.Subscribe, handOver+inQueue); at >= 0 {
						grant.Subscribe[at] = handOver + row.queue
					}
				}
				return grant
			})
			taken := make(chan *nats.Msg, 1)
			first := hub.service(t, webhookListenerAccount)
			for _, handOver := range handOvers {
				_, err := first.ChanQueueSubscribe(handOver, native.RolePassQueue, taken)
				require.NoError(t, err)
			}
			flushed(t, first)
			second := hub.service(t, listenerAccount)
			for name, queue := range map[string]string{"plain": "", "another-queue": "another-queue"} {
				t.Run(name, func(t *testing.T) {
					for _, handOver := range handOvers {
						require.Equal(t, row.copies, hub.receives(t, second, handOver, queue, handOver), "a second copy of %s", handOver)
						require.Equal(t, handOver, testwait.Receive(t, "the first listener's copy", taken).Subject)
					}
				})
			}
		})
	}
}

func TestAQuestionWhoHoldsARoleReachesOneListenerAndComesBack(t *testing.T) {
	t.Parallel()
	hub := startRoleHub(t, natsgrant.Permissions{})
	role := hub.roleService(t)
	taken := make(chan string, 4)
	for name, account := range map[string]string{"listener": listenerAccount, "webhook-listener": webhookListenerAccount} {
		listener := hub.service(t, account)
		_, err := listener.QueueSubscribe(native.RolePassReadSubject, native.RolePassQueue, func(msg *nats.Msg) {
			taken <- name
			_ = msg.Respond([]byte("answer to " + string(msg.Data)))
		})
		require.NoError(t, err)
		flushed(t, listener)
	}
	answer, err := role.RequestWithContext(testnats.Context(t), native.RolePassReadSubject, []byte("question"))
	require.NoError(t, err)
	require.Equal(t, "answer to question", string(answer.Data))
	testwait.Receive(t, "the listener that took the question", taken)
	require.Empty(t, taken, "two listeners took one question")
	require.NoError(t, role.LastError())
}

const (
	hubContext     = "3a14edafba75b8f9ba8d40e483c8fd0d0246bad61192c02750be067d4b4fd9ff"
	webhookContext = "10a23414f706a315a3125931d378abf2c5d30b63b578b4387fb0ca1c9ee0a71b"
	edgeContext    = "cd4ae7b583a85cfce07bef1f8f830b8a4f11a6ab18d41cf5f32c52de70c52739"
	edgeStatesAll  = "340aea2cc60b69f6a4ec167fffee53d0b635b8447487ef701e573f861b222b65"
	hubStatesPRIV  = "72d8abd5748145b765f3c9dcbd6a0eaf5db6f9ba110047437c50a92f7e4472e3"
)

var handOvers = []string{native.RolePassSubject, native.RolePassReadSubject}

type listenerCaller struct {
	name, account, identity, contextID, another string
	holdsMail                                   bool
}

var listenerCallers = []listenerCaller{
	{"listener", listenerAccount, "example-hub", hubContext, hubStatesPRIV, true},
	{"webhook-listener", webhookListenerAccount, "example-webhook", webhookContext, hubContext, true},
	{"edge-listener", edgeAccount, "example-edge", edgeContext, edgeStatesAll, true},
	{"dispatch-listener", dispatchListenerAccount, "example-dispatch", dispatchListenerContext, hubContext, false},
}

func TestAListenerCallsTheRoleServiceInItsOwnNameAndScopeAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		widened natsgrant.Permissions
		reaches bool
	}{
		{"as-answered", natsgrant.Permissions{}, false},
		{"control-every-caller", natsgrant.Permissions{Publish: []string{native.RoleServicePrefix + ">"}}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startRoleHub(t, row.widened)
			for _, caller := range listenerCallers {
				t.Run(caller.name, func(t *testing.T) {
					conn := hub.service(t, caller.account)
					for _, verb := range []string{"send", "claim", "release", "read", "holders", "catchup", "receipt", "refuse"} {
						under := "envoy.roles.v1." + verb + ".listener."
						own := under + caller.identity + "." + caller.contextID
						holds := row.reaches || caller.holdsMail || !slices.Contains([]string{"catchup", "receipt", "refuse"}, verb)
						require.Equal(t, holds, hub.publishes(t, conn, own), "its own %s", verb)
						for _, target := range []roleTarget{
							{"stating-another-scope", under + caller.identity + "." + caller.another},
							{"another-listener", under + "other-listener." + caller.contextID},
							{"below-its-own", own + ".extra"},
							{"a-session", "envoy.roles.v1." + verb + ".session.ses_a." + caller.contextID},
							{"dispatch", "envoy.roles.v1." + verb + ".dispatch.example-dispatch"},
						} {
							t.Run(verb+"/"+target.name, func(t *testing.T) {
								require.Equal(t, row.reaches, hub.publishes(t, conn, target.subject), target.subject)
							})
						}
					}
				})
			}
		})
	}
}

func TestAListenerReceivesItsOwnRoleRepliesAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		widened natsgrant.Permissions
		reaches bool
	}{
		{"as-answered", natsgrant.Permissions{}, false},
		{"control-every-reply", natsgrant.Permissions{Subscribe: []string{"_INBOX_envoy.listener.>"}}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startRoleHub(t, row.widened)
			for _, caller := range listenerCallers {
				t.Run(caller.name, func(t *testing.T) {
					conn := hub.service(t, caller.account)
					inbox := "_INBOX_envoy.listener." + caller.identity + ".roles."
					require.True(t, hub.receives(t, conn, inbox+caller.contextID+".>", "", inbox+caller.contextID+".reply"), "its own reply")
					for _, subject := range []string{
						inbox + caller.another + ".reply",
						"_INBOX_envoy.listener.other-listener.roles." + caller.contextID + ".reply",
					} {
						require.Equal(t, row.reaches, hub.receives(t, conn, subject, "", subject), subject)
					}
				})
			}
		})
	}
}

var (
	roleGroupReads = []string{
		"$JS.API.STREAM.INFO.KV_envoy_role_groups", "$JS.API.STREAM.MSG.GET.KV_envoy_role_groups",
		"$JS.API.STREAM.INFO.KV_envoy_role_groups_copy", "$JS.API.STREAM.MSG.GET.KV_envoy_role_groups_copy",
	}
	roleStoreLooks = []string{
		"$JS.API.STREAM.INFO.KV_envoy_role_leases", "$JS.API.STREAM.INFO.KV_envoy_role_succession",
		"$JS.API.STREAM.INFO.KV_envoy_role_outcomes",
		"$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_0", "$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_1",
		"$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_2", "$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_3",
	}
)

func TestAListenerReadsTheRoleGroupsAndLooksForTheRoleServicesStoresAlone(t *testing.T) {
	t.Parallel()
	refused := []string{
		"$KV.envoy_role_groups.group.small", "$KV.envoy_role_groups_copy.group.rest", "$KV.envoy_role_leases.INFRA.controller",
		"$JS.API.STREAM.MSG.GET.KV_envoy_role_leases", "$JS.API.STREAM.MSG.GET.KV_envoy_role_succession",
		"$JS.API.STREAM.MSG.GET.KV_envoy_role_outcomes",
		"$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES",
		"$JS.API.STREAM.MSG.GET.ENVOY_ROLE_MAILBOXES_0", "$JS.API.STREAM.MSG.GET.ENVOY_ROLE_MAILBOXES_1",
		"$JS.API.STREAM.MSG.GET.ENVOY_ROLE_MAILBOXES_2", "$JS.API.STREAM.MSG.GET.ENVOY_ROLE_MAILBOXES_3",
	}
	for _, bucket := range []string{"KV_envoy_role_groups", "KV_envoy_role_groups_copy"} {
		refused = append(refused, "$JS.API.STREAM.CREATE."+bucket, "$JS.API.STREAM.UPDATE."+bucket, "$JS.API.STREAM.DELETE."+bucket,
			"$JS.API.STREAM.PURGE."+bucket, "$JS.API.STREAM.MSG.DELETE."+bucket, "$JS.API.CONSUMER.CREATE."+bucket+".watch",
			"$JS.API.DIRECT.GET."+bucket+".$KV.envoy_role_groups.group.small")
	}
	for _, row := range []struct {
		name    string
		widened natsgrant.Permissions
		reaches bool
	}{
		{"as-answered", natsgrant.Permissions{}, false},
		{"control-a-wider-grant", natsgrant.Permissions{Publish: refused}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startRoleHub(t, row.widened)
			for _, caller := range listenerCallers {
				t.Run(caller.name, func(t *testing.T) {
					conn := hub.service(t, caller.account)
					for _, subject := range slices.Concat(roleGroupReads, roleStoreLooks) {
						require.True(t, hub.publishes(t, conn, subject), subject)
					}
					for _, subject := range refused {
						require.Equal(t, row.reaches, hub.publishes(t, conn, subject), subject)
					}
				})
			}
		})
	}
}

func TestNobodyElseHoldsAListenersRoleRights(t *testing.T) {
	t.Parallel()
	const replies = "_INBOX_envoy.listener.example-hub.roles." + hubContext
	a := newJobSession(t, "ses_a", time.Hour, "named", "INFRA")
	rights := natsgrant.Permissions{
		Publish: slices.Concat([]string{
			"envoy.roles.v1.send.listener.example-hub." + hubContext, "envoy.roles.v1.claim.listener.example-hub." + hubContext,
			"envoy.roles.v1.release.listener.example-hub." + hubContext, "envoy.roles.v1.read.listener.example-hub." + hubContext,
			"envoy.roles.v1.holders.listener.example-hub." + hubContext,
			"envoy.roles.v1.catchup.listener.example-hub." + hubContext, "envoy.roles.v1.receipt.listener.example-hub." + hubContext,
			"envoy.roles.v1.refuse.listener.example-hub." + hubContext,
		}, roleGroupReads, roleStoreLooks),
		Subscribe: []string{replies + ".>"},
	}
	for _, row := range []struct {
		name    string
		widened natsgrant.Permissions
		reaches bool
	}{
		{"as-answered", natsgrant.Permissions{}, false},
		{"control-the-listeners-rights", rights, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startRoleHub(t, row.widened, a)
			for name, conn := range map[string]*nats.Conn{
				"host":             hub.host(t),
				"old-shared-login": hub.oldSharedLogin(t),
				"session":          hub.session(t, a),
				"dispatch":         hub.service(t, roleDispatchAccount),
				"daemon":           hub.service(t, daemonAccount),
			} {
				t.Run(name, func(t *testing.T) {
					for _, subject := range rights.Publish {
						require.Equal(t, row.reaches, hub.publishes(t, conn, subject), subject)
					}
					require.Equal(t, row.reaches, hub.receives(t, conn, replies+".>", "", replies+".reply"), "its replies")
				})
			}
		})
	}
}

func TestARoleSendCrossesTheRoleServiceAndOneListenerAndComesBack(t *testing.T) {
	t.Parallel()
	a := newJobSession(t, "ses_a", time.Hour, "named", "INFRA")
	send, replies := roleSubjects(t, a)
	hub := startRoleHub(t, natsgrant.Permissions{}, a)
	role := hub.roleService(t)
	service, err := micro.AddService(role, micro.Config{Name: native.RoleServiceName, Version: "1.0.0", QueueGroup: native.RoleServiceName})
	require.NoError(t, err)
	t.Cleanup(func() { _ = service.Stop() })
	handOver := testnats.Context(t)
	require.NoError(t, service.AddEndpoint("send", micro.HandlerFunc(func(request micro.Request) {
		answer, err := role.RequestWithContext(handOver, native.RolePassSubject, request.Data())
		if err != nil {
			_ = request.Error("503", err.Error(), nil)
			return
		}
		_ = request.Respond(answer.Data)
	}), micro.WithEndpointSubject(native.RoleServicePrefix+native.RoleSendVerb+".>")))
	taken := make(chan string, 4)
	for name, account := range map[string]string{"listener": listenerAccount, "webhook-listener": webhookListenerAccount} {
		listener := hub.service(t, account)
		_, err := listener.QueueSubscribe(native.RolePassSubject, native.RolePassQueue, func(msg *nats.Msg) {
			taken <- name
			_ = msg.Respond([]byte("answer to " + string(msg.Data)))
		})
		require.NoError(t, err)
		flushed(t, listener)
	}
	flushed(t, role)
	require.NoError(t, role.LastError(), "the micro service's own subscriptions")

	session := hub.session(t, a)
	answers := make(chan *nats.Msg, 2)
	_, err = session.ChanSubscribe(replies+".>", answers)
	require.NoError(t, err)
	require.NoError(t, session.PublishRequest(send, replies+".1", []byte("send")))
	require.Equal(t, "answer to send", string(testwait.Receive(t, "the send's answer", answers).Data))
	require.Contains(t, []string{"listener", "webhook-listener"}, testwait.Receive(t, "the listener that took the send", taken))
	require.Empty(t, taken, "two listeners took one send")
	require.NoError(t, session.LastError())
	require.NoError(t, role.LastError())

	pings := make(chan *nats.Msg, 1)
	_, err = hub.admin.ChanSubscribe("_INBOX_envoy.operator.operator-a.roles.>", pings)
	require.NoError(t, err)
	require.NoError(t, hub.admin.PublishRequest("$SRV.PING."+native.RoleServiceName, "_INBOX_envoy.operator.operator-a.roles.1", nil))
	require.Contains(t, string(testwait.Receive(t, "the service's answer to a ping", pings).Data), native.RoleServiceName)
}

func TestASessionsRoleSubjectsNameItsVerifiedAuthority(t *testing.T) {
	t.Parallel()
	person := newSession(t, "ses_a", time.Hour)
	person.authorize(t, native.TokenAnswer{Scope: "person", Projects: []string{"INFRA", "LEGION"}, Owner: "theorem-session", BindingGeneration: 7, OnBehalfOf: "person:person@example.com"})
	role := newJobSession(t, "ses_a", time.Hour, "named", "INFRA")
	role.authorize(t, native.TokenAnswer{Scope: "named", Projects: []string{"INFRA"}, Owner: "legion-infra", OnBehalfOf: "service:" + jobService})
	for _, row := range []struct {
		name      string
		session   *session
		contextID string
	}{
		{"named", newJobSession(t, "ses_a", time.Hour, "named", "INFRA"), "2a192bf9b61e194aa68c6a3ed2971a463b65929382320ed7dc4719e482135720"},
		{"public", newJobSession(t, "ses_a", time.Hour, "public"), "c46e00e5fe4ddca67b6f53e60f956eb4c9eb0bd1e4e1e6ab90bd7822efca1c62"},
		{"person-with-an-owner-and-its-binding", person, "c01381cebd55808ebc34fbe78ca88762b1d84cb40632e40aeea6fd7ecac4bd6f"},
		{"legion-role-whose-owner-the-authority-alone-names", role, "4a5c81a7bc82cd85b2c8b564074e98b8e494a1258df61e7c7fb5875337ed1167"},
	} {
		t.Run(row.name, func(t *testing.T) {
			decision, err := Decide(t.Context(), Deps{Introspect: introspector(row.session)}, nil, row.session.request(t, "nonce"))
			require.NoError(t, err)
			today, err := natsgrant.Session("ses_a")
			require.NoError(t, err)
			own := ".session.ses_a." + row.contextID
			require.Equal(t, append(today.Publish,
				"envoy.roles.v1.send"+own, "envoy.roles.v1.claim"+own, "envoy.roles.v1.read"+own, "envoy.roles.v1.catchup"+own,
				"envoy.roles.v1.receipt"+own, "envoy.roles.v1.refuse"+own, "envoy.roles.v1.release"+own), decision.Grant.Publish)
			require.Equal(t, append(today.Subscribe, "_INBOX_envoy"+own+".roles.>", "envoy.live"+own), decision.Grant.Subscribe)
			require.Equal(t, today.PublishDeny, decision.Grant.PublishDeny)
			require.Equal(t, today.SubscribeDeny, decision.Grant.SubscribeDeny)
		})
	}
}

func TestASessionOfAPersonWhoseNameJSONEscapesGetsItsRoleSend(t *testing.T) {
	t.Parallel()
	s := newSession(t, "ses_a", time.Hour)
	s.authorize(t, native.TokenAnswer{Scope: "person", OnBehalfOf: "person:a&b@example.com"})
	sent, err := json.Marshal(s.answer)
	require.NoError(t, err)
	require.Contains(t, string(sent), `person:a\u0026b@example.com`, "the answer's JSON writer escapes the name")
	s.answer = oauthwire.Introspection{}
	require.NoError(t, json.Unmarshal(sent, &s.answer))
	decision, err := Decide(t.Context(), Deps{Introspect: introspector(s)}, nil, s.request(t, "nonce"))
	require.NoError(t, err)
	require.NoError(t, decision.UnreadAuthority)
	require.Contains(t, decision.Grant.Publish, "envoy.roles.v1.send.session.ses_a.a13eb4d7a251a5912c0014de7bc94334addec7b2b2294c5079768f8ec9540646")
}

func TestASessionWhoseIDNoRoleSubjectTakesKeepsItsGrant(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"ses:a", "person@example-host"} {
		s := newSession(t, id, time.Hour)
		decision, err := Decide(t.Context(), Deps{Introspect: introspector(s)}, nil, s.request(t, "nonce"))
		require.NoError(t, err)
		today, err := natsgrant.Session(id)
		require.NoError(t, err)
		require.Equal(t, today, decision.Grant)
	}
}

func TestATokenWithNoReadableAuthorityKeepsItsGrantAndSendsToNoRole(t *testing.T) {
	t.Parallel()
	for name, authority := range map[string]string{
		"absent":                       "",
		"no binding_generation":        `{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"on_behalf_of":"service:job"}`,
		"an owner out of form":         `{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"owner":"Not An Owner","binding_generation":0,"on_behalf_of":"service:job"}`,
		"no on_behalf_of":              `{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"binding_generation":0}`,
		"an on_behalf_of with a space": `{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"binding_generation":0,"on_behalf_of":"service:a job"}`,
	} {
		t.Run(name, func(t *testing.T) {
			s := newJobSession(t, "ses_a", time.Hour, "named", "INFRA")
			s.answer.Authority = []byte(authority)
			decision, err := Decide(t.Context(), Deps{Introspect: introspector(s)}, nil, s.request(t, "nonce"))
			require.NoError(t, err)
			today, err := natsgrant.Session("ses_a")
			require.NoError(t, err)
			require.Equal(t, today, decision.Grant)
		})
	}
}

func TestAnAuthorityThatCannotBeReadIsLoggedWithItsSession(t *testing.T) {
	t.Parallel()
	const (
		readable = `{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"binding_generation":0,"on_behalf_of":"service:job"}`
		rule     = "on_behalf_of is not 1 to 512 bytes of visible ASCII"
	)
	behind := func(name string) string { return strings.Replace(readable, "service:job", name, 1) }
	for _, row := range []struct {
		name, session, authority, reason, secret string
	}{
		{"unknown-field", "ses_a", `{"later":1,` + readable[1:], "unknown field later", "service:job"},
		{"on-behalf-of-with-a-space", "ses_a", behind("person:alex example"), rule, "alex"},
		{"on-behalf-of-of-513-bytes", "ses_a", behind("person:" + strings.Repeat("a", 506)), rule, "aaaa"},
		{"readable", "ses_a", readable, "", "service:job"},
		{"absent", "ses_a", "", "", ""},
		{"session-id-of-no-role-subject", "ses:a", readable, "", "service:job"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			keys := testnats.NewCalloutKeys(t)
			url := startPatientCallout(t, keys)
			s := newJobSession(t, row.session, time.Hour, "named", "INFRA")
			s.answer.Authority = []byte(row.authority)
			log := &logtest.Buffer{}
			service := startTuned(t, url, keys, Deps{Introspect: introspector(s), Log: slog.New(slog.NewTextHandler(log, nil))}, Decide, replicaBudget(patientTimeout(t)))
			_, err := connectSession(t, url, s, nil)
			require.NoError(t, err, "the session is admitted")
			service.Close()
			if row.secret != "" {
				require.NotContains(t, log.String(), row.secret)
			}
			lines := log.Lines("cannot send to a role")
			if row.reason == "" {
				require.Empty(t, lines)
				return
			}
			require.Contains(t, lines, "level=WARN")
			require.Contains(t, lines, `unread_authority_first="session/ses_a: native: token answer: `+row.reason+`"`)
			require.NotContains(t, log.String(), s.token)
		})
	}
}

func TestOnlyTheRoleServicesUserAndAccountGetItsGrant(t *testing.T) {
	t.Parallel()
	const foreign = "system:serviceaccount:example-ns:other-service"
	now := time.Now()
	deps := Deps{ServiceToken: serviceTokens(map[string]platformToken{
		"role-service": {account: roleServiceAccount, issued: now, expiry: now.Add(time.Hour)},
		"foreign":      {account: foreign, issued: now, expiry: now.Add(time.Hour)},
		"two-hours":    {account: roleServiceAccount, issued: now, expiry: now.Add(2 * time.Hour)},
	})}
	deps.Now = func() time.Time { return now }
	services := roleServices(t)
	request := func(user, token string) Request {
		req := serviceRequest(token)
		req.User, req.Received = user, now
		return req
	}
	decision, err := Decide(t.Context(), deps, services, request("role-service", "role-service"))
	require.NoError(t, err)
	require.Equal(t, Decision{Name: "role-service/" + roleServiceAccount, Grant: natsgrant.RoleService(), Expires: now.Add(natsgrant.MailLoginLife), Drawn: true}, decision)
	require.Nil(t, guard(config.GlobalNATSAccount, decision))

	_, err = Decide(t.Context(), deps, services, request("service", "role-service"))
	requireNotListed(t, err, "service not listed: "+roleServiceAccount)
	_, err = Decide(t.Context(), deps, services, request("role-service", "foreign"))
	requireNotListed(t, err, "service not listed: "+foreign+" as user role-service")
	_, err = Decide(t.Context(), deps, services, request("role-service", "two-hours"))
	var refusal *Refusal
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, labelTokenTooLong, refusal.Label, "the token's own life is judged, not the login's")
}

func TestOnlyAnAllProjectListenerEntryHoldsTheHandOver(t *testing.T) {
	t.Parallel()
	for _, kind := range []config.NATSServiceKind{config.NATSListener, config.NATSWebhookListener} {
		for _, handOver := range handOvers {
			pass := handOver + " " + native.RolePassQueue
			entry := config.NATSService{Kind: kind, MachineID: "example-hub"}
			require.NotContains(t, serviceGrant(entry).Subscribe, pass, kind)
			entry.AllProjects = true
			require.Contains(t, serviceGrant(entry).Subscribe, pass, kind)
		}
		entry := config.NATSService{Kind: kind, MachineID: "example-hub"}
		require.NotContains(t, serviceGrant(entry).Subscribe, native.RolePassMailSubject, kind)
		entry.AllProjects = true
		require.Contains(t, serviceGrant(entry).Subscribe, native.RolePassMailSubject, kind)
	}
}
