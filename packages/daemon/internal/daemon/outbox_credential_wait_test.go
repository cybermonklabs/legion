package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// A re-role writes the new role's credential into its claim's slot of the live pod and starts the
// generation once the slot's launcher holds it (the sandbox runtime's writeLaunchCredential), and
// the launcher's role-init readies the child's workspace by the start's role. A launcher of an
// image before the credential wait starts the child at once, acting as the App its gh files held,
// the earlier role's, until the next refresh and the kubelet's sync; a launcher of an image before
// role-init by the start's role readies every child by its slot. So the start of the tester's entry
// for key a's agent, `…-implementer`, whose stored role is the implementer, waits on its row where
// the pod's launcher of the slot `implementer` lacks either member (podRolesRuntime.oldLaunchers):
// the error is a wait and runtime.ErrAwaitsPodUpdate, its text begins with
// pods.StartWaitsForPodPrefix and names the pod and why it waits, the claim keeps the implementer's
// role, and the runtime is asked no launch. That wait is what opens the pod's update round
// (waitingStartDrift, runtime.DriftCredentialWait), since the launcher's image alone drains, and
// the round, or the pod's release, replaces the pod with launchers that say both
// (TestAReroleThatWaitsForTheCredentialOpensTheRoundThatLetsItRun).
//
// The control is the same start where that launcher said both members: the claim takes the tester's
// role and is resumed. A start that re-roles nothing — the implementer's own entry — is not held by
// a launcher that lacks either member.
func TestAReroleInAPodBuiltBeforeTheCredentialWaitWaitsForTheRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		waits    bool
		role     claim.Role
		phase    phase.Phase
		entry    int64
		held     bool
		wantRole claim.Role
	}{
		{name: "the launcher makes no credential wait", role: claim.RoleTester, phase: phase.Testing, entry: 2, held: true, wantRole: claim.RoleImplementer},
		{name: "control: the launcher waits for the credential", waits: true, role: claim.RoleTester, phase: phase.Testing, entry: 2, wantRole: claim.RoleTester},
		{name: "a start that re-roles nothing", role: claim.RoleImplementer, phase: phase.Implementing, entry: 3, wantRole: claim.RoleImplementer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			status := map[phase.Phase]string{phase.Testing: "testing", phase.Implementing: "in_progress"}[tc.phase]
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "Workflow", Phase: tc.phase, Generation: 1, Status: status}
			putOutboxIssue(t, pool, records, issue)
			keyed := mustClaimToken(t, issue.Key, claim.RoleImplementer)
			implementerEntry := int64(1)
			if tc.role == claim.RoleImplementer {
				implementerEntry = tc.entry
			}
			putPhaseRow(t, pool, records, record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: keyed, StepTask: "t", StepPlace: 1, Entry: implementerEntry})
			putPhaseRow(t, pool, records, record.PhaseRow{Issue: issue.Key, Role: claim.RoleTester, Claim: keyed, StepTask: "t", StepPlace: 2, Entry: 2})
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			oldLaunchers := map[claim.Agent]string{claim.Agent(claim.RoleImplementer): "pod-1"}
			if tc.waits {
				oldLaunchers = nil
			}
			sup.deps.Runtime = podRolesRuntime{Runtime: rt, oldLaunchers: oldLaunchers}
			// The wait reads the issue's claims and the decline of its pod from the store, under an
			// idle release too (podWaitPrefix, podlessWaitNotice).
			sup.store = outboxTreeStore(t, pool, issue.Tree)
			machine, _, err := sup.Create(ctx, supervise.Claim{Token: keyed, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
				Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
			if err != nil {
				t.Fatalf("create the claim of key a: %v", err)
			}
			if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: keyed, Exempt: true}); err != nil {
				t.Fatalf("spawn key a's agent: %v", err)
			}
			launch := machine.Claim().Generation
			if err := machine.Handle(ctx, supervise.RequestRegister{Claim: keyed, Generation: launch, Session: "ses-a", SessionFile: "/tmp/a.jsonl"}); err != nil {
				t.Fatalf("register key a's agent: %v", err)
			}
			if err := machine.Handle(ctx, supervise.RequestReady{Claim: keyed, Generation: launch, Session: "ses-a"}); err != nil {
				t.Fatalf("ready key a's agent: %v", err)
			}
			if err := machine.Handle(ctx, supervise.RequestSuspend{Claim: keyed, By: supervise.SuspendedByDaemon, Reason: "its step ended"}); err != nil {
				t.Fatalf("suspend key a's agent: %v", err)
			}
			// The idle release is on, so the pod's release ends the wait and the controller is told
			// nothing of it (TestAReroleWaitForTheCredentialWithNoIdleReleaseIsToldOnce).
			runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, notices: &outboxPublisher{},
				trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), idleReleases: true,
				now: time.Now,
				provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
				},
			}
			launches := len(rt.CallsOf("Resume")) + len(rt.CallsOf("Spawn"))

			// The start of the tester's step names key a's claim, as the workflow names the claim of
			// the step's agent where it is not the role's own (record.SuperviseClaimNamed).
			named, err := record.SuperviseClaimNamed("legion", issue.Key, tc.role, keyed)
			if err != nil {
				t.Fatal(err)
			}
			start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: tc.role, Claim: named, Phase: tc.phase,
				Entry: tc.entry, Task: "Do it.", Generation: 1}, time.Now())
			start.ID = 71
			err = runner.execute(ctx, start)
			asked := len(rt.CallsOf("Resume")) + len(rt.CallsOf("Spawn")) - launches
			if got := machine.Claim().Role; got != tc.wantRole {
				t.Errorf("after the start the claim holds the role %s, want %s", got, tc.wantRole)
			}
			if !tc.held {
				if err != nil || asked != 1 {
					t.Fatalf("the start = %v with %d launches asked, want it to launch the claim once", err, asked)
				}
				return
			}
			if !errors.Is(err, wait.ErrWaiting) || !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
				t.Fatalf("the start = %v, want a wait that is runtime.ErrAwaitsPodUpdate", err)
			}
			want := pods.StartWaitsForPodPrefix + "tester of LEGION-208, in the pod pod-1 built before " + launchersWaitedForCredential
			if !strings.HasPrefix(err.Error(), want) {
				t.Errorf("the wait reads %q, want it to begin %q", err, want)
			}
			if asked != 0 {
				t.Errorf("the runtime was asked %d launches, want none while the pod's launcher makes no credential wait", asked)
			}
			if got := machine.Claim().State; got != supervise.StateSuspended {
				t.Errorf("the claim is %s, want it suspended, running nothing", got)
			}
		})
	}
}

// A re-role between two roles of the same App — here key b's agent `…-tester` moving from the
// tester's step to the reviewer's — still waits and opens the pod's update round where the runtime
// answers that the slot's launcher lacks either hello member (here a launcher that waits for the
// credential and lacks startRoleInit, which the sandbox runtime answers false for in
// SlotWaitsForCredential): the daemon reads only that answer, holds the start on its row with the
// claim still on the tester's role, and the sweep's waitingStartDrift reads one reason of
// runtime.DriftCredentialWait that opens the round and breaks nothing. Control: where the runtime
// answers that the slot's launcher said both members, the claim takes the reviewer's role and is
// resumed.
func TestAReroleBetweenRolesOfOneAppWaitsForTheRoundUntilTheSlotReadiesByTheStartsRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		ready    bool
		wantRole claim.Role
	}{
		{name: "the slot's launcher lacks startRoleInit", wantRole: claim.RoleTester},
		{name: "control: the slot's launcher said both credentialWait and startRoleInit", ready: true, wantRole: claim.RoleReviewer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "Workflow", Phase: phase.Reviewing, Generation: 1, Status: "needs_review"}
			putOutboxIssue(t, pool, records, issue)
			keyed := mustClaimToken(t, issue.Key, claim.RoleTester)
			putPhaseRow(t, pool, records, record.PhaseRow{Issue: issue.Key, Role: claim.RoleTester, Claim: keyed, StepTask: "t", StepPlace: 1, Entry: 1})
			putPhaseRow(t, pool, records, record.PhaseRow{Issue: issue.Key, Role: claim.RoleReviewer, Claim: keyed, StepTask: "t", StepPlace: 2, Entry: 2})
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			oldLaunchers := map[claim.Agent]string{claim.Agent(claim.RoleTester): "pod-1"}
			if tc.ready {
				oldLaunchers = nil
			}
			sup.deps.Runtime = podRolesRuntime{Runtime: rt, oldLaunchers: oldLaunchers}
			st := outboxTreeStore(t, pool, issue.Tree)
			sup.deps.Store, sup.store = st, st
			machine, _, err := sup.Create(ctx, supervise.Claim{Token: keyed, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
				Role: claim.RoleTester, State: supervise.StateQueued}, "")
			if err != nil {
				t.Fatalf("create the claim of key b: %v", err)
			}
			if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: keyed, Exempt: true}); err != nil {
				t.Fatalf("spawn key b's agent: %v", err)
			}
			launch := machine.Claim().Generation
			if err := machine.Handle(ctx, supervise.RequestRegister{Claim: keyed, Generation: launch, Session: "ses-b", SessionFile: "/tmp/b.jsonl"}); err != nil {
				t.Fatalf("register key b's agent: %v", err)
			}
			if err := machine.Handle(ctx, supervise.RequestReady{Claim: keyed, Generation: launch, Session: "ses-b"}); err != nil {
				t.Fatalf("ready key b's agent: %v", err)
			}
			if err := machine.Handle(ctx, supervise.RequestSuspend{Claim: keyed, By: supervise.SuspendedByDaemon, Reason: "its step ended"}); err != nil {
				t.Fatalf("suspend key b's agent: %v", err)
			}
			architect := mustClaimToken(t, issue.Key, claim.RoleArchitect)
			if err := st.PutClaim(ctx, supervise.Claim{Token: architect, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
				Role: claim.RoleArchitect, TreeEpoch: 1, Generation: 1, State: supervise.StateIdle,
				Locator: podUpdateLocator(architect, issue.Key, "pod-1")}); err != nil {
				t.Fatal(err)
			}
			runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, notices: &outboxPublisher{},
				trees: st, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), idleReleases: true,
				now: time.Now,
				provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
				},
			}
			launches := len(rt.CallsOf("Resume")) + len(rt.CallsOf("Spawn"))

			named, err := record.SuperviseClaimNamed("legion", issue.Key, claim.RoleReviewer, keyed)
			if err != nil {
				t.Fatal(err)
			}
			start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleReviewer, Claim: named,
				Phase: phase.Reviewing, Entry: 2, Task: "Review it.", Generation: 1}, time.Now())
			start.ID = 73
			err = runner.execute(ctx, start)
			asked := len(rt.CallsOf("Resume")) + len(rt.CallsOf("Spawn")) - launches
			if got := machine.Claim().Role; got != tc.wantRole {
				t.Errorf("after the start the claim holds the role %s, want %s", got, tc.wantRole)
			}
			if tc.ready {
				if err != nil || asked != 1 {
					t.Fatalf("the start = %v with %d launches asked, want it to launch the claim once", err, asked)
				}
				return
			}
			if !errors.Is(err, wait.ErrWaiting) || !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
				t.Fatalf("the start = %v, want a wait that is runtime.ErrAwaitsPodUpdate", err)
			}
			wantPrefix := pods.StartWaitsForPodPrefix + "reviewer of LEGION-208, in the pod pod-1 built before " + launchersWaitedForCredential
			if !strings.HasPrefix(err.Error(), wantPrefix) {
				t.Errorf("the wait reads %q, want it to begin %q", err, wantPrefix)
			}
			if asked != 0 {
				t.Errorf("the runtime was asked %d launches, want none while the slot's launcher lacks startRoleInit", asked)
			}
			if got := machine.Claim().State; got != supervise.StateSuspended {
				t.Errorf("the claim is %s, want it suspended, running nothing", got)
			}
			retried := retriedAfter(start, err, time.Now())
			if _, err := pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, awaits_pod_since)
				values ($1, $2, $3, 2, now() + interval '1 day', $4, now())`, string(retried.Kind), retried.Issue, retried.Payload, retried.LastError); err != nil {
				t.Fatalf("store the waiting start row: %v", err)
			}
			s := &supervision{cfg: config.Config{Project: issue.Project}, plan: plan{project: "legion"}, log: quietLogger(),
				runtime: sup.deps.Runtime, supervisor: sup}
			waiting, err := s.startsWaitingForPod(ctx)
			if err != nil {
				t.Fatalf("read the starts that wait for their pod: %v", err)
			}
			claims, err := sup.Claims(ctx)
			if err != nil {
				t.Fatalf("read the claims: %v", err)
			}
			drift := s.groupDrift(ctx, issue.Key, claims, "pod-1", waiting[issue.Key])
			want := runtime.DriftReasons{{Kind: runtime.DriftCredentialWait,
				Text: credentialWaitReason(claim.RoleReviewer, claim.Agent(claim.RoleTester), "pod-1")}}
			if drift.reading != podRead || !slices.Equal(drift.reasons, want) || !drift.reasons.OpensRound() || drift.reasons.Breaks() {
				t.Errorf("the sweep reads the pod as %+v, want the reasons %+v, which open a round and break nothing", drift, want)
			}
		})
	}
}

// Under a deployment with no idle release (idle_minutes: 0), nothing ends a re-role's wait for a
// pod whose slot's launcher does not wait for a start's credential where no claim records a process
// in that pod: no release comes, and the sweep reads no drift of a pod no claim records, so no
// update round opens over it. So the controller is told once, as one pod-wait-held notice naming
// the role, the issue, the pod and why it waits, and the wait's text then begins with
// startWaitToldPrefix, which the row's next try reads while its wait stands (its awaits_pod_since),
// so that try tells nothing more, as the wait for a pod built before a role does
// (TestAWaitUnderADeploymentWithNoIdleReleaseIsToldOnce).
//
// Where a claim records a process in the pod, nothing is told: the waiting start opens the pod's
// update round itself. The pod's reading as the sweep makes it (groupDrift, over the starts that
// wait for their pod: startsWaitingForPod) carries one reason of runtime.DriftCredentialWait,
// which opens a round and breaks nothing, naming the role, the slot of the key's claim, which the
// start names, and the pod; the image of the old launcher alone drains and opens none
// (TestAReroleThatWaitsForTheCredentialOpensTheRoundThatLetsItRun, whose round replaces the pod and
// lets the start run). With the idle release on, the release ends the wait, and nothing is told
// either.
func TestAReroleWaitForTheCredentialWithNoIdleReleaseIsToldOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		idleReleases bool
		recorded     bool
		told         bool
	}{
		{name: "no claim records a process in the pod", told: true},
		{name: "a claim records a process in the pod: the waiting start opens its round", recorded: true},
		{name: "control: the idle release is on", idleReleases: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
			putOutboxIssue(t, pool, records, issue)
			keyed := mustClaimToken(t, issue.Key, claim.RoleImplementer)
			putPhaseRow(t, pool, records, record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: keyed, StepTask: "t", StepPlace: 1, Entry: 1})
			putPhaseRow(t, pool, records, record.PhaseRow{Issue: issue.Key, Role: claim.RoleTester, Claim: keyed, StepTask: "t", StepPlace: 2, Entry: 2})
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			sup.deps.Runtime = podRolesRuntime{Runtime: rt, oldLaunchers: map[claim.Agent]string{claim.Agent(claim.RoleImplementer): "pod-1"}}
			// The claims are stored as the daemon stores them, where the wait reads every claim of
			// the issue for a process recorded in the pod.
			st := outboxTreeStore(t, pool, issue.Tree)
			sup.deps.Store, sup.store = st, st
			// Key a's agent ran its implementer step and was suspended at its end, so its claim
			// runs nothing, as a claim does when its next step takes another role.
			machine, _, err := sup.Create(ctx, supervise.Claim{Token: keyed, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
				Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
			if err != nil {
				t.Fatalf("create the claim of key a: %v", err)
			}
			if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: keyed, Exempt: true}); err != nil {
				t.Fatalf("spawn key a's agent: %v", err)
			}
			launch := machine.Claim().Generation
			if err := machine.Handle(ctx, supervise.RequestRegister{Claim: keyed, Generation: launch, Session: "ses-a", SessionFile: "/tmp/a.jsonl"}); err != nil {
				t.Fatalf("register key a's agent: %v", err)
			}
			if err := machine.Handle(ctx, supervise.RequestReady{Claim: keyed, Generation: launch, Session: "ses-a"}); err != nil {
				t.Fatalf("ready key a's agent: %v", err)
			}
			if err := machine.Handle(ctx, supervise.RequestSuspend{Claim: keyed, By: supervise.SuspendedByDaemon, Reason: "its step ended"}); err != nil {
				t.Fatalf("suspend key a's agent: %v", err)
			}
			if tc.recorded {
				architect := mustClaimToken(t, issue.Key, claim.RoleArchitect)
				if err := st.PutClaim(ctx, supervise.Claim{Token: architect, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
					Role: claim.RoleArchitect, TreeEpoch: 1, Generation: 1, State: supervise.StateIdle,
					Locator: podUpdateLocator(architect, issue.Key, "pod-1")}); err != nil {
					t.Fatal(err)
				}
			}
			runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, notices: &outboxPublisher{},
				trees: st, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), idleReleases: tc.idleReleases, now: time.Now,
				provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
				},
			}
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester, Claim: keyed,
				Phase: phase.Testing, Entry: 2, Task: "Do it.", Generation: 1}, time.Now())
			row.ID = 72
			try := func() error {
				err := runner.execute(ctx, row)
				if err != nil {
					row = retriedAfter(row, err, time.Now())
				}
				return err
			}

			for _, attempt := range []string{"first", "second"} {
				err := try()
				if !errors.Is(err, wait.ErrWaiting) || !errors.Is(err, runtime.ErrAwaitsPodUpdate) || !strings.HasPrefix(err.Error(), pods.StartWaitsForPodPrefix) {
					t.Fatalf("the %s try = %v, want a wait for the pod that is runtime.ErrAwaitsPodUpdate", attempt, err)
				}
				if told := strings.HasPrefix(err.Error(), startWaitToldPrefix); told != tc.told {
					t.Errorf("the %s try reads %q, which says the controller is told: %t; want %t", attempt, err, told, tc.told)
				}
				notices := outboxPodWaitHeld(t, runner, issue.Key)
				if !tc.told {
					if len(notices) != 0 {
						t.Errorf("the %s try queued the pod-wait-held notices %q, want none: something else ends the wait", attempt, notices)
					}
					continue
				}
				if len(notices) != 1 {
					t.Fatalf("after the %s try the outbox holds %d pod-wait-held notices, want the one", attempt, len(notices))
				}
				for _, want := range []string{"tester", "LEGION-208", "pod-1", "launchers waited", "idle_minutes: 0", "can hold work that a role did not push"} {
					if !strings.Contains(notices[0], want) {
						t.Errorf("the notice's reason %q does not name %q", notices[0], want)
					}
				}
			}
			if got := machine.Claim().Role; got != claim.RoleImplementer {
				t.Errorf("the claim holds the role %s while its start waits, want the implementer's still", got)
			}
			if !tc.recorded {
				return
			}
			// The row as the outbox's retry leaves it on its backoff, its wait dated, which is what
			// the sweep reads (pods.StartWaitsForPodSQL).
			if _, err := pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, awaits_pod_since)
				values ($1, $2, $3, 2, now() + interval '1 day', $4, now())`, string(row.Kind), row.Issue, row.Payload, row.LastError); err != nil {
				t.Fatalf("store the waiting start row: %v", err)
			}
			s := &supervision{cfg: config.Config{Project: issue.Project}, plan: plan{project: "legion"}, log: quietLogger(),
				runtime: sup.deps.Runtime, supervisor: sup}
			waiting, err := s.startsWaitingForPod(ctx)
			if err != nil {
				t.Fatalf("read the starts that wait for their pod: %v", err)
			}
			claims, err := sup.Claims(ctx)
			if err != nil {
				t.Fatalf("read the claims: %v", err)
			}
			drift := s.groupDrift(ctx, issue.Key, claims, "pod-1", waiting[issue.Key])
			want := runtime.DriftReasons{{Kind: runtime.DriftCredentialWait,
				Text: credentialWaitReason(claim.RoleTester, claim.Agent(claim.RoleImplementer), "pod-1")}}
			if drift.reading != podRead || !slices.Equal(drift.reasons, want) || !drift.reasons.OpensRound() || drift.reasons.Breaks() {
				t.Errorf("the sweep reads the pod as %+v, want the reasons %+v, which open a round and break nothing", drift, want)
			}
		})
	}
}

// A launch the runtime refuses because the issue's pod cannot run it until that pod's update round
// or its release replaces it — here a re-role into a slot whose launcher, read after a daemon
// restart, starts a child at once (the Sandbox runtime's relaunch) — leaves the start row waiting
// for the pod as a start the pod lacks a name of waits: its text begins with
// pods.StartWaitsForPodPrefix, so the idle view counts it as no delivery and the release rules may
// take the pod, and the claim, the pod's only one, is left suspended by the daemon. The next try,
// while that pod stands, launches nothing and leaves the claim's generation as it was. Once
// another pod stands, the next try resumes the claim.
//
// The start of the tester's entry names key a's claim `…-implementer`, as the workflow names the
// claim of the step's agent where it is not the role's own (record.SuperviseClaimNamed), and the
// outbox's fence lets its re-role through: no launcher the runtime reads makes no credential wait
// (podRolesRuntime with no oldLaunchers), as none is connected right after a restart.
func TestAStartWhoseLaunchItsPodRefusedWaitsForThePod(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
	putOutboxIssue(t, pool, records, issue)
	keyed := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	putPhaseRow(t, pool, records, record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: keyed, StepTask: "t", StepPlace: 1, Entry: 1})
	putPhaseRow(t, pool, records, record.PhaseRow{Issue: issue.Key, Role: claim.RoleTester, Claim: keyed, StepTask: "t", StepPlace: 2, Entry: 2})
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Runtime = podRolesRuntime{Runtime: rt}
	// The wait reads the issue's claims and the decline of its pod from the store, under an idle
	// release too (podWaitPrefix, podlessWaitNotice).
	sup.store = outboxTreeStore(t, pool, issue.Tree)
	machine, _, err := sup.Create(ctx, supervise.Claim{Token: keyed, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the claim of key a: %v", err)
	}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: keyed, Exempt: true}); err != nil {
		t.Fatalf("spawn key a's agent: %v", err)
	}
	launch := machine.Claim().Generation
	if err := machine.Handle(ctx, supervise.RequestRegister{Claim: keyed, Generation: launch, Session: "ses-a", SessionFile: "/tmp/a.jsonl"}); err != nil {
		t.Fatalf("register key a's agent: %v", err)
	}
	if err := machine.Handle(ctx, supervise.RequestReady{Claim: keyed, Generation: launch, Session: "ses-a"}); err != nil {
		t.Fatalf("ready key a's agent: %v", err)
	}
	if err := machine.Handle(ctx, supervise.RequestSuspend{Claim: keyed, By: supervise.SuspendedByDaemon, Reason: "its step ended"}); err != nil {
		t.Fatalf("suspend key a's agent: %v", err)
	}
	runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, notices: &outboxPublisher{},
		trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), idleReleases: true,
		now: time.Now,
		provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		},
	}
	rt.ScriptIssuePod(issue.Key, "pod-1")
	rt.OnResume = func(context.Context) error {
		return runtime.PodRefusal{Pod: "pod-1", Reason: "launch " + string(keyed) + ": the pod pod-1 of LEGION-208 was built before its launchers waited for a start's credential"}
	}
	named, err := record.SuperviseClaimNamed("legion", issue.Key, claim.RoleTester, keyed)
	if err != nil {
		t.Fatal(err)
	}
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester, Claim: named, Phase: phase.Testing,
		Entry: 2, Task: "Do it.", Generation: 1}, time.Now())
	row.ID = 73
	try := func() error {
		err := runner.execute(ctx, row)
		if err != nil {
			row = retriedAfter(row, err, time.Now())
		}
		return err
	}

	first := try()
	if !errors.Is(first, wait.ErrWaiting) || !errors.Is(first, runtime.ErrAwaitsPodUpdate) || !strings.HasPrefix(first.Error(), pods.StartWaitsForPodPrefix) {
		t.Fatalf("the first try = %v, want a wait for the pod that is runtime.ErrAwaitsPodUpdate and begins %q", first, pods.StartWaitsForPodPrefix)
	}
	held := machine.Claim()
	if held.State != supervise.StateSuspended || held.SuspendedBy != supervise.SuspendedByDaemon {
		t.Fatalf("after the refused launch the claim is %s by %q, want it suspended by the daemon, running nothing", held.State, held.SuspendedBy)
	}
	resumes := len(rt.CallsOf("Resume"))
	second := try()
	if !errors.Is(second, wait.ErrWaiting) || !errors.Is(second, runtime.ErrAwaitsPodUpdate) || !strings.HasPrefix(second.Error(), pods.StartWaitsForPodPrefix) {
		t.Fatalf("the try while pod-1 stands = %v, want the same wait for the pod", second)
	}
	if got := len(rt.CallsOf("Resume")); got != resumes || machine.Claim().Generation != held.Generation {
		t.Fatalf("the try while pod-1 stands asked %d launches and left the claim at generation %d; want none, and generation %d",
			got-resumes, machine.Claim().Generation, held.Generation)
	}

	rt.ScriptIssuePod(issue.Key, "pod-2")
	rt.OnResume = nil
	if err := try(); err != nil {
		t.Fatalf("the try once another pod stands = %v, want the claim resumed", err)
	}
	if got := len(rt.CallsOf("Resume")); got != resumes+1 {
		t.Fatalf("the try once another pod stands asked %d launches, want one", got-resumes)
	}
}
