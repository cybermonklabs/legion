//go:build natslive

package oldmail

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/topology"
)

const consumerCalls = "$JS.API.CONSUMER."

type hub struct {
	t       *testing.T
	cluster *testnats.Cluster
	urls    []string
	js      nats.JetStreamContext
	last    map[string]uint64
	said    testwait.Stream[error]
}

func startHub(t *testing.T) *hub {
	t.Helper()
	t.Parallel()
	cluster := testnats.StartCluster(t, len(all))
	h := &hub{t: t, cluster: cluster, urls: cluster.URLs(), last: map[string]uint64{}}
	admin := h.signsIn()
	for _, store := range storesOf(len(all)) {
		cluster.CreateStream(t, store)
		cluster.AwaitStreamApplied(t, "$G", store.Name)
		cluster.AwaitInterest(t, strings.TrimSuffix(store.Subjects[0], ">")+"settled")
	}
	h.names(admin)
	return h
}

func startLoneServer(t *testing.T) *hub {
	t.Helper()
	t.Parallel()
	_, url := testnats.Start(t)
	h := &hub{t: t, urls: []string{url}, last: map[string]uint64{}}
	admin := h.signsIn()
	for _, store := range storesOf(1) {
		_, err := h.js.AddStream(&store)
		require.NoError(t, err)
	}
	h.names(admin)
	return h
}

func storesOf(copies int) (made []nats.StreamConfig) {
	for name, prefix := range map[string]string{native.MailboxStream: native.SessionMailboxPrefix, "KV_" + native.FanoutBucket: "$KV." + native.FanoutBucket + "."} {
		made = append(made, nats.StreamConfig{
			Name: name, Subjects: []string{prefix + ">"}, Storage: nats.FileStorage, Replicas: copies, Metadata: map[string]string{bus.StreamIDMetadataKey: "mail-a"},
		})
	}
	return made
}

func (h *hub) names(admin *nats.Conn) {
	t := h.t
	t.Helper()
	key, err := native.FanoutLossKey(native.FanoutLossStoreMailboxes)
	require.NoError(t, err)
	loss, err := native.FanoutLoss{Value: strings.TrimPrefix(mailNow, "mail-a."), At: 1, StreamID: "mail-a"}.Encode()
	require.NoError(t, err)
	_, err = kvpublish.Put(testnats.Context(t), admin, "$KV."+native.FanoutBucket+"."+key, loss)
	require.NoError(t, err)
}

func (h *hub) declares() {
	h.t.Helper()
	config := topology.CatchupOldMail().Config
	_, err := h.js.AddConsumer(native.MailboxStream, &config)
	require.NoError(h.t, err)
}

func (h *hub) holds(session string, n int) (numbers []uint64) {
	h.t.Helper()
	info, err := h.js.StreamInfo(native.MailboxStream)
	require.NoError(h.t, err)
	next := info.State.LastSeq + 1
	for range n {
		stored, err := h.js.PublishMsg(mailCopy(h.t, session, next, h.last[session]))
		require.NoError(h.t, err)
		require.Equal(h.t, next, stored.Sequence)
		h.last[session], next, numbers = next, next+1, append(numbers, next)
	}
	return numbers
}

func (h *hub) damages(member int, numbers ...uint64) {
	h.t.Helper()
	var bodies [][]byte
	for _, seq := range numbers {
		stored, err := h.js.GetMsg(native.MailboxStream, seq)
		require.NoError(h.t, err)
		bodies = append(bodies, stored.Data)
	}
	info, err := h.js.StreamInfo(native.MailboxStream)
	require.NoError(h.t, err)
	h.cluster.AwaitStreamStored(h.t, "$G", native.MailboxStream, len(all), info.State.LastSeq)
	h.cluster.Servers[member].FlipStored(h.t, native.MailboxStream, bodies...)
	h.cluster.AwaitReady(h.t)
	h.cluster.AwaitStreamStored(h.t, "$G", native.MailboxStream, len(all), info.State.LastSeq)
	h.signsIn()
}

func (h *hub) signsIn() *nats.Conn {
	h.t.Helper()
	admin := testnats.Connect(h.t, strings.Join(h.urls, ","))
	h.t.Cleanup(admin.Close)
	var err error
	h.js, err = admin.JetStream(testnats.MaxWait(h.t))
	require.NoError(h.t, err)
	return admin
}

func (h *hub) connects(url string) *nats.Conn {
	h.t.Helper()
	conn, err := testnats.AwaitConnectSeed(h.t, url, "", nats.ReconnectBufSize(-1))
	require.NoError(h.t, err)
	h.t.Cleanup(conn.Close)
	return conn
}

func oneSet(conn *nats.Conn) stores.Conns { return stores.Conns{Log: conn, Native: conn} }

func (h *hub) consumes(url string) *consumer {
	h.t.Helper()
	return &consumer{
		conn: h.connects(url), places: stores.NewPlaces(), clock: clock.Real(),
		own: natsconn.NewOwnDeliveries(native.MailboxStream, topology.CatchupOldMailDurable, slog.New(slog.DiscardHandler), clock.Real()),
	}
}

type liveReader struct {
	*Reader
	h *hub
}

func (h *hub) reads() *liveReader {
	h.t.Helper()
	conn := h.connects(h.urls[0])
	r := &liveReader{h: h, Reader: New(Settings{
		Clock: clock.Real(), Logger: slog.New(slog.DiscardHandler), Places: stores.NewPlaces(), Bytes: 1000 * CopyBytes, Silent: h.said.Add,
	})}
	ctx, end := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- r.Read(ctx, oneSet(conn)) }()
	h.t.Cleanup(func() { end(); testwait.ReceiveInCleanup(h.t, "the reader to end", ended) })
	testwait.Eventually(h.t, "the reader to stand", func() bool { _, err := r.standing(); return err == nil })
	return r
}

func (r *liveReader) gets(session string, numbers []uint64) {
	t := r.h.t
	t.Helper()
	listed := slices.Clone(numbers)
	slices.Reverse(listed)
	run := testwait.Until(t, "all that "+session+" lacks", func() (chains.OldRun, bool) {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		run, err := r.Run(ctx, chains.Question{Session: session, Mailbox: mailNow, Listed: listed, Whole: true, Old: listed[0] + 1, Last: listed[0]})
		return run, err == nil && !run.Waits
	})
	require.Equal(t, numbers, numbersOf(run))
	require.Zero(t, run.Gone)
}

func (r *liveReader) finds(want chains.Found, session string, seq uint64) {
	t := r.h.t
	t.Helper()
	testwait.Until(t, "a question for a number to show "+string(want), func() (chains.Found, bool) {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		read, err := r.Entries(ctx, stores.Identity{Name: mailNow}, []chains.Wanted{{Session: session, Seq: seq}})
		if err != nil {
			return chains.NoAnswer, false
		}
		if read[0].Found == chains.Here {
			require.Equal(t, seq, read[0].Entry.Seq)
		}
		return read[0].Found, read[0].Found == want
	})
}

func TestOldMailComesFromEachServerThatHasIt(t *testing.T) {
	h := startHub(t)
	h.declares()
	mail, others := h.holds(reader, 10), h.holds(other, 5)
	mail = append(mail, h.holds(reader, 10)...)
	h.holds(other, 1)
	h.damages(0, mail[4])
	h.damages(1, mail[4], mail[12])
	require.NoError(t, h.js.DeleteMsg(native.MailboxStream, others[2]))
	r := h.reads()
	r.gets(reader, mail)
	r.finds(chains.Here, reader, mail[4])
	r.finds(chains.Nowhere, other, others[2])
	testwait.Eventually(t, "the loss to be proven beside a number above the end", func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		read, err := r.Entries(ctx, stores.Identity{Name: mailNow}, []chains.Wanted{{Session: other, Seq: 1000}, {Session: other, Seq: others[2]}})
		return err == nil && read[0].Found == chains.NoAnswer && read[1].Found == chains.Nowhere
	})

	h.cluster.Servers[2].Stop(t)
	testwait.Eventually(t, "two servers to say what they have, and the third nothing", func() bool {
		read, err := r.Entries(testnats.Context(t), stores.Identity{Name: mailNow}, []chains.Wanted{{Session: reader, Seq: mail[4]}, {Session: other, Seq: others[2]}, {Session: reader, Seq: mail[12]}})
		if err != nil || read[2].Found != chains.Here {
			return false
		}
		require.Equal(t, chains.NoAnswer, read[0].Found)
		require.Equal(t, chains.NoAnswer, read[1].Found, "what all three lacked before is proven by no question of now")
		return true
	})
	h.cluster.Servers[2].Start(t)
	r.finds(chains.Here, reader, mail[4])
	r.finds(chains.Nowhere, other, others[2])
	r.gets(reader, mail)
}

func TestTheOnlyServerProvesThatACopyIsGone(t *testing.T) {
	h := startLoneServer(t)
	config := topology.CatchupOldMail().Config
	config.Replicas, config.MemoryStorage = 0, false
	_, err := h.js.AddConsumer(native.MailboxStream, &config)
	require.NoError(t, err)
	mail := h.holds(reader, 5)
	require.NoError(t, h.js.DeleteMsg(native.MailboxStream, mail[2]))
	r := h.reads()
	r.finds(chains.Here, reader, mail[1])
	r.finds(chains.Nowhere, reader, mail[2])
	r.finds(chains.Foreign, other, mail[3])
}

func TestAConsumerThatIsNotThereIsSaidUntilItIsDeclared(t *testing.T) {
	h := startHub(t)
	mail := h.holds(reader, 3)
	r := h.reads()
	require.ErrorIs(t, testwait.Next(t, "the word that the consumer is not there", &h.said, func(error) bool { return true }), errNoConsumer)
	listed := slices.Clone(mail)
	slices.Reverse(listed)
	run, err := r.Run(testnats.Context(t), chains.Question{Session: reader, Mailbox: mailNow, Listed: listed, Whole: true, Old: 4, Last: 3})
	require.NoError(t, err)
	require.True(t, run.Waits)
	require.Empty(t, run.Entries)
	_, err = r.Entries(testnats.Context(t), stores.Identity{Name: mailNow}, []chains.Wanted{{Session: reader, Seq: 1}})
	require.ErrorIs(t, err, errNoAnswer)
	silent, known := r.ConsumerSilent(testnats.Context(t))
	require.Equal(t, []bool{true, true}, []bool{silent, known})
	h.declares()
	r.gets(reader, mail)
	silent, known = r.ConsumerSilent(testnats.Context(t))
	require.Equal(t, []bool{false, true}, []bool{silent, known})
}

func TestAReadAfterABadSecondAsksForTheLeaderAgain(t *testing.T) {
	t.Parallel()
	for stream, read := range map[string]func(of mailboxes) error{
		native.MailboxStream: func(of mailboxes) error {
			_, err := of.ReadMailbox(testnats.Context(t), 1)
			return err
		},
		"KV_" + native.FanoutBucket: func(of mailboxes) error {
			_, err := of.ReadMailboxIdentity(testnats.Context(t))
			return err
		},
	} {
		t.Run(stream, func(t *testing.T) {
			h := startHub(t)
			h.holds(reader, 1)
			member := testnats.StartLeaderlessMember(t, h.cluster.URLs()[0], stream)
			of, err := leaderReads(oneSet(h.connects(member.URL())), stores.NewPlaces())
			require.NoError(t, err)
			member.Answers(testnats.AnswersNever, testnats.AnswersAlone)
			require.ErrorIs(t, read(of), bus.ErrNoLeaderAnswered)
			member.Answers(testnats.AnswersNever, testnats.AnswersFirst)
			require.NoError(t, read(of))
		})
	}
}

func TestAReaderRefusesAConnectionThatSendsLater(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	r := New(Settings{Clock: clock.Real(), Logger: slog.New(slog.DiscardHandler), Places: stores.NewPlaces(), Bytes: CopyBytes, Silent: func(error) {}})
	require.ErrorContains(t, r.Read(ctx, oneSet(conn)), "ReconnectBufSize")
}

func TestAServerEndsAPullWithoutACopyOnlyWhenItsTimeIsOver(t *testing.T) {
	h := startHub(t)
	h.declares()
	h.holds(reader, 3)
	c := h.consumes(h.cluster.URLs()[0])
	for _, row := range []struct {
		what   string
		from   uint64
		within time.Duration
		want   []uint64
	}{
		{"a stretch that begins with the last copy", 3, pullsFor, []uint64{3}},
		{"a stretch that begins above the last copy", 4, pullsFor, nil},
		{"a question for a number above the last copy", 4, firstWithin, nil},
	} {
		require.NoError(t, c.resets(t.Context(), row.from), row.what)
		var came []uint64
		began := time.Now()
		require.NoError(t, c.pulls(t.Context(), 2, row.within, func(d delivery) { came = append(came, d.number) }), row.what)
		took := time.Since(began)
		require.Equal(t, row.want, came, row.what)
		require.Equal(t, row.want == nil, took >= row.within, "%s took %s of %s", row.what, took, row.within)
	}
}

func TestTheConsumerIsResetOnlyOnceAPullIsOver(t *testing.T) {
	h := startHub(t)
	h.declares()
	h.holds(reader, 3)
	pulls := testnats.StartUnansweredRelayOn(t, h.cluster.URLs()[0], consumerCalls+"MSG.NEXT."+native.MailboxStream+"."+topology.CatchupOldMailDurable)
	c := h.consumes(pulls.URL())
	takes := func(ctx context.Context) (came []uint64, err error) {
		err = c.pulls(ctx, 5, pullsFor, func(d delivery) { came = append(came, d.number, d.delivered) })
		return came, err
	}
	require.NoError(t, c.resets(t.Context(), 2))
	came, err := takes(t.Context())
	require.NoError(t, err, "the server ends a pull for more than there is")
	require.Equal(t, []uint64{2, 1, 3, 2}, came)
	require.NoError(t, c.resets(t.Context(), 1))

	pulls.Arm(1)
	came, err = takes(t.Context())
	require.ErrorIs(t, err, errSilent)
	require.Empty(t, came)

	pulls.Arm(1)
	ctx, end := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer end()
	began := time.Now()
	_, err = takes(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NoError(t, c.resets(t.Context(), 1))
	require.GreaterOrEqual(t, time.Since(began), pullsFor, "the server can still hold the pull")
	came, err = takes(t.Context())
	require.NoError(t, err)
	require.Equal(t, []uint64{1, 1, 2, 2, 3, 3}, came)
}
