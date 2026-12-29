package core_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	epochConsumer = "ctx-epoch-1"
	epochDeliver  = "envoyctx.deliver." + epochConsumer
	epochAPI      = "$JS.envoyctx.API"
	epochPending  = 4
)

const (
	lastConsumerHeader = "Nats-Last-Consumer"
	lastStreamHeader   = "Nats-Last-Stream"
)

var contextFlowForms = []string{"$JS.FC.KV_envoy_context_records.>", "$JS.FC._.*.KV_envoy_context_records.>"}

func flowControlFlag(on bool) string {
	if !on {
		return ""
	}
	return "feature_flags { js_ack_fc_v2: true }\n"
}

var flagRows = []struct {
	name string
	on   bool
}{{"flag-off", false}, {"flag-on", true}}

func startContextRig(t *testing.T, mutate func(*natslayout.Layout), on bool, added ...*rigStatic) (natslayout.Layout, *rigServer) {
	t.Helper()
	h := newRigHub(t, natslayout.StepContainment)
	in := contextInputs()
	l := h.layout(t, &in)
	if mutate != nil {
		mutate(&l)
	}
	return l, startRigServer(t, "layout-context", flowControlFlag(on), withStatic(t, h.text(t, l), added...))
}

func epochOwner(account string) *rigStatic {
	return &rigStatic{name: "layout-epoch-owner-" + strings.ToLower(account), account: account,
		grant: natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"_INBOX.>", epochDeliver}}}
}

func flowControlClient(account string) *rigStatic {
	return &rigStatic{name: "fixture-flow-control-client-" + strings.ToLower(account), account: account,
		grant: natsgrant.WithFlowControlDeny(natsgrant.Permissions{Publish: []string{"$JS.FC.>"}, Subscribe: []string{"_INBOX.>"}})}
}

func createEpoch(t *testing.T, conn *natsgo.Conn) (jetstream.KeyValue, jetstream.PushConsumer) {
	t.Helper()
	js := rigJetStream(t, conn)
	kv, err := js.CreateKeyValue(rigContext(t), jetstream.KeyValueConfig{Bucket: native.ContextRecordsBucket, Storage: jetstream.MemoryStorage})
	require.NoError(t, err)
	consumer, err := js.CreateOrUpdatePushConsumer(rigContext(t), kvStream(native.ContextRecordsBucket), jetstream.ConsumerConfig{
		Durable: epochConsumer, DeliverSubject: epochDeliver, AckPolicy: jetstream.AckFlowControlPolicy,
		FlowControl: true, IdleHeartbeat: time.Second, MaxAckPending: epochPending,
	})
	require.NoError(t, err)
	return kv, consumer
}

func putRecords(t *testing.T, kv jetstream.KeyValue, from, n int) uint64 {
	t.Helper()
	var last uint64
	for i := from; i < from+n; i++ {
		seq, err := kv.Put(rigContext(t), fmt.Sprintf("head.c%d", i), []byte("record"))
		require.NoError(t, err)
		last = seq
	}
	return last
}

func floors(t *testing.T, consumer jetstream.PushConsumer) natsgo.SequencePair {
	t.Helper()
	info, err := consumer.Info(rigContext(t))
	require.NoError(t, err)
	return natsgo.SequencePair{Consumer: info.AckFloor.Consumer, Stream: info.AckFloor.Stream}
}

func heldFlowControl(t *testing.T, sub *natsgo.Subscription) (string, natsgo.SequencePair) {
	t.Helper()
	var last natsgo.SequencePair
	for {
		msg, err := sub.NextMsg(testwait.UntilGiveUp(t))
		require.NoError(t, err, "the epoch consumer asked for no flow control after delivering %+v", last)
		if strings.HasPrefix(msg.Reply, "$JS.FC.") {
			require.NotZero(t, last.Stream, "the epoch consumer asked for flow control before any delivery")
			return msg.Reply, last
		}
		if meta, err := msg.Metadata(); err == nil {
			last = meta.Sequence
		}
	}
}

func flowControlReply(subject string, last natsgo.SequencePair) *natsgo.Msg {
	msg := natsgo.NewMsg(subject)
	msg.Header.Set(lastConsumerHeader, strconv.FormatUint(last.Consumer, 10))
	msg.Header.Set(lastStreamHeader, strconv.FormatUint(last.Stream, 10))
	return msg
}

func otherForm(subject string) string {
	tokens := strings.Split(subject, ".")
	if tokens[2] == "_" {
		return "$JS.FC." + strings.Join(tokens[4:], ".")
	}
	return "$JS.FC._.Hh1." + strings.Join(tokens[2:], ".")
}

func requireRefusedReply(t *testing.T, c *rigClient, msg *natsgo.Msg, consumer jetstream.PushConsumer, before natsgo.SequencePair) {
	t.Helper()
	lastErr := c.LastError()
	require.NoError(t, c.PublishMsg(msg))
	requireNewViolation(t, c, lastErr, "Publish", msg.Subject)
	require.Equal(t, before, floors(t, consumer), "a client's flow-control reply on %s moved the epoch consumer's floors", msg.Subject)
}

func requireOnlyTheTwinMovesTheFloors(t *testing.T, url string, store, twin, client *rigStatic) (jetstream.KeyValue, jetstream.PushConsumer, natsgo.SequencePair) {
	t.Helper()
	kv, consumer := createEpoch(t, static(t, url, store.name, store.seed).Conn)
	twinSide := static(t, url, twin.name, twin.seed)
	sub, err := twinSide.SubscribeSync(epochDeliver)
	require.NoError(t, err)
	require.NoError(t, twinSide.Flush())
	putRecords(t, kv, 1, epochPending+2)
	reply, last := heldFlowControl(t, sub)
	before := floors(t, consumer)
	require.Less(t, before.Consumer, last.Consumer, "the delivery the reply answers is not above the consumer floor")
	require.Less(t, before.Stream, last.Stream, "the delivery the reply answers is not above the stream floor")
	c := static(t, url, client.name, client.seed)
	for _, subject := range []string{reply, otherForm(reply)} {
		requireRefusedReply(t, c, flowControlReply(subject, last), consumer, before)
	}
	require.NoError(t, twinSide.PublishMsg(flowControlReply(reply, last)))
	require.NoError(t, twinSide.Flush())
	require.Equal(t, last, floors(t, consumer), "the authorized reply on %s moved the floors elsewhere", reply)
	require.NoError(t, sub.Unsubscribe())
	return kv, consumer, last
}

func sourceEpoch(t *testing.T, conn *natsgo.Conn) jetstream.Stream {
	t.Helper()
	stream, err := rigJetStream(t, conn).CreateStream(rigContext(t), jetstream.StreamConfig{
		Name: "LAYOUT_CONTEXT_SOURCED", Storage: jetstream.MemoryStorage,
		Sources: []*jetstream.StreamSource{{
			Name:     kvStream(native.ContextRecordsBucket),
			External: &jetstream.ExternalStream{APIPrefix: epochAPI},
			Consumer: &jetstream.StreamConsumerSource{Name: epochConsumer, DeliverSubject: epochDeliver},
		}},
	})
	require.NoError(t, err)
	return stream
}

// A client cannot answer the context source's flow control: a fixture identity whose allow is
// every flow-control subject, built through the rule, publishes a reply on the epoch consumer's
// outstanding flow-control subject, and on the same reply in the other form, with headers above both
// floors, and is refused each, with both floors where they were; then the test's own authorized
// connection publishes the same reply on the same subject, still outstanding, and both floors move
// to its sequences. The consumer is a push consumer acknowledged by flow control, the one shape
// whose floors such a reply moves. It runs with js_ack_fc_v2 off (flag-off), whose replies take the
// first form, and on (flag-on), whose replies take the second, on a server with no domain and no
// layout; and on the containment render with the fixture context-source rows (crossing-import),
// where the context records sit in STORE, Notifications receives the epoch consumer's deliveries and
// both forms of the crossing import's local subject are the client's to try, after which a fixture
// stream of Notifications sources the records through the crossing and the server's own replies move
// the floors to the last record.
func TestAClientFlowControlPublishMovesNoSourceFloor(t *testing.T) {
	t.Parallel()
	for _, row := range flagRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, natslayout.StepNone)
			owner, client := epochOwner(""), flowControlClient("")
			s := startRigServer(t, "layout-default-"+row.name, flowControlFlag(row.on), withStatic(t, h.text(t, natslayout.Layout{}), owner, client))
			requireOnlyTheTwinMovesTheFloors(t, s.url, owner, owner, client)
		})
	}
	t.Run("crossing-import", func(t *testing.T) {
		t.Parallel()
		for _, row := range flagRows {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				store, twin, client := epochOwner(natslayout.StoreAccount), epochOwner(natslayout.JetStreamAccount), flowControlClient(natslayout.JetStreamAccount)
				_, s := startContextRig(t, nil, row.on, store, twin, client)
				kv, consumer, answered := requireOnlyTheTwinMovesTheFloors(t, s.url, store, twin, client)
				sourced := sourceEpoch(t, static(t, s.url, twin.name, twin.seed).Conn)
				last := putRecords(t, kv, epochPending+3, 2*epochPending)
				testwait.Until(t, "the server's replies move the epoch consumer's floors to the last record", func() (natsgo.SequencePair, bool) {
					got := floors(t, consumer)
					return got, got.Stream == last
				})
				require.Equal(t, last-answered.Stream, streamMsgs(t, sourced), "the fixture stream holds other than the records past the floor")
			})
		}
	})
}

// The server's flow-control reply crosses into the context records' account exactly once: on the
// containment render with the fixture context-source rows, a fixture stream of Notifications
// sources the context records through the epoch consumer, and every reply its flow control carries
// sequences on reaches STORE once, on a subject of the form the listed pair names for the flag
// (flag-off the first, flag-on the second), until both floors reach the last record. A client of
// Notifications whose deny is the pair's publishes on either form and the server refuses it with a
// permissions violation; the test's own connection of Notifications then makes the same publish,
// which reaches STORE, and nothing the client published came before it.
func TestAServerFlowControlReplyCrossesOnce(t *testing.T) {
	t.Parallel()
	pair := natslayout.DisjointPair{
		Account:    natslayout.JetStreamAccount,
		First:      "$JS.FC.KV_envoy_context_records.>",
		Second:     "$JS.FC.*.*.KV_envoy_context_records.>",
		FirstForm:  "$JS.FC.KV_envoy_context_records.*.*",
		SecondForm: "$JS.FC._.*.KV_envoy_context_records.*.*",
		ClientDeny: contextFlowForms,
	}
	for _, row := range flagRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			store, twin := epochOwner(natslayout.StoreAccount), epochOwner(natslayout.JetStreamAccount)
			observer := &rigStatic{name: "fixture-store-flow-control-observer", account: natslayout.StoreAccount,
				grant: natsgrant.Permissions{Publish: []string{"layout.none"}, Subscribe: []string{"$JS.FC.>"}}}
			client := &rigStatic{name: "fixture-notifications-flow-control-client", account: natslayout.JetStreamAccount,
				grant: natsgrant.Permissions{Publish: []string{"$JS.FC.>"}, PublishDeny: pair.ClientDeny, Subscribe: []string{"_INBOX.>"}}}
			l, s := startContextRig(t, nil, row.on, store, twin, observer, client)
			require.Equal(t, []natslayout.DisjointPair{pair}, l.Disjoint, "the flow-control pair the containment render with the fixture rows lists")
			watching := static(t, s.url, observer.name, observer.seed)
			replies, err := watching.SubscribeSync("$JS.FC.>")
			require.NoError(t, err)
			require.NoError(t, watching.Flush())
			kv, consumer := createEpoch(t, static(t, s.url, store.name, store.seed).Conn)
			twinSide := static(t, s.url, twin.name, twin.seed)
			sourced := sourceEpoch(t, twinSide.Conn)
			last := putRecords(t, kv, 1, 3*epochPending)
			testwait.Until(t, "the server's replies move the epoch consumer's floors to the last record", func() (natsgo.SequencePair, bool) {
				got := floors(t, consumer)
				return got, got.Stream == last
			})
			require.Equal(t, last, streamMsgs(t, sourced))
			form := pair.FirstForm
			if row.on {
				form = pair.SecondForm
			}
			seen := map[string]int{}
			for _, msg := range untilFence(t, replies, twinSide, fenceSubject, "fence of the server's replies") {
				if msg.Header.Get(lastStreamHeader) == "" {
					continue
				}
				seen[msg.Subject]++
			}
			require.NotEmpty(t, seen, "no flow-control reply of the server reached STORE")
			t.Logf("the server's flow-control replies that reached STORE, each with how often: %v", seen)
			for subject, n := range seen {
				require.True(t, natsserver.SubjectMatchesFilter(subject, form), "the server's reply %s is not of the form %s", subject, form)
				require.Equal(t, 1, n, "the server's flow-control reply %s reached STORE %d times", subject, n)
			}
			c := static(t, s.url, client.name, client.seed)
			for _, subject := range []string{fenceSubject, "$JS.FC._.Hh1.KV_envoy_context_records." + epochConsumer + ".zzzz"} {
				requireRefusedPublish(t, c, subject, "", []byte("client"))
				for _, msg := range untilFence(t, replies, twinSide, subject, "twin of "+subject) {
					require.NotEqual(t, "client", string(msg.Data), "a client's flow-control publish reached STORE on %s", msg.Subject)
				}
			}
		})
	}
}

var fenceSubject = "$JS.FC.KV_envoy_context_records." + epochConsumer + ".zzzz"

func untilFence(t *testing.T, replies *natsgo.Subscription, twin *rigClient, subject, body string) []*natsgo.Msg {
	t.Helper()
	require.NoError(t, twin.Publish(subject, []byte(body)))
	require.NoError(t, twin.Flush())
	var before []*natsgo.Msg
	for {
		msg, err := replies.NextMsg(testwait.UntilGiveUp(t))
		require.NoError(t, err, "the test's own publish on %s did not reach STORE", subject)
		if string(msg.Data) == body {
			return before
		}
		before = append(before, msg)
	}
}

type epochAnswer struct {
	Stream string `json:"stream_name"`
	Name   string `json:"name"`
	Error  *struct {
		ErrCode uint16 `json:"err_code"`
	} `json:"error"`
}

func readEpochAnswer(t *testing.T, msg *natsgo.Msg) epochAnswer {
	t.Helper()
	var a epochAnswer
	require.NoError(t, json.Unmarshal(msg.Data, &a), "%s", msg.Data)
	return a
}

func requireTheExportersAnswer(t *testing.T, msg *natsgo.Msg) {
	t.Helper()
	a := readEpochAnswer(t, msg)
	require.Nil(t, a.Error, "%s", msg.Data)
	require.Equal(t, epochAnswer{Stream: kvStream(native.ContextRecordsBucket), Name: epochConsumer}, a, "%s", msg.Data)
}

var streamNotFound = natsserver.NewJSStreamNotFoundError().ErrCode

// The epoch consumer's two requests cross into Notifications under their alias and get exactly one
// answer each, the exporter's: on the containment render with the fixture context-source rows, a
// requester of Notifications asks the epoch consumer's info and its reset on their envoyctx alias
// and is answered once each, by STORE, about the epoch consumer; the same info asked under its own
// name is answered once, by Notifications' own JetStream, which holds no such stream (aliases). A
// test-only render that imports the info under its own name shows why the alias is needed: that
// request then gets two answers, Notifications' stream-not-found beside the exporter's (same-name).
// The reset has no such row: the system account's JetStream answers no reset, which the consumer
// answers in its own account.
func TestTheEpochRequestsCrossUnderTheirAlias(t *testing.T) {
	t.Parallel()
	requester := func() *rigStatic {
		return &rigStatic{name: "fixture-epoch-requester", account: natslayout.JetStreamAccount,
			grant: natsgrant.Permissions{Publish: []string{epochAPI + ".>", "$JS.API.>"}, Subscribe: []string{"_INBOX.>"}}}
	}
	t.Run("aliases", func(t *testing.T) {
		t.Parallel()
		store, asker := epochOwner(natslayout.StoreAccount), requester()
		_, s := startContextRig(t, nil, false, store, asker)
		createEpoch(t, static(t, s.url, store.name, store.seed).Conn)
		c := static(t, s.url, asker.name, asker.seed)
		for _, row := range []natslayout.ContextService{contextInfoRow, contextResetRow} {
			require.True(t, strings.HasPrefix(row.Local, epochAPI+"."), "the fixture row %s crosses under no envoyctx alias", row.Subject)
			got := answered(t, c.Conn, row.Local, nil)
			require.Len(t, got, 1, "the request on the alias %s", row.Local)
			requireTheExportersAnswer(t, got[0])
		}
		got := answered(t, c.Conn, contextInfoRow.Subject, nil)
		require.Len(t, got, 1, "the epoch consumer's info asked under its own name in Notifications")
		a := readEpochAnswer(t, got[0])
		require.NotNil(t, a.Error, "Notifications answered its own request with STORE's info: %s", got[0].Data)
		require.Equal(t, streamNotFound, a.Error.ErrCode, "%s", got[0].Data)
	})
	t.Run("same-name", func(t *testing.T) {
		t.Parallel()
		store, asker := epochOwner(natslayout.StoreAccount), requester()
		sameName := func(l *natslayout.Layout) {
			i := slices.IndexFunc(l.Accounts, func(a natslayout.Account) bool { return a.Name == natslayout.JetStreamAccount })
			require.GreaterOrEqual(t, i, 0)
			imports := l.Accounts[i].ServiceImports
			k := slices.IndexFunc(imports, func(s natslayout.ServiceImport) bool { return s.Subject == contextInfoRow.Subject })
			require.GreaterOrEqual(t, k, 0, "Notifications imports no epoch info")
			imports[k].Alias = ""
		}
		_, s := startContextRig(t, sameName, false, store, asker)
		createEpoch(t, static(t, s.url, store.name, store.seed).Conn)
		got := answered(t, static(t, s.url, asker.name, asker.seed).Conn, contextInfoRow.Subject, nil)
		require.Len(t, got, 2, "the epoch consumer's info imported under its own name")
		var exporters, notFound int
		for _, msg := range got {
			if a := readEpochAnswer(t, msg); a.Error != nil {
				require.Equal(t, streamNotFound, a.Error.ErrCode, "%s", msg.Data)
				notFound++
				continue
			}
			requireTheExportersAnswer(t, msg)
			exporters++
		}
		require.Equal(t, 1, exporters, "the exporter's answers")
		require.Equal(t, 1, notFound, "Notifications' own stream-not-found answers")
	})
}

const (
	firstFlowControlWindow = natsserver.JsFlowControlMaxPending / 16
	interestsValueSize     = 64 * 1024
	interestsValues        = 3 * firstFlowControlWindow / (2 * interestsValueSize)
)

// Another bucket's watcher keeps its flow control: with js_ack_fc_v2 off, as production runs, since
// the hub's render sets no feature flag, on the containment render a watcher of KV_envoy_interests
// under the rendered listener grant and the subscription of the listener's own reply prefix
// (todaySwitched), in CLIENTS, receives every value past the flow-control window. Its connection
// names its inboxes under that prefix's word for the account that holds the bucket, the one route a
// delivery takes from there. The connection is told of no permissions violation, and its reply to
// the flow control crosses into that account through CLIENTS' import; its grant holds neither
// context-bucket deny. With the flag on, the watcher's reply takes the second form, which KVWrite's
// first-form allow does not cover and nothing here widens: the server refuses the watcher's publish
// of it, read from the watcher's connection, and no flow-control reply of the bucket reaches the
// account that holds it. The flag-off row is the flag-on row's twin: there the same watcher's reply
// crosses.
func TestAnotherBucketsWatcherKeepsItsFlowControl(t *testing.T) {
	t.Parallel()
	for _, row := range flagRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, natslayout.StepContainment)
			l := h.layout(t, nil)
			holder := holderOf(t, l, kvStream(bus.InterestBucket))
			store := &rigStatic{name: "layout-admin-" + strings.ToLower(holder), account: holder, grant: adminGrant}
			observer := &rigStatic{name: "fixture-interests-flow-control-observer", account: holder,
				grant: natsgrant.Permissions{Publish: []string{"layout.none"}, Subscribe: []string{"$JS.FC.>"}}}
			switched := todaySwitched(t, rigListener, core.KindListener, false)
			s := startRigServer(t, "layout-containment-watcher-"+row.name, flowControlFlag(row.on), withStatic(t, h.text(t, l), store, observer, switched))

			i := slices.IndexFunc(h.auth.Users, func(u core.User) bool { return u.Name == rigListener })
			require.GreaterOrEqual(t, i, 0)
			grant := h.auth.Users[i].Publish
			require.Contains(t, grant.Allow, "$JS.FC."+kvStream(bus.InterestBucket)+".>")
			deniesNoContextForm := func(t *testing.T) {
				t.Helper()
				for _, form := range contextFlowForms {
					require.NotContains(t, grant.Deny, form, "the listener grant denies a context-bucket flow-control form for its interests-bucket allow")
				}
			}

			interests, err := rigJetStream(t, static(t, s.url, store.name, store.seed).Conn).CreateKeyValue(rigContext(t),
				jetstream.KeyValueConfig{Bucket: bus.InterestBucket, Storage: jetstream.MemoryStorage})
			require.NoError(t, err)
			value := []byte(strings.Repeat("v", interestsValueSize))
			for i := range interestsValues {
				_, err := interests.Put(rigContext(t), fmt.Sprintf("k%d", i), value)
				require.NoError(t, err)
			}
			watching := static(t, s.url, observer.name, observer.seed)
			answered, err := watching.SubscribeSync("$JS.FC.>")
			require.NoError(t, err)
			require.NoError(t, watching.Flush())

			listener := static(t, s.url, switched.name, switched.seed, natsgo.CustomInboxPrefix(listenerPrefix(rigListener, holder)))
			kv, err := rigJetStream(t, listener.Conn).KeyValue(rigContext(t), bus.InterestBucket)
			require.NoError(t, err)
			watcher, err := kv.WatchAll(rigContext(t))
			require.NoError(t, err)
			t.Cleanup(func() { _ = watcher.Stop() })
			var received atomic.Int64
			go func() {
				for update := range watcher.Updates() {
					if update != nil {
						received.Add(1)
					}
				}
			}()
			if row.on {
				secondForm := "$JS.FC._.*." + kvStream(bus.InterestBucket) + ".>"
				refused := func() bool {
					for _, line := range strings.Split(listener.errs.String(), "\n") {
						if m := permissionsViolation.FindStringSubmatch(line); m != nil && m[1] == "Publish" && natsserver.SubjectMatchesFilter(m[2], secondForm) {
							return true
						}
					}
					return false
				}
				crossed := func() int {
					pending, _, err := answered.Pending()
					require.NoError(t, err)
					return pending
				}
				testwait.Until(t, "the watcher's flow-control reply on "+secondForm+" refused, or a reply of it reaching "+holder, func() (string, bool) {
					errs := listener.errs.String()
					return errs, refused() || crossed() > 0
				})
				testwait.Span(t, noAnswer, "a refused reply comes with no answer, so the test listens for the wait before it reads what reached the bucket's account")
				require.Zero(t, crossed(), "a flow-control reply of the watcher reached %s", holder)
				require.True(t, refused(), "the server refused no flow-control reply of the watcher on %s; its connection's errors: %s", secondForm, listener.errs.String())
				deniesNoContextForm(t)
				return
			}
			testwait.Until(t, "the watcher receives every value past the flow-control window", func() (int64, bool) {
				n := received.Load()
				return n, n == interestsValues
			})
			_, err = answered.NextMsg(testwait.UntilGiveUp(t))
			require.NoError(t, err, "no flow-control reply of the watcher reached %s", holder)
			require.NotContains(t, listener.errs.String(), "Permissions Violation", "the watcher's connection was refused a publish")
			deniesNoContextForm(t)
		})
	}
}
