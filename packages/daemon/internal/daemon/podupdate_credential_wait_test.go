package daemon

// A launcher of an image before the credential wait starts a child at once, as the App its slot's
// gh files hold, so a start that gives the slot's claim another role waits on its row (the
// outbox's reroleWaitsForCredential). The image drains: the old launcher alone is no drift that
// opens a round, and the pod keeps working until its release. Only such a waiting start opens the
// pod's update round, at once, over a reason of runtime.DriftCredentialWait (waitingStartDrift),
// so a deployment with no idle release, whose release never comes, still ends the wait.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// oldImplementerLauncher is the rig's pod-update rig whose issue pod runs a launcher of the slot
// `implementer` that said no credential wait in its hello (podRolesRuntime.oldLaunchers), with
// the implementer ready in that pod, its process recorded there.
func oldImplementerLauncher(t *testing.T) *podUpdateRig {
	t.Helper()
	return newPodUpdateRigWith(t, podUpdateRigOptions{oldLaunchers: map[claim.Agent]string{claim.Agent(claim.RoleImplementer): podUpdatePod}},
		readyWorker(claim.RoleImplementer))
}

// testersEntryOfTheKey moves the rig's issue to the tester's step of a key's agent, `…-implementer`,
// the rig's implementer claim: the phases rows name that claim on the implementer's step and on the
// tester's, and the issue stands in testing at the tester's entry 2. It answers the outbox over the
// rig's supervisor, store and runtime, with the deployment's idle release off (idle_minutes: 0).
func (r *podUpdateRig) testersEntryOfTheKey() *outbox {
	r.t.Helper()
	issue := r.issue()
	issue.Phase, issue.Status = phase.Testing, "testing"
	putOutboxIssue(r.t, r.pool, r.records, issue)
	keyed := r.tokens[claim.RoleImplementer]
	putPhaseRow(r.t, r.pool, r.records, record.PhaseRow{Issue: podUpdateIssue, Role: claim.RoleImplementer, Claim: keyed, StepTask: "t", StepPlace: 1, Entry: 1})
	putPhaseRow(r.t, r.pool, r.records, record.PhaseRow{Issue: podUpdateIssue, Role: claim.RoleTester, Claim: keyed, StepTask: "t", StepPlace: 2, Entry: 2})
	return &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: r.pool, records: r.records, supervisor: r.sup, notices: &outboxPublisher{},
		trees: r.st, tokens: outboxTokens{}, project: podUpdateProject, stateDir: r.t.TempDir(), now: r.clock.Now,
		provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: r.t.TempDir(), Bookmark: "legion/" + podUpdateIssue}, nil
		},
	}
}

// queueStart writes payload as a start row of the rig's issue, due a day from now so that no lane
// runs it, and answers the row as the outbox reads it.
func (r *podUpdateRig) queueStart(payload record.SuperviseRequest) record.OutboxRow {
	r.t.Helper()
	row := mustOutboxRow(r.t, podUpdateIssue, payload, r.clock.Now())
	if err := r.pool.QueryRow(r.ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3, 0, now() + interval '1 day', '') returning id`, string(row.Kind), row.Issue, row.Payload).Scan(&row.ID); err != nil {
		r.t.Fatalf("queue the start of %s: %v", payload.Role, err)
	}
	return row
}

// tryStart runs row through runner once, as a lane runs it, and records the error it answers as
// the row's last error, as the outbox does with a row it tries again (record.Store.RetryOutbox).
func (r *podUpdateRig) tryStart(runner *outbox, row *record.OutboxRow) error {
	r.t.Helper()
	err := runner.execute(r.worker(), *row)
	if err == nil {
		return nil
	}
	row.LastError = err.Error()
	if _, err := r.pool.Exec(r.ctx, "update outbox set last_error = $1, attempts = attempts + 1 where id = $2", row.LastError, row.ID); err != nil {
		r.t.Fatalf("record the last error of start row %d: %v", row.ID, err)
	}
	return err
}

// Under a deployment with no idle release, the start of the tester's step of a key's agent, whose
// claim the implementer's step left ready in the issue pod, waits on its row while the pod's
// launcher of the claim's slot makes no credential wait: the outbox tells nobody, since a claim
// records a process in the pod, and the claim keeps the implementer's role. That waiting start
// opens the pod's update round at the next sweep, over one reason of runtime.DriftCredentialWait
// naming the role, the slot and the pod, with no mark of a drift that breaks, and the line that
// opens the round names the kind. Once the implementer has answered and the round has replaced the
// pod, whose launchers wait, the start's next try runs: the claim takes the tester's role and is
// launched in it.
//
// The same holds where the key's claim has retired and another claim, the architect's, records the
// process in the pod: the start re-roles the retired claim and waits on its row, told to nobody, and
// that wait opens the round though the sweep groups no retired claim (podUpdateGroups). Once the
// architect has answered and the round has replaced the pod, the start relaunches the claim as the
// tester.
//
// The control is the same pod with no re-role waiting on it: three sweeps open no round, though its
// launcher of the slot still makes no credential wait.
func TestAReroleThatWaitsForTheCredentialOpensTheRoundThatLetsItRun(t *testing.T) {
	t.Parallel()
	t.Run("a re-role of the key's agent waits on the old launcher", func(t *testing.T) {
		t.Parallel()
		rig := oldImplementerLauncher(t)
		runner := rig.testersEntryOfTheKey()
		row := rig.queueStart(record.SuperviseRequest{Op: "start", Tree: podUpdateIssue, Role: claim.RoleTester, Phase: phase.Testing,
			Entry: 2, Task: "Test it.", Generation: 1})

		waited := rig.tryStart(runner, &row)
		if !errors.Is(waited, wait.ErrWaiting) || !errors.Is(waited, runtime.ErrAwaitsPodUpdate) ||
			!strings.HasPrefix(waited.Error(), pods.StartWaitsForPodPrefix) || strings.HasPrefix(waited.Error(), startWaitToldPrefix) {
			t.Fatalf("the start's first try = %v, want the credential wait for pod %s, told to nobody", waited, podUpdatePod)
		}
		if held := rig.claimOf(claim.RoleImplementer); held.Role != claim.RoleImplementer {
			t.Fatalf("the key's claim holds the role %s while its start waits, want the implementer's still", held.Role)
		}

		rig.tick()
		want := credentialWaitReason(claim.RoleTester, claim.Agent(claim.RoleImplementer), podUpdatePod)
		if c := rig.awaitRound(claim.RoleImplementer, podUpdateRound); c.UpdateReasons != want || runtime.Breaks(c.UpdateReasons) {
			t.Fatalf("the round over the pod records reasons %q, want %q with no mark of a drift that breaks", c.UpdateReasons, want)
		}
		opened := loggedMessages(t, rig.logs.String(), roundOpensLine)
		if len(opened) != 1 || !strings.Contains(fmt.Sprint(opened[0]["kinds"]), string(runtime.DriftCredentialWait)) {
			t.Fatalf("the sweep wrote the lines %v that open a round, want one naming the kind %s", opened, runtime.DriftCredentialWait)
		}

		rig.answerAskedRound(claim.RoleImplementer)
		rig.awaitReplacement(1, "once the implementer answered the round its key's waiting start opened")
		rig.awaitClaim(claim.RoleImplementer, "the round to end with the replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })

		launches := len(rig.rt.CallsOf("Resume")) + len(rig.rt.CallsOf("Spawn"))
		testwait.Eventually(t, "the start of the tester's step to run once the pod is replaced", func() bool {
			err := rig.tryStart(runner, &row)
			if err != nil && !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the start's try once the pod is replaced = %v, want it to run", err)
			}
			return err == nil
		})
		if held := rig.claimOf(claim.RoleImplementer); held.Role != claim.RoleTester {
			t.Errorf("after the start the key's claim holds the role %s, want the tester's", held.Role)
		}
		if asked := len(rig.rt.CallsOf("Resume")) + len(rig.rt.CallsOf("Spawn")) - launches; asked != 1 {
			t.Errorf("the start asked the runtime %d launches, want the one launch of the key's claim as the tester", asked)
		}
		if notices := outboxPodWaitHeld(t, runner, podUpdateIssue); len(notices) != 0 {
			t.Errorf("the wait queued the pod-wait-held notices %q, want none: its round ended it", notices)
		}
	})
	t.Run("a re-role of the key's retired claim waits on the old launcher", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRigWith(t, podUpdateRigOptions{oldLaunchers: map[claim.Agent]string{claim.Agent(claim.RoleImplementer): podUpdatePod}},
			readyWorker(claim.RoleArchitect),
			podUpdateRole{role: claim.RoleImplementer, state: supervise.StateRetired, session: true, contract: api.DaemonAPIVersion()})
		runner := rig.testersEntryOfTheKey()
		row := rig.queueStart(record.SuperviseRequest{Op: "start", Tree: podUpdateIssue, Role: claim.RoleTester, Phase: phase.Testing,
			Entry: 2, Task: "Test it.", Generation: 1})

		waited := rig.tryStart(runner, &row)
		if !errors.Is(waited, wait.ErrWaiting) || !errors.Is(waited, runtime.ErrAwaitsPodUpdate) ||
			!strings.HasPrefix(waited.Error(), pods.StartWaitsForPodPrefix) || strings.HasPrefix(waited.Error(), startWaitToldPrefix) {
			t.Fatalf("the start's first try = %v, want the credential wait for pod %s, told to nobody", waited, podUpdatePod)
		}
		if held := rig.claimOf(claim.RoleImplementer); held.Role != claim.RoleImplementer || held.State != supervise.StateRetired {
			t.Fatalf("the key's claim holds the role %s in the state %s while its start waits, want the implementer's, retired", held.Role, held.State)
		}

		rig.tick()
		want := credentialWaitReason(claim.RoleTester, claim.Agent(claim.RoleImplementer), podUpdatePod)
		if c := rig.awaitRound(claim.RoleArchitect, podUpdateRound); c.UpdateReasons != want || runtime.Breaks(c.UpdateReasons) {
			t.Fatalf("the round over the pod records reasons %q, want %q with no mark of a drift that breaks", c.UpdateReasons, want)
		}

		rig.answerAskedRound(claim.RoleArchitect)
		rig.awaitReplacement(1, "once the architect answered the round the key's waiting start opened")
		rig.awaitClaim(claim.RoleArchitect, "the round to end with the replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })

		testwait.Eventually(t, "the start of the tester's step to run once the pod is replaced", func() bool {
			err := rig.tryStart(runner, &row)
			if err != nil && !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the start's try once the pod is replaced = %v, want it to run", err)
			}
			return err == nil
		})
		if held := rig.claimOf(claim.RoleImplementer); held.Role != claim.RoleTester || held.State == supervise.StateRetired {
			t.Errorf("after the start the key's claim holds the role %s in the state %s, want the tester's, relaunched", held.Role, held.State)
		}
	})
	t.Run("control: no re-role waits on the old launcher", func(t *testing.T) {
		t.Parallel()
		rig := oldImplementerLauncher(t)
		if pod, waits, err := rig.s.runtime.(runtime.IssuePodRoles).SlotWaitsForCredential(podUpdateIssue, claim.Agent(claim.RoleImplementer)); err != nil || waits || pod != podUpdatePod {
			t.Fatalf("the launcher of the slot implementer = %q, %t, %v; want pod %s with no credential wait", pod, waits, err, podUpdatePod)
		}
		rig.sweepsSettled(3)
		rig.wantNoRound("three sweeps over a pod whose launcher of the slot implementer makes no credential wait, with no start waiting on it")
	})
}

// The start of a second agent of one role waits for the credential wait of the launcher of its own
// slot, `implementer-2`, and opens its pod's update round over that slot: the sweep reads each start
// that waits for its pod in the slot of the claim it starts (record.Store.StartsWaitingForPod, record.StartClaimsOf),
// the claim its row names or, for a row that names none, the claim its step's phases row names,
// here the tester's step of `…-implementer-2`. The two rows, one naming that claim and one naming
// none, are one start of one claim, dated by the older row, so the pod's reading carries one
// reason of runtime.DriftCredentialWait, naming the slot implementer-2. The control is the pod
// whose launcher of the slot implementer, the role's own, makes no credential wait while the
// second agent's waits: the start is not read in the role's slot, and the reading carries no
// reason.
func TestASecondAgentsStartThatWaitsForItsSlotsCredentialOpensTheRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		old  claim.Agent
		want runtime.DriftReasons
	}{
		{"the second agent's slot makes no credential wait", "implementer-2", runtime.DriftReasons{{Kind: runtime.DriftCredentialWait,
			Text: credentialWaitReason(claim.RoleTester, "implementer-2", "pod-1")}}},
		{"control: only the role's own slot makes no credential wait", claim.Agent(claim.RoleImplementer), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
			putOutboxIssue(t, pool, records, issue)
			second := agentClaimToken(t, issue.Key, "implementer-2")
			putPhaseRow(t, pool, records, record.PhaseRow{Issue: issue.Key, Role: claim.RoleTester, Claim: second, StepTask: "t", StepPlace: 3, Entry: 3})
			st := outboxTreeStore(t, pool, issue.Tree)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			sup.deps.Runtime = podRolesRuntime{Runtime: rt, oldLaunchers: map[claim.Agent]string{tc.old: "pod-1"}}
			sup.deps.Store, sup.store = st, st
			// The second agent's claim is one the daemon supervises (waitingStartDrift asks the
			// supervisor for it), and the architect's claim records the process in the pod.
			if _, _, err := sup.Create(ctx, supervise.Claim{Token: second, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
				Role: claim.RoleImplementer, State: supervise.StateQueued}, ""); err != nil {
				t.Fatalf("create the claim of %s: %v", second, err)
			}
			architect := mustClaimToken(t, issue.Key, claim.RoleArchitect)
			if err := st.PutClaim(ctx, supervise.Claim{Token: architect, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
				Role: claim.RoleArchitect, TreeEpoch: 1, Generation: 1, State: supervise.StateIdle,
				Locator: podUpdateLocator(architect, issue.Key, "pod-1")}); err != nil {
				t.Fatal(err)
			}
			waits := pods.StartWaitsForPodPrefix + "tester of " + issue.Key + ": the pod pod-1 was built before " + launchersWaitedForCredential +
				"; its update round or its release replaces it"
			for _, named := range []claim.Token{second, ""} {
				row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester, Claim: named,
					Phase: phase.Testing, Entry: 3, Task: "Test it.", Generation: 1}, time.Now())
				if _, err := pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
					values ($1, $2, $3, 1, now() + interval '1 day', $4)`, string(row.Kind), row.Issue, row.Payload, waits); err != nil {
					t.Fatalf("store the waiting start row that names %q: %v", named, err)
				}
			}
			s := &supervision{cfg: config.Config{Project: issue.Project}, plan: plan{project: "legion", clock: supervise.RealClock{}}, log: quietLogger(),
				runtime: sup.deps.Runtime, supervisor: sup}
			waiting, err := s.startsWaitingForPod(ctx, issue.Key)
			if err != nil {
				t.Fatalf("read the starts that wait for their pod: %v", err)
			}
			// The two rows are one start, dated by the older of them (record.WaitingClaim.QueuedAt), the
			// moment the update round reads a decline of the pod against (waitBegan).
			var oldest time.Time
			if err := pool.QueryRow(ctx, `select min(created_at) from outbox where issue = $1`, issue.Key).Scan(&oldest); err != nil {
				t.Fatal(err)
			}
			if got := waiting[issue.Key]; len(got) != 1 || got[0].Role != claim.RoleTester || got[0].Token != second || !got[0].QueuedAt.Equal(oldest) {
				t.Fatalf("the starts that wait for the pod = %v, want the one start of the tester as %s queued at %s: the two rows start the one claim",
					got, second, oldest)
			}
			claims, err := sup.Claims(ctx)
			if err != nil {
				t.Fatalf("read the claims: %v", err)
			}
			drift := s.groupDrift(ctx, issue.Key, claims, waiting[issue.Key])
			if drift.reading != podRead || !slices.Equal(drift.reasons, tc.want) {
				t.Errorf("the sweep reads the pod as %+v, want the reasons %+v", drift, tc.want)
			}
		})
	}
}
