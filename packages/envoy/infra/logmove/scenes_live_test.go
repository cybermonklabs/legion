//go:build natslive

package logmove

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (s *scene) crossed(m *Move) {
	s.t.Helper()
	pairs, err := m.look(s.t.Context())
	require.NoError(s.t, err)
	require.NoError(s.t, m.cross(s.t.Context(), pairs))
}

func (s *scene) stopPrograms() {
	s.stopWriting()
	s.writers.Wait()
	s.stopReading()
	s.readers.Wait()
}

func (s *scene) storeLate(store, subject string) {
	s.t.Helper()
	held, err := readStream(s.t.Context(), s.oldAt, s.name(store))
	require.NoError(s.t, err)
	began := held.Config.note()
	require.NoError(s.t, unhold(s.t.Context(), s.source, held))
	s.put(subject, "late")
	held, err = readStream(s.t.Context(), s.oldAt, s.name(store))
	require.NoError(s.t, err)
	require.NoError(s.t, hold(s.t.Context(), s.source, held, began))
}

func (s *scene) newest(at Conn, store, subject string) *storedMessage {
	s.t.Helper()
	message, err := readMessage(s.t.Context(), at, s.name(store), settings{"last_by_subj": subject})
	require.NoError(s.t, err)
	return message
}

// A new store took a message, and a way back held that store and died. The old store took as many, or more once it was
// open, so its last number says nothing. No command deletes the message, and each of them says what to do.
func TestAMessageOnANewStoreThatIsHeldStays(t *testing.T) {
	h := startHubs(t)
	for name, row := range map[string]struct {
		then    func(ctx context.Context, m *Move) error
		oldOpen bool
		want    string
		toNew   bool
	}{
		"back":                                 {func(ctx context.Context, m *Move) error { return m.Back(ctx) }, false, "go on with switch", false},
		"switch":                               {func(ctx context.Context, m *Move) error { return m.Switch(ctx) }, false, "", true},
		"back while the old stores are open":   {func(ctx context.Context, m *Move) error { return m.Back(ctx) }, true, "the old stores are open again", false},
		"switch while the old stores are open": {func(ctx context.Context, m *Move) error { return m.Switch(ctx) }, true, "the old stores are open again", false},
		"copy while the old stores are open":   {func(ctx context.Context, m *Move) error { return m.Copy(ctx, "") }, true, "copy --again", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := h.copied(t)
			m := s.move(&life{})
			s.crossed(m)
			s.stopPrograms()
			log := logOf(t, s, m)[0]
			require.NoError(t, unhold(t.Context(), s.target, log.new))
			subject := "log." + s.tag + ".new"
			_, err := s.newAt.Request(subject, []byte("on the new servers alone"), askWait)
			require.NoError(t, err)
			log = logOf(t, s, m)[0]
			require.NoError(t, hold(t.Context(), s.target, log.new, log.tookOver))
			s.storeLate("LOG", "log."+s.tag+".late")
			if row.oldOpen {
				pairs, err := m.look(t.Context())
				require.NoError(t, err)
				for _, p := range pairs {
					require.NoError(t, unhold(t.Context(), s.source, p.old))
				}
				s.put("log."+s.tag+".later", "on the old servers again")
			}
			err = row.then(t.Context(), m)
			if row.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, row.want)
				require.Equal(t, 1, exitCode(strings.Fields(name)[0], err))
			}
			require.Equal(t, row.toNew, s.toNew.Load(), "whether the log's name leads to the new servers")
			require.NotNil(t, s.newest(s.newAt, "LOG", subject), "the message that the new log acknowledged")
			if row.oldOpen {
				require.ErrorContains(t, m.Back(t.Context()), " of "+subject)
				require.NoError(t, m.Copy(t.Context(), log.Stream))
				require.Equal(t, mirror, logOf(t, s, m)[0].at())
			}
		})
	}
}

// A reader that starts at a time has read its last message, and that one and the next have left the log since. So the
// number after its last one lies before the first message that a server lets such a reader start at.
func TestAQuietReaderThatStartsByTimeGoesOver(t *testing.T) {
	s := startHubs(t).scene(t)
	subject, log := "log."+s.tag+".quiet", s.name("LOG")
	require.NoError(t, call(t.Context(), s.oldAt, "CONSUMER.CREATE."+log+".quiet", settings{"stream_name": log, "config": settings{
		"durable_name": "quiet", "deliver_policy": "by_start_time", "opt_start_time": time.Now().UTC().Format(time.RFC3339Nano),
		"ack_policy": "explicit", "filter_subject": subject, "max_deliver": -1, "replay_policy": "instant",
	}}, nil))
	take := func(at Conn) string {
		t.Helper()
		messages, err := at.Fetch(t.Context(), apiPrefix+"CONSUMER.MSG.NEXT."+log+".quiet", []byte(`{"batch":1,"expires":4000000000}`), 1)
		require.NoError(t, err)
		require.Len(t, messages, 1)
		require.NoError(t, messages[0].AckSync())
		return string(messages[0].Data)
	}
	s.put(subject, "read")
	s.put("log."+s.tag+".other", "gone too")
	require.Equal(t, "read", take(s.oldAt))
	store, err := readStream(t.Context(), s.oldAt, log)
	require.NoError(t, err)
	for _, seq := range []uint64{store.State.LastSeq - 1, store.State.LastSeq} {
		require.NoError(t, call(t.Context(), s.oldAt, "STREAM.MSG.DELETE."+log, settings{"seq": seq}, nil))
	}
	s.put(subject, "not read yet")
	s.fill(100)
	m := s.move(&life{})
	require.NoError(t, m.Copy(t.Context(), ""))
	require.NoError(t, m.Switch(t.Context()))
	require.Equal(t, "not read yet", take(s.newAt))
	_, err = s.newAt.Request(subject, []byte("after the switch"), askWait)
	require.NoError(t, err)
	require.Equal(t, "after the switch", take(s.newAt))
	s.requireOnTheNewServers()
}

// The stream of CI events does not go over. So the switch holds no store before the reader of that stream has read
// and acknowledged everything, and goes back where that takes too long.
func TestTheEventsAreReadToTheirEndFirst(t *testing.T) {
	h := startHubs(t)
	for name, reads := range map[string]bool{"somebody reads": true, "nobody reads": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := h.copied(t)
			events, subject := s.name("EVENTS"), "events."+s.tag
			require.NoError(t, createStream(t.Context(), s.oldAt, settings{"name": events, "subjects": []string{subject}, "storage": "file", "num_replicas": 3}))
			t.Cleanup(func() { _ = deleteStream(context.WithoutCancel(t.Context()), s.oldAt, events) })
			require.NoError(t, call(t.Context(), s.oldAt, "CONSUMER.CREATE."+events+".reader", settings{"stream_name": events, "config": settings{"durable_name": "reader", "deliver_policy": "all", "ack_policy": "explicit"}}, nil))
			for range 3 {
				s.put(subject, "an event")
			}
			l := &life{}
			m := s.move(l)
			m.ReadOut = Reading{Stream: events, Reader: "reader"}
			var read atomic.Int64
			var reading sync.WaitGroup
			l.done = func(what string) {
				if what == "listener on=false" && reads {
					reading.Go(func() {
						for range 3 {
							messages, err := s.oldAt.Fetch(t.Context(), apiPrefix+"CONSUMER.MSG.NEXT."+events+".reader", []byte(`{"batch":1,"expires":4000000000}`), 1)
							if !assert.NoError(t, err) || !assert.Len(t, messages, 1) {
								return
							}
							assert.NoError(t, pause(t.Context(), 300*time.Millisecond))
							read.Add(1)
							assert.NoError(t, messages[0].AckSync())
						}
					})
				}
				if strings.HasPrefix(what, "old STREAM.UPDATE.") {
					assert.EqualValues(t, 3, read.Load(), "the events that were read before %s", what)
				}
			}
			if reads {
				require.NoError(t, m.Switch(t.Context()))
				reading.Wait()
				s.requireOnTheNewServers()
				return
			}
			m.Limit = time.Second
			err := m.Switch(t.Context())
			require.ErrorContains(t, err, "the switch went back")
			require.ErrorContains(t, err, "stands at number 0 of 3, with 3 messages to read and 0 to acknowledge")
			require.True(t, s.listener.Load(), "the webhook listener runs")
			s.requireOnTheOldServers()
		})
	}
}

// A write was on its way for so long that the old servers store it only after the switch has looked at them last. The
// switch does what is left to do, and names the message. So does the next one.
func TestAMessageThatTheOldServersStoreLateIsNamed(t *testing.T) {
	s := startHubs(t).copied(t)
	message, value := "log."+s.tag+".late", "$KV."+s.name("state")+".late"
	l := &life{}
	l.done = func(what string) {
		if what != "name toNew=true" {
			return
		}
		require.NoError(t, pause(t.Context(), time.Second))
		for store, subject := range map[string]string{"LOG": message, "KV_state": value} {
			s.storeLate(store, subject)
		}
	}
	m := s.move(l)
	for range 2 {
		var mu sync.Mutex
		named, say := "", m.Say
		m.Say = func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			if line := fmt.Sprintf(format, args...); strings.Contains(line, "after the last look") {
				named = line
			}
			say(format, args...)
		}
		require.NoError(t, m.Switch(t.Context()))
		require.Contains(t, named, fmt.Sprintf("number %d of %s", s.newest(s.oldAt, "LOG", message).Seq, message))
		require.Contains(t, named, fmt.Sprintf("number %d of %s", s.newest(s.oldAt, "KV_state", value).Seq, value))
		require.NotContains(t, named, ".one")
		require.NotContains(t, named, ".key-")
		l.done = nil
	}
	s.requireOnTheNewServers()
}

type lost struct {
	Asker
	prefix string
	once   sync.Once
	send   func() ([]byte, error)
}

func (a *lost) Ask(ctx context.Context, subject string, body []byte) ([]byte, error) {
	first := false
	if strings.HasPrefix(subject, a.prefix) {
		a.once.Do(func() { first = true })
	}
	if first {
		a.send = func() ([]byte, error) { return a.Asker.Ask(context.WithoutCancel(ctx), subject, body) }
		return nil, nats.ErrTimeout
	}
	return a.Asker.Ask(ctx, subject, body)
}

// A server carries out a purge only after the command has sent it again and has ended. The key has a new value by then,
// and that one stays.
func TestAPurgeThatArrivesLateDeletesNothingNew(t *testing.T) {
	s := startHubs(t).copied(t)
	m, key := s.move(&life{}), "$KV."+s.name("state")+".deleted"
	var purge *lost
	for i, store := range m.Stores {
		if store.Stream == s.name("KV_state") {
			purge = &lost{Asker: store.To, prefix: apiPrefix + "STREAM.PURGE."}
			m.Stores[i].To = purge
		}
	}
	require.NoError(t, m.Switch(t.Context()))
	require.Nil(t, s.newest(s.newAt, "KV_state", key), "the key that was deleted after the copy")
	_, err := s.newAt.Request(key, []byte("new"), askWait)
	require.NoError(t, err)
	answer, err := purge.send()
	require.NoError(t, err)
	require.Contains(t, string(answer), `"success":true`, "the late purge")
	require.NotNil(t, s.newest(s.newAt, "KV_state", key), "the new value")
	s.requireOnTheNewServers()
}

type forgetful struct {
	Asker
	subject string
}

func (f forgetful) Ask(ctx context.Context, subject string, body []byte) ([]byte, error) {
	answer, err := f.Asker.Ask(ctx, subject, body)
	var page map[string]any
	if err != nil || !strings.Contains(string(body), "subjects_filter") || json.Unmarshal(answer, &page) != nil {
		return answer, err
	}
	state, _ := page["state"].(map[string]any)
	if named, _ := state["subjects"].(map[string]any); named[f.subject] != nil {
		delete(named, f.subject)
		return json.Marshal(page)
	}
	return answer, nil
}

// The old servers give a store's subjects by pages, and one is on none of them, since an older one ended between two
// pages. Its messages stay, and the switch goes on.
func TestASubjectThatIsOnNoPageStays(t *testing.T) {
	s := startHubs(t).copied(t)
	m := s.move(&life{})
	m.Old = forgetful{m.Old, "log." + s.tag + ".one"}
	require.NoError(t, m.Switch(t.Context()))
	s.requireOnTheNewServers()
}
