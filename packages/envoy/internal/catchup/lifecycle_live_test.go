//go:build natslive

package catchup_test

import (
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const writesAtOnce = 1024

type heldStore struct {
	url    string
	admin  *natsgo.Conn
	writes chan *natsgo.Msg
}

func startHeldStore(t *testing.T) *heldStore {
	t.Helper()
	_, url := testnats.StartConfig(t, hubUsers(t, natsgrant.CatchupAnswer()), nil, true)
	return heldStoreOf(t, url)
}

func heldStoreOf(t *testing.T, url string) *heldStore {
	t.Helper()
	s := &heldStore{url: url, admin: connectAs(t, url), writes: make(chan *natsgo.Msg, 2*writesAtOnce)}
	_, err := s.admin.ChanSubscribe("$KV."+native.PresenceBucket+".*.*", s.writes)
	require.NoError(t, err)
	record := "$KV." + native.PresenceBucket + "." + native.ReadServiceKey
	_, err = s.admin.Subscribe("$JS.API.DIRECT.GET."+presenceStream+"."+record, func(get *natsgo.Msg) {
		_ = get.RespondMsg(&natsgo.Msg{Header: natsgo.Header{"Status": {"404"}, "Description": {"Message Not Found"}}})
	})
	require.NoError(t, err)
	_, err = s.admin.Subscribe(record, func(write *natsgo.Msg) {
		_ = write.Respond(fmt.Appendf(nil, `{"stream":%q,"seq":1}`, presenceStream))
	})
	require.NoError(t, err)
	require.NoError(t, s.admin.FlushWithContext(testnats.Context(t)))
	return s
}

func (s *heldStore) awaitOneReplica(t *testing.T) {
	t.Helper()
	testwait.Until(t, "one replica to be left in the queue", func() ([]string, bool) {
		held := testnats.Subscriptions(t, s.admin, heartbeatSubject(t, sessionA))
		return held, len(held) == 1
	})
}

func (s *heldStore) requireStands(t *testing.T, session *client, heartbeats int) {
	t.Helper()
	for i := range heartbeats {
		answered := session.begin(t, fmt.Sprintf("b%d", i))
		confirm(t, testwait.Receive(t, "the write of a heartbeat", s.writes))
		got := testwait.Receive(t, "the answer of a heartbeat", answered)
		require.NoError(t, got.err)
		require.Equal(t, native.HeartbeatPresenceStands, got.answer.Presence)
	}
}

func confirm(t *testing.T, write *natsgo.Msg) {
	t.Helper()
	require.NoError(t, write.Respond(fmt.Appendf(nil, `{"stream":%q,"seq":1}`, presenceStream)))
}

type asked struct {
	answer native.HeartbeatAnswer
	err    error
}

func (c *client) begin(t *testing.T, instance string) <-chan asked {
	t.Helper()
	_, posted, err := c.postBeat(t, instance)
	require.NoError(t, err)
	ctx, answered := testnats.Context(t), make(chan asked, 1)
	go func() {
		select {
		case msg := <-posted:
			answer, err := native.DecodeHeartbeatAnswer(msg.Data)
			answered <- asked{answer, err}
		case <-ctx.Done():
			answered <- asked{err: ctx.Err()}
		}
	}()
	return answered
}

//nolint:paralleltest // it reads every goroutine of the process (awaitInWave), and a heartbeat of another test would count as one of its own.
func TestHeartbeatsThatComeTogetherAreWrittenTogether(t *testing.T) {
	s := startHeldStore(t)
	r := startAttending(t, s.url)
	session := signIn(t, s.url, sessionA)
	waves := r.waits.holdWaves()
	var answers []<-chan asked
	var writes []*natsgo.Msg
	for wave, instances := range [][]string{{"a1", "a2", "a3"}, {"b1", "b2"}} {
		for _, instance := range instances {
			answers = append(answers, session.begin(t, instance))
		}
		r.awaitUnderWay(t, len(answers))
		awaitInWave(t, len(instances))
		leave := testwait.Receive(t, fmt.Sprintf("wave %d to be set", wave), waves)
		if wave == 0 {
			r.advance(t, storeTimeout)
		}
		require.Empty(t, s.writes, "a write left before its wave")
		leave()
		for range instances {
			writes = append(writes, testwait.Receive(t, "a write of a wave, with every write before it unconfirmed", s.writes))
		}
		require.Empty(t, waves, "the heartbeats of one wave set more than one")
	}
	for _, write := range writes {
		confirm(t, write)
	}
	requireAllStand(t, answers)
}

//nolint:paralleltest // it reads every goroutine of the process (inWave), and a heartbeat of another test would count as one of its own.
func TestAWaveTakesTheHeartbeatsOfFiftyMilliseconds(t *testing.T) {
	s := startHeldStore(t)
	r := startAttending(t, s.url)
	session := signIn(t, s.url, sessionA)
	r.waits.timed.Store(true)
	const heartbeats, apart = 10, 1150 * time.Microsecond
	ends := r.clock.Now().Add(50 * time.Millisecond)
	var answers []<-chan asked
	for i := range heartbeats {
		if i > 0 {
			r.clock.Advance(apart)
		}
		answers = append(answers, session.begin(t, fmt.Sprintf("a%d", i)))
		testwait.Until(t, "each heartbeat to wait for its wave or to be at the store", func() (int, bool) {
			here := inWave() + len(s.writes)
			return here, here == len(answers)
		})
		require.Empty(t, s.writes, "a write left %s after the first heartbeat", time.Duration(i)*apart)
	}
	require.True(t, slices.ContainsFunc(r.clock.Armed(), ends.Equal), "the wave does not end at %s: %s", ends, r.clock.Armed())
	r.clock.Set(ends)
	for range heartbeats {
		confirm(t, testwait.Receive(t, "a write of the wave", s.writes))
	}
	requireAllStand(t, answers)
}

func TestAStopSendsTheWritesThatWaitForTheirWave(t *testing.T) {
	t.Parallel()
	s := startHeldStore(t)
	r := startReplica(t, s.url)
	session := signIn(t, s.url, sessionA)
	r.waits.holdWaves()
	answers := []<-chan asked{session.begin(t, "a1"), session.begin(t, "a2")}
	r.awaitUnderWay(t, len(answers))
	require.Empty(t, s.writes)
	r.end()
	for range answers {
		confirm(t, testwait.Receive(t, "a write that waited for its wave when the stop came", s.writes))
	}
	requireAllStand(t, answers)
	require.NoError(t, r.stop(t))
}

func TestAHeartbeatThatFindsNoPlaceIsUnavailable(t *testing.T) {
	t.Parallel()
	s := startHeldStore(t)
	r := startSharing(t, s.url)
	session := signIn(t, s.url, sessionA)
	var under []<-chan asked
	var writes []*natsgo.Msg
	for i := range writesAtOnce {
		under = append(under, session.begin(t, fmt.Sprint(i)))
	}
	for range writesAtOnce {
		writes = append(writes, testwait.Receive(t, "a write to reach the store", s.writes))
	}
	require.EqualValues(t, writesAtOnce, r.metric(t, "envoy_catchup_writes_under_way"))
	armed := r.clock.Arms()
	above := session.begin(t, "above")
	testwait.Until(t, "the heartbeat above the limit to wait for a place", func() (int, bool) { return r.clock.Arms(), r.clock.Arms() > armed })
	r.advance(t, time.Second)
	refused := testwait.Receive(t, "the answer of the heartbeat above the limit", above)
	require.NoError(t, refused.err)
	requireUnavailable(t, refused.answer)
	r.awaitOutcomes(t, "no_place", 1)
	require.Zero(t, r.outcomes(t, "unavailable"))

	armed = r.clock.Arms()
	waiting := session.begin(t, "waiting")
	testwait.Until(t, "the next heartbeat to wait for a place", func() (int, bool) { return r.clock.Arms(), r.clock.Arms() > armed })
	confirm(t, writes[0])
	confirm(t, testwait.Receive(t, "the write of the heartbeat that waited", s.writes))
	stands := testwait.Receive(t, "the answer of the heartbeat that waited", waiting)
	require.NoError(t, stands.err)
	require.Equal(t, native.HeartbeatPresenceStands, stands.answer.Presence)
	for _, write := range writes[1:] {
		confirm(t, write)
	}
	for _, answered := range under {
		got := testwait.Receive(t, "the answer of a heartbeat within the limit", answered)
		require.NoError(t, got.err)
	}
	testwait.Until(t, "no write to be under way", func() (float64, bool) {
		under := r.metric(t, "envoy_catchup_writes_under_way")
		return under, under == 0
	})
	r.advance(t, recordEvery-time.Second)
	r.awaitLine(t, "the replica to say why it writes no record", "does not write its own record", fmt.Sprintf("%d other writes were under way", writesAtOnce))
}

func TestAStopLeavesTheQueueBeforeItEndsWhatIsUnderWay(t *testing.T) {
	t.Parallel()
	s := startHeldStore(t)
	leaving := startReplica(t, s.url)
	session := signIn(t, s.url, sessionA)
	underWay := session.begin(t, "a1")
	write := testwait.Receive(t, "the write to reach the store", s.writes)
	staying := startReplica(t, s.url)

	leaving.end()
	s.awaitOneReplica(t)
	s.requireStands(t, session, 20)
	staying.awaitOutcomes(t, "stands", 20)
	select {
	case err := <-leaving.ended:
		t.Fatalf("the replica stopped with a heartbeat under way: %v", err)
	default:
	}
	confirm(t, write)
	got := testwait.Receive(t, "the answer of the heartbeat that was under way", underWay)
	require.NoError(t, got.err)
	require.Equal(t, native.HeartbeatPresenceStands, got.answer.Presence)
	require.NoError(t, leaving.stop(t))
}

func TestHeartbeatsGoOnWhereAReplicaIsKilled(t *testing.T) {
	t.Parallel()
	s := startHeldStore(t)
	proxy := testnats.StartProxy(t, s.url)
	startReplica(t, proxy.URL())
	staying := startReplica(t, s.url)
	session := signIn(t, s.url, sessionA)
	require.Len(t, testnats.Subscriptions(t, s.admin, heartbeatSubject(t, sessionA)), 2)
	proxy.Cut()
	s.awaitOneReplica(t)
	s.requireStands(t, session, 20)
	staying.awaitOutcomes(t, "stands", 20)
	proxy.Restore()
}

func TestAStopWithNoServerEnds(t *testing.T) {
	t.Parallel()
	proxy := testnats.StartProxy(t, startHeldStore(t).url)
	proxy.Cut()
	r := runReplica(t, proxy.URL())
	for _, series := range []string{"envoy_catchup_own_record_timestamp_seconds", "envoy_catchup_own_record_since_timestamp_seconds"} {
		require.Zero(t, r.metric(t, series), "%s of a replica that has read no record", series)
	}
	require.NoError(t, r.stop(t))
}

func (r *replica) awaitReadyz(t *testing.T, want int, text string, step time.Duration) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("/readyz to answer %d and say %q", want, text), func() (string, bool) {
		if step > 0 {
			r.clock.Advance(step)
		}
		code, body := r.get("/readyz")
		return body, code == want && strings.Contains(body, text)
	})
}

func TestAReplicaSaysWhyALoginIsRefused(t *testing.T) {
	t.Parallel()
	const refused = " has no connection to NATS: nats: Authorization Violation"
	s := startTimedStore(t)
	r := runReplicaWith(t, s.url, s.clock, "a-token-that-the-hub-refuses")
	r.awaitReadyz(t, http.StatusServiceUnavailable, natsgrant.KindCatchupAnswer+refused, 0)
	r.comeBack(t)
	r.awaitReady(t, http.StatusOK)
	require.NoError(t, os.WriteFile(r.token, []byte("a-token-that-the-hub-refuses"), 0o600))
	kick(t, s.url, []*testnats.Server{s.server}, natsgrant.KindCatchupStore)
	r.awaitReadyz(t, http.StatusServiceUnavailable, natsgrant.KindCatchupStore+refused, 0)
}

func TestAReplicaIsReadyOnlyOnceItHasReadTheServicesRecord(t *testing.T) {
	t.Parallel()
	read, users := natsgrant.CatchupStore().Publish[1], hubUsers(t, natsgrant.CatchupAnswer())
	noRecord := func(get *natsgo.Msg) {
		_ = get.RespondMsg(&natsgo.Msg{Header: natsgo.Header{"Status": {"404"}, "Description": {"Message Not Found"}}})
	}
	const healthy = `"status":"healthy"`
	for name, row := range map[string]struct {
		users    string
		first    natsgo.MsgHandler
		says     string
		then     int
		thenSays string
	}{
		"a store that does not answer": {users, func(*natsgo.Msg) {}, "context deadline exceeded", http.StatusOK, healthy},
		"a record that does not decode": {users, func(get *natsgo.Msg) {
			_ = get.RespondMsg(&natsgo.Msg{Data: []byte("[]"), Header: natsgo.Header{
				natsgo.JSStream: {presenceStream}, natsgo.JSSubject: {"$KV." + native.PresenceBucket + "." + native.ReadServiceKey},
				natsgo.JSSequence: {"7"}, natsgo.JSTimeStamp: {time.Now().Format(time.RFC3339Nano)},
			}})
		}, "the record stored at sequence 7", http.StatusOK, healthy},
		"a read that the server refuses": {strings.ReplaceAll(users, read, "nowhere"), noRecord, "Permissions Violation", http.StatusServiceUnavailable, "Permissions Violation"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.StartConfig(t, row.users, nil, true)
			admin := connectAs(t, url)
			var mended atomic.Bool
			var broken atomic.Int64
			_, err := admin.Subscribe(read, func(get *natsgo.Msg) {
				if mended.Load() {
					noRecord(get)
					return
				}
				broken.Add(1)
				row.first(get)
			})
			require.NoError(t, err)
			require.NoError(t, admin.FlushWithContext(testnats.Context(t)))
			r := runReplica(t, url)
			r.awaitReadyz(t, http.StatusServiceUnavailable, row.says, recordAgain)
			mended.Store(true)
			r.awaitReadyz(t, row.then, row.thenSays, recordAgain)
			if row.then != http.StatusOK {
				return
			}
			before := broken.Load()
			mended.Store(false)
			testwait.Until(t, "a later read to fail, and the next to begin", func() (int64, bool) {
				r.clock.Advance(recordAgain)
				reads := broken.Load() - before
				return reads, reads >= 2
			})
			code, body := r.get("/readyz")
			require.Equal(t, http.StatusOK, code, "a replica that has read the record once is ready although a later read fails: %s", body)
		})
	}
}

func TestAReplicaSaysWhatItsBucketLacks(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, hubUsers(t, natsgrant.CatchupAnswer()), []string{"-js"}, true)
	admin := connectAs(t, url)
	js, err := admin.JetStream()
	require.NoError(t, err)
	r := runReplica(t, url)
	r.awaitReadyz(t, http.StatusServiceUnavailable, "it does not exist, or has no leader", recordAgain)
	r.awaitLastTry(t, "failed")
	r.share(t)
	session := signIn(t, url, sessionA)
	requireUnavailable(t, session.beat(t, "a1"))

	stream := bucketStream(1)
	stream.AllowDirect = false
	testnats.CreateStreamOn(t, admin, stream)
	r.awaitReadyz(t, http.StatusServiceUnavailable, "its allow_direct is off", recordAgain)
	require.Equal(t, native.HeartbeatPresenceStands, session.beat(t, "a1").Presence)

	stream.AllowDirect = true
	_, err = js.UpdateStream(&stream)
	require.NoError(t, err)
	r.awaitReadyz(t, http.StatusOK, `"status":"healthy"`, recordAgain)

	stream.AllowDirect = false
	_, err = js.UpdateStream(&stream)
	require.NoError(t, err)
	r.awaitReadyz(t, http.StatusServiceUnavailable, "its allow_direct is off", recordAgain)
	require.NoError(t, js.DeleteStream(presenceStream))
	r.awaitReadyz(t, http.StatusServiceUnavailable, "it does not exist, or has no leader", recordAgain)
	for _, lacks := range []string{"it does not exist, or has no leader", "its allow_direct is off"} {
		require.Equal(t, 2, strings.Count(r.logs.String(), lacks), "the log says it once for each time that it begins:\n%s", r.logs)
	}

	_, err = admin.Subscribe(natsgrant.CatchupStore().Publish[1], func(*natsgo.Msg) {})
	require.NoError(t, err)
	r.awaitReadyz(t, http.StatusServiceUnavailable, "context deadline exceeded", recordAgain)
}

func TestAnAnswerThatTheServerRefusesIsCounted(t *testing.T) {
	t.Parallel()
	grant := natsgrant.CatchupAnswer()
	grant.Publish = []string{"nowhere.>"}
	_, url := testnats.StartConfig(t, hubUsers(t, grant), nil, true)
	s := heldStoreOf(t, url)
	r := startReplica(t, url)
	session := signIn(t, url, sessionA)
	for _, instance := range []string{"a1", "a2"} {
		session.begin(t, instance)
		confirm(t, testwait.Receive(t, "the write of a heartbeat", s.writes))
	}
	testwait.Until(t, "the replica to count both answers that the server refused", func() (float64, bool) {
		refused := r.metric(t, "envoy_catchup_answers_refused_total")
		return refused, refused == 2
	})
	r.awaitOutcomes(t, "stands", 2)
	require.Equal(t, 1, strings.Count(r.logs.String(), "refuses the answers"), "the log says it once:\n%s", r.logs)
}

func TestAnAnswerThatCannotBeSentIsCounted(t *testing.T) {
	t.Parallel()
	s := startHeldStore(t)
	r := startReplica(t, s.url)
	signIn(t, s.url, sessionA).begin(t, "a1")
	write := testwait.Receive(t, "the write of a heartbeat", s.writes)
	r.service.CloseAnsweringLogin()
	confirm(t, write)
	r.awaitOutcomes(t, "not_sent", 1)
	require.Zero(t, r.outcomes(t, "stands"), "an answer that no session got counts as one")
}

func TestAReplicaThatMayNotSubscribeEnds(t *testing.T) {
	t.Parallel()
	grant := natsgrant.CatchupAnswer()
	grant.Subscribe = []string{natsgrant.CatchupHeartbeats + " another-queue"}
	_, url := testnats.StartConfig(t, hubUsers(t, grant), nil, true)
	r := runReplica(t, url)
	err := testwait.Receive(t, "the replica to end", r.ended)
	r.ended <- err
	require.ErrorIs(t, err, natsgo.ErrPermissionViolation)
}
