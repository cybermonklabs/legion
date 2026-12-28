package daemon

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

const retiredStopTask = "carry-the-phase-on"

type retiredStopRig struct {
	*pauseDaemonRig
	key    string
	worker supervise.Claim
	stop   int64
	last   int64
}

func storeOfTheReleaseBeforeTheConversion(t *testing.T) string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	cut := slices.IndexFunc(all, func(migration migrations.Migration) bool {
		return migration.Version == idleReleaseRemovedBootMigration
	})
	if cut < 1 {
		t.Fatalf("no embedded migration has version %d after another", idleReleaseRemovedBootMigration)
	}
	dsn := testdb.Database(t, "legion_converted_retired_stop")
	st, err := testpg.OpenStore(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open the store of the release before the conversion: %v", err)
	}
	defer st.Close()
	applyMigrationsByHand(t, st, all[:cut])
	return dsn
}

func convertedRetiredStop(t *testing.T) *retiredStopRig {
	t.Helper()
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.WorkerWakesPerMinute = 0
		cfg.AdmissionCap = 8
		cfg.PostgresDSN = storeOfTheReleaseBeforeTheConversion(t)
	})
	r.o.orphanSweep = 200 * time.Millisecond
	r.pool = r.st.Pool()
	s := &retiredStopRig{pauseDaemonRig: r, key: r.issue(1)}
	s.worker = r.stopped(s.key, claim.RoleImplementer)
	r.seed(r.root(s.key, phase.Implementing))
	writePrompt(t, r.cfg, s.worker.Token)
	retired, err := r.pool.Exec(r.ctx, `insert into claims (token, project, tree, issue, role, generation, tree_epoch, session,
			session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation,
			stopped_at, last_start_row, retired_at_write_mark, locator)
		select $1, $2, $3, $3, $4, 1, l.epoch, $5, $6, 'retired', 0, 0, 0, 0, 1, '2026-12-20T10:00:00Z', 900, 100, null
		from tree_lifecycles l where l.project = $2 and l.tree = $3`,
		string(s.worker.Token), r.project, s.key, string(s.worker.Role), s.worker.Session, s.worker.SessionFile)
	if err != nil || retired.RowsAffected() != 1 {
		t.Fatalf("seed the retired claim %s with a stop mark = %d rows, %v; want one", s.worker.Token, retired.RowsAffected(), err)
	}

	r.boot()
	r.settled(s.worker.Token)
	r.twoSweeps()

	s.last, s.stop = r.claimStartRows(s.worker.Token)
	if s.stop <= 0 || s.last > s.stop {
		t.Fatalf("UNKNOWN: the conversion left %s at stop row %d and last start row %d: no converted stop fences it, so "+
			"this test could see nothing", s.worker.Token, s.stop, s.last)
	}
	if state := r.count(`select count(*) from claims where token = $1 and state = 'queued' and locator is null`,
		string(s.worker.Token)); state != 1 {
		t.Fatalf("UNKNOWN: the conversion left %s other than queued with no process", s.worker.Token)
	}
	s.wantHeld("at the boot that converted the store")
	return s
}

func (s *retiredStopRig) launches() int { return len(s.rt.launchesOf(s.worker.Token)) }

func (s *retiredStopRig) wantHeld(when string) {
	s.t.Helper()
	if got := s.launches(); got != 0 {
		s.t.Fatalf("%s the claim the converted stop fences was launched %d times, want none", when, got)
	}
	if last, stopped := s.claimStartRows(s.worker.Token); last != s.last || stopped != s.stop {
		s.t.Fatalf("%s the claim's rows are last start %d and stop %d, want them as the conversion left them, %d and %d",
			when, last, stopped, s.last, s.stop)
	}
}

func (s *retiredStopRig) wantLifted(when string, released bool) {
	s.t.Helper()
	if got := s.launches(); got != 1 {
		s.t.Fatalf("%s the claim the converted stop fenced was launched %d times, want once", when, got)
	}
	last, stopped := s.claimStartRows(s.worker.Token)
	switch {
	case released && stopped != 0:
		s.t.Fatalf("%s the claim's stop row is %d, want 0: the asked retry releases the stop", when, stopped)
	case !released && (stopped != s.stop || last <= s.stop):
		s.t.Fatalf("%s the claim's rows are last start %d and stop %d, want the stop kept at %d and a last start above it",
			when, last, stopped, s.stop)
	}
}

func (s *retiredStopRig) moveTheIssue(seq int64, status string) {
	s.t.Helper()
	s.board.show(s.key, status)
	s.applyFact("dispatch", "move-"+status, intake.DispatchIssue{Key: s.key, Seq: seq, Type: "task", Status: status,
		Title: s.key, Rank: "U", HandedOver: true, ResolvedRepo: liveRepo})
	s.eventually(s.key+" to stand in "+status, func() bool {
		return s.count(`select count(*) from issues where key = $1 and status = $2`, s.key, status) == 1
	})
}

func (s *retiredStopRig) takeATask() {
	s.t.Helper()
	ctx := s.t.Context()
	saved, err := s.st.ReserveTaskTake(ctx, s.key, retiredStopTask, 5)
	if err != nil {
		s.t.Fatalf("take task %s of %s: %v", retiredStopTask, s.key, err)
	}
	attempt := uuid.NewSHA1(uuid.NameSpaceOID, []byte(retiredStopTask)).String()
	if err := s.st.RecordTaskTake(ctx, saved, attempt); err != nil {
		s.t.Fatalf("record the take of task %s: %v", retiredStopTask, err)
	}
	w := &workflowRuntime{pool: s.st.Pool(), bootStore: s.st, dispatch: &heldTaskClient{confirmations: map[string]int{}},
		dispatchProject: s.cfg.Project, projectID: s.project, outbox: &outbox{supervisor: s.supervisor()},
		log: slog.New(slog.NewJSONHandler(s.logs, nil))}
	snapshot := dispatch.WorkflowSnapshot{Issue: s.key, Project: s.cfg.Project, Open: true, Attempts: []dispatch.WorkflowAttempt{{
		ID: attempt, TaskKey: retiredStopTask, TeamRun: saved.TeamRun, Current: true,
		Definition: dispatch.WorkflowTask{ID: retiredStopTask, Role: string(claim.RoleImplementer), Agent: string(claim.RoleImplementer)},
	}}}
	slot := dispatch.WorkflowTaskSlot{Key: retiredStopTask, TeamRun: saved.TeamRun, Attempt: attempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		s.t.Fatalf("the task queue's launch of task %s answered %v", retiredStopTask, err)
	}
	if worker, found := s.taskWorker(attempt); !found || worker != s.worker.Token {
		s.t.Fatalf("the task taken after the conversion reserved a launch of %q (found %t), want one of %s", worker, found, s.worker.Token)
	}
}

func (s *retiredStopRig) taskWorker(attempt string) (claim.Token, bool) {
	s.t.Helper()
	launch, found, err := s.st.LatestTaskLaunch(s.t.Context(), s.key, retiredStopTask, attempt)
	if err != nil {
		s.t.Fatal(err)
	}
	return launch.Claim, found
}

func (s *retiredStopRig) retryAsked() {
	s.t.Helper()
	status, body := s.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(s.worker.Token)+"/retry", nil, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		s.t.Fatalf("the operator's retry of %s = %d; body %s", s.worker.Token, status, body)
	}
}

// A `legion claims stop` of a 6ca8f1c4 store, which retired its claim, reaches the new build as a
// queued claim whose claims.stopped_start_row fences its launches. A boot, a project pause and its
// end, a retry nobody asked for and the consumption of a hold leave it unlaunched with its rows as
// the conversion left them, also after one more boot. A start the workflow queues after the
// conversion, a task the task queue takes after it, and a retry a person asked for each launch it
// once, also after one more pass of the daemon.
func TestAStopTheConversionCarriedFromARetiredClaimLiftsOnlyForAStartQueuedAfterItATaskTakenAfterItOrAnAskedRetry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		event    func(s *retiredStopRig)
		lifts    bool
		released bool
	}{
		{name: "a boot of the converted store holds", event: func(s *retiredStopRig) { s.restart() }},
		{name: "a project pause and its end hold", event: func(s *retiredStopRig) {
			s.pauseProject()
			s.twoSweeps()
			s.resumeProject()
		}},
		{name: "a retry nobody asked for holds", event: func(s *retiredStopRig) {
			s.refusedOrNone(s.worker.Token, "a retry nobody asked for", supervise.RequestRetry{Claim: s.worker.Token})
		}},
		{name: "the consumption of a hold holds", event: func(s *retiredStopRig) {
			s.holdClaim(s.worker)
			s.restart()
			s.settled(s.worker.Token)
			s.twoSweeps()
			s.wantHeld("under the hold, after a boot,")
			s.consumeHold(s.worker.Token)
			if standing := s.standingHolds(s.worker.Token); standing != 0 {
				s.t.Fatalf("%s has %d standing holds after the consumption, want none", s.worker.Token, standing)
			}
		}},
		{name: "the issue brought back to the workflow lifts", lifts: true, event: func(s *retiredStopRig) {
			s.moveTheIssue(2, "backlog")
			s.twoSweeps()
			s.moveTheIssue(3, "in_progress")
		}},
		{name: "a task the task queue takes after the conversion lifts", lifts: true, event: func(s *retiredStopRig) { s.takeATask() }},
		{name: "a retry a person asked for lifts and releases the stop", lifts: true, released: true, event: func(s *retiredStopRig) {
			s.retryAsked()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := convertedRetiredStop(t)

			tc.event(s)

			if tc.lifts {
				s.awaitLaunch(s.worker.Token, 1)
			}
			s.settled(s.worker.Token)
			s.twoSweeps()
			if !tc.lifts {
				s.wantHeld("after the event")
				s.restart()
				s.settled(s.worker.Token)
				s.twoSweeps()
				s.wantHeld("after the event and one more boot")
				return
			}
			s.wantLifted("after the event", tc.released)
			s.twoSweeps()
			s.settled(s.worker.Token)
			s.wantLifted("after the event and one more pass", tc.released)
		})
	}
}
