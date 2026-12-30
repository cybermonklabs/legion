package closer

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestPredicateCutLeavesStaticUsersAndNewerConnectionsAlone(t *testing.T) {
	t.Parallel()
	seed, key := testnats.User(t)
	h := startHub(t, testnats.StaticUser{NKey: key, Publish: []string{"mail.>"}, Subscribe: []string{"mail.>"}})
	d := startDoor(t, h, eachTwice(h))
	c, seen := startCloser(t, h, d, patient(t), h.names)
	awaitHeld(t, c)
	lost := h.connect(t, "n1", login{name: "session/lost", clientName: "ordinary-name", labels: []string{endedPath}})
	kept := h.connect(t, "n2", login{name: "session/kept", labels: []string{otherPath}})
	newer := h.connect(t, "n2", login{name: "session/newer", labels: []string{endedPath}})
	stranger := h.connect(t, "n3", login{name: "guest/one", clientName: "session/pretend", labels: []string{endedPath}})
	static := newClient(t, "n3", signIn(t, h.urls["n3"], testnats.SeedOption(t, seed), nats.Name("session/pretend-static")))
	var candidates []string
	var mu sync.Mutex
	row := Row{Number: 91, Age: time.Second, Holds: func(conn Connection) bool {
		mu.Lock()
		candidates = append(candidates, conn.User)
		mu.Unlock()
		return slices.Contains(conn.Labels, endedPath)
	}}
	d.change(func(server string, data map[string]any) {
		for _, raw := range data["connections"].([]any) {
			conn := raw.(map[string]any)
			cid := uint64(conn["cid"].(float64))
			if server == "n2" && cid == newer.id {
				conn["start"] = data["now"]
			} else if server == "n1" && cid == lost.id {
				now, err := time.Parse(time.RFC3339Nano, data["now"].(string))
				require.NoError(t, err)
				conn["start"] = now.Add(-time.Minute).Format(time.RFC3339Nano)
			}
		}
	})
	found := time.Now().Add(-row.Age)
	report := lookOver(t, c, row)
	require.Equal(t, []State{ConnectionStays}, report.States)
	lost.awaitCut(t)
	require.NoError(t, seen.of(t, "n1", lost.id).Err)
	for name, client := range map[string]*client{"retained authority": kept, "newer connection": newer, "client-chosen session name": stranger, "static user": static} {
		require.False(t, client.IsClosed(), "predicate cut %s", name)
	}
	mu.Lock()
	require.NotContains(t, candidates, "guest/one", "authenticated-candidates: a non-session reached the predicate")
	require.NotContains(t, candidates, "session/pretend-static", "authenticated-candidates: a static user's client name reached the predicate")
	mu.Unlock()
	lists, surveys := d.questions()
	require.Equal(t, len(h.names), lists, "one census serves the predicate rows")
	require.Equal(t, len(h.names), surveys)
	reconnected := h.connect(t, "n1", login{name: "session/lost", labels: []string{endedPath}})
	report = lookOver(t, c, Row{Number: row.Number, Age: time.Since(found), Holds: row.Holds})
	require.Equal(t, []State{Waiting}, report.States, "same-session-reconnect: a newer connection kept the row open")
	require.False(t, reconnected.IsClosed(), "same-session-reconnect: the still-open row cut the new connection")
	reconnected.Close()
	d.change(nil)
	report = lookOver(t, c, Row{Number: row.Number, Age: time.Hour, Holds: func(conn Connection) bool {
		return conn.User != "session/newer" && slices.Contains(conn.Labels, endedPath)
	}})
	require.Equal(t, []State{Finished}, report.States)
}

const (
	lookEvery   = 2 * time.Second
	cutBound    = 10 * time.Second
	serverLate  = 5 * time.Second
	serverAhead = time.Hour
)

type starts struct {
	clock clock.Clock

	mu sync.Mutex
	at map[uint64]time.Time
}

func (s *starts) set(each *client, at time.Time) *client {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.at[each.id] = at
	return each
}

func (s *starts) tell(server string, data map[string]any) {
	if server != "n3" {
		return
	}
	now := s.clock.Now()
	data["now"] = now.Add(serverAhead)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, raw := range data["connections"].([]any) {
		conn := raw.(map[string]any)
		at, known := s.at[uint64(conn["cid"].(float64))]
		if !known {
			at = now
		}
		conn["start"] = at.Add(serverAhead)
	}
}

func startTimed(t *testing.T) (*stepped, *starts) {
	t.Helper()
	h := startHub(t)
	d := startDoor(t, h, eachTwice(h))
	s := startStepped(t, h, d, h.names)
	began := &starts{clock: s.fake, at: map[uint64]time.Time{}}
	d.change(began.tell)
	return s, began
}

func (s *stepped) lookOn(t *testing.T, found time.Time, span time.Duration, rows []Row, after func(age time.Duration, report Report)) {
	t.Helper()
	for age := s.fake.Now().Sub(found); age < span; age += lookEvery {
		asked := slices.Clone(rows)
		for i := range asked {
			asked[i].Age, asked[i].ReadAt = age, s.fake.Now()
		}
		lists := [][2]int{{3, 0}}
		if s.late > 0 {
			lists = [][2]int{{3, 1}, {2, 2}}
		}
		after(age, s.inquire(t, asked, nil, nil, lists...))
		s.fake.Advance(found.Add(age + lookEvery).Sub(s.fake.Now()))
	}
}

func (s *stepped) answerInTime(t *testing.T) {
	t.Helper()
	s.late = 0
	s.door.releaseAll()
	s.awaitRead(t, s.fake.Now())
	s.settle(t, 0)
}

func TestAConnectionFromBeforeTheFindEndsInTimeHoweverLateItsServerAnswers(t *testing.T) {
	t.Parallel()
	const span = 14 * time.Second
	for name, late := range map[string]time.Duration{"at-once": 0, "five-seconds-late": serverLate} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, began := startTimed(t)
			found := s.fake.Now()
			connect := func(name string, sinceFind time.Duration, labels ...string) *client {
				return began.set(s.door.hub.connect(t, "n3", login{name: "session/" + name, labels: labels}), found.Add(sinceFind))
			}
			before := map[string]*client{}
			for _, ago := range []time.Duration{6 * time.Second, 1500 * time.Millisecond, 100 * time.Millisecond} {
				before[fmt.Sprintf("found by its label, began %s before", ago)] = connect(fmt.Sprintf("label-%s", ago), -ago, endedPath)
				before[fmt.Sprintf("found by a predicate, began %s before", ago)] = connect(fmt.Sprintf("lost-%s", ago), -ago, otherPath)
				before[fmt.Sprintf("without labels, began %s before", ago)] = connect(fmt.Sprintf("bare-%s", ago), -ago)
			}
			kept := map[string]*client{
				"found by a predicate, began after the find": connect("lost-after", 100*time.Millisecond, otherPath),
				"without labels, began after the find":       connect("bare-after", 100*time.Millisecond),
				"with a right that stands":                   connect("kept", -6*time.Second, otherPath),
			}
			rows := []Row{{Number: 1, Label: endedPath}, {Number: 2, Holds: func(conn Connection) bool { return strings.HasPrefix(conn.User, "session/lost-") }}}
			if late > 0 {
				s.late = late
				s.door.hold("n3")
			}
			s.lookOn(t, found, span, rows, func(age time.Duration, report Report) {
				want := []State{Finished, Finished}
				switch {
				case late > 0:
					want = []State{ServerSilent, ServerSilent}
				case age == 0:
					want = []State{ConnectionStays, ConnectionStays}
				case age < settle:
					want = []State{Waiting, Waiting}
				case age == 3*lookEvery:
					want = []State{Finished, ConnectionStays}
				}
				require.Equal(t, want, report.States, "the rows %s after the find", age)
				if late == 0 && age == 2*lookEvery {
					before["found by a predicate, listed after the settle"] = connect("lost-listed-late", -100*time.Millisecond, otherPath)
				}
			})
			over := map[string][]time.Duration{}
			for name, each := range before {
				var ended []time.Duration
				for _, at := range s.seen.times(each) {
					ended = append(ended, at.Sub(found))
				}
				if len(ended) != 1 || ended[0] > cutBound {
					over[name] = ended
				}
			}
			require.Empty(t, over, "in-time: connections from before the find that did not end once within %s, with the times of their ends", cutBound)
			for name, each := range kept {
				require.Empty(t, s.seen.times(each), "after-find: a connection was cut that is %s", name)
			}
			for _, each := range before {
				each.awaitCut(t)
			}
			s.answerInTime(t)
			require.Equal(t, []State{Finished, Finished}, s.inquire(t, []Row{{Number: 1, Label: endedPath, Age: span, ReadAt: s.fake.Now()}, {Number: 2, Holds: rows[1].Holds, Age: span, ReadAt: s.fake.Now()}}, nil, nil, [2]int{3, 0}).States)
		})
	}
}

func TestASessionThatADelayedServerCutsWithoutNeedStaysOnceItIsBack(t *testing.T) {
	t.Parallel()
	s, began := startTimed(t)
	found := s.fake.Now()
	logins := map[string]login{"without labels": {name: "session/bare"}, "with a list that is not known yet": {name: "session/unknown", labels: []string{otherPath}}}
	standing, ends := map[string]*client{}, map[string]int{}
	for name, in := range logins {
		standing[name] = began.set(s.door.hub.connect(t, "n3", in), found.Add(time.Second))
	}
	s.late = serverLate
	s.door.holdQuestions("n3")
	rows := []Row{{Number: 1, Holds: func(conn Connection) bool { return conn.User == "session/unknown" }}}
	s.lookOn(t, found, 14*time.Second, rows, func(time.Duration, Report) {
		for name, each := range standing {
			if ended := s.seen.times(each); len(ended) > 0 {
				ends[name]++
				standing[name] = began.set(s.door.hub.connect(t, "n3", logins[name]), ended[0])
			}
		}
	})
	require.Equal(t, map[string]int{"without labels": 1, "with a list that is not known yet": 1}, ends, "returned: the times that each session was cut")
	s.answerInTime(t)
	report := s.look(t, Row{Number: 1, Holds: rows[0].Holds, Age: 14 * time.Second, ReadAt: s.fake.Now()}, nil, [2]int{3, 0})
	require.Equal(t, []State{Finished}, report.States)
	require.Len(t, s.seen.all(), len(ends), "returned: a session was cut again")
}
