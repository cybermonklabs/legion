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

const onItsWayHolder = "LEGION-208"

type onItsWayRig struct {
	*seeding
	now time.Time
	cfg config.Config
}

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

func (r *onItsWayRig) before(d time.Duration) time.Time {
	return r.now.Add(-d)
}

func (r *onItsWayRig) claim(role claim.Role, state supervise.ClaimState, at time.Time, shape func(*supervise.Claim)) supervise.Claim {
	r.t.Helper()
	return r.claimAt(at, r.shapedClaim(role, state, shape))
}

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

func turnEndedAt(end time.Time) func(*supervise.Claim) {
	return func(c *supervise.Claim) { c.LastTurnStart, c.LastTurnEnd = end.Add(-5*time.Minute), end }
}

func taskQueuedAt(queued time.Time) func(*supervise.Claim) {
	return func(c *supervise.Claim) {
		c.GivenEntry = 1
		c.Pending = &supervise.Delivery{ID: "outbox:1", Task: "Implement " + onItsWayHolder + ".", Phase: phase.Implementing,
			QueuedAt: queued, Generation: 1, Entry: 1}
	}
}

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

func (r *onItsWayRig) released(role claim.Role) {
	r.t.Helper()
	_, _, err := r.st.RecordPodRelease(r.ctx, store.PodRelease{Project: "legion", Issue: onItsWayHolder, Generation: 1,
		Roles: []string{string(role)}, At: r.before(time.Hour)})
	r.must("the release of "+onItsWayHolder+"'s pod", err)
}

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

func (r *onItsWayRig) slot() (*api.SlotView, *record.SlotsReading) {
	r.t.Helper()
	var state api.State
	if err := json.Unmarshal(r.served(composition{cfg: r.cfg, now: r.now, startedAt: r.before(4 * time.Hour), armed: true}), &state); err != nil {
		r.t.Fatalf("decode the state: %v", err)
	}
	return state.Issues[onItsWayHolder].Slot, state.Admission.Slots
}

func startingWithTask(state supervise.ClaimState) func(r *onItsWayRig) (string, time.Time) {
	return func(r *onItsWayRig) (string, time.Time) {
		queued := r.before(20 * time.Minute)
		r.claim(claim.RoleImplementer, state, time.Time{}, taskQueuedAt(queued))
		return "working", queued
	}
}
