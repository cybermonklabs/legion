//go:build natslive

package logmove

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

// requireWhole lets the programs go on for a moment on the servers where the log is, stops them, and requires
// that the log has each stored message once, that each reader had each one, and that each key has the last value that
// a program knows to be stored, or one that it was storing as it stopped.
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
		lacks := map[string]int{}
		for id := range s.stored {
			for name, read := range s.read {
				if (id[0] == '2') == (name == "copies") && read[id] == 0 {
					lacks[name]++
				}
			}
		}
		return fmt.Sprint(lacks), len(lacks) == 0
	}
	testwait.Until(t, "each reader to get each stored message", missing)
	s.stop()
	s.programs.Wait()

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

// copied is a log that fills, with its copy, and one key that a program deletes by a call after that.
func (h *hubs) copied(t *testing.T) *scene {
	t.Helper()
	s := h.scene(t)
	s.fill(100)
	require.NoError(t, s.move(&life{}).Copy(t.Context(), ""))
	require.NoError(t, purge(t.Context(), s.oldAt, s.name("KV_state"), settings{"filter": "$KV." + s.name("state") + ".deleted"}))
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
		require.Contains(s.t, []place{absent, mirror}, p.at(), p.Stream)
	}
	s.requireWhole()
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
	require.ErrorContains(t, m.Back(t.Context()), "has taken messages")
}

// The command dies at each of its changes, once before the change and once after it. Started again, it ends
// the switch, or it goes back where the new log has taken no message yet. No message is lost either way.
func TestACommandThatDiedGoesOnOrGoesBack(t *testing.T) {
	h := startHubs(t)
	whole := &life{}
	s := h.copied(t)
	require.NoError(t, s.move(whole).Switch(t.Context()))
	s.requireOnTheNewServers()
	running := make(chan struct{}, 6)
	for n := range whole.changes {
		for _, after := range []bool{false, true} {
			for _, again := range []string{"switch", "back"} {
				when := map[bool]string{false: "before", true: "after"}[after]
				t.Run(fmt.Sprintf("%s change %d, then %s", when, n+1, again), func(t *testing.T) {
					t.Parallel()
					running <- struct{}{}
					defer func() { <-running }()
					s := h.copied(t)
					l := &life{dieAt: n + 1, after: after}
					err := s.move(l).Switch(t.Context())
					if !l.over() {
						require.NoError(t, err)
						t.Skipf("this switch needed only %d changes", len(l.changes))
					}
					require.ErrorIs(t, err, errDied)
					t.Logf("it died %s %s", when, l.changes[n])
					m := s.move(&life{})
					if again == "back" {
						err := m.Back(t.Context())
						if err == nil {
							s.requireOnTheOldServers()
							return
						}
						require.True(t, s.toNew.Load(), "the way back failed before the programs were on the new servers: %v", err)
						require.ErrorContains(t, err, "has taken messages")
					}
					require.NoError(t, m.Switch(t.Context()))
					s.requireOnTheNewServers()
				})
			}
		}
	}
}

// A wait that passes its limit opens the old stores again, and the next switch needs a new copy.
func TestASwitchThatTakesTooLongGoesBack(t *testing.T) {
	s := startHubs(t).copied(t)
	m := s.move(&life{})
	m.Limit = quiet + readPause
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
		if what == "old STREAM.UPDATE."+s.name("LOG") {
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
