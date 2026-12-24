package daemon

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestUnownedReleaseWaitsForTheOtherRoleWithoutChangingTheProductionCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newIdleRig(t)
	checker := mustClaimToken(t, rig.issue.Key, claim.RoleTester)
	if _, err := rig.st.PutClaim(ctx, supervise.Claim{Token: checker, Project: "legion", Tree: rig.issue.Tree,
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
	rig.w.releaseUnownedPods(ctx)
	rig.drain(t)
	if asked := rig.rt.teardownsAsked(); len(asked) != 0 || rig.marked(t) {
		t.Fatalf("a live role's pod was marked or taken: marked=%t teardowns=%v", rig.marked(t), asked)
	}
	if c := rig.storedClaim(t, rig.token); c.State != supervise.StateWorking || c.Locator == nil {
		t.Fatalf("the independent role is %s at %+v, want it live in its pod", c.State, c.Locator)
	}

	if got := readCheckOpenedAt(t, rig.pool, rig.issues, check); !reflect.DeepEqual(got, before) {
		t.Fatalf("the sweep changed the waiting check: %+v -> %+v", before, got)
	}

	if err := rig.machine.Handle(ctx, supervise.StreamTurnEnd{Claim: rig.token}); err != nil {
		t.Fatalf("end the independent role's turn: %v", err)
	}
	rig.machine.Wait()
	rig.stoppedImplementer(t, false)
	rig.wrote(t, checker, 30)
	if queued := rig.queuedBy(t, func() { rig.w.releaseUnownedPods(ctx) }); !slices.Equal(queued, []string{"issue_release"}) {
		t.Fatalf("after both roles stopped, queued %v; want one release", queued)
	}
	rig.drain(t)
	if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"ReleaseIssue"}) || rig.rt.authorizedTeardowns() != 1 {
		t.Fatalf("teardowns asked = %v, authorized = %d; want one authorized release", asked, rig.rt.authorizedTeardowns())
	}
	if got := readCheckOpenedAt(t, rig.pool, rig.issues, check); !reflect.DeepEqual(got, before) {
		t.Fatalf("the release changed the waiting check: %+v -> %+v", before, got)
	}
}

func TestAWaitingCheckerSharesItsPodUntilTheOtherRoleStops(t *testing.T) {
	t.Parallel()
	run, wait := subtestsAtOnce(t)
	for _, standing := range []string{"verifying", "done", "lingering"} {
		run(standing, func(t *testing.T) {
			rig := newIdleWakeRigWith(t, idleRigOptions{Clock: supervise.RealClock{}, podLoadSettle: tasksRigLoadSettle, BeforeBoot: func(r *idleWakeRig) {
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

			originalPod := rig.livePodUID(issue)
			starts := rig.pods.starts(issue.pod)
			rig.stopRole(control)
			rig.awaitUnownedReleased(control)
			if c := rig.api.claim(rig.token(architect)); !claimHeldIn(c, supervise.StateWorking, nil) || c.Locator == nil {
				t.Fatalf("the architect is %s with locator %+v, want its turn still running", c.State, c.Locator)
			}
			if !rig.kube.pod(issue.pod) || rig.kube.sandbox(issue.pod) == nil || !rig.kube.disk(issue.pod) || rig.pods.starts(issue.pod) != starts {
				t.Fatal("the waiting checker's pod, Sandbox or disk did not survive the unowned-pod pass")
			}

			assertStanding := func() {
				t.Helper()
				if got := readCheckOpenedAt(t, rig.pool, rig.records, check); !reflect.DeepEqual(got, check) {
					t.Fatalf("the pod pass changed the waiting check: %+v -> %+v", check, got)
				}
				if got := readIssue(t, rig.pool, issue.key); got.Phase != beforeIssue.Phase || got.Status != beforeIssue.Status ||
					got.Generation != beforeIssue.Generation || (got.LingerUntil == nil) != (beforeIssue.LingerUntil == nil) ||
					(got.LingerUntil != nil && !got.LingerUntil.Equal(*beforeIssue.LingerUntil)) {
					t.Fatalf("the pod pass changed the issue's standing: %+v -> %+v", beforeIssue, *got)
				}
			}
			assertStanding()
			rig.agents.setPlan(issue.key, string(architect.role), idleRigPlan{TakeTurn: true})
			idleRigEventually(t, "the independent architect's turn to finish", func() bool {
				return claimHeldIn(rig.api.claim(rig.token(architect)), supervise.StateIdle, nil)
			})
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
			const checkerTask = "Check the deployed service."
			prompted := len(rig.agents.prompts(issue.key, string(issue.role)))
			rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true})
			status, body = rig.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(rig.token(issue))+"/deliver",
				api.DeliverRequest{Task: checkerTask}, true)
			if status != http.StatusOK && status != http.StatusAccepted {
				t.Fatalf("deliver a task to the stopped checker = %d %s", status, body)
			}
			rig.retry(issue, false)
			idleRigEventually(t, "the checker to start, take its task and finish the turn", func() bool {
				c := rig.api.claim(rig.token(issue))
				return idleRigCount(rig.agents.prompts(issue.key, string(issue.role))[prompted:], checkerTask) == 1 &&
					claimHeldIn(c, supervise.StateIdle, nil) && c.Pending == nil
			})
			checkerSafetySuspend(t, rig, issue)
			if uid := rig.livePodUID(issue); uid != originalPod {
				t.Fatalf("the retry ran in pod %q, want the original pod %q", uid, originalPod)
			}
			if standing == "verifying" {
				checkerSafetySuspend(t, rig, architect)
				kept := checkerSafetyKept(rig, issue, workflow.IdleHoldVerifying)
				marks := rig.logged(checkerSafetyMark, map[string]string{"issue": issue.key})
				idleRigEventually(t, "two passes to keep the verifying issue's pod", func() bool {
					rig.quietIssues(issue)
					checkerSafetyStands(t, rig, issue, starts, marks)
					return checkerSafetyKept(rig, issue, workflow.IdleHoldVerifying) >= kept+2
				})
				assertStanding()
				rig.kube.requireServed(t)
				return
			}
			if standing == "done" {
				const noticeKind = "phase-finished"
				const summary = "The final test finished."
				enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, issue.key,
					record.Notice{Kind: noticeKind, Role: claim.RoleTester, Phase: phase.Testing, Summary: summary}, time.Now().Add(time.Hour)))
				relayed := len(rig.agents.messages(issue.key, string(architect.role)))
				checkerSafetySuspend(t, rig, architect)
				kept := checkerSafetyKept(rig, issue, workflow.IdleHoldUnownedDelivery)
				marks := rig.logged(checkerSafetyMark, map[string]string{"issue": issue.key})
				idleRigEventually(t, "two sweeps to hold the pod for the waiting notice", func() bool {
					rig.quietIssues(issue)
					checkerSafetyStands(t, rig, issue, starts, marks)
					return slices.Equal(checkerSafetyNotices(t, rig, issue), []string{noticeKind}) &&
						checkerSafetyKept(rig, issue, workflow.IdleHoldUnownedDelivery) >= kept+2
				})
				assertStanding()
				rig.retry(architect, false)
				if _, err := rig.pool.Exec(t.Context(), `update outbox set next_at = now()
					where issue = $1 and kind = 'notice' and payload->>'summary' = $2`, issue.key, summary); err != nil {
					t.Fatalf("make the architect's notice due: %v", err)
				}
				idleRigEventually(t, "the architect to receive the waiting notice", func() bool {
					return slices.Contains(checkerSafetyTold(rig, issue, architect.role, relayed), noticeKind)
				})
				checkerSafetyArchitectTakesItsNotices(t, rig, issue, architect)
			} else {
				checkerSafetySuspend(t, rig, architect)
			}
			rig.awaitUnownedReleased(issue)
			assertStanding()
			rig.kube.requireServed(t)
		})
	}
	wait()
}

const checkerSafetyMark = "unowned release: releasing an issue's pod, which no claim of it can use"

func checkerSafetyKept(rig *idleWakeRig, issue idleRigIssue, hold workflow.IdleHold) int {
	return rig.logged("unowned release: the pod is kept", map[string]string{"issue": issue.key, "hold": hold.String()})
}

func checkerSafetyStands(t *testing.T, rig *idleWakeRig, issue idleRigIssue, starts, marks int) {
	t.Helper()
	if !rig.kube.pod(issue.pod) || rig.kube.sandbox(issue.pod) == nil || !rig.kube.disk(issue.pod) || rig.pods.starts(issue.pod) != starts {
		t.Fatal("the original pod, Sandbox or disk did not survive while the notice waited")
	}
	if got := rig.logged(checkerSafetyMark, map[string]string{"issue": issue.key}); got != marks {
		t.Fatalf("a pass marked %d releases of the kept pod", got-marks)
	}
}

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

func checkerSafetyArchitectTakesItsNotices(t *testing.T, rig *idleWakeRig, issue, architect idleRigIssue) {
	t.Helper()
	idleRigEventually(t, "every notice of "+issue.key+" to reach its architect and the architect to stop again", func() bool {
		c := rig.api.claim(rig.token(architect))
		if len(checkerSafetyNotices(t, rig, issue)) != 0 || c.Pending != nil {
			return false
		}
		switch {
		case claimHeldIn(c, supervise.StateQueued, nil):
			return c.Locator == nil
		case claimHeldIn(c, supervise.StateReady, nil):
			checkerSafetySuspend(t, rig, architect)
		}
		return false
	})
}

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
