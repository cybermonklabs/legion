package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live/livetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func (s *moveStand) stored(t *testing.T) native.Transfer {
	t.Helper()
	m, err := s.JS.GetLastMsg("KV_"+native.TransfersBucket, "$KV."+native.TransfersBucket+"."+livetest.Session)
	if err != nil {
		t.Fatal(err)
	}
	record, err := native.DecodeTransfer(m.Data)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func TestProbeEachMissingRight(t *testing.T) {
	t.Parallel()
	for _, subject := range natsgrant.SessionMove().Publish {
		t.Run(subject, func(t *testing.T) {
			t.Parallel()
			s := newMoveStand(t, subject)
			s.Consumer(t, livetest.FixedName(t), 1, 1)
			for _, args := range [][]string{{"--check"}, nil} {
				before, sent := s.numbers(t), s.sent()
				m := s.start(t, args...)
				done := make(chan struct{})
				go func() {
					select {
					case <-done:
					case <-time.After(20 * time.Second):
						_ = m.command.Process.Kill()
					}
				}()
				result, progress, code := m.end(t)
				close(done)
				t.Logf("without %s, args %v: exit %d, numbers %v to %v, %d requests\nstdout:\n%sstderr:\n%s", subject, args, code, before, s.numbers(t), s.sent()-sent, result, progress)
			}
		})
	}
}

func TestProbeUnknownInAnOpenMove(t *testing.T) {
	t.Parallel()
	s := newMoveStand(t, "")
	name := livetest.FixedName(t)
	s.Consumer(t, name, 1, 1)
	run := s.start(t)
	testwait.Until(t, "the delete to be permitted", func() (native.Transfer, bool) {
		if s.numbers(t)[1] == 0 {
			return native.Transfer{}, false
		}
		record := s.stored(t)
		return record, record.Delete
	})
	s.signIn.Lock()
	s.signIn.Path = sessionmove.PathUnknown
	s.signIn.Unlock()
	if err := s.JS.DeleteConsumer(bus.Stream, name); err != nil {
		t.Fatal(err)
	}
	time.Sleep(13 * time.Second)
	if record := s.stored(t); record.State != native.TransferOpen {
		t.Errorf("while the path is unknown the record is %+v", record)
	}
	s.signIn.Lock()
	s.signIn.Path = string(native.SideNative)
	s.signIn.Unlock()
	result, progress, code := run.end(t)
	t.Logf("exit %d\n%s%s", code, progress, result)
	if record := s.stored(t); code != 0 || record.State != native.TransferClosed || record.Change.Side != native.SideNative {
		t.Errorf("the record is %+v", record)
	}
}

func TestProbeWrittenAnewNamesTheOldSide(t *testing.T) {
	t.Parallel()
	s := newMoveStand(t, "")
	s.damage(t)
	s.signIn.Offered = false
	result, progress, code := s.start(t, "--rewrite-record").end(t)
	record := s.stored(t)
	t.Logf("exit %d\n%s%s%+v", code, progress, result, record)
	if code != 0 || record.To != native.SideLegacy || record.Change != nil || record.State != native.TransferClosed {
		t.Errorf("the record is %+v", record)
	}
}
