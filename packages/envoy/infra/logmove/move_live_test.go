//go:build natslive

package logmove

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func (s *scene) requireWhole() {
	t := s.t
	t.Helper()
	s.mu.Lock()
	before := len(s.stored)
	s.mu.Unlock()
	testwait.Until(t, "the programs to go on", func() (int, bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.stored) - before, len(s.stored) > before+50
	})
	missing := func() (string, bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		lacks := map[string][]string{}
		for id := range s.stored {
			for name, read := range s.read {
				if (id[0] == '2') == (name == "copies") && read[id] == 0 {
					lacks[name] = append(lacks[name], id)
				}
			}
		}
		return fmt.Sprint(lacks), len(lacks) == 0
	}
	s.stopWriting()
	s.writers.Wait()
	testwait.Until(t, "each reader to get each stored message", missing)
	s.stopReading()
	s.readers.Wait()

	at := s.at()
	kept := map[string]int{}
	for _, store := range []string{"LOG", "COPIES"} {
		for seq := uint64(1); ; seq++ {
			got, err := readMessage(t.Context(), at, s.name(store), settings{"seq": seq, "next_by_subj": ">"})
			require.NoError(t, err)
			if got == nil {
				break
			}
			seq = got.Seq
			kept[string(got.Data)]++
		}
	}
	for id := range s.stored {
		require.Equal(t, 1, kept[id], "how often the log has message %s", id)
	}
	for key, value := range s.values {
		bucket := "KV_" + key[len("$KV."):strings.LastIndex(key, ".")]
		got, err := readMessage(t.Context(), at, bucket, settings{"last_by_subj": key})
		require.NoError(t, err, key)
		require.NotNil(t, got, key)
		is, err := strconv.Atoi(string(got.Data))
		require.NoError(t, err, key)
		require.GreaterOrEqual(t, is, value, "%s holds a value from before the last one that a program stored", key)
	}
}

func (s *scene) fill(n int) {
	s.t.Helper()
	s.start()
	testwait.Until(s.t, "the log to fill", func() (int, bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.stored), len(s.stored) > n
	})
}

func (h *hubs) copied(t *testing.T) *scene {
	t.Helper()
	s := h.scene(t)
	s.fill(100)
	require.NoError(t, s.move(&life{}).Copy(t.Context(), ""))
	for store, subject := range map[string]string{"KV_state": "$KV." + s.name("state"), "LOG": "log." + s.tag} {
		require.NoError(t, purge(t.Context(), s.oldAt, s.name(store), settings{"filter": subject + ".deleted"}))
	}
	return s
}

func (s *scene) requireOnTheNewServers() {
	s.t.Helper()
	require.True(s.t, s.toNew.Load(), "the log's name leads to the new servers")
	require.True(s.t, s.listener.Load(), "the webhook listener runs")
	require.Positive(s.t, s.left.Load(), "the connections to the old servers were ended")
	s.requireWhole()
}

func (s *scene) requireOnTheOldServers() {
	s.t.Helper()
	require.False(s.t, s.toNew.Load(), "the log's name leads to the old servers")
	require.True(s.t, s.listener.Load(), "the webhook listener runs")
	pairs, err := s.move(&life{}).look(s.t.Context())
	require.NoError(s.t, err)
	for _, p := range pairs {
		require.False(s.t, p.oldHeld(), "%s is held on the old servers", p.Stream)
		require.Contains(s.t, []place{absent, mirror, held}, p.at(), p.Stream)
	}
	s.requireWhole()
}

// While one request waits for its answer, a message that Fetch gets from a store is not taken for that answer.
func TestAFetchedMessageAnswersNoOtherRequest(t *testing.T) {
	_, url := testnats.Start(t)
	at := Conn{testnats.Connect(t, url)}
	require.NoError(t, createStream(t.Context(), at, settings{"name": "STORED", "subjects": []string{"stored.>"}, "storage": "memory"}))
	_, err := at.Request("stored.one", []byte("a stored message"), askWait)
	require.NoError(t, err)
	const name = compareReader + "1"
	_, err = makeCursor(t.Context(), at, "STORED", name)
	require.NoError(t, err)
	asked := make(chan *nats.Msg, 1)
	_, err = at.ChanSubscribe("slow", asked)
	require.NoError(t, err)
	type result struct {
		answer []byte
		err    error
	}
	got := make(chan result, 1)
	go func() {
		answer, err := at.Ask(t.Context(), "slow", nil)
		got <- result{answer, err}
	}()
	request := <-asked
	messages, err := at.Fetch(t.Context(), apiPrefix+"CONSUMER.MSG.NEXT.STORED."+name, []byte(`{"batch":2,"no_wait":true}`), 2)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.NoError(t, request.Respond([]byte("the answer")))
	is := <-got
	require.NoError(t, is.err)
	require.Equal(t, "the answer", string(is.answer))
}

// The list of the messages past a number ends at a thousand, and says so.
func TestALongListOfMessagesSaysThatItGoesOn(t *testing.T) {
	_, url := testnats.Start(t)
	at := Conn{testnats.Connect(t, url)}
	require.NoError(t, createStream(t.Context(), at, settings{"name": "STORED", "subjects": []string{"stored.>"}, "storage": "memory"}))
	for range fewMessages + 1 {
		require.NoError(t, at.Publish("stored.one", nil))
	}
	require.NoError(t, at.Flush())
	for after, goesOn := range map[uint64]bool{0: true, 1: false} {
		past, more, err := messagesPast(t.Context(), at, "STORED", after)
		require.NoError(t, err)
		require.Len(t, past, fewMessages)
		require.Equal(t, goesOn, more)
		var all named
		all.add("STORED", past, more)
		require.Equal(t, goesOn, strings.HasSuffix(all.String(), "STORED: numbers after these too, which are not named here"))
	}
}

// A batch ends where its room is used up. The server says so, but not where the last message fills the room exactly.
func TestAReaderGoesOnWhereABatchFillsItsRoom(t *testing.T) {
	_, url := testnats.Start(t)
	at := Conn{testnats.Connect(t, url)}
	require.NoError(t, createStream(t.Context(), at, settings{"name": "STORED", "subjects": []string{"stored.>"}, "storage": "memory"}))
	const messages = 5
	for range messages {
		_, err := at.Request("stored.large", make([]byte, 900<<10), askWait)
		require.NoError(t, err)
	}
	const name = compareReader + "1"
	server, err := makeCursor(t.Context(), at, "STORED", name)
	require.NoError(t, err)
	c := follow(t.Context(), at, "STORED", name, server, messages)
	for seq := range uint64(messages) {
		one, going := c.next()
		require.True(t, going, "message %d, after: %v", seq+1, c.failed)
		require.Equal(t, seq+1, one.seq)
	}
	_, going := c.next()
	require.False(t, going)
	require.NoError(t, c.failed)

	_, err = makeCursor(t.Context(), at, "STORED", name)
	require.NoError(t, err)
	take := func(room int) []*nats.Msg {
		some, err := at.Fetch(t.Context(), apiPrefix+"CONSUMER.MSG.NEXT.STORED."+name, fmt.Appendf(nil, `{"batch":2,"max_bytes":%d,"no_wait":true}`, room), 2)
		require.NoError(t, err)
		return some
	}
	first := take(1 << 20)
	require.Len(t, first, 1)
	began := time.Now()
	require.Len(t, take(len(first[0].Subject)+len(first[0].Reply)+len(first[0].Data)), 1)
	require.GreaterOrEqual(t, time.Since(began), askWait, "the server says that the room is used up")
}

type late struct {
	Conn
	fetches *atomic.Int64
}

func (l late) Fetch(ctx context.Context, subject string, body []byte, n int) ([]*nats.Msg, error) {
	if l.fetches.Add(1) == 1 {
		subject += ".nobody"
	}
	return l.Conn.Fetch(ctx, subject, body, n)
}

// A reader that its server has just made is not known to the other servers yet. It is asked again.
func TestAReaderThatIsNotKnownYetIsAskedAgain(t *testing.T) {
	_, url := testnats.Start(t)
	at := late{Conn{testnats.Connect(t, url)}, &atomic.Int64{}}
	require.NoError(t, createStream(t.Context(), at, settings{"name": "STORED", "subjects": []string{"stored.>"}, "storage": "memory"}))
	_, err := at.Request("stored.one", []byte("a stored message"), askWait)
	require.NoError(t, err)
	const name = compareReader + "1"
	server, err := makeCursor(t.Context(), at, "STORED", name)
	require.NoError(t, err)
	c := follow(t.Context(), at, "STORED", name, server, 1)
	one, going := c.next()
	require.True(t, going, "the reader's message, after: %v", c.failed)
	require.Equal(t, uint64(1), one.seq)
	_, going = c.next()
	require.False(t, going)
	require.NoError(t, c.failed)
}

// Programs deleted more messages of the log after the copy than a switch purges. It says so before it changes
// anything, and goes through once the mirror is made anew.
func TestAMirrorWithManyDeletedMessagesIsMadeAnew(t *testing.T) {
	s := startHubs(t).scene(t)
	group, ctx := errgroup.WithContext(t.Context())
	group.SetLimit(32)
	for n := range fewMessages + 1 {
		group.Go(func() error {
			asked, cancel := context.WithTimeout(ctx, askWait)
			defer cancel()
			_, err := s.oldAt.RequestWithContext(asked, fmt.Sprintf("log.%s.gone.%d", s.tag, n), nil)
			return err
		})
	}
	require.NoError(t, group.Wait())
	s.fill(100)
	m := s.move(&life{})
	require.NoError(t, m.Copy(t.Context(), ""))
	require.NoError(t, purge(t.Context(), s.oldAt, s.name("LOG"), settings{"filter": "log." + s.tag + ".gone.>"}))
	s.listener.Store(false)
	err := m.Switch(t.Context())
	require.ErrorContains(t, err, "nothing is changed")
	require.ErrorContains(t, err, "copy --again "+s.name("LOG"))
	require.True(t, s.listener.Load(), "the listener that an earlier switch stopped runs again")
	require.NoError(t, m.Copy(t.Context(), s.name("LOG")))
	require.NoError(t, m.Switch(t.Context()))
	s.requireOnTheNewServers()
}

// A log moves while programs write to it and read from it. Each message is there once under its own number,
// each reader gets each one, and each store has the limits that it had.
func TestALogMovesWhileProgramsWriteAndRead(t *testing.T) {
	s := startHubs(t).copied(t)
	m := s.move(&life{})
	require.NoError(t, m.Compare(t.Context()))
	before, err := m.look(t.Context())
	require.NoError(t, err)
	began := time.Now()
	require.NoError(t, m.Switch(t.Context()))
	t.Logf("the switch took %s", time.Since(began))
	after, err := m.look(t.Context())
	require.NoError(t, err)
	for i, p := range after {
		want, err := before[i].theirs()
		require.NoError(t, err)
		is, err := p.new.Config.opened()
		require.NoError(t, err)
		require.Equal(t, fmt.Sprint(want), fmt.Sprint(is), p.Stream)
		require.True(t, p.oldHeld(), "%s takes messages on the old servers", p.Stream)
	}
	require.NoError(t, m.Compare(t.Context()))
	require.ErrorContains(t, m.Copy(t.Context(), ""), "the old store is held")
	s.requireOnTheNewServers()
	err = m.Back(t.Context())
	require.ErrorContains(t, err, "the log is on the new servers")
	require.Equal(t, 1, exitCode("back", err))
}

type tardy struct {
	Asker
	subject string
	once    sync.Once
	arrived atomic.Bool
}

func (a *tardy) Ask(ctx context.Context, subject string, body []byte) ([]byte, error) {
	first := false
	if subject == a.subject {
		a.once.Do(func() { first = true })
	}
	if !first {
		return a.Asker.Ask(ctx, subject, body)
	}
	time.AfterFunc(time.Second, func() {
		_, err := a.Asker.Ask(context.WithoutCancel(ctx), subject, body)
		a.arrived.Store(err == nil)
	})
	return nil, nats.ErrTimeout
}

// A request to hold a store is still on its way when the switch goes back. The store ends open all the same. A switch
// that has the time for it goes on once the store is held.
func TestAHoldThatArrivesLate(t *testing.T) {
	h := startHubs(t)
	for name, limit := range map[string]time.Duration{"the switch goes on": 20 * time.Second, "the switch goes back": 300 * time.Millisecond} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := h.copied(t)
			s.service.died()
			late := &tardy{subject: apiPrefix + "STREAM.UPDATE." + s.name("LOG")}
			s.serve(&life{}, func(service *Service) { late.Asker, service.Old = service.Old, late })
			m := s.move(&life{})
			m.Limit, m.SlowRequest = limit, 3*time.Second
			err := m.Switch(t.Context())
			require.True(t, late.arrived.Load(), "the late request, before the watch ends")
			if limit > m.SlowWrite {
				require.NoError(t, err)
				s.requireOnTheNewServers()
				return
			}
			require.ErrorContains(t, err, "the switch went back")
			s.requireOnTheOldServers()
		})
	}
}

type stuck struct {
	World
	do func()
}

func (w stuck) Listener(ctx context.Context, on bool) error {
	if on {
		return w.World.Listener(ctx, on)
	}
	w.do()
	return errors.New("the listener does not stop")
}

type started struct {
	World
	do func()
}

func (w started) Listener(ctx context.Context, on bool) error {
	if on {
		w.do()
	}
	return w.World.Listener(ctx, on)
}

type trigger struct {
	act  string
	do   func()
	once sync.Once
}

type triggered struct {
	Asker
	*trigger
}

func (s *scene) before(m *Move, act string, do func()) {
	t := &trigger{act: act, do: do}
	for i, store := range m.Stores {
		m.Stores[i].To = triggered{store.To, t}
	}
}

func (b triggered) Ask(ctx context.Context, subject string, body []byte) ([]byte, error) {
	if strings.HasPrefix(subject, natsgrant.LogStoresRequests) && strings.HasSuffix(subject, "."+b.act) {
		b.once.Do(b.do)
	}
	return b.Asker.Ask(ctx, subject, body)
}

// A command died with a request to open a new store on its way, and the store opens only after the next
// command has looked. The switch goes on, and the way back holds the store again. Where that one has taken a message, the
// way back does the rest and names the message, and so does the next one.
func TestAStoreThatOpensLate(t *testing.T) {
	h := startHubs(t)
	for name, then := range map[string]func(t *testing.T, s *scene, m *Move, openLog func()){
		"switch": func(t *testing.T, s *scene, m *Move, openLog func()) {
			pairs, err := m.look(t.Context())
			require.NoError(t, err)
			openLog()
			require.NoError(t, m.cross(t.Context(), pairs))
			require.NoError(t, m.finish(t.Context(), pairs))
			s.requireOnTheNewServers()
		},
		"back": func(t *testing.T, s *scene, m *Move, openLog func()) {
			s.before(m, actOldOpen, openLog)
			require.NoError(t, m.Back(t.Context()))
			s.requireOnTheOldServers()
		},
		"back after a message": func(t *testing.T, s *scene, m *Move, openLog func()) {
			subject := "log." + s.tag + ".late"
			s.before(m, actOldOpen, func() {
				openLog()
				_, err := s.newAt.Request(subject, []byte("on the new servers"), askWait)
				require.NoError(t, err)
			})
			for range 2 {
				err := m.Back(t.Context())
				late := s.newest(s.newAt, "LOG", subject)
				require.NotNil(t, late, "the message that the new log acknowledged")
				require.ErrorContains(t, err, fmt.Sprintf("number %d of %s", late.Seq, subject))
				pairs, err := m.look(t.Context())
				require.NoError(t, err)
				for _, p := range pairs {
					require.False(t, p.oldHeld(), p.Stream)
					require.Equal(t, held, p.at(), p.Stream)
				}
			}
			require.True(t, s.listener.Load(), "the webhook listener runs")
			s.stopPrograms()
		},
		"switch that fails after a message": func(t *testing.T, s *scene, m *Move, openLog func()) {
			m.World = stuck{m.World, sync.OnceFunc(func() {
				openLog()
				_, err := s.newAt.Request("log."+s.tag+".late", []byte("on the new servers"), askWait)
				require.NoError(t, err)
			})}
			require.NoError(t, m.Switch(t.Context()))
			require.NotNil(t, s.newest(s.newAt, "LOG", "log."+s.tag+".late"), "the message that the new log acknowledged")
			s.requireOnTheNewServers()
		},
		"back beside an old store that is open": func(t *testing.T, s *scene, m *Move, openLog func()) {
			for _, p := range logOf(t, s, m) {
				require.NoError(t, unhold(t.Context(), s.oldAt, p.old))
			}
			openLog()
			err := m.Back(t.Context())
			require.ErrorContains(t, err, "the old stores are open again")
			require.ErrorContains(t, err, "stays as it is: "+s.name("LOG"))
			require.Equal(t, 1, exitCode("back", err))
			pairs, err := m.look(t.Context())
			require.NoError(t, err)
			for _, p := range pairs {
				require.False(t, p.oldHeld(), p.Stream)
				require.Equal(t, p.Stream == s.name("LOG"), p.at() == open, p.Stream)
			}
			require.ErrorContains(t, m.Back(t.Context()), "both servers have it")
			s.stopPrograms()
		},
		"back after a write that took long": func(t *testing.T, s *scene, m *Move, openLog func()) {
			openLog()
			log := logOf(t, s, m)[0]
			require.NoError(t, hold(t.Context(), s.newAt, log.new, log.tookOver))
			subject := "log." + s.tag + ".late"
			var writing sync.WaitGroup
			defer writing.Wait()
			m.SlowRequest = 3 * time.Second
			m.World = started{m.World, sync.OnceFunc(func() {
				writing.Go(func() {
					assert.NoError(t, pause(t.Context(), m.SlowRequest/2))
					pairs, err := s.move(&life{}).look(t.Context())
					if !assert.NoError(t, err) {
						return
					}
					for _, p := range pairs {
						if p.Stream == log.Stream {
							assert.NoError(t, unhold(t.Context(), s.newAt, p.new))
							_, err := s.newAt.Request(subject, []byte("on the new servers"), askWait)
							assert.NoError(t, err)
						}
					}
				})
			})}
			err := m.Back(t.Context())
			late := s.newest(s.newAt, "LOG", subject)
			require.NotNil(t, late, "the message that the new log acknowledged")
			require.ErrorContains(t, err, fmt.Sprintf("number %d of %s", late.Seq, subject))
			s.stopPrograms()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := h.copied(t)
			m := s.move(&life{})
			pairs, err := m.look(t.Context())
			require.NoError(t, err)
			require.NoError(t, m.cross(t.Context(), pairs))
			then(t, s, m, func() {
				for _, p := range logOf(t, s, m) {
					require.NoError(t, unhold(t.Context(), s.newAt, p.new))
				}
			})
		})
	}
}

func logOf(t *testing.T, s *scene, m *Move) []*pair {
	t.Helper()
	pairs, err := m.look(t.Context())
	require.NoError(t, err)
	return slices.DeleteFunc(pairs, func(p *pair) bool { return p.Stream != s.name("LOG") })
}

// A sender that got no answer sends its message again, under the same id. Once the new servers were restarted one
// by one, as the switch says at its end, each of them knows the ids from before it, whichever leads the log.
func TestAMessageSentAgainAfterTheRestartIsStoredOnce(t *testing.T) {
	h := startHubs(t)
	s := h.scene(t)
	s.fill(100)
	m, log, subject := s.move(&life{}), s.name("LOG"), "log."+s.tag+".again"
	type stored struct {
		Seq       uint64 `json:"seq"`
		Duplicate bool   `json:"duplicate"`
	}
	send := func(at Conn, id string) (is stored) {
		asked, cancel := context.WithTimeout(t.Context(), askWait)
		defer cancel()
		answer, err := at.RequestMsgWithContext(asked, &nats.Msg{Subject: subject, Data: []byte(id), Header: nats.Header{nats.MsgIdHdr: {id}}})
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(answer.Data, &is))
		require.Positive(t, is.Seq, "%s", answer.Data)
		return is
	}
	first := map[string]uint64{"before the copy": send(s.oldAt, "before the copy").Seq}
	require.NoError(t, m.Copy(t.Context(), ""))
	first["after the copy"] = send(s.oldAt, "after the copy").Seq
	require.NoError(t, m.Switch(t.Context()))
	for _, server := range h.new.Servers {
		server.Stop(t)
		server.Start(t)
		testwait.Until(t, "the log to be whole after the restart of "+server.Name(), func() (string, bool) {
			is, err := readStream(t.Context(), s.newAt, log)
			return fmt.Sprintf("%+v %v", is, err), err == nil && is.Cluster.whole(3)
		})
	}
	for _, server := range h.new.Servers {
		testwait.Until(t, server.Name()+" to lead the log", func() (string, bool) {
			is, err := readStream(t.Context(), s.newAt, log)
			if err != nil {
				return err.Error(), false
			}
			if is.Cluster.Leader != "" && is.Cluster.Leader != server.Name() {
				_ = call(t.Context(), s.newAt, "STREAM.LEADER.STEPDOWN."+log, settings{"placement": settings{"preferred": server.Name()}}, nil)
			}
			return is.Cluster.Leader, is.Cluster.Leader == server.Name()
		})
		for id, seq := range first {
			require.Equal(t, stored{seq, true}, send(s.newAt, id), "%s, sent again to %s", id, server.Name())
		}
	}
}

// The command dies after each of its changes in turn. Started again, it ends the switch, or it goes back where
// the new log has taken no message yet. No message is lost either way.
func TestASwitchGoesOnAfterADeathAtAnOddChange(t *testing.T)     { diesAtEach(t, 1, "switch") }
func TestASwitchGoesOnAfterADeathAtAnEvenChange(t *testing.T)    { diesAtEach(t, 2, "switch") }
func TestTheWayBackGoesOnAfterADeathAtAnOddChange(t *testing.T)  { diesAtEach(t, 1, "back") }
func TestTheWayBackGoesOnAfterADeathAtAnEvenChange(t *testing.T) { diesAtEach(t, 2, "back") }

func diesAtEach(t *testing.T, first int, again string) {
	h := startHubs(t)
	whole := &life{}
	s := h.copied(t)
	require.NoError(t, s.move(whole).Switch(t.Context()))
	s.requireOnTheNewServers()
	running := make(chan struct{}, 8)
	for n := first; n <= len(whole.changes); n += 2 {
		t.Run(fmt.Sprintf("after change %d", n), func(t *testing.T) {
			t.Parallel()
			running <- struct{}{}
			defer func() { <-running }()
			s := h.copied(t)
			l := &life{dieAt: n}
			err := s.move(l).Switch(t.Context())
			if !l.over() {
				require.NoError(t, err)
				t.Skipf("this switch needed only %d changes", len(l.changes))
			}
			require.ErrorIs(t, err, errDied)
			require.Equal(t, 3, exitCode("switch", err))
			t.Logf("it died after %s", l.changes[n-1])
			m := s.move(&life{})
			if again == "back" {
				err := m.Back(t.Context())
				if err == nil {
					s.requireOnTheOldServers()
					return
				}
				require.ErrorContains(t, err, "the log is on the new servers")
				require.Equal(t, 1, exitCode("back", err))
				s.requireOnTheNewServers()
				return
			}
			require.NoError(t, m.Switch(t.Context()))
			s.requireOnTheNewServers()
		})
	}
}

// The pod dies on the way back, and its Job starts the switch again. No store stays held, and the webhook listener
// runs: the switch ends the way back, or goes on where the way back had changed no store yet.
func TestASwitchEndsAWayBackThatDied(t *testing.T) {
	h := startHubs(t)
	crossed := func(t *testing.T) *scene {
		s := h.copied(t)
		m := s.move(&life{})
		pairs, err := m.look(t.Context())
		require.NoError(t, err)
		require.NoError(t, m.cross(t.Context(), pairs))
		return s
	}
	whole := &life{}
	s := crossed(t)
	require.NoError(t, s.move(whole).Back(t.Context()))
	s.requireOnTheOldServers()
	for n := range len(whole.changes) {
		t.Run(fmt.Sprintf("after change %d", n+1), func(t *testing.T) {
			t.Parallel()
			s, l := crossed(t), &life{dieAt: n + 1}
			err := s.move(l).Back(t.Context())
			if !l.over() {
				require.NoError(t, err)
				t.Skipf("this way back needed only %d changes", len(l.changes))
			}
			require.ErrorIs(t, err, errDied)
			require.Equal(t, 3, exitCode("switch", err))
			t.Logf("it died after %s", l.changes[n])
			if err := s.move(&life{}).Switch(t.Context()); err != nil {
				t.Log(err)
				s.requireOnTheOldServers()
				return
			}
			s.requireOnTheNewServers()
		})
	}
}

// A wait that passes its limit opens the old stores again, and the next switch needs a new copy.
func TestASwitchThatTakesTooLongGoesBack(t *testing.T) {
	s := startHubs(t).copied(t)
	m := s.move(&life{})
	m.SlowWrite, m.Limit = 3*time.Second, 3*time.Second+readPause
	require.ErrorContains(t, m.Switch(t.Context()), "the switch went back: the wait passed its limit")
	require.False(t, s.toNew.Load(), "the log's name leads to the old servers")
	pairs, err := m.look(t.Context())
	require.NoError(t, err)
	for _, p := range pairs {
		require.False(t, p.oldHeld(), "%s is held on the old servers", p.Stream)
	}
	m.Limit = time.Minute
	require.NoError(t, m.Copy(t.Context(), ""))
	require.NoError(t, m.Switch(t.Context()))
	s.requireOnTheNewServers()
}

// The server that leads the old log dies while the log takes nothing. The others go on, and so does the switch.
func TestTheOldLeaderDiesInTheWait(t *testing.T) {
	h := startHubs(t)
	s := h.copied(t)
	log, err := readStream(t.Context(), h.oldAt, s.name("LOG"))
	require.NoError(t, err)
	l := &life{}
	var once sync.Once
	l.done = func(what string) {
		if what == s.name("LOG")+"."+actOldHold {
			once.Do(func() { h.old.Servers[h.old.Member(log.Cluster.Leader)].Stop(t) })
		}
	}
	m := s.move(l)
	m.Limit = time.Minute
	began := time.Now()
	require.NoError(t, m.Switch(t.Context()))
	t.Logf("the switch took %s", time.Since(began))
	s.requireOnTheNewServers()
}
