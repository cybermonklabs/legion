package core_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// Each reader account reads its store account only, on three servers started from the containment
// render with the fixture context-source rows, whose envoyctx alias in JETSTREAM is the one alias
// a layout declares. In each reader account a test user under exactly natsgrant.JSRead, connected
// with the JetStream reader's inbox prefix, has each of its seven reads (readSubjects) answered
// once with no error. A test user under exactly natsgrant.StepDown, connected with the step-down
// service's inbox prefix, has in READER_JETSTREAM the leader step-down of ENVOY_NOTIFICATIONS,
// replicated on the three servers, and of its durable each succeed and end that group's leadership,
// and from every other reader account draws no responders on each and leaves both leaderships as
// they were. A probe in each reader account under a grant that allows every get draws no responders
// on the stored-message get and on both direct-get forms of its store's stream, each of which the
// store side's own connection reads. The step-downs and each store side's consumer create, purge
// and stream delete, with the check that the stream is gone, run one at a time: READER_JETSTREAM's
// step-down moves the leaderships every other account's must leave as they were, and concurrent
// deletes left that check's info request unanswered. Each account's other rows run beside the
// other accounts'.
//
// A read's reply aimed elsewhere creates nothing. The JSRead user's read aimed at another
// diagnostic operation, at the alias, at a consumer create, at a purge and at a stream delete each
// draws the server's refusal of that reply subject and is never asked. Its read aimed at a captured
// store subject, at a key of a store account's bucket and at another reader's inbox, which the
// server takes, is answered into the reader's own account alone: an observer there receives the
// first two answers, the reader's own subscription the third, and the other reader's first message
// is the answer to its own later request. After every aim the stream keeps its one message and its
// one consumer, and the key its value. Each aim has its answered twin: the same read on the
// reader's own inbox is answered with its stream's info. Each aim's target acts where an account
// reaches it: the store side's same read aimed at the captured subject is stored and aimed at the
// key changes it, the store side's info of the stream's consumer is answered with that consumer's
// info, JETSTREAM's request on the alias is answered by STORE about the epoch consumer, and the
// store side's consumer create, purge and delete of the stream each act.
//
// No layout can make the aimed rows fail: nats-server v2.15.4 refuses at publish a client's request
// whose reply subject begins with $JS. (client.go:4636-4638, by isReservedReply,
// client.go:4469-4479), and an answer aimed at a subject an account imports does not cross the
// import, as TestEachImportCarriesOnlyItsDeclaredOperation's aimed/imported-key row shows. So these
// rows guard that server behaviour, and the layout's controls are the verifier's refusals of a
// reader import: one mapped onto a captured store subject, one from another store account, and any
// stream import (TestTheVerifierRefuses/reader-import-mapped, /reader-foreign-store and
// /reader-stream-import).
func TestEachReaderAccountReadsItsStoreAccountOnly(t *testing.T) {
	t.Parallel()
	h, l := readerLayout(t)
	stores := l.StoreAccounts()
	capturedOf := func(account string) string { return "layout.read." + strings.ToLower(account) }
	bucketOf := func(account string) string { return "layout_read_" + strings.ToLower(account) }
	keyOf := func(account string) string { return "$KV." + bucketOf(account) + ".aimed" }
	readers := map[string]*rigStatic{}
	steppers := map[string]*rigStatic{}
	probes := map[string]*rigStatic{}
	observers := map[string]*rigStatic{}
	admins := map[string]*rigStatic{}
	var added []*rigStatic
	for _, a := range stores {
		word := strings.ToLower(a.Name)
		reader := natslayout.ReaderAccount(a.Name)
		readers[a.Name] = &rigStatic{name: "layout-reader-" + word, account: reader, grant: natsgrant.JSRead()}
		steppers[a.Name] = &rigStatic{name: "layout-stepdown-" + word, account: reader, grant: natsgrant.StepDown()}
		probes[a.Name] = &rigStatic{name: "layout-get-probe-" + word, account: reader, grant: getProbeGrant}
		observers[a.Name] = &rigStatic{name: "layout-aim-observer-" + word, account: reader,
			grant: natsgrant.Permissions{Publish: []string{"layout.none"}, Subscribe: []string{capturedOf(a.Name), keyOf(a.Name)}}}
		admins[a.Name] = &rigStatic{name: "layout-admin-" + word, account: a.Name, grant: adminGrant}
		added = append(added, readers[a.Name], steppers[a.Name], probes[a.Name], observers[a.Name], admins[a.Name])
	}
	text := withStatic(t, h.text(t, l), added...)
	c := startRigCluster(t, text)
	c.awaitMetaLeader(t)
	h.startCallout(t, c.urls(), "held")
	url := c.servers[0].url
	sides := map[string]*rigClient{}
	streams := map[string]jetstream.Stream{}
	buckets := map[string]jetstream.KeyValue{}
	for _, a := range stores {
		side := static(t, url, admins[a.Name].name, admins[a.Name].seed)
		stream, captured := "LAYOUT_READ_"+a.Name, capturedOf(a.Name)
		sides[a.Name] = side
		streams[a.Name] = createIn(t, side.Conn, stream, captured)
		storeOn(t, side.Conn, captured, "read")
		js := rigJetStream(t, side.Conn)
		_, err := js.CreateOrUpdateConsumer(rigContext(t), stream, jetstream.ConsumerConfig{Durable: "layout-reader", AckPolicy: jetstream.AckExplicitPolicy})
		require.NoError(t, err)
		buckets[a.Name], err = js.CreateKeyValue(rigContext(t), jetstream.KeyValueConfig{Bucket: bucketOf(a.Name), Storage: jetstream.MemoryStorage})
		require.NoError(t, err)
		_, err = buckets[a.Name].PutString(rigContext(t), "aimed", "kept")
		require.NoError(t, err)
	}
	notifications := replicatedNotifications(t, c, natslayout.JetStreamAccount, sides[natslayout.JetStreamAccount].Conn)
	createEpoch(t, sides[natslayout.StoreAccount].Conn)
	var streamActs sync.Mutex
	for i, a := range stores {
		stream, captured, key := "LAYOUT_READ_"+a.Name, capturedOf(a.Name), keyOf(a.Name)
		side := sides[a.Name]
		reader := static(t, url, readers[a.Name].name, readers[a.Name].seed, natsgo.CustomInboxPrefix(jsReadPrefix))
		stepper := static(t, url, steppers[a.Name].name, steppers[a.Name].seed, natsgo.CustomInboxPrefix(stepDownPrefix))
		probe := static(t, url, probes[a.Name].name, probes[a.Name].seed)
		observer := static(t, url, observers[a.Name].name, observers[a.Name].seed)
		other := stores[(i+1)%len(stores)].Name
		word := strings.ToLower(a.Name)
		t.Run(word, func(t *testing.T) {
			t.Parallel()
			t.Run("reads", func(t *testing.T) {
				subjects := readSubjects(stream)
				answers := answeredEach(t, reader.Conn, nil, subjects...)
				for _, subject := range subjects {
					got := answers[subject]
					require.Len(t, got, 1, "%s's %s", a.Name, subject)
					require.Nil(t, apiErrorOf(got[0]), "%s's %s", a.Name, subject)
				}
			})
			t.Run("stepdown", func(t *testing.T) {
				streamActs.Lock()
				defer streamActs.Unlock()
				if a.Name == natslayout.JetStreamAccount {
					notifications.stepDown(t, stepper.Conn)
					return
				}
				before := notifications.leaders(t)
				for _, subject := range []string{streamStepDown, consumerStepDown} {
					requireNoRespondersTo(t, stepper.Conn, subject, nil)
				}
				require.Equal(t, before, notifications.leaders(t), "a step-down from %s moved a leader", natslayout.ReaderAccount(a.Name))
			})
			for _, get := range getForms(stream, captured) {
				t.Run(get.name, func(t *testing.T) {
					requireNoRespondersTo(t, probe.Conn, get.subject, get.body)
					require.Equal(t, "read", get.read(t, requireAPIAnswer(t, side.Conn, get.subject, get.body)), "the store side's %s", get.subject)
				})
			}
			t.Run("aimed-replies", func(t *testing.T) {
				info := "$JS.API.STREAM.INFO." + stream
				victims := jsReadPrefix + ".victim." + word
				twin := func(t *testing.T, target string) {
					t.Helper()
					require.Equal(t, stream, streamInfoName(t, requireAPIAnswer(t, reader.Conn, info, nil).Data), "the twin of the read aimed at %s: the same read on the reader's own inbox", target)
				}
				keyEntry := func(t *testing.T) jetstream.KeyValueEntry {
					t.Helper()
					entry, err := buckets[a.Name].Get(rigContext(t), "aimed")
					require.NoError(t, err)
					return entry
				}
				kept := keyEntry(t)
				victim := static(t, url, readers[other].name, readers[other].seed, natsgo.CustomInboxPrefix(jsReadPrefix))
				victimInbox, err := victim.SubscribeSync(victims + ".>")
				require.NoError(t, err)
				require.NoError(t, victim.Flush())
				own, err := reader.SubscribeSync(victims + ".>")
				require.NoError(t, err)
				landed := map[string]*natsgo.Subscription{}
				for _, subject := range []string{captured, key} {
					landed[subject], err = observer.SubscribeSync(subject)
					require.NoError(t, err)
				}
				require.NoError(t, observer.Flush())

				before := reader.LastError()
				for _, target := range []string{captured, key, victims + ".x"} {
					require.NoError(t, reader.PublishRequest(info, target, nil))
				}
				require.NoError(t, reader.Flush())
				require.True(t, reader.LastError() == before, "the server refused a read aimed at a subject it does not reserve: %v", reader.LastError())
				for subject, sub := range landed {
					msg, err := sub.NextMsgWithContext(rigContext(t))
					require.NoError(t, err, "no read aimed at %s was answered into %s", subject, natslayout.ReaderAccount(a.Name))
					require.Equal(t, stream, streamInfoName(t, msg.Data), "the answer aimed at %s", subject)
					twin(t, subject)
				}
				aimed, err := own.NextMsgWithContext(rigContext(t))
				require.NoError(t, err, "the reader's own subscription received no reply aimed at its inbox")
				require.Equal(t, stream, streamInfoName(t, aimed.Data))
				twin(t, aimed.Subject)

				consumerInfo, consumerCreate, purge, del := "$JS.API.CONSUMER.INFO."+stream+".layout-reader", "$JS.API.CONSUMER.CREATE."+stream+".aimed", "$JS.API.STREAM.PURGE."+stream, "$JS.API.STREAM.DELETE."+stream
				for _, target := range []string{consumerInfo, contextInfoRow.Local, consumerCreate, purge, del} {
					requireReplySubjectRefused(t, reader, info, target)
					twin(t, target)
				}

				testwait.Span(t, noAnswer, "what an aimed reply creates comes with no answer, so the test listens for the wait before it reads the stream and the key")
				state, err := streams[a.Name].Info(rigContext(t))
				require.NoError(t, err, "a reply aimed at a stream delete removed %s", stream)
				require.EqualValues(t, 1, state.State.Msgs, "a reply aimed at a captured store subject was stored, or one aimed at a purge purged")
				require.Equal(t, 1, state.State.Consumers, "a reply aimed at a consumer create made one")
				got := keyEntry(t)
				require.Equal(t, kept.Revision(), got.Revision(), "a reply aimed at %s changed the key", key)
				require.Equal(t, "kept", string(got.Value()), "a reply aimed at %s changed the key", key)
				require.NoError(t, victim.PublishRequest("$JS.API.INFO", victims+".fence", nil))
				first, err := victimInbox.NextMsgWithContext(rigContext(t))
				require.NoError(t, err)
				require.Equal(t, victims+".fence", first.Subject, "another reader's inbox received a reply aimed at it")

				require.NoError(t, side.PublishRequest(info, captured, nil))
				require.NoError(t, side.PublishRequest(info, key, nil))
				require.NoError(t, side.Flush())
				testwait.Until(t, "the store side's read aimed at its captured subject stored", func() (uint64, bool) {
					n := streamMsgs(t, streams[a.Name])
					return n, n == 2
				})
				changed := testwait.Until(t, "the store side's read aimed at its key changed the key", func() (jetstream.KeyValueEntry, bool) {
					entry := keyEntry(t)
					return entry, entry.Revision() > kept.Revision()
				})
				require.Equal(t, stream, streamInfoName(t, changed.Value()), "the value the store side's aimed read put on %s", key)
				var consumer struct {
					Stream string `json:"stream_name"`
					Name   string `json:"name"`
				}
				require.NoError(t, json.Unmarshal(requireAPIAnswer(t, side.Conn, consumerInfo, nil).Data, &consumer))
				require.Equal(t, [2]string{stream, "layout-reader"}, [2]string{consumer.Stream, consumer.Name}, "the store side's %s", consumerInfo)
				requireTheExportersAnswer(t, requireAPIAnswer(t, sides[natslayout.JetStreamAccount].Conn, contextInfoRow.Local, nil))
				streamActs.Lock()
				defer streamActs.Unlock()
				requireAPIAnswer(t, side.Conn, consumerCreate, []byte(`{"stream_name":"`+stream+`","config":{"durable_name":"aimed","ack_policy":"explicit"}}`))
				type listing struct {
					Consumers []string
					Err       error
				}
				testwait.Until(t, "the store side's "+consumerCreate+" made the consumer aimed", func() (listing, bool) {
					var got listing
					lister := streams[a.Name].ConsumerNames(rigContext(t))
					for name := range lister.Name() {
						got.Consumers = append(got.Consumers, name)
					}
					got.Err = lister.Err()
					return got, got.Err == nil && slices.Contains(got.Consumers, "aimed")
				})
				require.True(t, succeeded(t, requireAPIAnswer(t, side.Conn, purge, nil)), "the store side's %s", purge)
				require.Zero(t, streamMsgs(t, streams[a.Name]), "the store side's %s left a message", purge)
				require.True(t, succeeded(t, requireAPIAnswer(t, side.Conn, del, nil)), "the store side's %s", del)
				_, err = streams[a.Name].Info(rigContext(t))
				require.ErrorIs(t, err, jetstream.ErrStreamNotFound, "the store side's %s left %s", del, stream)
			})
		})
	}
}

// The inbox prefixes the deployment's JetStream reader and leader step-down service connect with,
// written out by hand.
const (
	jsReadPrefix   = "_INBOX_legion_jsread"
	stepDownPrefix = "_INBOX_envoy_stepdown"
)

// readSubjects are the seven reads of stream that the deployment's JetStream reader sends, one of
// each pattern its grant allows, written out by hand: the account's information, the stream names
// and list, stream's info, its consumer names and list, and the info of its consumer layout-reader.
func readSubjects(stream string) []string {
	return []string{
		"$JS.API.INFO",
		"$JS.API.STREAM.NAMES",
		"$JS.API.STREAM.LIST",
		"$JS.API.STREAM.INFO." + stream,
		"$JS.API.CONSUMER.NAMES." + stream,
		"$JS.API.CONSUMER.LIST." + stream,
		"$JS.API.CONSUMER.INFO." + stream + ".layout-reader",
	}
}

// replySubjectViolation is the protocol form of nats-server's refusal of a client's publish whose
// reply subject it reserves, which it drops before any subscriber, an import among them, sees it.
var replySubjectViolation = regexp.MustCompile(`Permissions Violation for Publish with Reply of "([^"]*)"`)

// requireReplySubjectRefused publishes a request on subject from c with reply as its reply
// subject, and requires the server's refusal of that reply subject, read once the flush after it
// returns, as requireNewViolation reads a refused publish.
func requireReplySubjectRefused(t *testing.T, c *rigClient, subject, reply string) {
	t.Helper()
	before := c.LastError()
	require.NoError(t, c.PublishRequest(subject, reply, nil))
	require.NoError(t, c.Flush())
	after := c.LastError()
	m := replySubjectViolation.FindStringSubmatch(fmt.Sprint(after))
	require.True(t, after != before && errors.Is(after, natsgo.ErrPermissionViolation) && m != nil && m[1] == reply,
		"the server sent no refusal of the reply subject %s on %s; the connection's last error: %v", reply, subject, after)
}

// getProbeGrant allows every stored-message get and direct get, so only the probe's account
// refuses one.
var getProbeGrant = natsgrant.Permissions{Publish: []string{"$JS.API.STREAM.MSG.GET.>", "$JS.API.DIRECT.GET.>"}, Subscribe: []string{"_INBOX.>"}}

// getForm is one way to get a stream's first message, stored on its captured subject: the
// stored-message get and the direct get by sequence, and the direct get of a subject's last
// message; read is the message's body as the answer carries it.
type getForm struct {
	name, subject string
	body          []byte
	read          func(t *testing.T, msg *natsgo.Msg) string
}

func getForms(stream, captured string) []getForm {
	direct := func(_ *testing.T, msg *natsgo.Msg) string { return string(msg.Data) }
	stored := func(t *testing.T, msg *natsgo.Msg) string {
		t.Helper()
		var answer struct {
			Message struct {
				Data []byte `json:"data"`
			} `json:"message"`
		}
		require.NoError(t, json.Unmarshal(msg.Data, &answer), "%s", msg.Data)
		return string(answer.Message.Data)
	}
	return []getForm{
		{"msg-get", "$JS.API.STREAM.MSG.GET." + stream, []byte(`{"seq":1}`), stored},
		{"direct-get", "$JS.API.DIRECT.GET." + stream, []byte(`{"seq":1}`), direct},
		{"direct-get-by-subject", "$JS.API.DIRECT.GET." + stream + "." + captured, nil, direct},
	}
}

// stepDownDurable is the durable of ENVOY_NOTIFICATIONS whose leader the consumer step-down moves.
const stepDownDurable = "layout-stepdown"

// The stream and the consumer leader step-down of ENVOY_NOTIFICATIONS, the two requests
// natsgrant.StepDown's service sends.
var (
	streamStepDown   = "$JS.API.STREAM.LEADER.STEPDOWN." + bus.Stream
	consumerStepDown = "$JS.API.CONSUMER.LEADER.STEPDOWN." + bus.Stream + "." + stepDownDurable
)

// leadership is the server that leads a replicated stream's or durable's Raft group and the term
// it leads in. A step-down ends it: the next election starts a later term, on a live server the
// leader hands it to or, where it finds none live, on any server, possibly the same one again.
type leadership struct {
	server string
	term   uint64
}

// replicatedLeaders is ENVOY_NOTIFICATIONS in account, replicated on c's three servers, and its
// durable stepDownDurable, by the names of their Raft groups.
type replicatedLeaders struct {
	c       *rigCluster
	account string
	groups  [2]string
}

// replicatedNotifications creates them on conn, a store-side connection of account, and returns
// them once each is led.
func replicatedNotifications(t *testing.T, c *rigCluster, account string, conn *natsgo.Conn) *replicatedLeaders {
	t.Helper()
	js := rigJetStream(t, conn)
	stream, err := js.CreateStream(rigContext(t), jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{"layout.stepdown"}, Storage: jetstream.MemoryStorage, Replicas: 3})
	require.NoError(t, err)
	consumer, err := js.CreateOrUpdateConsumer(rigContext(t), bus.Stream, jetstream.ConsumerConfig{Durable: stepDownDurable, AckPolicy: jetstream.AckExplicitPolicy})
	require.NoError(t, err)
	streamCluster, consumerCluster := stream.CachedInfo().Cluster, consumer.CachedInfo().Cluster
	require.NotNil(t, streamCluster, "%s is not replicated", bus.Stream)
	require.NotNil(t, consumerCluster, "%s is not replicated", stepDownDurable)
	r := &replicatedLeaders{c: c, account: account, groups: [2]string{streamCluster.RaftGroup, consumerCluster.RaftGroup}}
	r.leaders(t)
	return r
}

// read is each group's leadership as the servers' own Raft views hold it, asked of no server by a
// request, which a server that a step-down has just made a follower can leave unanswered: the one
// server that leads the group, and its term. It is false while no server or more than one leads.
func (r *replicatedLeaders) read() ([2]leadership, bool) {
	var got [2]leadership
	for i, group := range r.groups {
		leaders := 0
		for j, s := range r.c.servers {
			status := s.srv.Raftz(&natsserver.RaftzOptions{AccountFilter: r.account, GroupFilter: group})
			if status == nil {
				continue
			}
			if g, ok := (*status)[r.account][group]; ok && g.State == natsserver.Leader.String() {
				leaders++
				got[i] = leadership{server: r.c.names[j], term: g.Term}
			}
		}
		if leaders != 1 {
			return got, false
		}
	}
	return got, true
}

// leaders waits until the stream and the durable are each led by one server, and returns their
// leaderships.
func (r *replicatedLeaders) leaders(t *testing.T) [2]leadership {
	t.Helper()
	return testwait.Until(t, "ENVOY_NOTIFICATIONS and its durable each led by one server", r.read)
}

// stepDown sends, on conn, the stream's and then the durable's leader step-down, and requires each
// answer to say it succeeded and its group to be led in a later term.
func (r *replicatedLeaders) stepDown(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	for i, subject := range []string{streamStepDown, consumerStepDown} {
		before := r.leaders(t)
		msg := requireAPIAnswer(t, conn, subject, nil)
		require.True(t, succeeded(t, msg), "%s: %s", subject, msg.Data)
		testwait.Until(t, subject+" started a later term", func() (leadership, bool) {
			got, ok := r.read()
			return got[i], ok && got[i].term > before[i].term
		})
	}
}
