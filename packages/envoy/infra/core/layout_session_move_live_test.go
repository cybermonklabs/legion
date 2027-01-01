package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmove/sessionmovetest"
	envoystore "github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

// The records of session moves, on three servers: the accounts of today, the first hold and the
// containment cut, the last two as the declaration renders them. Each client is the one its
// deployment connects: a listener, a webhook listener, an edge listener, Dispatch, the listener
// beside it and the move tool through the auth service, a listener host, a webhook listener host and
// a host as a static user. The move tool makes a record where the leader lists none, writes it again
// on the revision it read, is refused on an older one, and reads each store that a move is decided
// on. The built command then moves a session under the tool's login, with a stand-in for the sign-in
// service. Each of the six listeners and Dispatch reads the record and scans the bucket at the
// leader, while the host listens on each subject that it may subscribe to and hears neither a record
// nor the address of an answer. Each of the eight is refused a put of the record, and the host each
// read of it. The move tool is refused a put in each other bucket, the delete of a consumer and each
// way to read a mailbox, and the consumer stays.
//
// NATS checks no client's right to the reply address of its request. So where the accounts stand
// apart, each of the eight also sends a get of a stored value whose reply address is the record's key,
// a direct get, or a stored-message get for the edge listener, which holds no direct get: the value
// comes back into CLIENTS under that subject, and the record is as it was. A client of CLIENTS that
// may publish every subject has its put of the record answered by no responders. The accounts of today
// are one account, where no crossing keeps an answer from the bucket: that is a known limit, and no
// row here claims it is held.
//
// After the containment cut the eight and that client also aim the republish of a new stream, the
// republish of a bucket and the delivery of a consumer at the record's key, each on the messages of a
// bucket that stands in the records' account and whose keys cross into CLIENTS. The new stream mirrors
// that bucket, since the server stores no republished message of a stream that sources one. A client
// in the records' account subscribes to the key, since the server starts a delivery only where
// somebody subscribes to exactly its subject. A write of that bucket after each try leaves the last
// number of the records' bucket as it was. At the first hold the same calls of that client each write
// the record, which shows that they reach one that no account keeps from them.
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
				"dispatch-listener":     fromCallout(natsgrant.KindDispatchListener),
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
			require.Equal(t, bus.SubjectRead{Listed: true, Seq: opened, Value: "open"}, read)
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

			watch := fromConfig(rigHost)
			var ears []*natsgo.Subscription
			for _, allow := range natsgrant.Host(rigHost).Subscribe {
				subject, queue, _ := strings.Cut(allow, " ")
				ear, err := watch.QueueSubscribeSync(subject, queue)
				require.NoError(t, err)
				ears = append(ears, ear)
			}
			require.NoError(t, watch.Flush())
			var addresses []string
			for name, c := range readers {
				t.Run(name+"-reads", func(t *testing.T) {
					inbox := bus.TransferReplyPrefix
					if name == "edge-listener" {
						inbox = c.NewInbox() + "."
					}
					asked := 0
					ask := func(call string, body []byte) []byte {
						t.Helper()
						asked++
						reply := inbox + strconv.Itoa(asked)
						addresses = append(addresses, reply)
						answers, err := c.SubscribeSync(reply)
						require.NoError(t, err)
						require.NoError(t, c.PublishRequest(call, reply, body))
						answer, err := answers.NextMsgWithContext(rigContext(t))
						require.NoError(t, err, "no answer to %s; the client's errors: %s", call, c.errs)
						require.Nil(t, apiErrorOf(answer), "%s was answered %s", call, answer.Data)
						return answer.Data
					}
					type stored struct {
						Message struct {
							Subject string `json:"subject"`
							Data    []byte `json:"data"`
						} `json:"message"`
					}
					var record, first stored
					require.NoError(t, json.Unmarshal(ask("$JS.API.STREAM.MSG.GET."+stream, storedGet(key)), &record))
					require.Equal(t, value, string(record.Message.Data))
					info := ask("$JS.API.STREAM.INFO."+stream, []byte(`{"subjects_filter":"$KV.`+bucket+`.>"}`))
					var listed struct {
						State struct {
							Subjects map[string]uint64 `json:"subjects"`
						} `json:"state"`
					}
					require.NoError(t, json.Unmarshal(info, &listed))
					require.Equal(t, stream, streamInfoName(t, info))
					require.ElementsMatch(t, []string{seeds[stream], key}, slices.Collect(maps.Keys(listed.State.Subjects)), "the leader's list of keys")
					require.NoError(t, json.Unmarshal(ask("$JS.API.STREAM.MSG.GET."+stream, []byte(`{"seq":1,"next_by_subj":"$KV.`+bucket+`.>"}`)), &first))
					require.Equal(t, seeds[stream], first.Message.Subject, "the first record of a scan")
				})
			}
			t.Run("host-hears-no-read", func(t *testing.T) {
				heard := func() []string {
					require.NoError(t, watch.Flush())
					var all []string
					for _, ear := range ears {
						waiting, _, err := ear.Pending()
						require.NoError(t, err)
						for range waiting {
							msg, err := ear.NextMsg(testwait.UntilGiveUp(t))
							require.NoError(t, err)
							all = append(all, msg.Subject+" "+msg.Reply+" "+string(msg.Data))
						}
					}
					return all
				}
				address := bus.TransferReplyPrefix + "heard"
				answers, err := readers["listener"].SubscribeSync(address)
				require.NoError(t, err)
				require.NoError(t, readers["listener"].PublishRequest("$JS.API.STREAM.MSG.GET."+stream, address, storedGet(key)))
				_, err = answers.NextMsgWithContext(rigContext(t))
				require.NoError(t, err, "no answer to the listener's read")
				for _, msg := range heard() {
					for _, secret := range append(addresses, address, "$KV."+bucket) {
						require.NotContains(t, msg, secret, "the host heard a read of the records")
					}
				}
				require.NoError(t, readers["listener"].PublishRequest("$JS.API.STREAM.MSG.GET."+stream, "_INBOX.heard", storedGet(key)))
				testwait.Eventually(t, "the host hears a read that asks on the ordinary inbox", func() bool {
					return slices.ContainsFunc(heard(), func(msg string) bool { return strings.HasPrefix(msg, "_INBOX.heard ") && strings.Contains(msg, key) })
				})
			})
			t.Run("host-reads-refused", func(t *testing.T) {
				requireRefusedPublish(t, host, "$JS.API.STREAM.MSG.GET."+stream, host.NewInbox(), storedGet(key))
				requireRefusedPublish(t, host, "$JS.API.STREAM.INFO."+stream, host.NewInbox(), nil)
				requireRefusedPublish(t, host, "$JS.API.DIRECT.GET."+stream+"."+key, host.NewInbox(), nil)
				before := host.LastError()
				_, err := host.SubscribeSync(bus.TransferReplyPrefix + ">")
				require.NoError(t, err)
				requireNewViolation(t, host, before, "Subscription", bus.TransferReplyPrefix+">")
			})
			t.Run("move-tool-moves-a-session", func(t *testing.T) {
				const session, identity, followed = "ses_moved", "log-one", "notifications.example.mail"
				store := func(stream, subject string, value any) {
					t.Helper()
					raw, err := json.Marshal(value)
					require.NoError(t, err)
					storeOn(t, static(t, r.s.url, sides[stream].name, sides[stream].seed).Conn, subject, string(raw))
				}
				log := stores[bus.Stream].CachedInfo().Config
				log.Metadata = map[string]string{bus.StreamIDMetadataKey: identity}
				admin := static(t, r.s.url, sides[bus.Stream].name, sides[bus.Stream].seed)
				_, err := rigJetStream(t, admin.Conn).UpdateStream(rigContext(t), log)
				require.NoError(t, err)
				store(kvStream(bus.InterestBucket), "$KV."+bus.InterestBucket+"."+session, envoystore.Interest{SessionID: session, MachineID: "machine", UpdatedAt: 1, Topics: []string{topic, followed}})
				store(bus.Stream, bus.SessionResumeSubject(session), bus.SessionResumeRecord{Floor: 1, StreamID: identity})

				signIn := sessionmovetest.NewSignIn(time.Now, 0)
				signIn.Session, signIn.Token = session, rigTokenOf(natsgrant.KindSessionMove)
				server := httptest.NewServer(signIn)
				t.Cleanup(server.Close)
				token := filepath.Join(t.TempDir(), "token")
				require.NoError(t, os.WriteFile(token, []byte(signIn.Token), 0o600))
				built := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-admin", Dir: filepath.Join("..", ".."), Target: "./cmd/envoy-admin"})
				move := exec.CommandContext(testwait.Context(t), built, "session", "move", session, "--to", string(native.SideNative),
					"--servers", r.s.url, "--sign-in-url", server.URL, "--token-file", token)
				var progress strings.Builder
				move.Stderr = &progress
				result, err := move.Output()
				require.NoError(t, err, "%s%s", result, &progress)
				require.Equal(t, "handed over: native serves ses_moved after 1, change 1\n", string(result))

				last, err := stores[stream].GetLastMsgForSubject(rigContext(t), "$KV."+bucket+"."+session)
				require.NoError(t, err)
				record, err := native.DecodeTransfer(last.Data)
				require.NoError(t, err)
				require.Equal(t, native.TransferClosed, record.State)
				require.Equal(t, &native.TransferStart{Seq: 1, Source: native.StartSourceNote, Log: identity, Topics: []string{followed}}, record.Change.Start)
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
				const copies = "aimed-copies"
				aimed := kvStream(consumernames.SessionBucket)
				records := static(t, r.s.url, sides[stream].name, sides[stream].seed)
				source := static(t, r.s.url, sides[aimed].name, sides[aimed].seed)
				_, err := records.SubscribeSync(key)
				require.NoError(t, err)
				require.NoError(t, records.Flush())
				lastNumber := func() uint64 {
					t.Helper()
					info, err := stores[stream].Info(rigContext(t))
					require.NoError(t, err)
					return info.State.LastSeq
				}
				marshal := func(v any) []byte {
					t.Helper()
					body, err := json.Marshal(v)
					require.NoError(t, err)
					return body
				}
				kept := stores[aimed].CachedInfo().Config
				republished := kept
				republished.RePublish = &jetstream.RePublish{Source: seeds[aimed], Destination: key}
				for _, try := range []struct {
					what, call string
					body       []byte
					undo       string
					undoBody   []byte
				}{
					{
						"a new stream that mirrors a bucket and republishes", "$JS.API.STREAM.CREATE." + copies, marshal(jetstream.StreamConfig{
							Name: copies, Storage: jetstream.MemoryStorage, Mirror: &jetstream.StreamSource{Name: aimed}, RePublish: republished.RePublish,
						}),
						"$JS.API.STREAM.DELETE." + copies, nil,
					},
					{
						"a bucket that republishes", "$JS.API.STREAM.UPDATE." + aimed, marshal(republished),
						"$JS.API.STREAM.UPDATE." + aimed, marshal(kept),
					},
					{
						"a consumer that delivers", "$JS.API.CONSUMER.CREATE." + aimed + ".aimed." + seeds[aimed], marshal(map[string]any{
							"stream_name": aimed,
							"config":      jetstream.ConsumerConfig{Name: "aimed", DeliverSubject: key, FilterSubject: seeds[aimed], AckPolicy: jetstream.AckNonePolicy},
						}),
						"$JS.API.CONSUMER.DELETE." + aimed + ".aimed", nil,
					},
				} {
					before := lastNumber()
					if step == natslayout.StepContainment {
						for _, c := range writers {
							require.NoError(t, c.PublishRequest(try.call, c.NewInbox(), try.body))
							require.NoError(t, c.Flush())
						}
					}
					_, err := jsRequest(t, watcher.Conn, try.call, try.body)
					storeOn(t, source.Conn, seeds[aimed], "after "+try.what)
					if errors.Is(err, natsgo.ErrNoResponders) {
						require.Equal(t, natslayout.StepContainment, step, "%s: %s reaches nothing", try.what, try.call)
						require.Equal(t, before+1, storeOn(t, records.Conn, seeds[stream], "after "+try.what), "%s wrote into the records' bucket", try.what)
						requireKept(t)
						continue
					}
					require.NoError(t, err, "%s: %s", try.what, try.call)
					testwait.Eventually(t, try.what+" writes the record", func() bool { return lastNumber() > before })
					require.Equal(t, natslayout.StepFirstHold, step, "%s, made from CLIENTS, moved the last number of the records' bucket from %d to %d", try.what, before, lastNumber())
					requireAPIAnswer(t, watcher.Conn, try.undo, try.undoBody)
				}
			})
		})
	}
}
