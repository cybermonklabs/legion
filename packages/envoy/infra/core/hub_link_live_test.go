//go:build natslive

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

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
)

func linkHub(t *testing.T, step natslayout.Step, link *core.HubLink) *rigHub {
	t.Helper()
	h := newRigHub(t, step)
	h.auth.Users = slices.DeleteFunc(h.auth.Users, func(u core.User) bool { return u.Name != rigAuth })
	h.auth.NoAuthUser, h.auth.Link = "", link
	return h
}

func (h *rigHub) render(t *testing.T) string {
	t.Helper()
	text, err := h.auth.Render([]string{"Rendered for a test."})
	require.NoError(t, err)
	return text
}

type linkServer struct {
	path, head, host string
	srv              *natsserver.Server
}

func startLinkServer(t *testing.T, name, text string) *linkServer {
	t.Helper()
	dir, host := rigDir(t), testport.LoopbackIP().String()
	s := &linkServer{path: filepath.Join(dir, "nats.conf"), host: host, head: fmt.Sprintf("server_name: %q\nlisten: %q\njetstream {\n  store_dir: %q\n}\n",
		name, net.JoinHostPort(host, strconv.Itoa(natsserver.RANDOM_PORT)), filepath.Join(dir, "jetstream"))}
	require.NoError(t, os.WriteFile(s.path, []byte(s.head+text), 0o600))
	opts, err := natsserver.ProcessConfigFile(s.path)
	require.NoError(t, err)
	opts.NoSigs = true
	if opts.LeafNode.Port != 0 {
		opts.LeafNode.Host = host
	}
	s.srv, _ = testnats.StartOptions(t, opts)
	return s
}

func (s *linkServer) reload(t *testing.T, text string) error {
	t.Helper()
	require.NoError(t, os.WriteFile(s.path, []byte(s.head+text), 0o600))
	return s.srv.Reload()
}

func (s *linkServer) mirrorReaders(t *testing.T, stream string) []string {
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

type movedStream struct {
	account, stream, subject string
	old, mirror              jetstream.Stream
	operator                 jetstream.JetStream
}

func (m *movedStream) last(t *testing.T) uint64 {
	t.Helper()
	info, err := m.old.Info(rigContext(t))
	require.NoError(t, err)
	return info.State.LastSeq
}

func (m *movedStream) startMirror(t *testing.T, newServer *linkServer) {
	t.Helper()
	testwait.Until(t, "the old servers to take the calls of "+m.stream+"'s mirror", func() (int, bool) {
		link, err := newServer.srv.LookupAccount(natslayout.HubLinkAccount)
		require.NoError(t, err)
		interest := link.Interest(natslayout.OldHubAPI + ".CONSUMER.CREATE." + m.stream)
		return interest, interest > 0
	})
	var err error
	m.mirror, err = m.operator.CreateStream(rigContext(t), jetstream.StreamConfig{Name: m.stream, Storage: jetstream.FileStorage, Mirror: &jetstream.StreamSource{
		Name: m.stream, External: &jetstream.ExternalStream{APIPrefix: natslayout.OldHubAPI, DeliverPrefix: natslayout.MirrorDelivery(m.stream)},
	}})
	require.NoError(t, err)
}

func (m *movedStream) requireSameMessages(t *testing.T) {
	t.Helper()
	last := m.last(t)
	testwait.Until(t, fmt.Sprintf("the mirror of %s to reach %d", m.stream, last), func() (string, bool) {
		info, err := m.mirror.Info(rigContext(t))
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%+v of %+v", info.State, info.Mirror), info.State.LastSeq == last
	})
	kept := 0
	for seq := range last {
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

// The mirrors on the new servers fill through the link: each message under its own number, with the gaps of the old
// store, while programs go on writing to the old servers. The bodies are more than one window of the server's flow
// control, so the copy stops unless the mirror's answers cross. Nothing else crosses: a client with every right in a
// store's account reaches no other call of the old servers, a write on one side does not land on the other, and a
// message on a mirror's delivery subject that its reader did not send is not taken. The old servers judge a call
// under the mapped name as the call itself. They open the link, close it and open it again by reloads. Without the
// seed's variable they refuse the reload and serve on.
func TestTheMirrorsFillThroughTheHubLink(t *testing.T) {
	seed, key := testnats.User(t)
	t.Setenv(natslayout.HubLinkSeedVariable, seed)
	require.NoError(t, os.Unsetenv(natslayout.HubLinkSeedVariable))

	everything := natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}}
	admin := &rigStatic{name: "old-admin", grant: everything}
	limited := &rigStatic{name: "old-no-delete", grant: natsgrant.Permissions{Publish: []string{">"}, PublishDeny: []string{"$JS.API.STREAM.DELETE.>"}, Subscribe: []string{"_INBOX.>"}}}
	oldHub := linkHub(t, natslayout.StepNone, nil)
	unlinked := withStatic(t, oldHub.render(t), admin, limited)
	oldServer := startLinkServer(t, "old-hub", unlinked)
	oldAdmin := connectStatic(t, oldServer.srv.ClientURL(), admin)
	oldJS := rigJetStream(t, oldAdmin.Conn)

	newHub := linkHub(t, natslayout.StepContainment, &core.HubLink{Key: key})
	layout := newHub.layout(t, nil)
	streams := []*movedStream{
		{stream: bus.Stream, subject: "notifications.dispatch.moved"},
		{stream: topology.CIReceiptsStream, subject: "envoy.ci.receipts.moved"},
	}
	var sides []*rigStatic
	for _, m := range streams {
		m.account = layout.AccountOf(m.stream)
		sides = append(sides, &rigStatic{name: "new-" + m.account, account: m.account, grant: everything})
	}
	newServer := startLinkServer(t, "new-hub", withStatic(t, newHub.render(t), sides...))
	callout := newHub.startCallout(t, []string{newServer.srv.ClientURL()}, "released")
	defer callout.stop(t)

	oldHub.auth.Link = &core.HubLink{NewServers: net.JoinHostPort(newServer.host, strconv.Itoa(natslayout.HubLinkPort))}
	linked := withStatic(t, oldHub.render(t), admin, limited)
	require.ErrorContains(t, oldServer.reload(t, linked), natslayout.HubLinkSeedVariable)
	_, err := natsserver.ProcessConfigFile(oldServer.path)
	require.ErrorContains(t, err, natslayout.HubLinkSeedVariable, "a server starts on a linked file without the seed")
	require.Zero(t, oldServer.srv.NumLeafNodes())
	requireNoRespondersTo(t, oldAdmin.Conn, natslayout.OldHubAPI+".INFO", nil)
	requireAPIAnswer(t, oldAdmin.Conn, "$JS.API.INFO", nil)
	t.Setenv(natslayout.HubLinkSeedVariable, seed)
	require.NoError(t, oldServer.reload(t, linked))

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
		operator, err := service(t, newServer.srv.ClientURL(), natsgrant.KindOperator, natslayout.OperatorUser(m.account), "")
		require.NoError(t, err)
		m.operator = rigJetStream(t, operator.Conn)
		m.startMirror(t, newServer)
		for n := range 50 {
			_, err := oldJS.Publish(rigContext(t), m.subject, body(150+n))
			require.NoError(t, err)
		}
	}
	for _, m := range streams {
		m.requireSameMessages(t)
	}

	log, receipts := streams[0], streams[1]
	inLog, inReceipts := connectStatic(t, newServer.srv.ClientURL(), sides[0]), connectStatic(t, newServer.srv.ClientURL(), sides[1])
	before := log.last(t)
	for _, call := range []string{"INFO", "STREAM.DELETE." + log.stream, "STREAM.PURGE." + log.stream, "STREAM.INFO." + log.stream, "STREAM.MSG.GET." + log.stream, "CONSUMER.CREATE." + receipts.stream} {
		requireNoRespondersTo(t, inLog.Conn, natslayout.OldHubAPI+"."+call, nil)
	}
	for _, call := range []string{"STREAM.DELETE." + receipts.stream, "CONSUMER.CREATE." + log.stream} {
		requireNoRespondersTo(t, inReceipts.Conn, natslayout.OldHubAPI+"."+call, nil)
	}
	for _, subject := range []string{log.subject, receipts.subject} {
		requireNoRespondersTo(t, inLog.Conn, subject, nil)
		requireNoRespondersTo(t, inReceipts.Conn, subject, nil)
	}
	require.Equal(t, before, log.last(t))

	strays, err := inLog.SubscribeSync("stray.>")
	require.NoError(t, err)
	require.NoError(t, inLog.Flush())
	require.NoError(t, oldAdmin.Publish("stray.old", nil))
	for _, m := range streams {
		readers := oldServer.mirrorReaders(t, m.stream)
		require.Len(t, readers, 1)
		require.True(t, strings.HasPrefix(readers[0], natslayout.MirrorDelivery(m.stream)+"."), "%s", readers[0])
		require.NoError(t, oldAdmin.Publish(readers[0], []byte("forged")))
		_, err := oldJS.Publish(rigContext(t), m.subject, []byte("real"))
		require.NoError(t, err)
		m.requireSameMessages(t)
	}
	require.NoError(t, inLog.Flush())
	pending, _, err := strays.Pending()
	require.NoError(t, err)
	require.Zero(t, pending, "a message of the old servers reached %s", log.account)

	noDelete := connectStatic(t, oldServer.srv.ClientURL(), limited)
	earlier := noDelete.LastError()
	require.NoError(t, noDelete.Publish(natslayout.OldHubAPI+".STREAM.DELETE."+receipts.stream, nil))
	requireNewViolation(t, noDelete, earlier, "Publish", "$JS.API.STREAM.DELETE."+receipts.stream)
	requireAPIAnswer(t, noDelete.Conn, natslayout.OldHubAPI+".STREAM.INFO."+receipts.stream, nil)

	reload := func(text string, links int) {
		t.Helper()
		require.NoError(t, oldServer.reload(t, text))
		testwait.Until(t, fmt.Sprintf("%d link on each side", links), func() ([]int, bool) {
			held := []int{newServer.srv.NumLeafNodes(), oldServer.srv.NumLeafNodes()}
			return held, slices.Equal(held, []int{links, links})
		})
	}
	for _, m := range streams {
		require.NoError(t, m.operator.DeleteStream(rigContext(t), m.stream))
	}
	reload(unlinked, 0)
	reload(linked, 1)
	for _, m := range streams {
		m.startMirror(t, newServer)
	}
	for _, m := range streams {
		m.requireSameMessages(t)
	}
}
