// The slots reading reads a holder as working while a start or a task of one of its roles is on
// its way, from the moment that start was queued, and as stopped only where nothing will wake it
// (dispatch://INFRA-3199/spec R6: "`working`: a role of the issue is in a turn, or a start or a
// task of one of its roles is on its way. Its time is the start of the oldest open turn, or the
// time the start was queued", "`stopped`: ... nothing will wake it" and "`idle`: each other holder:
// no turn, nothing on its way and no named wait"). Each row is one place the daemon keeps a start
// or a task of a role on its way, or one where it keeps none although a start or a wake stands
// in the record. The red test of a refused launch waiting in the outbox to retry is
// slots_reading_launch_test.go's.
package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/apifixture"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// onItsWayHolder is the one slot holder of every row: a root of its own tree at work in
// implementing, whose implementer is the phase's worker.
const onItsWayHolder = "LEGION-208"

// onItsWayRig is one row's seeded record: the holder recorded, holding its slot since three hours
// before now, its tree open, and nothing of its roles yet. now is the daemon's clock at the read,
// the wall clock, which the outbox's and the claim store's own stamps are written by. cfg is the
// kubernetes file the populated fixture runs on, under which a project can be paused.
type onItsWayRig struct {
	*seeding
	now time.Time
	cfg config.Config
}

// newOnItsWayRig seeds the holder over a fresh clone of the package's template.
func newOnItsWayRig(t *testing.T) *onItsWayRig {
	t.Helper()
	r := &onItsWayRig{seeding: newSeeding(t), now: time.Now().UTC().Truncate(time.Second),
		cfg: apifixture.LoadSettings(t, apiSettings(t, "settingsFixtureFile"))}
	holder := record.Issue{Key: onItsWayHolder, Tree: onItsWayHolder, Project: "LEGION", Title: onItsWayHolder, Phase: phase.Implementing,
		Status: "in_progress", DispatchStatus: "in_progress", Generation: 1, LastDispatchSeq: 4,
		Repo: "sjawhar/legion-smoke", DefaultBranch: "main", GitHubRepo: "sjawhar/legion-smoke", HandedOver: true}
	r.putRecorded(recorded{holder, record.DispatchReading{Key: onItsWayHolder, Project: "LEGION", Seq: 4, Status: record.Carry("in_progress"),
		Parent: record.Carry(""), Blockers: record.Carry([]string{}), Applied: true}, r.before(3 * time.Hour)})
	r.in("the slot of "+onItsWayHolder, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutSlot(ctx, tx, record.Slot{Issue: onItsWayHolder, Index: 0, AdmittedAt: r.before(3 * time.Hour)})
	})
	r.openTrees("LEGION", onItsWayHolder)
	return r
}

// before is the moment d before the rig's now.
func (r *onItsWayRig) before(d time.Duration) time.Time {
	return r.now.Add(-d)
}

// claim records the holder's claim of role in state, shaped by shape where it is not nil, stopped
// (or written) at stoppedAt where that is not zero (seeding.claimAt). A claim whose process the
// runtime has started runs in the holder's pod.
func (r *onItsWayRig) claim(role claim.Role, state supervise.ClaimState, stoppedAt time.Time, shape func(*supervise.Claim)) supervise.Claim {
	r.t.Helper()
	token := r.token("LEGION", onItsWayHolder, role)
	c := supervise.Claim{Token: token, Project: "legion", Tree: onItsWayHolder, Issue: onItsWayHolder,
		Role: role, Generation: 1, ServingGeneration: 1, State: state, Session: "ses_" + string(role)}
	if state != supervise.StateQueued && state != supervise.StateLaunchUncertain && !supervise.IsGone(state) {
		c.Locator = controllerClaimPodLocator(token, "legion-legion-legion-208", "6e1f0b3a-2c94-4d7e-9a58-1b3c5d7e9f20", runtime.IssuePodContainer)
	}
	if shape != nil {
		shape(&c)
	}
	return r.claimAt(stoppedAt, c)
}

// turnEndedAt shapes a claim whose last turn ended at end.
func turnEndedAt(end time.Time) func(*supervise.Claim) {
	return func(c *supervise.Claim) { c.LastTurnStart, c.LastTurnEnd = end.Add(-5*time.Minute), end }
}

// taskQueuedAt shapes a claim that holds the task of the phase's first entry, queued at queued
// and taken by no turn.
func taskQueuedAt(queued time.Time) func(*supervise.Claim) {
	return func(c *supervise.Claim) {
		c.GivenEntry = 1
		c.Pending = &supervise.Delivery{ID: "outbox:1", Task: "Implement " + onItsWayHolder + ".", Phase: phase.Implementing,
			QueuedAt: queued, Generation: 1, Entry: 1}
	}
}

// start queues a start of role on the holder, shaped by shape where it is not nil, due now
// (record.Store.EnqueueID, as the workflow's writers queue one), and answers its id and the moment
// the outbox stamped it queued (outbox.created_at, Postgres's now()).
func (r *onItsWayRig) start(role claim.Role, shape func(*record.SuperviseRequest)) (int64, time.Time) {
	r.t.Helper()
	request := record.SuperviseRequest{Op: "start", Tree: onItsWayHolder, Role: role, Generation: 1}
	if role != claim.RoleArchitect {
		request.Phase, request.Entry, request.Task = phase.Implementing, 1, "Implement "+onItsWayHolder+"."
	}
	if shape != nil {
		shape(&request)
	}
	id := r.enqueue(onItsWayHolder, request, r.now)
	var queued time.Time
	if err := r.st.Pool().QueryRow(r.ctx, `select created_at from outbox where id = $1`, id).Scan(&queued); err != nil {
		r.t.Fatalf("read when start row %d was queued: %v", id, err)
	}
	return id, queued.UTC()
}

// released records the release of the holder's pod an hour before now, which suspended role
// (store.Store.RecordPodRelease), so a wake of role taken after it pairs with it.
func (r *onItsWayRig) released(role claim.Role) {
	r.t.Helper()
	_, _, err := r.st.RecordPodRelease(r.ctx, store.PodRelease{Project: "legion", Issue: onItsWayHolder, Generation: 1,
		Roles: []string{string(role)}, At: r.before(time.Hour)})
	r.must("the release of "+onItsWayHolder+"'s pod", err)
}

// woken takes a wake of the holder's role at at, as a role message's wake leaves it
// (store.Store.TakePodWake), and answers its resume's id.
func (r *onItsWayRig) woken(role claim.Role, at time.Time) int64 {
	r.t.Helper()
	taken, err := r.st.TakePodWake(r.ctx, "legion", onItsWayHolder, r.token("LEGION", onItsWayHolder, role), pods.WakeRoleMessage, at, 0)
	r.must("the wake of "+onItsWayHolder+"'s "+string(role), err)
	if !taken {
		r.t.Fatalf("seed the wake of %s's %s: the store took none", onItsWayHolder, role)
	}
	var id int64
	if err := r.st.Pool().QueryRow(r.ctx, `select id from pod_resumes where issue = $1 and role = $2 and first_turn_at is null
		and closed_at is null`, onItsWayHolder, string(role)).Scan(&id); err != nil {
		r.t.Fatalf("read the resume of %s's %s: %v", onItsWayHolder, role, err)
	}
	return id
}

// slot is the holder's slot as GET /legion/v1/state serves it, and the reading's counts: the read
// seeding.served makes, through the daemon's own state source (stateSource) on the rig's settings
// at its now, with one difference. Each claim's machine is restored with a clock and a runtime, as
// the boot restores one, since a claim restored not yet ready arms its boot and registration
// timers on them, which the machines supervisorOf builds, with neither, cannot.
func (r *onItsWayRig) slot() (*api.SlotView, *record.SlotsReading) {
	r.t.Helper()
	log := quietLogger()
	projectToken, err := claim.ProjectToken(r.cfg.Project)
	r.must("the project token of "+r.cfg.Project, err)
	claims, err := r.st.Claims(r.ctx)
	r.must("the claims", err)
	claims = ofProject(claims, projectToken)
	clock := &heldClock{at: r.now}
	deps := supervise.Deps{Clock: clock, Runtime: fake.NewRuntime(), RefreshGate: supervise.NewRefreshGate(0), PluginContract: 24,
		Limits: supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts: supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second,
			LaunchBackoff: time.Millisecond}}
	machines := make([]*supervise.Machine, 0, len(claims))
	for _, c := range claims {
		machine, err := supervise.NewMachine(r.ctx, deps, c)
		r.must("the machine of "+string(c.Token), err)
		machines = append(machines, machine)
	}
	sup := &supervisor{}
	sup.all.Store(&machines)
	p := plan{project: projectToken, clock: clock, repositories: newRepositories(r.cfg.Project, r.cfg.RepositoryRenames)}
	records := projectRecords{Store: r.records, project: r.cfg.Project}
	engineCfg := engineConfig(r.cfg, "", nil)
	engineCfg.Clock = clock.Now
	admission := workflowAdmission(records, workflow.New(records, engineCfg, log), r.cfg, clock.Now, log)
	stateRun := ""
	if r.cfg.DispatchURL != "" {
		stateRun = stateTestRun
	}
	view := stateSource(r.cfg, r.st, records, r.before(4*time.Hour), newSupervision(r.cfg, log, p, nil, sup, claims, nil), p,
		admission.ArchitectStallArms, nil, stateRun)
	recorder := httptest.NewRecorder()
	api.NewServer("127.0.0.1", 0, api.Options{State: view, StateTransactions: r.st.Pool(), Steps: r.cfg.Gates.Steps(), Log: log}).
		Handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/legion/v1/state", nil))
	if recorder.Code != http.StatusOK {
		r.t.Fatalf("GET /legion/v1/state = %d %s, want 200", recorder.Code, recorder.Body)
	}
	var state api.State
	if err := json.Unmarshal(recorder.Body.Bytes(), &state); err != nil {
		r.t.Fatalf("decode the state: %v", err)
	}
	return state.Issues[onItsWayHolder].Slot, state.Admission.Slots
}

// TestEveryStartOrTaskOfAHoldersRoleOnItsWayReadsWorking seeds one slot holder per row with one
// place the daemon keeps a start or a task of one of its roles on its way, and reads the holder's
// slot and the reading's counts from the state route: each such holder is working, since the
// moment that start or task was queued or that wake was taken. A start row is on its way whatever
// its lease, its due time or a pause (record.HolderClaim.StartQueuedAt), and a role with no claim
// yet is read from its start alone. A claim not yet ready and a ready or idle claim holding a task
// no turn took are dated by that task (record.HolderClaimFacts). A released pod's wake is on its
// way until the woken role's first turn (record.HolderClaim.WakeAt). The last three rows are where
// a start or a wake stands in the record and nothing will wake the role, or the wake is over: a
// released claim whose wake ran out and a claim the operator's suspension holds, whose starts wait
// on that suspension, are stopped since their stop (workflow.Stranded), and a role whose wake a
// stuck pass marked is idle since its last turn.
func TestEveryStartOrTaskOfAHoldersRoleOnItsWayReadsWorking(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// seed records the row's case on the rig and answers the state the holder must read and
		// the time it must read since.
		seed func(r *onItsWayRig) (string, time.Time)
	}{
		{name: "a first start of a role no lane has run, before its claim is written", seed: func(r *onItsWayRig) (string, time.Time) {
			_, queued := r.start(claim.RoleArchitect, nil)
			return "working", queued
		}},
		{name: "a start a lane runs, of a role idle since its last turn", seed: func(r *onItsWayRig) (string, time.Time) {
			r.claim(claim.RoleImplementer, supervise.StateIdle, time.Time{}, turnEndedAt(r.before(30*time.Minute)))
			id, queued := r.start(claim.RoleImplementer, nil)
			r.lease(id, r.now, 10*time.Minute)
			return "working", queued
		}},
		{name: "a start waiting on its backoff to try again, of a role idle since its last turn", seed: func(r *onItsWayRig) (string, time.Time) {
			r.claim(claim.RoleImplementer, supervise.StateIdle, time.Time{}, turnEndedAt(r.before(30*time.Minute)))
			id, queued := r.start(claim.RoleImplementer, nil)
			ran := r.lease(id, r.now, time.Minute)
			r.in("the refused try of the start", func(ctx context.Context, tx pgx.Tx) error {
				return r.records.RetryOutbox(ctx, tx, ran.ID, ran.LeaseToken, r.now.Add(5*time.Minute), "the runtime refuses this launch")
			})
			return "working", queued
		}},
		{name: "a first start of a role a project's pause holds", seed: func(r *onItsWayRig) (string, time.Time) {
			_, queued := r.start(claim.RoleArchitect, nil)
			_, err := pauseService(r.seeding, r.cfg, r.now).Pause(r.ctx, store.PauseActor{Kind: store.PauseByController, Session: "ses_controller"},
				"the model provider is refusing every turn")
			r.must("the pause", err)
			return "working", queued
		}},
		{name: "a phase worker's start marked as one that waits for the slot", seed: func(r *onItsWayRig) (string, time.Time) {
			r.claim(claim.RoleImplementer, supervise.StateIdle, time.Time{}, turnEndedAt(r.before(30*time.Minute)))
			_, queued := r.start(claim.RoleImplementer, func(request *record.SuperviseRequest) { request.NeedsSlot = true })
			return "working", queued
		}},
		{name: "a claim queued, holding its task", seed: startingWithTask(supervise.StateQueued)},
		{name: "a claim whose launch is uncertain, holding its task", seed: startingWithTask(supervise.StateLaunchUncertain)},
		{name: "a claim launching, holding its task", seed: startingWithTask(supervise.StateLaunching)},
		{name: "a claim whose shim connected, holding its task", seed: startingWithTask(supervise.StateShimConnected)},
		{name: "a claim registered, holding its task", seed: startingWithTask(supervise.StateRegistered)},
		{name: "a ready claim holding a task no turn took", seed: func(r *onItsWayRig) (string, time.Time) {
			queued := r.before(20 * time.Minute)
			r.claim(claim.RoleImplementer, supervise.StateReady, time.Time{}, taskQueuedAt(queued))
			return "working", queued
		}},
		{name: "an idle claim holding a task no turn took", seed: func(r *onItsWayRig) (string, time.Time) {
			queued := r.before(20 * time.Minute)
			r.claim(claim.RoleImplementer, supervise.StateIdle, time.Time{}, func(c *supervise.Claim) {
				turnEndedAt(r.before(30 * time.Minute))(c)
				taskQueuedAt(queued)(c)
			})
			return "working", queued
		}},
		{name: "a released pod a wake is bringing back for its role", seed: func(r *onItsWayRig) (string, time.Time) {
			r.claim(claim.RoleImplementer, supervise.StateSuspended, r.before(time.Hour), func(c *supervise.Claim) {
				turnEndedAt(r.before(70 * time.Minute))(c)
				c.SuspendedBy = supervise.SuspendedByReleased
			})
			r.released(claim.RoleImplementer)
			wake := r.before(2 * time.Minute)
			r.woken(claim.RoleImplementer, wake)
			return "working", wake
		}},
		{name: "a woken role ready again in its pod before its first turn", seed: func(r *onItsWayRig) (string, time.Time) {
			r.claim(claim.RoleImplementer, supervise.StateReady, time.Time{}, nil)
			r.released(claim.RoleImplementer)
			wake := r.before(3 * time.Minute)
			r.woken(claim.RoleImplementer, wake)
			return "working", wake
		}},
		{name: "a released pod whose wake ran out with no turn is stopped", seed: func(r *onItsWayRig) (string, time.Time) {
			stopped := r.before(time.Hour)
			r.claim(claim.RoleImplementer, supervise.StateSuspended, stopped, func(c *supervise.Claim) {
				turnEndedAt(r.before(70 * time.Minute))(c)
				c.SuspendedBy = supervise.SuspendedByReleased
			})
			r.released(claim.RoleImplementer)
			r.woken(claim.RoleImplementer, r.before(30*time.Minute))
			return "stopped", stopped
		}},
		{name: "a start of a role the operator's suspension holds is stopped", seed: func(r *onItsWayRig) (string, time.Time) {
			stopped := r.before(time.Hour)
			r.claim(claim.RoleImplementer, supervise.StateSuspended, stopped, func(c *supervise.Claim) {
				turnEndedAt(r.before(70 * time.Minute))(c)
				c.SuspendedBy = supervise.SuspendedByOperator
			})
			r.start(claim.RoleImplementer, nil)
			return "stopped", stopped
		}},
		{name: "a role whose wake a stuck pass marked is idle", seed: func(r *onItsWayRig) (string, time.Time) {
			end := r.before(40 * time.Minute)
			r.claim(claim.RoleImplementer, supervise.StateIdle, time.Time{}, turnEndedAt(end))
			r.released(claim.RoleImplementer)
			resume := r.woken(claim.RoleImplementer, r.before(20*time.Minute))
			r.must("the stuck mark of the wake", r.st.MarkPodResumeStuck(r.ctx, resume))
			return "idle", end
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newOnItsWayRig(t)
			want, since := row.seed(r)
			slot, reading := r.slot()
			if slot == nil {
				t.Fatalf("%s holds no slot in the state", onItsWayHolder)
			}
			if slot.State != want || slot.Since == nil || !slot.Since.Equal(since) {
				t.Fatalf("%s's slot = %s since %v, want %s since %s", onItsWayHolder, slot.State, slot.Since, want, since.Format(time.RFC3339Nano))
			}
			if reading == nil {
				t.Fatal("the state carries no admission.slots")
			}
			counts := map[string]int{"working": reading.Working.Count, "stopped": reading.Stopped.Count, "idle": reading.Idle.Count}
			if reading.InUse != 1 || counts[want] != 1 {
				t.Fatalf("admission.slots = %+v, want its one holder %s", reading, want)
			}
		})
	}
}

// startingWithTask is the row of a claim in state, a start under way that has not reached its
// agent's ready, holding the task its start delivered twenty minutes before now, with no start
// row of its role left in the outbox: it is working since that task was queued.
func startingWithTask(state supervise.ClaimState) func(r *onItsWayRig) (string, time.Time) {
	return func(r *onItsWayRig) (string, time.Time) {
		queued := r.before(20 * time.Minute)
		r.claim(claim.RoleImplementer, state, time.Time{}, taskQueuedAt(queued))
		return "working", queued
	}
}
