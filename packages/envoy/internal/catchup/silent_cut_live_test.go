//go:build natslive

package catchup_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	deadUntilNoticed = 12 * time.Second
	deadHeldByTheHub = 80 * time.Second
)

type deafDoor struct {
	*door
	shut   atomic.Bool
	barred atomic.Pointer[string]

	mu    sync.Mutex
	lines []*line
}

type line struct {
	client, server net.Conn
	user           atomic.Pointer[string]
	dead           atomic.Bool
	heldUntil      time.Time
}

type lineEnd struct {
	net.Conn
	of   *line
	door *deafDoor
}

func (e lineEnd) Write(p []byte) (int, error) {
	if _, named, found := strings.Cut(string(p), `"user":"`); found {
		user, _, _ := strings.Cut(named, `"`)
		e.of.user.Store(&user)
		if barred := e.door.barred.Load(); barred != nil && *barred == user {
			return 0, errors.New("the door bars " + user)
		}
	}
	if e.of.dead.Load() {
		return len(p), nil
	}
	return e.Conn.Write(p)
}

func openDeafDoor(t *testing.T, url string) *deafDoor {
	t.Helper()
	d := &deafDoor{door: openDoor(t, url)}
	d.answerWith(d.join)
	return d
}

func (d *deafDoor) leadTo(url string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.server = strings.TrimPrefix(url, "nats://")
}

func (d *deafDoor) join(client net.Conn) {
	d.mu.Lock()
	leadsTo := d.server
	d.mu.Unlock()
	server, err := net.Dial("tcp", leadsTo)
	if err != nil || d.shut.Load() {
		client.Close()
		return
	}
	d.keep(server)
	l := &line{client: client, server: server}
	d.mu.Lock()
	d.lines = append(d.lines, l)
	d.mu.Unlock()
	go func() {
		defer client.Close()
		_, _ = io.Copy(lineEnd{client, l, d}, server)
	}()
	_, _ = io.Copy(lineEnd{server, l, d}, client)
	if l.dead.Load() {
		return
	}
	server.Close()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lines = slices.DeleteFunc(d.lines, func(ended *line) bool { return ended == l })
}

func (d *deafDoor) bars(user string) (letsIn func()) {
	d.barred.Store(&user)
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, l := range d.living(user) {
		l.client.Close()
	}
	return func() { d.barred.Store(nil) }
}

func (d *deafDoor) die(user string, now time.Time) {
	d.shut.Store(true)
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, l := range d.living(user) {
		l.die(now)
	}
}

func (d *deafDoor) newestDies(user string, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	living := d.living(user)
	living[len(living)-1].die(now)
}

func (d *deafDoor) oldestDies(user string, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.living(user)[0].die(now)
}

func (d *deafDoor) living(user string) (living []*line) {
	for _, l := range d.lines {
		if of := l.user.Load(); of != nil && *of == user && !l.dead.Load() {
			living = append(living, l)
		}
	}
	return living
}

func (l *line) die(now time.Time) {
	l.heldUntil = now.Add(deadHeldByTheHub)
	l.dead.Store(true)
}

func (d *deafDoor) notice() {
	d.shut.Store(false)
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, l := range d.lines {
		if l.dead.Load() {
			l.client.Close()
		}
	}
}

func (d *deafDoor) giveUpTheDead(now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lines = slices.DeleteFunc(d.lines, func(l *line) bool {
		held := !l.dead.Load() || now.Before(l.heldUntil)
		if !held {
			l.server.Close()
		}
		return !held
	})
}

type presences struct {
	mu       sync.Mutex
	storedAt map[string]time.Time
	writes   int
}

type keptPresences struct {
	mu       sync.Mutex
	messages map[string]natsgo.RawStreamMsg
	revision uint64
}

func (s *timedStore) keepPresences(t *testing.T) *keptPresences {
	t.Helper()
	k := &keptPresences{messages: map[string]natsgo.RawStreamMsg{}}
	_, err := s.admin.Subscribe(valueRead+presenceStream, func(get *natsgo.Msg) { _ = get.Respond(k.read(get.Data)) })
	require.NoError(t, err)
	return k
}

func (k *keptPresences) store(write *natsgo.Msg) (answer []byte) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.revision++
	if len(write.Data) > 0 {
		k.messages[write.Subject] = natsgo.RawStreamMsg{Subject: write.Subject, Sequence: k.revision, Data: write.Data, Time: time.Now()}
	} else {
		delete(k.messages, write.Subject)
	}
	return fmt.Appendf(nil, `{"stream":%q,"seq":%d}`, presenceStream, k.revision)
}

func (k *keptPresences) read(request []byte) (answer []byte) {
	var get struct {
		Subject string `json:"last_by_subj"`
	}
	if err := json.Unmarshal(request, &get); err != nil {
		return fmt.Appendf(nil, `{"error":{"code":400,"err_code":10025,"description":%q}}`, err.Error())
	}
	k.mu.Lock()
	message, stands := k.messages[get.Subject]
	k.mu.Unlock()
	if !stands {
		return []byte(`{"error":{"code":404,"err_code":10037,"description":"no message found"}}`)
	}
	return fmt.Appendf(nil, `{"message":{"subject":%q,"seq":%d,"data":%q,"time":%q}}`,
		message.Subject, message.Sequence, base64.StdEncoding.EncodeToString(message.Data), message.Time.Format(time.RFC3339Nano))
}

func (s *timedStore) takePresences(t *testing.T) *presences {
	t.Helper()
	p, kept := &presences{storedAt: map[string]time.Time{}}, s.keepPresences(t)
	_, err := s.admin.Subscribe("$KV."+native.PresenceBucket+".*.*", func(write *natsgo.Msg) {
		session := strings.Split(write.Subject, ".")[2]
		p.mu.Lock()
		p.writes++
		if len(write.Data) > 0 {
			p.storedAt[session] = s.clock.Now()
		} else {
			delete(p.storedAt, session)
		}
		p.mu.Unlock()
		_ = write.Respond(kept.store(write))
	})
	require.NoError(t, err)
	require.NoError(t, s.admin.FlushWithContext(testnats.Context(t)))
	return p
}

func (p *presences) last(session string) (at time.Time, stored bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	at, stored = p.storedAt[session]
	return at, stored
}

func (p *presences) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.writes
}

type sickReplica struct {
	*replica
	door    *deafDoor
	life    time.Duration
	changes time.Time
	dead    bool
	losses  int
}

func (r *sickReplica) live(t *testing.T, now time.Time) {
	t.Helper()
	if r.door == nil {
		return
	}
	r.door.giveUpTheDead(now)
	switch {
	case now.Before(r.changes):
	case r.dead:
		r.returns(t, now)
	default:
		r.door.die(natsgrant.KindCatchupAnswer, now)
		r.dead, r.changes = true, now.Add(deadUntilNoticed)
		r.losses++
	}
}

func (r *sickReplica) returns(t *testing.T, now time.Time) {
	t.Helper()
	r.door.notice()
	r.awaitBack(t)
	r.dead, r.changes = false, now.Add(r.life)
}

func (s *timedStore) hasAnOldRecord(t *testing.T) (began time.Time) {
	t.Helper()
	began = s.clock.Now()
	value, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: began.Add(-time.Hour), Previous: began.Add(-recordEvery)})
	require.NoError(t, err)
	require.NoError(t, s.admin.Publish("$KV."+native.PresenceBucket+"."+native.ReadServiceKey, value))
	s.requireWritten(t, began)
	return began
}

func (r *replica) endsEachWave(t *testing.T) {
	waves := r.waits.holdWaves()
	go func() {
		for {
			select {
			case end := <-waves:
				end()
			case <-t.Context().Done():
				return
			}
		}
	}()
}

func (r *replica) awaitSettled(t *testing.T) {
	t.Helper()
	require.NoError(t, r.service.AnsweringLogin().FlushWithContext(testnats.Context(t)))
	testwait.Until(t, "the replica to answer what it took", func() (bool, bool) { return r.service.Settled(), r.service.Settled() })
}

type simulated struct {
	id, subject string
	body        []byte
	due         time.Time
	pause       time.Duration
}

func simulate(t *testing.T, p *presences, sessions int, now time.Time, random *rand.Rand) (all []*simulated) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range sessions {
		sid := sessionID(fmt.Sprintf("ses_%d", i))
		record := presenceOf(sid, "a1")
		body, err := native.EncodeHeartbeatRequest(native.HeartbeatRequest{RequestID: newRequestID(), Presence: &record})
		require.NoError(t, err)
		stored := now.Add(-time.Duration(random.Int64N(int64(contracts.SessionHeartbeat))))
		p.storedAt[string(sid)] = stored
		all = append(all, &simulated{id: string(sid), subject: heartbeatSubject(t, sid), body: body, due: stored.Add(contracts.SessionHeartbeat), pause: time.Second})
	}
	return all
}

func (s *simulated) hears(answered bool, now time.Time, random *rand.Rand) {
	if answered {
		s.due, s.pause = now.Add(contracts.SessionHeartbeat), time.Second
		return
	}
	s.due = now.Add(native.HeartbeatAnswerWaitMs*time.Millisecond + time.Duration(random.Int64N(int64(s.pause))))
	s.pause = min(2*s.pause, native.HeartbeatPauseMaxMs*time.Millisecond)
}

type life struct{ lasts, after time.Duration }

func TestNoSessionLooksGoneWhereConnectionsDieUnheard(t *testing.T) {
	t.Parallel()
	healthy := life{}
	each := func(seconds ...time.Duration) (lives []life) {
		for i := 0; i < len(seconds); i += 2 {
			lives = append(lives, life{seconds[i] * time.Second, seconds[i+1] * time.Second})
		}
		return lives
	}
	for name, row := range map[string]struct {
		lives       []life
		lasts       time.Duration
		seldomThere bool
	}{
		"one that lives 3 s":                                    {each(3, 0), 420 * time.Second, true},
		"one that lives 12 s":                                   {each(12, 0), 420 * time.Second, true},
		"one that lives 50 s":                                   {each(50, 0), 600 * time.Second, false},
		"one that lives 3 s, one healthy":                       {append(each(3, 0), healthy), 420 * time.Second, false},
		"one that lives 12 s, one healthy":                      {append(each(12, 0), healthy), 500 * time.Second, false},
		"one that lives 50 s, one healthy":                      {append(each(50, 0), healthy), 600 * time.Second, false},
		"one that lives 3 s after 98 healthy ones, one healthy": {append(each(3, 95), healthy), 520 * time.Second, false},
		"two that live 3 s":                                     {each(3, 0, 3, 7), 420 * time.Second, true},
		"two that live 12 s":                                    {each(12, 0, 12, 10), 420 * time.Second, true},
		"two that live 50 s":                                    {each(50, 0, 50, 31), 600 * time.Second, false},
		"two that live 147 s":                                   {each(147, 0, 147, 80), 700 * time.Second, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			neverRenewed := tokenThatEnds(time.Now().Add(natsgrant.MailLoginLife - time.Minute))
			s := startTimedStoreFor(t, neverRenewed)
			stored := s.takePresences(t)
			began := s.hasAnOldRecord(t)

			var replicas []*sickReplica
			for _, l := range row.lives {
				r, url := &sickReplica{life: l.lasts, changes: began.Add(l.after + l.lasts)}, s.url
				if l != healthy {
					r.door = openDeafDoor(t, s.url)
					url = r.door.url
				}
				r.replica = runReplicaWith(t, url, s.clock, neverRenewed)
				r.waits.limitBy(clock.Real())
				r.endsEachWave(t)
				r.awaitReady(t, http.StatusOK)
				r.awaitNextNote(t)
				replicas = append(replicas, r)
			}

			random := rand.New(rand.NewPCG(1, 2))
			sessions := simulate(t, stored, 1000, began, random)
			gone, tries, missed, silent, oldest := map[string]bool{}, 0, 0, 0, time.Duration(0)
			for now := began; now.Sub(began) < row.lasts; now = s.clock.Now() {
				for _, r := range replicas {
					r.live(t, now)
				}
				there := slices.DeleteFunc(slices.Clone(replicas), func(r *sickReplica) bool { return r.dead })
				due := slices.DeleteFunc(slices.Clone(sessions), func(session *simulated) bool { return now.Before(session.due) })
				for _, session := range due {
					require.NoError(t, s.admin.Publish(session.subject, session.body))
				}
				require.NoError(t, s.admin.FlushWithContext(testnats.Context(t)))
				for _, r := range there {
					r.awaitSettled(t)
				}
				for _, session := range due {
					at, _ := stored.last(session.id)
					session.hears(at.Equal(now), now, random)
					tries++
					if len(there) > 0 && !at.Equal(now) {
						missed++
					}
				}
				known := s.record(t).AbsenceKnown(now)
				if !known {
					silent++
				}
				for _, session := range sessions {
					at, _ := stored.last(session.id)
					oldest = max(oldest, now.Sub(at))
					if known && now.Sub(at) > contracts.SessionLiveWindow {
						gone[session.id] = true
					}
				}
				s.clock.Advance(time.Second)
				for _, r := range replicas {
					r.awaitNextNote(t)
				}
			}
			losses := 0
			for _, r := range replicas {
				losses += r.losses
				if r.dead {
					r.returns(t, s.clock.Now())
				}
			}
			t.Logf("%d of %d sessions looked gone; the oldest presence was %s; absence said nothing for %d of %.0f s; %d of %d heartbeats missed a replica that was there; %d losses",
				len(gone), len(sessions), oldest, silent, row.lasts.Seconds(), missed, tries, losses)
			assert.Empty(t, gone, "sessions at work look gone")
			if row.seldomThere {
				assert.True(t, s.record(t).StoredAt.Equal(began), "the service's record says that sessions are gone although hardly a replica is there: %+v", s.record(t))
			} else {
				assert.Less(t, oldest, contracts.SessionLiveWindow, "a session at work found nobody for so long")
			}
			if row.lives[0].after+row.lives[0].lasts < catchup.ApartFor {
				assert.Zero(t, missed, "heartbeats went to connections that had died")
			}
		})
	}
}
