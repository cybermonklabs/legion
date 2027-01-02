package supervise

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

func TestAFreshLaunchEnrollsAtRegistrationWithTheSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := h.withSecrets()
	h.launch()
	h.helloWithIdentity()
	h.wantState(StateShimConnected)
	if n := len(broker.enrolled()); n != 0 {
		t.Fatalf("%d enrollments before the agent registered; the session id is the wake address", n)
	}
	h.register()
	enrollments := broker.enrolled()
	if len(enrollments) != 1 {
		t.Fatalf("enrollments %+v, want one at registration", enrollments)
	}
	loc := h.locator()
	want := PodEnrollment{PodUID: loc.Incarnation, Thumbprint: testIdentity.Thumbprint, PodToken: testIdentity.PodToken, Session: session, Claim: string(testToken)}
	if enrollments[0] != want {
		t.Fatalf("enrolled %+v, want %+v", enrollments[0], want)
	}
	stored := h.store.load(testToken)
	if stored.Enrollment == nil || stored.Enrollment.ID != "enr-1" || stored.Enrollment.Incarnation != loc.Incarnation {
		t.Fatalf("stored enrollment %+v", stored.Enrollment)
	}
	if got := h.conn.Enrollments(); len(got) != 1 || got[0] != "enr-1" {
		t.Fatalf("the shim was told %v, want [enr-1]", got)
	}
}

func TestAnIssuePodProcessEnrollsWithItsPodUIDAndRoleSlot(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := h.withSecrets()
	h.rt.ScriptSpawn(fake.SpawnResult{Locator: runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: testToken, Incarnation: runtime.SandboxIncarnation("pod-uid-9", 1),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-209", PodUID: "pod-uid-9", Container: "roles", Generation: 1},
	}})
	h.launch()
	h.helloWithIdentity()
	h.register()
	enrollments := broker.enrolled()
	want := PodEnrollment{PodUID: "pod-uid-9", Slot: "implementer-g1", Thumbprint: testIdentity.Thumbprint, PodToken: testIdentity.PodToken, Session: session, Claim: string(testToken)}
	if len(enrollments) != 1 || enrollments[0] != want {
		t.Fatalf("enrolled %+v, want %+v", enrollments, want)
	}
	if stored := h.store.load(testToken); stored.Enrollment == nil || stored.Enrollment.Incarnation != "pod-uid-9/1" {
		t.Fatalf("stored enrollment %+v, want it bound to the process incarnation", stored.Enrollment)
	}
}

func TestEachClaimOfOneRoleInAPodEnrollsInASlotOfItsOwn(t *testing.T) {
	t.Parallel()
	const issuePart = "legion-legion-legion-209"
	slots := map[string]claim.Token{}
	for _, tc := range []struct {
		token claim.Token
		role  claim.Role
		slot  string
	}{
		{issuePart + "-implementer", claim.RoleImplementer, "implementer-g1"},
		{issuePart + "-implementer-2", claim.RoleImplementer, "implementer-2-g1"},
		{issuePart + "-implementer-3", claim.RoleImplementer, "implementer-3-g1"},
		{issuePart + "-checker", claim.RoleReviewer, "checker-g1"},
	} {
		c := queuedClaim()
		c.Token, c.Role = tc.token, tc.role
		h := newHarnessOf(t, c)
		broker := h.withSecrets()
		h.rt.ScriptSpawn(fake.SpawnResult{Locator: runtime.Locator{
			Runtime: runtime.RuntimeSandbox, Claim: tc.token, Incarnation: runtime.SandboxIncarnation("pod-uid-9", 1),
			Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-209", PodUID: "pod-uid-9", Container: "roles", Generation: 1},
		}})
		h.launch()
		h.helloWithIdentity()
		h.register()
		enrollments := broker.enrolled()
		if len(enrollments) != 1 || enrollments[0].PodUID != "pod-uid-9" || enrollments[0].Slot != tc.slot || enrollments[0].Claim != string(tc.token) {
			t.Fatalf("%s (role %s) enrolled %+v, want one enrollment of pod-uid-9 in slot %s under its own claim", tc.token, tc.role, enrollments, tc.slot)
		}
		if other, taken := slots[enrollments[0].Slot]; taken {
			t.Fatalf("%s and %s both enrolled pod-uid-9 in slot %s, which the broker refuses the second of", other, tc.token, enrollments[0].Slot)
		}
		slots[enrollments[0].Slot] = tc.token
	}
}

func TestAResumedClaimEnrollsOnItsHello(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := h.withSecrets()
	h.launch()
	h.helloWithIdentity()
	h.register()
	h.ready()
	first := h.claim().Enrollment.ID
	h.must(RequestEnd{Claim: h.token})
	h.wantState(StateQueued)
	if got := broker.revocations(); len(got) != 1 || got[0] != first {
		t.Fatalf("the suspension revoked %v, want [%s]", got, first)
	}
	h.must(RequestSpawn{Claim: h.token, Exempt: true})
	h.wantState(StateLaunching)
	h.helloWithIdentity()
	enrollments := broker.enrolled()
	if len(enrollments) != 2 || enrollments[1].Session != session || enrollments[1].PodUID != h.locator().Incarnation ||
		enrollments[1].PodUID == enrollments[0].PodUID {
		t.Fatalf("enrollments %+v, want the resumed pod enrolled on its hello with the recorded session and its own uid", enrollments)
	}
	if c := h.claim(); c.Enrollment == nil || c.Enrollment.ID == first || c.Enrollment.Incarnation != h.locator().Incarnation {
		t.Fatalf("the resumed claim holds %+v", c.Enrollment)
	}
	if got := broker.revocations(); len(got) != 1 {
		t.Fatalf("the resume revoked %v", got[1:])
	}
}

func TestEveryEndOfAProcessRevokesItsEnrollment(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(h *harness){
		"found gone":           func(h *harness) { h.observe(runtime.Gone) },
		"not the recorded pod": func(h *harness) { h.observe(runtime.NotRecordedProcess) },
		"suspended":            func(h *harness) { h.must(RequestEnd{Claim: h.token}) },
		"stopped":              func(h *harness) { h.must(RequestStop{Claim: h.token, By: AskedByOperator}) },
		"the agent exited":     func(h *harness) { h.exit() },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			broker := h.withSecrets()
			h.launch()
			h.helloWithIdentity()
			h.register()
			h.ready()
			id := h.claim().Enrollment.ID
			end(h)
			if got := broker.revocations(); len(got) != 1 || got[0] != id {
				t.Fatalf("revocations %v, want [%s]", got, id)
			}
			if c := h.claim(); c.Enrollment != nil {
				t.Fatalf("the claim still records enrollment %+v", c.Enrollment)
			}
		})
	}
}

func TestTheRegistrationDeadlineRevokesAnUnregisteredPodsEnrollment(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := h.withSecrets()
	h.launch()
	h.helloWithIdentity()
	h.advance(deadline)
	if got := broker.revocations(); len(got) != 0 {
		t.Fatalf("revocations %v for a pod that was never enrolled", got)
	}
	if n := len(broker.enrolled()); n != 0 {
		t.Fatalf("%d enrollments", n)
	}
	h.helloWithIdentity()
	h.register()
	if e := broker.enrolled(); len(e) != 1 || e[0].PodUID != h.locator().Incarnation {
		t.Fatalf("enrolled %+v, want the relaunched pod", e)
	}
}

func TestAFailedRevocationIsRetriedThenLeftToTheLease(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := h.withSecrets()
	broker.revokeFails = 2
	h.launch()
	h.helloWithIdentity()
	h.register()
	id := h.claim().Enrollment.ID
	h.observe(runtime.Gone)
	if got := broker.revocations(); len(got) != 0 {
		t.Fatalf("revoked %v before any retry", got)
	}
	h.advance(revokeRetryDelay)
	h.advance(revokeRetryDelay)
	if got := broker.revocations(); len(got) != 1 || got[0] != id {
		t.Fatalf("revocations %v after two failures, want [%s] on the third attempt", got, id)
	}
	h = newHarness(t)
	broker = h.withSecrets()
	broker.revokeFails = revokeAttempts
	h.launch()
	h.helloWithIdentity()
	h.register()
	h.observe(runtime.Gone)
	for i := 0; i < revokeAttempts; i++ {
		h.advance(revokeRetryDelay)
	}
	if lines := h.logs.lines("agent-secrets: enrollment not revoked", "the lease ends it"); len(lines) != 1 {
		t.Fatalf("log %q, want the give-up line once", h.logs.lines("agent-secrets"))
	}
}

func TestARevocationTheBrokerRefusesIsNotRetried(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := h.withSecrets()
	broker.revokeErr = permanentErr{"broker answered 403 NOT_ENROLLING_CREDENTIAL: only the launcher credential that enrolled a pod may end its enrollment"}
	h.launch()
	h.helloWithIdentity()
	h.register()
	h.observe(runtime.Gone)
	for range revokeAttempts {
		h.advance(revokeRetryDelay)
	}
	if broker.revokeCalls() != 1 {
		t.Fatalf("%d revocation attempts for a refusal no retry changes, want 1", broker.revokeCalls())
	}
	if lines := h.logs.lines("agent-secrets: enrollment revocation refused", "NOT_ENROLLING_CREDENTIAL", "its lease ends it"); len(lines) != 1 {
		t.Fatalf("log %q, want the refusal line once", h.logs.lines("agent-secrets"))
	}
	if lines := h.logs.lines("agent-secrets: enrollment not revoked after every attempt"); len(lines) != 0 {
		t.Fatalf("log %q: a refusal is not a run of failed attempts", lines)
	}
}

func TestATransientEnrollmentFailureIsRetriedOnTheNextAliveObservation(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := h.withSecrets()
	broker.enrollErr = errors.New("broker unreachable")
	h.launch()
	h.helloWithIdentity()
	h.register()
	h.wantState(StateRegistered)
	if c := h.claim(); c.Enrollment != nil {
		t.Fatalf("enrolled %+v through a failure", c.Enrollment)
	}
	broker.enrollErr = nil
	h.observe(runtime.Alive)
	if c := h.claim(); c.Enrollment == nil {
		t.Fatal("the alive observation did not retry the enrollment")
	}
	if got := h.conn.Enrollments(); len(got) != 1 {
		t.Fatalf("the shim was told %v", got)
	}
}

func githubRoleHarness(t *testing.T, broker *roleSessionTestBroker, peer *roleSessionTestPeer) *harness {
	t.Helper()
	return githubRoleHarnessOf(t, queuedClaim(), "", broker, peer, func(_ context.Context, _ string, role claim.Role) (string, error) {
		return string(role), nil
	})
}

// githubRoleHarnessOf starts c's worker with a Cipher GitHub role route, where each start's read of the role
// gives spawnLease (runtime.SpawnSpec.GitHubLeaseRole) and lease stands for deps.GitHubLeaseRole.
func githubRoleHarnessOf(t *testing.T, c Claim, spawnLease string, broker *roleSessionTestBroker, peer *roleSessionTestPeer,
	lease func(context.Context, string, claim.Role) (string, error)) *harness {
	t.Helper()
	h := newHarnessOf(t, c)
	if broker.fakeEnroller == nil {
		broker.fakeEnroller = &fakeEnroller{}
	}
	broker.fakeEnroller.now = h.clock.Now
	peer.Conn = h.conn
	h.deps.Secrets = broker
	h.deps.Conns = roleSessionTestConns{Conns: h.conns, peer: peer}
	h.deps.GitHubLeaseRole = lease
	h.specs.gitHubLease = spawnLease
	h.start(h.store.load(h.token))
	h.rt.ScriptSpawn(fake.SpawnResult{Locator: runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: h.token, Incarnation: runtime.SandboxIncarnation("pod-uid-9", 1),
		Sandbox:            &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-209", PodUID: "pod-uid-9", Container: "roles", Generation: 1},
		GitHubRoleSessions: true,
	}})
	h.launch()
	h.helloWithIdentity()
	h.register()
	h.ready()
	return h
}

// The first turn of a routed session that no message started takes the GitHub role lease that the session's
// start resolved from its own read of the role. The session asks deps.GitHubLeaseRole, which may read the
// repository's role file, nothing; main makes no read there.
func TestAFirstUnpromptedTurnTakesTheGitHubRoleItsStartResolved(t *testing.T) {
	broker, peer := &roleSessionTestBroker{}, &roleSessionTestPeer{}
	c := queuedClaim()
	c.Token, c.Role = "legion-LEGION-209-fuzzer", "fuzzer"
	asked := 0
	h := githubRoleHarnessOf(t, c, "implementer", broker, peer, func(context.Context, string, claim.Role) (string, error) {
		asked++
		return "the lease of a second read", nil
	})
	if got := h.claim(); got.SessionRun.Role != c.Role || got.SessionRun.GitHubLeaseRole != "implementer" || got.SessionRun.GitHubLeaseGeneration != got.Generation {
		t.Fatalf("the start kept the role %q with the lease %q of generation %d, want %q with implementer of generation %d",
			got.SessionRun.Role, got.SessionRun.GitHubLeaseRole, got.SessionRun.GitHubLeaseGeneration, c.Role, got.Generation)
	}
	h.must(StreamTurnStart{Claim: h.token})
	if asked != 0 || broker.role != "implementer" || peer.live == "" || peer.live != broker.step {
		t.Fatalf("by the first unprompted turn: %d asks of deps.GitHubLeaseRole, Cipher lease %q, socket step %q, broker step %q; want no ask and the lease implementer on one step",
			asked, broker.role, peer.live, broker.step)
	}
	h.must(StreamTurnEnd{Claim: h.token})
	if asked != 0 {
		t.Fatalf("the first unprompted turn's end asked deps.GitHubLeaseRole %d times, want none", asked)
	}
}

// The machine takes the lease that a start recorded only for the session's own role and only from the start
// of the live process. For the session's own role of a plan or a repository it asks deps.GitHubLeaseRole, which
// may read the repository's role file, nothing: a process whose own start recorded no lease, as a daemon that
// adopts a process whose start left no record finds it, takes no role step (NoGitHubRoleStep). Another role,
// and a role whose lease reads no role definition, as a built-in role, the controller and the retro, ask
// deps.GitHubLeaseRole: the controller's readiness takes its role step from that answer.
func TestAStartsGitHubLeaseServesOnlyItsOwnProcessAndRole(t *testing.T) {
	t.Parallel()
	const fuzzer, prober claim.Role = "fuzzer", "prober"
	for _, c := range []struct {
		name      string
		claimRole claim.Role
		role      claim.Role
		run       SessionRun
		lease     string
		asks      int
	}{
		{name: "the lease of the live process's start", role: fuzzer, run: SessionRun{Role: fuzzer, GitHubLeaseRole: "implementer", GitHubLeaseGeneration: 4}, lease: "implementer"},
		{name: "a lease that an earlier start recorded", role: fuzzer, run: SessionRun{Role: fuzzer, GitHubLeaseRole: "implementer", GitHubLeaseGeneration: 3}, lease: NoGitHubRoleStep},
		{name: "a start of another role", role: fuzzer, run: SessionRun{Role: prober, GitHubLeaseRole: "implementer", GitHubLeaseGeneration: 4}, lease: NoGitHubRoleStep},
		{name: "a start that recorded no lease", role: fuzzer, run: SessionRun{Role: fuzzer, GitHubLeaseGeneration: 4}, lease: NoGitHubRoleStep},
		{name: "a role other than the session's", role: prober, run: SessionRun{Role: fuzzer, GitHubLeaseRole: "implementer", GitHubLeaseGeneration: 4}, lease: "the lease of a read", asks: 1},
		{name: "a start of the asked role in a session of another role", role: prober, run: SessionRun{Role: prober, GitHubLeaseRole: "implementer", GitHubLeaseGeneration: 4}, lease: "the lease of a read", asks: 1},
		{name: "the session's own built-in role", claimRole: claim.RoleImplementer, role: claim.RoleImplementer, run: SessionRun{Role: claim.RoleImplementer, GitHubLeaseGeneration: 4}, lease: "the lease of a read", asks: 1},
		{name: "the session's own controller role", claimRole: claim.RoleController, role: claim.RoleController, run: SessionRun{Role: claim.RoleController, GitHubLeaseGeneration: 4}, lease: "the lease of a read", asks: 1},
		{name: "the session's own retro role", claimRole: claim.RoleRetro, role: claim.RoleRetro, run: SessionRun{Role: claim.RoleRetro, GitHubLeaseGeneration: 4}, lease: "the lease of a read", asks: 1},
	} {
		asks := 0
		m := &Machine{claim: Claim{Issue: "LEGION-209", Role: cmp.Or(c.claimRole, fuzzer), Generation: 4, SessionRun: c.run},
			deps: Deps{GitHubLeaseRole: func(context.Context, string, claim.Role) (string, error) {
				asks++
				return "the lease of a read", nil
			}}}
		lease, err := m.resolveGitHubLeaseRole(t.Context(), c.role)
		if err != nil || lease != c.lease || asks != c.asks {
			t.Errorf("%s: lease %q, error %v, after %d asks of deps.GitHubLeaseRole; want %q after %d", c.name, lease, err, asks, c.lease, c.asks)
		}
	}
}

// noGitHubRoleStep fails t where the worker holds or attempts a Cipher GitHub role step, or where deps.GitHubLeaseRole
// was asked other than asks times.
func noGitHubRoleStep(t *testing.T, h *harness, broker *roleSessionTestBroker, peer *roleSessionTestPeer, asked, asks int, when string) {
	t.Helper()
	if role := h.claim().GitHubRole; role.HasStep() || broker.step != "" || peer.live != "" || len(peer.steps) != 0 || asked != asks {
		t.Fatalf("%s: the claim's GitHub role %+v, Cipher step %q as %q, socket step %q after %d socket changes, %d asks of deps.GitHubLeaseRole; "+
			"want no step, so that the worker keeps its owner route, after %d asks", when, role, broker.step, broker.role, peer.live, len(peer.steps), asked, asks)
	}
}

// A role whose type names no Cipher lease role, such as a type that a deployment defines, takes no GitHub role
// step (NoGitHubRoleStep), the lease that its start's read of the role gave. Its first unprompted turn, a message
// and a task message all go to the worker with no step, so the worker keeps the owner route that main serves it,
// and the machine reads the role for none of them.
func TestARoleOfATypeThatNamesNoLeaseTakesNoGitHubRoleStep(t *testing.T) {
	broker, peer := &roleSessionTestBroker{}, &roleSessionTestPeer{}
	c := queuedClaim()
	c.Token, c.Role = "legion-LEGION-209-curator", "curator"
	asked := 0
	h := githubRoleHarnessOf(t, c, NoGitHubRoleStep, broker, peer, func(context.Context, string, claim.Role) (string, error) {
		asked++
		return NoGitHubRoleStep, nil
	})
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
	noGitHubRoleStep(t, h, broker, peer, asked, 0, "the first unprompted turn")
	h.must(RequestDeliver{Claim: h.token, ID: "curate", Task: "Curate the corpus."})
	h.wantPrompts(1)
	if p := h.store.load(h.token).Pending; p == nil || p.ID != "curate" || p.GitHubLeaseRole != NoGitHubRoleStep {
		t.Fatalf("the sent message is stored as %+v, want curate with the lease %q", p, NoGitHubRoleStep)
	}
	noGitHubRoleStep(t, h, broker, peer, asked, 0, "a message")
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
	h.must(RequestDeliver{Claim: h.token, ID: "curate-task", Role: c.Role, Task: "Curate the next corpus.", GitHubLeaseRole: NoGitHubRoleStep,
		TaskLaunch:      &claim.TaskLaunch{Issue: c.Issue, Task: "curate", Attempt: "attempt-1", Launch: 1},
		TaskLaunchProof: claim.TaskLaunchProof{TeamRun: "team-run-1", BindingID: "binding-1"}})
	if sent := h.wantPrompts(2)[1]; sent.DeliveryID != "curate-task" {
		t.Fatalf("the second prompt carries the delivery %q, want the task message curate-task", sent.DeliveryID)
	}
	h.must(StreamTurnStart{Claim: h.token})
	noGitHubRoleStep(t, h, broker, peer, asked, 0, "a task message")
}

// A task message whose role's type names no lease takes no GitHub role step also on a worker of another role,
// such as an implementer that runs an outside task: the worker keeps its owner route through the task's turn,
// and the machine takes no step for the worker's own role in its place.
func TestATaskThatNamesNoLeaseTakesNoStepForTheWorkersOwnRole(t *testing.T) {
	broker, peer := &roleSessionTestBroker{}, &roleSessionTestPeer{}
	asked := 0
	h := githubRoleHarnessOf(t, queuedClaim(), "", broker, peer, func(_ context.Context, _ string, role claim.Role) (string, error) {
		asked++
		return string(role), nil
	})
	h.must(RequestDeliver{Claim: h.token, ID: "curate-task", Role: "curator", Task: "Curate the corpus.", GitHubLeaseRole: NoGitHubRoleStep,
		TaskLaunch:      &claim.TaskLaunch{Issue: h.claim().Issue, Task: "curate", Attempt: "attempt-1", Launch: 1},
		TaskLaunchProof: claim.TaskLaunchProof{TeamRun: "team-run-1", BindingID: "binding-1"}})
	h.wantPrompts(1)
	noGitHubRoleStep(t, h, broker, peer, asked, 0, "the task message")
	h.must(StreamTurnStart{Claim: h.token})
	noGitHubRoleStep(t, h, broker, peer, asked, 0, "the task's turn")
}

// A task message whose role's type names no lease is answered to the agent's ask as main answers it, also where
// the daemon has no connection to the worker's shim, and a turn that starts before the ask is known to be
// carried takes no step for the worker's own role in its place: the task's turn keeps the owner route, also
// where the daemon builds the machine again from its row in that turn and so forgets the ask.
func TestATaskThatNamesNoLeaseIsAnsweredToItsAskAndItsTurnTakesNoStep(t *testing.T) {
	for _, order := range []string{"TurnStartFirst", "AskCarriedFirst", "RestartBeforeCarried"} {
		t.Run(order, func(t *testing.T) {
			broker, peer := &roleSessionTestBroker{}, &roleSessionTestPeer{}
			asked := 0
			h := githubRoleHarnessOf(t, queuedClaim(), "", broker, peer, func(_ context.Context, _ string, role claim.Role) (string, error) {
				asked++
				return string(role), nil
			})
			task := RequestDeliver{Claim: h.token, ID: "curate-task", Role: "curator", Task: "Curate the corpus.", GitHubLeaseRole: NoGitHubRoleStep,
				TaskLaunch:      &claim.TaskLaunch{Issue: h.claim().Issue, Task: "curate", Attempt: "attempt-1", Launch: 1},
				TaskLaunchProof: claim.TaskLaunchProof{TeamRun: "team-run-1", BindingID: "binding-1"}}
			h.must(task)
			sent := h.wantPrompts(1)[0]
			h.must(StreamLateRefusal{Claim: h.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID,
				ConnSequence: h.conn.Sequence(), Outcome: runtime.OutcomePromptRefused, Error: "the provider refused the task prompt"})
			if p := h.pending(); p.ID != task.ID || !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
				t.Fatalf("before the ask the task must be waiting unread: %+v", p)
			}
			h.conns.Remove(h.token)
			answer, err := h.m.AskExactTask(h.ctx, h.claim(), task.ID, *task.TaskLaunch, func() bool { return false })
			if err != nil || answer.DeliveryID != task.ID || answer.Task != task.Task {
				t.Fatalf("the ask with no connection to the shim = %+v, %v; want the task under %q, as main answers it", answer, err, task.ID)
			}
			h.conns.Register(h.token, h.conn)
			carry := func() {
				t.Helper()
				if err := h.m.AskCarried(h.ctx, h.claim(), answer.DeliveryID); err != nil {
					t.Fatalf("AskCarried: %v", err)
				}
			}
			if order == "AskCarriedFirst" {
				carry()
			}
			h.must(StreamTurnStart{Claim: h.token})
			noGitHubRoleStep(t, h, broker, peer, asked, 0, "the turn's start")
			if order == "RestartBeforeCarried" {
				h.restart()
				if !h.m.restoredTurn {
					t.Fatal("control: the restored claim does not hold the turn that the restart left open")
				}
				h.conns.Register(h.token, h.conn)
				h.must(StreamHello{Claim: h.token, Generation: h.generation(), TurnEnds: true,
					AgentSecrets: &AgentSecretsIdentity{Thumbprint: testIdentity.Thumbprint, PodToken: testIdentity.PodToken}})
				noGitHubRoleStep(t, h, broker, peer, asked, 0, "the shim's hello after a restart in the turn")
				h.observe(runtime.Alive)
				h.wantState(StateWorking)
				carry()
				noGitHubRoleStep(t, h, broker, peer, asked, 0, "the carried word of the ask that the restart forgot")
				return
			}
			if order == "TurnStartFirst" {
				carry()
			}
			if p := h.store.load(h.token).Pending; p == nil || p.ID != task.ID || p.ConfirmedAt.IsZero() {
				t.Fatalf("the turn did not confirm the task %q: %+v", task.ID, p)
			}
			noGitHubRoleStep(t, h, broker, peer, asked, 0, "the task's confirmed turn")
		})
	}
}

// A role step that an unprompted turn left unsent through a Cipher outage does not start for a task message whose
// role's type names no lease: the message is sent as main sends it, also where Cipher would refuse the step, and
// the task's turn keeps the owner route, whether the task was sent, answered to an ask with no connection, or
// sent at the shim's hello after it waited with no connection.
func TestATaskThatNamesNoLeaseDropsAStepThatNoSendReached(t *testing.T) {
	for _, way := range []string{"Sent", "Asked", "Reconnected"} {
		t.Run(way, func(t *testing.T) {
			broker, peer := &roleSessionTestBroker{}, &roleSessionTestPeer{}
			asked := 0
			h := githubRoleHarnessOf(t, queuedClaim(), "", broker, peer, func(_ context.Context, _ string, role claim.Role) (string, error) {
				asked++
				return string(role), nil
			})
			broker.roleErr = runtime.ErrGitHubCipherUnreachable
			h.must(StreamTurnStart{Claim: h.token})
			h.must(StreamTurnEnd{Claim: h.token})
			if role := h.claim().GitHubRole; role.Step == "" || !role.Unsent || role.PreviousStep != "" || asked != 1 {
				t.Fatalf("premise: the unprompted turn in the outage left the role %+v after %d asks, want one unsent step of the worker's own role", role, asked)
			}
			task := RequestDeliver{Claim: h.token, ID: "curate-task", Role: "curator", Task: "Curate the corpus.", GitHubLeaseRole: NoGitHubRoleStep,
				TaskLaunch:      &claim.TaskLaunch{Issue: h.claim().Issue, Task: "curate", Attempt: "attempt-1", Launch: 1},
				TaskLaunchProof: claim.TaskLaunchProof{TeamRun: "team-run-1", BindingID: "binding-1"}}
			switch way {
			case "Sent":
				broker.roleErr = permanentErr{msg: "the role is not allowed"}
				h.must(task)
				if sent := h.wantPrompts(1)[0]; sent.DeliveryID != task.ID {
					t.Fatalf("the prompt carries the delivery %q, want the task message %q", sent.DeliveryID, task.ID)
				}
			case "Asked":
				broker.roleErr = nil
				h.conns.Remove(h.token)
				h.must(task)
				answer, err := h.m.AskExactTask(h.ctx, h.claim(), task.ID, *task.TaskLaunch, func() bool { return false })
				if err != nil || answer.DeliveryID != task.ID {
					t.Fatalf("the ask with no connection to the shim = %+v, %v; want the task %q", answer, err, task.ID)
				}
				h.conns.Register(h.token, h.conn)
			case "Reconnected":
				broker.roleErr = permanentErr{msg: "the role is not allowed"}
				h.conns.Remove(h.token)
				h.must(task)
				if prompts := h.prompts(); len(prompts) != 0 {
					t.Fatalf("control: the task was sent with no connection to the shim: %+v", prompts)
				}
				h.helloWithIdentity()
				if sent := h.wantPrompts(1)[0]; sent.DeliveryID != task.ID {
					t.Fatalf("the prompt at the shim's hello carries the delivery %q, want the task message %q", sent.DeliveryID, task.ID)
				}
			}
			h.must(StreamTurnStart{Claim: h.token})
			h.m.mu.Lock()
			_, retry := h.m.timers[TimerGitHubRole]
			h.m.mu.Unlock()
			if retry {
				if err := h.fireNow(TimerGitHubRole); err != nil {
					t.Fatalf("the role step's retry in the task's turn: %v", err)
				}
			}
			noGitHubRoleStep(t, h, broker, peer, asked, 1, "the task's turn")
		})
	}
}

// A message to the session's own role takes the lease that the start of the live process recorded, and the
// delivery keeps none of it: a message that waited through a Cipher outage, and that a relaunch sends again,
// takes the new start's lease, not the ended process's.
func TestAMessageThatARelaunchSendsAgainTakesTheNewStartsGitHubLease(t *testing.T) {
	broker, peer := &roleSessionTestBroker{}, &roleSessionTestPeer{}
	c := queuedClaim()
	c.Token, c.Role = "legion-legion-legion-209-fuzzer", "fuzzer"
	h := githubRoleHarnessOf(t, c, "implementer", broker, peer, func(context.Context, string, claim.Role) (string, error) {
		return "the lease of a read", nil
	})
	broker.roleErr = transientRoleError{}
	if err := h.handle(RequestDeliver{Claim: h.token, ID: "fuzz", Task: "Fuzz the parser."}); !errors.Is(err, transientRoleError{}) {
		t.Fatalf("the message in the Cipher outage returned %v, want the broker's refusal", err)
	}
	if prompts := h.prompts(); len(prompts) != 0 {
		t.Fatalf("the message was sent during the Cipher outage: %+v", prompts)
	}
	if p := h.store.load(h.token).Pending; p == nil || p.ID != "fuzz" || p.GitHubLeaseRole != "" {
		t.Fatalf("the waiting message is stored as %+v, want fuzz with no lease of its own", p)
	}
	if attempt := h.claim().GitHubRole.Pending; attempt == nil || attempt.ID != "fuzz" || attempt.Role.LeaseRole != "implementer" {
		t.Fatalf("the role attempt in the outage is %+v, want fuzz under the start's lease implementer", attempt)
	}
	h.specs.mu.Lock()
	h.specs.gitHubLease = "architect"
	h.specs.mu.Unlock()
	h.rt.ScriptResume(fake.SpawnResult{Locator: runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: h.token, Incarnation: runtime.SandboxIncarnation("pod-uid-9", 2),
		Sandbox:            &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-209", PodUID: "pod-uid-9", Container: "roles", Generation: 2},
		GitHubRoleSessions: true,
	}})
	h.observe(runtime.Gone)
	broker.roleErr = nil
	h.wantState(StateLaunching)
	h.helloWithIdentity()
	h.register()
	h.ready()
	if sent := h.wantPrompts(1)[0]; sent.DeliveryID != "fuzz" {
		t.Fatalf("the relaunched process was sent %q, want the waiting message fuzz", sent.DeliveryID)
	}
	if got := h.claim().SessionRun; broker.role != "architect" || peer.live == "" || peer.live != broker.step {
		t.Fatalf("the message went to the relaunched process with the Cipher lease %q (socket step %q, broker step %q); the new start recorded %q in generation %d. Want architect",
			broker.role, peer.live, broker.step, got.GitHubLeaseRole, got.GitHubLeaseGeneration)
	}
}

func TestGitHubRoleSurvivesAnUnpromptedTurnAndDaemonRestart(t *testing.T) {
	broker, peer := &roleSessionTestBroker{}, &roleSessionTestPeer{}
	h := githubRoleHarness(t, broker, peer)
	h.must(askedDelivery)
	h.wantPrompts(1)
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
	if h.claim().Pending != nil || peer.live == "" {
		t.Fatalf("after the assigned turn: pending=%v, live socket step=%q", h.claim().Pending, peer.live)
	}
	step := peer.live
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
	if peer.live != step || broker.step != step {
		t.Fatalf("after a wake without a task: socket=%q, broker=%q, want %q", peer.live, broker.step, step)
	}
	peer.live = ""
	h.restart()
	h.helloWithIdentity()
	if peer.live != step || broker.step != step {
		t.Fatalf("after a new daemon reads the idle claim: socket=%q, broker=%q, want %q", peer.live, broker.step, step)
	}
}

func TestAReusedWorkerChangesGitHubRoleBeforeItsNextAssignment(t *testing.T) {
	broker, peer := &roleSessionTestBroker{}, &roleSessionTestPeer{}
	h := githubRoleHarness(t, broker, peer)
	h.must(askedDelivery)
	h.wantPrompts(1)
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
	previous := peer.live
	before := len(peer.steps)
	h.must(RequestDeliver{Claim: h.token, Role: claim.RoleReviewer, ID: "review",
		Task: "Review this change."})
	h.wantPrompts(2)
	if previous == "" || broker.role != "reviewer" || broker.step == previous || peer.live != broker.step {
		t.Fatalf("review on the reused worker: previous=%q, current=%q/%q, socket=%q", previous, broker.step, broker.role, peer.live)
	}
	if sent := peer.steps[before:]; len(sent) != 2 || sent[0].active || sent[0].step != previous || !sent[1].active || sent[1].step != broker.step {
		t.Fatalf("socket changes for the role switch = %+v, want end of %q then start of %q", sent, previous, broker.step)
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
	reviewer := peer.live
	h.must(RequestDeliver{Claim: h.token, Role: claim.RoleImplementer, ID: "implement-again",
		Task: "Implement the requested changes."})
	h.wantPrompts(3)
	if broker.role != "implementer" || broker.step == reviewer || peer.live != broker.step {
		t.Fatalf("implementer assignment kept the reviewer role: previous=%q, broker=%q/%q, socket=%q", reviewer, broker.step, broker.role, peer.live)
	}
}

func TestGitHubRoleChangeWaitsWhileCipherHasThePreviousRole(t *testing.T) {
	broker, peer := &roleSessionTestBroker{}, &roleSessionTestPeer{}
	h := githubRoleHarness(t, broker, peer)
	h.must(askedDelivery)
	h.wantPrompts(1)
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
	old := broker.step
	if old == "" || broker.role != "implementer" || peer.live != old {
		t.Fatal("the initial implementer role was not activated")
	}

	broker.roleErr = runtime.ErrGitHubCipherUnreachable
	request := RequestDeliver{Claim: h.token, Role: claim.RoleReviewer, ID: "review", Task: "Review this change."}
	_ = h.handle(request)
	if p := h.claim().Pending; p == nil || p.ID != request.ID {
		t.Fatalf("role change was not queued: %+v", p)
	}
	if prompts := h.prompts(); len(prompts) != 1 {
		t.Fatalf("review was delivered during the dial failure while Cipher kept %s/%s active", broker.role, broker.step)
	}
	if broker.step != old {
		t.Fatal("the dial failure unexpectedly changed Cipher's role")
	}

	broker.roleErr = nil
	h.advance(5 * time.Second)
	h.wantPrompts(2)
	if broker.role != "reviewer" || broker.step == old || peer.live != broker.step {
		t.Fatalf("review was not authorized after Cipher recovered: broker=%q/%q, socket=%q", broker.step, broker.role, peer.live)
	}
}

func TestGitHubRoleProbeFailuresLeaveTheLiveSocketRunning(t *testing.T) {
	broker, peer := &roleSessionTestBroker{}, &roleSessionTestPeer{}
	h := githubRoleHarness(t, broker, peer)
	h.must(askedDelivery)
	h.wantPrompts(1)
	h.must(StreamTurnStart{Claim: h.token})
	step := peer.live
	if step == "" {
		t.Fatal("the worker has no live GitHub socket before the probe failures")
	}

	broker.roleErr = transientRoleError{}
	_ = h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}})
	if peer.live != step {
		t.Fatal("the first failed probe stopped the socket")
	}
	h.advance(5 * time.Second)
	if peer.live != step {
		t.Fatalf("the second failed probe stopped the socket for %q while Cipher kept the step active", step)
	}
}

func TestGitHubRoleEndedEnrollmentDoesNotHoldANewAssignment(t *testing.T) {
	broker, peer := &roleSessionTestBroker{}, &roleSessionTestPeer{}
	h := githubRoleHarness(t, broker, peer)
	h.must(askedDelivery)
	h.wantPrompts(1)
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})

	broker.roleErr = &cipher.APIError{Status: http.StatusGone, Code: "GITHUB_ROLE_ENROLLMENT_ENDED"}
	request := RequestDeliver{Claim: h.token, Role: claim.RoleReviewer, ID: "review", Task: "Review this change."}
	if err := h.handle(request); err != nil {
		t.Fatalf("ended enrollment blocked the next assignment: %v", err)
	}
	h.wantPrompts(2)
}

func roleOnImplement(t *testing.T) (*harness, *roleSessionTestBroker) {
	t.Helper()
	broker, peer := &roleSessionTestBroker{}, &roleSessionTestPeer{}
	h := githubRoleHarness(t, broker, peer)
	h.must(askedDelivery)
	h.wantPrompts(1)
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
	return h, broker
}

func nativeReviewDelivery(h *harness) RequestDeliver {
	return RequestDeliver{
		Claim: h.token, ID: "review", Role: claim.RoleReviewer, Task: "Review this change.", GitHubLeaseRole: "reviewer",
		TaskLaunch:      &claim.TaskLaunch{Issue: h.claim().Issue, Task: "review", Attempt: "attempt-1", Launch: 1},
		TaskLaunchProof: claim.TaskLaunchProof{TeamRun: "team-run-1", BindingID: "binding-1"},
	}
}

func queueReviewDuringCipherOutage(t *testing.T, h *harness, broker *roleSessionTestBroker, review RequestDeliver) {
	t.Helper()
	previous := broker.step
	if broker.role != "implementer" || previous == "" {
		t.Fatalf("the earlier implementer turn left Cipher with role %q and step %q", broker.role, previous)
	}
	broker.roleErr = runtime.ErrGitHubCipherUnreachable
	if err := h.handle(review); !errors.Is(err, runtime.ErrGitHubCipherUnreachable) {
		t.Fatalf("queue the review during the Cipher outage: %v", err)
	}
	h.wantPrompts(1)
	if broker.role != "implementer" || broker.step != previous {
		t.Fatalf("the unsent review changed Cipher to role %q and step %q", broker.role, broker.step)
	}
	if p := h.store.load(h.token).Pending; p == nil || p.ID != review.ID || !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
		t.Fatalf("the store does not hold the waiting unread review %q: %+v", review.ID, p)
	}
}

func TestGitHubRoleStaysWithTheRunningTurnWhileAnotherTaskWaits(t *testing.T) {
	h, broker := roleOnImplement(t)
	broker.roleErr = runtime.ErrGitHubCipherUnreachable
	_ = h.handle(RequestDeliver{Claim: h.token, Role: claim.RoleReviewer, ID: "review", Task: "Review this change."})
	h.wantPrompts(1)
	h.must(StreamTurnStart{Claim: h.token})
	broker.roleErr = nil
	h.advance(5 * time.Second)
	if broker.role != "implementer" {
		t.Fatalf("a turn that never got the review has the role %q", broker.role)
	}
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantPrompts(2)
	if broker.role != "reviewer" {
		t.Fatalf("the review runs as %q", broker.role)
	}
}

func TestGitHubRoleRestartDoesNotAttributeAnOwnTurnToAnUnsentDelivery(t *testing.T) {
	h, broker := roleOnImplement(t)
	broker.lostRoleReply = errors.New("the broker committed the change but did not reply")
	_ = h.handle(RequestDeliver{Claim: h.token, Role: claim.RoleReviewer, ID: "review", Task: "Review this change."})
	h.wantPrompts(1)
	if broker.role != "reviewer" {
		t.Fatal("Cipher did not apply the attempted change")
	}

	h.restart()
	h.conn.SetStreaming(true)
	h.helloWithIdentity()
	p := h.claim().Pending
	if p == nil || !p.ConfirmedAt.IsZero() || broker.role != "implementer" {
		t.Fatalf("the unprompted turn at restart took the waiting delivery's role %q or confirmed it: %+v", broker.role, p)
	}

	h.conn.SetStreaming(false)
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantPrompts(2)
	if broker.role != "reviewer" {
		t.Fatalf("the review was sent with role %q", broker.role)
	}
}

func TestGitHubRoleRestartDoesNotAttributeAnOwnTurnToAnUnsentLaunch(t *testing.T) {
	h, broker := roleOnImplement(t)
	review := nativeReviewDelivery(h)
	queueReviewDuringCipherOutage(t, h, broker, review)
	previous := broker.step

	h.restart()
	h.conns.Remove(h.token)
	h.conn.SetStreaming(true)
	h.must(StreamTurnStart{Claim: h.token})
	broker.roleErr = nil
	h.helloWithIdentity()

	h.wantState(StateWorking)
	h.wantPrompts(1)
	if p := h.store.load(h.token).Pending; p == nil || p.ID != review.ID || !p.ConfirmedAt.IsZero() ||
		broker.role != "implementer" || broker.step != previous {
		t.Fatalf("the worker's own turn after restart left Cipher with role %q, step %q and pending delivery %+v; want implementer, step %q and unconfirmed launch %q",
			broker.role, broker.step, p, previous, review.ID)
	}
}

func TestGitHubRoleRestartConfirmsANativeTaskTheAgentAskedFor(t *testing.T) {
	h, broker := roleOnImplement(t)
	review := nativeReviewDelivery(h)
	queueReviewDuringCipherOutage(t, h, broker, review)
	broker.roleErr = nil

	answer, err := h.m.AskExactTask(h.ctx, h.claim(), review.ID, *review.TaskLaunch, func() bool { return false })
	if err != nil || answer != (AskedTask{Task: review.Task, DeliveryID: review.ID}) {
		t.Fatalf("ask for the native review = %+v, %v; want the review task under %q", answer, err, review.ID)
	}
	if broker.role != "reviewer" {
		t.Fatalf("answering the native review ask gave Cipher role %q, want reviewer", broker.role)
	}
	h.wantPrompts(1)
	if p := h.pending(); !p.ConfirmedAt.IsZero() {
		t.Fatalf("the ask alone confirmed the native launch: %+v", p)
	}

	h.restart()
	h.conns.Remove(h.token)
	h.conn.SetStreaming(true)
	h.must(StreamTurnStart{Claim: h.token})
	h.helloWithIdentity()

	h.wantState(StateWorking)
	h.wantPrompts(1)
	if p := h.store.load(h.token).Pending; p == nil || p.ID != review.ID || p.ConfirmedAt.IsZero() {
		t.Fatalf("the asked turn started after restart without confirming the native launch %q: %+v", review.ID, p)
	}
	if broker.role != "reviewer" {
		t.Fatalf("the asked turn after restart gave Cipher role %q, want reviewer", broker.role)
	}
}

func TestGitHubRoleOfAWithdrawnTaskIsNotTaken(t *testing.T) {
	h, broker := roleOnImplement(t)
	stands := true
	h.m.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return stands, nil }
	broker.roleErr = runtime.ErrGitHubCipherUnreachable
	_ = h.handle(RequestDeliver{Claim: h.token, Role: claim.RoleReviewer, ID: "review", Task: "Review this change.", Phase: phase.Reviewing, Generation: 1})
	stands = false
	h.advance(5 * time.Second)
	broker.roleErr = nil
	h.advance(5 * time.Second)
	_ = h.handle(RuntimeObservation{Observation: runtime.Observation{Kind: runtime.Alive, Locator: h.locator(), At: h.clock.Now()}})
	h.wantPrompts(1)
	if broker.role != "implementer" {
		t.Fatalf("the withdrawn review left the role %q", broker.role)
	}
}

func TestGitHubRoleFollowsAWaitsWake(t *testing.T) {
	h, broker := roleOnImplement(t)
	h.must(RequestDeliver{Claim: h.token, Role: claim.RoleReviewer, ID: "review", Task: "Review this change."})
	h.wantPrompts(2)
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
	h.must(RequestDeliver{Claim: h.token, Role: claim.RoleImplementer, ID: "wait", WaitID: "w-1", Task: "Your wait ended."})
	h.wantPrompts(3)
	if broker.role != "implementer" {
		t.Fatalf("the implementer's wait ended and its work runs as %q", broker.role)
	}
}

func TestGitHubRoleRestoresThePreviousWorkAfterAChangedDeliveryIsWithdrawn(t *testing.T) {
	broker, peer := &roleSessionTestBroker{}, &roleSessionTestPeer{}
	h := githubRoleHarness(t, broker, peer)
	h.must(askedDelivery)
	h.wantPrompts(1)
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
	old := broker.step
	stands := true
	h.m.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return stands, nil }
	peer.socketErr = errors.New("the new role socket could not start")
	_ = h.handle(RequestDeliver{Claim: h.token, Role: claim.RoleReviewer, ID: "review", Task: "Review this change.", Phase: phase.Reviewing, Generation: 1})
	h.wantPrompts(1)
	if broker.role != "reviewer" || broker.step == old {
		t.Fatal("Cipher did not commit the attempted role change")
	}
	stands, peer.socketErr = false, nil
	h.advance(5 * time.Second)
	h.wantPrompts(1)
	if broker.role != "implementer" || broker.step == old || peer.live != broker.step {
		t.Fatalf("after dropping the changed delivery: broker=%s/%s, socket=%q", broker.role, broker.step, peer.live)
	}
}

func TestGitHubRoleReturnsToTheBusyTurnsWorkWhenThePromptIsRefused(t *testing.T) {
	h, broker := roleOnImplement(t)
	h.conn.SetStreaming(true)
	h.conn.FailPrompt(busyRefusal())
	h.must(RequestDeliver{Claim: h.token, Role: claim.RoleReviewer, ID: "review", Task: "Review this change."})
	h.wantPrompts(2)
	h.wantState(StateWorking)
	if p := h.claim().Pending; p == nil || !p.ConfirmedAt.IsZero() || broker.role != "implementer" {
		t.Fatalf("the busy turn has role %q and pending delivery %+v", broker.role, p)
	}
}

func TestGitHubRoleReturnsWhenAReplayedRefusalTakesTheTaskBack(t *testing.T) {
	h, broker := roleOnImplement(t)
	h.must(RequestDeliver{Claim: h.token, ID: "review", Role: claim.RoleReviewer, Task: "Review this change."})
	review := h.wantPrompts(2)[1]
	h.conn.SetStreaming(true)
	h.must(StreamTurnStart{Claim: h.token})
	if p := h.pending(); p.ID != review.DeliveryID || p.ConfirmedAt.IsZero() || broker.role != "reviewer" {
		t.Fatalf("the turn provisionally confirmed the review with Cipher role %q and pending delivery %+v; want reviewer and %q confirmed",
			broker.role, p, review.DeliveryID)
	}

	h.helloWithIdentity()
	h.must(StreamLateRefusal{Claim: h.token, DeliveryID: review.DeliveryID, SendID: review.SendID,
		Outcome: runtime.OutcomeAgentBusy, Error: busyWords, Replayed: true, ConnSequence: h.conn.Sequence()})

	h.wantState(StateWorking)
	h.wantPrompts(2)
	if p := h.pending(); p.ID != review.DeliveryID || !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
		t.Fatalf("the replayed busy refusal left %+v, want %q waiting unread", p, review.DeliveryID)
	}
	if broker.role != "implementer" {
		t.Fatalf("the worker's own turn still has Cipher role %q after the replayed refusal, want implementer", broker.role)
	}
}

func TestGitHubRoleReturnsToTheEarlierWorkWhenAProvisionalTurnIsTakenBack(t *testing.T) {
	h, broker := roleOnImplement(t)
	gated := newGatedConn()
	gated.SetStreaming(true)
	gated.FailPrompt(busyRefusal())
	h.deps.Conns.(roleSessionTestConns).peer.Conn = gated
	defer func() { gated.release <- struct{}{} }()
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Role: claim.RoleReviewer, ID: "review", Task: "Review this change."}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the review prompt", gated.entered)
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token}); err != nil {
		t.Fatal(err)
	}
	if p := h.claim().Pending; p == nil || p.ConfirmedAt.IsZero() {
		t.Fatalf("the unanswered prompt was not provisionally confirmed: %+v", p)
	}
	gated.release <- struct{}{}
	h.m.Wait()
	if p := h.claim().Pending; p == nil || !p.ConfirmedAt.IsZero() || broker.role != "implementer" {
		t.Fatalf("after taking back the turn's confirmation: role %q, delivery %+v", broker.role, p)
	}
}

func TestGitHubRoleStaysWithTheResentPromptTheAgentHolds(t *testing.T) {
	h, broker := roleOnImplement(t)
	h.must(RequestDeliver{Claim: h.token, Role: claim.RoleReviewer, ID: "review", Task: "Review this change."})
	h.wantPrompts(2)
	h.advance(testRPC)
	h.conn.SetStreaming(true)
	h.observe(runtime.Alive)
	h.wantPrompts(3)
	h.wantState(StateWorking)
	if p := h.claim().Pending; p == nil || !p.ConfirmedAt.IsZero() || broker.role != "reviewer" {
		t.Fatalf("the resent prompt is not waiting for its turn confirmation: role %q, delivery %+v", broker.role, p)
	}
	h.observe(runtime.Alive)
	if broker.role != "reviewer" {
		t.Fatalf("the observation changed the role of the prompt the agent holds to %q", broker.role)
	}
	h.restart()
	h.helloWithIdentity()
	if broker.role != "reviewer" {
		t.Fatalf("a rebuilt daemon changed the role of the prompt the agent holds to %q", broker.role)
	}
}

func TestGitHubRoleStaysWithConfirmedWorkReplacedInTheQueue(t *testing.T) {
	h, broker := roleOnImplement(t)
	h.must(RequestDeliver{Claim: h.token, Role: claim.RoleReviewer, ID: "review", Task: "Review this change."})
	h.wantPrompts(2)
	h.must(StreamTurnStart{Claim: h.token, DeliveryID: "review"})
	h.must(RequestDeliver{Claim: h.token, Role: claim.RoleImplementer, ID: "next", Task: "Implement the next change."})
	h.wantPrompts(2)
	if p := h.claim().Pending; p == nil || p.ID != "next" || broker.role != "reviewer" {
		t.Fatalf("the running review has role %q with pending delivery %+v", broker.role, p)
	}
}

func TestGitHubRoleRetriesALostUpdateReplyInFiveSeconds(t *testing.T) {
	h, broker := roleOnImplement(t)
	broker.lostRoleReply = errors.New("the broker reply was lost after committing the update")
	_ = h.handle(RequestDeliver{Claim: h.token, Role: claim.RoleReviewer, ID: "review", Task: "Review this change."})
	h.wantPrompts(1)
	if broker.role != "reviewer" {
		t.Fatal("Cipher did not commit the role change before losing the answer")
	}
	h.advance(5 * time.Second)
	h.wantPrompts(2)
}

func TestGitHubEnrollmentEndedBeforeThePaneLearnsItsIDDoesNotHoldATask(t *testing.T) {
	broker := &roleSessionTestBroker{fakeEnroller: &fakeEnroller{
		enrollErr: &cipher.APIError{Status: http.StatusGone, Code: "GITHUB_ROLE_ENROLLMENT_ENDED"},
	}}
	h := githubRoleHarness(t, broker, &roleSessionTestPeer{})
	h.must(askedDelivery)
	h.wantPrompts(1)
	if h.claim().Enrollment != nil {
		t.Fatal("the broker did not make a new enrollment for the expired launch")
	}
}

func TestGitHubRoleRetriesFailedSocketAndReconcilesAtTurnAndProbe(t *testing.T) {
	broker := &roleSessionTestBroker{}
	peer := &roleSessionTestPeer{socketErr: errors.New("socket could not start")}
	h := githubRoleHarness(t, broker, peer)
	if err := h.handle(askedDelivery); !errors.Is(err, peer.socketErr) {
		t.Fatalf("deliver while socket startup fails: %v", err)
	}
	h.wantPrompts(0)
	step := broker.step
	if step == "" {
		t.Fatal("the socket failed before a broker step was authorized")
	}
	peer.socketErr = nil
	h.advance(5 * time.Second)
	h.wantPrompts(1)
	if peer.live != step {
		t.Fatalf("retry socket=%q, want existing broker step %q", peer.live, step)
	}
	peer.live = ""
	h.must(StreamTurnStart{Claim: h.token})
	if peer.live != step {
		t.Fatalf("turn start did not recover the socket for %q", step)
	}
	peer.live = ""
	h.observe(runtime.Alive)
	if peer.live != step {
		t.Fatalf("alive probe did not recover the socket for %q", step)
	}
}

func TestLateAskedTurnRefusalUsesTheSameLiveGitHubRole(t *testing.T) {
	broker, peer := &roleSessionTestBroker{}, &roleSessionTestPeer{}
	h := githubRoleHarness(t, broker, peer)
	h.must(askedDelivery)
	h.wantPrompts(1)
	h.advance(testRPC)
	asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil)
	if err != nil || asked.DeliveryID != askedDelivery.ID {
		t.Fatalf("ask for the unanswered delivery: %+v, %v", asked, err)
	}
	if err := h.m.AskCarried(h.ctx, h.claim(), asked.DeliveryID); err != nil {
		t.Fatal(err)
	}
	h.must(StreamTurnStart{Claim: h.token})
	step := peer.live
	h.must(StreamTurnEnd{Claim: h.token})
	if h.claim().Pending != nil {
		t.Fatal("the asked turn did not retire its delivery")
	}
	if peer.live == "" {
		broker.ended = true
	}
	h.must(RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 1, Refused: true,
		HTTPStatus: 429, Message: "rate limited", Unprompted: true, Carried: asked.DeliveryID})
	if p := h.claim().Pending; p == nil || p.ID != askedDelivery.ID || p.ProviderErrorRetries != 1 {
		t.Fatalf("provider refusal did not take back the exact delivery: %+v", p)
	}
	if err := h.fireNow(TimerPromptRetry); err != nil {
		t.Fatalf("retry the taken-back task: %v", err)
	}
	h.m.Wait()
	h.wantPrompts(2)
	if peer.live != step || broker.step != step {
		t.Fatalf("the restored task changed its role step: socket=%q, broker=%q, want %q", peer.live, broker.step, step)
	}
}

func TestGitHubRoleRecoversDuringTheDeliveryThatStartedDuringAnEnrollmentOutage(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := &roleSessionTestBroker{fakeEnroller: &fakeEnroller{
		now:       h.clock.Now,
		enrollErr: fmt.Errorf("%w: the broker dial was refused", runtime.ErrGitHubCipherUnreachable),
	}}
	peer := &roleSessionTestPeer{Conn: h.conn}
	h.deps.Secrets = broker
	h.deps.Conns = roleSessionTestConns{Conns: h.conns, peer: peer}
	h.deps.GitHubLeaseRole = func(context.Context, string, claim.Role) (string, error) {
		return "implementer", nil
	}
	h.start(h.store.load(h.token))
	h.rt.ScriptSpawn(fake.SpawnResult{Locator: runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: testToken, Incarnation: runtime.SandboxIncarnation("pod-uid-9", 1),
		Sandbox:            &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-209", PodUID: "pod-uid-9", Container: "roles", Generation: 1},
		GitHubRoleSessions: true,
	}})
	h.launch()
	h.helloWithIdentity()
	h.register()
	h.ready()
	const delivery = "implement-widget"
	h.must(RequestDeliver{Claim: h.token, ID: delivery, Task: "implement the widget"})
	h.wantPrompts(1)
	h.must(StreamTurnStart{Claim: h.token})
	saved := h.store.load(h.token)
	attempt := saved.GitHubRole.Pending
	if len(peer.steps) != 0 || saved.Pending == nil || saved.Pending.ConfirmedAt.IsZero() ||
		attempt == nil || attempt.ID != delivery || attempt.Role.Step == "" {
		t.Fatalf("outage sent shim steps %+v or did not save the confirmed delivery's role: %+v", peer.steps, attempt)
	}
	step := attempt.Role.Step

	broker.enrollErr = errors.New("the launcher sign-in has not settled")
	h.advance(5 * time.Second)
	if len(peer.steps) != 0 {
		t.Fatalf("the pending launcher login sent shim steps %+v", peer.steps)
	}

	broker.enrollErr = nil
	h.advance(5 * time.Second)
	h.wantState(StateWorking)
	h.wantPrompts(1)
	want := roleSessionTestStep{enrollment: "enr-1", step: step, session: session, active: true}
	if len(peer.steps) != 1 || peer.steps[0] != want {
		t.Fatalf("steps after recovery = %+v, want %+v for the same delivery", peer.steps, want)
	}
	if got := h.conn.Enrollments(); len(got) != 1 || got[0] != want.enrollment {
		t.Fatalf("the launched process holds enrollments %q after recovery, want [%s]", got, want.enrollment)
	}
	if broker.enrollment != want.enrollment || broker.step != step || broker.role != "implementer" {
		t.Fatalf("Cipher role update = %q/%q/%q, want the recovered enrollment and implementer delivery", broker.enrollment, broker.step, broker.role)
	}
}

func TestAnInitialGitHubRoleRefusalRetriesOnlyWhenTransient(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		controller bool
		refusal    error
		retries    bool
	}{
		{"delivery after a temporary broker failure", false, transientRoleError{}, true},
		{"delivery denied by policy", false, permanentErr{msg: "the role is not allowed"}, false},
		{"controller denied by policy", true, permanentErr{msg: "the role is not allowed"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			c := queuedClaim()
			role, step := "implementer", "implement-widget"
			if tc.controller {
				c = controllerClaim()
				role, step = "controller", "controller"
			}
			h.token = c.Token
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			broker := &roleSessionTestBroker{fakeEnroller: &fakeEnroller{now: h.clock.Now}, roleErr: tc.refusal}
			peer := &roleSessionTestPeer{Conn: h.conn}
			h.deps.Secrets = broker
			h.deps.Conns = roleSessionTestConns{Conns: h.conns, peer: peer}
			h.deps.GitHubLeaseRole = func(context.Context, string, claim.Role) (string, error) { return role, nil }
			h.start(c)
			h.rt.ScriptSpawn(fake.SpawnResult{Locator: runtime.Locator{
				Runtime: runtime.RuntimeSandbox, Claim: c.Token, Incarnation: runtime.SandboxIncarnation("pod-uid-9", 1),
				Sandbox:            &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-209", PodUID: "pod-uid-9", Container: "roles", Generation: 1},
				GitHubRoleSessions: true,
			}})
			h.launch()
			h.helloWithIdentity()
			h.register()

			var event Event = RequestReady{Claim: h.token, Generation: h.generation(), Session: session}
			waiting := StateRegistered
			if !tc.controller {
				h.ready()
				event = RequestDeliver{Claim: h.token, ID: step, Task: "implement the widget"}
				waiting = StateReady
			}
			if err := h.handle(event); !errors.Is(err, tc.refusal) {
				t.Fatalf("the first decision returned %v, want the broker refusal %v", err, tc.refusal)
			}
			h.wantState(waiting)
			if got := h.store.load(h.token).State; got != waiting {
				t.Fatalf("the state after a refused authorization is durably %s, want %s", got, waiting)
			}
			h.wantPrompts(0)
			if len(peer.steps) != 0 {
				t.Fatal("the refusal activated a GitHub session or a direct fallback")
			}

			broker.roleErr = nil
			h.advance(5 * time.Second)
			if !tc.retries {
				h.wantState(waiting)
				h.wantPrompts(0)
				if len(peer.steps) != 0 {
					t.Fatal("a policy denial was retried without a new request")
				}
				return
			}
			saved := h.store.load(h.token).GitHubRole
			if saved.Step != "" || saved.Pending == nil || saved.Pending.ID != step || saved.Pending.Role.Step == "" {
				t.Fatalf("the waiting delivery does not hold its own persisted step: %+v", saved)
			}
			want := roleSessionTestStep{enrollment: "enr-1", step: saved.Pending.Role.Step, session: session, active: true}
			if len(peer.steps) != 1 || peer.steps[0] != want {
				t.Fatalf("activated GitHub steps = %+v, want one signed session for %+v", peer.steps, want)
			}
			h.wantPrompts(1)
			if p := h.store.load(h.token).Pending; p == nil || p.ID != step {
				t.Fatalf("the claim's pending delivery is %+v, want %q", p, step)
			}
		})
	}
}

type transientRoleError struct{}

func (transientRoleError) Error() string   { return "the broker's role route is temporarily unavailable" }
func (transientRoleError) Permanent() bool { return false }

type roleSessionTestBroker struct {
	*fakeEnroller
	enrollment, step, role string
	roleErr                error
	lostRoleReply          error
	ended                  bool
}

func (b *roleSessionTestBroker) GitHubRoleStep(context.Context, string) (string, bool, error) {
	if b.roleErr != nil {
		return "", false, b.roleErr
	}
	return b.step, b.step != "" && !b.ended, nil
}

func (b *roleSessionTestBroker) SetGitHubRoleStep(_ context.Context, enrollment, step, previous, role string, active bool) error {
	if previous != b.step || !active {
		return errors.New("unexpected role update")
	}
	if b.ended && b.step == step {
		return permanentErr{msg: "the previous GitHub role step does not match"}
	}
	b.enrollment, b.step, b.role = enrollment, step, role
	err := b.lostRoleReply
	b.lostRoleReply = nil
	return err
}

type roleSessionTestConns struct {
	runtime.Conns
	peer *roleSessionTestPeer
}

func (c roleSessionTestConns) Conn(token claim.Token) (runtime.Conn, bool) {
	_, ok := c.Conns.Conn(token)
	if !ok {
		return nil, false
	}
	return c.peer, true
}

type roleSessionTestStep struct {
	enrollment, step, session string
	active                    bool
}

type roleSessionTestPeer struct {
	runtime.Conn
	steps     []roleSessionTestStep
	live      string
	socketErr error
}

func (*roleSessionTestPeer) SupportsGitHubRoleStep() bool { return true }

func (p *roleSessionTestPeer) GitHubSessionStep(_ context.Context, enrollment, step, session string, active bool) error {
	p.steps = append(p.steps, roleSessionTestStep{enrollment, step, session, active})
	if active && p.socketErr != nil {
		return p.socketErr
	}
	if active {
		p.live = step
	} else if p.live == step {
		p.live = ""
	}
	return nil
}

func TestAnEnrollmentHeldPastTheHelloTokensExpiryPresentsAFreshToken(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := h.withSecrets()
	broker.enrollErr = errors.New("broker answered 0 NO_MACHINE_CREDENTIAL: token login failed: broker answered 503 DATABASE: down")
	h.launch()
	h.helloWithToken(podToken(h.clock.Now().Add(time.Hour)))
	h.register()
	h.ready()
	if c := h.claim(); c.Enrollment != nil {
		t.Fatalf("enrolled %+v while the login was pending", c.Enrollment)
	}

	h.clock.Advance(80 * time.Minute)
	broker.enrollErr = nil
	fresh := podToken(h.clock.Now().Add(time.Hour))
	h.conn.SetAgentSecretsToken(fresh)
	h.observe(runtime.Alive)

	if refused := h.logs.lines("agent-secrets: enrollment refused"); len(refused) != 0 {
		t.Fatalf("the enrollment was refused: %q", refused)
	}
	enrollments := broker.enrolled()
	if len(enrollments) != 1 || enrollments[0].PodToken != fresh {
		t.Fatalf("enrolled %+v, want one enrollment presenting the token the shim read after the hello's expired", enrollments)
	}
	if c := h.claim(); c.Enrollment == nil || c.Enrollment.ID != "enr-1" {
		t.Fatalf("stored enrollment %+v", c.Enrollment)
	}
	if h.m.identity.PodToken != "" {
		t.Fatal("the machine kept the pod token past the enrollment")
	}
}

func TestAHeldTokenIsReadAgainOnlyWhenItCouldExpireBeforeTheBrokerVerifiesIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		left  time.Duration
		reads int
	}{
		"expired":                    {-time.Minute, 1},
		"expiring within the margin": {testRPC + 30*time.Second, 1},
		"outliving the margin":       {testRPC + 2*time.Minute, 0},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			broker := h.withSecrets()
			fresh := podToken(h.clock.Now().Add(time.Hour))
			h.conn.SetAgentSecretsToken(fresh)
			hello := podToken(h.clock.Now().Add(tc.left))
			h.launch()
			h.helloWithToken(hello)
			h.register()
			want := hello
			if tc.reads > 0 {
				want = fresh
			}
			if enrollments := broker.enrolled(); len(enrollments) != 1 || enrollments[0].PodToken != want {
				t.Fatalf("enrolled %+v, want one enrollment presenting %s", enrollments, want)
			}
			if reads := h.conn.TokenReads(); reads != tc.reads {
				t.Fatalf("the shim was asked for its token %d times, want %d", reads, tc.reads)
			}
		})
	}
}

func TestAShimThatCannotReadItsTokenAgainWaitsForItsNextHello(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := h.withSecrets()
	h.conn.FailAgentSecretsToken(fmt.Errorf("worker-stream: %s refused agent-secrets-token: Unknown command: agent-secrets-token: %w", h.token, runtime.ErrTokenRefused))
	h.launch()
	h.helloWithToken(podToken(h.clock.Now().Add(-time.Minute)))
	h.register()
	h.ready()
	h.observe(runtime.Alive)
	if c := h.claim(); c.Enrollment != nil || len(broker.enrolled()) != 0 {
		t.Fatalf("enrolled %+v with no token to present", c.Enrollment)
	}
	if reads := h.conn.TokenReads(); reads != 1 {
		t.Fatalf("the shim was asked for its token %d times, want once: its refusal stands until its next hello", reads)
	}
	if lines := h.logs.lines("agent-secrets: the shim did not read its projected token again", "Unknown command"); len(lines) != 1 {
		t.Fatalf("log %q", h.logs.lines("agent-secrets"))
	}
	if refused := h.logs.lines("agent-secrets: enrollment refused"); len(refused) != 0 {
		t.Fatalf("the expired token reached the broker: %q", refused)
	}
	h.helloWithToken(podToken(h.clock.Now().Add(time.Hour)))
	if c := h.claim(); c.Enrollment == nil {
		t.Fatal("the fresh hello did not enroll")
	}
}

func TestATokenRequestTheTransportLosesIsRetriedOnTheNextAliveObservation(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := h.withSecrets()
	h.conn.FailAgentSecretsToken(errors.New("worker-stream: agent-secrets-token: no answer on the worker stream within the request's reply deadline"))
	h.launch()
	h.helloWithToken(podToken(h.clock.Now().Add(-time.Minute)))
	h.register()
	h.ready()
	if c := h.claim(); c.Enrollment != nil {
		t.Fatalf("enrolled %+v with no token to present", c.Enrollment)
	}
	h.conn.FailAgentSecretsToken(nil)
	fresh := podToken(h.clock.Now().Add(time.Hour))
	h.conn.SetAgentSecretsToken(fresh)
	h.observe(runtime.Alive)
	if enrollments := broker.enrolled(); len(enrollments) != 1 || enrollments[0].PodToken != fresh {
		t.Fatalf("enrolled %+v, want the alive observation to ask again and present what the shim read", enrollments)
	}
}

func TestAPermanentEnrollmentRefusalWaitsForTheNextHello(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := h.withSecrets()
	broker.enrollErr = permanentErr{"broker answered 403 POD_IDENTITY_MISMATCH: the token names another pod"}
	h.launch()
	h.helloWithIdentity()
	h.register()
	broker.enrollErr = nil
	h.observe(runtime.Alive)
	if c := h.claim(); c.Enrollment != nil {
		t.Fatal("a permanent refusal was retried with the same identity")
	}
	if lines := h.logs.lines("agent-secrets: enrollment refused", "POD_IDENTITY_MISMATCH"); len(lines) != 1 {
		t.Fatalf("log %q", h.logs.lines("agent-secrets"))
	}
	h.helloWithIdentity()
	if c := h.claim(); c.Enrollment == nil {
		t.Fatal("the fresh hello did not enroll")
	}
}

func TestTheEnrollmentIsResentToAReconnectedShim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.withSecrets()
	h.launch()
	h.helloWithIdentity()
	h.register()
	h.ready()
	h.must(StreamClosed{Claim: h.token})
	h.observe(runtime.Alive)
	h.helloWithIdentity()
	if got := h.conn.Enrollments(); len(got) != 2 || got[0] != got[1] {
		t.Fatalf("the shim was told %v, want the same id twice", got)
	}
	if h.m.identity == nil || h.m.identity.PodToken != "" {
		t.Fatalf("the held identity kept a live pod token after an already-enrolled hello: %+v", h.m.identity)
	}
}

func TestARestartKeepsTheEnrollmentAndTellsTheReconnectedShim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := h.withSecrets()
	h.launch()
	h.helloWithIdentity()
	h.register()
	h.ready()
	id := h.claim().Enrollment.ID
	h.restart()
	h.helloWithIdentity()
	if e := broker.enrolled(); len(e) != 1 {
		t.Fatalf("the restarted daemon enrolled again: %+v", e)
	}
	if c := h.claim(); c.Enrollment == nil || c.Enrollment.ID != id {
		t.Fatalf("the restarted claim holds %+v, want %s", c.Enrollment, id)
	}
	if got := h.conn.Enrollments(); len(got) != 2 || got[1] != id {
		t.Fatalf("the shim was told %v", got)
	}
}

func TestWithoutABrokerNothingIsEnrolledOrRevoked(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()
	h.helloWithIdentity()
	h.register()
	h.ready()
	if c := h.claim(); c.Enrollment != nil {
		t.Fatalf("enrolled %+v with no broker", c.Enrollment)
	}
	h.observe(runtime.Gone)
	if got := h.conn.Enrollments(); len(got) != 0 {
		t.Fatalf("the shim was told %v", got)
	}
}

type expiredTokenErr struct{ msg string }

func (e expiredTokenErr) Error() string      { return e.msg }
func (e expiredTokenErr) TokenExpired() bool { return true }

func TestAnExpiredTokenRefusalReadsTheTokenAgainAtTheNextObservation(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := h.withSecrets()
	broker.enrollErr = expiredTokenErr{"broker answered 403 POD_TOKEN_EXPIRED: the projected token has expired (oidc: token expired at 2026-10-11T04:54:28Z)"}
	h.launch()
	h.helloWithIdentity()
	h.register()
	h.ready()
	if lines := h.logs.lines("agent-secrets: the broker found the pod token expired", "POD_TOKEN_EXPIRED"); len(lines) != 1 {
		t.Fatalf("log %q", h.logs.lines("agent-secrets"))
	}
	if refused := h.logs.lines("agent-secrets: enrollment refused"); len(refused) != 0 {
		t.Fatalf("an expired token was read as a refusal of the key: %q", refused)
	}
	if h.m.identity == nil || h.m.identity.Thumbprint != testIdentity.Thumbprint || h.m.identity.PodToken != "" {
		t.Fatalf("held identity %+v, want the key kept and the expired token dropped", h.m.identity)
	}
	if reads := h.conn.TokenReads(); reads != 0 {
		t.Fatalf("the shim was asked for its token %d times before the refusal, want none: the daemon held it good", reads)
	}

	broker.enrollErr = nil
	fresh := podToken(h.clock.Now().Add(time.Hour + time.Minute))
	h.conn.SetAgentSecretsToken(fresh)
	h.observe(runtime.Alive)
	if reads := h.conn.TokenReads(); reads != 1 {
		t.Fatalf("the shim was asked for its token %d times at the next observation, want once", reads)
	}
	enrollments := broker.enrolled()
	if len(enrollments) != 1 || enrollments[0].PodToken != fresh || enrollments[0].Thumbprint != testIdentity.Thumbprint {
		t.Fatalf("enrolled %+v, want the same key enrolled once, with the token the shim read", enrollments)
	}
	if c := h.claim(); c.Enrollment == nil {
		t.Fatal("the claim records no enrollment")
	}
}

type nulIDEnroller struct{ *fakeEnroller }

func (e nulIDEnroller) Enroll(ctx context.Context, p PodEnrollment) (string, error) {
	id, err := e.fakeEnroller.Enroll(ctx, p)
	if err != nil {
		return "", err
	}
	return id + "\x00", nil
}

func TestABrokerEnrollmentIDWithNULIsHeldAsTheStoreKeepsIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.deps.Secrets = nulIDEnroller{&fakeEnroller{now: h.clock.Now}}
	h.start(h.store.load(h.token))
	h.launch()
	h.helloWithIdentity()
	h.register()

	const want = "enr-1\uFFFD"
	held, stored := h.claim().Enrollment, h.store.load(testToken).Enrollment
	if held == nil || stored == nil {
		t.Fatalf("the claim holds the enrollment %+v and its write carries %+v, want one in each", held, stored)
	}
	if held.ID != want {
		t.Errorf("the claim holds the enrollment id %q, want %q, as the store keeps the broker's", held.ID, want)
	}
	if stored.ID != want {
		t.Errorf("the claim's write carries the enrollment id %q, want %q", stored.ID, want)
	}
	if told := h.conn.Enrollments(); len(told) != 1 || told[0] != want {
		t.Errorf("the shim was told %q, want [%q]", told, want)
	}
}
