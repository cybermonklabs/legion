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
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	deniedStore  = "envoy_context_records"
	flowConsumer = "marks-1"
	flowDeliver  = "fixture.deliver." + flowConsumer
	flowPending  = 4
)

const (
	lastConsumerHeader = "Nats-Last-Consumer"
	lastStreamHeader   = "Nats-Last-Stream"
)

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

func flowOwner(account string) *rigStatic {
	return &rigStatic{name: "fixture-flow-owner", account: account,
		grant: natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"_INBOX.>", flowDeliver}}}
}

func createFlowConsumer(t *testing.T, conn *natsgo.Conn, bucket string) (jetstream.KeyValue, jetstream.PushConsumer) {
	t.Helper()
	js := rigJetStream(t, conn)
	kv, err := js.CreateKeyValue(rigContext(t), jetstream.KeyValueConfig{Bucket: bucket, Storage: jetstream.MemoryStorage})
	require.NoError(t, err)
	consumer, err := js.CreateOrUpdatePushConsumer(rigContext(t), kvStream(bucket), jetstream.ConsumerConfig{
		Durable: flowConsumer, DeliverSubject: flowDeliver, AckPolicy: jetstream.AckFlowControlPolicy,
		FlowControl: true, IdleHeartbeat: time.Second, MaxAckPending: flowPending,
	})
	require.NoError(t, err)
	return kv, consumer
}

func putRecords(t *testing.T, kv jetstream.KeyValue, n int) {
	t.Helper()
	for i := range n {
		_, err := kv.Put(rigContext(t), fmt.Sprintf("record.%d", i), []byte("record"))
		require.NoError(t, err)
	}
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
		require.NoError(t, err, "the consumer asked for no flow control after delivering %+v", last)
		if strings.HasPrefix(msg.Reply, "$JS.FC.") {
			require.NotZero(t, last.Stream, "the consumer asked for flow control before any delivery")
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
	require.Equal(t, before, floors(t, consumer), "a client's flow-control reply on %s moved the consumer's floors", msg.Subject)
}

func requireOnlyTheOwnerMovesTheFloors(t *testing.T, url string, owner, client *rigStatic) {
	t.Helper()
	side := static(t, url, owner.name, owner.seed)
	kv, consumer := createFlowConsumer(t, side.Conn, deniedStore)
	sub, err := side.SubscribeSync(flowDeliver)
	require.NoError(t, err)
	require.NoError(t, side.Flush())
	putRecords(t, kv, flowPending+2)
	reply, last := heldFlowControl(t, sub)
	before := floors(t, consumer)
	require.Less(t, before.Consumer, last.Consumer, "the delivery the reply answers is not above the consumer floor")
	require.Less(t, before.Stream, last.Stream, "the delivery the reply answers is not above the stream floor")
	c := static(t, url, client.name, client.seed)
	for _, subject := range []string{reply, otherForm(reply)} {
		requireRefusedReply(t, c, flowControlReply(subject, last), consumer, before)
	}
	require.NoError(t, side.PublishMsg(flowControlReply(reply, last)))
	require.NoError(t, side.Flush())
	require.Equal(t, last, floors(t, consumer), "the owner's reply on %s moved the floors elsewhere", reply)
}

func TestAClientFlowControlPublishMovesNoFloorOfTheDeniedStore(t *testing.T) {
	t.Parallel()
	for _, row := range flagRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, natslayout.StepNone)
			owner := flowOwner("")
			client := &rigStatic{name: "fixture-flow-control-client",
				grant: natsgrant.WithFlowControlDeny(natsgrant.Permissions{Publish: []string{"$JS.FC.>"}, Subscribe: []string{"_INBOX.>"}})}
			s := startRigServer(t, "layout-default-"+row.name, flowControlFlag(row.on), withStatic(t, h.text(t, natslayout.Layout{}), owner, client))
			requireOnlyTheOwnerMovesTheFloors(t, s.url, owner, client)
		})
	}
}

type consumerAnswer struct {
	Stream string `json:"stream_name"`
	Name   string `json:"name"`
	Error  *struct {
		ErrCode uint16 `json:"err_code"`
	} `json:"error"`
}

func readConsumerAnswer(t *testing.T, msg *natsgo.Msg) consumerAnswer {
	t.Helper()
	var a consumerAnswer
	require.NoError(t, json.Unmarshal(msg.Data, &a), "%s", msg.Data)
	return a
}

func requireTheExportersAnswer(t *testing.T, msg *natsgo.Msg) {
	t.Helper()
	a := readConsumerAnswer(t, msg)
	require.Nil(t, a.Error, "%s", msg.Data)
	require.Equal(t, consumerAnswer{Stream: marksStream, Name: flowConsumer}, a, "%s", msg.Data)
}

var streamNotFound = natsserver.NewJSStreamNotFoundError().ErrCode

func TestAJetStreamRequestIntoAStoreAccountGetsOneAnswerOnlyUnderAnAlias(t *testing.T) {
	t.Parallel()
	asker := func(t *testing.T, alias string) *rigClient {
		t.Helper()
		h := newRigHub(t, natslayout.StepContainment)
		l := h.layout(t, nil)
		layoutServiceImport(t, &l, natslayout.JetStreamAccount, natslayout.StoreAccount, marksInfo, alias)
		owner := flowOwner(natslayout.StoreAccount)
		asks := &rigStatic{name: "fixture-info-requester", account: natslayout.JetStreamAccount,
			grant: natsgrant.Permissions{Publish: []string{marksInfo, marksInfoAlias}, Subscribe: []string{"_INBOX.>"}}}
		s := startRigServer(t, "layout-alias", "", withStatic(t, h.text(t, l), owner, asks))
		createFlowConsumer(t, static(t, s.url, owner.name, owner.seed).Conn, strings.TrimPrefix(marksStream, "KV_"))
		return static(t, s.url, asks.name, asks.seed)
	}
	t.Run("alias", func(t *testing.T) {
		t.Parallel()
		c := asker(t, marksInfoAlias)
		got := answered(t, c.Conn, marksInfoAlias, nil)
		require.Len(t, got, 1, "the request on the alias")
		requireTheExportersAnswer(t, got[0])
		got = answered(t, c.Conn, marksInfo, nil)
		require.Len(t, got, 1, "the request under its own name")
		a := readConsumerAnswer(t, got[0])
		require.NotNil(t, a.Error, "Notifications answered its own request with STORE's info: %s", got[0].Data)
		require.Equal(t, streamNotFound, a.Error.ErrCode, "%s", got[0].Data)
	})
	t.Run("same-name", func(t *testing.T) {
		t.Parallel()
		got := answered(t, asker(t, "").Conn, marksInfo, nil)
		require.Len(t, got, 2, "the request that crosses under its own name")
		var exporters, notFound int
		for _, msg := range got {
			if a := readConsumerAnswer(t, msg); a.Error != nil {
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

var watcherRows = []struct {
	name string
	step natslayout.Step
	on   bool
}{
	{"first-hold/flag-off", natslayout.StepFirstHold, false},
	{"first-hold/flag-on", natslayout.StepFirstHold, true},
	{"containment/flag-off", natslayout.StepContainment, false},
	{"containment/flag-on", natslayout.StepContainment, true},
}

func TestAnotherBucketsWatcherKeepsItsFlowControl(t *testing.T) {
	t.Parallel()
	for _, row := range watcherRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, row.step)
			l := h.layout(t, nil)
			holder := holderOf(t, l, kvStream(bus.InterestBucket))
			store := &rigStatic{name: "layout-admin-" + strings.ToLower(holder), account: holder, grant: adminGrant}
			observer := &rigStatic{name: "fixture-interests-flow-control-observer", account: holder,
				grant: natsgrant.Permissions{Publish: []string{"layout.none"}, Subscribe: []string{"$JS.FC.>"}}}
			i := slices.IndexFunc(h.auth.Users, func(u core.User) bool { return u.Name == rigListener })
			require.GreaterOrEqual(t, i, 0)
			inbox := strings.TrimSuffix(natsgo.InboxPrefix, ".")
			if row.step == natslayout.StepContainment {
				inbox = listenerPrefix(rigListener, holder)
				subscribe := *h.auth.Users[i].Subscribe
				subscribe.Allow = append(slices.Clone(subscribe.Allow), inbox+".>")
				h.auth.Users[i].Subscribe = &subscribe
			}
			s := startRigServer(t, "layout-watcher-"+strings.ReplaceAll(row.name, "/", "-"), flowControlFlag(row.on), withStatic(t, h.text(t, l), store, observer))
			grant := h.auth.Users[i].Publish
			require.Contains(t, grant.Allow, "$JS.FC."+kvStream(bus.InterestBucket)+".>")
			deniesNoContextForm := func(t *testing.T) {
				t.Helper()
				for _, form := range natsgrant.FlowControlDenyForms() {
					require.NotContains(t, grant.Deny, form, "the listener grant denies %s for its interests-bucket allow", form)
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

			listener := static(t, s.url, rigListener, h.seeds[rigListener], natsgo.CustomInboxPrefix(inbox))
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
