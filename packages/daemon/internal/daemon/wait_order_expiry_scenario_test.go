package daemon

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	expirySettle = 3 * time.Second
	expiryPoll   = 250 * time.Millisecond
)

type expiryCounts struct {
	deadlineNotices int
	taskNotices     int
	starts          int
	launches        int
}

func (c expiryCounts) String() string {
	return fmt.Sprintf("%d deadline messages, %d task messages, %d process starts, %d launches in Dispatch",
		c.deadlineNotices, c.taskNotices, c.starts, c.launches)
}

func (s *waitOrderStory) expiryCount(t *testing.T, wait string) expiryCounts {
	t.Helper()
	var c expiryCounts
	for _, delivery := range s.deliveries() {
		switch message := delivery.request.Message; {
		case wait != "" && strings.Contains(message, "The time of your wait "+wait+" came."):
			c.deadlineNotices++
		case strings.Contains(message, "A task of "+s.issue+" waits for you"):
			c.taskNotices++
		}
	}
	c.starts = s.starts()
	c.launches = len(keepsAttempt(t, s.client, s.issue, s.worker.launch.Attempt).Launches)
	return c
}

func (s *waitOrderStory) expiryLog(t *testing.T) {
	t.Helper()
	for _, delivery := range s.deliveries() {
		t.Logf("message to %s at %s: %.120q", delivery.request.TargetSession, delivery.at.Format(time.RFC3339), delivery.request.Message)
	}
}

func (s *waitOrderStory) expiryStays(t *testing.T, what string, wait string, want expiryCounts) {
	t.Helper()
	var got expiryCounts
	if testwait.Holds(expirySettle, expiryPoll, func() bool {
		got = s.expiryCount(t, wait)
		return got != want
	}) {
		s.expiryLog(t)
		t.Fatalf("%s: got %s, want %s", what, got, want)
	}
}

// expiryStaysNear is expiryStays where a restart may send the task message once more: a restarted daemon tells the
// live worker of its task again, and where a wait stands at its first notice pass, that message goes out only after
// taskNoticeRetry, so it can come within the hold or after it.
func (s *waitOrderStory) expiryStaysNear(t *testing.T, what string, wait string, want expiryCounts) {
	t.Helper()
	var got expiryCounts
	if testwait.Holds(expirySettle, expiryPoll, func() bool {
		got = s.expiryCount(t, wait)
		near := got
		if near.taskNotices == want.taskNotices+1 {
			near.taskNotices = want.taskNotices
		}
		return near != want
	}) {
		s.expiryLog(t)
		t.Fatalf("%s: got %s, want %s with at most one more task message", what, got, want)
	}
}

func (s *waitOrderStory) expiryReaches(t *testing.T, what, wait string, within time.Duration, want expiryCounts) {
	t.Helper()
	var got expiryCounts
	if !testwait.Holds(within, expiryPoll, func() bool {
		got = s.expiryCount(t, wait)
		return got == want
	}) {
		s.expiryLog(t)
		t.Fatalf("%s: got %s within %s, want %s", what, got, within, want)
	}
	s.expiryStays(t, what, wait, want)
}

// expiryPart runs steps on a fresh story once the worker's first task message went out, so that no step counts it.
func (s *waitOrderStory) expiryPart(t *testing.T, steps ...waitOrderStep) {
	t.Helper()
	want := s.expiryCount(t, "")
	want.taskNotices = 1
	s.expiryReaches(t, "before the first wait", "", taskNoticeRetry+4*taskNoticePace, want)
	s.steps(t, steps...)
}

func (s *waitOrderStory) expiryDrain() {
	for {
		select {
		case <-s.sent:
		default:
			return
		}
	}
}

func (s *waitOrderStory) expiryBegin(t *testing.T) func() {
	s.held.hold(s.issue, record.OutboxKindWaitDue)
	s.expiryDrain()
	return s.as(t)
}

func (s *waitOrderStory) expiryDeadline(after time.Duration) time.Time {
	return s.clock.Now().UTC().Add(after).Truncate(time.Microsecond)
}

func (s *waitOrderStory) expiryRestart(t *testing.T, between func()) {
	t.Helper()
	s.d.stop()
	if between != nil {
		between()
	}
	rebindHeldPorts(s.top, &s.cfg)
	next := startDaemonLoggingFor(s.top, t, s.cfg, s.options, quietLogger())
	next.storePool()
	s.mu.Lock()
	s.acceptedTaskWaits.d = next
	s.mu.Unlock()
	if s.architect.shim != nil {
		s.architect.shim = dialShim(s.top, s.mounted.address, s.architect.launch.BootToken)
	}
	if s.worker.shim != nil {
		s.worker.shim = dialShim(s.top, s.mounted.address, s.worker.spawn.BootToken)
	}
}

func (s *waitOrderStory) expiryLiveLaunch(t *testing.T) store.SavedTaskLaunch {
	t.Helper()
	current, found, err := s.mounted.store.LatestTaskLaunch(t.Context(), s.issue, s.worker.launch.Task, s.worker.launch.Attempt)
	if err != nil || !found || current.ProcessLocator == nil || current.Launch != s.worker.launch.Launch {
		t.Fatalf("read launch %d of task %s = %+v, %t, %v", s.worker.launch.Launch, s.task, current, found, err)
	}
	return current
}

func (s *waitOrderStory) expiryEndsWhileStopped(t *testing.T, current store.SavedTaskLaunch) {
	t.Helper()
	s.worker.launcher.stop(t)
	if err := s.rt.Stop(t.Context(), *current.ProcessLocator); err != nil {
		t.Fatalf("end the process of launch %d: %v", current.Launch, err)
	}
	_ = s.worker.shim.conn.Close()
	s.worker.shim = nil
	s.rt.Emit(runtime.Observation{Kind: runtime.Gone, Locator: *current.ProcessLocator, At: time.Now()})
}

func (s *waitOrderStory) expiryTold(t *testing.T, wait report.TaskWait) {
	t.Helper()
	got := testwait.ReceiveWithin(t, taskCutoverObservation, "the deadline message of wait "+wait.ID, "the deadline passed", s.sent)
	if got.request.TargetSession != wait.Session || !strings.Contains(got.request.Message, "The time of your wait "+wait.ID+" came.") {
		t.Fatalf("the deadline message %+v is not the one of wait %s to %s", got.request, wait.ID, wait.Session)
	}
	s.ended(wait, report.WaitEndDeadline)
	s.timerFinished(wait)
}

func (s *waitOrderStory) expiryDeclare(t *testing.T, reason string, wakeAt time.Time) report.TaskWait {
	t.Helper()
	l := s.worker.launcher
	l.idle(t)
	_, declared := l.declaringTurn(t, s.worker.launch, reason, wakeAt)
	var wait report.TaskWait
	testwait.Eventually(t, "Dispatch to hold wait "+declared.key+" of launch "+fmt.Sprint(s.worker.launch.Launch), func() bool {
		found := false
		wait, found = s.find(t, declared.key)
		return found && wait.Current && wait.Session == s.worker.session && wait.Launch == s.worker.launch.Launch && wait.WakeAt.Equal(wakeAt)
	})
	testwait.Eventually(t, "the daemon to queue the deadline of wait "+wait.ID, func() bool {
		var timers int
		if err := s.pool.QueryRow(t.Context(), `select count(*) from outbox_written
			where issue = $1 and kind = 'wait_due' and payload->>'id' = $2`, s.issue, wait.ID).Scan(&timers); err != nil {
			t.Fatal(err)
		}
		return timers == 1
	})
	l.idle(t)
	return wait
}

func (s *waitOrderStory) expiryLiveOnline(t *testing.T) {
	defer s.expiryBegin(t)()
	wait := s.expiryDeclare(t, "the first check run", s.expiryDeadline(30*time.Minute))
	before := s.expiryCount(t, wait.ID)
	s.clock.pass(31 * time.Minute)
	s.applyTimer(wait)
	want := before
	want.deadlineNotices = 1
	s.expiryStays(t, "after the wait of the live holder ran out", wait.ID, want)
}

func (s *waitOrderStory) expiryInterrupted(t *testing.T) {
	defer s.expiryBegin(t)()
	l := s.worker.launcher
	wait := s.expiryDeclare(t, "a review that the next turn makes moot", s.expiryDeadline(30*time.Minute))
	before := s.expiryCount(t, wait.ID)
	turn, done := l.turn(t, "Look at the review again.")
	defer done()
	testwait.Eventually(t, "the launcher to end turn "+turn, func() bool { return l.daemon.ran(turn) })
	l.idle(t)
	if !testwait.Holds(30*time.Second, expiryPoll, func() bool {
		got, _ := s.find(t, wait.ID)
		return !got.Current && got.EndReason == report.WaitEndInterrupted
	}) {
		got, _ := s.find(t, wait.ID)
		t.Fatalf("after turn %s Dispatch shows wait %+v, want it ended as interrupted", turn, got)
	}
	s.clock.pass(31 * time.Minute)
	s.held.release(s.issue)
	s.timerFinished(wait)
	s.expiryStays(t, "after the deadline of the interrupted wait", wait.ID, before)
	s.ended(wait, report.WaitEndInterrupted)
	s.noDelivery()
}

func (s *waitOrderStory) expiryHeldTaskMessage(t *testing.T) {
	defer s.expiryBegin(t)()
	born := time.Now()
	wait := s.expiryDeclare(t, "a check run that outlasts a daemon restart", s.expiryDeadline(30*time.Minute))
	t.Logf("TIMING declared %.1fs", time.Since(born).Seconds())
	defer func() { t.Logf("TIMING end %.1fs", time.Since(born).Seconds()) }()
	before := s.expiryCount(t, wait.ID)
	s.expiryLog(t)
	s.restartDaemon(t)
	t.Logf("TIMING restarted %.1fs", time.Since(born).Seconds())
	if testwait.Holds(2*taskNoticePace, expiryPoll, func() bool { return s.expiryCount(t, wait.ID) != before }) {
		s.expiryLog(t)
		t.Fatalf("while the wait stands after the restart: got %s, want %s", s.expiryCount(t, wait.ID), before)
	}
	s.standing(wait)
	s.clock.pass(31 * time.Minute)
	s.applyTimer(wait)
	testwait.WithinPolling(t, taskNoticeRetry+4*taskNoticePace, expiryPoll, "the held task message to go out after the wait ended", func() bool {
		return s.expiryCount(t, wait.ID).taskNotices > before.taskNotices
	})
	want := before
	t.Logf("TIMING notice %.1fs", time.Since(born).Seconds())
	want.deadlineNotices, want.taskNotices = 1, before.taskNotices+1
	s.expiryStays(t, "after the wait ended", wait.ID, want)
}

func (s *waitOrderStory) expiryLiveOffline(t *testing.T) {
	defer s.expiryBegin(t)()
	wait := s.expiryDeclare(t, "a check run that ends while the daemon is stopped", s.expiryDeadline(30*time.Minute))
	s.expiryRestart(t, func() {
		s.clock.pass(31 * time.Minute)
		s.held.release(s.issue)
	})
	before := s.expiryCount(t, wait.ID)
	s.expiryTold(t, wait)
	want := before
	want.deadlineNotices = 1
	s.expiryStaysNear(t, "after the daemon came back past the deadline of the live holder", wait.ID, want)
}

func (s *waitOrderStory) expiryUnreadOffline(t *testing.T) {
	defer s.expiryBegin(t)()
	id := uuid.NewString()
	var wait report.TaskWait
	s.expiryRestart(t, func() {
		declared, err := s.client.DeclareTaskWait(t.Context(), s.issue, id, report.TaskWaitDeclaration{
			TaskWaitProof: s.worker.launch.TaskWaitProof(), WaitingOn: "a build that finishes while the daemon is stopped",
			WakeAt: time.Now().UTC().Add(2 * time.Second).Truncate(time.Microsecond)})
		if err != nil || !declared.Current {
			t.Fatalf("declare wait %s in Dispatch while the daemon is stopped = %+v, %v", id, declared, err)
		}
		wait = s.read(id)
		var timers int
		if err := s.pool.QueryRow(t.Context(), `select count(*) from outbox_written where kind = 'wait_due' and payload->>'id' = $1`, id).Scan(&timers); err != nil || timers != 0 {
			t.Fatalf("the stopped daemon has %d deadline rows for wait %s (%v), want none", timers, id, err)
		}
		testwait.Eventually(t, "the deadline of wait "+id+" to pass while the daemon is stopped", func() bool {
			return time.Now().After(wait.WakeAt.Add(time.Second))
		})
		s.clock.pass(time.Minute)
		s.held.release(s.issue)
	})
	before := s.expiryCount(t, id)
	s.expiryTold(t, wait)
	want := before
	want.deadlineNotices = 1
	s.expiryStaysNear(t, "after the daemon came back past the deadline of a wait it had not read", id, want)
}

func (s *waitOrderStory) expiryExitOffline(t *testing.T) {
	defer s.expiryBegin(t)()
	wakeAt := time.Now().UTC().Add(5 * time.Second).Truncate(time.Microsecond)
	wait := s.expiryDeclare(t, "a deploy that outlives its agent", wakeAt)
	before := s.expiryCount(t, wait.ID)
	dead := s.expiryLiveLaunch(t)
	s.expiryRestart(t, func() {
		testwait.Eventually(t, "the deadline of wait "+wait.ID+" to pass while the daemon is stopped", func() bool {
			return time.Now().After(wakeAt.Add(time.Second))
		})
		s.expiryEndsWhileStopped(t, dead)
		s.held.release(s.issue)
	})
	s.ended(wait, report.WaitEndDeadline)
	s.timerFinished(wait)
	next := s.nextLaunch(t, dead)
	want := expiryCounts{taskNotices: before.taskNotices, starts: before.starts + 1, launches: before.launches + 1}
	s.expiryStays(t, "after the daemon came back past the deadline of a holder that had exited", wait.ID, want)
	s.worker = s.attachWorker(t, next, s.worker.launcher)
	s.restartDaemon(t)
	got := s.expiryCount(t, wait.ID)
	want.taskNotices = got.taskNotices
	s.expiryStays(t, "after one more restart with the successor attached", wait.ID, want)
	s.noDelivery()
}

func (s *waitOrderStory) expiryExitOnline(t *testing.T) {
	defer s.expiryBegin(t)()
	wait := s.expiryDeclare(t, "a release that outlives its agent", s.expiryDeadline(30*time.Minute))
	before := s.expiryCount(t, wait.ID)
	dead := s.killWorker(t)
	if testwait.Holds(expirySettle, expiryPoll, func() bool { return s.starts() != before.starts }) {
		t.Fatalf("while the wait of the exited holder stands: got %s, want %s", s.expiryCount(t, wait.ID), before)
	}
	s.standing(wait)
	s.clock.pass(31 * time.Minute)
	s.held.release(s.issue)
	s.ended(wait, report.WaitEndDeadline)
	s.timerFinished(wait)
	next := s.nextLaunch(t, dead)
	want := expiryCounts{taskNotices: before.taskNotices, starts: before.starts + 1, launches: before.launches + 1}
	s.expiryStays(t, "after the deadline of the wait of a holder that had exited", wait.ID, want)
	s.worker = s.attachWorker(t, next, s.worker.launcher)
	s.restartDaemon(t)
	got := s.expiryCount(t, wait.ID)
	want.taskNotices = got.taskNotices
	s.expiryStays(t, "after one more restart with the successor attached", wait.ID, want)
	s.noDelivery()
}
