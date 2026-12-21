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

// stepRig is one server started from a step's render through the seam that skips the verifier,
// with the test's static users added after it, and calloutd in front of it.
type stepRig struct {
	hub     *rigHub
	l       natslayout.Layout
	s       *rigServer
	callout *rigCallout
}

// startStepRig starts step's render, from in (its production inputs where nil), with added's users,
// and calloutd under the hold row phase.
func startStepRig(t *testing.T, step natslayout.Step, in *natslayout.Inputs, phase string, added ...*rigStatic) *stepRig {
	t.Helper()
	h := newRigHub(t, step)
	l := h.layout(t, in)
	s := startRigServer(t, "layout-"+string(step), "", withStatic(t, h.text(t, l), added...))
	return &stepRig{hub: h, l: l, s: s, callout: h.startCallout(t, []string{s.url}, phase)}
}

// fixture is a static test user under reviewed's fixture grant of identity, in account, connected
// with its grant's own inbox prefix.
func fixture(identity, account string) *rigStatic {
	grant := reviewed.WriterGrants()[identity]
	return &rigStatic{name: "fixture-" + identity + "-" + strings.ToLower(account), account: account, grant: grant}
}

// connectStatic connects as u, with the inbox prefix its grant subscribes when that is a single
// prefix of its own.
func connectStatic(t *testing.T, url string, u *rigStatic) *rigClient {
	t.Helper()
	opts := []natsgo.Option{}
	if len(u.grant.Subscribe) == 1 && strings.HasSuffix(u.grant.Subscribe[0], ".>") && u.grant.Subscribe[0] != "_INBOX.>" {
		opts = append(opts, natsgo.CustomInboxPrefix(strings.TrimSuffix(u.grant.Subscribe[0], ".>")))
	}
	return static(t, url, u.name, u.seed, opts...)
}

// kvStream is the stream of bucket.
func kvStream(bucket string) string { return "KV_" + bucket }

// createIn creates stream with subjects in memory on conn, a store-side connection of the
// account that holds it, with direct gets on.
func createIn(t *testing.T, conn *natsgo.Conn, stream string, subjects ...string) jetstream.Stream {
	t.Helper()
	s, err := rigJetStream(t, conn).CreateStream(rigContext(t), jetstream.StreamConfig{
		Name: stream, Subjects: subjects, Storage: jetstream.MemoryStorage, AllowDirect: true, MaxMsgsPerSubject: 8,
	})
	require.NoError(t, err)
	return s
}

// storeOn publishes body on subject through conn's JetStream and requires its acknowledgement.
func storeOn(t *testing.T, conn *natsgo.Conn, subject, body string) uint64 {
	t.Helper()
	ack, err := rigJetStream(t, conn).Publish(rigContext(t), subject, []byte(body))
	require.NoError(t, err, "%s was not stored", subject)
	return ack.Sequence
}

// streamMsgs is how many messages stream holds now.
func streamMsgs(t *testing.T, s jetstream.Stream) uint64 {
	t.Helper()
	info, err := s.Info(rigContext(t))
	require.NoError(t, err)
	return info.State.Msgs
}

var (
	fanoutStream      = kvStream(topology.FanoutStateBucket)
	fanoutKeys        = "$KV." + topology.FanoutStateBucket + "."
	readinessGet      = "$JS.API.DIRECT.GET." + fanoutStream + "." + fanoutKeys + bus.FanoutReadinessKey
	fanoutStreamGet   = "$JS.API.DIRECT.GET." + fanoutStream
	checkpointKey     = fanoutKeys + bus.FanoutCheckpointKeyPrefix + "0"
	mailboxDelete     = "$JS.API.STREAM.MSG.DELETE." + native.MailboxStream
	notificationsDel  = "$JS.API.STREAM.MSG.DELETE." + bus.Stream
	mailboxTestFamily = "notifications.envoy.mailbox.>"
)

// The readiness record of fan-out's state is read with exactly one answer through the literal
// import in the role account at both steps and in CLIENTS at the containment cut, and through the
// whole JetStream API in CLIENTS at the first hold; under the readiness-probe fixture grant, which
// allows the whole API and the bucket's keys, the role account at both steps and CLIENTS at the
// containment cut draw the server's no-responders status on another key's get, by subject or by
// body, on the bucket's stored-message get, and on a put of the readiness key, and the bucket's
// message count stays; CLICKHOUSE, which takes neither import, draws no responders on the
// readiness get; and the server's own parsed export of the readiness subject has the singleton
// response type.
func TestTheReadinessGetAnswersOnceInClientsAndRole(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, step)
			l := h.layout(t, nil)
			holder := holderOf(t, l, fanoutStream)
			admin := adminIn(holder)
			readers := map[string]*rigStatic{}
			probes := map[string]*rigStatic{}
			added := []*rigStatic{admin}
			for _, account := range []string{natslayout.ClientsAccount, natslayout.RoleAccount} {
				readers[account] = fixture(reviewed.IdentityReadinessReader, account)
				probes[account] = fixture(reviewed.IdentityReadinessProbe, account)
				added = append(added, readers[account], probes[account])
			}
			clickHouseProbe := fixture(reviewed.IdentityReadinessProbe, natslayout.ClickHouseAccount)
			added = append(added, clickHouseProbe)
			s := startRigServer(t, "layout-"+string(step), "", withStatic(t, h.text(t, l), added...))
			h.startCallout(t, []string{s.url}, "")
			store := static(t, s.url, admin.name, admin.seed)
			bucket := createIn(t, store.Conn, fanoutStream, fanoutKeys+">")
			storeOn(t, store.Conn, fanoutKeys+bus.FanoutReadinessKey, "ready")
			storeOn(t, store.Conn, fanoutKeys+"fixture-other", "other")
			stored := streamMsgs(t, bucket)

			for _, account := range []string{natslayout.ClientsAccount, natslayout.RoleAccount} {
				t.Run(strings.ToLower(account), func(t *testing.T) {
					c := connectStatic(t, s.url, readers[account])
					got := answers(t, c.Conn, readinessGet, nil)
					require.Len(t, got, 1, "the readiness get was not answered exactly once")
					require.Equal(t, "ready", string(got[0].Data))
				})
			}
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
					{"put", fanoutKeys + bus.FanoutReadinessKey, []byte("probed")},
				} {
					t.Run(strings.ToLower(account)+"/"+row.name, func(t *testing.T) {
						requireNoRespondersTo(t, probe.Conn, row.subject, row.body)
						require.Equal(t, stored, streamMsgs(t, bucket), "the request changed the bucket")
					})
				}
			}
			t.Run("clickhouse/no-import", func(t *testing.T) {
				requireNoRespondersTo(t, connectStatic(t, s.url, clickHouseProbe).Conn, readinessGet, nil)
			})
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

// holderOf is the account l holds stream in.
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

// storeSides adds one store-side admin for each stream's holder, and returns them by stream.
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

// No booking import answers on a real server: at each step, the role account's direct get of a
// checkpoint key of fan-out's state and the delete of a stored notification from the fan-out or
// the role account each draw the server's no-responders status, under the readiness-probe fixture
// grant that allows the whole API, and the stored notification stays; beside them the store-side
// connection's own get of the checkpoint reads it, and the fan-out and role accounts' deletes of a
// mailbox message each succeed and remove it.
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
			for name, seq := range map[string]uint64{"fanout": first, "role": second} {
				t.Run(name+"/mailboxes-delete", func(t *testing.T) {
					requireMsgDeleted(t, clients[name].Conn, mailboxes, seq)
				})
			}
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

// Fan-out's takeover read keeps every reply across the account boundary at each step, with FANOUT
// JetStream-disabled: the store side stores two state keys and the checkpoint key, and the fan-out
// fixture connection's one multi_last request on the exact stream-level direct get returns all
// three, each by its Nats-Subject, then the end-of-batch status 204 with nothing pending.
func TestTheFanoutTakeoverReadKeepsEveryReply(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, step)
			l := h.layout(t, nil)
			_, ok := l.Account(natslayout.FanoutAccount)
			require.True(t, ok)
			sides, added := storeSides(t, l, fanoutStream)
			reader := fixture(reviewed.IdentityFanout, natslayout.FanoutAccount)
			s := startRigServer(t, "layout-"+string(step), "", withStatic(t, h.text(t, l), append(added, reader)...))
			h.startCallout(t, []string{s.url}, "")
			side := static(t, s.url, sides[fanoutStream].name, sides[fanoutStream].seed)
			createIn(t, side.Conn, fanoutStream, fanoutKeys+">")
			keys := []string{fanoutKeys + "state.fixture-a", fanoutKeys + "state.fixture-b", checkpointKey}
			for _, key := range keys {
				storeOn(t, side.Conn, key, "value of "+key)
			}
			c := connectStatic(t, s.url, reader)
			inbox := c.NewInbox()
			sub, err := c.SubscribeSync(inbox)
			require.NoError(t, err)
			body, err := json.Marshal(map[string][]string{"multi_last": keys})
			require.NoError(t, err)
			require.NoError(t, c.PublishRequest(fanoutStreamGet, inbox, body))
			ctx := rigContext(t)
			var subjects []string
			for range keys {
				msg, err := sub.NextMsgWithContext(ctx)
				require.NoError(t, err, "a reply of the takeover read was lost")
				subjects = append(subjects, msg.Header.Get("Nats-Subject"))
				require.Equal(t, "value of "+msg.Header.Get("Nats-Subject"), string(msg.Data))
			}
			require.ElementsMatch(t, keys, subjects)
			end, err := sub.NextMsgWithContext(ctx)
			require.NoError(t, err, "the end of the batch was lost")
			require.Empty(t, end.Data)
			require.Equal(t, "204", end.Header.Get("Status"))
			require.Equal(t, "0", end.Header.Get("Nats-Num-Pending"))
		})
	}
}

// A fan-out-account client reads its buckets' stream info: presence's and the positions' are each
// answered; with the account's $JS.API.INFO import removed from the declaration, the server gives
// the account its own $JS.API.> import and the request draws the answer 503, err_code 10039.
func TestAFanoutAccountClientReadsItsBuckets(t *testing.T) {
	t.Parallel()
	buckets := []string{kvStream(native.PresenceBucket), kvStream(native.PositionsBucket)}
	run := func(t *testing.T, mutate func(*natslayout.Layout)) *rigClient {
		t.Helper()
		h := newRigHub(t, natslayout.StepFirstHold)
		l := h.layout(t, nil)
		if mutate != nil {
			mutate(&l)
		}
		sides, added := storeSides(t, l, buckets...)
		reader := &rigStatic{name: "fixture-fanout-reader", account: natslayout.FanoutAccount, grant: natsgrant.Permissions{Publish: []string{"$JS.API.>"}, Subscribe: []string{"_INBOX.>"}}}
		s := startRigServer(t, "layout-first-hold", "", withStatic(t, h.text(t, l), append(added, reader)...))
		h.startCallout(t, []string{s.url}, "")
		side := static(t, s.url, sides[buckets[0]].name, sides[buckets[0]].seed)
		for _, b := range buckets {
			createIn(t, side.Conn, b, "$KV."+strings.TrimPrefix(b, "KV_")+".>")
		}
		return static(t, s.url, reader.name, reader.seed)
	}
	c := run(t, nil)
	for _, b := range buckets {
		got := answers(t, c.Conn, "$JS.API.STREAM.INFO."+b, nil)
		require.Len(t, got, 1, "%s's info", b)
		require.NotContains(t, string(got[0].Data), `"error"`, "%s's info", b)
	}
	t.Run("without-info", func(t *testing.T) {
		c := run(t, func(l *natslayout.Layout) {
			for i := range l.Accounts {
				if l.Accounts[i].Name == natslayout.FanoutAccount {
					imports := l.Accounts[i].ServiceImports[:0]
					for _, imp := range l.Accounts[i].ServiceImports {
						if imp.Subject != "$JS.API.INFO" {
							imports = append(imports, imp)
						}
					}
					l.Accounts[i].ServiceImports = imports
				}
			}
		})
		got := answers(t, c.Conn, "$JS.API.STREAM.INFO."+buckets[0], nil)
		require.NotEmpty(t, got)
		var refused bool
		for _, msg := range got {
			refused = refused || strings.Contains(string(msg.Data), `"err_code":10039`)
		}
		require.True(t, refused, "no 503 10039 among %d answers", len(got))
	})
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
		got := answers(t, c.Conn, "$JS.API.STREAM.MSG.GET."+liveness, []byte(`{"last_by_subj":"$KV.`+topology.FanoutLivenessBucket+`.node-a"}`))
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

// fixtureReaders are fan-out's provisioned readers as a fixture names them.
var fixtureReaders = []natslayout.Reader{
	{Stream: kvStream(native.PresenceBucket), Durable: "fanout-presence-0"},
	{Stream: kvStream(native.PositionsBucket), Durable: "fanout-positions-0"},
}

// Fan-out's readers' resets cross into FANOUT alone: with fixture reader names and one stored
// message in each reader's stream, a FANOUT client's pull of each reader delivers that message and
// its info names the reader. The role account's reset of the reader draws the server's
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
	side := static(t, s.url, sides[fixtureReaders[0].Stream].name, sides[fixtureReaders[0].Stream].seed)
	readers := map[string]jetstream.Consumer{}
	for _, r := range fixtureReaders {
		keys := "$KV." + strings.TrimPrefix(r.Stream, "KV_") + "."
		createIn(t, side.Conn, r.Stream, keys+">")
		consumer, err := rigJetStream(t, side.Conn).CreateOrUpdateConsumer(rigContext(t), r.Stream, jetstream.ConsumerConfig{Durable: r.Durable, AckPolicy: jetstream.AckExplicitPolicy})
		require.NoError(t, err)
		readers[r.Durable] = consumer
		storeOn(t, side.Conn, keys+"k1", "stored")
	}
	f, c := static(t, s.url, fanout.name, fanout.seed), static(t, s.url, clients.name, clients.seed)
	for _, r := range fixtureReaders {
		consumer := r.Stream + "." + r.Durable
		info := func(t *testing.T) *jetstream.ConsumerInfo {
			t.Helper()
			got, err := readers[r.Durable].Info(rigContext(t))
			require.NoError(t, err)
			return got
		}
		t.Run(r.Durable, func(t *testing.T) {
			pulled := answers(t, f.Conn, "$JS.API.CONSUMER.MSG.NEXT."+consumer, []byte(`{"batch":1,"no_wait":true}`))
			require.Len(t, pulled, 1, "FANOUT's pull of %s", consumer)
			require.Equal(t, "stored", string(pulled[0].Data), "FANOUT's pull of %s", consumer)
			require.EqualValues(t, 1, info(t).Delivered.Stream, "FANOUT's pull of %s delivered nothing", consumer)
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
// stream's account a store-side connection stores three messages, one for each delete; the fan-out
// and the role accounts each delete their own, which goes, and a readiness-probe client in SERVING
// draws the server's no-responders status on the delete of the third, which stays
// (serving/mailboxes-delete). The wake crossings store a wake published from CLIENTS and from
// FANOUT. Each row stands alone, as the mutant runner runs it.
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
	waker := fixture(reviewed.IdentityFanout, natslayout.FanoutAccount)
	added = append(added, waker)
	s := startRigServer(t, "layout-first-hold", "", withStatic(t, h.text(t, l), added...))
	h.startCallout(t, []string{s.url}, "")
	side := static(t, s.url, sides[native.MailboxStream].name, sides[native.MailboxStream].seed)
	mailboxes := createIn(t, side.Conn, native.MailboxStream, mailboxTestFamily)
	createIn(t, side.Conn, bus.Stream, bus.StreamCarriedSubjects()...)
	var seqs []uint64
	for _, s := range []string{"s1", "s2", "s3"} {
		seqs = append(seqs, storeOn(t, side.Conn, "notifications.envoy.mailbox.session."+s, s))
	}
	for i, account := range []string{natslayout.FanoutAccount, natslayout.RoleAccount} {
		t.Run(strings.ToLower(account)+"/mailboxes-delete", func(t *testing.T) {
			requireMsgDeleted(t, connectStatic(t, s.url, probes[account]).Conn, mailboxes, seqs[i])
		})
	}
	t.Run("serving/mailboxes-delete", func(t *testing.T) {
		requireNoRespondersTo(t, connectStatic(t, s.url, probes[natslayout.ServingAccount]).Conn, mailboxDelete, []byte(`{"seq":`+strconv.FormatUint(seqs[2], 10)+`}`))
		_, err := mailboxes.GetMsg(rigContext(t), seqs[2])
		require.NoError(t, err, "the third message is gone")
	})
	wake := "notifications.legion.p1.wake"
	t.Run("wake/clients", func(t *testing.T) {
		storeOn(t, static(t, s.url, rigListener, h.seeds[rigListener]).Conn, wake, "from clients")
	})
	t.Run("wake/fanout", func(t *testing.T) {
		storeOn(t, connectStatic(t, s.url, waker).Conn, wake, "from fanout")
	})
}

// requireMsgDeleted requires conn's stored-message delete of seq from s, the mailbox stream, to
// succeed and the message to be gone.
func requireMsgDeleted(t *testing.T, conn *natsgo.Conn, s jetstream.Stream, seq uint64) {
	t.Helper()
	answer := requireAPIAnswer(t, conn, mailboxDelete, []byte(`{"seq":`+strconv.FormatUint(seq, 10)+`}`))
	require.True(t, succeeded(t, answer), "the delete of %d: %s", seq, answer.Data)
	_, err := s.GetMsg(rigContext(t), seq)
	require.ErrorIs(t, err, jetstream.ErrMsgNotFound, "the deleted message %d is still stored", seq)
}
