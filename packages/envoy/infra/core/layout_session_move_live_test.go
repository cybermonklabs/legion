package core_test

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// The records of session moves, on three servers: the accounts of today, the first hold and the
// containment cut, the last two as the declaration renders them. Each client is the one its
// deployment connects: a listener, a webhook listener, an edge listener, Dispatch and the move tool
// through the auth service, a listener host, a webhook listener host and a host as a static user.
// The move tool makes a record where the leader lists none, writes it again on the revision it read,
// is refused on an older one, and reads each store that a move is decided on. Each of the five
// listeners and Dispatch reads the record and its key at the leader. Each of them and the host is
// refused a put of it, and the host each read of it. The move tool is refused a put in each other
// bucket, the delete of a consumer and each way to read a mailbox, and the consumer stays.
//
// NATS checks no client's right to the reply address of its request. So where the accounts stand
// apart, each of the seven also sends a get of a stored value whose reply address is the record's
// key, a direct get, or a stored-message get for the edge listener, which holds no direct get: the
// value comes back into CLIENTS under that subject, and the record is as it was. A client of CLIENTS
// that may publish every subject has its put of the record answered by no responders. The accounts of
// today are one account, where no crossing keeps an answer from the bucket: that is a known limit, and
// no row here claims it is held.
//
// Each of the seven and that client also aim a stream's republish and a consumer's delivery at the
// record's key. After the containment cut the record is as it was. At the first hold it is
// overwritten, which shows that the same calls do reach a record that no account keeps from them.
func TestTheRecordsOfMovesAreReadByTheListenersAndWrittenByTheMoveToolAlone(t *testing.T) {
	t.Parallel()
	const (
		bucket   = native.TransfersBucket
		stream   = "KV_" + bucket
		key      = "$KV." + bucket + ".s1"
		topic    = "notifications.agent.p1.s1"
		consumer = "s-s1"
		mailbox  = "notifications.envoy.mailbox.session.s1"
	)
	storedGet := func(subject string) []byte { return []byte(`{"last_by_subj":"` + subject + `"}`) }
	contained := natsLayout(t, natslayout.StepContainment)
	for _, step := range append([]natslayout.Step{natslayout.StepNone}, layoutSteps...) {
		name := string(step)
		if step == natslayout.StepNone {
			name = "accounts-of-today"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			toolAccount := natslayout.MoveToolAccount
			seeds := map[string]string{
				stream:                                "$KV." + bucket + ".s0",
				bus.Stream:                            topic,
				native.MailboxStream:                  mailbox,
				kvStream(bus.InterestBucket):          "$KV." + bus.InterestBucket + ".s1",
				kvStream(bus.KnownSessionBucket):      "$KV." + bus.KnownSessionBucket + ".s1",
				kvStream(consumernames.SessionBucket): "$KV." + consumernames.SessionBucket + ".s1",
			}
			var sides map[string]*rigStatic
			var added []*rigStatic
			if step == natslayout.StepNone {
				toolAccount = natslayout.SourceGlobal
				admin := adminIn("")
				sides, added = map[string]*rigStatic{}, []*rigStatic{admin}
				for store := range seeds {
					sides[store] = admin
				}
			} else {
				sides, added = storeSides(t, natsLayout(t, step), slices.Sorted(maps.Keys(seeds))...)
			}
			for _, side := range added {
				side.grant.Subscribe = append(slices.Clone(side.grant.Subscribe), key)
			}
			everything := &rigStatic{name: "fixture-clients-everything", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"_INBOX.>", key}}}
			if step != natslayout.StepNone {
				added = append(added, everything)
			}
			r := startStepRig(t, step, nil, "", added...)
			stores := map[string]jetstream.Stream{}
			for store, seed := range seeds {
				admin := static(t, r.s.url, sides[store].name, sides[store].seed)
				subjects := bus.StreamCarriedSubjects()
				if store != bus.Stream {
					subjects = []string{strings.TrimSuffix(strings.TrimSuffix(seed, "s1"), "s0") + ">"}
				}
				stores[store] = createIn(t, admin.Conn, store, subjects...)
				storeOn(t, admin.Conn, seed, "stored "+seed)
			}
			_, err := stores[bus.Stream].CreateOrUpdateConsumer(rigContext(t), jetstream.ConsumerConfig{Durable: consumer, AckPolicy: jetstream.AckExplicitPolicy})
			require.NoError(t, err)

			fromCallout := func(kind string) *rigClient {
				c, err := service(t, r.s.url, kind, "", "")
				require.NoError(t, err, "the auth service refused %s", kind)
				return c
			}
			fromConfig := func(name string) *rigClient { return static(t, r.s.url, name, r.hub.seeds[name]) }
			tool := fromCallout(natsgrant.KindSessionMove)
			require.Equal(t, toolAccount, r.s.account(t, tool.Conn), "the move tool's account")
			host := fromConfig(rigHost)
			readers := map[string]*rigClient{
				"listener":              fromCallout(natsgrant.KindListener),
				"listener-host":         fromConfig(rigListenerHost),
				"webhook-listener":      fromCallout(natsgrant.KindWebhookListener),
				"webhook-listener-host": fromConfig(rigWebhook),
				"edge-listener":         fromCallout(natsgrant.KindEdgeListener),
				"dispatch":              fromCallout(natsgrant.KindDispatch),
			}

			requireValue := func(t *testing.T, c *rigClient, store, subject, value string) {
				t.Helper()
				var got struct {
					Message struct {
						Subject string `json:"subject"`
						Data    []byte `json:"data"`
					} `json:"message"`
				}
				require.NoError(t, json.Unmarshal(requireAPIAnswer(t, c.Conn, "$JS.API.STREAM.MSG.GET."+store, storedGet(subject)).Data, &got))
				require.Equal(t, subject, got.Message.Subject)
				require.Equal(t, value, string(got.Message.Data), "%s", subject)
			}
			api := bus.JetStreamAPI{Requests: tool.Conn}
			put := func(value string) func(ctx context.Context, revision uint64) (uint64, error) {
				return func(ctx context.Context, revision uint64) (uint64, error) {
					ack, err := rigJetStream(t, tool.Conn).Publish(ctx, key, []byte(value), jetstream.WithExpectLastSequencePerSubject(revision))
					if err != nil {
						return 0, err
					}
					return ack.Sequence, nil
				}
			}
			const value = "handed over"
			opened, err := bus.CreateIfAbsent(rigContext(t), api, stream, key, "session-move", put("open"))
			require.NoError(t, err, "the move tool's first write of a record")
			_, err = bus.CreateIfAbsent(rigContext(t), api, stream, key, "session-move", put("again"))
			require.ErrorIs(t, err, bus.ErrSubjectExists)
			read, err := bus.ReadSubject(rigContext(t), api, stream, key, "session-move")
			require.NoError(t, err)
			require.Equal(t, bus.SubjectRead{Listed: true, Seq: opened}, read)
			revision, err := put(value)(rigContext(t), read.Seq)
			require.NoError(t, err, "the move tool's write on the revision it read")
			_, err = put("late")(rigContext(t), opened)
			var refused *jetstream.APIError
			require.ErrorAs(t, err, &refused, "a write on an older revision")
			require.Equal(t, jetstream.JSErrCodeStreamWrongLastSequence, refused.ErrorCode, "a write on an older revision: %v", err)
			requireValue(t, tool, stream, key, value)
			requireKept := func(t *testing.T) {
				t.Helper()
				last, err := stores[stream].GetLastMsgForSubject(rigContext(t), key)
				require.NoError(t, err)
				require.Equal(t, value, string(last.Data), "the record")
				require.Equal(t, revision, last.Sequence, "the record's revision")
			}

			t.Run("move-tool-reads", func(t *testing.T) {
				_, err := bus.ReadSubject(rigContext(t), api, bus.Stream, topic, "session-move")
				require.NoError(t, err, "the last message of a topic")
				requireValue(t, tool, bus.Stream, topic, "stored "+topic)
				requireAPIAnswer(t, tool.Conn, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+consumer, nil)
				for _, name := range []string{consumernames.SessionBucket, bus.InterestBucket, bus.KnownSessionBucket} {
					requireValue(t, tool, kvStream(name), seeds[kvStream(name)], "stored "+seeds[kvStream(name)])
				}
			})
			t.Run("move-tool-refused", func(t *testing.T) {
				for _, a := range contained.Accounts {
					if a.JetStream == nil {
						continue
					}
					for _, store := range a.JetStream.Streams {
						if other, ok := strings.CutPrefix(store, "KV_"); ok && other != bucket {
							requireRefusedPublish(t, tool, "$KV."+other+".s1", tool.NewInbox(), []byte("refused"))
						}
					}
				}
				requireRefusedPublish(t, tool, "$JS.API.CONSUMER.DELETE."+bus.Stream+"."+consumer, tool.NewInbox(), nil)
				require.True(t, consumerExists(t, stores[bus.Stream], consumer), "the consumer is gone")
				for _, read := range []struct {
					subject string
					body    []byte
				}{
					{"$JS.API.STREAM.MSG.GET." + native.MailboxStream, storedGet(mailbox)},
					{"$JS.API.DIRECT.GET." + native.MailboxStream + "." + mailbox, nil},
					{"$JS.API.CONSUMER.CREATE." + native.MailboxStream + ".layout-mailbox", []byte(`{"stream_name":"` + native.MailboxStream + `","config":{"name":"layout-mailbox"}}`)},
				} {
					requireRefusedPublish(t, tool, read.subject, tool.NewInbox(), read.body)
				}
			})

			for name, c := range readers {
				t.Run(name+"-reads", func(t *testing.T) {
					inbox := bus.TransferReplyPrefix
					if name == "edge-listener" {
						inbox = c.NewInbox() + "."
					}
					ask := func(call string, body []byte) []byte {
						t.Helper()
						reply := inbox + strconv.Itoa(len(body))
						answers, err := c.SubscribeSync(reply)
						require.NoError(t, err)
						require.NoError(t, c.PublishRequest(call, reply, body))
						answer, err := answers.NextMsgWithContext(rigContext(t))
						require.NoError(t, err, "no answer to %s; the client's errors: %s", call, c.errs)
						require.Nil(t, apiErrorOf(answer), "%s was answered %s", call, answer.Data)
						return answer.Data
					}
					var got struct {
						Message struct{ Data []byte } `json:"message"`
					}
					require.NoError(t, json.Unmarshal(ask("$JS.API.STREAM.MSG.GET."+stream, storedGet(key)), &got))
					require.Equal(t, value, string(got.Message.Data))
					info := ask("$JS.API.STREAM.INFO."+stream, []byte(`{"subjects_filter":"`+key+`"}`))
					var listed struct {
						State struct {
							Subjects map[string]uint64 `json:"subjects"`
						} `json:"state"`
					}
					require.NoError(t, json.Unmarshal(info, &listed))
					require.Equal(t, stream, streamInfoName(t, info))
					require.Contains(t, listed.State.Subjects, key, "the leader's list of keys")
				})
			}
			t.Run("host-reads-refused", func(t *testing.T) {
				requireRefusedPublish(t, host, "$JS.API.STREAM.MSG.GET."+stream, host.NewInbox(), storedGet(key))
				requireRefusedPublish(t, host, "$JS.API.STREAM.INFO."+stream, host.NewInbox(), nil)
				requireRefusedPublish(t, host, "$JS.API.DIRECT.GET."+stream+"."+key, host.NewInbox(), nil)
				before := host.LastError()
				_, err := host.SubscribeSync(bus.TransferReplyPrefix + ">")
				require.NoError(t, err)
				requireNewViolation(t, host, before, "Subscription", bus.TransferReplyPrefix+">")
			})
			writers := maps.Clone(readers)
			writers["host"] = host
			for name, c := range writers {
				t.Run(name+"-write-refused", func(t *testing.T) {
					requireRefusedPublish(t, c, key, c.NewInbox(), []byte("refused"))
					requireKept(t)
				})
			}
			if step == natslayout.StepNone {
				return
			}

			watcher := static(t, r.s.url, everything.name, everything.seed)
			t.Run("clients-write-crosses-nowhere", func(t *testing.T) {
				requireNoRespondersTo(t, watcher.Conn, key, []byte("refused"))
				requireKept(t)
			})
			answers, err := watcher.SubscribeSync(key)
			require.NoError(t, err)
			require.NoError(t, watcher.Flush())
			known := kvStream(bus.KnownSessionBucket)
			for name, c := range writers {
				t.Run(name+"-answer-aimed-at-the-record", func(t *testing.T) {
					get, body := "$JS.API.DIRECT.GET."+known+"."+seeds[known], []byte(nil)
					if name == "edge-listener" {
						get, body = "$JS.API.STREAM.MSG.GET."+known, storedGet(seeds[known])
					}
					require.NoError(t, c.PublishRequest(get, key, body))
					require.NoError(t, c.Flush())
					msg, err := answers.NextMsg(testwait.UntilGiveUp(t))
					require.NoError(t, err, "no answer to %s; the client's errors: %s", get, c.errs)
					require.Nil(t, apiErrorOf(msg), "%s was answered %s", get, msg.Data)
					requireKept(t)
				})
			}

			t.Run("republish-and-delivery-made-from-clients", func(t *testing.T) {
				type call struct {
					subject string
					body    []byte
				}
				aimed := map[string][]call{}
				for store, s := range stores {
					config := s.CachedInfo().Config
					config.RePublish = &jetstream.RePublish{Source: seeds[store], Destination: key}
					update, err := json.Marshal(config)
					require.NoError(t, err)
					create, err := json.Marshal(map[string]any{"stream_name": store, "config": jetstream.ConsumerConfig{
						Name: "aimed", DeliverSubject: key, FilterSubject: seeds[store], AckPolicy: jetstream.AckNonePolicy,
					}})
					require.NoError(t, err)
					aimed[store] = []call{
						{"$JS.API.STREAM.UPDATE." + store, update},
						{"$JS.API.CONSUMER.CREATE." + store + ".aimed." + seeds[store], create},
						{"$JS.API.CONSUMER.CREATE." + store + ".aimed", create},
					}
				}
				for _, c := range writers {
					for _, calls := range aimed {
						for _, call := range calls {
							require.NoError(t, c.PublishRequest(call.subject, c.NewInbox(), call.body))
						}
					}
					require.NoError(t, c.Flush())
				}
				l := natsLayout(t, step)
				holder := holderOf(t, l, stream)
				var crossed []string
				for store, calls := range aimed {
					if store == stream && step == natslayout.StepFirstHold {
						continue
					}
					admin := static(t, r.s.url, sides[store].name, sides[store].seed)
					heard, err := admin.SubscribeSync(key)
					require.NoError(t, err)
					require.NoError(t, admin.Flush())
					made := false
					for _, call := range calls {
						_, err := jsRequest(t, watcher.Conn, call.subject, call.body)
						made = made || err == nil
						if step == natslayout.StepContainment && holderOf(t, l, store) == holder {
							require.ErrorIs(t, err, natsgo.ErrNoResponders, "%s crosses from CLIENTS", call.subject)
						}
					}
					if !made {
						continue
					}
					crossed = append(crossed, store)
					storeOn(t, admin.Conn, seeds[store], "aimed at the record")
					_, err = heard.NextMsg(testwait.UntilGiveUp(t))
					require.NoError(t, err, "nothing of %s reached the record's key in its account", store)
				}
				require.Contains(t, crossed, bus.Stream, "CLIENTS aimed nothing at the record, so the record proves nothing")
				if step == natslayout.StepFirstHold {
					testwait.Eventually(t, "the record is overwritten from CLIENTS", func() bool {
						last, err := stores[stream].GetLastMsgForSubject(rigContext(t), key)
						return err == nil && last.Sequence > revision
					})
					return
				}
				requireKept(t)
			})
		})
	}
}
