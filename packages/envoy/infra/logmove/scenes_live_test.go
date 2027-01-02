//go:build natslive

package logmove

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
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
// open, so its last number says nothing. No command deletes the message, and after each of them every store takes
// messages on one side.
func TestAMessageOnANewStoreThatIsHeldStays(t *testing.T) {
	h := startHubs(t)
	for name, row := range map[string]struct {
		then    func(ctx context.Context, m *Move) error
		oldOpen bool
		want    string
		toNew   bool
	}{
		"back":                                 {func(ctx context.Context, m *Move) error { return m.Back(ctx) }, false, "the log is on the new servers", true},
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
			pairs, err := m.look(t.Context())
			require.NoError(t, err)
			for _, p := range pairs {
				require.True(t, !p.oldHeld() || p.at() == open, "%s takes messages nowhere", p.Stream)
			}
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

// The program of a reader that starts at the newest message stops before the switch, with one message that it did not
// acknowledge below another that it did. The switch does not wait for it, and it goes on at the first open message.
func TestTheSwitchWaitsForNoReader(t *testing.T) {
	s := startHubs(t).scene(t)
	log := s.name("LOG")
	s.put("log."+s.tag+".before", "older than the reader")
	s.reader("LOG", "stopped", "new", "")
	s.fill(100)
	const next = apiPrefix + "CONSUMER.MSG.NEXT."
	messages, err := s.oldAt.Fetch(t.Context(), next+log+".stopped", []byte(`{"batch":3,"expires":4000000000}`), 3)
	require.NoError(t, err)
	require.Len(t, messages, 3)
	for _, i := range []int{0, 2} {
		require.NoError(t, messages[i].AckSync())
		s.mu.Lock()
		s.read["stopped"][string(messages[i].Data)]++
		s.mu.Unlock()
	}
	m := s.move(&life{})
	require.NoError(t, m.Copy(t.Context(), ""))
	began := time.Now()
	require.NoError(t, m.Switch(t.Context()))
	require.Less(t, time.Since(began), m.Limit)
	there, err := readers(t.Context(), s.newAt, log)
	require.NoError(t, err)
	for _, r := range there {
		if r.Name == "stopped" {
			require.Equal(t, "by_start_sequence", r.Config.text("deliver_policy"), "Dispatch takes one of the policy all, when it has been given nothing, for one at the end")
		}
	}
	again, err := s.newAt.Fetch(t.Context(), next+log+".stopped", []byte(`{"batch":1,"expires":4000000000}`), 1)
	require.NoError(t, err)
	require.Len(t, again, 1)
	require.Equal(t, string(messages[1].Data), string(again[0].Data))
	reading, stop := context.WithCancel(t.Context())
	stopOthers := s.stopReading
	s.stopReading = func() { stop(); stopOthers() }
	s.readers.Go(func() { s.follow(reading, log, "stopped") })
	s.requireOnTheNewServers()
}

// A program deletes its reader after the copy and makes it again from a later number, as Dispatch does at each start.
// Another copy and the switch both take the reader as it is now.
func TestAReaderThatIsMadeAgainAfterTheCopyGoesOver(t *testing.T) {
	s := startHubs(t).scene(t)
	log := s.name("LOG")
	startAt := func(number uint64) {
		t.Helper()
		require.NoError(t, call(t.Context(), s.oldAt, "CONSUMER.CREATE."+log+".again", settings{"stream_name": log, "config": settings{
			"durable_name": "again", "deliver_policy": "by_start_sequence", "opt_start_seq": number, "ack_policy": "explicit", "max_deliver": -1, "replay_policy": "instant",
		}}, nil))
	}
	startsAt := func() int64 {
		t.Helper()
		there, err := readers(t.Context(), s.newAt, log)
		require.NoError(t, err)
		for _, r := range there {
			if r.Name == "again" {
				return r.Config.number("opt_start_seq")
			}
		}
		return 0
	}
	for n := range 9 {
		s.put("log."+s.tag+".counted", fmt.Sprint(n))
	}
	startAt(2)
	m := s.move(&life{})
	require.NoError(t, m.Copy(t.Context(), ""))
	require.EqualValues(t, 2, startsAt())
	for _, row := range []struct {
		number uint64
		then   func() error
	}{
		{4, func() error { return m.Copy(t.Context(), "") }},
		{6, func() error { return m.Switch(t.Context()) }},
	} {
		require.NoError(t, call(t.Context(), s.oldAt, "CONSUMER.DELETE."+log+".again", settings{}, nil))
		startAt(row.number)
		require.NoError(t, row.then())
		require.EqualValues(t, row.number, startsAt())
	}
	first, err := s.newAt.Fetch(t.Context(), apiPrefix+"CONSUMER.MSG.NEXT."+log+".again", []byte(`{"batch":1,"expires":4000000000}`), 1)
	require.NoError(t, err)
	require.Len(t, first, 1)
	meta, err := first[0].Metadata()
	require.NoError(t, err)
	require.EqualValues(t, 6, meta.Sequence.Stream)
}

// A reader that confirms nothing has been given each value of a store, and nobody knows what its program took in. It
// gets the last value of each key again.
func TestAReaderThatConfirmsNothingGetsEachValueAgain(t *testing.T) {
	s := startHubs(t).scene(t)
	state := s.name("KV_state")
	for key := range 3 {
		s.put(fmt.Sprintf("$KV.%s.quiet-%d", s.name("state"), key), "value")
	}
	require.NoError(t, call(t.Context(), s.oldAt, "CONSUMER.CREATE."+state+".values", settings{"stream_name": state, "config": settings{
		"durable_name": "values", "deliver_policy": "all", "ack_policy": "none", "replay_policy": "instant",
	}}, nil))
	given, err := s.oldAt.Fetch(t.Context(), apiPrefix+"CONSUMER.MSG.NEXT."+state+".values", []byte(`{"batch":4,"expires":4000000000}`), 4)
	require.NoError(t, err)
	require.Len(t, given, 4)
	m := s.move(&life{})
	require.NoError(t, m.Copy(t.Context(), ""))
	require.NoError(t, m.Switch(t.Context()))
	again, err := s.newAt.Fetch(t.Context(), apiPrefix+"CONSUMER.MSG.NEXT."+state+".values", []byte(`{"batch":4,"expires":4000000000}`), 4)
	require.NoError(t, err)
	require.Len(t, again, 4)
	for i := range given {
		require.Equal(t, given[i].Subject, again[i].Subject)
	}
}

// The old log lets nobody delete or purge its messages, as fan-out asks of it. Some of them have run out, and the
// mirror still has them. So it has neither lock until it becomes the store, and the new log has both.
func TestTheLocksComeWithTheSwitch(t *testing.T) {
	s := startHubs(t).scene(t)
	log := s.name("LOG")
	change := func(what settings) {
		t.Helper()
		store, err := readStream(t.Context(), s.oldAt, log)
		require.NoError(t, err)
		maps.Copy(store.Config, what)
		require.NoError(t, updateStream(t.Context(), s.oldAt, store.Config))
	}
	locks := func(at Conn) [2]bool {
		t.Helper()
		store, err := readStream(t.Context(), at, log)
		require.NoError(t, err)
		noDeletes, _ := store.Config[noDelete].(bool)
		noPurges, _ := store.Config[noPurge].(bool)
		return [2]bool{noDeletes, noPurges}
	}
	change(settings{noDelete: true, noPurge: true})
	s.put("log."+s.tag+".short", "runs out")
	m := s.move(&life{})
	require.NoError(t, m.Copy(t.Context(), ""))
	assert.Equal(t, [2]bool{false, false}, locks(s.newAt), "the mirror's locks")
	day := int64(24 * time.Hour)
	change(settings{"max_age": int64(time.Second), "duplicate_window": int64(time.Second)})
	testwait.Until(t, "the old log's messages to run out", func() (uint64, bool) {
		store, err := readStream(t.Context(), s.oldAt, log)
		require.NoError(t, err)
		return store.State.Messages, store.State.Messages == 0
	})
	change(settings{"max_age": 3 * day, "duplicate_window": 3 * day})
	s.put("log."+s.tag+".stays", "stays")
	require.NoError(t, m.Switch(t.Context()))
	require.Nil(t, s.newest(s.newAt, "LOG", "log."+s.tag+".short"), "a message that the old log has no more")
	require.NotNil(t, s.newest(s.newAt, "LOG", "log."+s.tag+".stays"))
	require.Equal(t, [2]bool{true, true}, locks(s.newAt), "the new log's locks")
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
			m.Limit = 3 * time.Second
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
	events, event := s.name("EVENTS"), "events."+s.tag
	require.NoError(t, createStream(t.Context(), s.oldAt, settings{"name": events, "subjects": []string{event}, "storage": "file", "num_replicas": 3}))
	t.Cleanup(func() { _ = deleteStream(context.WithoutCancel(t.Context()), s.oldAt, events) })
	require.NoError(t, call(t.Context(), s.oldAt, "CONSUMER.CREATE."+events+".reader", settings{"stream_name": events, "config": settings{"durable_name": "reader", "deliver_policy": "all", "ack_policy": "explicit"}}, nil))
	l := &life{}
	l.done = func(what string) {
		if what != "name toNew=true" {
			return
		}
		require.NoError(t, pause(t.Context(), time.Second))
		for store, subject := range map[string]string{"LOG": message, "KV_state": value} {
			s.storeLate(store, subject)
		}
		s.put(event, "an event from a pod that was ending")
	}
	m := s.move(l)
	m.ReadOut = Reading{Stream: events, Reader: "reader"}
	for range 2 {
		var mu sync.Mutex
		named, say := "", m.Say
		m.Say = func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			if line := fmt.Sprintf(format, args...); strings.Contains(line, "after the last look") {
				named += line + "\n"
			}
			say(format, args...)
		}
		require.NoError(t, m.Switch(t.Context()))
		require.Contains(t, named, fmt.Sprintf("number %d of %s", s.newest(s.oldAt, "LOG", message).Seq, message))
		require.Contains(t, named, fmt.Sprintf("number %d of %s", s.newest(s.oldAt, "KV_state", value).Seq, value))
		require.Contains(t, named, "the reader reader of "+events+" stands at number 0 of 1, with 1 messages to read")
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
