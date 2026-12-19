// The slots reading reads a holder as working while a start or a task of one of its roles is on
// its way, from the moment that start was queued, and as stopped only where nothing will wake it
// (the spec: "`working`: a role of the issue is in a turn, or a start or a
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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

// claim records the holder's claim of role in state, shaped by shape where it is not nil
// (shapedClaim), stopped, begun to start (or written) at at where that is not zero
// (seeding.claimAt).
func (r *onItsWayRig) claim(role claim.Role, state supervise.ClaimState, at time.Time, shape func(*supervise.Claim)) supervise.Claim {
	r.t.Helper()
	return r.claimAt(at, r.shapedClaim(role, state, shape))
}

// shapedClaim is the holder's claim of role in state, shaped by shape where it is not nil, as no
// store has written it yet. A claim whose process the runtime has started runs in the holder's pod.
func (r *onItsWayRig) shapedClaim(role claim.Role, state supervise.ClaimState, shape func(*supervise.Claim)) supervise.Claim {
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
	return c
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

// moved records the holder's claim of role in from, shaped by shapeFrom where it is not nil,
// through the rig's claim with no date of its own, then writes it in to, shaped by shapeTo where it
// is not nil, over the claim the store holds (seeding.claimMovedTo), as a decision of its machine
// moves it, and answers the moment the store recorded that move (claims.updated_at, which the
// claim store's write stamps with Postgres's now(): store's upsertClaim).
func (r *onItsWayRig) moved(role claim.Role, from supervise.ClaimState, shapeFrom func(*supervise.Claim),
	to supervise.ClaimState, shapeTo func(*supervise.Claim)) time.Time {
	r.t.Helper()
	r.claim(role, from, time.Time{}, shapeFrom)
	c := r.claimMovedTo(r.shapedClaim(role, to, shapeTo))
	var at time.Time
	if err := r.st.Pool().QueryRow(r.ctx, `select updated_at from claims where token = $1`, string(c.Token)).Scan(&at); err != nil {
		r.t.Fatalf("read when the claim %s moved from %s to %s: %v", c.Token, from, to, err)
	}
	return at.UTC()
}

// start queues a start of role on the holder, shaped by shape where it is not nil, due now
// (record.Store.EnqueueID, as the workflow's writers queue one), and answers its id and the moment
// the outbox holds it queued (outbox.created_at): now, the due time seeding.enqueue dates it at.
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
	taken, err := r.st.TakePodWake(r.ctx, "legion", onItsWayHolder, r.token("LEGION", onItsWayHolder, role), role, pods.WakeRoleMessage, at, 0)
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

// slot is the holder's slot as GET /legion/v1/state serves it, and the reading's counts, read
// through seeding.served at the rig's now on its settings, with each claim's machine restored
// with a clock and a runtime (composition.armed), since a claim restored not yet ready arms its
// timers on them.
func (r *onItsWayRig) slot() (*api.SlotView, *record.SlotsReading) {
	r.t.Helper()
	var state api.State
	if err := json.Unmarshal(r.served(composition{cfg: r.cfg, now: r.now, startedAt: r.before(4 * time.Hour), armed: true}), &state); err != nil {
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
// no turn took are dated by that task, and a claim not yet ready also by the moment its start
// began, whose row is the architect retried or woken with no task (record.HolderClaimFacts,
// record.HolderClaim.StartingSince). A released pod's wake is on its way until the woken role's
// first turn (record.HolderClaim.WakeAt). The three rows after the wakes' are where a start or a
// wake stands in the record and nothing will wake the role, or the wake is over: a released claim
// whose wake ran out and a claim the operator's suspension holds, whose starts wait on that
// suspension, are stopped since their stop (workflow.Stranded), and a role whose wake a stuck pass
// marked is idle since its last turn.
//
// The six rows after those are holders the reading must date by the move or the task itself. A
// claim a retry or a paced wake moved into launching holding no task, and one a relaunch moved into
// launching holding only the handshake of an earlier entry, with no start row and no wake of its
// role, are working since the moment the store recorded that move (claims.updated_at), neither
// with no time nor since that handshake's first queue. A ready claim holding a task no turn took
// beside a later start of another role is working since the older of the two, the task. A claim
// stored working whose turn a compaction closed is in no turn (supervise's compactStart): it is
// working since the task it owes, and idle since that turn's end where it owes none.
//
// The lifecycle rows drive the actual supervisor over the row's own store. An open turn counts
// only while its process lives. Once that process ends, a start actually queued for the claim
// dates its work, even after an idle death with no task, and keeps that queue time through the
// pacing and the start's unready states. A refused take-back or launch raises no fictitious start;
// a false death's running report restores only its own turn. The helpers use the event APIs of
// the earlier reader too, so each regression can fail there on served state or time.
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
				return r.records.RetryOutbox(ctx, tx, ran.ID, ran.LeaseToken, r.now.Add(5*time.Minute), "the runtime refuses this launch", nil)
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
		{name: "an architect retried or woken with no task, launching since its start began", seed: func(r *onItsWayRig) (string, time.Time) {
			began := r.before(25 * time.Minute)
			r.claim(claim.RoleArchitect, supervise.StateLaunching, began, nil)
			return "working", began
		}},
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
		// The workflow's retry of a failed root architect (supervise's retry): its revive admits the
		// claim as it stands, failed (Store.AdmitClaim), and launchAfter writes it launching with no
		// process recorded — launchNow's try at its next generation (writeTry), as written here, or
		// waitOnMachine at its own where the wake pacing delays it. An architect has no phase entry,
		// so the claim holds no task and no handshake, and the retry is no start row and no wake.
		{name: "a failed claim a retry moved to launching, holding no task", seed: func(r *onItsWayRig) (string, time.Time) {
			moved := r.moved(claim.RoleArchitect, supervise.StateFailed, func(c *supervise.Claim) {
				turnEndedAt(r.before(70 * time.Minute))(c)
				c.Failure, c.FailureCause, c.FailedAt = "its process died until its deaths ran out", supervise.CauseDied, r.before(time.Hour)
			}, supervise.StateLaunching, func(c *supervise.Claim) {
				turnEndedAt(r.before(70 * time.Minute))(c)
				c.Generation, c.Locator = 2, nil
			})
			return "working", moved
		}},
		// A resume by rule of a root architect its own exit suspended (supervise's resumeByRule,
		// SuspendedByExit), whose launch the wake pacing delays: the delay writes the claim, which
		// records no process, launching at its generation (waitOnMachine). Its pod was never
		// released, so no wake of it is open, and the resume is no start row and gives no task.
		{name: "a claim its root's exit suspended, a paced wake moved to launching, holding no task", seed: func(r *onItsWayRig) (string, time.Time) {
			moved := r.moved(claim.RoleArchitect, supervise.StateSuspended, func(c *supervise.Claim) {
				turnEndedAt(r.before(70 * time.Minute))(c)
				c.SuspendedBy = supervise.SuspendedByExit
			}, supervise.StateLaunching, func(c *supervise.Claim) {
				turnEndedAt(r.before(70 * time.Minute))(c)
				c.Locator = nil
			})
			return "working", moved
		}},
		// A relaunch of an idle implementer, such as onto the daemon's plugin contract (supervise's
		// refreshStalePlugin): writeTry writes the claim launching at its next generation with no
		// process recorded and no task, keeping the handshake of the entry it was queued two hours
		// ago and a turn confirmed, which outlasts its task (supervise.Claim.Handshake).
		{name: "a claim a relaunch moved to launching, holding the handshake of an earlier task", seed: func(r *onItsWayRig) (string, time.Time) {
			served := func(c *supervise.Claim) {
				turnEndedAt(r.before(90 * time.Minute))(c)
				c.GivenEntry = 1
				c.Handshake = supervise.EntryHandshake{Entry: 1, Generation: 1, QueuedAt: r.before(2 * time.Hour),
					ConfirmedAt: r.before(95 * time.Minute)}
			}
			moved := r.moved(claim.RoleImplementer, supervise.StateIdle, served, supervise.StateLaunching, func(c *supervise.Claim) {
				served(c)
				c.Generation, c.Locator = 2, nil
			})
			return "working", moved
		}},
		// A ready implementer holding the task its phase's entry was given forty minutes ago, which
		// no turn took, while the workflow queues a first start of the architect now.
		{name: "a ready claim holding a task no turn took, beside a later start of another role", seed: func(r *onItsWayRig) (string, time.Time) {
			queued := r.before(40 * time.Minute)
			r.claim(claim.RoleImplementer, supervise.StateReady, time.Time{}, taskQueuedAt(queued))
			r.start(claim.RoleArchitect, nil)
			return "working", queued
		}},
		// A compaction of the implementer's session an hour ago (supervise's compactStart) wrote the
		// claim working and dated the end of its last turn, begun three hours ago, at that moment,
		// so it is in no turn (supervise.Claim.OpenTurn); a daemon restarted during the compaction
		// leaves it stored so. A task queued to it twenty minutes ago waits for a turn.
		{name: "a claim stored working while its session is compacted, holding a task no turn took", seed: func(r *onItsWayRig) (string, time.Time) {
			queued := r.before(20 * time.Minute)
			r.claim(claim.RoleImplementer, supervise.StateWorking, time.Time{}, func(c *supervise.Claim) {
				c.LastTurnStart, c.LastTurnEnd = r.before(3*time.Hour), r.before(time.Hour)
				taskQueuedAt(queued)(c)
			})
			return "working", queued
		}},
		// The same compacted claim owing no task, with no start of any role on its way: it is idle
		// since its turn's end, which is later than the slot's admission.
		{name: "a claim stored working while its session is compacted, owing nothing, is idle", seed: func(r *onItsWayRig) (string, time.Time) {
			end := r.before(time.Hour)
			r.claim(claim.RoleImplementer, supervise.StateWorking, time.Time{}, func(c *supervise.Claim) {
				c.LastTurnStart, c.LastTurnEnd = r.before(3*time.Hour), end
			})
			return "idle", end
		}},
		{name: "a claim whose process died in its turn, holding no task, its relaunch delayed", seed: func(r *onItsWayRig) (string, time.Time) {
			h := r.machine(claim.RoleImplementer, supervise.StateWorking, nil)
			h.observe(runtime.Gone, nil)
			h.loopBlocked()
			return "working", h.clock.Now()
		}},
		{name: "a claim whose pod was ended from outside in its turn, holding no task, its relaunch delayed", seed: func(r *onItsWayRig) (string, time.Time) {
			h := r.machine(claim.RoleImplementer, supervise.StateWorking, nil)
			h.observe(runtime.Gone, outsideObservation)
			h.loopBlocked()
			return "working", h.clock.Now()
		}},
		{name: "a claim whose process died while idle, holding no task, keeps its restart raise through launching and unready", seed: func(r *onItsWayRig) (string, time.Time) {
			h := r.machine(claim.RoleImplementer, supervise.StateIdle, nil)
			raised := h.clock.Now()
			// This idle process reports no background work. Its ready therefore owes no
			// separate relaunch-notification task, whose actual queue time would date new work.
			initial := h.m.Claim()
			if known, err := r.st.PutClaimActivity(r.ctx, initial.Token, initial.Generation, claim.SessionActivity{At: raised}); err != nil || !known {
				r.t.Fatalf("record the idle process's empty activity report: known %v, %v", known, err)
			}
			h.observe(runtime.Gone, nil)
			h.loopBlocked()
			r.wantSlot("paced after idle death", "working", raised)
			h.runWake()
			c := h.m.Claim()
			if c.State != supervise.StateLaunching || c.Locator == nil || !h.clock.Now().After(raised) {
				r.t.Fatalf("the paced restart left %+v at %s, want launching after %s", c, h.clock.Now(), raised)
			}
			r.wantSlot("launching after the pacing", "working", raised)
			h.observe(runtime.Alive, nil)
			r.wantSlot("the replacement process reports running before ready", "working", raised)
			h.handle(supervise.StreamHello{Claim: c.Token, Generation: c.Generation})
			r.wantSlot("shim connected", "working", raised)
			h.handle(supervise.RequestRegister{Claim: c.Token, Generation: c.Generation,
				Session: c.Session, SessionFile: c.SessionFile, PluginContract: 24})
			r.wantSlot("registered", "working", raised)
			h.handle(supervise.RequestReady{Claim: c.Token, Generation: c.Generation, Session: c.Session})
			if p := h.m.Claim().Pending; p != nil {
				r.t.Fatalf("the ready of an idle process with no background work owes an unexpected task: %+v", p)
			}
			return "idle", c.LastTurnEnd
		}},
		{name: "a claim displaced in its turn, holding no task, reads since its relaunch", seed: func(r *onItsWayRig) (string, time.Time) {
			h := r.machine(claim.RoleImplementer, supervise.StateWorking, nil)
			h.observe(runtime.Gone, displacedObservation)
			h.loopBlocked()
			return "working", h.clock.Now()
		}},
		{name: "another runtime's process taken over in its turn reads since its relaunch", seed: func(r *onItsWayRig) (string, time.Time) {
			h := r.machine(claim.RoleImplementer, supervise.StateWorking, nil)
			h.observe(runtime.NotRecordedProcess, displacedObservation)
			h.loopBlocked()
			return "working", h.clock.Now()
		}},
		{name: "an idle displaced process with no task owes its queued restart", seed: func(r *onItsWayRig) (string, time.Time) {
			h := r.machine(claim.RoleImplementer, supervise.StateIdle, nil)
			h.observe(runtime.Gone, displacedObservation)
			h.loopBlocked()
			return "working", h.clock.Now()
		}},
		{name: "an idle pod ended from outside with no task owes its queued restart", seed: func(r *onItsWayRig) (string, time.Time) {
			h := r.machine(claim.RoleImplementer, supervise.StateIdle, nil)
			h.observe(runtime.Gone, outsideObservation)
			h.loopBlocked()
			return "working", h.clock.Now()
		}},
		{name: "gone under a live repoint keeps the original replacement raise", seed: goneUnderReplacement("repoint", runtime.Gone)},
		{name: "not recorded under a live repoint keeps the original replacement raise", seed: goneUnderReplacement("repoint", runtime.NotRecordedProcess)},
		{name: "gone under a live stall backstop keeps the original replacement raise", seed: goneUnderReplacement("stall", runtime.Gone)},
		{name: "gone under an idle plugin replacement keeps the original replacement raise", seed: goneUnderReplacement("plugin", runtime.Gone)},
		{name: "gone under a stale registration replacement keeps the original replacement raise", seed: goneUnderReplacement("registration", runtime.Gone)},
		{name: "gone under a reviewer replacement keeps the original replacement raise", seed: goneUnderReplacement("reviewer", runtime.Gone)},
		{name: "a dead turn with its take-back refused has no queued restart", seed: takeBackRefusedBeforeStart},
		{name: "a dead turn with its lifecycle-refused relaunch has no queued restart", seed: deathWithRefusedLaunch(supervise.StateWorking, false)},
		{name: "an already idle process with its lifecycle-refused relaunch keeps its last turn end", seed: deathWithRefusedLaunch(supervise.StateIdle, false)},
		{name: "a dead turn with its task taken back and its relaunch refused still owes that task", seed: deathWithRefusedLaunch(supervise.StateWorking, true)},
		{name: "a restart spent by lifecycle refusal leaves no fictitious start", seed: restartRefusedAtTurn},
		{name: "a false death's running report restores its own still-open turn", seed: falseDeathRestoresTurn},
		{name: "an independent replacement survives a false gone report and a later death", seed: independentReplacementSurvivesRunning},
		{name: "an uncharged displaced restart and repeated reports keep the first queue time", seed: displacedRestartKeepsTime},
		{name: "a paced replacement's runtime failure and retry keep the first queue time", seed: failedStartKeepsTime("runtime")},
		{name: "a paced replacement waiting for its pod round keeps the first queue time", seed: failedStartKeepsTime("pod")},
		{name: "a paced replacement waiting for its session store keeps the first queue time", seed: failedStartKeepsTime("session")},
		{name: "a live idle process waiting for replacement stays idle", seed: func(r *onItsWayRig) (string, time.Time) {
			h := r.machine(claim.RoleImplementer, supervise.StateIdle, nil)
			end := h.m.Claim().LastTurnEnd
			h.observe(runtime.StaleAddress, nil)
			h.loopBlocked()
			return "idle", end
		}},
		{name: "a live turn waiting for a repoint remains its own turn", seed: func(r *onItsWayRig) (string, time.Time) {
			h := r.machine(claim.RoleImplementer, supervise.StateWorking, nil)
			start := h.m.Claim().LastTurnStart
			h.observe(runtime.StaleAddress, nil)
			h.loopBlocked()
			return "working", start
		}},
		{name: "a live turn's forgotten replacement does not date its death after restart", seed: liveReplacementRestartDatesLaterDeath(supervise.StateWorking)},
		{name: "a live idle process's forgotten replacement does not date its death after restart", seed: liveReplacementRestartDatesLaterDeath(supervise.StateIdle)},
		{name: "a canceled live replacement does not date a later death after restart", seed: canceledLiveReplacementDoesNotDateLaterWork},
		{name: "a stall replacement forgotten after the turn ends does not date a later death", seed: forgottenStallReplacementDoesNotDateLaterWork(runtime.Gone)},
		{name: "a stall replacement forgotten after the turn ends does not date a later launch", seed: forgottenStallReplacementDoesNotDateLaterWork(runtime.StaleAddress)},
		{name: "a store outage at a dead process's delayed relaunch keeps its original raise", seed: delayedDeathRelaunchSurvivesStoreOutage},
		// A turn of the implementer that confirmed the task its phase's entry was given and ended an
		// hour ago before that prompt's result came: the claim is idle holding the task that turn
		// confirmed and took, whose row stays until that turn's result (pending_task_deliveries).
		{name: "an idle claim holding a task a turn confirmed, whose result is pending, is idle since that turn's end", seed: func(r *onItsWayRig) (string, time.Time) {
			end := r.before(time.Hour)
			r.claim(claim.RoleImplementer, supervise.StateIdle, time.Time{}, func(c *supervise.Claim) {
				c.LastTurnStart, c.LastTurnEnd = r.before(2*time.Hour), end
				taskQueuedAt(r.before(150 * time.Minute))(c)
				c.Pending.ConfirmedAt = r.before(2 * time.Hour)
			})
			return "idle", end
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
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
