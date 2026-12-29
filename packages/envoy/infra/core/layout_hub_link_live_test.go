package core_test

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// moveHub is a hub whose one static user is the auth service's, as the move of the stores needs it.
func moveHub(t *testing.T, step natslayout.Step) *rigHub {
	t.Helper()
	h := newRigHub(t, step)
	h.auth.Users = slices.DeleteFunc(h.auth.Users, func(u core.User) bool { return u.Name != rigAuth })
	h.auth.NoAuthUser = ""
	return h
}

func (h *rigHub) render(t *testing.T) string {
	t.Helper()
	text, err := h.auth.Render([]string{"Rendered for a test."})
	require.NoError(t, err)
	return text
}

// hubServer is the one server of a hub. A restart keeps its address and its stores.
type hubServer struct {
	path, head, host string
	srv              *natsserver.Server
	stop             func()
}

func newHubServer(t *testing.T, name string) *hubServer {
	t.Helper()
	dir := rigDir(t)
	free, err := testport.ListenLoopback()
	require.NoError(t, err)
	listen := free.Addr().(*net.TCPAddr)
	require.NoError(t, free.Close())
	return &hubServer{
		path: filepath.Join(dir, "nats.conf"), host: listen.IP.String(),
		head: fmt.Sprintf("server_name: %q\nlisten: %q\njetstream {\n  store_dir: %q\n}\n", name, listen, filepath.Join(dir, "jetstream")),
	}
}

func (s *hubServer) start(t *testing.T, text string) {
	t.Helper()
	require.NoError(t, os.WriteFile(s.path, []byte(s.head+text), 0o600))
	opts, err := natsserver.ProcessConfigFile(s.path)
	require.NoError(t, err)
	opts.NoSigs = true
	if opts.LeafNode.Port != 0 {
		opts.LeafNode.Host = s.host
	}
	s.srv, s.stop = testnats.StartOptions(t, opts)
}

func (s *hubServer) restart(t *testing.T, text string) {
	t.Helper()
	s.stop()
	s.start(t, text)
}

func (s *hubServer) reload(t *testing.T, text string) error {
	t.Helper()
	require.NoError(t, os.WriteFile(s.path, []byte(s.head+text), 0o600))
	return s.srv.Reload()
}

func (s *hubServer) tags(t *testing.T) []string {
	t.Helper()
	varz, err := s.srv.Varz(nil)
	require.NoError(t, err)
	return varz.Tags
}

// mirrorReaders are the delivery subjects of the consumers that mirrors of other servers hold on stream.
// The JetStream API lists no such consumer.
func (s *hubServer) mirrorReaders(t *testing.T, stream string) []string {
	t.Helper()
	jsz, err := s.srv.Jsz(&natsserver.JSzOptions{Accounts: true, Streams: true, Consumer: true, DirectConsumer: true, Config: true})
	require.NoError(t, err)
	var readers []string
	for _, account := range jsz.AccountDetails {
		for _, held := range account.Streams {
			for _, reader := range held.DirectConsumer {
				if held.Name == stream {
					readers = append(readers, reader.Config.DeliverSubject)
				}
			}
		}
	}
	return readers
}

func TestTheHubLinkComesOutOfEachRender(t *testing.T) {
	t.Parallel()
	_, key := testnats.User(t)
	for name, change := range map[string]func(a *core.Authorization){
		"containment":      func(*core.Authorization) {},
		"private projects": func(a *core.Authorization) { a.PrivateProjects = true },
		"edge machines":    func(a *core.Authorization) { a.EdgeMachines = []string{"example-edge"} },
	} {
		t.Run("new hub "+name, func(t *testing.T) {
			t.Parallel()
			h := moveHub(t, natslayout.StepContainment)
			change(&h.auth)
			open := h.render(t)
			closed, err := natslayout.CloseHub(open, key)
			require.NoError(t, err)
			require.NotEqual(t, open, closed)
			opened, err := natslayout.OpenHub(closed)
			require.NoError(t, err)
			require.Equal(t, open, opened)
		})
	}
	t.Run("old hub", func(t *testing.T) {
		t.Parallel()
		unlinked := newRigHub(t, natslayout.StepNone).render(t)
		linked, err := natslayout.LinkOldHub(unlinked, "new-hub:7422")
		require.NoError(t, err)
		require.NotEqual(t, unlinked, linked)
		back, err := natslayout.UnlinkOldHub(linked)
		require.NoError(t, err)
		require.Equal(t, unlinked, back)
	})
}

// A closed hub lets in the operator's users and nobody else, and the hub that OpenHub makes of it lets
// in every other client again. nats-server takes neither change by a reload, since it opens and closes
// a listener for leaf connections only as it starts, and a refused reload leaves the hub as it was.
func TestAClosedHubLetsInTheOperatorAlone(t *testing.T) {
	t.Parallel()
	h := moveHub(t, natslayout.StepContainment)
	open := h.render(t)
	_, key := testnats.User(t)
	closed, err := natslayout.CloseHub(open, key)
	require.NoError(t, err)
	opened, err := natslayout.OpenHub(closed)
	require.NoError(t, err)
	s := newHubServer(t, "new-hub")

	const step = "envoy-layout-containment"
	s.start(t, open)
	require.ErrorContains(t, s.reload(t, closed), "LeafNode")
	require.Equal(t, []string{step}, s.tags(t))
	_, err = s.srv.LookupAccount("HUB_LINK")
	require.Error(t, err, "the refused reload made HUB_LINK")

	s.restart(t, closed)
	require.ElementsMatch(t, []string{step, "closed"}, s.tags(t))
	callout := h.startCallout(t, []string{s.srv.ClientURL()}, "released")
	clients := func(t *testing.T) map[string]error {
		t.Helper()
		in := map[string]error{}
		for _, e := range rigServices {
			if e.kind != natsgrant.KindOperator {
				_, in[e.kind] = service(t, s.srv.ClientURL(), e.kind, "", "")
			}
		}
		_, in["session"] = callout.sessionClient(t, s.srv.ClientURL(), "ses_linked")
		_, in["clickhouse"] = callout.clickHouseClient(t, s.srv.ClientURL())
		return in
	}
	anonymous := func(t *testing.T) {
		t.Helper()
		_, err := rigConnect(t, s.srv.ClientURL(), "anonymous")
		requireAuthorizationViolation(t, err, "a client without a credential")
	}
	for kind, err := range clients(t) {
		requireAuthorizationViolation(t, err, kind)
	}
	anonymous(t)
	operators := []string{natscred.ServiceUser, natscred.HoldCensusUser}
	for _, account := range h.layout(t, nil).StoreAccounts() {
		operators = append(operators, natslayout.OperatorUser(account.Name))
	}
	for _, user := range operators {
		_, err := service(t, s.srv.ClientURL(), natsgrant.KindOperator, user, "")
		require.NoError(t, err, "the operator's %s", user)
	}

	require.ErrorContains(t, s.reload(t, opened), "LeafNode")
	require.ElementsMatch(t, []string{step, "closed"}, s.tags(t))
	callout.stop(t)
	s.restart(t, opened)
	require.Equal(t, []string{step}, s.tags(t))
	callout = h.startCallout(t, []string{s.srv.ClientURL()}, "released")
	for kind, err := range clients(t) {
		require.NoError(t, err, "%s on the open hub", kind)
	}
	anonymous(t)
}

type movedStream struct {
	account, stream, subject string
	old                      jetstream.Stream
	mirror                   jetstream.Stream
	operator                 jetstream.JetStream
}

func (m *movedStream) last(t *testing.T) uint64 {
	t.Helper()
	info, err := m.old.Info(rigContext(t))
	require.NoError(t, err)
	return info.State.LastSeq
}

func (m *movedStream) awaitCopy(t *testing.T) {
	t.Helper()
	last := m.last(t)
	testwait.Until(t, fmt.Sprintf("the mirror of %s to reach %d", m.stream, last), func() (string, bool) {
		info, err := m.mirror.Info(rigContext(t))
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%+v of %+v", info.State, info.Mirror), info.State.LastSeq == last
	})
}

// requireSameMessages requires the mirror to hold each message of the old stream under its number, and
// none where the old stream holds none.
func (m *movedStream) requireSameMessages(t *testing.T) {
	t.Helper()
	kept := 0
	for seq := range m.last(t) {
		was, wasErr := m.old.GetMsg(rigContext(t), seq+1)
		is, isErr := m.mirror.GetMsg(rigContext(t), seq+1)
		if errors.Is(wasErr, jetstream.ErrMsgNotFound) {
			require.ErrorIs(t, isErr, jetstream.ErrMsgNotFound, "%s's message %d", m.stream, seq+1)
			continue
		}
		require.NoError(t, wasErr)
		require.NoError(t, isErr, "%s's message %d", m.stream, seq+1)
		require.True(t, was.Subject == is.Subject && string(was.Data) == string(is.Data) && was.Time.Equal(is.Time), "%s's message %d differs", m.stream, seq+1)
		kept++
	}
	require.Positive(t, kept)
}

// The two mirrors of a closed hub fill through the link: each message under its own number, with the
// gaps of the old stream, while the old hub's writers go on. The bodies are more than one window of the
// server's flow control, so the copy stops unless the mirror's answers cross. The link carries nothing
// else: not even a client with every right in a store's account reaches another call of the old hub, a
// write of one hub does not land on the other, and a message on a mirror's delivery subject that its
// consumer did not send is not taken. The old hub judges a call under the mapped name as the call
// itself. It opens the link and closes it by a reload, but nats-server keeps the mapped name until it
// restarts. Without the seed's variable it refuses the reload and serves on.
func TestTheMirrorsFillThroughTheHubLink(t *testing.T) {
	seed, key := testnats.User(t)
	t.Setenv(natslayout.HubLinkSeedVariable, seed)
	require.NoError(t, os.Unsetenv(natslayout.HubLinkSeedVariable))

	everything := natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}}
	admin := &rigStatic{name: "old-admin", grant: everything}
	limited := &rigStatic{name: "old-no-delete", grant: natsgrant.Permissions{Publish: []string{">"}, PublishDeny: []string{"$JS.API.STREAM.DELETE.>"}, Subscribe: []string{"_INBOX.>"}}}
	unlinked := withStatic(t, moveHub(t, natslayout.StepNone).render(t), admin, limited)
	oldHub := newHubServer(t, "old-hub")
	oldHub.start(t, unlinked)
	oldAdmin := connectStatic(t, oldHub.srv.ClientURL(), admin)
	oldJS := rigJetStream(t, oldAdmin.Conn)

	h := moveHub(t, natslayout.StepContainment)
	closed, err := natslayout.CloseHub(h.render(t), key)
	require.NoError(t, err)
	sides := []*rigStatic{
		{name: "new-jetstream", account: natslayout.JetStreamAccount, grant: everything},
		{name: "new-store", account: natslayout.StoreAccount, grant: everything},
	}
	newHub := newHubServer(t, "new-hub")
	newHub.start(t, withStatic(t, closed, sides...))
	callout := h.startCallout(t, []string{newHub.srv.ClientURL()}, "released")

	linked, err := natslayout.LinkOldHub(unlinked, net.JoinHostPort(newHub.host, strconv.Itoa(natslayout.HubLinkPort)))
	require.NoError(t, err)
	err = oldHub.reload(t, linked)
	require.ErrorContains(t, err, "NATS_HUB_LINK_SEED")
	require.Zero(t, oldHub.srv.NumLeafNodes())
	requireNoRespondersTo(t, oldAdmin.Conn, "$JS.OLD.API.INFO", nil)
	requireAPIAnswer(t, oldAdmin.Conn, "$JS.API.INFO", nil)

	t.Setenv(natslayout.HubLinkSeedVariable, seed)
	require.NoError(t, oldHub.reload(t, linked))

	streams := []*movedStream{
		{account: natslayout.JetStreamAccount, stream: "ENVOY_NOTIFICATIONS", subject: "notifications.dispatch.moved"},
		{account: natslayout.StoreAccount, stream: "ENVOY_CI_EVENTS", subject: "notifications.ci.moved"},
	}
	body := func(n int) []byte { return []byte(strconv.Itoa(n) + strings.Repeat(".", 48<<10)) }
	for _, m := range streams {
		m.old, err = oldJS.CreateStream(rigContext(t), jetstream.StreamConfig{Name: m.stream, Subjects: []string{m.subject}, Storage: jetstream.FileStorage})
		require.NoError(t, err)
		for n := range 150 {
			_, err := oldJS.Publish(rigContext(t), m.subject, body(n))
			require.NoError(t, err)
		}
		require.NoError(t, m.old.Purge(rigContext(t), jetstream.WithPurgeSequence(6)))
		require.NoError(t, m.old.DeleteMsg(rigContext(t), 50))

		testwait.Until(t, "the old hub to take the calls of "+m.stream+"'s mirror", func() (int, bool) {
			link, err := newHub.srv.LookupAccount("HUB_LINK")
			require.NoError(t, err)
			interest := link.Interest("$JS.OLD.API.CONSUMER.CREATE." + m.stream)
			return interest, interest > 0
		})
		operator, err := service(t, newHub.srv.ClientURL(), natsgrant.KindOperator, natslayout.OperatorUser(m.account), "")
		require.NoError(t, err)
		m.operator = rigJetStream(t, operator.Conn)
		m.mirror, err = m.operator.CreateStream(rigContext(t), jetstream.StreamConfig{Name: m.stream, Storage: jetstream.FileStorage, Mirror: &jetstream.StreamSource{
			Name: m.stream, External: &jetstream.ExternalStream{APIPrefix: natslayout.OldHubAPI, DeliverPrefix: natslayout.MirrorDelivery(m.stream)},
		}})
		require.NoError(t, err)
		for n := range 50 {
			_, err := oldJS.Publish(rigContext(t), m.subject, body(150+n))
			require.NoError(t, err)
		}
	}
	for _, m := range streams {
		m.awaitCopy(t)
		m.requireSameMessages(t)
	}

	inJetStream, inStore := connectStatic(t, newHub.srv.ClientURL(), sides[0]), connectStatic(t, newHub.srv.ClientURL(), sides[1])
	before := streams[0].last(t)
	for _, subject := range []string{
		"$JS.OLD.API.INFO", "$JS.OLD.API.STREAM.DELETE.ENVOY_NOTIFICATIONS", "$JS.OLD.API.STREAM.PURGE.ENVOY_NOTIFICATIONS",
		"$JS.OLD.API.STREAM.INFO.ENVOY_NOTIFICATIONS", "$JS.OLD.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS", "$JS.OLD.API.CONSUMER.CREATE.ENVOY_CI_EVENTS",
		"$JS.OLD.API.CONSUMER.CREATE.KV_envoy_roles", streams[0].subject, streams[1].subject,
	} {
		requireNoRespondersTo(t, inJetStream.Conn, subject, nil)
	}
	for _, subject := range []string{"$JS.OLD.API.STREAM.DELETE.ENVOY_CI_EVENTS", "$JS.OLD.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS", streams[0].subject, streams[1].subject} {
		requireNoRespondersTo(t, inStore.Conn, subject, nil)
	}
	require.Equal(t, before, streams[0].last(t))

	strays, err := inJetStream.SubscribeSync("stray.>")
	require.NoError(t, err)
	require.NoError(t, inJetStream.Flush())
	require.NoError(t, oldAdmin.Publish("stray.old", nil))
	for _, m := range streams {
		readers := oldHub.mirrorReaders(t, m.stream)
		require.Len(t, readers, 1)
		require.True(t, strings.HasPrefix(readers[0], "MIRROR."+m.stream+"."), "%s", readers[0])
		require.NoError(t, oldAdmin.Publish(readers[0], []byte("forged")))
		_, err := oldJS.Publish(rigContext(t), m.subject, []byte("real"))
		require.NoError(t, err)
		m.awaitCopy(t)
		m.requireSameMessages(t)
	}
	require.NoError(t, inJetStream.Flush())
	pending, _, err := strays.Pending()
	require.NoError(t, err)
	require.Zero(t, pending, "a message of the old hub reached %s", natslayout.JetStreamAccount)

	noDelete := connectStatic(t, oldHub.srv.ClientURL(), limited)
	earlier := noDelete.LastError()
	require.NoError(t, noDelete.Publish("$JS.OLD.API.STREAM.DELETE.ENVOY_CI_EVENTS", nil))
	requireNewViolation(t, noDelete, earlier, "Publish", "$JS.API.STREAM.DELETE.ENVOY_CI_EVENTS")
	requireAPIAnswer(t, noDelete.Conn, "$JS.OLD.API.STREAM.INFO.ENVOY_CI_EVENTS", nil)

	diag := time.Now()
	{
		name := ""
		jsz, _ := oldHub.srv.Jsz(&natsserver.JSzOptions{Accounts: true, Streams: true, Consumer: true, DirectConsumer: true, Config: true})
		for _, a := range jsz.AccountDetails {
			for _, st := range a.Streams {
				for _, c := range st.DirectConsumer {
					t.Logf("DIAG %s: %s in %s, idle limit %s", st.Name, c.Name, a.Name, c.Config.InactiveThreshold)
					if st.Name == streams[1].stream {
						name = c.Name
					}
				}
			}
		}
		msg, err := inStore.Request("$JS.OLD.API.CONSUMER.DELETE."+streams[1].stream+"."+name, nil, 3*time.Second)
		if err != nil {
			t.Logf("DIAG by hand %s: %v after %s", name, err, time.Since(diag))
		} else {
			t.Logf("DIAG by hand %s: %s after %s, readers now %v", name, msg.Data, time.Since(diag), oldHub.mirrorReaders(t, streams[1].stream))
		}
	}
	for _, m := range streams {
		_, err := m.operator.UpdateStream(rigContext(t), jetstream.StreamConfig{Name: m.stream, Subjects: []string{m.subject}, Storage: jetstream.FileStorage})
		require.NoError(t, err)
		t.Logf("DIAG %s updated at %s", m.stream, time.Since(diag))
		testwait.Until(t, "the mirror of "+m.stream+" to delete its consumer on the old hub", func() ([]string, bool) {
			readers := oldHub.mirrorReaders(t, m.stream)
			return readers, len(readers) == 0
		})
		t.Logf("DIAG %s reader gone at %s", m.stream, time.Since(diag))
	}
	awaitLinks := func(want int) {
		testwait.Until(t, fmt.Sprintf("%d link on each hub", want), func() ([]int, bool) {
			links := []int{newHub.srv.NumLeafNodes(), oldHub.srv.NumLeafNodes()}
			return links, slices.Equal(links, []int{want, want})
		})
	}
	back, err := natslayout.UnlinkOldHub(linked)
	require.NoError(t, err)
	awaitLinks(1)
	for _, try := range []struct {
		text  string
		links int
	}{{back, 0}, {linked, 1}, {back, 0}} {
		require.NoError(t, oldHub.reload(t, try.text))
		awaitLinks(try.links)
	}

	callout.stop(t)
	opened, err := natslayout.OpenHub(closed)
	require.NoError(t, err)
	newHub.restart(t, withStatic(t, opened, sides...))
	callout = h.startCallout(t, []string{newHub.srv.ClientURL()}, "released")
	defer callout.stop(t)
	atTheMove := streams[0].last(t)
	dispatch, err := service(t, newHub.srv.ClientURL(), natsgrant.KindDispatch, "", "")
	require.NoError(t, err)
	requireAPIAnswer(t, dispatch.Conn, streams[0].subject, []byte("after the move"))
	moved, err := rigJetStream(t, connectStatic(t, newHub.srv.ClientURL(), sides[0]).Conn).Stream(rigContext(t), streams[0].stream)
	require.NoError(t, err)
	require.Equal(t, atTheMove+1, moved.CachedInfo().State.LastSeq)
	require.Equal(t, atTheMove, streams[0].last(t))

	oldHub.restart(t, back)
	requireNoRespondersTo(t, connectStatic(t, oldHub.srv.ClientURL(), admin).Conn, "$JS.OLD.API.INFO", nil)
}
