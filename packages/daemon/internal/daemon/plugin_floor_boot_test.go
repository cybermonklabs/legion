package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const olderPluginEntry int64 = 2

func seedOwedPhase(t *testing.T, r *pauseDaemonRig, issue string, c supervise.Claim) {
	t.Helper()
	r.seed(r.root(issue, phase.Implementing), c)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue, Role: c.Role, Claim: c.Token}); err != nil {
			return err
		}
		_, err := recordtest.SeedEntry(ctx, tx, r.records, issue, c.Role,
			record.RunEntry{Entry: olderPluginEntry, Task: "Implement " + issue + " again: the review asked for a change."}, r.clock.Now().UTC())
		return err
	}); err != nil {
		t.Fatalf("record the run of %s's %s: %v", issue, c.Role, err)
	}
	tag, err := r.pool.Exec(r.ctx, `update claims set given_entry = $2, work_revision = 1, work_revision_op = 'fixture',
		completed_phase_session = session, completed_phase_generation = 1, completed_phase_name = $3,
		completed_phase_task = $4, completed_phase_entry = $2, completed_phase_revision = 1 where token = $1`,
		string(c.Token), olderPluginEntry, string(phase.Implementing), planwords.DefaultTask)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record %s level with entry %d and its completion of that entry: %v", c.Token, olderPluginEntry, err)
	}
}

func olderPluginStarts(t *testing.T, r *pauseDaemonRig, issue string, role claim.Role) []record.SuperviseRequest {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `select payload from outbox
		where kind = 'supervise' and issue = $1 and payload->>'op' = 'start' and payload->>'role' = $2 order by id`, issue, string(role))
	if err != nil {
		t.Fatalf("read the starts of %s's %s: %v", issue, role, err)
	}
	defer rows.Close()
	var starts []record.SuperviseRequest
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("read a start of %s's %s: %v", issue, role, err)
		}
		var start record.SuperviseRequest
		if err := json.Unmarshal(payload, &start); err != nil {
			t.Fatalf("decode a start of %s's %s: %v", issue, role, err)
		}
		starts = append(starts, start)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the starts of %s's %s: %v", issue, role, err)
	}
	return starts
}

func replacementUp(t *testing.T, r *pauseDaemonRig, token claim.Token) *shim {
	t.Helper()
	launch := lastLaunch(t, r.rt.Runtime, token)
	sh := r.dialShim(launch.BootToken)
	r.eventually("the hello of "+string(token)+"'s replacement to reach its machine", func() bool {
		return r.claim(token).State == supervise.StateShimConnected
	})
	held := r.claim(token)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: held.Session, OmpSessionFile: held.SessionFile,
		AgentID: "older-plugin-replacement", PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s's replacement = %d; body %s", token, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s's replacement %s: %v", token, body, err)
	}
	r.envoy.takeTasks(token, held.Session)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: held.Session, Secret: registered.Secret, Generation: registered.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s's replacement = %d; body %s", token, status, body)
	}
	return sh
}

func firstTaskPublication(t *testing.T, r *pauseDaemonRig, sh *shim, token claim.Token) (supervise.Delivery, rigTask) {
	t.Helper()
	published := sh.task(r.envoy.queueOf(token))
	var sent supervise.Delivery
	r.eventually("the publication of "+string(token)+"'s pending task to be recorded", func() bool {
		p := r.claim(token).Pending
		if p == nil || p.EventID != published.EventID || p.DeliveredAt.IsZero() {
			return false
		}
		sent = *p
		return true
	})
	if published.EventID == "" || published.DedupeKey == "" || published.Holder != r.claim(token).Session ||
		sent.ID != published.DeliveryID || !sent.ConfirmedAt.IsZero() {
		t.Fatalf("Envoy stored %+v for %s holding %+v, want its unconfirmed task stored for the replacement", published, token, sent)
	}
	return sent, published
}

// An idle implementer registered below the task floor at the boot, which owes its phase, is level
// with its run's entry and holds no task, gets its phase's resume task with a restart onto the
// current contract: the boot queues that task with the floor (raisePluginFloors,
// workflow's olderPluginTask), the stale-plugin lane relaunches the session once, the task is held
// for the relaunch and put to no process before it, and the replacement, registered at
// api.DaemonAPIVersion, is sent the task at its ready.
//
// Its control (red-run.sh, prs2-plant-no-boot-step.patch): the boot's call of raisePluginFloors
// taken out. The stale-plugin lane still relaunches the session, but no start of the task is
// queued and the claim holds none, and the replacement's ready gives it nothing, since that
// session completed the entry's work (seedOwedPhase), so the test fails right after the relaunch.
func TestTheBootGivesAnOlderPluginsIdleWorkerItsPhaseTaskWithItsRelaunch(t *testing.T) {
	t.Parallel()
	floor := api.TaskPluginFloor()
	r := floorRig(t)
	issue := r.issue(1)
	old := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	old.PluginContract = floor - 1
	seedOwedPhase(t, r, issue, old)
	r.boot()

	r.eventually("the stale-plugin lane's relaunch of the older plugin's session", func() bool {
		return len(r.rt.launchesOf(old.Token)) >= 1
	})
	if starts, c := olderPluginStarts(t, r, issue, old.Role), r.claim(old.Token); len(starts) == 0 && !supervise.HoldsTask(c.Pending) {
		t.Fatalf("the relaunched %s holds no task and the outbox holds no start of it: nothing gave the older plugin's agent its phase's task", old.Token)
	}
	var held supervise.Delivery
	r.eventually("the phase's task held for the relaunch with the floor", func() bool {
		p := r.claim(old.Token).Pending
		if p == nil {
			return false
		}
		held = *p
		return p.MinPluginContract == floor
	})
	if held.Prompted || !held.DeliveredAt.IsZero() || !held.ConfirmedAt.IsZero() || held.Phase != phase.Implementing || held.Generation != 1 ||
		len(r.envoy.tasksTo(old.Token)) != 0 || !strings.Contains(held.Task, "Resume the existing phase work.") || !strings.Contains(held.Task, "Issue: "+issue+".") {
		t.Fatalf("before the replacement came up %s held %+v; want its phase's resume task, put to no process", old.Token, held)
	}
	stored, found, err := r.st.ClaimOfProject(r.ctx, r.project, old.Token)
	if err != nil || !found || stored.Pending == nil || stored.Pending.ID != held.ID || stored.Pending.MinPluginContract != floor {
		t.Fatalf("the store holds %s's task as %+v (found %t, error %v); want %s at floor %d", old.Token, stored.Pending, found, err, held.ID, floor)
	}

	sh := replacementUp(t, r, old.Token)
	sent, published := firstTaskPublication(t, r, sh, old.Token)

	if published.DeliveryID != held.ID || sent.ID != held.ID || !strings.Contains(sent.Task, "Resume the existing phase work.") ||
		!strings.Contains(published.Message, sent.Task) {
		t.Fatalf("Envoy stored %+v for the task %+v; want the phase's resume task %s", published, sent, held.ID)
	}
	if c := r.claim(old.Token); c.PluginContract != api.DaemonAPIVersion() || len(r.rt.launchesOf(old.Token)) != 1 {
		t.Fatalf("%s ends at contract %d after %d launches; want contract %d after one relaunch",
			old.Token, c.PluginContract, len(r.rt.launchesOf(old.Token)), api.DaemonAPIVersion())
	}
}

// An idle implementer registered at or above the task floor at the boot, owing its phase as the
// older plugin's worker above does, is neither restarted nor queued anything: its plugin asks the
// daemon for a task its agent missed.
func TestTheBootLeavesAnIdleWorkerAtTheTaskFloorAlone(t *testing.T) {
	t.Parallel()
	r := floorRig(t)
	issue := r.issue(1)
	current := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	if current.PluginContract < api.TaskPluginFloor() {
		t.Fatalf("the rig's running claim registers contract %d, below the task floor %d", current.PluginContract, api.TaskPluginFloor())
	}
	seedOwedPhase(t, r, issue, current)
	r.boot()

	if starts := olderPluginStarts(t, r, issue, current.Role); len(starts) != 0 {
		t.Fatalf("the boot queued %+v for %s, registered at the floor; want nothing", starts, current.Token)
	}
	handled := make(chan struct{})
	r.supervisor().drained(current.Token, handled)
	testwait.Receive(t, "every event posted to "+string(current.Token)+" before the mark handled", handled)
	if c := r.claim(current.Token); c.Pending != nil || c.State != supervise.StateIdle || len(r.rt.launchesOf(current.Token)) != 0 {
		t.Fatalf("%s at the floor is %s holding %+v after %d launches; want it idle, holding nothing, never relaunched",
			current.Token, c.State, c.Pending, len(r.rt.launchesOf(current.Token)))
	}
}

// An idle implementer registered below the task floor at the boot, holding a task no turn has
// confirmed and that carries no floor, has that delivery given the floor before any relaunch
// (supervise's RaisePluginFloor): the store holds the floor once the daemon serves, the boot
// queues it no second task, and the relaunch's replacement, registered at api.DaemonAPIVersion, is
// sent that delivery as its first Envoy card.
func TestTheBootRaisesTheFloorOfAnOlderPluginsHeldTaskAndItsRelaunchCarriesIt(t *testing.T) {
	t.Parallel()
	floor := api.TaskPluginFloor()
	r := floorRig(t)
	issue := r.issue(1)
	old := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	old.PluginContract = floor - 1
	task := supervise.Delivery{ID: "outbox:9701", Task: "Implement " + issue + ": the task the daemon before this one queued.",
		Phase: phase.Implementing, Generation: 1, QueuedAt: r.clock.Now().UTC()}
	old.Pending = &task
	r.seed(r.root(issue, phase.Implementing), old)
	r.boot()

	stored, found, err := r.st.ClaimOfProject(r.ctx, r.project, old.Token)
	if err != nil || !found || stored.Pending == nil || stored.Pending.ID != task.ID || stored.Pending.MinPluginContract != floor ||
		stored.Pending.Prompted || !stored.Pending.DeliveredAt.IsZero() || !stored.Pending.ConfirmedAt.IsZero() || len(r.envoy.tasksTo(old.Token)) != 0 {
		t.Fatalf("once the daemon serves the store holds %s's task as %+v (found %t, error %v); want %s unpublished at floor %d",
			old.Token, stored.Pending, found, err, task.ID, floor)
	}
	r.eventually("the stale-plugin lane's relaunch of the older plugin's session", func() bool {
		return len(r.rt.launchesOf(old.Token)) >= 1
	})
	if starts := olderPluginStarts(t, r, issue, old.Role); len(starts) != 0 {
		t.Fatalf("the boot queued %+v for %s, which holds its task; want nothing", starts, old.Token)
	}

	sh := replacementUp(t, r, old.Token)
	sent, published := firstTaskPublication(t, r, sh, old.Token)

	if published.DeliveryID != task.ID || sent.ID != task.ID || sent.MinPluginContract != floor || !strings.Contains(published.Message, task.Task) {
		t.Fatalf("Envoy stored %+v for the task %+v; want %s carrying %q at floor %d", published, sent, task.ID, task.Task, floor)
	}
	if len(r.rt.launchesOf(old.Token)) != 1 {
		t.Fatalf("%s was launched %d times; want one relaunch", old.Token, len(r.rt.launchesOf(old.Token)))
	}
}

func ownerStepNotices(t *testing.T, r *pauseDaemonRig, issue string) int {
	t.Helper()
	var queued int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3`,
		issue, string(record.OutboxKindNotice), string(record.OwnerStepNotice)).Scan(&queued); err != nil {
		t.Fatalf("count the owner-step notices of %s: %v", issue, err)
	}
	return queued
}

func ownerStepReceipts(t *testing.T, r *pauseDaemonRig, issue string) map[int64]string {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `select starts, owner_told_session from step_starts
		where issue = $1 and kind = 'step' and place = 5 and owner_told_session <> '' order by starts`, issue)
	if err != nil {
		t.Fatalf("read the receipts of %s's owner steps: %v", issue, err)
	}
	defer rows.Close()
	receipts := map[int64]string{}
	for rows.Next() {
		var starts int64
		var session string
		if err := rows.Scan(&starts, &session); err != nil {
			t.Fatalf("read a receipt of %s's owner step: %v", issue, err)
		}
		receipts[starts] = session
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the receipts of %s's owner steps: %v", issue, err)
	}
	return receipts
}

// An idle architect registered below the task floor at the boot, the issue's own owner at an open
// acceptance and holding no task, is told that acceptance exactly once across the boot and the
// relaunch, and only what reaches the replacement counts: the task put to it, or an owner-step
// notice the listener took for it. The boot queues the owner step as a floored start naming run 1
// (workflow's olderPluginOwnerStep), which sets off no catch-up of the running architect and queues
// no notice, and the stale-plugin lane relaunches the session; the task is held for the relaunch,
// bound to run 1 (supervise.Delivery.OwnerStep). Two ways on from there:
//
//   - run 1 began under a launch of the rebuilt role catalog and records that launch (its start
//     totals), as a run a current daemon started does, and the relaunch runs the same catalog, so
//     run 1 stays open: Envoy stores the held task for the replacement, the ready's catch-up passes
//     over an owner holding that task of the open run (workflow's ownerHoldsAcceptanceTask), so the
//     listener takes no owner-step notice, and the turn that takes the task records that the step
//     reached the session (ownerToldStore). Its control: prs2-plant-owner-holds-task.patch;
//   - run 1 records no launch and launch 1 no catalog, as an older daemon left them, so the relaunch
//     onto the rebuilt catalog ends run 1 and opens run 2 of the same step before its ready
//     (workflow's splitAtProfile): the held task of run 1 is dropped at the send and never put to
//     the replacement, and the ready's catch-up tells run 2 by the one owner-step notice the
//     listener takes. Its control: prs2-plant-split-notice-stale.patch, under which run 2's notice
//     is finished untaken.
func TestTheBootTellsAnOlderPluginsOwnerItsAcceptanceOnce(t *testing.T) {
	t.Parallel()
	floor := api.TaskPluginFloor()
	boot := func(t *testing.T, keep bool) (*pauseDaemonRig, string, supervise.Claim, supervise.Delivery) {
		t.Helper()
		r := floorRig(t)
		issue := r.issue(1)
		old := r.running(issue, claim.RoleArchitect, supervise.StateIdle)
		old.PluginContract = floor - 1
		if keep {
			old.LaunchProfile = runtime.RebuiltRoleProfile
		}
		root := r.root(issue, phase.Accepting)
		root.Status, root.DispatchStatus = "needs_review", "needs_review"
		r.seed(root, old)
		seedAcceptanceRun(t, r.pool, issue, "default", 1, old.Token, record.RunOpen, r.clock.Now().UTC().Add(-time.Hour))
		if keep {
			if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				run, found, err := r.records.LatestRun(ctx, tx, issue, record.StepPlace{Task: "default", Kind: record.PlaceStep, Place: 5})
				if err != nil || !found {
					return errors.Join(err, errors.New("no run 1 of the acceptance"))
				}
				return r.records.KeepStartTotals(ctx, tx, run.Ref, record.StartTotals{Generation: 1, FromZero: 1})
			}); err != nil {
				t.Fatalf("record that run 1 began under launch 1: %v", err)
			}
		}
		r.boot()
		r.eventually("the stale-plugin lane's relaunch of the older plugin's architect", func() bool {
			return len(r.rt.launchesOf(old.Token)) >= 1
		})
		var held supervise.Delivery
		r.eventually("the owner step held for the relaunch with the floor", func() bool {
			p := r.claim(old.Token).Pending
			if p == nil {
				return false
			}
			held = *p
			return p.MinPluginContract == floor
		})
		want := supervise.OwnerStepRun{Task: "default", Kind: "step", Place: 5, Starts: 1}
		if held.Prompted || !held.DeliveredAt.IsZero() || len(r.envoy.tasksTo(old.Token)) != 0 ||
			held.Phase != phase.Accepting || !strings.Contains(held.Task, "Issue: "+issue+".") || held.OwnerStep == nil {
			t.Fatalf("before the replacement came up %s held %+v; want an owner step of the acceptance, put to no process", old.Token, held)
		}
		if *held.OwnerStep != want {
			t.Fatalf("before the replacement came up %s held the owner step of run %+v; want run %+v", old.Token, *held.OwnerStep, want)
		}
		if queued := ownerStepNotices(t, r, issue); queued != 0 {
			t.Fatalf("before the relaunch's ready %d owner-step notices of %s were queued; want none: the floored start is the one telling", queued, issue)
		}
		return r, issue, old, held
	}
	up := func(t *testing.T, r *pauseDaemonRig, issue string, token claim.Token) *shim {
		t.Helper()
		r.eventually("the boot's owner-step start to have run", func() bool {
			var starts int
			if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = $2 and payload ? 'ownerStep'`,
				issue, string(record.OutboxKindSupervise)).Scan(&starts); err != nil {
				t.Fatalf("count the owner-step starts of %s: %v", issue, err)
			}
			return starts == 0
		})
		return replacementUp(t, r, token)
	}
	readyApplied := func(t *testing.T, r *pauseDaemonRig, token claim.Token) {
		t.Helper()
		id := terminalEventID(r.claim(token), supervise.StateReady)
		r.eventually("the replacement's ready fact to commit", func() bool {
			var applied bool
			if err := r.pool.QueryRow(r.ctx, `select exists (select 1 from processed_events where source = $1 and event_id = $2)`,
				terminalSource, id).Scan(&applied); err != nil {
				t.Fatalf("read whether %s was applied: %v", id, err)
			}
			return applied
		})
	}
	noticesTaken := func(r *pauseDaemonRig, issue string, token claim.Token) int {
		n := 0
		for _, published := range r.envoy.publishedTo(token) {
			if published.message == noticeSummary(record.OwnerStepNotice, issue) {
				n++
			}
		}
		return n
	}
	t.Run("the relaunch keeps run 1, and the held task is the one telling", func(t *testing.T) {
		t.Parallel()
		r, issue, old, held := boot(t, true)
		sh := up(t, r, issue, old.Token)
		sent, published := firstTaskPublication(t, r, sh, old.Token)
		if published.DeliveryID != held.ID || sent.ID != held.ID || !strings.Contains(published.Message, held.Task) {
			t.Fatalf("Envoy stored %+v for the task %+v; want the held owner step %s", published, sent, held.ID)
		}
		readyApplied(t, r, old.Token)
		if testwait.Holds(3*time.Second, 100*time.Millisecond, func() bool { return noticesTaken(r, issue, old.Token) != 0 }) {
			t.Fatalf("after the replacement's ready the listener took %d owner-step notices of %s; want none: the held task is the one telling",
				noticesTaken(r, issue, old.Token), issue)
		}
		if receipts := ownerStepReceipts(t, r, issue); len(receipts) != 0 {
			t.Fatalf("publishing the card recorded owner-step receipts %v before the replacement took it", receipts)
		}
		sh.send(envoyCard(published.EventID))
		sh.send(shimwire.AgentStart{})
		session := r.claim(old.Token).Session
		r.eventually("the turn that took the held task to record that run 1's owner step reached the session", func() bool {
			return ownerStepReceipts(t, r, issue)[1] == session
		})
		if taken := noticesTaken(r, issue, old.Token); taken != 0 {
			t.Fatalf("after the turn the listener took %d owner-step notices of %s; want none", taken, issue)
		}
	})
	t.Run("a relaunch onto another catalog splits the run, and run 2's notice is the one telling", func(t *testing.T) {
		t.Parallel()
		r, issue, old, held := boot(t, false)
		sh := up(t, r, issue, old.Token)
		sent, published := firstTaskPublication(t, r, sh, old.Token)
		if published.DeliveryID == held.ID || sent.ID == held.ID {
			t.Fatalf("Envoy stored %+v, the held owner step of run 1, which the split ended; want it dropped", published)
		}
		readyApplied(t, r, old.Token)
		heldPut := func() bool {
			for _, published := range r.envoy.tasksTo(old.Token) {
				if published.DeliveryID == held.ID {
					return true
				}
			}
			return false
		}
		session := r.claim(old.Token).Session
		r.eventually("the listener to take run 2's owner-step notice for the replacement", func() bool {
			return noticesTaken(r, issue, old.Token) >= 1 || heldPut()
		})
		r.eventually("the telling of run 2's owner step to record whom it reached", func() bool {
			return heldPut() || ownerStepReceipts(t, r, issue)[2] != ""
		})
		once := func() bool {
			receipts := ownerStepReceipts(t, r, issue)
			return !heldPut() && noticesTaken(r, issue, old.Token) == 1 && len(receipts) == 1 && receipts[2] == session
		}
		if !once() || testwait.Holds(3*time.Second, 100*time.Millisecond, func() bool { return !once() }) {
			t.Fatalf("after the replacement's ready the listener took %d owner-step notices of %s, the step reached %v, and the held task of run 1 was put: %t; want run 2's notice alone",
				noticesTaken(r, issue, old.Token), issue, ownerStepReceipts(t, r, issue), heldPut())
		}
	})
}
