// The retro beside the merge declares a wait on its own run (Spec v147 R34; the parallel retro's
// part of v-wait-acceptance, Verification v102), through the whole daemon over the real Dispatch of
// this package's tests (ownerStepsRig, owner_steps_rig_test.go), the fake runtime and a test clock
// (hourClock): the retro's agent declares through POST /legion/v1/claims/wait with its registration
// secret, and the wait is stored on the retro's own run, of kind retro, while the merger, another
// session, merges the task and the issue closes. Neither waits on it. The wait's time then reaches
// the retro's agent while its run is open, and a report of the retro before that time ends the wait
// with the run, and nothing is delivered.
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
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	// retroWaitAhead is how far ahead of the declaration the retro's agent names its next check,
	// on the test clock. It is past the one-minute minimum of the release before, so a refusal
	// of the case is the retro's and not the minimum's.
	retroWaitAhead = 10 * time.Minute
	// retroWaitingOn is what the retro's agent says it waits for.
	retroWaitingOn = "the deploy of the merge to finish before the retro reads its numbers"
	// retroWaitOutboxSweep is how often the rig's daemon sweeps its outbox lanes
	// (overrides.outboxSweep, outboxLease in production): the outbox lists a row due on the wall
	// clock, and the test makes the wait_due row due by SQL once the test clock is past the wait's
	// time (retroWaitWalk.timeComes), as doneByChecksRig.wakeComesDue does its wake, so the row
	// runs at the next sweep.
	retroWaitOutboxSweep = time.Second
)

// TestAParallelRetroWaitsOnItsOwnRun is the retro beside the merge declaring a wait while the
// merger merges its task. In both cases the route answers 200 and stores the wait on the retro's
// own run (its step_starts run of kind retro, of task a, under the implementer's claim) and on no
// run of the merger's.
//
// In the first case the retro's agent ends its turn with the retro open; the merger, another
// session, registers and takes its task of the merging phase, GitHub's merge of the pull request
// moves the issue on, and the issue closes, each within the walk's bound while the wait stands. At
// the wait's time on the test clock the retro's agent is sent the task that says its wait's time
// came, and the wait ends with the cause "its time came", the retro's run still open.
//
// In the second case the retro reports before the wait's time: the report ends the retro's run,
// and the wait ends with it ("run ended"). At the wait's time the timer finds no standing wait:
// no start naming the wait is written, and the retro's agent is sent nothing.
func TestAParallelRetroWaitsOnItsOwnRun(t *testing.T) {
	t.Parallel()
	t.Run("its time reaches the retro's agent after the merge and the close", func(t *testing.T) {
		t.Parallel()
		w := newRetroWaitWalk(t)
		wait := w.declare()
		w.agent.endTurn()

		merger := w.r.worker(claim.RoleMerger)
		if task := merger.take().Message; !strings.Contains(task, "Phase: merging.") {
			t.Fatalf("the merger's task while the retro's wait stands = %q, want its task of the merging phase", task)
		}
		w.r.merge()
		merger.endTurn()
		w.r.waitPhaseOf(w.r.key, phase.Done)
		after := w.storedWait(wait.ID)
		if after.ended || after.mark != string(record.RunOpen) {
			t.Fatalf("the retro's wait %s after the merge and the close of %s = %+v, want it standing on the retro's open run; the daemon's wait lines:\n%s",
				wait.ID, w.r.key, after, w.waitLines(wait.ID))
		}

		w.timeComes(wait)
		w.startComesDue(wait)
		want := "The time of your wait " + wait.ID + " came."
		var told []string
		if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
			select {
			case prompt := <-w.agent.prompts:
				told = append(told, prompt.Message)
				return strings.Contains(prompt.Message, want)
			default:
				return false
			}
		}) {
			t.Fatalf("the retro's agent was told %q within %s of its wait's time, want a task holding %q; the stored wait is %+v; the starts written for it: %s; the daemon's wait lines:\n%s",
				told, stepRecordsWait, want, w.storedWait(wait.ID), w.writtenStarts(wait.ID), w.waitLines(wait.ID))
		}
		if ended := w.storedWait(wait.ID); ended.mark != string(record.RunOpen) {
			t.Fatalf("the retro's run of wait %s at its time = %+v, want it still open", wait.ID, ended)
		}
	})
	t.Run("its retro's report before its time ends it and nothing is delivered", func(t *testing.T) {
		t.Parallel()
		w := newRetroWaitWalk(t)
		wait := w.declare()
		rating := stepRecordsRating
		if status, body := w.r.complete(w.agent, retroCompletionIn(phase.Merging, &rating)); status != http.StatusOK {
			t.Fatalf("the retro's report of %s = %d %s, want 200", w.r.key, status, body)
		}
		w.agent.endTurn()
		var ended storedRetroWait
		if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
			ended = w.storedWait(wait.ID)
			return ended.ended
		}) || ended.cause != "run ended" || ended.mark == string(record.RunOpen) {
			t.Fatalf("the retro's wait %s after the retro's report = %+v, want ended with the retro's run (run ended); the daemon's wait lines:\n%s",
				wait.ID, ended, w.waitLines(wait.ID))
		}

		w.timeComes(wait)
		pool := w.r.st.Pool()
		testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the wait_due row of wait "+wait.ID+" to finish", func() bool {
			var queued int
			if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'id' = $3`,
				w.r.key, string(record.OutboxKindWaitDue), wait.ID).Scan(&queued); err != nil {
				t.Fatalf("read the wait_due row of wait %s: %v", wait.ID, err)
			}
			return queued == 0
		})
		if starts := w.writtenStarts(wait.ID); len(starts) != 0 {
			t.Fatalf("the starts naming wait %s written after its retro reported = %v, want none", wait.ID, starts)
		}
		for {
			select {
			case prompt := <-w.agent.prompts:
				if strings.Contains(prompt.Message, "The time of your wait") {
					t.Fatalf("the retro's agent was told %q after its retro reported, want no wait time", prompt.Message)
				}
				continue
			default:
			}
			break
		}
	})
}

// retroWaitWalk is one walk of the retro beside the merge: the owner's rig on a test clock, and the
// implementer's claimant, the retro's agent, in the turn of the retro's task.
type retroWaitWalk struct {
	r     *ownerStepsRig
	clock *hourClock
	agent *stepClaimant
}

// newRetroWaitWalk walks an issue on the plan `implementer planner tester`
// (TestAStepThatReadsAPullRequestWaitsForAnImplementer's walk; the tester attests a's work, which
// register_plan needs) to the tester's pass, which moves it into merging, starts its merger and
// gives the implementer the retro beside the merge as a task of no phase, which the implementer
// takes. Every outbox row the database writes is recorded (recordOutboxWrites).
func newRetroWaitWalk(t *testing.T) *retroWaitWalk {
	t.Helper()
	clock := &hourClock{}
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{},
		func(r *ownerStepsRig) {
			r.clock = clock
			r.tune = func(o *overrides) { o.outboxSweep = retroWaitOutboxSweep }
		})
	recordOutboxWrites(t, r.st.Pool())
	r.givePlan("implementer", "planner", "tester")
	r.openGate(phase.Implementing)
	implementer := r.worker(claim.RoleImplementer)
	implementer.take()
	r.github.open("legion/"+r.key, r.number)
	r.finish(implementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}, phase.Planning)
	r.awaitLaunch(r.token(claim.RolePlanner))
	r.runStep("planner", answerPass, phase.Testing)
	r.runStep("tester", answerPass, phase.Merging)
	retroTaskOfTheMerge(t, "implementer", implementer.take().Message)
	return &retroWaitWalk{r: r, clock: clock, agent: implementer}
}

// declare is the retro's agent declaring its wait through the route, retroWaitAhead ahead on the
// test clock, and answers the wait the route answered: 200, on the retro's own run, stored there,
// and on no run of the merger's.
func (w *retroWaitWalk) declare() api.WaitView {
	t := w.r.t
	t.Helper()
	wakeAt := w.clock.Now().UTC().Add(retroWaitAhead).Truncate(time.Second)
	status, body := w.r.d.request(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{ClaimToken: w.agent.token, SessionID: w.agent.session,
		Secret: w.agent.secret, WaitingOn: retroWaitingOn, WakeAt: wakeAt.Format(time.RFC3339)}, false)
	if status != http.StatusOK {
		t.Fatalf("the declared wait of the retro's agent %s = %d %s, want 200 on the retro's own run; the daemon's wait lines:\n%s",
			w.agent.token, status, body, w.waitLines(""))
	}
	var answer api.WaitResponse
	if err := json.Unmarshal(body, &answer); err != nil || answer.Wait == nil {
		t.Fatalf("decode the declared wait of %s from %s: %v", w.agent.token, body, err)
	}
	got := *answer.Wait
	if got.Issue != w.r.key || got.Generation != 1 || got.Task != "a" || got.Kind != record.PlaceRetro || got.Claim != w.agent.token ||
		got.WaitingOn != retroWaitingOn || !got.WakeAt.Equal(wakeAt) {
		t.Fatalf("the declared wait of the retro's agent = %+v, want the wait until %s on run 1 of %s, task a, kind %s, claim %s",
			got, wakeAt, w.r.key, record.PlaceRetro, w.agent.token)
	}
	stored := w.storedWait(got.ID)
	if stored.kind != record.PlaceRetro || stored.task != "a" || stored.claim != string(w.agent.token) || stored.mark != string(record.RunOpen) || stored.ended {
		t.Fatalf("the stored run of wait %s = %+v, want the retro's open run of task a under %s with the wait standing", got.ID, stored, w.agent.token)
	}
	var onMerge int
	if err := w.r.st.Pool().QueryRow(context.Background(), `select count(*) from step_starts where issue = $1 and kind = $2 and declared_wait is not null`,
		w.r.key, record.PlaceMerge).Scan(&onMerge); err != nil {
		t.Fatalf("read the merger's runs of %s: %v", w.r.key, err)
	}
	if onMerge != 0 {
		t.Fatalf("%d merge runs of %s hold a declared wait, want none: the retro's wait is its own run's", onMerge, w.r.key)
	}
	return got
}

// timeComes moves the test clock past the wait's time and makes its wait_due row due on the wall
// clock, which the outbox lists rows by (retroWaitOutboxSweep). The row must still be queued, due
// at the wait's time, as doneByChecksRig.wakeComesDue reads its wake's row.
func (w *retroWaitWalk) timeComes(wait api.WaitView) {
	t := w.r.t
	t.Helper()
	if ahead := wait.WakeAt.Sub(w.clock.Now()); ahead >= 0 {
		w.clock.pass(ahead + time.Second)
	}
	pool := w.r.st.Pool()
	tag, err := pool.Exec(context.Background(), `update outbox set next_at = now() where issue = $1 and kind = $2 and payload->>'id' = $3 and next_at = $4`,
		w.r.key, string(record.OutboxKindWaitDue), wait.ID, wait.WakeAt)
	if err != nil || tag.RowsAffected() != 1 {
		var queued []time.Time
		if rows, err := pool.Query(context.Background(), `select next_at from outbox where issue = $1 and kind = $2 and payload->>'id' = $3`,
			w.r.key, string(record.OutboxKindWaitDue), wait.ID); err == nil {
			queued, _ = pgx.CollectRows(rows, pgx.RowTo[time.Time])
		}
		t.Fatalf("bring the wait_due row of wait %s, due at its time %s, due now: %d rows, %v; the queued rows of the wait are due at %v",
			wait.ID, wait.WakeAt.Format(time.RFC3339), tag.RowsAffected(), err, queued)
	}
}

// startComesDue waits for the wait's time to end it ("its time came") and makes the one start that
// time queued due on the wall clock too: the engine stamps the row due at its own clock, the test
// clock timeComes moved on, and the outbox lists rows by the wall clock, as pauseDaemonRig.makeDue
// reads the two. The end and the start are written in one fact.
func (w *retroWaitWalk) startComesDue(wait api.WaitView) {
	t := w.r.t
	t.Helper()
	var ended storedRetroWait
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
		ended = w.storedWait(wait.ID)
		return ended.ended
	}) || ended.cause != "its time came" {
		t.Fatalf("the retro's wait %s at its time = %+v, want ended by its time; the daemon's wait lines:\n%s", wait.ID, ended, w.waitLines(wait.ID))
	}
	if starts := w.writtenStarts(wait.ID); len(starts) != 1 {
		t.Fatalf("the starts written for wait %s at its time = %v, want one", wait.ID, starts)
	}
	if _, err := w.r.st.Pool().Exec(context.Background(), `update outbox set next_at = least(next_at, now()) where issue = $1 and kind = $2 and payload->>'waitId' = $3`,
		w.r.key, string(record.OutboxKindSupervise), wait.ID); err != nil {
		t.Fatalf("bring the start of wait %s due now: %v", wait.ID, err)
	}
}

// writtenStarts is the payload of each supervise row naming the wait id that the database wrote
// since the walk began (recordOutboxWrites), run or still queued.
func (w *retroWaitWalk) writtenStarts(id string) []string {
	t := w.r.t
	t.Helper()
	rows, err := w.r.st.Pool().Query(context.Background(), `select payload::text from outbox_written where issue = $1 and kind = $2 and payload->>'waitId' = $3 order by id`,
		w.r.key, string(record.OutboxKindSupervise), id)
	if err != nil {
		t.Fatalf("read the starts written for wait %s: %v", id, err)
	}
	starts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the starts written for wait %s: %v", id, err)
	}
	return starts
}

// storedRetroWait is the run that holds a declared wait, as step_starts holds it.
type storedRetroWait struct {
	kind, task, claim, mark string
	place, starts           int64
	ended                   bool
	cause, by               string
}

// storedWait is the run of the walk's issue whose declared wait is id.
func (w *retroWaitWalk) storedWait(id string) storedRetroWait {
	t := w.r.t
	t.Helper()
	var s storedRetroWait
	if err := w.r.st.Pool().QueryRow(context.Background(), `select kind, task, place, starts, claim, run, declared_wait ? 'endedAt',
		coalesce(declared_wait->>'endCause', ''), coalesce(declared_wait->>'endedBy', '')
		from step_starts where issue = $1 and declared_wait->>'id' = $2`, w.r.key, id).
		Scan(&s.kind, &s.task, &s.place, &s.starts, &s.claim, &s.mark, &s.ended, &s.cause, &s.by); err != nil {
		t.Fatalf("read the run of wait %s of %s: %v", id, w.r.key, err)
	}
	return s
}

// waitLines is each line of the daemon's own log about the retro agent's waits: the workflow's
// refusal and declaration of a wait (wait: refused, wait: declared), the route's own refusals, and
// the outbox's and the supervisor's lines of a wait-time start, those naming id where id is set.
// A wait's end is logged on the process's default logger (the workflow's endRunWait), so its cause
// is read from the stored wait (storedWait), which each failure names beside these lines.
func (w *retroWaitWalk) waitLines(id string) string {
	var lines []string
	for line := range strings.Lines(w.r.logs.String()) {
		var entry struct {
			Msg   string `json:"msg"`
			Claim string `json:"claim"`
			Wait  string `json:"wait"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil || !strings.Contains(entry.Msg, "wait") {
			continue
		}
		if entry.Claim == string(w.agent.token) || id != "" && entry.Wait == id {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	if len(lines) == 0 {
		return "(none)"
	}
	return strings.Join(lines, "\n")
}
