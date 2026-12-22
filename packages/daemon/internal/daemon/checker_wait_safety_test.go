package daemon

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A waiting production check shares its pod with an active role. The unowned-pod pass must not
// take that pod while the role runs, or after it stops if the workspace contains unpushed work.
// Once a later start has made the decline stale and a clean read succeeds, the same pass can
// release the pod without changing the waiting check.
func TestAWaitingCheckerUnownedReleaseKeepsUnpushedWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newIdleRig(t)
	checker := mustClaimToken(t, rig.issue.Key, claim.RoleTester)
	if err := rig.st.PutClaim(ctx, supervise.Claim{Token: checker, Project: "legion", Tree: rig.issue.Tree,
		Issue: rig.issue.Key, Role: claim.RoleTester, TreeEpoch: 1, Generation: 1,
		State: supervise.StateQueued, Session: "ses-checker"}); err != nil {
		t.Fatalf("store the waiting checker: %v", err)
	}
	check := openCheck(rig.issue, "a-merged-commit")
	check.Role, check.LookOpen = claim.RoleTester, false
	wake := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	check.WakeAt = &wake
	putProductionCheck(t, rig.pool, rig.issues, check)
	if err := rig.machine.Handle(ctx, supervise.StreamTurnStart{Claim: rig.token}); err != nil {
		t.Fatalf("start the independent role's turn: %v", err)
	}
	rig.machine.Wait()

	before := readCheckOpenedAt(t, rig.pool, rig.issues, check)
	rig.rt.ScriptIssuePod(rig.issue.Key, "pod-a")
	rig.rt.ScriptWorkspaceWork(rig.issue.Key, idleRigUnpushed)

	// The live implementer is the independent role, not the checker.
	rig.passes(t, 1)
	if asked := rig.rt.teardownsAsked(); len(asked) != 0 || rig.marked(t) {
		t.Fatalf("a live role's pod was marked or taken: marked=%t teardowns=%v", rig.marked(t), asked)
	}
	if c := rig.storedClaim(t, rig.token); c.State != supervise.StateWorking || c.Locator == nil {
		t.Fatalf("the independent role is %s at %+v, want it live in its pod", c.State, c.Locator)
	}

	// With both roles stopped, the actual unowned release path reads and declines the workspace.
	if err := rig.machine.Handle(ctx, supervise.StreamTurnEnd{Claim: rig.token}); err != nil {
		t.Fatalf("end the independent role's turn: %v", err)
	}
	rig.machine.Wait()
	rig.stoppedImplementer(t, false)
	rig.wrote(t, checker, 30)
	rig.passes(t, 1)
	var started int64
	var pod string
	if err := rig.pool.QueryRow(ctx, `select started_row, pod_uid from idle_release_declines where issue = $1 and reason = $2`,
		rig.issue.Key, pods.DeclineUnpushedWork).Scan(&started, &pod); err != nil || pod != "pod-a" {
		t.Fatalf("the unpushed decline = start %d pod %q (%v), want pod-a", started, pod, err)
	}
	rig.passes(t, 2)
	if asked := rig.rt.teardownsAsked(); len(asked) != 0 || rig.marked(t) {
		t.Fatalf("the unpushed pod was marked or taken: marked=%t teardowns=%v", rig.marked(t), asked)
	}
	if holds := holdsOf(t, rig, workflow.IdleHoldUnownedUnpushedWork); len(holds) != 1 {
		t.Fatalf("unpushed-work holds = %+v, want one", holds)
	}
	if got := readCheckOpenedAt(t, rig.pool, rig.issues, check); !reflect.DeepEqual(got, before) {
		t.Fatalf("the pass changed the waiting check: %+v -> %+v", before, got)
	}

	// A later start makes the old decline stale; a clean read is the positive release control.
	if _, err := rig.pool.Exec(ctx, `update claims set last_start_row = $2, updated_at = now() - interval '30 minutes' where token = $1`, string(rig.token), started+1); err != nil {
		t.Fatalf("record a later start: %v", err)
	}
	rig.rt.ScriptWorkspaceWork(rig.issue.Key, runtime.WorkspaceWork{Head: idleRigUnpushed.Head})
	// The same clean and otherwise eligible pod must stay while project release owns teardown.
	mark := &projectRelease{}
	if !mark.mark() {
		t.Fatal("set the project release mark")
	}
	rig.w.releaseMark = mark
	rig.w.idlePass(ctx)
	rig.drain(t)
	if rig.marked(t) || len(rig.rt.teardownsAsked()) != 0 {
		t.Fatalf("the unowned pass marked or tore down a pod during project release: %+v", rig.rt.teardownsAsked())
	}
	mark.unmark()
	rig.w.idlePass(ctx)
	rig.drain(t)
	if asked := rig.rt.teardownsAsked(); !reflect.DeepEqual(asked, []string{"ReleaseIssue"}) {
		t.Fatalf("clean workspace teardowns = %v, want one release", asked)
	}
	if got := readCheckOpenedAt(t, rig.pool, rig.issues, check); !reflect.DeepEqual(got, before) {
		t.Fatalf("the release changed the waiting check: %+v -> %+v", before, got)
	}
}

// The checker reports pending on a real daemon and shares its pod with an architect in a turn.
// Once both roles stop, the launcher's real workspace read must keep their unpushed work. The
// separate clean pod proves that the daemon's unowned-pod pass and teardown actually ran. Once the
// work is gone and a turn has run, the pod goes only after the launcher reads it clean and once
// nothing waits for a role of it. The decline's notice to the root architect, whose session ended,
// is taken by the standing: in verifying, the root in the workflow, the notice starts the architect
// again (the outbox's wakeRootForNotice), its live claim keeps the pod while it takes the notice,
// and it is then stopped again; done, the root out of the workflow, the notice waits for the
// architect and holds the pod until the operator's start brings the architect back; in a lingering
// tree the notice goes to the controller.
func TestAWaitingCheckerKeepsUnpushedWorkAndAnotherActiveRolesPod(t *testing.T) {
	t.Parallel()
	for _, standing := range []string{"verifying", "done", "lingering"} {
		t.Run(standing, func(t *testing.T) {
			rig := newIdleWakeRigWith(t, idleRigOptions{Clock: supervise.RealClock{}, BeforeBoot: func(r *idleWakeRig) {
				r.cfg.Projects[r.cfg.Project] = config.Project{ProductionCheck: claim.RoleImplementer}
				r.cfg.ProductionCheckBound = 2 * time.Hour
			}}, nil, "safety", "control")
			issue, control := rig.issue("safety"), rig.issue("control")

			enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, issue.key,
				record.SuperviseRequest{Op: "start", Tree: issue.tree, Role: claim.RoleArchitect, Generation: 1}, time.Now()))
			architect := issue
			architect.role = claim.RoleArchitect
			rig.awaitResumed(architect, 1)
			rig.agents.setPlan(issue.key, string(architect.role), idleRigPlan{TakeTurn: true, HoldTurn: true})
			status, body := rig.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(rig.token(architect))+"/deliver",
				api.DeliverRequest{Task: "Keep this independent turn active."}, true)
			if status != http.StatusOK && status != http.StatusAccepted {
				t.Fatalf("deliver the architect's task = %d %s", status, body)
			}
			idleRigEventually(t, "the independent architect's turn to start", func() bool {
				return claimHeldIn(rig.api.claim(rig.token(architect)), supervise.StateWorking, nil)
			})

			at, state := phase.Done, "done"
			var linger *time.Time
			if standing == "verifying" {
				at, state = phase.Verifying, "testing"
			}
			if standing == "lingering" {
				until := time.Now().Add(idleRigLinger)
				linger = &until
			}
			rig.board.show(issue.key, state)
			rig.board.mu.Lock()
			if rig.board.unreadChecks == nil {
				rig.board.unreadChecks = map[string]bool{}
			}
			rig.board.unreadChecks[issue.key] = standing == "verifying"
			rig.board.mu.Unlock()
			if _, err := rig.pool.Exec(t.Context(), `update issues set phase = $2, status = $3, linger_until = $4 where key = $1`,
				issue.key, string(at), state, linger); err != nil {
				t.Fatalf("set %s standing: %v", standing, err)
			}
			check := checkerSafetyPending(t, rig, issue)
			beforeIssue := *readIssue(t, rig.pool, issue.key)
			checkerSafetySuspend(t, rig, issue)

			// A separate clean unowned pod is actually deleted while the architect's turn runs.
			starts := rig.pods.starts(issue.pod)
			rig.stopRole(control)
			rig.awaitUnownedReleased(control)
			if c := rig.api.claim(rig.token(architect)); !claimHeldIn(c, supervise.StateWorking, nil) || c.Locator == nil {
				t.Fatalf("the architect is %s with locator %+v, want its turn still running", c.State, c.Locator)
			}
			if !rig.kube.pod(issue.pod) || rig.kube.sandbox(issue.pod) == nil || !rig.kube.disk(issue.pod) || rig.pods.starts(issue.pod) != starts {
				t.Fatal("the waiting checker's pod, Sandbox or disk did not survive the unowned-pod pass")
			}

			// The launcher's read uses the issue's own real jj workspace, not the role's scripted shim
			// reply.
			path := filepath.Join(rig.pods.issueWorkspace(issue.key), "checker-safety-unpushed.txt")
			const work = "unpublished work of the waiting checker's pod\n"
			if err := os.WriteFile(path, []byte(work), 0o600); err != nil {
				t.Fatalf("write unpushed workspace work: %v", err)
			}
			rig.agents.setPlan(issue.key, string(architect.role), idleRigPlan{TakeTurn: true})
			idleRigEventually(t, "the independent architect's turn to finish", func() bool {
				return claimHeldIn(rig.api.claim(rig.token(architect)), supervise.StateIdle, nil)
			})
			// The runtime's first controller tick, a minute after the daemon started, can write the
			// architect a notice: in verifying, each term that holds the close (close-wait-standing,
			// once a UTC day). The architect is live here, so each such notice reaches it now, and
			// none starts it again in the middle of what follows.
			idleRigEventually(t, "the first controller tick and each notice it wrote the architect", func() bool {
				if rig.logged("admission: pass", map[string]string{"fact": "intake.ControllerTick"}) == 0 {
					return false
				}
				if standing == "lingering" {
					return true
				}
				c := rig.api.claim(rig.token(architect))
				return len(checkerSafetyNotices(t, rig, issue)) == 0 && claimHeldIn(c, supervise.StateIdle, nil) && c.Pending == nil &&
					(standing != "verifying" || slices.Contains(checkerSafetyTold(rig, issue, architect.role, 0), string(record.CloseWaitStandingNotice)))
			})
			relayed := len(rig.agents.messages(issue.key, string(architect.role)))
			checkerSafetySuspend(t, rig, architect)
			idleRigEventually(t, "the launcher to decline the unowned pod for its changed workspace", func() bool {
				rig.quietIssues(issue)
				if !rig.kube.pod(issue.pod) || rig.kube.sandbox(issue.pod) == nil || !rig.kube.disk(issue.pod) || rig.pods.starts(issue.pod) != starts {
					t.Fatal("the unpushed workspace lost its original pod, Sandbox or disk")
				}
				var changed bool
				err := rig.pool.QueryRow(t.Context(), `select changed from idle_release_declines
					where project = $1 and issue = $2 and reason = $3`, rig.project, issue.key, pods.DeclineUnpushedWork).Scan(&changed)
				if errors.Is(err, pgx.ErrNoRows) {
					return false
				}
				if err != nil {
					t.Fatalf("read the unpushed decline: %v", err)
				}
				if !changed {
					t.Fatal("the launcher's decline did not record the changed working copy")
				}
				return true
			})
			// What keeps the pod after the decline turns on whether a session of the architect takes
			// the decline's workspace-kept notice. In verifying the root is in the workflow, so the
			// notice starts the architect, whose session ended, for it (the outbox's
			// wakeRootForNotice), and the architect's live claim keeps the pod while it takes the
			// notice; then it is stopped again. Its turn on the notice can be a turn after the decline,
			// which then holds the pod no longer (pods.IdleDecline.HoldsUnpushedWork), so a pass marks
			// the release again: the launcher's read finds the unpushed work again and declines it
			// again, and the pod, its Sandbox and its disk stand throughout. Done, the root is out of
			// the workflow and nothing starts the architect, so the notice waits for it, and a delivery
			// that waits for a role of the pod holds the pod before its disk is weighed. In a lingering
			// tree the notice goes to the controller, and the decline holds the pod.
			hold := workflow.IdleHoldUnownedUnpushedWork
			switch standing {
			case "verifying":
				marks := rig.logged(checkerSafetyMark, map[string]string{"issue": issue.key})
				idleRigEventually(t, "the decline's notice to start the architect and reach it", func() bool {
					checkerSafetyStands(t, rig, issue, starts, marks)
					return slices.Contains(checkerSafetyTold(rig, issue, architect.role, relayed), string(record.WorkspaceKeptNotice))
				})
				checkerSafetyArchitectTakesItsNotices(t, rig, issue, architect)
				marks, declined := rig.logged(checkerSafetyMark, map[string]string{"issue": issue.key}),
					rig.logged(checkerSafetyDeclined, map[string]string{"issue": issue.key})
				kept := checkerSafetyKept(rig, issue, hold)
				idleRigEventually(t, "a pass to keep the pod for its unpushed work once each release marked is declined", func() bool {
					rig.quietIssues(issue)
					if !rig.kube.pod(issue.pod) || rig.kube.sandbox(issue.pod) == nil || !rig.kube.disk(issue.pod) || rig.pods.starts(issue.pod) != starts {
						t.Fatal("the unpushed workspace lost its original pod, Sandbox or disk")
					}
					// A decline is read once each mark's read is answered: so the declines since the stop
					// trail the marks by at most the one read running, and never pass them.
					marked := rig.logged(checkerSafetyMark, map[string]string{"issue": issue.key}) - marks
					refused := rig.logged(checkerSafetyDeclined, map[string]string{"issue": issue.key, "hold": hold.String()}) - declined
					if refused > marked || marked > refused+1 {
						t.Fatalf("since the architect stopped, passes marked %d releases of the unpushed pod and its reads declined %d", marked, refused)
					}
					return marked == refused && checkerSafetyKept(rig, issue, hold) > kept
				})
			case "done":
				hold = workflow.IdleHoldUnownedDelivery
			}
			// Every pass from here on keeps the pod for that hold and marks no release of it.
			kept, marks := checkerSafetyKept(rig, issue, hold), rig.logged(checkerSafetyMark, map[string]string{"issue": issue.key})
			idleRigEventually(t, "two more passes to keep the unpushed pod as "+hold.String(), func() bool {
				rig.quietIssues(issue)
				checkerSafetyStands(t, rig, issue, starts, marks)
				var changed bool
				if err := rig.pool.QueryRow(t.Context(), `select changed from idle_release_declines
					where project = $1 and issue = $2 and reason = $3`, rig.project, issue.key, pods.DeclineUnpushedWork).Scan(&changed); err != nil || !changed {
					t.Fatalf("the unpushed decline after a pass has changed=%t, error %v", changed, err)
				}
				return checkerSafetyKept(rig, issue, hold) >= kept+2
			})
			contents, err := os.ReadFile(path)
			if err != nil || string(contents) != work {
				t.Fatalf("the workspace work is %q, error %v; want %q", contents, err, work)
			}
			if got := readCheckOpenedAt(t, rig.pool, rig.records, check); !reflect.DeepEqual(got, check) {
				t.Fatalf("the pod pass changed the waiting check: %+v -> %+v", check, got)
			}
			if got := readIssue(t, rig.pool, issue.key); got.Phase != beforeIssue.Phase || got.Status != beforeIssue.Status ||
				got.Generation != beforeIssue.Generation || (got.LingerUntil == nil) != (beforeIssue.LingerUntil == nil) ||
				(got.LingerUntil != nil && !got.LingerUntil.Equal(*beforeIssue.LingerUntil)) {
				t.Fatalf("the pod pass changed the issue's standing: %+v -> %+v", beforeIssue, *got)
			}
			// Remove the work, then make a real turn after the decline. The decline then holds the pod
			// no longer (pods.IdleDecline.HoldsUnpushedWork), so the release that takes it must have the
			// launcher read the workspace again first. The checker's session ended, so the operator's
			// task waits on its claim, and the operator's retry is the start that brings the claim back
			// and sends it the task.
			if err := os.Remove(path); err != nil {
				t.Fatalf("clear the test's workspace work: %v", err)
			}
			const cleared = "Read the workspace after its work was cleared."
			prompted := len(rig.agents.prompts(issue.key, string(issue.role)))
			rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true})
			status, body = rig.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(rig.token(issue))+"/deliver",
				api.DeliverRequest{Task: cleared}, true)
			if status != http.StatusOK && status != http.StatusAccepted {
				t.Fatalf("deliver a task to the stopped checker = %d %s", status, body)
			}
			rig.retry(issue, false)
			idleRigEventually(t, "the checker to start, take the task and finish its turn after the decline", func() bool {
				c := rig.api.claim(rig.token(issue))
				return idleRigCount(rig.agents.prompts(issue.key, string(issue.role))[prompted:], cleared) == 1 &&
					claimHeldIn(c, supervise.StateIdle, nil) && c.Pending == nil
			})
			checkerSafetySuspend(t, rig, issue)
			reads := rig.logged(checkerSafetyCleanRead, map[string]string{"issue": issue.key})
			switch standing {
			case "verifying":
				// Each notice the architect was owed — the first controller tick's word of what holds
				// the close and the decline's workspace-kept notice — reached it, and it was stopped
				// again; nothing waits for a role of the pod.
				told := checkerSafetyTold(rig, issue, architect.role, 0)
				for _, kind := range []string{string(record.CloseWaitStandingNotice), string(record.WorkspaceKeptNotice)} {
					if !slices.Contains(told, kind) {
						t.Fatalf("the architect was told %v, want %s among them", told, kind)
					}
				}
				checkerSafetyArchitectTakesItsNotices(t, rig, issue, architect)
			case "done":
				// The decline's workspace-kept notice still waits for the architect, and the delivery
				// holds the pod with no read of its workspace.
				want := []string{string(record.WorkspaceKeptNotice)}
				var waiting []string
				kept, marks = checkerSafetyKept(rig, issue, workflow.IdleHoldUnownedDelivery), rig.logged(checkerSafetyMark, map[string]string{"issue": issue.key})
				idleRigEventually(t, "two passes after the clean turn to keep the pod for the architect's notice", func() bool {
					rig.quietIssues(issue)
					checkerSafetyStands(t, rig, issue, starts, marks)
					waiting = checkerSafetyNotices(t, rig, issue)
					if slices.ContainsFunc(waiting, func(kind string) bool { return !slices.Contains(want, kind) }) {
						t.Fatalf("the notices %v wait for the architect, want only %v", waiting, want)
					}
					return slices.Equal(waiting, want) && checkerSafetyKept(rig, issue, workflow.IdleHoldUnownedDelivery) >= kept+2
				})
				if got := rig.logged(checkerSafetyCleanRead, map[string]string{"issue": issue.key}); got != reads {
					t.Fatalf("the launcher read the pod %d times while the architect's notices %v waited, want none", got-reads, waiting)
				}
				// The operator's start brings the architect back; it is told the notice that waited for
				// it, and once it stops again nothing waits for a role of the pod.
				rig.retry(architect, false)
				idleRigEventually(t, "the architect to come back and be told its notice", func() bool {
					return slices.Contains(checkerSafetyTold(rig, issue, architect.role, relayed), string(record.WorkspaceKeptNotice))
				})
				checkerSafetyArchitectTakesItsNotices(t, rig, issue, architect)
			}
			rig.awaitUnownedReleased(issue)
			if rig.logged(checkerSafetyCleanRead, map[string]string{"issue": issue.key}) <= reads {
				t.Fatal("the pod was released with no clean read of its workspace after the clean turn")
			}
			if got := readCheckOpenedAt(t, rig.pool, rig.records, check); !reflect.DeepEqual(got, check) {
				t.Fatalf("the clean release changed the waiting check: %+v -> %+v", check, got)
			}
			rig.kube.requireServed(t)
		})
	}
}

// checkerSafetyMark is the line of a pass that marks the release of a pod no claim owns
// (workflowRuntime.releaseUnownedPod), and checkerSafetyCleanRead the line of that release's read
// that found nothing origin lacks, after which the teardown goes on (outbox.checkIssueWorkspace).
const (
	checkerSafetyMark      = "unowned release: releasing an issue's pod, which no claim of it can use"
	checkerSafetyCleanRead = "outbox: the release read the issue's workspace and found nothing that no branch or tag on origin holds; the release goes on"
	// checkerSafetyDeclined is the line of a release whose read declined the pod: it stays with
	// its workspace, under the hold the read found (outbox.checkIssueWorkspace).
	checkerSafetyDeclined = "outbox: the release of an issue's pod is declined, and the pod stays with its workspace"
)

// checkerSafetyKept is how many passes have kept the issue's pod for hold.
func checkerSafetyKept(rig *idleWakeRig, issue idleRigIssue, hold workflow.IdleHold) int {
	return rig.logged("unowned release: the pod is kept", map[string]string{"issue": issue.key, "hold": hold.String()})
}

// checkerSafetyStands fails the test unless the issue's pod, Sandbox and disk stand, its launchers
// started starts times, and no pass marked a release of it beyond the marks counted.
func checkerSafetyStands(t *testing.T, rig *idleWakeRig, issue idleRigIssue, starts, marks int) {
	t.Helper()
	if !rig.kube.pod(issue.pod) || rig.kube.sandbox(issue.pod) == nil || !rig.kube.disk(issue.pod) || rig.pods.starts(issue.pod) != starts {
		t.Fatal("the kept workspace lost its original pod, Sandbox or disk")
	}
	if got := rig.logged(checkerSafetyMark, map[string]string{"issue": issue.key}); got != marks {
		t.Fatalf("a pass marked %d releases of the kept pod", got-marks)
	}
}

// checkerSafetyNotices is the kind of each notice row of the issue the outbox still holds, sorted.
func checkerSafetyNotices(t *testing.T, rig *idleWakeRig, issue idleRigIssue) []string {
	t.Helper()
	rows, err := rig.pool.Query(t.Context(), `select payload->>'kind' from outbox where issue = $1 and kind = 'notice' order by 1`, issue.key)
	if err != nil {
		t.Fatalf("read the notices of %s: %v", issue.key, err)
	}
	kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the notices of %s: %v", issue.key, err)
	}
	return kinds
}

// checkerSafetyTold is the kind of each notice the role's session was relayed after its first from
// messages, in the order it was relayed.
func checkerSafetyTold(rig *idleWakeRig, issue idleRigIssue, role claim.Role, from int) []string {
	var kinds []string
	for _, message := range rig.agents.messages(issue.key, string(role))[from:] {
		var notice struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal([]byte(message.Text), &notice) == nil && notice.Kind != "" {
			kinds = append(kinds, notice.Kind)
		}
	}
	return kinds
}

// checkerSafetySuspend sends the same daemon suspension row as a workflow stop.
func checkerSafetySuspend(t *testing.T, rig *idleWakeRig, issue idleRigIssue) {
	t.Helper()
	token := rig.token(issue)
	enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, issue.key,
		record.SuperviseRequest{Op: "end_session", Tree: issue.tree, Role: issue.role, Generation: 1, Reason: "the proof stops this role"}, time.Now()))
	idleRigEventually(t, "the daemon to stop "+string(token), func() bool {
		c := rig.api.claim(token)
		return claimHeldIn(c, supervise.StateQueued, nil) && c.Locator == nil
	})
}

// checkerSafetyArchitectTakesItsNotices waits until no notice of the issue waits and the root
// architect stands queued with no process: a held notice starts the architect, whose session
// ended, again (the outbox's wakeRootForNotice), and each launch can queue it a catch-up notice, so
// it is stopped only once it runs holding nothing — ready after a start that gave it no turn, or
// idle after one — with no notice waiting, since a stop before a notice reached it would start it
// again.
func checkerSafetyArchitectTakesItsNotices(t *testing.T, rig *idleWakeRig, issue, architect idleRigIssue) {
	t.Helper()
	idleRigEventually(t, "every notice of "+issue.key+" to reach its architect and the architect to stop again", func() bool {
		c := rig.api.claim(rig.token(architect))
		if len(checkerSafetyNotices(t, rig, issue)) != 0 || c.Pending != nil {
			return false
		}
		// The view serves ready and idle as one word out of a turn.
		switch {
		case claimHeldIn(c, supervise.StateQueued, nil):
			return c.Locator == nil
		case claimHeldIn(c, supervise.StateReady, nil):
			checkerSafetySuspend(t, rig, architect)
		}
		return false
	})
}

// checkerSafetyPending starts a named look and reports it pending through the checker session.
func checkerSafetyPending(t *testing.T, rig *idleWakeRig, issue idleRigIssue) record.ProductionCheck {
	t.Helper()
	before := len(rig.agents.prompts(issue.key, string(issue.role)))
	read := readIssue(t, rig.pool, issue.key)
	check := openCheck(*read, idleRigHead(issue.key))
	check.OpenedAt = time.Now().UTC().Truncate(time.Microsecond)
	check.BoundAt = check.OpenedAt.Add(2 * time.Hour)
	check.LookWakeAt, check.LastWakeAt = &check.OpenedAt, &check.OpenedAt
	check.LookID, check.LookIDOpenedAt, check.LookIDLook = rand.Text(), check.OpenedAt, 1
	check.Generation, check.OpenedGeneration, check.Number, check.Repo = read.Generation, read.Generation, 1, liveRepo
	read.Merge = record.Merge{Repo: liveRepo, Number: 1, SHA: check.MergeSHA, Head: check.MergeSHA, Base: "main", MergedAt: check.OpenedAt.Add(-time.Minute)}
	putOutboxIssue(t, rig.pool, rig.records, *read)
	putProductionCheck(t, rig.pool, rig.records, check)
	enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, issue.key, record.SuperviseRequest{
		Op: "start", Tree: issue.tree, Role: issue.role, Generation: read.Generation, CheckLook: 1,
		CheckOpenedAt: check.OpenedAt, LookID: check.LookID,
		Task: fmt.Sprintf("Production check of %s. Look 1.\nLook id: %s\n", issue.key, check.LookID),
	}, time.Now()))
	enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, issue.key,
		record.CheckBound{OpenedAt: check.OpenedAt}, check.BoundAt))
	enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, issue.key,
		record.CheckLook{Look: 1, OpenedAt: check.OpenedAt}, check.OpenedAt.Add(workflow.CheckLookBound)))
	idleRigEventually(t, "the named look to reach its checking process", func() bool {
		prompts := rig.agents.prompts(issue.key, string(issue.role))
		return len(prompts) >= before && idleRigCount(prompts[before:], check.LookID) == 1
	})
	seen := rig.agents.role(issue.key, string(issue.role))
	status, body := rig.api.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{
		SessionID: seen.Session, Secret: seen.Secret, Tree: issue.tree, Issue: issue.key,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("grant for the checking session = %d %s", status, body)
	}
	var grant api.GrantResponse
	if err := json.Unmarshal(body, &grant); err != nil {
		t.Fatal(err)
	}
	wake := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	status, body = rig.api.request(http.MethodPost, "/legion/v1/handoff/complete", api.HandoffCompleteRequest{
		GrantID: grant.GrantID, CheckOpenedAt: &check.OpenedAt, LookID: check.LookID,
		Verdict: "pending", Summary: "the deployment is pending", WakeAt: &wake,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("report the look pending = %d %s", status, body)
	}
	var pending record.ProductionCheck
	idleRigEventually(t, "the pending report and look retirement to commit", func() bool {
		pending = readCheckOpenedAt(t, rig.pool, rig.records, check)
		var retired bool
		if err := rig.pool.QueryRow(t.Context(), `select not exists (select 1 from outbox
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'retire_look')`, issue.key).Scan(&retired); err != nil {
			t.Fatal(err)
		}
		return pending.Open() && !pending.LookOpen && pending.WakeAt != nil && retired
	})
	return pending
}
