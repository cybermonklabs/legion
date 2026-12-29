package closer

import (
	"slices"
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

func TestDelayedAnswerKeepsAReconnectionAfterTheFind(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		bare bool
		age  time.Duration
	}{
		{"predicate", false, 2 * time.Second},
		{"without-labels", true, 2 * time.Second},
		{"predicate-snapshot-still-uncertain", false, 4900 * time.Millisecond},
		{"without-labels-snapshot-still-uncertain", true, 4900 * time.Millisecond},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			d := startDoor(t, h, eachTwice(h))
			c, _ := startCloser(t, h, d, clock.Real(), h.names)
			awaitHeld(t, c)
			labels := []string{endedPath}
			if test.bare {
				labels = nil
			}
			reconnected := h.connect(t, "n3", login{name: "session/reconnected", labels: labels})
			d.change(func(server string, data map[string]any) {
				for _, raw := range data["connections"].([]any) {
					conn := raw.(map[string]any)
					if server == "n3" && uint64(conn["cid"].(float64)) == reconnected.id {
						now, err := time.Parse(time.RFC3339Nano, data["now"].(string))
						require.NoError(t, err)
						conn["start"] = now.Add(-test.age - 400*time.Millisecond).Format(time.RFC3339Nano)
					}
				}
			})
			row := Row{Number: 1, Age: test.age, ReadAt: c.o.Clock.Now(), Holds: func(Connection) bool { return true }}
			report := delayedPredicateLook(t, c, d, row)
			require.False(t, reconnected.IsClosed(), "delayed-reconnect: an answer cut a connection made after the find")
			require.Equal(t, []State{ConnectionStays}, report.States, "delayed-reconnect: an uncertain connection let its row finish")
		})
	}
}

func TestAnUncertainDelayedConnectionKeepsItsRowOpenUntilAPromptAnswer(t *testing.T) {
	t.Parallel()
	for _, bare := range []bool{false, true} {
		t.Run(map[bool]string{false: "predicate", true: "without-labels"}[bare], func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			d := startDoor(t, h, eachTwice(h))
			c, seen := startCloser(t, h, d, clock.Real(), h.names)
			awaitHeld(t, c)
			labels := []string{endedPath}
			if bare {
				labels = nil
			}
			before := h.connect(t, "n3", login{name: "session/before-find", labels: labels})
			editAge := func(age time.Duration) {
				d.change(func(server string, data map[string]any) {
					for _, raw := range data["connections"].([]any) {
						conn := raw.(map[string]any)
						if server == "n3" && uint64(conn["cid"].(float64)) == before.id {
							now, err := time.Parse(time.RFC3339Nano, data["now"].(string))
							require.NoError(t, err)
							conn["start"] = now.Add(-age).Format(time.RFC3339Nano)
						}
					}
				})
			}
			editAge(2200 * time.Millisecond)
			row := Row{Number: 2, Age: 2 * time.Second, ReadAt: c.o.Clock.Now(), Holds: func(Connection) bool { return true }}
			report := delayedPredicateLook(t, c, d, row)
			require.False(t, before.IsClosed(), "in-between: the uncertain connection was cut")
			require.Equal(t, []State{ConnectionStays}, report.States, "in-between: the row finished with a possible old connection")
			editAge(10 * time.Second)
			row.Age, row.ReadAt = 7*time.Second, c.o.Clock.Now()
			report = lookOver(t, c, row)
			require.Equal(t, []State{ConnectionStays}, report.States)
			before.awaitCut(t)
			require.NoError(t, seen.of(t, "n3", before.id).Err, "prompt-answer: the old connection was not cut")
		})
	}
}

func delayedPredicateLook(t *testing.T, c *Closer, d *door, row Row) Report {
	return delayedPredicateLookFor(t, c, d, row, 600*time.Millisecond)
}

func delayedPredicateLookFor(t *testing.T, c *Closer, d *door, row Row, delay time.Duration) Report {
	t.Helper()
	d.hold("n3")
	t.Cleanup(d.releaseAll)
	reports := make(chan Report, 1)
	go func() {
		report, err := c.Look(testwait.Context(t), []Row{row})
		if err != nil {
			t.Errorf("look: %v", err)
		}
		reports <- report
	}()
	testwait.Until(t, "the list answer to be held", func() (int, bool) { return d.heldLists(), d.heldLists() == 1 })
	testwait.Pause(delay)
	d.releaseAll()
	return testwait.Receive(t, "the delayed look to end", reports)
}

func TestAKnownConnectionsPresentRightDecidesAfterADelayedAnswer(t *testing.T) {
	t.Parallel()
	for _, lost := range []bool{true, false} {
		t.Run(map[bool]string{true: "its-list-is-known-so-its-present-loss-cuts", false: "its-list-is-known-so-its-present-right-keeps"}[lost], func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			d := startDoor(t, h, eachTwice(h))
			c, seen := startCloser(t, h, d, clock.Real(), h.names)
			awaitHeld(t, c)
			conn := h.connect(t, "n3", login{name: "session/known", labels: []string{endedPath}})
			d.change(func(server string, data map[string]any) {
				for _, raw := range data["connections"].([]any) {
					each := raw.(map[string]any)
					if server == "n3" && uint64(each["cid"].(float64)) == conn.id {
						now, err := time.Parse(time.RFC3339Nano, data["now"].(string))
						require.NoError(t, err)
						each["start"] = now.Add(-6400 * time.Millisecond).Format(time.RFC3339Nano)
					}
				}
			})
			row := Row{Number: 3, Age: 6 * time.Second, ReadAt: c.o.Clock.Now(), Holds: func(Connection) bool { return lost }}
			report := delayedPredicateLook(t, c, d, row)
			if lost {
				require.Equal(t, []State{ConnectionStays}, report.States)
				testwait.WithinPolling(t, 10*time.Second, 10*time.Millisecond, "present-loss: the snapshot-known connection to be cut", conn.IsClosed)
				require.NoError(t, seen.of(t, "n3", conn.id).Err)
			} else {
				require.Equal(t, []State{Finished}, report.States)
				require.False(t, conn.IsClosed(), "present-right: a known retained connection was cut")
			}
		})
	}
}

func TestAConnectionJustBeforeTheFindCannotStayUncertainAtEveryLook(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	d := startDoor(t, h, eachTwice(h))
	c, seen := startCloser(t, h, d, clock.Real(), h.names)
	awaitHeld(t, c)
	old := h.connect(t, "n3", login{name: "session/before", labels: []string{endedPath}})
	reconnected := h.connect(t, "n3", login{name: "session/after", labels: []string{endedPath}})
	for _, readAge := range []time.Duration{2 * time.Second, 6 * time.Second} {
		d.change(func(server string, data map[string]any) {
			for _, raw := range data["connections"].([]any) {
				each := raw.(map[string]any)
				if server != "n3" {
					continue
				}
				now, err := time.Parse(time.RFC3339Nano, data["now"].(string))
				require.NoError(t, err)
				switch uint64(each["cid"].(float64)) {
				case old.id:
					each["start"] = now.Add(-readAge - 200*time.Millisecond).Format(time.RFC3339Nano)
				case reconnected.id:
					each["start"] = now.Add(-readAge + 100*time.Millisecond).Format(time.RFC3339Nano)
				}
			}
		})
		row := Row{Number: 4, Age: readAge, ReadAt: c.o.Clock.Now(), Holds: func(Connection) bool { return true }}
		report := delayedPredicateLookFor(t, c, d, row, 300*time.Millisecond)
		require.Equal(t, []State{ConnectionStays}, report.States)
		require.False(t, reconnected.IsClosed(), "after-find: a connection younger than the read-age was cut")
		if readAge < settle {
			require.False(t, old.IsClosed(), "before-settle: a connection that the snapshot may miss was cut")
		}
	}
	testwait.WithinPolling(t, 10*time.Second, 10*time.Millisecond, "bounded-uncertainty: the old lost connection to be cut", old.IsClosed)
	require.NoError(t, seen.of(t, "n3", old.id).Err, "bounded-uncertainty: an old lost connection remained uncertain forever")
}
