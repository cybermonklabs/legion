package stream

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestANewerProcessStillRefusedIsReportedOnce(t *testing.T) {
	clock := newLockOutClock()
	alerts, store, log := loadedAlerts(t, nil)
	h := startListener(t, harnessOptions{clock: clock, alerts: alerts, resolver: generations(map[string]uint64{testToken: 3, newerToken: 4, "third": 5})})
	older := h.connect(testToken)
	refuseNewer(t, h, newerToken)
	older.expect(shimwire.TypeShutdown)
	older.answerState(older.expect(shimwire.TypeNegotiateProtocol).(shimwire.NegotiateProtocol))
	clock.advance(5*time.Minute - time.Second)
	if lines := alertRecords(log); len(lines) != 0 {
		t.Fatalf("early alerts = %#v", lines)
	}
	if !daemonEndOpen(h.conn()) {
		t.Fatal("ended an older connection that answered")
	}
	clock.advance(time.Second)
	requireAlert(t, log, 1, 4, 3)
	refuseNewer(t, h, newerToken)
	clock.advance(5 * time.Minute)
	requireAlert(t, log, 1, 4, 3)
	alerts.Wait()
	if !store.has(lockOutLine()) {
		t.Fatal("store holds no line for the claim")
	}
	older.conn.Close()
	requireOlderClose(t, h)
	alerts.Wait()
	if store.has(lockOutLine()) {
		t.Fatal("older connection's close left its line in the store")
	}
	second := h.connect(newerToken)
	refuseNewer(t, h, "third")
	second.expect(shimwire.TypeShutdown)
	second.answerState(second.expect(shimwire.TypeNegotiateProtocol).(shimwire.NegotiateProtocol))
	clock.advance(5 * time.Minute)
	requireAlert(t, log, 2, 5, 4)
	alerts.Wait()
	if !store.has(lockOutLine()) {
		t.Fatal("second lock-out has no stored line")
	}
}

func alertRecords(log *logRecorder) []slog.Record {
	var records []slog.Record
	for _, record := range log.Records() {
		if strings.HasPrefix(record.Message, fleetalert.Prefix+": ") {
			records = append(records, record)
		}
	}
	return records
}

func requireAlert(t *testing.T, log *logRecorder, count int, newer, older uint64) {
	t.Helper()
	records := alertRecords(log)
	if len(records) != count {
		t.Fatalf("alert count = %d, want %d; log = %q", len(records), count, log.Lines())
	}
	record := records[count-1]
	if record.Level != slog.LevelError {
		t.Fatalf("alert level = %s", record.Level)
	}
	requireClaimAttrs(t, record, map[string]any{"claim": string(testClaim), "generation": newer, "boundGeneration": older})
	var word string
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == "case" {
			word = attr.Value.String()
		}
		return true
	})
	if word != "newer_process_refused" {
		t.Fatalf("alert case = %q", word)
	}
}

type lockOutClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*lockOutTimer
}

type lockOutTimer struct {
	clock   *lockOutClock
	at      time.Time
	fire    func()
	stopped bool
}

func newLockOutClock() *lockOutClock {
	return &lockOutClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}
func (c *lockOutClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *lockOutClock) AfterFunc(d time.Duration, f func()) Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	timer := &lockOutTimer{clock: c, at: c.now.Add(d), fire: f}
	c.timers = append(c.timers, timer)
	return timer
}
func (t *lockOutTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	was := !t.stopped
	t.stopped = true
	return was
}
func (c *lockOutClock) awaitTimers(t *testing.T, n int) {
	t.Helper()
	testwait.WithinPolling(t, wait, testwait.Poll, fmt.Sprintf("%d lock-out timers", n), func() bool { c.mu.Lock(); defer c.mu.Unlock(); return len(c.timers) >= n })
}
func (c *lockOutClock) active() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, timer := range c.timers {
		if !timer.stopped {
			n++
		}
	}
	return n
}
func (c *lockOutClock) reportCallback(t *testing.T) func() {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := len(c.timers) - 1; i >= 0; i-- {
		if c.timers[i].at.Equal(c.now.Add(5 * time.Minute)) {
			return c.timers[i].fire
		}
	}
	t.Fatal("no report callback armed")
	return nil
}
func (c *lockOutClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due []func()
	for _, timer := range c.timers {
		if !timer.stopped && !timer.at.After(c.now) {
			timer.stopped = true
			due = append(due, timer.fire)
		}
	}
	c.mu.Unlock()
	for _, fire := range due {
		fire()
	}
}
