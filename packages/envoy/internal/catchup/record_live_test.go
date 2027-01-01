//go:build natslive

package catchup_test

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

const (
	recordEvery  = 15 * time.Second
	recordAgain  = 5 * time.Second
	storeTimeout = 3 * time.Second

	failureWindow = 30 * time.Second
)

func after(earlier presence.ServiceRecord) func(presence.ServiceRecord) bool {
	return func(record presence.ServiceRecord) bool { return record.Revision > earlier.Revision }
}

func (h *hub) putRecord(t *testing.T, record native.ReadServiceRecord) presence.ServiceRecord {
	t.Helper()
	value, err := native.EncodeReadServiceRecord(record)
	require.NoError(t, err)
	_, err = h.kv.Put(testnats.Context(t), native.ReadServiceKey, value)
	require.NoError(t, err)
	h.store.AwaitReplicated(t, presenceStream)
	return h.record(t)
}

func TestTheRecordCountsOnAcrossWritesAndARestart(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	r := startAttending(t, h.url)
	first := h.awaitRecord(t, "the first record", after(presence.ServiceRecord{}))
	require.True(t, first.Since.Equal(first.StoredAt), "a first record counts from its own stored time: %+v", first)

	tryAgain(t, recordEvery, r)
	second := h.awaitRecord(t, "the next record", after(first))
	require.True(t, second.Since.Equal(first.Since), "%+v after %+v", second, first)
	require.InDelta(t, r.clock.Now().Unix(), r.metric(t, "envoy_catchup_own_record_timestamp_seconds"), 5)
	require.NoError(t, r.stop(t))

	h.store.AwaitReplicated(t, presenceStream)
	next := startAttending(t, h.url)
	third := h.awaitRecord(t, "the record of the next replica", after(second))
	require.True(t, third.Since.Equal(first.Since), "a restart within 90 seconds is no break: %+v after %+v", third, second)

	long := third.Since.Add(-time.Hour)
	h.putRecord(t, native.ReadServiceRecord{Since: long, Previous: third.StoredAt})
	testwait.Until(t, "the replica to show from when the record counts", func() (float64, bool) {
		letPass(t, recordEvery, next)
		since := next.metric(t, "envoy_catchup_own_record_since_timestamp_seconds")
		return since, math.Abs(since-float64(long.Unix())) <= 1
	})
}

func TestTheRecordCountsAnewAfterABreak(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	long := time.Now().Add(-time.Hour)
	late := h.putRecord(t, native.ReadServiceRecord{Since: long, Previous: time.Now().Add(-10 * time.Minute)})
	require.True(t, late.Since.Equal(late.StoredAt), "the record was written after a break: %+v", late)
	startAttending(t, h.url)
	next := h.awaitRecord(t, "the replica's record", after(late))
	require.True(t, next.Since.Equal(late.StoredAt), "%+v rests on %+v", next, late)
}

func (r *replica) requireWaitedOnlyAtItsStart(t *testing.T) {
	t.Helper()
	waited := r.logs.Lines("does not write its own record")
	require.Equal(t, 1, strings.Count(waited, "\n"), "%s", waited)
	require.Contains(t, waited, "the replica has not been subscribed to the heartbeats")
}

func TestTwoReplicasKeepOneRecord(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	replicas := []*replica{startAttending(t, h.url), startAttending(t, h.url)}
	first := h.awaitRecord(t, "the first record", after(presence.ServiceRecord{}))
	last := first
	for range 4 {
		tryAgain(t, recordEvery, replicas...)
		last = h.awaitRecord(t, "a next record", after(last))
		require.True(t, last.Since.Equal(first.Since), "%+v after %+v", last, first)
	}
	for _, r := range replicas {
		r.requireWaitedOnlyAtItsStart(t)
	}
}

func kick(t *testing.T, url string, servers []*testnats.Server, user string) {
	t.Helper()
	found := connectionsOf(t, servers, user)
	require.NotEmpty(t, found, "no connection of %s", user)
	kickOnly(t, url, found...)
}

type connection struct {
	server string
	cid    uint64
}

func kickOnly(t *testing.T, url string, connections ...connection) {
	t.Helper()
	system := connectAs(t, url, natsgo.UserInfo("system", "system"))
	for _, conn := range connections {
		_, err := system.RequestWithContext(testnats.Context(t), "$SYS.REQ.SERVER."+conn.server+".KICK", fmt.Appendf(nil, `{"cid":%d}`, conn.cid))
		require.NoError(t, err)
	}
}

func connectionsOf(t *testing.T, servers []*testnats.Server, user string) (found []connection) {
	t.Helper()
	for _, server := range servers {
		connz, err := server.Connz()
		require.NoError(t, err)
		for _, conn := range connz.Conns {
			if strings.HasPrefix(conn.Name, "envoy-"+user) {
				found = append(found, connection{connz.ID, conn.Cid})
			}
		}
	}
	return found
}

func TestAReplicaThatTakesNoHeartbeatsWritesNoRecord(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	r := startAttending(t, h.url)
	first := h.awaitRecord(t, "the first record", after(presence.ServiceRecord{}))

	require.NoError(t, os.WriteFile(r.token, []byte("a-token-that-the-hub-refuses"), 0o600))
	kick(t, h.url, h.store.Servers, natsgrant.KindCatchupAnswer)
	r.awaitReady(t, http.StatusServiceUnavailable)
	tryAgain(t, recordEvery, r)
	r.awaitLine(t, "the replica to say that it writes no record", "does not write its own record", "the answering login has no connection to NATS")
	r.awaitLastTry(t, "held_back")
	for range 3 {
		tryAgain(t, recordAgain, r)
	}
	require.Equal(t, first, h.record(t), "a replica that takes no heartbeats wrote the record")
	require.InDelta(t, first.StoredAt.Unix(), r.metric(t, "envoy_catchup_own_record_timestamp_seconds"), 5)

	r.comeBack(t)
	r.awaitReady(t, http.StatusOK)
	r.requireNoRecordUntilItAttendedAgain(t, h.record, "took no heartbeats")
	next := h.awaitRecord(t, "the record after the connection is back", after(first))
	require.True(t, next.Since.Equal(first.Since))
	r.awaitLastTry(t, "written")
}

func TestAReplicaThatWritesSecondSaysSoAndWritesAgain(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	proxy := testnats.StartProxy(t, h.store.Servers[0].URL())
	r := startAttending(t, proxy.URL())
	first := h.awaitRecord(t, "the first record", after(presence.ServiceRecord{}))
	withheld := proxy.Withhold("$KV."+native.PresenceBucket+"."+native.ReadServiceKey, "")
	r.advance(t, recordEvery)
	testwait.Receive(t, "the proxy to hold the replica's write", withheld.Held())
	other := h.putRecord(t, native.ReadServiceRecord{Since: first.Since, Previous: first.StoredAt})
	withheld.Release()
	r.awaitLastTry(t, "other_faster")
	require.Equal(t, other, h.record(t))
	tryAgain(t, recordAgain, r)
	h.awaitRecord(t, "the replica's record after the other's", after(other))
	r.awaitLastTry(t, "written")
	r.requireWaitedOnlyAtItsStart(t)
}

func TestAReplicaWhoseWriteFailedWritesNoRecordForHalfAMinute(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	proxy := testnats.StartProxy(t, h.store.Servers[0].URL())
	r := startSharing(t, proxy.URL())
	first := h.record(t)
	session := h.signIn(t, sessionA)
	withheld := proxy.WithholdPublishAck(presenceStream, first.Revision+1)
	answered := session.begin(t, "a1")
	testwait.Receive(t, "the proxy to hold the store's confirmation", withheld.Held())
	r.advance(t, storeTimeout)
	unconfirmed := testwait.Receive(t, "the answer to a write that is not confirmed", answered)
	require.NoError(t, unconfirmed.err)
	requireUnavailable(t, unconfirmed.answer)
	withheld.Release()
	h.store.AwaitReplicated(t, presenceStream)
	require.Equal(t, []string{"a1"}, h.instances(t, sessionA), "a write that was not confirmed is stored all the same")

	r.advance(t, recordEvery-storeTimeout)
	r.awaitLine(t, "the replica to say why it writes no record", "does not write its own record", "a presence was not confirmed as written in the last 30s")
	require.Equal(t, first, h.record(t))
	require.Equal(t, native.HeartbeatPresenceStands, session.beat(t, "a2").Presence)
	tryAgain(t, storeTimeout+failureWindow-recordEvery, r)
	next := h.awaitRecord(t, "the record once half a minute has passed", after(first))
	require.True(t, next.Since.Equal(first.Since))
}

func TestNoRecordWaitsInAClientForAConnection(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	proxy := testnats.StartProxy(t, h.store.Servers[0].URL())
	r := startAttending(t, proxy.URL())
	first := h.awaitRecord(t, "the first record", after(presence.ServiceRecord{}))
	proxy.Cut()
	r.awaitLine(t, "the storage login to lose its connection", "envoy nats disconnected", "envoy-"+natsgrant.KindCatchupStore)
	ctx, cancel := context.WithTimeout(testnats.Context(t), storeTimeout)
	defer cancel()
	err := r.service.WriteRecordOn(ctx, first)
	proxy.Restore()
	require.ErrorIs(t, err, natsgo.ErrReconnectBufExceeded, "a write with no connection has to fail at once, and not to wait for one")
	r.awaitReady(t, http.StatusOK)
	session := h.signIn(t, sessionA)
	require.Equal(t, native.HeartbeatPresenceStands, session.beat(t, "a1").Presence)
	require.Equal(t, first, h.record(t), "the write went out once the connection was back")
}

func TestAReplicaThatDropsHeartbeatsCountsThemAndWritesNoRecord(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	r := startAttending(t, h.url)
	first := h.awaitRecord(t, "the first record", after(presence.ServiceRecord{}))
	release := r.service.HoldRequests()
	require.NoError(t, r.service.LimitPending(1))
	for range 4 {
		require.NoError(t, h.admin.Publish(heartbeatSubject(t, sessionA), fmt.Appendf(nil, `{"request_id":%q,"end":"a1"}`, newRequestID())))
	}
	testwait.Until(t, "the NATS client to drop heartbeats", func() (int, bool) {
		dropped := r.service.Dropped()
		return dropped, dropped > 0
	})
	tryAgain(t, recordEvery, r)
	r.awaitLastTry(t, "held_back")
	require.Positive(t, r.metric(t, "envoy_catchup_heartbeats_dropped_total"))
	r.awaitLine(t, "the replica to say why it writes no record", "does not write its own record", "the replica dropped heartbeats")
	require.NoError(t, r.service.LimitPending(8))
	release()
	require.Equal(t, native.HeartbeatPresenceStands, h.signIn(t, sessionA).beat(t, "a2").Presence)
	require.True(t, h.record(t).Since.Equal(first.Since))
}

func startReplicaThatNeedsHeartbeats(t *testing.T, url string, c *clocktest.Fake, needs bool) *replica {
	t.Helper()
	r := runReplicaSet(t, c, catchup.Values{NATSURLs: strings.Split(url, ","), TokenFile: tokenFile(t, serviceToken), RecordNeedsHeartbeats: needs})
	r.awaitReady(t, http.StatusOK)
	r.awaitAtRest(t)
	return r
}

func (r *replica) requireHeardNobody(t *testing.T) {
	t.Helper()
	last, _ := r.lastTry(t)
	require.Equal(t, "held_back", last)
	require.Contains(t, r.logs.Lines("does not write its own record"), "the replica has stored no presence in the last 55s")
}

func TestARecordThatNeedsHeartbeatsRestsOnAPresenceStoredInTheLast55Seconds(t *testing.T) {
	t.Parallel()
	const s, ms = time.Second, time.Millisecond
	const never, firstTry, looksAt = 0 * s, attendsAfter, attendsAfter + recordEvery
	const sleeps = 60 * s
	type event int64
	const (
		stored event = iota
		storedAcrossASleep
		slept
		ended
		refused
		endsLast
	)
	type happens struct {
		at time.Duration
		is event
	}
	for name, row := range map[string]struct {
		events  []happens
		written time.Duration
	}{
		"none since the start":                           {nil, never},
		"one 54 s ago":                                   {[]happens{{2 * s, stored}}, looksAt},
		"one 55 s ago":                                   {[]happens{{s, stored}}, looksAt},
		"one 55001 ms ago":                               {[]happens{{s - ms, stored}}, firstTry},
		"one 56 s ago":                                   {[]happens{{0, stored}}, firstTry},
		"one 56 s ago and an end 26 s ago":               {[]happens{{0, stored}, {30 * s, ended}}, firstTry},
		"one 56 s ago and a refused write 46 s ago":      {[]happens{{0, stored}, {10 * s, refused}}, firstTry},
		"none but an end 26 s ago":                       {[]happens{{30 * s, ended}}, never},
		"none but a refused write 46 s ago":              {[]happens{{10 * s, refused}}, never},
		"one 51 s ago and then 60 s asleep":              {[]happens{{5 * s, stored}, {5 * s, slept}}, never},
		"one 51 s ago with 60 s asleep until its answer": {[]happens{{5 * s, storedAcrossASleep}}, never},
		"one 54 s ago and one 56 s ago that ends last":   {[]happens{{0, endsLast}, {2 * s, stored}}, looksAt},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := startTimedStore(t)
			store.clock = clocktest.New(time.Now())
			began := store.clock.Now()
			r := startReplicaThatNeedsHeartbeats(t, store.url, store.clock, true)
			var happening atomic.Int64
			held := make(chan *natsgo.Msg, 1)
			_, err := store.admin.Subscribe("$KV."+native.PresenceBucket+".*.*", func(write *natsgo.Msg) {
				answer := fmt.Appendf(nil, `{"stream":%q,"seq":1}`, presenceStream)
				switch event(happening.Load()) {
				case storedAcrossASleep:
					r.waits.sleep(t, sleeps)
				case refused:
					answer = []byte(`{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`)
				case endsLast:
					held <- write
					return
				}
				_ = write.Respond(answer)
			})
			require.NoError(t, err)
			require.NoError(t, store.admin.FlushWithContext(testnats.Context(t)))
			session := signIn(t, store.url, sessionA)
			passUntil := func(at time.Duration) {
				r.advance(t, at-store.clock.Now().Sub(began))
				r.awaitAtRest(t)
			}
			lastWritten := func() time.Duration {
				record := store.record(t)
				if record.Revision == 0 {
					return never
				}
				return record.StoredAt.Sub(began)
			}
			var unconfirmed []*natsgo.Msg
			var unanswered []<-chan asked
			for _, event := range row.events {
				passUntil(event.at)
				happening.Store(int64(event.is))
				switch event.is {
				case stored, storedAcrossASleep:
					require.Equal(t, native.HeartbeatPresenceStands, session.beat(t, "a1").Presence)
				case slept:
					r.waits.sleep(t, sleeps)
				case ended:
					require.Equal(t, native.HeartbeatPresenceEnded, session.ask(t, native.HeartbeatRequest{End: "a1"}).Presence)
				case refused:
					_, _, err := session.postBeat(t, "a1")
					require.NoError(t, err)
					r.awaitOutcomes(t, "unavailable", 1)
				case endsLast:
					unanswered = append(unanswered, session.begin(t, "a2"))
					unconfirmed = append(unconfirmed, testwait.Receive(t, "the write that ends last", held))
				}
			}
			for _, write := range unconfirmed {
				confirm(t, write)
			}
			requireAllStand(t, unanswered)
			happening.Store(int64(stored))
			passUntil(firstTry)
			passUntil(looksAt)
			require.Equal(t, row.written, lastWritten(), "how long after its start the replica last wrote the record, and 0s for never")
			if row.written == looksAt {
				return
			}
			r.requireHeardNobody(t)

			require.Equal(t, native.HeartbeatPresenceStands, session.beat(t, "a1").Presence)
			passUntil(looksAt + recordAgain)
			require.Equal(t, looksAt+recordAgain, lastWritten(), "when the replica writes the record after a heartbeat that came at %s", looksAt)
		})
	}
}

func TestTheReplicaThatHearsSessionsKeepsTheRecordWhileTheOtherHoldsBack(t *testing.T) {
	t.Parallel()
	s := startTimedStore(t)
	s.takePresences(t)
	replicas := []*replica{
		startReplicaThatNeedsHeartbeats(t, s.url, clocktest.New(s.clock.Now()), true),
		startReplicaThatNeedsHeartbeats(t, s.url, clocktest.New(s.clock.Now()), true),
	}
	session := signIn(t, s.url, sessionA)
	tryAgain(t, attendsAfter, replicas...)
	require.Equal(t, native.HeartbeatPresenceStands, session.beat(t, "a1").Presence)
	for _, r := range replicas {
		r.awaitOutcomes(t, "stands", 1)
		r.share(t)
	}
	require.Equal(t, native.HeartbeatPresenceStands, session.beat(t, "a1").Presence)
	hears, other := replicas[0], replicas[1]
	testwait.Until(t, "one of the replicas to count the heartbeat that they share", func() (float64, bool) {
		if other.outcomes(t, "stands") == 2 {
			hears, other = other, hears
		}
		counted := hears.outcomes(t, "stands")
		return counted, counted == 2
	})
	for range 3 {
		last := s.record(t)
		tryAgain(t, recordEvery, replicas...)
		require.Greater(t, s.record(t).Revision, last.Revision, "no replica wrote the record")
	}
	last, _ := hears.lastTry(t)
	require.Equal(t, "written", last)
	other.requireHeardNobody(t)
}

func (h *hub) letSessionsPublish(t *testing.T, subject func(sessionID) string) {
	t.Helper()
	users := hubUsers(t, natsgrant.CatchupAnswer())
	for _, sid := range []sessionID{sessionA, sessionB} {
		users = strings.ReplaceAll(users, heartbeatSubject(t, sid), subject(sid))
	}
	for i := range h.store.Servers {
		require.NoError(t, h.store.ReloadMember(t, i, users))
	}
}

func TestNoRecordIsWrittenWhileNoHeartbeatMayBePublished(t *testing.T) {
	t.Parallel()
	for setting, needs := range map[string]bool{"on": true, "off": false} {
		t.Run(setting, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			r := startReplicaThatNeedsHeartbeats(t, h.url, clocktest.New(time.Now()), needs)
			session := h.signIn(t, sessionA)
			require.Equal(t, native.HeartbeatPresenceStands, session.beat(t, "a1").Presence)
			tryAgain(t, attendsAfter, r)
			first := h.awaitRecord(t, "the first record", after(presence.ServiceRecord{}))
			attends := r.service.AttendsSince()

			refused := make(chan error, 8)
			session.conn.SetErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { refused <- err })
			h.letSessionsPublish(t, func(sessionID) string { return "nowhere" })
			_, _, err := session.postBeat(t, "a1")
			require.NoError(t, err)
			require.ErrorContains(t, testwait.Receive(t, "the server to refuse the heartbeat", refused), `Permissions Violation for Publish to "`+heartbeatSubject(t, sessionA)+`"`)

			last := first
			for range 8 {
				tryAgain(t, recordEvery, r)
				if needs {
					require.Equal(t, first, h.record(t), "a replica that hears no session wrote the record")
					r.requireHeardNobody(t)
					continue
				}
				record := h.record(t)
				require.Greater(t, record.Revision, last.Revision, "a replica that needs no heartbeats wrote no record")
				last = record
			}
			require.Equal(t, attends, r.service.AttendsSince(), "the replica lost its subscription, so this shows nothing about lost heartbeats")
			require.True(t, r.service.Attending())

			h.letSessionsPublish(t, func(sid sessionID) string { return heartbeatSubject(t, sid) })
			require.Equal(t, native.HeartbeatPresenceStands, session.beat(t, "a1").Presence)
			tryAgain(t, recordEvery, r)
			require.Greater(t, h.record(t).Revision, last.Revision, "no record was written once a heartbeat got through again")
		})
	}
}
