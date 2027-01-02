//go:build unix

package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func newReleasePathStand(t *testing.T, observers ...testnats.StaticUser) *pathStand {
	t.Helper()
	s := newPathStandOn(t, storetest.URL(t), cmdtest.Command{Name: "broker"}, observers...)
	s.env = slices.DeleteFunc(s.env, func(line string) bool { return strings.HasPrefix(line, "BROKER_TEST_GIVE_UP=") })
	return s
}

func flushAll(t *testing.T, conns ...*nats.Conn) {
	t.Helper()
	for _, conn := range conns {
		if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
	}
}

type hubReach struct{ session, service *nats.Conn }

func (r hubReach) requireRefusal(t *testing.T, operation, subject string) {
	t.Helper()
	want := `Permissions Violation for ` + operation + ` to "` + subject + `"`
	if last := r.session.LastError(); last == nil || !strings.Contains(last.Error(), want) {
		t.Fatalf("nothing arrived on %s, and the hub's last refusal is %v, want %s", subject, last, want)
	}
}

// publishes says whether a message of the session's own arrives on the subject, where other programs can send too.
func (r hubReach) publishes(t *testing.T, subject string) bool {
	t.Helper()
	own := id.New()
	heard, err := r.service.SubscribeSync(subject)
	if err != nil {
		t.Fatal(err)
	}
	flushAll(t, r.service)
	if err := r.session.Publish(subject, []byte(own)); err != nil {
		t.Fatal(err)
	}
	flushAll(t, r.session, r.service)
	waiting, _, err := heard.Pending()
	if err != nil {
		t.Fatal(err)
	}
	arrived := false
	for range waiting {
		message, err := heard.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		arrived = arrived || string(message.Data) == own
	}
	if err := heard.Unsubscribe(); err != nil {
		t.Fatal(err)
	}
	if !arrived {
		r.requireRefusal(t, "Publish", subject)
	}
	return arrived
}

func (r hubReach) hears(t *testing.T, subject, reply string) bool {
	t.Helper()
	heard := make(chan *nats.Msg, 1)
	sub, err := r.session.ChanSubscribe(subject, heard)
	if err != nil {
		t.Fatal(err)
	}
	flushAll(t, r.session)
	if err := r.service.PublishMsg(&nats.Msg{Subject: subject, Reply: reply}); err != nil {
		t.Fatal(err)
	}
	flushAll(t, r.service, r.session)
	if len(heard) == 0 {
		r.requireRefusal(t, "Subscription", subject)
		return false
	}
	if err := sub.Unsubscribe(); err != nil {
		t.Fatal(err)
	}
	return true
}

func (r hubReach) requireAnswered(t *testing.T, call, replies string) {
	t.Helper()
	answers, err := r.session.SubscribeSync(replies + ".>")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.session.PublishRequest(call, replies+".1", []byte("the call")); err != nil {
		t.Fatal(err)
	}
	flushAll(t, r.session)
	answer, err := answers.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("no answer to the call on %s: %v (the hub: %v)", call, err, r.session.LastError())
	}
	if string(answer.Data) != "answer to the call" {
		t.Errorf("the call on %s is answered %q", call, answer.Data)
	}
	if err := answers.Unsubscribe(); err != nil {
		t.Fatal(err)
	}
}

func requireRights(t *testing.T, whose string, user *jwt.UserClaims, want natsgrant.Permissions) {
	t.Helper()
	for direction, lists := range map[string][2][]string{
		"publish":   {user.Pub.Allow, want.Publish},
		"subscribe": {user.Sub.Allow, want.Subscribe},
	} {
		if got, want := slices.Sorted(slices.Values(lists[0])), slices.Sorted(slices.Values(lists[1])); !slices.Equal(got, want) {
			t.Errorf("%s may %s %q, want %q", whose, direction, got, want)
		}
	}
	if user.Resp != nil {
		t.Errorf("%s has allow_responses: %+v", whose, user.Resp)
	}
}

func TestAReleaseBuildGivesANamedSessionOnNativeItsRights(t *testing.T) {
	t.Parallel()
	const name = "ses_named"
	serviceSeed, serviceKey := testnats.User(t)
	wire := newLoginWire(t)
	s := newReleasePathStand(t, wire.user, testnats.StaticUser{NKey: serviceKey, Publish: []string{">"}, Subscribe: []string{">"}})
	wire.listen(t, s.hub)
	s.start(t, []string{offersNative, "BROKER_NATS_NATIVE_SESSIONS=" + name})
	service, err := testnats.ConnectSeed(t, s.hub, serviceSeed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)

	p := s.session(t, name)
	token, _, _ := p.token(t, s.brokers[0])
	p.admitted(t, token, "legacy").Close()
	contextID, err := p.contextOf(token)
	if err != nil {
		t.Fatal(err)
	}
	oldRights, err := natsgrant.Session(name)
	if err != nil {
		t.Fatal(err)
	}
	roleRights, err := natsgrant.RoleSession(name, contextID)
	if err != nil {
		t.Fatal(err)
	}
	nativeRights, err := natsgrant.NativeSession(name, contextID)
	if err != nil {
		t.Fatal(err)
	}
	requireRights(t, "the session on legacy", wire.login(t, s, name, 1).user, natsgrant.Permissions{
		Publish:   slices.Concat(oldRights.Publish, roleRights.Publish),
		Subscribe: slices.Concat(oldRights.Subscribe, roleRights.Subscribe),
	})
	s.move(t, name, pathAsked{Transfer: moveID(1), From: "legacy", To: "native"})
	hub := hubReach{session: p.admittedOn(t, s.brokers[0], "native"), service: service}
	requireRights(t, "the session on native", wire.login(t, s, name, 2).user, nativeRights)

	own, otherContext := ".session."+name+"."+contextID, ".session."+name+"."+strings.Repeat("0", 64)
	otherSession := ".session.ses_other." + contextID
	catchupVerbs := []string{"heartbeat", "list", "mail", "receipt", "refuse", "read"}

	t.Run("its own calls are answered", func(t *testing.T) {
		answering, err := service.Subscribe("envoy.*.v1.>", func(msg *nats.Msg) { _ = msg.Respond([]byte("answer to " + string(msg.Data))) })
		if err != nil {
			t.Fatal(err)
		}
		flushAll(t, service)
		for _, verb := range catchupVerbs {
			hub.requireAnswered(t, "envoy.catchup.v1."+verb+own, "_INBOX_envoy"+own+".catchup")
		}
		for _, verb := range []string{"send", "claim", "read", "catchup", "receipt", "refuse", "release"} {
			hub.requireAnswered(t, "envoy.roles.v1."+verb+own, "_INBOX_envoy"+own+".roles")
		}
		if err := answering.Unsubscribe(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("nothing else goes out", func(t *testing.T) {
		refused := []string{
			"envoy.catchup.v1.delete" + own,
			"envoy.roles.v1.send" + otherSession, "envoy.roles.v1.send" + otherContext,
			"envoy.roles.v1.claim" + otherSession, "envoy.roles.v1.claim" + otherContext,
			"notifications.envoy.deliver." + name,
			"notifications.agent." + name, "notifications.envoy.mailbox" + own, "$KV.envoy_presence." + name + ".a1",
			"$JS.API.INFO", "$JS.API.STREAM.NAMES", "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
		}
		for _, verb := range catchupVerbs {
			refused = append(refused, "envoy.catchup.v1."+verb+otherSession, "envoy.catchup.v1."+verb+otherContext)
		}
		for _, subject := range refused {
			if hub.publishes(t, subject) {
				t.Errorf("the hub took a publish of the session on %s", subject)
			}
		}
	})

	t.Run("nothing else comes in", func(t *testing.T) {
		for _, refused := range []string{
			"notifications.envoy.deliver." + name, "notifications.agent." + name, "$KV.envoy_presence." + name + ".a1",
			"_INBOX_envoy" + otherSession + ".catchup.1", "_INBOX_envoy" + otherContext + ".catchup.1",
			"_INBOX_envoy" + otherSession + ".roles.1", "_INBOX_envoy" + otherContext + ".roles.1",
		} {
			if hub.hears(t, refused, "") {
				t.Errorf("the session heard a message on %s", refused)
			}
		}
	})

	t.Run("a message with a reply address gives no right to answer it", func(t *testing.T) {
		const reply = "example.reply.1"
		if !hub.hears(t, "envoy.live"+own, reply) {
			t.Fatal("the session did not hear its own live subject")
		}
		if hub.publishes(t, reply) {
			t.Error("the hub took the session's answer to a message that it heard")
		}
	})

	t.Run("a program too old for native keeps two subscribes", func(t *testing.T) {
		old := hubReach{session: p.admitted(t, p.releasedToken(t, s.brokers[0]), "legacy"), service: service}
		subscribes := []string{"agentstream." + name + ".control", "notifications.envoy.deliver." + name}
		if got := slices.Sorted(slices.Values(wire.login(t, s, name, 3).user.Sub.Allow)); !slices.Equal(got, subscribes) {
			t.Errorf("the program may subscribe %q, want %q", got, subscribes)
		}
		for _, subject := range subscribes {
			if !old.hears(t, subject, "") {
				t.Errorf("the program did not hear %s", subject)
			}
		}
		for _, refused := range []string{"envoy.catchup.v1.heartbeat" + own, "envoy.roles.v1.send" + own, "agentstream." + name + ".frames"} {
			if old.publishes(t, refused) {
				t.Errorf("the hub took a publish of the program on %s", refused)
			}
		}
	})
}
