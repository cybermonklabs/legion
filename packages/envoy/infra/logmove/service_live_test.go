//go:build natslive

package logmove

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestASwitchGoesOnAfterTheServiceDiesAtAnOddChange(t *testing.T)  { serviceDiesAtEach(t, 1) }
func TestASwitchGoesOnAfterTheServiceDiesAtAnEvenChange(t *testing.T) { serviceDiesAtEach(t, 2) }

func (s *scene) replaceService(l *life) (died <-chan struct{}) {
	s.t.Helper()
	s.service.died()
	s.serve(l)
	gone, close := make(chan struct{}), l.died
	l.died = func() { close(); closeOnce(gone) }
	return gone
}

func closeOnce(gone chan struct{}) {
	select {
	case <-gone:
	default:
		close(gone)
	}
}

func (s *scene) switchWith(m *Move, died <-chan struct{}) error {
	s.t.Helper()
	ended := make(chan error, 1)
	go func() { ended <- m.Switch(s.t.Context()) }()
	select {
	case <-died:
		s.serve(&life{})
		return <-ended
	case err := <-ended:
		return err
	}
}

// The pod of the service dies after each of its changes in turn, and another one starts. The command waits for it, and
// the same switch goes through.
func serviceDiesAtEach(t *testing.T, first int) {
	h := startHubs(t)
	whole := &life{}
	s := h.copied(t)
	s.replaceService(whole)
	require.NoError(t, s.move(&life{}).Switch(t.Context()))
	s.requireOnTheNewServers()
	running := make(chan struct{}, 8)
	for n := first; n <= len(whole.changes); n += 2 {
		t.Run(fmt.Sprintf("after change %d", n), func(t *testing.T) {
			t.Parallel()
			running <- struct{}{}
			defer func() { <-running }()
			s, l := h.copied(t), &life{dieAt: n}
			died := s.replaceService(l)
			began := time.Now()
			require.NoError(t, s.switchWith(s.move(&life{}), died))
			if !l.over() {
				t.Skipf("this switch needed only %d changes", len(l.changes))
			}
			t.Logf("it died after %s, and the switch took %s", l.changes[n-1], time.Since(began))
			s.requireOnTheNewServers()
		})
	}
}

// The pod of the service dies while the stores take nothing, or while the new ones open, and no other one starts. The
// command gives up with the code that has it started again, and with the service back the next one ends the switch.
func TestASwitchWithoutItsServiceIsNotOver(t *testing.T) {
	h := startHubs(t)
	for name, act := range map[string]string{"while the stores take nothing": "old STREAM.UPDATE.", "while the new stores open": "new STREAM.UPDATE."} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, whole := h.copied(t), &life{}
			s.replaceService(whole)
			require.NoError(t, s.move(&life{}).Switch(t.Context()))
			at := 0
			for i, change := range whole.changes {
				if at == 0 && change[:len(act)] == act || act[:3] == "new" && change[:3] == "new" {
					at = i + 1
				}
			}
			if act[:3] == "new" {
				at -= len(s.stores) - 2
			}
			s = h.copied(t)
			l := &life{dieAt: at}
			s.replaceService(l)
			m := s.move(&life{})
			m.Limit, m.ServiceGone = 4*time.Second, 2*time.Second
			err := m.Switch(t.Context())
			require.Error(t, err)
			require.Equal(t, 3, exitCode("switch", err), err)
			require.True(t, l.over())
			t.Logf("the service died after %s: %v", l.changes[at-1], err)
			s.serve(&life{})
			if err := s.move(&life{}).Switch(t.Context()); err != nil {
				require.Equal(t, 1, exitCode("switch", err), err)
				s.requireOnTheOldServers()
				return
			}
			s.requireOnTheNewServers()
		})
	}
}

// A command in disorder, or a hand with its token, asks for anything at any time while programs write. Whatever the
// service does, it loses no message that a program knows to be stored.
func TestNoOrderOfRequestsLosesAMessage(t *testing.T) {
	h := startHubs(t)
	acts := []string{actMirror, actReaders, actDrop, actOldHold, actPromote, actPlace, actOpen, actHold, actOldOpen}
	for seed := range uint64(6) {
		t.Run(fmt.Sprint("order ", seed), func(t *testing.T) {
			t.Parallel()
			s := h.copied(t)
			m, order := s.move(&life{}), rand.New(rand.NewPCG(seed, 0))
			for end := time.Now().Add(8 * time.Second); time.Now().Before(end); {
				store, act := m.Stores[order.IntN(len(m.Stores))], acts[order.IntN(len(acts))]
				asking, cancel := context.WithTimeout(t.Context(), time.Duration(order.IntN(1000))*time.Millisecond)
				_, err := askOnce(asking, store.To, requestsAbout(store.Stream)+act)
				cancel()
				if refused := (*apiError)(nil); errors.As(err, &refused) {
					require.Contains(t, []int{http.StatusConflict, http.StatusServiceUnavailable}, refused.Code, "%s %s: %v", store.Stream, act, err)
				}
			}
			s.settled(m)
		})
	}
}

func (s *scene) settled(m *Move) {
	s.t.Helper()
	pairs, err := m.look(s.t.Context())
	require.NoError(s.t, err)
	for _, p := range pairs {
		s.t.Logf("%s: the old one is held: %v, the new one %s", p.Stream, p.oldHeld(), p.at())
	}
	err = m.Back(s.t.Context())
	s.t.Logf("the way back: %v", err)
	if s.toNew.Load() {
		s.requireOnTheNewServers()
		return
	}
	s.requireOnTheOldServers()
}
