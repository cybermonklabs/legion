// What a declared wait's time and its id answer for (v-wait-acceptance of Verification v102),
// through the whole daemon over the real Dispatch of this package's tests (ownerStepsRig,
// owner_steps_rig_test.go), the fake runtime and a test clock (hourClock), with the production
// handlers, the wait reconciler among them, and the outbox's own lanes. Every walk of this file
// stands its issue in merging: the merger works its merge step, and the implementer the retro beside
// the merge, a run of its own. Each declaration is made through POST /legion/v1/claims/wait and
// each report of news through POST /legion/v1/claims/wait-news, with the secret the agent's
// registration issued.
//
// The outbox lists a row due on the wall clock and the workflow judges a wait's time on the test
// clock, so a walk parks a wait's timer by SQL once it has read when the route made it due, moves
// the test clock, and brings the timer due by SQL to run it at the moment it names
// (waitAcceptWalk.runTimer), as retroWaitWalk.timeComes and doneByChecksRig.wakeComesDue do.
package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// waitAcceptWalk is one walk of this file: the walk of the retro beside the merge
// (retroWaitWalk), its issue in merging, the retro's agent idle in the retro beside the merge, and
// the merger idle in its merge step once it has worked the task it was given.
type waitAcceptWalk struct {
	*retroWaitWalk
	merger *stepClaimant
}

// newWaitAcceptWalk is newRetroWaitWalk (its rig, test clock, outbox sweep, record of every outbox
// row written, and walk to the retro's agent taking the retro beside the merge), with the retro's
// agent's turn ended and the merger's task taken in a turn it ends.
func newWaitAcceptWalk(t *testing.T) *waitAcceptWalk {
	t.Helper()
	w := newRetroWaitWalk(t)
	w.agent.endTurn()
	merger := w.r.worker(claim.RoleMerger)
	if task := merger.take().Message; !strings.Contains(task, "Phase: merging.") {
		t.Fatalf("the merger's task = %q, want its task of the merging phase", task)
	}
	merger.endTurn()
	return &waitAcceptWalk{retroWaitWalk: w, merger: merger}
}

// declares is c's declaration of a wait on waitingOn until wakeAt through POST
// /legion/v1/claims/wait, which must answer 200 with the wait it recorded.
func (w *waitAcceptWalk) declares(c *stepClaimant, waitingOn string, wakeAt time.Time) api.WaitView {
	t := w.r.t
	t.Helper()
	status, body := w.r.d.request(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{ClaimToken: c.token, SessionID: c.session,
		Secret: c.secret, WaitingOn: waitingOn, WakeAt: wakeAt.Format(time.RFC3339Nano)}, false)
	if status != http.StatusOK {
		t.Fatalf("%s's declaration of a wait until %s = %d %s, want 200", c.token, wakeAt, status, body)
	}
	var answer api.WaitResponse
	if err := json.Unmarshal(body, &answer); err != nil || answer.Wait == nil || answer.Wait.ID == "" {
		t.Fatalf("decode %s's declaration from %s: %v", c.token, body, err)
	}
	return *answer.Wait
}

// news is c's report through POST /legion/v1/claims/wait-news that news reached its session about
// its wait id, which must answer 200.
func (w *waitAcceptWalk) news(c *stepClaimant, id string) api.WaitNewsResponse {
	t := w.r.t
	t.Helper()
	status, body := w.r.d.request(http.MethodPost, "/legion/v1/claims/wait-news", api.WaitNewsRequest{ClaimToken: c.token, SessionID: c.session,
		Secret: c.secret, WaitID: id}, false)
	if status != http.StatusOK {
		t.Fatalf("%s's news of the wait %q = %d %s, want 200", c.token, id, status, body)
	}
	var answer api.WaitNewsResponse
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode %s's news of the wait %q from %s: %v", c.token, id, body, err)
	}
	return answer
}

// owedWait is the standing wait c's owed answer names (POST /legion/v1/claims/owed), nil for none.
func (w *waitAcceptWalk) owedWait(c *stepClaimant) *api.WaitView {
	t := w.r.t
	t.Helper()
	status, body := w.r.d.request(http.MethodPost, "/legion/v1/claims/owed", api.OwedRequest{ClaimToken: c.token, SessionID: c.session,
		Secret: c.secret}, false)
	if status != http.StatusOK {
		t.Fatalf("%s's owed answer = %d %s, want 200", c.token, status, body)
	}
	var told api.OwedResponse
	if err := json.Unmarshal(body, &told); err != nil {
		t.Fatalf("decode %s's owed answer from %s: %v", c.token, body, err)
	}
	return told.Wait
}

// storedAcceptWait is the run of the walk's issue that holds a declared wait, as step_starts holds
// it, and the wait's own fields.
type storedAcceptWait struct {
	kind, claim, mark  string
	wakeAt, declaredAt time.Time
	ended              bool
	endedAt            *time.Time
	cause, by          string
}

// stored is the run of the walk's issue whose declared wait is id.
func (w *waitAcceptWalk) stored(id string) storedAcceptWait {
	t := w.r.t
	t.Helper()
	var s storedAcceptWait
	if err := w.r.st.Pool().QueryRow(context.Background(), `select kind, claim, run, (declared_wait->>'wakeAt')::timestamptz,
		(declared_wait->>'declaredAt')::timestamptz, declared_wait ? 'endedAt', (declared_wait->>'endedAt')::timestamptz,
		coalesce(declared_wait->>'endCause', ''), coalesce(declared_wait->>'endedBy', '')
		from step_starts where issue = $1 and declared_wait->>'id' = $2`, w.r.key, id).
		Scan(&s.kind, &s.claim, &s.mark, &s.wakeAt, &s.declaredAt, &s.ended, &s.endedAt, &s.cause, &s.by); err != nil {
		t.Fatalf("read the run of wait %s of %s: %v", id, w.r.key, err)
	}
	return s
}

// seed writes the wait id on c's open run as the declaration writes it (workflow's waitDeclared):
// declared now on the test clock in c's session, taking the entry its run took, and its timer
// (wait_due) due at wakeAt.
func (w *waitAcceptWalk) seed(c *stepClaimant, id string, wakeAt time.Time) {
	t := w.r.t
	t.Helper()
	at := w.clock.Now().UTC().Truncate(time.Microsecond)
	if err := store.Transact(context.Background(), w.r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := w.r.records.RunOfClaim(ctx, tx, w.r.key, 1, c.token)
		if err != nil {
			return err
		}
		if !found || run.Mark != record.RunOpen {
			t.Fatalf("%s works %+v (found %t), want an open run of its own to seed %q on", c.token, run, found, id)
		}
		if err := w.r.records.PutRunWait(ctx, tx, run.Ref, c.token, record.RunWait{ID: id, WaitingOn: "the check " + id + " names",
			WakeAt: wakeAt, DeclaredAt: at, Session: c.session, TakenEntry: run.Entry.Entry}); err != nil {
			return err
		}
		row, err := record.NewOutboxRow(w.r.key, record.WaitDue{ID: id}, wakeAt)
		if err != nil {
			return err
		}
		return w.r.records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatalf("seed the wait %q on %s's run: %v", id, c.token, err)
	}
}

// timerWrittenDue is when the route or the seed wrote wait id's one timer due.
func (w *waitAcceptWalk) timerWrittenDue(id string) time.Time {
	t := w.r.t
	t.Helper()
	var timers int
	var due *time.Time
	if err := w.r.st.Pool().QueryRow(context.Background(), `select count(*), min(next_at) from outbox_written where issue = $1 and kind = $2 and payload->>'id' = $3`,
		w.r.key, string(record.OutboxKindWaitDue), id).
		Scan(&timers, &due); err != nil {
		t.Fatalf("read the timers written of wait %s: %v", id, err)
	}
	if timers != 1 || due == nil {
		t.Fatalf("the wait %s was written %d timers, want one", id, timers)
	}
	return *due
}

// parkTimer moves wait id's queued timer a day on, so the outbox, which lists rows by the wall
// clock, runs it only when the walk brings it due (runTimer). It must still be queued.
func (w *waitAcceptWalk) parkTimer(id string) {
	t := w.r.t
	t.Helper()
	tag, err := w.r.st.Pool().Exec(context.Background(), `update outbox set next_at = next_at + interval '1 day'
		where issue = $1 and kind = $2 and payload->>'id' = $3`, w.r.key, string(record.OutboxKindWaitDue), id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("park the timer of wait %s: %d rows, %v", id, tag.RowsAffected(), err)
	}
}

// runTimer sets the test clock to at and brings wait id's queued timer due on the wall clock, so
// the outbox runs it at its next sweep with the workflow reading at (the clock moves on with the
// wall clock from there, within the sweep).
func (w *waitAcceptWalk) runTimer(id string, at time.Time) {
	t := w.r.t
	t.Helper()
	w.clock.pass(at.Sub(w.clock.Now()))
	tag, err := w.r.st.Pool().Exec(context.Background(), `update outbox set next_at = now() where issue = $1 and kind = $2 and payload->>'id' = $3`,
		w.r.key, string(record.OutboxKindWaitDue), id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("bring the timer of wait %s due: %d rows, %v", id, tag.RowsAffected(), err)
	}
}

// waitTimeText is the line the task of the time of wait id opens with (workflow's waitDue).
func waitTimeText(id string) string { return "The time of your wait " + id + " came." }

// sentTimeTask drains the prompts c's pane holds and answers whether one of them is the task of
// the time of wait id.
func sentTimeTask(c *stepClaimant, id string) bool {
	sent := false
	for {
		select {
		case prompt := <-c.prompts:
			sent = sent || strings.Contains(prompt.Message, waitTimeText(id))
		default:
			return sent
		}
	}
}

// requireStands fails the test unless c's wait id stands after what happened: on c's run with no
// end, in c's owed answer, and with no start of its time written and no task of it sent.
func (w *waitAcceptWalk) requireStands(c *stepClaimant, id, after string) {
	t := w.r.t
	t.Helper()
	if s := w.stored(id); s.claim != string(c.token) || s.mark != string(record.RunOpen) || s.ended {
		t.Fatalf("after %s, the run of wait %s is %+v, want %s's open run with the wait standing", after, id, s, c.token)
	}
	if told := w.owedWait(c); told == nil || told.ID != id {
		t.Fatalf("after %s, %s's owed answer names the wait %+v, want %s", after, c.token, told, id)
	}
	if starts := w.writtenStarts(id); len(starts) != 0 {
		t.Fatalf("after %s, the daemon wrote the starts %v of the time of wait %s, want none", after, starts, id)
	}
	if sentTimeTask(c, id) {
		t.Fatalf("after %s, %s was sent the task of the time of wait %s, want nothing", after, c.token, id)
	}
}

// timeComes waits for wait id to end because its time came, by its timer, and for its time's one
// start, which reaches c's claim with the wait's next check, and brings that start due on the wall
// clock: the workflow wrote it due on the test clock (retroWaitWalk.startComesDue). c's pane must
// then be sent the task of that next check, and c's owed answer names no wait.
func (w *waitAcceptWalk) timeCame(c *stepClaimant, id string) {
	t := w.r.t
	t.Helper()
	var s storedAcceptWait
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
		s = w.stored(id)
		return s.ended
	}) || s.cause != "its time came" || s.by != "wait-due:"+id || s.claim != string(c.token) {
		t.Fatalf("the wait %s at its time = %+v, want %s's wait ended by its timer, its time came", id, s, c.token)
	}
	starts := w.writtenStarts(id)
	if len(starts) != 1 {
		t.Fatalf("the starts written for the time of wait %s = %v, want one", id, starts)
	}
	var start record.SuperviseRequest
	if err := json.Unmarshal([]byte(starts[0]), &start); err != nil {
		t.Fatalf("decode the start of the time of wait %s: %v", id, err)
	}
	if target, err := start.ClaimOf(w.r.project, w.r.key); err != nil || start.Op != "start" || target != c.token || !strings.Contains(start.Task, waitTimeText(id)) {
		t.Fatalf("the time of wait %s wrote the start %+v for %s (%v), want the start of its next check for %s", id, start, target, err, c.token)
	}
	if _, err := w.r.st.Pool().Exec(context.Background(), `update outbox set next_at = least(next_at, now()) where issue = $1 and kind = $2 and payload->>'waitId' = $3`,
		w.r.key, string(record.OutboxKindSupervise), id); err != nil {
		t.Fatalf("bring the start of wait %s due: %v", id, err)
	}
	var told []string
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
		select {
		case prompt := <-c.prompts:
			told = append(told, prompt.Message)
			return strings.Contains(prompt.Message, waitTimeText(id))
		default:
			return false
		}
	}) {
		t.Fatalf("%s was sent %q within %s of the time of wait %s, want its next check", c.token, told, stepRecordsWait, id)
	}
	if owed := w.owedWait(c); owed != nil {
		t.Fatalf("%s's owed answer names the wait %+v once the time of %s came, want none", c.token, owed, id)
	}
}

// The merger, in its merge step, declares through the daemon's own route a wait due 30 seconds
// after its declaration, under the minute an earlier release asked for. The route takes it for the
// merger's own run: 200, the wait stored on the merge run with the wake time it was given, and its
// timer written due at that time. Run 20 seconds after the declaration on the test clock, the timer
// finds the wait not yet due and the wait stands: no start of its time is written and nothing
// reaches the merger. (The test clock moves on with the wall clock, by a sweep at most, between the
// moment it is set and the timer's run, so the walk runs it ten seconds early rather than one.) At
// 31 seconds its timer ends the wait because its time came, and the start that time queues gives
// the merger the task of its next check.
func TestAWaitDueThirtySecondsAfterItsDeclarationIsTakenAndEndsAtItsTime(t *testing.T) {
	t.Parallel()
	w := newWaitAcceptWalk(t)
	wakeAt := time.Now().UTC().Add(30 * time.Second).Truncate(time.Microsecond)

	wait := w.declares(w.merger, "the CI run of the merge's head", wakeAt)

	if wait.Kind != record.PlaceMerge || wait.Claim != w.merger.token || !wait.WakeAt.Equal(wakeAt) || wait.WakeAt.Sub(wait.DeclaredAt) >= time.Minute {
		t.Fatalf("the merger's declaration answered %+v, want a wait on its merge run until %s, under a minute after its declaration", wait, wakeAt)
	}
	if s := w.stored(wait.ID); s.kind != record.PlaceMerge || s.claim != string(w.merger.token) || s.mark != string(record.RunOpen) || s.ended ||
		!s.wakeAt.Equal(wakeAt) {
		t.Fatalf("the run of wait %s = %+v, want the merger's open merge run with the wait until %s standing", wait.ID, s, wakeAt)
	}
	if due := w.timerWrittenDue(wait.ID); !due.Equal(wakeAt) {
		t.Fatalf("the timer of wait %s was written due at %s, want its wake time %s", wait.ID, due, wakeAt)
	}
	w.parkTimer(wait.ID)
	w.requireStands(w.merger, wait.ID, "the declaration")

	w.runTimer(wait.ID, wait.DeclaredAt.Add(20*time.Second))
	pool := w.r.st.Pool()
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the early run of the timer of wait "+wait.ID, func() bool {
		var attempts int
		if err := pool.QueryRow(context.Background(), `select coalesce(max(attempts), 0) from outbox where issue = $1 and kind = $2 and payload->>'id' = $3`,
			w.r.key, string(record.OutboxKindWaitDue), wait.ID).Scan(&attempts); err != nil {
			t.Fatalf("read the timer of wait %s: %v", wait.ID, err)
		}
		return attempts > 0
	})
	w.parkTimer(wait.ID)
	w.requireStands(w.merger, wait.ID, "its timer's run 20 seconds after the declaration")

	w.runTimer(wait.ID, wait.DeclaredAt.Add(31*time.Second))
	w.timeCame(w.merger, wait.ID)
}

// The merger declares a wait whose wake time had passed a minute before the declaration. The route
// takes it for the merger's own run: 200, the wait stored with the wake time the merger named, and
// its timer written due at the declaration. With the test clock unmoved, the outbox runs the timer
// at once: the wait ends because its time came, and the start it queues gives the merger the task
// of its next check.
func TestAWaitWhoseTimeHadPassedIsTakenAndIsDueAtOnce(t *testing.T) {
	t.Parallel()
	w := newWaitAcceptWalk(t)
	wakeAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)

	wait := w.declares(w.merger, "the review that was due a minute ago", wakeAt)

	if wait.Kind != record.PlaceMerge || wait.Claim != w.merger.token || !wait.WakeAt.Equal(wakeAt) || !wait.WakeAt.Before(wait.DeclaredAt) {
		t.Fatalf("the merger's declaration answered %+v, want a wait on its merge run until %s, before its declaration", wait, wakeAt)
	}
	if due := w.timerWrittenDue(wait.ID); !due.Equal(wait.DeclaredAt) {
		t.Fatalf("the timer of wait %s was written due at %s, want the declaration %s: its wake time %s had passed", wait.ID, due, wait.DeclaredAt, wakeAt)
	}
	w.timeCame(w.merger, wait.ID)
	if s := w.stored(wait.ID); !s.wakeAt.Equal(wakeAt) || s.kind != record.PlaceMerge {
		t.Fatalf("the run of wait %s = %+v, want the merge run keeping the wake time %s the merger named", wait.ID, s, wakeAt)
	}
}

// A wait whose id holds a slash is matched by its whole id. The merger's current wait is
// news/for-a and the retro's agent's is due/for-b, each seeded on its own open run as the
// declaration writes it, timer and all. The merger's news of news, the part before the slash, and
// of news/for-a/x, the id and more, end nothing; its news of news/for-a ends exactly that wait. At
// the time of due/for-b its timer ends that wait because its time came, and the start it queues
// gives the retro's agent the task of its next check.
func TestNewsAndTheTimeOfAWaitWhoseIDHoldsASlashEndExactlyThatWait(t *testing.T) {
	t.Parallel()
	w := newWaitAcceptWalk(t)
	seeded := w.clock.Now().UTC().Truncate(time.Second)
	w.seed(w.merger, "news/for-a", seeded.Add(time.Hour))
	w.seed(w.agent, "due/for-b", seeded.Add(10*time.Minute))

	for _, id := range []string{"news", "news/for-a/x"} {
		if answer := w.news(w.merger, id); answer.Ended {
			t.Fatalf("the merger's news of %q = %+v, want no wait ended: no wait's whole id is %q", id, answer, id)
		}
		w.requireStands(w.merger, "news/for-a", "the merger's news of "+id)
	}
	if answer := w.news(w.merger, "news/for-a"); !answer.Ended {
		t.Fatalf("the merger's news of news/for-a = %+v, want its wait ended", answer)
	}
	if s := w.stored("news/for-a"); !s.ended || s.cause != "news reached the session" || s.by != "news:news/for-a" {
		t.Fatalf("the merger's wait after its news = %+v, want news/for-a ended by that news", s)
	}
	w.requireStands(w.agent, "due/for-b", "the merger's news of news/for-a")

	w.runTimer("due/for-b", seeded.Add(10*time.Minute+time.Second))
	w.timeCame(w.agent, "due/for-b")
	if starts := w.writtenStarts("news/for-a"); len(starts) != 0 {
		t.Fatalf("the daemon wrote the starts %v of the time of the merger's ended wait, want none", starts)
	}
}

// Two claims of one issue, the merger and the retro's agent, each with a current wait: the
// merger's 2-ci and the retro's agent's ci, a key that a read splitting at the last slash would
// take from 2/ci. The merger's news of 2/ci and of ci, the retro's agent's whole id, end nothing of
// the retro's agent's. The time of the merger's wait ends the merger's wait alone and queues and
// sends its task to the merger alone, and the merger's late news of its own 2-ci ends nothing.
// Through all of it the retro's agent's wait stands, with no start of its time written and nothing
// of it sent; then the retro's agent's own news of ci ends it: no report of the merger's spent the
// fact id of the retro's agent's report (waitNewsFactID's own test holds the fact id's shape).
func TestAnotherClaimsNewsAndTimeEndAndDeliverNothingOfAWaitTheirKeysCouldBeConfusedWith(t *testing.T) {
	t.Parallel()
	w := newWaitAcceptWalk(t)
	seeded := w.clock.Now().UTC().Truncate(time.Second)
	w.seed(w.merger, "2-ci", seeded.Add(10*time.Minute))
	w.seed(w.agent, "ci", seeded.Add(time.Hour))

	for _, id := range []string{"2/ci", "ci"} {
		if answer := w.news(w.merger, id); answer.Ended {
			t.Fatalf("the merger's news of %q = %+v, want no wait ended: the merger holds no wait %q", id, answer, id)
		}
		w.requireStands(w.agent, "ci", "the merger's news of "+id)
		w.requireStands(w.merger, "2-ci", "the merger's news of "+id)
	}

	w.runTimer("2-ci", seeded.Add(10*time.Minute+time.Second))
	w.timeCame(w.merger, "2-ci")
	w.requireStands(w.agent, "ci", "the time of the merger's wait")

	if answer := w.news(w.merger, "2-ci"); answer.Ended {
		t.Fatalf("the merger's late news of its own 2-ci = %+v, want nothing ended: its time ended it", answer)
	}
	w.requireStands(w.agent, "ci", "the merger's late news of 2-ci")

	if answer := w.news(w.agent, "ci"); !answer.Ended {
		t.Fatalf("the retro's agent's news of its own ci = %+v, want its wait ended", answer)
	}
	if s := w.stored("ci"); !s.ended || s.cause != "news reached the session" || s.by != "news:ci" || s.claim != string(w.agent.token) {
		t.Fatalf("the retro's agent's wait after its news = %+v, want ci ended by that news", s)
	}
}
