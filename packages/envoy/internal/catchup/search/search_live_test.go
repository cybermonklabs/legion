//go:build natslive

package search

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type hub struct {
	t       *testing.T
	cluster *testnats.Cluster
	js      jetstream.JetStream
	log     jetstream.Stream
	name    string
}

func newHub(t *testing.T, last int, topicAt ...uint64) *hub {
	t.Helper()
	h := &hub{t: t, cluster: testnats.StartCluster(t, 3)}
	fanout := "$KV." + native.FanoutBucket + "."
	h.cluster.CreateStream(t, nats.StreamConfig{
		Name: "KV_" + native.FanoutBucket, Subjects: []string{fanout + ">"}, Storage: nats.FileStorage, Replicas: 3, MaxMsgsPerSubject: 1,
		Metadata: map[string]string{bus.StreamIDMetadataKey: "fanout-a"},
	})
	h.cluster.CreateStream(t, nats.StreamConfig{
		Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.FileStorage, Replicas: 3,
		Metadata: map[string]string{bus.StreamIDMetadataKey: "log-a"},
	})
	admin := testnats.Connect(t, h.cluster.URL())
	t.Cleanup(admin.Close)
	key, err := native.FanoutLossKey(native.FanoutLossStoreLog)
	require.NoError(t, err)
	drawn := strings.Repeat("1", 32)
	loss, err := native.FanoutLoss{Value: drawn, At: 1, StreamID: "log-a"}.Encode()
	require.NoError(t, err)
	_, err = kvpublish.Put(testnats.Context(t), admin, fanout+key, loss)
	require.NoError(t, err)
	h.name = "log-a." + drawn
	h.uses(admin)
	for seq := uint64(1); seq <= uint64(last); seq++ {
		subject := fmt.Sprintf("notifications.o.%d", seq)
		if slices.Contains(topicAt, seq) {
			subject = fmt.Sprintf("notifications.t.%d", seq)
		}
		_, err := h.js.PublishMsgAsync(&nats.Msg{Subject: subject, Header: nats.Header{"N": {fmt.Sprint(seq)}}, Data: []byte(body(seq))})
		require.NoError(t, err)
	}
	select {
	case <-h.js.PublishAsyncComplete():
	case <-testnats.Context(t).Done():
		t.Fatal("the log did not take every message")
	}
	h.cluster.AwaitStreamStored(t, "$G", bus.Stream, 3, uint64(last))
	return h
}

func (h *hub) uses(admin *nats.Conn) {
	h.t.Helper()
	js, err := jetstream.New(admin, testnats.RequestTimeout(h.t))
	require.NoError(h.t, err)
	h.js = js
	h.log, err = js.Stream(testnats.Context(h.t), bus.Stream)
	require.NoError(h.t, err)
}

type hubSearcher struct {
	*Searcher
	conn  *nats.Conn
	store *stores.Store
}

func (s hubSearcher) Page(ctx context.Context, q Question) (Page, Cleanup, error) {
	return s.Searcher.Page(ctx, s.conn, s.store, q)
}

func (h *hub) searcher(url string) hubSearcher {
	h.t.Helper()
	conn, err := testnats.AwaitConnectSeed(h.t, url, "", nats.ReconnectBufSize(-1), nats.MaxReconnects(-1), nats.ReconnectWait(50*time.Millisecond),
		func(options *nats.Options) error { options.AllowReconnect = true; return nil })
	require.NoError(h.t, err)
	h.t.Cleanup(conn.Close)
	store, err := stores.New(stores.Conns{Log: conn, Native: conn}, stores.NewPlaces(), stores.TopicRead, new(bus.LeaderAsks))
	require.NoError(h.t, err)
	return hubSearcher{Searcher: New(slog.New(slog.DiscardHandler), clock.Real()), conn: conn, store: store}
}

func asks(limit int) Question {
	return Question{Topic: wanted, Limit: limit, Bytes: 1 << 20, Judge: judging(Open), JudgeText: judgingText(Open, "")}
}

func (h *hub) after(q Question, seq uint64) Question {
	q.After = &Place{LogID: h.name, Seq: seq}
	return q
}

func (h *hub) page(s hubSearcher, q Question) Page {
	h.t.Helper()
	page, cleanup, err := s.Page(testnats.Context(h.t), q)
	cleanup(testnats.Context(h.t))
	require.NoError(h.t, err)
	require.Equal(h.t, h.name, page.LogID)
	for _, m := range page.Messages {
		require.Equal(h.t, body(m.Seq), string(m.Data))
		require.Equal(h.t, fmt.Sprintf("notifications.t.%d", m.Seq), m.Subject)
		require.Equal(h.t, fmt.Sprint(m.Seq), m.Header.Get("N"))
	}
	return page
}

func (h *hub) readers() (names []string) {
	h.t.Helper()
	list := h.log.ConsumerNames(testnats.Context(h.t))
	for name := range list.Name() {
		names = append(names, name)
	}
	require.NoError(h.t, list.Err())
	slices.Sort(names)
	return names
}

func (h *hub) awaitReaders(names ...string) {
	h.t.Helper()
	began := testwait.Now()
	testwait.Until(h.t, fmt.Sprintf("the readers %v alone to stand", names), func() ([]string, bool) {
		stand := h.readers()
		return stand, slices.Equal(stand, names)
	})
	require.Less(h.t, testwait.Now().Sub(began), readerLasts/2, "a reader that nobody deletes goes by itself")
}

func TestTheWholeTopicPageByPage(t *testing.T) {
	t.Parallel()
	h := newHub(t, 400, 3, 150, 151, 390)
	for _, seq := range []uint64{200, 201, 400} {
		require.NoError(t, h.log.DeleteMsg(testnats.Context(t), seq))
	}
	s := h.searcher(h.cluster.URL())
	_, err := h.js.CreateConsumer(testnats.Context(t), bus.Stream, jetstream.ConsumerConfig{Name: readerName(0), AckPolicy: jetstream.AckNonePolicy, InactiveThreshold: time.Minute})
	require.NoError(t, err)

	first, cleanup, err := s.Page(testnats.Context(t), asks(2))
	require.NoError(t, err)
	require.Equal(t, []uint64{3, 150}, numbersOf(first))
	require.EqualValues(t, 150, first.Reached)
	require.True(t, first.More)
	require.Empty(t, first.Texts)
	made, err := h.log.Consumer(testnats.Context(t), readerName(1))
	require.NoError(t, err)
	config := made.CachedInfo().Config
	require.NotEmpty(t, config.Metadata["envoy_search"])
	require.Equal(t, []string{wanted}, config.FilterSubjects)
	require.Equal(t, []any{jetstream.AckNonePolicy, 1, true, time.Minute, false}, []any{config.AckPolicy, config.Replicas, config.MemoryStorage, config.InactiveThreshold, config.HeadersOnly})
	cleanup(testnats.Context(t))
	h.awaitReaders(readerName(0))

	next := h.page(s, h.after(asks(1), first.Reached))
	require.Equal(t, []uint64{151}, numbersOf(next))
	require.True(t, next.More)
	last := h.page(s, h.after(asks(50), next.Reached))
	require.Equal(t, []uint64{390}, numbersOf(last))
	require.EqualValues(t, 400, last.Reached)
	require.False(t, last.More)
	require.Equal(t, []Range{{200, 201}, {400, 400}}, last.Unreadable)
	h.awaitReaders(readerName(0))

	at := next.Messages[0].StoredAt
	since := asks(50)
	since.Since = at
	from := h.page(s, since)
	require.Contains(t, numbersOf(from), uint64(151))
	require.False(t, from.More)
	for _, m := range from.Messages {
		require.False(t, m.StoredAt.Before(at))
	}

	whole := h.page(s, asks(50))
	require.Equal(t, []uint64{3, 150, 151, 390}, numbersOf(whole))
	require.EqualValues(t, 400, whole.Reached)
	require.False(t, whole.More)
	require.Equal(t, []Range{{200, 201}, {400, 400}}, whole.Unreadable)

	none := asks(50)
	none.Topic = "notifications.nobody.>"
	empty := h.page(s, none)
	require.Empty(t, empty.Messages)
	require.False(t, empty.More)

	require.NoError(t, h.log.Purge(testnats.Context(t), jetstream.WithPurgeSequence(151)))
	expired := h.page(s, h.after(asks(50), 100))
	require.Equal(t, []uint64{151, 390}, numbersOf(expired))
	require.Equal(t, &Range{101, 150}, expired.Expired)
}

func TestADamagedMessageIsNamed(t *testing.T) {
	t.Parallel()
	h := newHub(t, 40, 3, 7, 30, 40)
	for _, server := range h.cluster.Servers {
		server.FlipStored(t, bus.Stream, []byte(body(7)), []byte(body(40)))
		h.cluster.AwaitReady(t)
	}
	s := h.searcher(h.cluster.URL())
	testwait.Until(t, "a leader of the log to answer a page", func() (error, bool) {
		_, cleanup, err := s.Page(testnats.Context(t), h.after(asks(1), 1))
		cleanup(testnats.Context(t))
		return err, err == nil
	})
	page := h.page(s, asks(50))
	require.Equal(t, []uint64{3, 30}, numbersOf(page))
	require.Equal(t, []Range{{7, 7}, {40, 40}}, page.Unreadable)
	require.EqualValues(t, 40, page.Reached)
	require.False(t, page.More)
	page = h.page(s, h.after(asks(50), 3))
	require.Equal(t, []uint64{30}, numbersOf(page))
	require.Equal(t, []Range{{7, 7}, {40, 40}}, page.Unreadable)
	require.False(t, page.More)
}

// Any client can have a message stored whose header nobody can decode, and the log keeps it like any other.
func TestAMessageWithABrokenHeaderComesWithoutOne(t *testing.T) {
	t.Parallel()
	h := newHub(t, 10, 3)
	testnats.PublishHeaderBlock(t, h.cluster.URLs()[0], "", "notifications.t.11", []byte("NATS/1.0\r\nName value\r\n\r\n"), []byte(body(11)))
	h.cluster.AwaitStreamStored(t, "$G", bus.Stream, 3, 11)
	s := h.searcher(h.cluster.URL())
	comes := func(t *testing.T, q Question) Message {
		t.Helper()
		page, cleanup, err := s.Page(testnats.Context(t), q)
		cleanup(testnats.Context(t))
		require.NoError(t, err)
		require.False(t, page.More)
		require.EqualValues(t, 11, page.Reached)
		require.NotEmpty(t, page.Messages)
		last := page.Messages[len(page.Messages)-1]
		require.Equal(t, Message{Seq: 11, Subject: "notifications.t.11", Data: []byte(body(11)), StoredAt: last.StoredAt}, last)
		return last
	}
	stored := comes(t, asks(50)).StoredAt
	t.Run("a page behind a place", func(t *testing.T) { comes(t, h.after(asks(50), 3)) })
	t.Run("a page since a time", func(t *testing.T) {
		since := asks(50)
		since.Since = stored
		comes(t, since)
	})
}

// Any client can give a message the header with which a key-value store marks a deleted key.
func TestAMessageWithADeletionsHeaderKeepsItsText(t *testing.T) {
	t.Parallel()
	h := newHub(t, 10, 3)
	_, err := h.js.PublishMsg(testnats.Context(t), &nats.Msg{
		Subject: "notifications.t.11", Header: nats.Header{"N": {"11"}, "KV-Operation": {"DEL"}}, Data: []byte(body(11)),
	})
	require.NoError(t, err)
	page := h.page(h.searcher(h.cluster.URL()), h.after(asks(50), 3))
	require.Equal(t, []uint64{11}, numbersOf(page))
	require.Equal(t, body(11), string(page.Messages[0].Data))
}

// The records of a private project lie under names of their own, and a session asks for the topic that it knows.
func TestAPageHasThePrivateRecordsOfItsTopic(t *testing.T) {
	t.Parallel()
	h := newHub(t, 4)
	config := h.log.CachedInfo().Config
	config.Subjects = append(config.Subjects, contracts.PrivateSubject("*", contracts.DispatchRecordTopicPrefix+">"))
	_, err := h.js.UpdateStream(testnats.Context(t), config)
	require.NoError(t, err)
	record := contracts.PrivateSubject("ALPHA", contracts.DispatchRecordTopicPrefix+"ALPHA.ALPHA-7.plan.recorded")
	for _, subject := range []string{record, contracts.PrivateSubject("BETA", contracts.DispatchRecordTopicPrefix+"BETA.BETA-7.plan.recorded")} {
		_, err := h.js.Publish(testnats.Context(t), subject, []byte("a record"))
		require.NoError(t, err)
	}
	first := asks(50)
	first.Topic = contracts.DispatchRecordTopicPrefix + "ALPHA.>"
	s := h.searcher(h.cluster.URL())
	for name, q := range map[string]Question{"the first page": first, "a page behind a place": h.after(first, 3)} {
		page, cleanup, err := s.Page(testnats.Context(t), q)
		cleanup(testnats.Context(t))
		require.NoError(t, err, name)
		require.Equal(t, []uint64{5}, numbersOf(page), name)
		require.Equal(t, record, page.Messages[0].Subject, name)
		require.EqualValues(t, 6, page.Reached, name)
		require.False(t, page.More, name)
	}
}

func TestAStartingMemberEndsNoPage(t *testing.T) {
	t.Parallel()
	h := newHub(t, 20, 3, 7)
	member := testnats.StartStartingMember(t, h.cluster.URLs()[0], bus.Stream)
	s := h.searcher(member.URL())
	require.Equal(t, []uint64{3, 7}, numbersOf(h.page(s, asks(50))))
	for name, answers := range map[string]func(ofSubjects bool) bool{
		"every question":        func(bool) bool { return true },
		"the topic's count":     func(ofSubjects bool) bool { return ofSubjects },
		"all but the first one": afterOne(),
	} {
		member.Answers(answers)
		page, cleanup, err := s.Page(testnats.Context(t), asks(50))
		cleanup(testnats.Context(t))
		require.Error(t, err, name)
		require.Zero(t, page, name)
	}
}

func afterOne() func(bool) bool {
	asked := make(chan struct{}, 1)
	return func(bool) bool {
		select {
		case asked <- struct{}{}:
			return false
		default:
			return true
		}
	}
}

func TestALostReaderLeavesNothingOut(t *testing.T) {
	t.Parallel()
	const last = 2500
	h := newHub(t, last, 7, 500, 1700, 2490)
	s := h.searcher(h.cluster.URL())
	q := asks(50)
	stopped := false
	q.Judge = func(_ context.Context, subject string) Verdict {
		if subject == "notifications.t.500" && !stopped {
			stopped = true
			reader, err := h.log.Consumer(testnats.Context(t), readerName(0))
			if err != nil {
				t.Error(err)
				return Unknown
			}
			h.cluster.Servers[h.cluster.Member(reader.CachedInfo().Cluster.Leader)].Stop(t)
		}
		return Open
	}
	var found []uint64
	reached, more := uint64(1), true
	tries := 0
	testwait.Until(t, "the pages to come to the log's end", func() (string, bool) {
		tries++
		page, cleanup, err := s.Page(testnats.Context(t), h.after(q, reached))
		go cleanup(t.Context())
		if err != nil {
			return fmt.Sprintf("after %d: %v", reached, err), false
		}
		if len(page.Unreadable) != 0 || page.Reached < reached {
			t.Errorf("after %d: %+v", reached, page)
		}
		found, reached, more = append(found, numbersOf(page)...), page.Reached, page.More
		return fmt.Sprintf("reached %d", reached), !more
	})
	require.True(t, stopped)
	require.Greater(t, tries, 1)
	require.Equal(t, []uint64{7, 500, 1700, 2490}, found)
	require.EqualValues(t, last, reached)
}

type usedReaders struct {
	jetstream.JetStream
	t    *testing.T
	used string
}

func (u usedReaders) CreateConsumer(ctx context.Context, stream string, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	made, err := u.JetStream.CreateConsumer(ctx, stream, config)
	if err != nil || config.Name != u.used {
		return made, err
	}
	testwait.Until(u.t, "the reader to give its first message", func() (string, bool) {
		_, err := made.Next()
		return fmt.Sprint(err), err == nil
	})
	return u.JetStream.Consumer(ctx, stream, config.Name)
}

func TestAReaderThatIsNotNewIsPassedOver(t *testing.T) {
	t.Parallel()
	h := newHub(t, 20, 3, 7, 12)
	s := h.searcher(h.cluster.URL())
	js, err := jetstream.New(s.conn)
	require.NoError(t, err)
	from := natsReaders{conn: s.conn, js: usedReaders{JetStream: js, t: t, used: readerName(0)}, logger: s.logger, clock: s.clock}
	page, cleanup, err := s.pageOf(testnats.Context(t), s.store, from, h.after(asks(50), 5), filtersOf(wanted))
	require.NoError(t, err)
	require.Equal(t, []uint64{7, 12}, numbersOf(page))
	require.False(t, page.More)
	h.awaitReaders(readerName(1))
	cleanup(testnats.Context(t))
	h.awaitReaders()
}
