//go:build natslive

package catchup_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

const (
	attendsAfter = 41 * time.Second
	noteEvery    = 5 * time.Second
)

type timedStore struct {
	server *testnats.Server
	url    string
	admin  *natsgo.Conn
	clock  *clocktest.Fake

	mu       sync.Mutex
	value    []byte
	storedAt time.Time
	revision uint64
	reads    int
	away     bool
}

func startTimedStore(t *testing.T) *timedStore {
	t.Helper()
	return startTimedStoreFor(t, serviceToken)
}

func startTimedStoreFor(t *testing.T, token string) *timedStore {
	t.Helper()
	server, url := testnats.StartConfig(t, timedStoreUsers(t, token), nil, true)
	s := &timedStore{server: server, url: url, admin: connectAs(t, url, comesBack), clock: clocktest.New(time.Now().Truncate(time.Second))}
	record := "$KV." + native.PresenceBucket + "." + native.ReadServiceKey
	_, err := s.admin.Subscribe("$JS.API.DIRECT.GET."+presenceStream+"."+record, func(get *natsgo.Msg) { _ = get.RespondMsg(s.last(record)) })
	require.NoError(t, err)
	_, err = s.admin.Subscribe(record, func(write *natsgo.Msg) { _ = write.Respond(s.store(write)) })
	require.NoError(t, err)
	require.NoError(t, s.admin.FlushWithContext(testnats.Context(t)))
	return s
}

func timedStoreUsers(t *testing.T, token string) string {
	t.Helper()
	return strings.ReplaceAll(hubUsers(t, natsgrant.CatchupAnswer()), serviceToken, token)
}

func comesBack(options *natsgo.Options) error {
	options.AllowReconnect, options.MaxReconnect, options.ReconnectWait, options.ReconnectBufSize = true, -1, 10*time.Millisecond, -1
	return nil
}

func (s *timedStore) last(subject string) *natsgo.Msg {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.away {
		return &natsgo.Msg{Header: natsgo.Header{"Status": {"503"}, "Description": {"Unavailable"}}}
	}
	if s.revision == 0 {
		return &natsgo.Msg{Header: natsgo.Header{"Status": {"404"}, "Description": {"Message Not Found"}}}
	}
	return &natsgo.Msg{Data: s.value, Header: natsgo.Header{
		natsgo.JSStream: {presenceStream}, natsgo.JSSubject: {subject},
		natsgo.JSSequence: {fmt.Sprint(s.revision)}, natsgo.JSTimeStamp: {s.storedAt.Format(time.RFC3339Nano)},
	}}
}

func (s *timedStore) store(write *natsgo.Msg) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if expected, err := strconv.ParseUint(write.Header.Get(natsgo.ExpectedLastSubjSeqHdr), 10, 64); err == nil && expected != s.revision {
		return fmt.Appendf(nil, `{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: %d"}}`, s.revision)
	}
	s.value, s.storedAt, s.revision = write.Data, s.clock.Now(), s.revision+1
	return fmt.Appendf(nil, `{"stream":%q,"seq":%d}`, presenceStream, s.revision)
}

func (s *timedStore) goAway() (reads func() int) {
	count := func() int {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.reads
	}
	before := count()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.away = true
	return func() int { return count() - before }
}

func (s *timedStore) comeBack() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.away = false
}

func (s *timedStore) record(t *testing.T) presence.ServiceRecord {
	t.Helper()
	record, err := presence.LastServiceRecord(testnats.Context(t), s.admin, native.ReadServiceKey)
	require.NoError(t, err)
	return record
}

func (s *timedStore) requireWritten(t *testing.T, at time.Time) {
	t.Helper()
	record := testwait.Until(t, "the record that is due at "+at.Format(time.TimeOnly), func() (presence.ServiceRecord, bool) {
		record := s.record(t)
		return record, record.StoredAt.Equal(at)
	})
	require.True(t, at.Equal(record.StoredAt))
}

func TestAServiceThatCrashesAgainAndAgainMakesNoSessionLookGone(t *testing.T) {
	t.Parallel()
	s := startTimedStore(t)
	stored := s.clock.Now().Add(-89 * time.Second)
	value, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: stored.Add(-time.Hour), Previous: s.clock.Now().Add(-recordEvery)})
	require.NoError(t, err)
	require.NoError(t, s.admin.Publish("$KV."+native.PresenceBucket+"."+native.ReadServiceKey, value))
	s.requireWritten(t, s.clock.Now())

	for range 2 {
		s.clock.Advance(88 * time.Second)
		crashing := runReplicaOn(t, s.url, s.clock)
		crashing.awaitReady(t, http.StatusOK)
		require.NoError(t, crashing.stop(t))
	}
	s.clock.Advance(36 * time.Second)
	now := s.clock.Now()
	require.Equal(t, 301*time.Second, now.Sub(stored), "the age of the session's last presence")
	require.False(t, s.record(t).AbsenceKnown(now), "a session that found the service away each time looks gone: %+v at %s", s.record(t), now)
}

func (r *replica) leave(t *testing.T, servers []*testnats.Server, url string) {
	t.Helper()
	require.NoError(t, os.WriteFile(r.token, []byte("a-token-that-the-hub-refuses"), 0o600))
	kick(t, url, servers, natsgrant.KindCatchupAnswer)
	r.awaitAttending(t, false)
}

func (r *replica) comeBack(t *testing.T) {
	t.Helper()
	require.NoError(t, os.WriteFile(r.token, []byte(serviceToken), 0o600))
	r.awaitAttending(t, true)
}

func (r *replica) awaitAttending(t *testing.T, want bool) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the replica to know that its subscription stands: %t", want), func() (bool, bool) {
		attending := r.service.Attending()
		return attending, attending == want
	})
}

func TestAReplicaWritesTheRecordOnceItHasAttendedForLongEnough(t *testing.T) {
	t.Parallel()
	s := startTimedStore(t)
	began := s.clock.Now()
	r := runReplicaOn(t, s.url, s.clock)
	r.awaitReady(t, http.StatusOK)
	for range 8 {
		tryAgain(t, recordAgain, r)
		r.awaitLastTry(t, "held_back")
	}
	require.Zero(t, s.record(t).Revision, "a replica that started 40 seconds ago wrote the record")
	r.awaitLine(t, "the replica to say why it writes no record", "does not write its own record", "for 41s without a break")
	tryAgain(t, time.Second, r)
	s.requireWritten(t, began.Add(attendsAfter))
}

func (r *replica) requireNoRecordUntilItAttendedAgain(t *testing.T, stored func(*testing.T) presence.ServiceRecord, why string) (due time.Time) {
	t.Helper()
	last, back := stored(t), r.clock.Now()
	attended := func() time.Time { return r.service.AttendsSince().Add(attendsAfter) }
	for due = attended(); r.clock.Now().Before(due); due = attended() {
		require.Equal(t, last, stored(t), "a replica that %s wrote the record %s later", why, r.clock.Now().Sub(back))
		tryAgain(t, min(recordAgain, due.Sub(r.clock.Now())), r)
	}
	require.False(t, due.Before(back.Add(attendsAfter)), "a replica that %s attends from a time before that", why)
	return due
}

func TestAReplicaWhoseConnectionIsLostAgainAndAgainWritesNoRecordInBetween(t *testing.T) {
	t.Parallel()
	s := startTimedStore(t)
	r := runReplicaOn(t, s.url, s.clock)
	r.awaitReady(t, http.StatusOK)
	tryAgain(t, attendsAfter, r)
	last := s.record(t)
	s.requireWritten(t, s.clock.Now())

	r.advance(t, recordEvery-2*time.Second)
	for _, there := range []time.Duration{time.Second, 2 * time.Second, 3 * time.Second, 4 * time.Second, 5 * time.Second, attendsAfter - time.Millisecond} {
		r.leave(t, []*testnats.Server{s.server}, s.url)
		r.comeBack(t)
		r.awaitAtRest(t)
		r.advance(t, there)
		require.Equal(t, last, s.record(t), "a replica that lost its connection wrote the record %s after it came back", there)
	}
	r.leave(t, []*testnats.Server{s.server}, s.url)
	r.comeBack(t)
	r.awaitAtRest(t)
	s.requireWritten(t, r.requireNoRecordUntilItAttendedAgain(t, s.record, "lost its connection"))
}

func TestAReplicaThatStoodStillWritesTheRecordOnlyAfterItHasAttendedAgain(t *testing.T) {
	t.Parallel()
	s := startTimedStore(t)
	r := runReplicaOn(t, s.url, s.clock)
	r.awaitReady(t, http.StatusOK)
	tryAgain(t, attendsAfter, r)
	s.requireWritten(t, s.clock.Now())

	r.awaitAtRest(t)
	r.step(t, 31*time.Second)
	r.awaitLastTry(t, "held_back")
	r.awaitAtRest(t)
	s.requireWritten(t, r.requireNoRecordUntilItAttendedAgain(t, s.record, "stood still for 31 seconds"))
}

func TestAReplicaAttendsWhileTheStoreIsAway(t *testing.T) {
	t.Parallel()
	s := startTimedStore(t)
	r := runReplicaOn(t, s.url, s.clock)
	r.awaitReady(t, http.StatusOK)
	tryAgain(t, attendsAfter, r)
	s.requireWritten(t, s.clock.Now())

	s.goAway()
	tryAgain(t, recordEvery, r)
	for range 6 {
		tryAgain(t, recordAgain, r)
		r.awaitLastTry(t, "failed")
	}
	s.comeBack()
	tryAgain(t, recordAgain, r)
	s.requireWritten(t, s.clock.Now())
}

func TestAFailedTryIsRepeatedOnlyAfterItsWait(t *testing.T) {
	t.Parallel()
	s := startTimedStore(t)
	r := runReplicaOn(t, s.url, s.clock)
	r.awaitReady(t, http.StatusOK)
	tryAgain(t, attendsAfter, r)
	s.requireWritten(t, s.clock.Now())

	reads := s.goAway()
	tryAgain(t, recordEvery, r)
	for range 4 {
		tryAgain(t, recordAgain, r)
		r.awaitLastTry(t, "failed")
	}
	require.Equal(t, 5, reads(), "the tries to write the record in 20 seconds after one that failed")
}

func TestAServerThatStandsStillForAMomentKeepsTheConnection(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	proxy := testnats.StartProxy(t, h.store.Servers[0].URL())
	r := startAttending(t, proxy.URL())
	first := h.awaitRecord(t, "the first record", after(presence.ServiceRecord{}))
	session := h.signIn(t, sessionA)

	const still = 8 * time.Second
	stopped := time.Now()
	proxy.Freeze()
	time.AfterFunc(still, proxy.Restore)
	answered := testwait.Receive(t, "the answer of the heartbeat that was sent while the server stood still", session.begin(t, "a1"))
	require.NoError(t, answered.err)
	require.Equal(t, native.HeartbeatPresenceStands, answered.answer.Presence)
	require.GreaterOrEqual(t, time.Since(stopped), still)
	require.Empty(t, r.logs.Lines("envoy nats disconnected"))

	tryAgain(t, recordEvery, r)
	next := h.awaitRecord(t, "the record that is due after the first", after(first))
	require.True(t, next.Since.Equal(first.Since), "%+v after %+v", next, first)
}

func TestAConnectionThatHangsIsLostWithinThirtySeconds(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	proxy := testnats.StartProxy(t, h.store.Servers[1].URL())
	r := startReplica(t, h.store.Servers[0].URL()+","+proxy.URL())
	tryAgain(t, attendsAfter, r)
	first := h.awaitRecord(t, "the first record", after(presence.ServiceRecord{}))
	kick(t, h.url, h.store.Servers, natsgrant.KindCatchupAnswer)
	r.awaitLine(t, "the answering login to be on the proxy", "envoy nats reconnected", "2 of 2")

	require.NoError(t, os.WriteFile(r.token, []byte("a-token-that-the-hub-refuses"), 0o600))
	hung := time.Now()
	proxy.FreezeServerReplies()
	r.awaitReady(t, http.StatusServiceUnavailable)
	noticed := time.Since(hung)
	t.Logf("the connection hung for %s", noticed.Round(100*time.Millisecond))
	require.Less(t, noticed, 30*time.Second)
	tryAgain(t, recordEvery, r)
	for range 3 {
		r.awaitLastTry(t, "held_back")
		tryAgain(t, recordAgain, r)
	}
	require.Equal(t, first, h.record(t), "a replica whose connection hangs wrote the record")
	proxy.Restore()
	r.comeBack(t)
}

func TestTheRecordCountsOnAcrossTheRestartOfTheServerThatBothReplicasAreOn(t *testing.T) {
	t.Parallel()
	cluster := startHub(t).store
	h := hubOf(t, cluster, testnats.Connect(t, cluster.Servers[1].URL()))
	replicas := []*replica{runReplicaOn(t, h.url, clocktest.New(time.Now())), runReplicaOn(t, h.url, clocktest.New(time.Now()))}
	for _, r := range replicas {
		r.waits.limitBy(clock.Real())
		r.awaitReady(t, http.StatusOK)
	}
	tryAgain(t, attendsAfter, replicas...)
	first := h.awaitRecord(t, "the first record", after(presence.ServiceRecord{}))

	h.store.Servers[0].Stop(t)
	for _, r := range replicas {
		for _, user := range []string{natsgrant.KindCatchupAnswer, natsgrant.KindCatchupStore} {
			r.awaitLine(t, user+" to be on another server", "envoy nats reconnected", "envoy-"+user)
		}
		r.awaitAttending(t, true)
	}
	h.store.Servers[0].Start(t)
	h.store.AwaitReady(t)
	h.store.AwaitBucket(t, native.PresenceBucket)
	var next presence.ServiceRecord
	testwait.Until(t, "the record of a replica that is back", func() (error, bool) {
		ctx, cancel := context.WithTimeout(testnats.Context(t), storeTimeout)
		defer cancel()
		var err error
		if next, err = presence.ReadServiceRecord(ctx, h.js, native.ReadServiceKey); err == nil && next.Revision > first.Revision {
			return nil, true
		}
		letPass(t, recordAgain, replicas...)
		return err, false
	})
	require.True(t, next.Since.Equal(first.Since), "%+v after %+v", next, first)
}
