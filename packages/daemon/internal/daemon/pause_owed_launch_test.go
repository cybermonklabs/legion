package daemon

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func newPauseScopeRig(t *testing.T) *pauseDaemonRig {
	t.Helper()
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.WorkerWakesPerMinute = 0
		cfg.AdmissionCap = 8
	})
	r.o.orphanSweep = 200 * time.Millisecond
	return r
}

func (r *pauseDaemonRig) twoSweeps() {
	r.t.Helper()
	for range 2 {
		r.clock.advance(pauseRigOutboxSweep)
		r.awaitFullSweep()
	}
}

func (r *pauseDaemonRig) launchedInItsKeptSession(token claim.Token, when string, want int) {
	r.t.Helper()
	launched := r.rt.launchesOf(token)
	if len(launched) != want {
		r.t.Fatalf("%s %s was launched %d times, want %d", when, token, len(launched), want)
	}
	for _, launch := range launched {
		if !launch.resumed {
			r.t.Fatalf("%s %s was launched in a new session, want each launch to resume its kept session", when, token)
		}
	}
}

func (r *pauseDaemonRig) resumeAgainLaunchesNothing(token claim.Token, want int) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
	if status != http.StatusConflict || !strings.Contains(string(body), pause.CodeNotPaused) {
		r.t.Fatalf("a repeated resume = %d %s, want 409 %s", status, body, pause.CodeNotPaused)
	}
	r.twoSweeps()
	r.launchedInItsKeptSession(token, "after a repeated resume", want)
}

func (r *pauseDaemonRig) openOperatorPause() int64 {
	r.t.Helper()
	var id int64
	if err := r.pool.QueryRow(r.ctx, `insert into project_pauses (project, began_at, by_kind, reason)
		values ($1, $2, 'operator', $3) returning id`, r.cfg.Project, r.clock.Now().UTC(), pauseRigReason).Scan(&id); err != nil {
		r.t.Fatalf("open the operator's pause before the boot: %v", err)
	}
	return id
}

func (r *pauseDaemonRig) stoppedByThePause(pause int64, token claim.Token) bool {
	r.t.Helper()
	var owed bool
	r.eventually(fmt.Sprintf("pause %d's stop of %s to end as stopped", pause, token), func() bool {
		return r.count(`select count(*) from project_pause_stops where pause_id = $1 and claim = $2 and ended_as = 'stopped'`,
			pause, string(token)) == 1
	})
	if err := r.pool.QueryRow(r.ctx, `select launch_owed from project_pause_stops where pause_id = $1 and claim = $2 and ended_as = 'stopped'`,
		pause, string(token)).Scan(&owed); err != nil {
		r.t.Fatalf("read pause %d's stop of %s: %v", pause, token, err)
	}
	return owed
}

func TestAPauseStopOwesItsWorkerALaunchOnlyForAHeldLaunchAChargedDeathOrAnUnconfirmedTask(t *testing.T) {
	t.Parallel()
	task := func(confirmed bool) *supervise.Delivery {
		d := &supervise.Delivery{ID: "outbox:30", Task: "Carry the work on.", Generation: 1, QueuedAt: time.Now().UTC()}
		if confirmed {
			d.DeliveredAt, d.ConfirmedAt = d.QueuedAt, d.QueuedAt
		}
		return d
	}
	idle := func(r *pauseDaemonRig, issue string) supervise.Claim {
		return r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	}
	for _, tc := range []struct {
		name         string
		seed         func(r *pauseDaemonRig, issue string) supervise.Claim
		pausedAtBoot bool
		owed         bool
	}{
		{name: "a launch under way", owed: true, seed: func(r *pauseDaemonRig, issue string) supervise.Claim {
			return r.unfinished(issue, claim.RoleImplementer)
		}},
		{name: "a charged death", owed: true, pausedAtBoot: true, seed: func(r *pauseDaemonRig, issue string) supervise.Claim {
			c := idle(r, issue)
			c.DeathCharged = true
			return c
		}},
		{name: "control: the same worker with no charged death", pausedAtBoot: true, seed: idle},
		{name: "an unconfirmed pending task", owed: true, seed: func(r *pauseDaemonRig, issue string) supervise.Claim {
			c := idle(r, issue)
			c.Pending = task(false)
			return c
		}},
		{name: "control: a task taken and confirmed", seed: func(r *pauseDaemonRig, issue string) supervise.Claim {
			c := idle(r, issue)
			c.Pending = task(true)
			return c
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPauseScopeRig(t)
			issue := r.issue(1)
			worker := tc.seed(r, issue)
			r.seed(r.root(issue, phase.Implementing), worker)
			var pause int64
			if tc.pausedAtBoot {
				pause = r.openOperatorPause()
			}
			r.boot()
			if !tc.pausedAtBoot {
				r.eventually(fmt.Sprintf("%s to record a process", worker.Token), func() bool { return r.claim(worker.Token).Locator != nil })
				c := r.claim(worker.Token)
				if c.Locator == nil || c.DeathCharged || (c.Pending != nil) != (worker.Pending != nil) ||
					c.Pending != nil && c.Pending.ConfirmedAt.IsZero() != worker.Pending.ConfirmedAt.IsZero() {
					t.Fatalf("before the pause %s is %s with process %v, death charged %t and task %+v; want it up as seeded, with task %+v: the case's own premise",
						worker.Token, c.State, c.Locator != nil, c.DeathCharged, c.Pending, worker.Pending)
				}
				pause = r.pauseProject().ID
			}
			before := len(r.rt.launchesOf(worker.Token))
			r.awaitState(worker.Token, supervise.StateQueued, "the pause ends the worker's session")
			if owed := r.stoppedByThePause(pause, worker.Token); owed != tc.owed {
				t.Fatalf("pause %d's stop of %s owes a launch: %t, want %t", pause, worker.Token, owed, tc.owed)
			}
			r.twoSweeps()
			r.launchedInItsKeptSession(worker.Token, "under the pause", before)

			r.resumeProject()
			want := before
			if tc.owed {
				want++
				r.awaitLaunch(worker.Token, want)
			}
			r.twoSweeps()
			r.launchedInItsKeptSession(worker.Token, "after the authorized resume", want)
			c := r.claim(worker.Token)
			if c.Session != worker.Session {
				t.Fatalf("after the resume %s holds session %q, want its kept session %q", worker.Token, c.Session, worker.Session)
			}
			if !tc.owed && c.State != supervise.StateQueued {
				t.Fatalf("after the resume %s is %s, want it queued: its stop owed no launch", worker.Token, c.State)
			}
			r.resumeAgainLaunchesNothing(worker.Token, want)
		})
	}
}

// A worker whose launch the pause ends while it boots has a running process that the pause stops. Its stop ends in the
// claim's end transaction, which records the launch the pause owes it (store.OwePauseLaunchTx), and the stop line comes
// once that transaction commits: the line is the operator's record of the stop (docs/kubernetes/pausing-a-project.md).
func TestAPauseStopThatEndsABootingProcessLogsItsStopLine(t *testing.T) {
	t.Parallel()
	r := newPauseScopeRig(t)
	issue := r.issue(1)
	worker := r.unfinished(issue, claim.RoleImplementer)
	r.seed(r.root(issue, phase.Implementing), worker)
	r.boot()
	r.eventually(fmt.Sprintf("%s to record a process", worker.Token), func() bool { return r.claim(worker.Token).Locator != nil })
	if c := r.claim(worker.Token); c.State != supervise.StateLaunching && c.State != supervise.StateShimConnected || !c.ProcessEndedAt().IsZero() {
		t.Fatalf("before the pause %s is %s with its process ended at %v, want its launch booting: the case's own premise",
			worker.Token, c.State, c.ProcessEndedAt())
	}
	pause := r.pauseProject().ID
	r.awaitState(worker.Token, supervise.StateQueued, "the pause ends the worker's booting process")
	if !r.stoppedByThePause(pause, worker.Token) {
		t.Fatalf("pause %d's stop of %s owes no launch, want the launch it ended owed: the case's own premise", pause, worker.Token)
	}
	r.requireOneStopLine(worker.Token, issue, pause)
}

// requireOneStopLine waits for the stop line of the claim, lets two outbox sweeps pass, and requires exactly one line,
// naming the issue, the pause and the end stopped.
func (r *pauseDaemonRig) requireOneStopLine(token claim.Token, issue string, pause int64) {
	r.t.Helper()
	r.eventually(fmt.Sprintf("the stop line of %s", token), func() bool { return len(r.linesOf(pauseStoppedLine, token)) != 0 })
	r.twoSweeps()
	lines := r.linesOf(pauseStoppedLine, token)
	if len(lines) != 1 || lines[0]["issue"] != issue || lines[0]["pause"] != float64(pause) || lines[0]["end"] != "stopped" {
		r.t.Fatalf("the stop lines of %s = %v, want one line that names issue %s, pause %d and the end stopped", token, lines, issue, pause)
	}
}

type recordAfterTheResume struct {
	*projectPause
	appear func()
}

func (e recordAfterTheResume) Resumed(ctx context.Context, ended store.Pause, owed []store.PauseLaunch) {
	e.appear()
	e.projectPause.Resumed(ctx, ended, owed)
}

func TestTheResumeLaunchesAWorkerItsPauseOwesWhoseIssueHadNoRecordInTheResumesTransaction(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-301"
	r := newPauseRig(t)
	records := record.NewStore()
	later := podIssueRecord()
	later.Key, later.Tree = issue, issue
	effects := recordAfterTheResume{projectPause: r.pauses, appear: func() { putOutboxIssue(t, r.pool, records, later) }}
	var err error
	if r.pauses.service, err = pause.New(pause.Options{Store: r.st, Records: records, Project: "LEGION", Effects: effects, Log: quietLogger()}); err != nil {
		t.Fatal(err)
	}
	sup, rt := r.supervisor()
	onTheClaimsStore(sup, r.st, false)
	r.pauses.supervisor = sup
	if _, err := r.st.OpenTreeLifecycle(r.ctx, "legion", issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the unrecorded issue's tree: %v", err)
	}
	worker, err := r.st.AdmitClaim(r.ctx, supervise.Claim{Token: mustClaimToken(t, issue, claim.RoleImplementer),
		Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleImplementer,
		Generation: 1, ServingGeneration: 1, State: supervise.StateQueued, Session: "ses-implementer"})
	if err != nil {
		t.Fatalf("seed the worker's claim: %v", err)
	}
	if _, _, err := createPinnedForTest(t, sup, r.ctx, worker); err != nil {
		t.Fatalf("create the worker's machine: %v", err)
	}
	held := r.pauseLegion()
	if err := r.pauses.launchOwed(r.ctx, worker, held.ID, false, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("record that pause %d owes the worker its launch: %v", held.ID, err)
	}

	r.resume()

	starts := func() int { return len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")) }
	testwait.WithinPolling(t, testwait.Bounded(t, 10*time.Second, time.Second), testwait.Poll,
		"the launch the pause owes the worker whose issue had no record when the resume committed", func() bool { return starts() > 0 })
	if got := r.count(`select count(*) from outbox where kind = 'supervise' and issue = $1 and payload->>'op' = 'start'`, issue); got != 0 || starts() != 1 {
		t.Fatalf("the resume queued %d start rows of %s and the runtime started the worker %d times, want no row and one start: the resume's own read had no record of the issue",
			got, issue, starts())
	}
}

func TestATaskThatHoldsADecisionIsWrittenWithTheLaunchAPauseOwes(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t)
	architect, confirm, owed := taskThatHoldsADecision(t, r.st, "LEGION-301")
	held := r.pauseLegion()
	if err := r.pauses.launchOwed(r.ctx, architect, held.ID, false, confirm); err != nil {
		t.Fatalf("write the confirmation with the launch that pause %d owes: %v", held.ID, err)
	}
	var launches int
	if err := r.pool.QueryRow(r.ctx, "select count(*) from project_pause_stops where pause_id = $1 and claim = $2 and launch_owed", held.ID, string(architect.Token)).Scan(&launches); err != nil {
		t.Fatal(err)
	}
	if owed() != 0 || launches != 1 {
		t.Fatalf("the daemon still owes %d decisions and the pause %d launches, want no decision and one launch", owed(), launches)
	}
}

func TestAPauseStopWhoseEndCannotWriteTheClaimLeavesNoStopOwingALaunchOverALiveClaim(t *testing.T) {
	t.Parallel()
	r := newPauseScopeRig(t)
	issue := r.issue(1)
	worker := r.unfinished(issue, claim.RoleImplementer)
	r.seed(r.root(issue, phase.Implementing), worker)
	r.boot()
	r.eventually(fmt.Sprintf("%s to record a process", worker.Token), func() bool { return r.claim(worker.Token).Locator != nil })
	if _, err := r.pool.Exec(r.ctx, `create sequence end_writes_refused;
		create function refuse_the_end() returns trigger language plpgsql as $$
		begin
			if new.token = '`+string(worker.Token)+`' and new.state = 'queued' then
				perform nextval('end_writes_refused');
				raise exception 'the store cannot take the end of this claim now' using errcode = '40001';
			end if;
			return new;
		end $$;
		create trigger refuse_the_end before insert or update on claims for each row execute function refuse_the_end()`); err != nil {
		t.Fatalf("plant the refusal of the end's claim write: %v", err)
	}
	pause := r.pauseProject().ID
	refused := func() int {
		return r.count(`select case when is_called then last_value::int else 0 end from end_writes_refused`)
	}
	r.eventually("the end's claim write to be refused", func() bool { return refused() >= 1 })
	again := func() {
		r.t.Helper()
		before := refused()
		if err := r.machine(worker.Token).Handle(r.ctx, supervise.ResumePause{Claim: worker.Token, Pause: pause}); err != nil {
			t.Logf("the event that asks the machine to write its owed end answered %v", err)
		}
		t.Logf("the machine's next event wrote its owed end: refused writes %d -> %d", before, refused())
	}
	again()
	owingOverALiveClaim := `select count(*) from project_pause_stops s join claims c on c.token = s.claim
		where s.pause_id = $1 and s.claim = $2 and s.ended_as = 'stopped' and s.launch_owed and c.state <> 'queued'`
	if n := r.count(owingOverALiveClaim, pause, string(worker.Token)); n != 0 {
		t.Fatalf("after %d refused writes of the end, pause %d holds %d stops of %s that read stopped and owing while the stored claim is %q; want none: the record of the owed launch commits with the end or not at all",
			refused(), pause, n, worker.Token, r.storedState(worker.Token))
	}

	if _, err := r.pool.Exec(r.ctx, `drop trigger refuse_the_end on claims`); err != nil {
		t.Fatalf("lift the refusal: %v", err)
	}
	again()
	r.eventually(fmt.Sprintf("the end of %s and the launch pause %d owes it to commit", worker.Token, pause), func() bool {
		return r.count(`select count(*) from project_pause_stops s join claims c on c.token = s.claim
			where s.pause_id = $1 and s.claim = $2 and s.ended_as = 'stopped' and s.launch_owed and c.state = 'queued'`, pause, string(worker.Token)) == 1
	})
	// The end that commits on the machine's retry stopped the worker's booting process, so its stop logs the line,
	// once, although the stop's outbox row ran while the end could not commit.
	r.requireOneStopLine(worker.Token, issue, pause)
}

func (r *pauseDaemonRig) storedState(token claim.Token) string {
	r.t.Helper()
	var state string
	if err := r.pool.QueryRow(r.ctx, `select state from claims where token = $1`, string(token)).Scan(&state); err != nil {
		r.t.Fatalf("read the stored state of %s: %v", token, err)
	}
	return state
}
