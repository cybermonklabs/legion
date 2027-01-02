//go:build unix

package main

import (
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestZStoppedBeforeItsMove(t *testing.T) {
	b := newBatch(t)
	all := b.sessionsNamed(t, "stopped", 5)
	mailsAll := func(what string, count int) {
		t.Helper()
		for range count {
			for _, m := range all {
				if _, err := b.mails(m); err != nil {
					t.Fatal(err)
				}
			}
		}
		t.Logf("%d messages to each: %s", count, what)
	}
	heardAll := func(what string, from func(m *batchSession) (after uint64, heardFrom int)) {
		t.Helper()
		testwait.Until(t, what, func() (any, bool) {
			for _, m := range all {
				after, heardFrom := from(m)
				if missing, _, _, _ := m.divided(after, ^uint64(0), heardFrom); len(missing) > 0 {
					return missing, false
				}
			}
			return nil, true
		})
	}
	stops := func() {
		for _, m := range all {
			m.gone.Store(true)
			if m.sub != nil {
				_ = m.sub.Unsubscribe()
				m.sub = nil
			}
			m.old.Close()
			if m.native != nil {
				m.native.Close()
			}
		}
	}

	b.inPhase("before the stop")
	mailsAll("while they ran", 3)
	heardAll("each to get its first messages", func(*batchSession) (uint64, int) { return 0, 0 })
	testwait.Pause(3 * time.Second)
	last := map[*batchSession]uint64{}
	heard := map[*batchSession]int{}
	for _, m := range all {
		m.mu.Lock()
		last[m], heard[m] = m.seqs[len(m.seqs)-1], len(m.heard)
		m.mu.Unlock()
	}
	stops()
	mailsAll("while they were stopped, before the move", 2)
	testwait.Pause(2 * time.Second)
	b.inPhase("stopped, to native")
	b.moves("stopped, to native", "native", all, "native")
	mailsAll("while they were stopped, after the move", 2)
	for i, m := range all {
		start := b.start(t, m)
		m.places[1] = start.Seq
		t.Logf("%s: the last message that it confirmed is %d, and native starts after %d (%s)", m.id, last[m], start.Seq, start.Source)
		if start.Seq != last[m] || start.Source != native.StartSourceServer || len(start.Lost) > 0 {
			t.Errorf("%s: native starts at %+v, want it after %d", m.id, start, last[m])
		}
		token, path, err := b.tokenOf(t, m, i)
		if err != nil || path != "native" {
			t.Fatalf("%s comes back and is told %q: %v", m.id, path, err)
		}
		m.native = m.admitted(t, token, "native")
		if status, body := b.registers(m); status != http.StatusServiceUnavailable {
			t.Errorf("%s asks the listener and is answered %d %s", m.id, status, body)
		}
		if len(m.heard) != heard[m] {
			t.Errorf("%s: the old side delivered %d messages to nobody", m.id, len(m.heard)-heard[m])
		}
	}

	b.newSideHasServed(t, all)
	stops()
	mailsAll("while they were stopped, before the way back", 2)
	b.inPhase("stopped, to legacy")
	b.moves("stopped, to legacy", "legacy", all, "legacy")
	mailsAll("while they were stopped, after the way back", 2)
	var wait sync.WaitGroup
	for i, m := range all {
		wait.Go(func() {
			start := b.start(t, m)
			m.places[2] = start.Seq
			if start.Seq != m.finished || start.Source != native.StartSourceNewSide || len(start.Lost) > 0 {
				t.Errorf("%s: the old side starts at %+v, want it after %d", m.id, start, m.finished)
			}
			token, path, err := b.tokenOf(t, m, i)
			if err != nil || path != "legacy" {
				t.Errorf("%s comes back and is told %q: %v", m.id, path, err)
				return
			}
			m.old = m.admitted(t, token, "legacy")
			b.listens(t, m)
			testwait.Until(t, "the listener to serve "+m.id+" again", func() (string, bool) {
				status, body := b.registers(m)
				return body, status == http.StatusOK
			})
		})
	}
	wait.Wait()
	heardAll("each to get what came while it was away", func(m *batchSession) (uint64, int) { return m.places[2], heard[m] })
	mailsAll("once they were back", 1)
	heardAll("each to get what came then", func(m *batchSession) (uint64, int) { return m.places[2], heard[m] })
	testwait.Pause(2 * time.Second)
	b.divides("stopped, back on legacy", all, func(m *batchSession) (uint64, uint64, int) { return m.places[2], ^uint64(0), heard[m] })
	for _, m := range all {
		order := make([]int, 0, len(m.heard))
		for _, h := range m.heard {
			order = append(order, h.n)
		}
		t.Logf("%s: the old side delivered, in order, %v of %d messages; native had %d to %d", m.id, order, len(m.seqs), m.places[1]+1, m.finished)
	}
	b.report()
}

func TestZServedAndToldNative(t *testing.T) {
	seed, key := testnats.User(t)
	s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"), testnats.StaticUser{NKey: key, Publish: []string{">"}, Subscribe: []string{">"}})
	s.start(t, []string{offersNative})
	account := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(account, []byte(accountToken(t, s.cluster, s.key, listenerAccount)), 0o600); err != nil {
		t.Fatal(err)
	}
	side := s.startOldSide(t, seed, listenertest.Options{PublicURL: true, Env: []string{
		"ENVOY_AGENT_SECRETS_URL=http://" + s.brokers[0].Addr, "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + account,
	}})
	side.namesItsMoves(t, 1)
	moved := s.session(t, "ses_moved")
	moved.requireAdmittedOn(t, "legacy")
	s.move(t, moved.name, pathAsked{Transfer: moveID(1), From: "legacy", To: "native"})
	c := clientOfBothSides{s.session(t, "ses_d"), side}
	if answer := c.registration(t, sharedCredential(), c.name, c.follows()); answer.status != http.StatusOK || !c.hasAConsumer(t) {
		t.Fatalf("the registration with a shared token is answered %d %s", answer.status, answer.body)
	}
	told := c.requireTold(t, "native", moved.name)
	answer := c.comesToTheListener(t, told)
	t.Logf("RESULT its heartbeat is answered %d; consumer %t; stored %s", answer.status, c.hasAConsumer(t), c.stored(t, c.name))
	conn := c.admitted(t, told, "native")
	defer conn.Close()
	admitted := time.Now()
	t.Logf("RESULT right after the sign-in on native: consumer %t; stored %s", c.hasAConsumer(t), c.stored(t, c.name))
	for _, after := range []time.Duration{time.Second, 4 * time.Second, 7 * time.Second, 8 * time.Second, 10 * time.Second, 14 * time.Second, 21 * time.Second} {
		testwait.Pause(time.Until(admitted.Add(after)))
		answer = c.comesToTheListener(t, told)
		t.Logf("RESULT %s after the sign-in its heartbeat is answered %d %s; consumer %t", after, answer.status, answer.body, c.hasAConsumer(t))
	}
	if !answer.elsewhere() || c.hasAConsumer(t) {
		t.Errorf("both sides still serve the session 21 s after its sign-in on native: %d %s, consumer %t", answer.status, answer.body, c.hasAConsumer(t))
	}
}
