package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type retainedWaitEnd struct {
	endedAt   *time.Time
	cause, by string
}

// TestTheWaitsOfTwoLiveLaunchesEndOnlyAtTheirTimeOrByTheirOwnExactNewsWithOneWakeEach runs one issue on
// the daemon with its controlled runtime, a test clock and a scratch Dispatch, with two live tester
// launches, ci and other. Through the declared wait route, ci waits until 30 seconds ahead and other
// until a minute ago, each on a text that holds a slash and shares its start with the other's; each
// declaration is taken for its own launch. The overdue wait is delivered at once while the 30-second
// wait stands, and that wait is delivered when the clock reaches its time, not before. Both launches
// then wait an hour. News from ci that names no wait, a prefix of its wait's id, or that id with a
// slash and more after it, and news from other that names ci's wait, each end nothing, leave both
// waits open and deliver nothing. ci's news of its exact wait ends that wait alone; its replay and
// other's news of the ended wait end nothing more. An open wait retained from an imported run of ci's
// claim, whose id holds slashes, then ends on ci's news of its whole id alone, once across replays,
// and queues no wake. When the clock passes the hour, other's wait is delivered once and ci's ended
// wait delivers nothing. After every step the test counts each wait's wakes for its session, attempt,
// launch and id: its ends by news in Dispatch, or in the retained run, and its deliveries to the
// session. The count is zero after news that is not the wait's own whole id from its own launch, one
// after its exact news or its time, and still one after every replay.
func TestTheWaitsOfTwoLiveLaunchesEndOnlyAtTheirTimeOrByTheirOwnExactNewsWithOneWakeEach(t *testing.T) {
	t.Parallel()
	clock := new(hourClock)
	w := newAcceptedTaskWaitsWithClock(t, clock.Now, "ci", "other")
	now := clock.Now().UTC().Truncate(time.Microsecond)
	soon := w.declare("ci", "checks/ci: the build of the change", now.Add(30*time.Second))
	overdue := w.declare("other", "checks/ci: the build of the other change", now.Add(-time.Minute))
	if span := soon.WakeAt.Sub(soon.DeclaredAt); span <= 0 || span >= time.Minute {
		t.Fatalf("ci's wait spans %s from its declaration, want a deadline ahead by less than a minute", span)
	}
	if !overdue.WakeAt.Before(overdue.DeclaredAt) {
		t.Fatalf("other's wait %+v did not keep its deadline before its declaration", overdue)
	}
	w.noDelivery()
	wakes := w.wakeCounter()
	wakes.live(overdue, 0)
	wakes.live(soon, 0)
	w.applyTimer(overdue)
	wakes.live(overdue, 1)
	wakes.live(soon, 0)
	w.standing(soon)
	w.noDelivery()
	clock.pass(max(0, soon.WakeAt.Sub(clock.Now())))
	w.applyTimer(soon)
	wakes.live(soon, 1)
	wakes.live(overdue, 1)
	w.noDelivery()

	later := clock.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	first := w.declare("ci", "checks/ci: the rerun of the change", later)
	second := w.declare("other", "checks/ci: the rerun of the other change", later.Add(time.Second))
	bothOpen := func() {
		t.Helper()
		w.standing(first)
		w.standing(second)
		w.noDelivery()
		wakes.live(first, 0)
		wakes.live(second, 0)
	}
	for _, news := range []struct{ worker, id string }{
		{"ci", "checks"}, {"ci", first.ID[:8]}, {"other", first.ID}, {"ci", first.ID + "/ci"}, {"ci", "checks/ci"},
	} {
		w.news(news.worker, news.id, false)
		bothOpen()
	}
	w.news("ci", first.ID, true)
	w.endedByNews(first)
	wakes.live(first, 1)
	wakes.live(second, 0)
	ended := w.read(first.ID)
	w.standing(second)
	w.noDelivery()
	for _, worker := range []string{"ci", "other", "ci"} {
		w.news(worker, first.ID, false)
		if got := w.read(first.ID); !sameTaskWait(got, ended) {
			t.Fatalf("news from %s for the ended wait %s changed it from %+v to %+v", worker, first.ID, ended, got)
		}
		wakes.live(first, 1)
		wakes.live(second, 0)
		w.standing(second)
		w.noDelivery()
	}

	const retained = "checks/ci/the-imported-result"
	w.seedRetainedWait("ci", retained)
	for _, id := range []string{"checks/ci/another-result", "checks/ci", retained + "/more"} {
		w.news("ci", id, false)
		if end := w.retainedEnd(retained); end.endedAt != nil {
			t.Fatalf("news of %q ended the retained wait %q: %+v", id, retained, end)
		}
		wakes.retained("ci", retained, 0)
		w.noRetainedWake(retained)
		w.standing(second)
		w.noDelivery()
	}
	w.news("ci", retained, true)
	end := w.retainedEnd(retained)
	if end.endedAt == nil || end.cause != "news reached the session" || end.by != "news:"+retained {
		t.Fatalf("the retained wait after the news of its whole id is %+v, want it ended by that news", end)
	}
	wakes.retained("ci", retained, 1)
	for range 2 {
		w.news("ci", retained, false)
		if again := w.retainedEnd(retained); again.endedAt == nil || !again.endedAt.Equal(*end.endedAt) || again.by != end.by {
			t.Fatalf("a replay of the news of %q changed its end from %+v to %+v", retained, end, again)
		}
		wakes.retained("ci", retained, 1)
		w.noRetainedWake(retained)
		w.standing(second)
		w.noDelivery()
	}

	clock.pass(max(0, second.WakeAt.Sub(clock.Now())))
	w.applyTimer(second)
	w.timerFinished(first)
	if got := w.read(first.ID); !sameTaskWait(got, ended) {
		t.Fatalf("the time of ci's ended wait %s changed it from %+v to %+v", first.ID, ended, got)
	}
	wakes.live(second, 1)
	wakes.live(first, 1)
	w.noDelivery()
}

func sameTaskWait(a, b report.TaskWait) bool {
	if (a.EndedAt == nil) != (b.EndedAt == nil) || a.EndedAt != nil && !a.EndedAt.Equal(*b.EndedAt) ||
		(a.OwnJob == nil) != (b.OwnJob == nil) || a.OwnJob != nil && *a.OwnJob != *b.OwnJob {
		return false
	}
	a.EndedAt, b.EndedAt, a.OwnJob, b.OwnJob = nil, nil, nil, nil
	return a == b
}

func (w *acceptedTaskWaits) seedRetainedWait(worker, id string) {
	t := w.t
	t.Helper()
	held := w.workers[worker].launch
	var generation int64
	var project string
	if err := w.pool.QueryRow(t.Context(), `select generation, project from issues where key = $1`, w.issue).Scan(&generation, &project); err != nil {
		t.Fatalf("read the issue %s: %v", w.issue, err)
	}
	if _, err := w.pool.Exec(t.Context(), `insert into step_starts (issue,generation,task,kind,attempt,claim,started_at,run,entry,branch,role,declared_wait)
		values ($1,$2,'default','step',row(1,1)::retained_attempt,$3,now(),'open',1,$4,'tester',
			jsonb_build_object('id', $5::text, 'session', $6::text, 'waitingOn', 'checks/ci: the imported result',
				'wakeAt', now() + interval '1 hour', 'declaredAt', now(), 'takenEntry', 1))`,
		w.issue, generation, string(held.Claim), claim.IssueBranch(w.issue), id, held.Session); err != nil {
		t.Fatalf("seed the retained run of %s: %v", held.Claim, err)
	}
	if _, err := w.pool.Exec(t.Context(), `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, imported_at)
		values ($1, $2, gen_random_uuid(), $3, '[]',
			jsonb_build_object('runs', jsonb_build_array(jsonb_build_object('claim', $4::text, 'run', 'open',
				'declared_wait', jsonb_build_object('id', $5::text, 'session', $6::text)))), now())`,
		w.issue, project, generation, string(held.Claim), id, held.Session); err != nil {
		t.Fatalf("seed the import of %s: %v", w.issue, err)
	}
}

func (w *acceptedTaskWaits) retainedEnd(id string) retainedWaitEnd {
	t := w.t
	t.Helper()
	var end retainedWaitEnd
	if err := w.pool.QueryRow(t.Context(), `select (declared_wait->>'endedAt')::timestamptz, coalesce(declared_wait->>'endCause', ''),
		coalesce(declared_wait->>'endedBy', '') from retained_runs where issue = $1 and declared_wait->>'id' = $2`,
		w.issue, id).Scan(&end.endedAt, &end.cause, &end.by); err != nil {
		t.Fatalf("read the retained wait %q: %v", id, err)
	}
	return end
}

func (w *acceptedTaskWaits) noRetainedWake(id string) {
	t := w.t
	t.Helper()
	var wakes int
	if err := w.pool.QueryRow(t.Context(), `select count(*) from outbox_written where issue = $1
		and (payload->>'waitId' = $2 or payload->>'id' = $2)`, w.issue, id).Scan(&wakes); err != nil {
		t.Fatal(err)
	}
	if wakes != 0 {
		t.Fatalf("the retained wait %q queued %d wakes or deadlines, want none", id, wakes)
	}
}

type waitWakeCounter struct {
	w        *acceptedTaskWaits
	dispatch *store.Pool
}

func (w *acceptedTaskWaits) wakeCounter() waitWakeCounter {
	return waitWakeCounter{w: w, dispatch: openGuardedPool(w.t, w.dispatchDB)}
}

func (c waitWakeCounter) sendsNaming(session, id string) int {
	c.w.sendsMu.Lock()
	defer c.w.sendsMu.Unlock()
	var sends int
	for _, message := range c.w.sends {
		if message.TargetSession == session && strings.Contains(message.Message, id) {
			sends++
		}
	}
	return sends
}

func (c waitWakeCounter) live(wait report.TaskWait, want int) {
	t := c.w.t
	t.Helper()
	var byNews int
	if err := c.dispatch.QueryRow(t.Context(), `select count(*) from workflow_task_waits where issue_key = $1 and id = $2::uuid
		and attempt = $3::uuid and launch = $4 and session = $5 and ended_at is not null and end_reason = 'interrupted'`,
		c.w.issue, wait.ID, wait.Attempt, int64(wait.Launch), wait.Session).Scan(&byNews); err != nil {
		t.Fatalf("read the ends of wait %s: %v", wait.ID, err)
	}
	sends := c.sendsNaming(wait.Session, wait.ID)
	if byNews+sends != want {
		t.Fatalf("wait %s of session %s, attempt %s, launch %d has %d wakes (%d ends by news, %d deliveries to the session), want %d",
			wait.ID, wait.Session, wait.Attempt, wait.Launch, byNews+sends, byNews, sends, want)
	}
}

func (c waitWakeCounter) retained(worker, id string, want int) {
	t := c.w.t
	t.Helper()
	held := c.w.workers[worker].launch
	var byNews, queued int
	if err := c.w.pool.QueryRow(t.Context(), `select
		(select count(*) from retained_runs where issue = $1 and claim = $2 and declared_wait->>'id' = $3
			and declared_wait->>'session' = $4 and declared_wait->>'endedAt' is not null and declared_wait->>'endedBy' = 'news:' || $3),
		(select count(*) from outbox_written where issue = $1 and (payload->>'waitId' = $3 or payload->>'id' = $3))`,
		c.w.issue, string(held.Claim), id, held.Session).Scan(&byNews, &queued); err != nil {
		t.Fatalf("read the ends of the retained wait %q: %v", id, err)
	}
	sends := c.sendsNaming(held.Session, id)
	if byNews+queued+sends != want {
		t.Fatalf("the retained wait %q of session %s and claim %s has %d wakes (%d ends by news, %d queued, %d deliveries to the session), want %d",
			id, held.Session, held.Claim, byNews+queued+sends, byNews, queued, sends, want)
	}
}
