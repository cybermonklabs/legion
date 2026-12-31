package core_test

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/topology"
)

type stepRig struct {
	hub     *rigHub
	l       natslayout.Layout
	s       *rigServer
	callout *rigCallout
}

func startStepRig(t *testing.T, step natslayout.Step, in *natslayout.Inputs, phase string, added ...*rigStatic) *stepRig {
	t.Helper()
	h := newRigHub(t, step)
	l := h.layout(t, in)
	s := startRigServer(t, "layout-"+string(step), "", withStatic(t, h.text(t, l), added...))
	return &stepRig{hub: h, l: l, s: s, callout: h.startCallout(t, []string{s.url}, phase)}
}

func fixture(identity, account string) *rigStatic {
	grant := reviewed.WriterGrants()[identity]
	return &rigStatic{name: "fixture-" + identity + "-" + strings.ToLower(account), account: account, grant: grant}
}

func roleStorageFixture() *rigStatic {
	return &rigStatic{name: "fixture-role-storage", account: natslayout.RoleAccount, grant: natsgrant.RoleStorage()}
}

func connectStatic(t *testing.T, url string, u *rigStatic) *rigClient {
	t.Helper()
	opts := []natsgo.Option{}
	if len(u.grant.Subscribe) == 1 && strings.HasSuffix(u.grant.Subscribe[0], ".>") && u.grant.Subscribe[0] != "_INBOX.>" {
		opts = append(opts, natsgo.CustomInboxPrefix(strings.TrimSuffix(u.grant.Subscribe[0], ".>")))
	}
	return static(t, url, u.name, u.seed, opts...)
}

func kvStream(bucket string) string { return "KV_" + bucket }

func createIn(t *testing.T, conn *natsgo.Conn, stream string, subjects ...string) jetstream.Stream {
	t.Helper()
	s, err := rigJetStream(t, conn).CreateStream(rigContext(t), jetstream.StreamConfig{
		Name: stream, Subjects: subjects, Storage: jetstream.MemoryStorage, AllowDirect: true, MaxMsgsPerSubject: 8,
	})
	require.NoError(t, err)
	return s
}

func storeOn(t *testing.T, conn *natsgo.Conn, subject, body string) uint64 {
	t.Helper()
	ack, err := rigJetStream(t, conn).Publish(rigContext(t), subject, []byte(body))
	require.NoError(t, err, "%s was not stored", subject)
	return ack.Sequence
}

func streamMsgs(t *testing.T, s jetstream.Stream) uint64 {
	t.Helper()
	info, err := s.Info(rigContext(t))
	require.NoError(t, err)
	return info.State.Msgs
}

var (
	fanoutStream      = kvStream(native.FanoutBucket)
	fanoutKeys        = "$KV." + native.FanoutBucket + "."
	readinessGet      = "$JS.API.DIRECT.GET." + fanoutStream + "." + fanoutKeys + bus.FanoutReadinessKey
	fanoutStreamGet   = "$JS.API.DIRECT.GET." + fanoutStream
	checkpointKey     = fanoutKeys + bus.FanoutCheckpointKeyPrefix + "0"
	mailboxDelete     = "$JS.API.STREAM.MSG.DELETE." + native.MailboxStream
	notificationsDel  = "$JS.API.STREAM.MSG.DELETE." + bus.Stream
	mailboxTestFamily = "notifications.envoy.mailbox.>"
)

<<<<<<< f26856857a61ba19a114ed41c02470d94d2c5bb5
// The readiness record of fan-out's state is read with exactly one answer in CLIENTS alone, through
// the whole JetStream API at the first hold and through the literal import at the containment cut.
// Under the readiness-probe fixture grant, which allows the whole API and the bucket's keys, the role
// account at both steps and CLIENTS at the containment cut draw the server's no-responders status on
// another key's get, by subject or by body, on the bucket's stored-message
// get and info, and on a put of the readiness key, and the bucket's message count stays; the role
// account and CLICKHOUSE, which take no import of it, draw no responders on the readiness get; and at
// the containment cut the server's own parsed export of the readiness subject has the singleton
// response type.
func TestTheReadinessGetAnswersOnceInClientsAlone(t *testing.T) {
=======
// The readiness record of fan-out's state is read with exactly one answer through the literal
// import in the role account at both steps, and through the whole JetStream API in CLIENTS at the
// first hold; CLIENTS at the containment cut imports no readiness get and draws the server's
// no-responders status on it. Under the readiness-probe fixture grant, which allows the whole API
// and the bucket's keys, the role account at both steps and CLIENTS at the containment cut draw no
// responders on another key's get, by subject or by body, on the bucket's stored-message get, and
// on a put of the readiness key, and the bucket's message count stays; CLICKHOUSE, which takes no
// import of it, draws no responders on the readiness get; and the server's own parsed export of the
// readiness subject has the singleton response type.
func TestTheReadinessGetAnswersOnceInClientsAndRole(t *testing.T) {
>>>>>>> bb01f86edc5951d25de7eb9a069ddc8cd9761205
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, step)
			l := h.layout(t, nil)
			holder := holderOf(t, l, fanoutStream)
			admin := adminIn(holder)
			reader := fixture(reviewed.IdentityReadinessReader, natslayout.ClientsAccount)
			probes := map[string]*rigStatic{}
			added := []*rigStatic{admin, reader}
			for _, account := range []string{natslayout.ClientsAccount, natslayout.RoleAccount, natslayout.ClickHouseAccount} {
				probes[account] = fixture(reviewed.IdentityReadinessProbe, account)
				added = append(added, probes[account])
			}
			s := startRigServer(t, "layout-"+string(step), "", withStatic(t, h.text(t, l), added...))
			h.startCallout(t, []string{s.url}, "")
			store := static(t, s.url, admin.name, admin.seed)
			bucket := createIn(t, store.Conn, fanoutStream, fanoutKeys+">")
			storeOn(t, store.Conn, fanoutKeys+bus.FanoutReadinessKey, "ready")
			storeOn(t, store.Conn, fanoutKeys+"fixture-other", "other")
			stored := streamMsgs(t, bucket)

<<<<<<< f26856857a61ba19a114ed41c02470d94d2c5bb5
			t.Run("clients", func(t *testing.T) {
				got := answered(t, connectStatic(t, s.url, reader).Conn, readinessGet, nil)
				require.Len(t, got, 1, "the readiness get was not answered exactly once")
				require.Equal(t, "ready", string(got[0].Data))
			})
=======
			for _, account := range []string{natslayout.ClientsAccount, natslayout.RoleAccount} {
				t.Run(strings.ToLower(account), func(t *testing.T) {
					c := connectStatic(t, s.url, readers[account])
					if account == natslayout.ClientsAccount && step == natslayout.StepContainment {
						requireNoRespondersTo(t, c.Conn, readinessGet, nil)
					} else {
						got := answered(t, c.Conn, readinessGet, nil)
						require.Len(t, got, 1)
						require.Equal(t, "ready", string(got[0].Data))
					}
				})
			}
>>>>>>> bb01f86edc5951d25de7eb9a069ddc8cd9761205
			refusedIn := []string{natslayout.RoleAccount}
			if step == natslayout.StepContainment {
				refusedIn = append(refusedIn, natslayout.ClientsAccount)
			}
			for _, account := range refusedIn {
				probe := connectStatic(t, s.url, probes[account])
				for _, row := range []struct {
					name, subject string
					body          []byte
				}{
					{"other-key", fanoutStreamGet + "." + fanoutKeys + "fixture-other", nil},
					{"other-key-by-body", fanoutStreamGet, []byte(`{"last_by_subj":"` + fanoutKeys + `fixture-other"}`)},
					{"msg-get", "$JS.API.STREAM.MSG.GET." + fanoutStream, []byte(`{"last_by_subj":"` + fanoutKeys + `fixture-other"}`)},
					{"info", "$JS.API.STREAM.INFO." + fanoutStream, nil},
					{"put", fanoutKeys + bus.FanoutReadinessKey, []byte("probed")},
				} {
					t.Run(strings.ToLower(account)+"/"+row.name, func(t *testing.T) {
						requireNoRespondersTo(t, probe.Conn, row.subject, row.body)
						require.Equal(t, stored, streamMsgs(t, bucket), "the request changed the bucket")
					})
				}
			}
			for _, account := range []string{natslayout.RoleAccount, natslayout.ClickHouseAccount} {
				t.Run(strings.ToLower(account)+"/no-import", func(t *testing.T) {
					requireNoRespondersTo(t, connectStatic(t, s.url, probes[account]).Conn, readinessGet, nil)
				})
			}
			if step != natslayout.StepContainment {
				return
			}
			t.Run("parsed-export", func(t *testing.T) {
				accountz, err := s.srv.Accountz(&natsserver.AccountzOptions{Account: holder})
				require.NoError(t, err)
				var found bool
				for _, export := range accountz.Account.Exports {
					if string(export.Subject) == readinessGet {
						found = true
						require.Equal(t, "Singleton", string(export.ResponseType), "the server's parsed readiness export")
					}
				}
				require.True(t, found, "%s exports no %s", holder, readinessGet)
			})
		})
	}
}

func holderOf(t *testing.T, l natslayout.Layout, stream string) string {
	t.Helper()
	for _, a := range l.Accounts {
		if a.JetStream != nil && slices.Contains(a.JetStream.Streams, stream) {
			return a.Name
		}
	}
	t.Fatalf("the step holds no %s", stream)
	return ""
}

func storeSides(t *testing.T, l natslayout.Layout, streams ...string) (map[string]*rigStatic, []*rigStatic) {
	t.Helper()
	byAccount := map[string]*rigStatic{}
	byStream := map[string]*rigStatic{}
	var added []*rigStatic
	for _, stream := range streams {
		holder := holderOf(t, l, stream)
		if byAccount[holder] == nil {
			byAccount[holder] = &rigStatic{name: "layout-admin-" + strings.ToLower(holder), account: holder, grant: adminGrant}
			added = append(added, byAccount[holder])
		}
		byStream[stream] = byAccount[holder]
	}
	return byStream, added
}

<<<<<<< f26856857a61ba19a114ed41c02470d94d2c5bb5
// No booking import answers on a real server: at each step, the role account's direct get of a
// checkpoint key of fan-out's state and its delete of a mailbox message, and the delete of a stored
// notification from the fan-out or the role account, each draw the server's no-responders status,
// under the readiness-probe fixture grant that allows the whole API, and the stored messages stay;
// beside them the store-side connection's own get of the checkpoint reads it, and the fan-out
// account's delete of a mailbox message succeeds and removes it.
=======
// No booking import answers on a real server, and FANOUT deletes no mailbox message: at each step,
// under the readiness-probe fixture grant that allows the whole API, the role account's direct get
// of a checkpoint key of fan-out's state, FANOUT's delete of a mailbox message and the delete of a
// stored notification from the fan-out or the role account each draw the server's no-responders
// status, and the message and the notification stay; beside them the store-side connection's own
// get of the checkpoint reads it, and the role account's delete of a mailbox message succeeds and
// removes it.
>>>>>>> bb01f86edc5951d25de7eb9a069ddc8cd9761205
func TestTheBookingImportsAreGone(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, step)
			l := h.layout(t, nil)
			sides, added := storeSides(t, l, bus.Stream, fanoutStream, native.MailboxStream)
			fanout := fixture(reviewed.IdentityReadinessProbe, natslayout.FanoutAccount)
			role := fixture(reviewed.IdentityReadinessProbe, natslayout.RoleAccount)
			s := startRigServer(t, "layout-"+string(step), "", withStatic(t, h.text(t, l), append(added, fanout, role)...))
			h.startCallout(t, []string{s.url}, "")
			fanoutSide := static(t, s.url, sides[fanoutStream].name, sides[fanoutStream].seed)
			createIn(t, fanoutSide.Conn, fanoutStream, fanoutKeys+">")
			storeOn(t, fanoutSide.Conn, checkpointKey, "checkpoint")
			notificationSide := static(t, s.url, sides[bus.Stream].name, sides[bus.Stream].seed)
			notifications := createIn(t, notificationSide.Conn, bus.Stream, bus.StreamCarriedSubjects()...)
			notified := storeOn(t, notificationSide.Conn, "notifications.agent.p1.s1", "stored")
			mailboxSide := static(t, s.url, sides[native.MailboxStream].name, sides[native.MailboxStream].seed)
			mailboxes := createIn(t, mailboxSide.Conn, native.MailboxStream, mailboxTestFamily)
			first := storeOn(t, mailboxSide.Conn, "notifications.envoy.mailbox.session.s1", "one")
			second := storeOn(t, mailboxSide.Conn, "notifications.envoy.mailbox.session.s2", "two")

			t.Run("store-side/checkpoint-get", func(t *testing.T) {
				require.Equal(t, "checkpoint", string(requireAPIAnswer(t, fanoutSide.Conn, fanoutStreamGet+"."+checkpointKey, nil).Data))
			})
			clients := map[string]*rigClient{"fanout": connectStatic(t, s.url, fanout), "role": connectStatic(t, s.url, role)}
<<<<<<< f26856857a61ba19a114ed41c02470d94d2c5bb5
			t.Run("fanout/mailboxes-delete", func(t *testing.T) {
				requireMsgDeleted(t, clients["fanout"].Conn, mailboxes, first)
			})
			t.Run("role/mailboxes-delete", func(t *testing.T) {
				requireMsgKept(t, clients["role"].Conn, mailboxes, second)
			})
=======
			for name, seq := range map[string]uint64{"fanout": first, "role": second} {
				t.Run(name+"/mailboxes-delete", func(t *testing.T) {
					if name == "fanout" {
						requireNoRespondersTo(t, clients[name].Conn, mailboxDelete, []byte(`{"seq":`+strconv.FormatUint(seq, 10)+`}`))
						_, err := mailboxes.GetMsg(rigContext(t), seq)
						require.NoError(t, err)
					} else {
						requireMsgDeleted(t, clients[name].Conn, mailboxes, seq)
					}
				})
			}
>>>>>>> bb01f86edc5951d25de7eb9a069ddc8cd9761205
			t.Run("role/checkpoint-get", func(t *testing.T) {
				requireNoRespondersTo(t, clients["role"].Conn, fanoutStreamGet+"."+checkpointKey, nil)
			})
			for _, name := range []string{"fanout", "role"} {
				t.Run(name+"/notifications-delete", func(t *testing.T) {
					requireNoRespondersTo(t, clients[name].Conn, notificationsDel, []byte(`{"seq":`+strconv.FormatUint(notified, 10)+`}`))
					require.EqualValues(t, 1, streamMsgs(t, notifications), "the stored notification is gone")
				})
			}
		})
	}
}

// FANOUT gets no key of fan-out's bucket directly at each step: under the readiness-probe fixture
// grant that allows the whole API, its stream-level direct get of a stored row, by a multi_last body
// or by the key's subject, draws the server's no-responders status, and the store side's get of the
// same key reads it.
func TestFanoutGetsNoKeyOfItsBucketDirectly(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, step)
			l := h.layout(t, nil)
			sides, added := storeSides(t, l, fanoutStream)
			reader := fixture(reviewed.IdentityReadinessProbe, natslayout.FanoutAccount)
			s := startRigServer(t, "layout-"+string(step), "", withStatic(t, h.text(t, l), append(added, reader)...))
			h.startCallout(t, []string{s.url}, "")
			side := static(t, s.url, sides[fanoutStream].name, sides[fanoutStream].seed)
			createIn(t, side.Conn, fanoutStream, fanoutKeys+">")
			key := fanoutKeys + "newest.0.session"
			storeOn(t, side.Conn, key, "stored")
			c := connectStatic(t, s.url, reader)
<<<<<<< f26856857a61ba19a114ed41c02470d94d2c5bb5
			for _, msg := range requireWholeBatch(t, c.Conn, fanoutStreamGet, keys) {
				require.Equal(t, "value of "+msg.Header.Get("Nats-Subject"), string(msg.Data))
			}
=======
			requireNoRespondersTo(t, c.Conn, fanoutStreamGet, []byte(`{"multi_last":["`+key+`"]}`))
			requireNoRespondersTo(t, c.Conn, fanoutStreamGet+"."+key, nil)
			require.Equal(t, "stored", string(requireAPIAnswer(t, side.Conn, fanoutStreamGet+"."+key, nil).Data))
>>>>>>> bb01f86edc5951d25de7eb9a069ddc8cd9761205
		})
	}
}

// FANOUT reads no info of the presence and position buckets at each step: under the readiness-probe
// fixture grant that allows the whole API, its STREAM.INFO of each draws the server's no-responders
// status, and the store side's same request is answered.
func TestAFanoutAccountClientGetsNoInfoOfPresenceOrPositions(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, step)
			l := h.layout(t, nil)
			buckets := []string{kvStream(native.PresenceBucket), kvStream(native.PositionsBucket)}
			sides, added := storeSides(t, l, buckets...)
			reader := fixture(reviewed.IdentityReadinessProbe, natslayout.FanoutAccount)
			s := startRigServer(t, "layout-"+string(step), "", withStatic(t, h.text(t, l), append(added, reader)...))
			h.startCallout(t, []string{s.url}, "")
			for _, bucket := range buckets {
				side := static(t, s.url, sides[bucket].name, sides[bucket].seed)
				createIn(t, side.Conn, bucket, "$KV."+strings.TrimPrefix(bucket, "KV_")+".>")
				subject := "$JS.API.STREAM.INFO." + bucket
				requireNoRespondersTo(t, connectStatic(t, s.url, reader).Conn, subject, nil)
				requireAPIAnswer(t, side.Conn, subject, nil)
			}
		})
	}
}

// Fan-out's liveness crossing at the first hold: a fan-out-account identity allowed every
// stored-message get reads, by last_by_subj, the deletion marker of a deleted key of the liveness
// bucket with its KV-Operation DEL (liveness), and draws the server's no-responders status on the
// same get on presence's stream, which the declaration crosses into FANOUT for no stored-message
// get and the store side's same get reads (other-stream).
func TestTheFanoutLivenessGetCrossesAlone(t *testing.T) {
	t.Parallel()
	h := newRigHub(t, natslayout.StepFirstHold)
	l := h.layout(t, nil)
	liveness, presence := kvStream(topology.FanoutLivenessBucket), kvStream(native.PresenceBucket)
	sides, added := storeSides(t, l, liveness, presence)
	reader := &rigStatic{name: "fixture-fanout-liveness", account: natslayout.FanoutAccount, grant: natsgrant.Permissions{Publish: []string{"$JS.API.STREAM.MSG.GET.>"}, Subscribe: []string{"_INBOX.>"}}}
	s := startRigServer(t, "layout-first-hold", "", withStatic(t, h.text(t, l), append(added, reader)...))
	h.startCallout(t, []string{s.url}, "")
	side := static(t, s.url, sides[liveness].name, sides[liveness].seed)
	kv, err := rigJetStream(t, side.Conn).CreateKeyValue(rigContext(t), jetstream.KeyValueConfig{Bucket: topology.FanoutLivenessBucket, Storage: jetstream.MemoryStorage})
	require.NoError(t, err)
	_, err = kv.Put(rigContext(t), "node-a", []byte("alive"))
	require.NoError(t, err)
	require.NoError(t, kv.Delete(rigContext(t), "node-a"))
	pres, err := rigJetStream(t, side.Conn).CreateKeyValue(rigContext(t), jetstream.KeyValueConfig{Bucket: native.PresenceBucket, Storage: jetstream.MemoryStorage})
	require.NoError(t, err)
	_, err = pres.Put(rigContext(t), "s1", []byte("present"))
	require.NoError(t, err)
	c := static(t, s.url, reader.name, reader.seed)
	t.Run("liveness", func(t *testing.T) {
		got := answered(t, c.Conn, "$JS.API.STREAM.MSG.GET."+liveness, []byte(`{"last_by_subj":"$KV.`+topology.FanoutLivenessBucket+`.node-a"}`))
		require.Len(t, got, 1)
		var answer struct {
			Message struct {
				Header []byte `json:"hdrs"`
			} `json:"message"`
		}
		require.NoError(t, json.Unmarshal(got[0].Data, &answer), "%s", got[0].Data)
		require.Contains(t, string(answer.Message.Header), "KV-Operation: DEL")
	})
	t.Run("other-stream", func(t *testing.T) {
		subject, body := "$JS.API.STREAM.MSG.GET."+presence, []byte(`{"last_by_subj":"$KV.`+native.PresenceBucket+`.s1"}`)
		requireNoRespondersTo(t, c.Conn, subject, body)
		var answer struct {
			Message struct {
				Data []byte `json:"data"`
			} `json:"message"`
		}
		got := requireAPIAnswer(t, side.Conn, subject, body)
		require.NoError(t, json.Unmarshal(got.Data, &answer), "%s", got.Data)
		require.Equal(t, "present", string(answer.Message.Data), "the store side's get of presence's key")
	})
}

var fixtureReaders = []natslayout.Reader{
	{Stream: kvStream(native.FanoutBucket), Durable: "fanout-rows-0"},
	{Stream: bus.Stream, Durable: "fanout-log-0"},
}

// Fan-out's readers' resets cross into FANOUT alone: with fixture reader names and two stored
// messages in each reader's stream, a FANOUT client's pull of each reader delivers the first alone
// and its info names the reader. The role account's reset of the reader draws the server's
// no-responders status and leaves the message delivered (role-reset); FANOUT's reset succeeds and
// takes the delivery back (fanout-reset). FANOUT's create of the reader with a description draws
// no responders and leaves the reader with none, and the store side's same create sets it
// (fanout-create).
func TestFanoutsReaderResetsCrossIntoFanoutAlone(t *testing.T) {
	t.Parallel()
	h := newRigHub(t, natslayout.StepFirstHold)
	in := productionInputs(t, nil)
	in.FanoutReaders = fixtureReaders
	l := h.layout(t, &in)
	sides, added := storeSides(t, l, fixtureReaders[0].Stream, fixtureReaders[1].Stream)
	any := natsgrant.Permissions{Publish: []string{"$JS.API.>"}, Subscribe: []string{"_INBOX.>"}}
	fanout := &rigStatic{name: "fixture-fanout-resets", account: natslayout.FanoutAccount, grant: any}
	clients := &rigStatic{name: "fixture-role-resets", account: natslayout.RoleAccount, grant: any}
	s := startRigServer(t, "layout-first-hold", "", withStatic(t, h.text(t, l), append(added, fanout, clients)...))
	h.startCallout(t, []string{s.url}, "")
	readers := map[string]jetstream.Consumer{}
	for _, r := range fixtureReaders {
		side := static(t, s.url, sides[r.Stream].name, sides[r.Stream].seed)
		keys := "$KV." + strings.TrimPrefix(r.Stream, "KV_") + "."
		createIn(t, side.Conn, r.Stream, keys+">")
		consumer, err := rigJetStream(t, side.Conn).CreateOrUpdateConsumer(rigContext(t), r.Stream, jetstream.ConsumerConfig{Durable: r.Durable, AckPolicy: jetstream.AckExplicitPolicy})
		require.NoError(t, err)
		readers[r.Durable] = consumer
		storeOn(t, side.Conn, keys+"k1", "stored")
		storeOn(t, side.Conn, keys+"k2", "left for a second pull")
	}
	f, c := static(t, s.url, fanout.name, fanout.seed), static(t, s.url, clients.name, clients.seed)
	for _, r := range fixtureReaders {
		side := static(t, s.url, sides[r.Stream].name, sides[r.Stream].seed)
		consumer := r.Stream + "." + r.Durable
		info := func(t *testing.T) *jetstream.ConsumerInfo {
			t.Helper()
			got, err := readers[r.Durable].Info(rigContext(t))
			require.NoError(t, err)
			return got
		}
		t.Run(r.Durable, func(t *testing.T) {
			pulled := requireAPIAnswer(t, f.Conn, "$JS.API.CONSUMER.MSG.NEXT."+consumer, pullUntilDelivered(t))
			requireDeliveredBy(t, r.Stream, r.Durable, pulled)
			require.Equal(t, "stored", string(pulled.Data), "FANOUT's pull of %s", consumer)
			require.EqualValues(t, 1, info(t).Delivered.Stream, "FANOUT's one pull of %s reached it more than once", consumer)
			var named struct {
				Name string `json:"name"`
			}
			answer := requireAPIAnswer(t, f.Conn, "$JS.API.CONSUMER.INFO."+consumer, nil)
			require.NoError(t, json.Unmarshal(answer.Data, &named), "%s", answer.Data)
			require.Equal(t, r.Durable, named.Name, "FANOUT's info of %s", consumer)
			reset := "$JS.API.CONSUMER.RESET." + consumer
			t.Run("role-reset", func(t *testing.T) {
				requireNoRespondersTo(t, c.Conn, reset, nil)
				require.EqualValues(t, 1, info(t).Delivered.Stream, "the role account's reset moved %s", consumer)
			})
			t.Run("fanout-reset", func(t *testing.T) {
				requireAPIAnswer(t, f.Conn, reset, nil)
				require.EqualValues(t, 0, info(t).Delivered.Stream, "FANOUT's reset left %s's delivery", consumer)
			})
			t.Run("fanout-create", func(t *testing.T) {
				create := "$JS.API.CONSUMER.CREATE." + consumer
				body := []byte(`{"stream_name":"` + r.Stream + `","config":{"durable_name":"` + r.Durable + `","ack_policy":"explicit","description":"created"}}`)
				requireNoRespondersTo(t, f.Conn, create, body)
				require.Empty(t, info(t).Config.Description, "FANOUT's create changed %s", consumer)
				requireAPIAnswer(t, side.Conn, create, body)
				require.Equal(t, "created", info(t).Config.Description, "the store side's create of %s", consumer)
			})
		})
	}
}

// At the first hold the deletes and the wakes cross only into their accounts: in the mailbox
<<<<<<< f26856857a61ba19a114ed41c02470d94d2c5bb5
// stream's account a store-side connection stores three messages, one for each delete; the fan-out
// account deletes its own, which goes, and a readiness-probe client in the role account and one in
// SERVING each draw the server's no-responders status on theirs, which stays. The wake crossings
// store a wake published from CLIENTS, from FANOUT and from the role account, whose storage identity
// alone of the two also stores the shared wake. Each row stands alone, as the mutant runner runs it.
=======
// stream's account a store-side connection stores three messages, one for each delete; the role
// account deletes its own, which goes, while the fan-out account and a readiness-probe client in
// SERVING each draw the server's no-responders status on theirs, which stay
// (serving/mailboxes-delete). The wake crossings store a wake published from CLIENTS and from
// FANOUT. Each row stands alone, as the mutant runner runs it.
>>>>>>> bb01f86edc5951d25de7eb9a069ddc8cd9761205
func TestTheDeletesAndWakesCrossOnlyIntoTheirAccounts(t *testing.T) {
	t.Parallel()
	h := newRigHub(t, natslayout.StepFirstHold)
	l := h.layout(t, nil)
	sides, added := storeSides(t, l, native.MailboxStream, bus.Stream)
	probes := map[string]*rigStatic{}
	for _, account := range []string{natslayout.FanoutAccount, natslayout.RoleAccount, natslayout.ServingAccount} {
		probes[account] = fixture(reviewed.IdentityReadinessProbe, account)
		added = append(added, probes[account])
	}
	waker, roleWaker := fixture(reviewed.IdentityFanout, natslayout.FanoutAccount), roleStorageFixture()
	added = append(added, waker, roleWaker)
	s := startRigServer(t, "layout-first-hold", "", withStatic(t, h.text(t, l), added...))
	h.startCallout(t, []string{s.url}, "")
	side := static(t, s.url, sides[native.MailboxStream].name, sides[native.MailboxStream].seed)
	mailboxes := createIn(t, side.Conn, native.MailboxStream, mailboxTestFamily)
	createIn(t, side.Conn, bus.Stream, bus.StreamCarriedSubjects()...)
	var seqs []uint64
	for _, s := range []string{"s1", "s2", "s3"} {
		seqs = append(seqs, storeOn(t, side.Conn, "notifications.envoy.mailbox.session."+s, s))
	}
	t.Run("fanout/mailboxes-delete", func(t *testing.T) {
		requireMsgDeleted(t, connectStatic(t, s.url, probes[natslayout.FanoutAccount]).Conn, mailboxes, seqs[0])
	})
	for i, account := range []string{natslayout.RoleAccount, natslayout.ServingAccount} {
		t.Run(strings.ToLower(account)+"/mailboxes-delete", func(t *testing.T) {
<<<<<<< f26856857a61ba19a114ed41c02470d94d2c5bb5
			requireMsgKept(t, connectStatic(t, s.url, probes[account]).Conn, mailboxes, seqs[i+1])
=======
			if account == natslayout.FanoutAccount {
				requireNoRespondersTo(t, connectStatic(t, s.url, probes[account]).Conn, mailboxDelete, []byte(`{"seq":`+strconv.FormatUint(seqs[i], 10)+`}`))
				_, err := mailboxes.GetMsg(rigContext(t), seqs[i])
				require.NoError(t, err)
			} else {
				requireMsgDeleted(t, connectStatic(t, s.url, probes[account]).Conn, mailboxes, seqs[i])
			}
>>>>>>> bb01f86edc5951d25de7eb9a069ddc8cd9761205
		})
	}
	wake := "notifications.legion.p1.wake"
	t.Run("wake/clients", func(t *testing.T) {
		storeOn(t, static(t, s.url, rigListener, h.seeds[rigListener]).Conn, wake, "from clients")
	})
	t.Run("wake/fanout", func(t *testing.T) {
		storeOn(t, connectStatic(t, s.url, waker).Conn, wake, "from fanout")
	})
	t.Run("wake/role", func(t *testing.T) {
		c := connectStatic(t, s.url, roleWaker)
		storeOn(t, c.Conn, wake, "from role")
		storeOn(t, c.Conn, bus.LegionWakeTopic, "from role")
	})
}

func requireMsgKept(t *testing.T, conn *natsgo.Conn, s jetstream.Stream, seq uint64) {
	t.Helper()
	requireNoRespondersTo(t, conn, mailboxDelete, []byte(`{"seq":`+strconv.FormatUint(seq, 10)+`}`))
	_, err := s.GetMsg(rigContext(t), seq)
	require.NoError(t, err, "the message %d is gone", seq)
}

func requireMsgDeleted(t *testing.T, conn *natsgo.Conn, s jetstream.Stream, seq uint64) {
	t.Helper()
	answer := requireAPIAnswer(t, conn, mailboxDelete, []byte(`{"seq":`+strconv.FormatUint(seq, 10)+`}`))
	require.True(t, succeeded(t, answer), "the delete of %d: %s", seq, answer.Data)
	_, err := s.GetMsg(rigContext(t), seq)
	require.ErrorIs(t, err, jetstream.ErrMsgNotFound, "the deleted message %d is still stored", seq)
}
