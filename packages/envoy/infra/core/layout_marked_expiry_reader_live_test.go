package core_test

import (
	"encoding/json"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslevel"
	"github.com/sjawhar/envoy/topology"
)

// markedReaderWidened are the kinds that the auth service answers here with a grant widened to every
// JetStream API call: the owners that keep a call on a provisioned reader (Dispatch pulls and
// acknowledges it, Topology creates it), and two that keep a reset of readers of their own (fan-out,
// the catchup store). The service still joins the protected readers' denies for each kind's owner to
// that grant, as it does to each grant it issues.
var markedReaderWidened = []string{natsgrant.KindDispatch, natsgrant.KindTopology, natsgrant.KindFanout, natsgrant.KindCatchupStore}

// markedReaderLogin is a login of the auth service at the hub's level, with the calls of the three that
// its own allow reaches.
type markedReaderLogin struct {
	kind    string
	c       *rigClient
	reaches []string
}

type markedReaderCall struct {
	name, subject string
	body          []byte
}

// markedReaderCalls are the pause, reset and delete of consumer on ENVOY_KEPT_NOTICES, in the order that
// leaves the consumer to delete last.
func markedReaderCalls(t *testing.T, consumer string) []markedReaderCall {
	t.Helper()
	pause, err := json.Marshal(map[string]any{"pause_until": time.Now().Add(time.Hour).UTC()})
	require.NoError(t, err)
	durable := topology.KeptNoticesStream + "." + consumer
	return []markedReaderCall{
		{"PAUSE", "$JS.API.CONSUMER.PAUSE." + durable, pause},
		{"RESET", "$JS.API.CONSUMER.RESET." + durable, nil},
		{"DELETE", "$JS.API.CONSUMER.DELETE." + durable, nil},
	}
}

// markedReaderGrants writes calloutd's -service-grants directory: each kind of markedReaderWidened
// publishes every JetStream API call and hears its own inbox.
func markedReaderGrants(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, kind := range markedReaderWidened {
		inbox := rigService(t, kind).inbox
		if inbox == "" {
			inbox = "_INBOX"
		}
		grant, err := json.Marshal(natsgrant.Permissions{Publish: []string{"$JS.API.>"}, Subscribe: []string{inbox + ".>"}})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, kind+".json"), grant, 0o600))
	}
	return dir
}

// markedReaderConfig is declared's configuration, with no field that this rig's one server in memory
// cannot take.
func markedReaderConfig[T any](t *testing.T, declared any) T {
	t.Helper()
	encoded, err := json.Marshal(declared)
	require.NoError(t, err)
	var config T
	require.NoError(t, json.Unmarshal(encoded, &config))
	return config
}

// markedReaderState is what a pause, reset or delete of the reader would change.
func markedReaderState(t *testing.T, stream jetstream.Stream, name string) string {
	t.Helper()
	consumer, err := stream.Consumer(rigContext(t), name)
	require.NoError(t, err, "the reader %s is gone", name)
	info, err := consumer.Info(rigContext(t))
	require.NoError(t, err)
	return "delivered " + strconv.FormatUint(info.Delivered.Stream, 10) + ", acknowledged " + strconv.FormatUint(info.AckFloor.Stream, 10) +
		", pending " + strconv.FormatUint(info.NumPending, 10) + ", paused " + strconv.FormatBool(info.Paused)
}

// A login at level 9 is refused the pause, reset and delete of Dispatch's marked-expiry reader,
// dispatch-marked-expiries on ENVOY_KEPT_NOTICES (natsgrant/protected.go, addOn of
// topology.MarkedExpiryDurable; natslevel/records/9.json), and no owner is exempt. Each login signs in
// through the auth service's real decision at the hub's level: the held operator with its own grant,
// whose delete of any reader (CONSUMER.DELETE.*.*) reaches this one, and Dispatch, Topology, fan-out
// and the catchup store with a grant widened to every JetStream API call, so that the deny alone
// can refuse them. The control in the same run: each login is allowed each call that its allow reaches
// on a reader of the same stream that is not protected, so the server knows the pause and the reset,
// and a refusal is the deny's. Today's servers hold the stream and the reader, which nothing changes;
// on the new servers, where neither stands, the same calls are refused by the server before any
// account's JetStream sees them, and the control calls are not.
func TestALevelNineLoginIsRefusedTheDeletePauseAndResetOfTheMarkedExpiryReader(t *testing.T) {
	t.Parallel()
	for name, step := range map[string]natslayout.Step{"todays-servers": natslayout.StepNone, "new-servers": natslayout.StepNative} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			markedReaderRefusals(t, step)
		})
	}
}

func markedReaderRefusals(t *testing.T, step natslayout.Step) {
	var h *rigHub
	if step == natslayout.StepNative {
		h = newNativeHub(t)
	} else {
		h = newRigHub(t, step)
	}
	level := natslevel.Newest()
	h.auth.LoginLevel = &level
	h.grants = markedReaderGrants(t)
	admin := adminIn("")
	var s *rigServer
	var urls []string
	if step == natslayout.StepNative {
		c := startRigCluster(t, h.text(t, h.layout(t, nil)))
		c.awaitMetaLeader(t)
		s, urls = c.servers[0], c.urls()
	} else {
		s = startRigServer(t, "layout-marked-reader", "", withStatic(t, h.text(t, natslayout.Layout{}), admin))
		urls = []string{s.url}
	}
	// The new servers' auth service holds no operator phase (cipherd's onNewServers); today's holds
	// the operator in its held phase, whose grant deletes any reader.
	phase := string(natsgrant.OperatorPhaseHeld)
	if step == natslayout.StepNative {
		phase = ""
	}
	h.startCallout(t, urls, phase)

	logins := make([]markedReaderLogin, 0, 1+len(markedReaderWidened))
	for _, kind := range append([]string{natsgrant.KindOperator}, markedReaderWidened...) {
		c, err := service(t, s.url, kind, "", "")
		if err != nil && step == natslayout.StepNative {
			t.Logf("%s holds no login on the new servers: %v", kind, err)
			continue
		}
		require.NoError(t, err, "%s signs in", kind)
		tags := markedReaderTags(t, s, c)
		t.Logf("%s signs in to account %s with tags %v", kind, s.account(t, c.Conn), tags)
		require.Contains(t, tags, natslevel.Tag(level), "%s is not signed at the hub's level %d", kind, level)
		reaches := []string{"PAUSE", "RESET", "DELETE"}
		if kind == natsgrant.KindOperator {
			reaches = []string{"DELETE"}
			if step == natslayout.StepNative {
				reaches = nil
			}
		}
		logins = append(logins, markedReaderLogin{kind: kind, c: c, reaches: reaches})
	}
	kinds := make([]string, 0, len(logins))
	for _, l := range logins {
		kinds = append(kinds, l.kind)
	}
	require.Subset(t, kinds, []string{natsgrant.KindDispatch, natsgrant.KindTopology}, "the owners of the reader sign in")
	t.Logf("the hub's level is %d; the logins: %v", level, kinds)

	var stream jetstream.Stream
	state := ""
	if step != natslayout.StepNative {
		kept := slices.IndexFunc(topology.Declared(), func(s topology.Store) bool { return s.Name() == topology.KeptNoticesStream })
		require.GreaterOrEqual(t, kept, 0, "topology declares no %s", topology.KeptNoticesStream)
		declared := topology.Declared()[kept]
		config := markedReaderConfig[jetstream.StreamConfig](t, declared.Config())
		config.Storage, config.Replicas, config.MaxBytes, config.Placement, config.Compression = jetstream.MemoryStorage, 1, -1, nil, jetstream.NoCompression
		store := static(t, s.url, admin.name, admin.seed)
		var err error
		stream, err = rigJetStream(t, store.Conn).CreateStream(rigContext(t), config)
		require.NoError(t, err)
		reader := markedReaderConfig[jetstream.ConsumerConfig](t, declared.Consumers[0].Config)
		require.Equal(t, topology.MarkedExpiryDurable, reader.Durable)
		readers := []jetstream.ConsumerConfig{reader}
		for _, l := range logins {
			control := reader
			control.Durable = "cipher-control-" + l.kind
			readers = append(readers, control)
		}
		for _, config := range readers {
			_, err := stream.CreateOrUpdateConsumer(rigContext(t), config)
			require.NoError(t, err, "create the reader %s", config.Durable)
		}
		for i := range 3 {
			storeOn(t, store.Conn, topology.MarkedExpirySubject, "marked notice "+strconv.Itoa(i))
		}
		consumer, err := stream.Consumer(rigContext(t), topology.MarkedExpiryDurable)
		require.NoError(t, err)
		batch, err := consumer.Fetch(2, jetstream.FetchMaxWait(5*time.Second))
		require.NoError(t, err)
		for msg := range batch.Messages() {
			require.NoError(t, msg.DoubleAck(rigContext(t)))
		}
		require.NoError(t, batch.Error())
		state = markedReaderState(t, stream, topology.MarkedExpiryDurable)
		require.Equal(t, "delivered 2, acknowledged 2, pending 1, paused false", state)
	}

	for _, l := range logins {
		for _, call := range markedReaderCalls(t, topology.MarkedExpiryDurable) {
			requireRefusedPublish(t, l.c, call.subject, l.c.NewInbox(), call.body)
			reach := "its allow reaches it, so the deny refuses it"
			if !slices.Contains(l.reaches, call.name) {
				reach = "its allow does not reach it"
			}
			t.Logf("%s's %s of %s is refused: %s", l.kind, call.name, topology.MarkedExpiryDurable, reach)
		}
	}
	if stream != nil {
		require.Equal(t, state, markedReaderState(t, stream, topology.MarkedExpiryDurable), "a refused call changed the reader")
	}

	for _, l := range logins {
		control := "cipher-control-" + l.kind
		for _, call := range markedReaderCalls(t, control) {
			if !slices.Contains(l.reaches, call.name) {
				continue
			}
			if stream == nil {
				answer := markedReaderUnrefused(t, l.c, call.subject, call.body)
				t.Logf("control: %s's %s of %s passes the server's permissions and is answered %s", l.kind, call.name, control, answer)
				continue
			}
			answer := requireAPIAnswer(t, l.c.Conn, call.subject, call.body)
			t.Logf("control: %s's %s of %s is answered %s", l.kind, call.name, control, answer.Data)
			switch call.name {
			case "PAUSE":
				require.Contains(t, string(answer.Data), `"paused":true`)
			case "DELETE":
				require.Contains(t, string(answer.Data), `"success":true`)
				require.False(t, consumerExists(t, stream, control), "%s's delete left %s", l.kind, control)
			}
		}
	}
}

// markedReaderUnrefused sends subject as a request from c and requires that the server sends c no
// permissions violation for it; it returns what answers the request within noAnswer.
func markedReaderUnrefused(t *testing.T, c *rigClient, subject string, body []byte) string {
	t.Helper()
	inbox := c.NewInbox()
	sub, err := c.SubscribeSync(inbox)
	require.NoError(t, err)
	defer func() { _ = sub.Unsubscribe() }()
	before := c.LastError()
	require.NoError(t, c.PublishRequest(subject, inbox, body))
	require.NoError(t, c.Flush())
	if after := c.LastError(); after != before {
		v, ok := violationOf(after)
		require.False(t, ok && v.subject == subject, "the server refused %s: %v", subject, after)
	}
	msg, err := sub.NextMsg(noAnswer)
	if err != nil {
		return "nothing (" + err.Error() + ")"
	}
	return "status " + msg.Header.Get("Status") + " " + string(msg.Data)
}

// markedReaderTags are the tags that the server holds for c's connection: the auth service's level tag.
func markedReaderTags(t *testing.T, s *rigServer, c *rigClient) []string {
	t.Helper()
	cid, err := c.GetClientID()
	require.NoError(t, err)
	connz, err := s.srv.Connz(&natsserver.ConnzOptions{CID: cid, Username: true})
	require.NoError(t, err)
	require.Len(t, connz.Conns, 1)
	return []string(connz.Conns[0].Tags)
}
