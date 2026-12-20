package stream

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type alertLines struct {
	mu        sync.Mutex
	open      map[fleetalert.Line]bool
	failFirst bool
	puts      int
}

func (s *alertLines) OpenLines(context.Context) ([]fleetalert.Line, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var lines []fleetalert.Line
	for line := range s.open {
		lines = append(lines, line)
	}
	return lines, nil
}
func (s *alertLines) PutLine(_ context.Context, line fleetalert.Line) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.puts++
	if s.failFirst && s.puts == 1 {
		return errors.New("store refused the first line")
	}
	s.open[line] = true
	return nil
}
func (s *alertLines) DeleteLine(_ context.Context, line fleetalert.Line) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.open, line)
	return nil
}
func (s *alertLines) has(line fleetalert.Line) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.open[line]
}
func (s *alertLines) putCount() int { s.mu.Lock(); defer s.mu.Unlock(); return s.puts }
func lockOutLine() fleetalert.Line {
	return fleetalert.Line{Word: "newer_process_refused", Claim: string(testClaim)}
}
func loadedAlerts(t *testing.T, store *alertLines) (*fleetalert.Writer, *alertLines, *logRecorder) {
	t.Helper()
	if store == nil {
		store = &alertLines{open: map[fleetalert.Line]bool{}}
	}
	log := &logRecorder{}
	writer := fleetalert.New(slog.New(log), "acme")
	if err := writer.Load(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(writer.Wait)
	return writer, store, log
}
func answeringLockOut(t *testing.T, h *harness, olderToken, newerToken string) *peer {
	t.Helper()
	older := h.connect(olderToken)
	refuseNewer(t, h, newerToken)
	older.expect(shimwire.TypeShutdown)
	older.answerState(older.expect(shimwire.TypeNegotiateProtocol).(shimwire.NegotiateProtocol))
	return older
}

func TestAReportTheStoreDidNotKeepIsKeptAtTheNextRefusedHello(t *testing.T) {
	clock := newLockOutClock()
	alerts, store, log := loadedAlerts(t, &alertLines{open: map[fleetalert.Line]bool{}, failFirst: true})
	h := startListener(t, harnessOptions{clock: clock, alerts: alerts, resolver: generations(map[string]uint64{testToken: 3, newerToken: 4})})
	answeringLockOut(t, h, testToken, newerToken)
	clock.advance(5 * time.Minute)
	alerts.Wait()
	if store.has(lockOutLine()) || store.putCount() != 1 {
		t.Fatalf("first refused store write: held=%t puts=%d", store.has(lockOutLine()), store.putCount())
	}
	refuseNewer(t, h, newerToken)
	alerts.Wait()
	if !store.has(lockOutLine()) || store.putCount() != 2 {
		t.Fatalf("next hello did not keep the line: held=%t puts=%d", store.has(lockOutLine()), store.putCount())
	}
	requireAlert(t, log, 1, 4, 3)
}

func TestAReportThatFiresAfterTheLockOutEndedWritesNoLine(t *testing.T) {
	clock := newLockOutClock()
	alerts, store, log := loadedAlerts(t, nil)
	h := startListener(t, harnessOptions{clock: clock, alerts: alerts, resolver: generations(map[string]uint64{testToken: 3, newerToken: 4})})
	older := answeringLockOut(t, h, testToken, newerToken)
	fire := clock.reportCallback(t)
	older.conn.Close()
	requireOlderClose(t, h)
	fire()
	alerts.Wait()
	if records := alertRecords(log); len(records) != 0 || store.has(lockOutLine()) {
		t.Fatalf("ended lock-out reported: %q", log.Lines())
	}
	if out, ok := h.listener.LockedOut(testClaim); ok {
		t.Fatalf("ended lock-out = %#v", out)
	}
}

func TestAnEarlierLockOutTimerCannotReportItsSuccessor(t *testing.T) {
	clock := newLockOutClock()
	alerts, store, log := loadedAlerts(t, nil)
	h := startListener(t, harnessOptions{clock: clock, alerts: alerts, resolver: generations(map[string]uint64{testToken: 3, newerToken: 4, "third": 5})})
	older := answeringLockOut(t, h, testToken, newerToken)
	fire := clock.reportCallback(t)
	older.conn.Close()
	requireOlderClose(t, h)
	clock.advance(time.Minute)
	answeringLockOut(t, h, newerToken, "third")
	fire()
	alerts.Wait()
	if len(alertRecords(log)) != 0 || store.has(lockOutLine()) {
		t.Fatalf("earlier timer reported its successor: %q", log.Lines())
	}
	h.listener.mu.Lock()
	reported := h.listener.lockOuts[testClaim].reported
	h.listener.mu.Unlock()
	if reported {
		t.Fatal("earlier timer marked its successor reported")
	}
	clock.advance(5*time.Minute - time.Second)
	if len(alertRecords(log)) != 0 {
		t.Fatalf("successor reported early: %q", log.Lines())
	}
	clock.advance(time.Second)
	requireAlert(t, log, 1, 5, 4)
}

func TestListenClosesEveryLockOutLineAnEarlierDaemonLeftOpen(t *testing.T) {
	other := fleetalert.Line{Word: "claim_unreachable", Claim: "another-claim"}
	alerts, store, log := loadedAlerts(t, &alertLines{open: map[fleetalert.Line]bool{lockOutLine(): true, other: true}})
	startListener(t, harnessOptions{alerts: alerts})
	alerts.Wait()
	if store.has(lockOutLine()) {
		t.Fatal("Listen left the previous daemon's lock-out line open")
	}
	if !store.has(other) {
		t.Fatal("Listen closed another case's line")
	}
	if !alerts.Open(fleetalert.NewerProcessRefused, string(testClaim), "generation", uint64(4), "boundGeneration", uint64(3)) {
		t.Fatal("next Open of the closed line wrote nothing")
	}
	requireAlert(t, log, 1, 4, 3)
}
