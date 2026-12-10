package sandbox

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// heldLaunch starts a launch of spec into the pod it keeps, and returns once that launch's start
// has reached spec's launcher, which holds it unanswered until hold closes (rig.holdStart), with
// the launch's own error channel. ctx is the launch's own context, which a caller cancels to cut
// the launch short.
func heldLaunch(t *testing.T, g *rig, ctx context.Context, hold chan struct{}, spec runtime.SpawnSpec) <-chan error {
	t.Helper()
	g.commandsMu.Lock()
	g.holdStart = hold
	g.commandsMu.Unlock()
	launched := make(chan error, 1)
	go func() { _, err := g.r.Spawn(ctx, spec); launched <- err }()
	testwait.WithinPolling(t, 10*time.Second, 5*time.Millisecond, "the launch's start to reach its launcher", func() bool {
		return slices.ContainsFunc(g.sent(spec.Claim), func(frame shimwire.Frame) bool {
			start, ok := frame.(shimwire.LauncherStart)
			return ok && start.Generation == spec.Generation
		})
	})
	return launched
}

// releaseStarts has the rig's launchers answer every start again, the starts held on hold among
// them (rig.holdStart).
func releaseStarts(g *rig, hold chan struct{}) {
	g.commandsMu.Lock()
	g.holdStart = nil
	g.commandsMu.Unlock()
	close(hold)
}

// ownerRig is a rig whose ActsAs says the owner acts as the role acting holds, or as itself while it
// holds none, with the owner launched once and stored, and its slot's Secret holding a lease the
// daemon has since re-minted, so its next launch has a write to make. held reads the token the
// owner slot's default hosts.yml holds. Its boot timeout is the rig's two seconds
// (withTestBootTimeout): a launch cut short stops the generation its start may have begun, and the
// rig's launcher, which holds that start unanswered, reads the stop only after it, so the stop's
// wait, a boot timeout and the stop grace, is what ends the launch.
func ownerRig(t *testing.T, acting *atomic.Value) (g *rig, held func() string) {
	t.Helper()
	g = launchedOwner(t, acting, withTestBootTimeout())
	slot := roleSecretName(SandboxName(rootToken), claim.RoleArchitect)
	editSecret(g, slot, func(s *corev1.Secret) { s.Data[GitHubHostsKey("sjawhar")] = []byte(ghconfig.Hosts("ghs_stale_lease")) })
	return g, func() string {
		t.Helper()
		return slotHostsToken(t, g, SandboxName(rootToken), claim.RoleArchitect)
	}
}

// A launch of the owner into the pod it keeps writes the owner slot's Secret for the App it judges
// then, the architect's own, and its start waits for that token. While the start waits, the
// owner's step starts and the outbox writes the slot for the step's App (WriteSlotCredential). No
// write of the slot lands while a launch into it is in flight (markSlotLaunch, refreshUpdate), so
// the step's write waits, for the launch's own end and for no clock, and the slot keeps the token
// the start names. Once the start is answered the step's write is made, and it returns only with
// the step's App in the slot: the moment the outbox tells the owner its step (ownerSlotHolds), so
// a notice told then finds the step's App. The control is the same launch with no step starting,
// which leaves the architect's own App in the slot.
func TestALaunchOvertakenByAStepsWriteLeavesTheSlotOnTheStepsApp(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		starts bool
	}{
		{name: "control: no step starts while the launch's start waits"},
		{name: "the owner's step starts while the launch's start waits", starts: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var acting atomic.Value
			g, held := ownerRig(t, &acting)
			hold := make(chan struct{})
			again := rootSpec(t)
			again.Generation++
			launched := heldLaunch(t, g, g.ctx, hold, again)
			own := staticCredentialToken(claim.RoleArchitect)
			if start := lastStart(t, g, rootToken); start.GitHubCredential == nil || start.GitHubCredential.TokenDigest != shimwire.GitHubTokenDigest(own) {
				t.Fatalf("the owner's start waits for %+v, want the digest of %q, its own App's token: the case's premise", start.GitHubCredential, own)
			}
			wrote := make(chan error, 1)
			if tc.starts {
				acting.Store(claim.RoleImplementer)
				go func() { wrote <- g.r.WriteSlotCredential(g.ctx, rootToken) }()
				select {
				case err := <-wrote:
					t.Fatalf("the step's write of the owner's slot returned (%v) while the launch's start still waits: a notice told now finds %q in the slot",
						err, held())
				case <-time.After(300 * time.Millisecond):
				}
			}
			if got := held(); got != own {
				t.Fatalf("while the launch's start waits the owner's slot holds %q, want %q, the token the start names", got, own)
			}
			releaseStarts(g, hold)
			if err := <-launched; err != nil {
				t.Fatalf("the owner's launch into the kept pod: %v", err)
			}
			want := own
			if tc.starts {
				select {
				case err := <-wrote:
					if err != nil {
						t.Fatalf("the step's write of the owner's slot once the launch ended = %v", err)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("the step's write of the owner's slot did not return once the launch's start was answered")
				}
				want = staticCredentialToken(claim.RoleImplementer)
			}
			if got := held(); got != want {
				t.Fatalf("once the step's write returned the owner's slot holds %q, want %q", got, want)
			}
		})
	}
}

// A step's write of the owner's slot that a launch in flight refused waits for that launch's own
// end, however the launch ends: a start the launcher refuses, and a launch whose context ends
// while its start waits, each release the slot's fence (writeLaunchCredential's release, which
// relaunch defers), and the write is then made, so a pending write never waits for ever. It gives
// the slot the step's App where the slot's launcher that checks is still connected; where the cut
// launch closed that connection, it keeps the architect's own App until a launcher that checks
// connects (effectiveSlotApp).
func TestAStepsWriteTheFenceHeldIsMadeOnceTheLaunchEndsHoweverItEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cut  bool
	}{
		{name: "the launcher refuses the start"},
		{name: "the launch's context ends while its start waits", cut: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var acting atomic.Value
			g, held := ownerRig(t, &acting)
			hold := make(chan struct{})
			released := false
			t.Cleanup(func() {
				if !released {
					releaseStarts(g, hold)
				}
			})
			ctx, cut := context.WithCancel(g.ctx)
			defer cut()
			again := rootSpec(t)
			again.Generation++
			launched := heldLaunch(t, g, ctx, hold, again)
			acting.Store(claim.RoleImplementer)
			wrote := make(chan error, 1)
			go func() { wrote <- g.r.WriteSlotCredential(g.ctx, rootToken) }()
			select {
			case err := <-wrote:
				t.Fatalf("the step's write of the owner's slot returned (%v) while the launch's start still waits", err)
			case <-time.After(300 * time.Millisecond):
			}
			if tc.cut {
				cut()
			} else {
				g.commandsMu.Lock()
				g.failStart = "the launcher refuses this start"
				g.commandsMu.Unlock()
				releaseStarts(g, hold)
				released = true
			}
			select {
			case err := <-launched:
				if err == nil {
					t.Fatal("the owner's launch succeeded, want it refused or cut short: the case's premise")
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the owner's launch did not end")
			}
			select {
			case err := <-wrote:
				if err != nil {
					t.Fatalf("the step's write of the owner's slot once the launch ended = %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the step's write of the owner's slot still waits after the launch ended")
			}
			want := staticCredentialToken(claim.RoleImplementer)
			if tc.cut {
				// The cut launch's stop reached the rig's launcher while it still held the start
				// unanswered, so the stop's write ran out and closed the slot's launcher connection.
				// With no connected launcher that checks the slot's files, the write keeps the
				// architect's own App (effectiveSlotApp). Once a launcher that checks connects, the
				// next write gives the slot the step's App.
				if got, own := held(), staticCredentialToken(claim.RoleArchitect); got != own {
					t.Fatalf("once the step's write returned with no launcher that checks connected the owner's slot holds %q, want %q, the architect's own App",
						got, own)
				}
				connectChecking(t, g, rootToken, true, want)
				if err := g.r.WriteSlotCredential(g.ctx, rootToken); err != nil {
					t.Fatalf("the step's write of the owner's slot once a launcher that checks connected = %v", err)
				}
			}
			if got := held(); got != want {
				t.Fatalf("once the step's write returned the owner's slot holds %q, want %q", got, want)
			}
		})
	}
}

// The owner's slot holds the App of the role the owner's act is done as, and every write of the
// owner's slot judges that on the Secret it writes. The daemon's rule of that act is the record's
// (record.OwnerActOfRun over the issue's stored runs and plan rows, the daemon's ownerActsAs),
// which record's TestTheOwnersSlotActsAsTheStepItDoes and the daemon's
// TestTheDaemonsActsAsIsTheOwnersStep hold on these plans; this package holds no store of runs, so
// the rig's ActsAs answers what that rule answers in each window, which each row derives from its
// plan as the rule does at the retro (record.StepOfPlace, record.OwnerWorksPlace). While the issue
// stands at the reviewer's step of `implementer:owner reviewer`, which the owner does not do, the
// rule answers no act and the owner's slot holds the review App, its own. Through the owner's retro
// of its own implementer step it holds the implement App: the outbox's write puts the implement App
// in the slot's Secret; a refresh tick in the retro leaves it there, and so does a launch of the
// owner into the pod it keeps, whose start frame waits for the implement App's token; once the
// retro ended and the issue stands in merging, the rule answers no act again, and the write-back
// puts the review App back.
//
// The controls: at the retro of `acceptance:owner` alone, which the owner does as itself, and at the
// retro of `implementer reviewer`, which its implementer does, the rule answers no act, and the same
// write, tick and launch leave the owner's slot on the review App.
func TestTheOwnersRetroHoldsTheImplementApp(t *testing.T) {
	t.Parallel()
	implement, review := staticCredentialToken(claim.RoleImplementer), staticCredentialToken(claim.RoleArchitect)
	for _, tc := range []struct {
		name string
		// steps is the plan of the issue's one task, whose retro the window is.
		steps []record.PlanStep
		want  string
	}{
		{name: "the owner's retro of implementer:owner reviewer", steps: []record.PlanStep{
			{Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, AgentKey: "owner"},
			{Task: "a", Position: 2, Role: "reviewer", Type: plan.TypeReview},
		}, want: implement},
		{name: "control: acceptance:owner alone", steps: []record.PlanStep{
			{Task: "a", Position: 1, Role: "acceptance", Type: plan.TypeReview, AgentKey: "owner"},
		}, want: review},
		{name: "control: the retro of a fresh implementer", steps: []record.PlanStep{
			{Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation},
			{Task: "a", Position: 2, Role: "reviewer", Type: plan.TypeReview},
		}, want: review},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var acting atomic.Value
			g := launchedOwner(t, &acting)
			sandbox := SandboxName(rootToken)
			before := g.pod(sandbox).UID
			if got := slotHostsToken(t, g, sandbox, claim.RoleArchitect); got != review {
				t.Fatalf("the owner's slot holds %q at the reviewer's step, want %q", got, review)
			}

			// The rule's act through the retro: the role of the task's implementation step, where
			// the owner does that step, and none otherwise.
			retro := record.TaskPlace{Kind: record.PlaceRetro}
			var does claim.Role
			if step, ok := record.StepOfPlace(tc.steps, retro); ok && record.OwnerWorksPlace(tc.steps, retro) {
				does = claim.Role(step.Role)
			}
			acting.Store(does)
			if err := g.r.WriteSlotCredential(g.ctx, rootToken); err != nil {
				t.Fatalf("WriteSlotCredential of the owner's slot in the window = %v", err)
			}
			if got := slotHostsToken(t, g, sandbox, claim.RoleArchitect); got != tc.want {
				t.Fatalf("the owner's slot holds %q in the window once written, want %q", got, tc.want)
			}
			g.r.refreshGitHubCredentials(g.ctx)
			if got := slotHostsToken(t, g, sandbox, claim.RoleArchitect); got != tc.want {
				t.Fatalf("the owner's slot holds %q after a refresh tick in the window, want %q", got, tc.want)
			}
			again := rootSpec(t)
			again.Generation++
			g.spawn(again)
			if after := g.pod(sandbox).UID; after != before {
				t.Fatalf("the owner's launch in the window replaced the pod (%s, then %s), want it kept", before, after)
			}
			if got := slotHostsToken(t, g, sandbox, claim.RoleArchitect); got != tc.want {
				t.Fatalf("the owner's slot holds %q after its launch in the window, want %q", got, tc.want)
			}
			if start := lastStart(t, g, rootToken); start.GitHubCredential == nil || start.GitHubCredential.TokenDigest != shimwire.GitHubTokenDigest(tc.want) {
				t.Fatalf("the owner's start frame in the window waits for the credential %+v, want the digest of %q", start.GitHubCredential, tc.want)
			}

			acting.Store(claim.Role(""))
			if err := g.r.WriteSlotCredential(g.ctx, rootToken); err != nil {
				t.Fatalf("the write-back of the owner's slot = %v", err)
			}
			if got := slotHostsToken(t, g, sandbox, claim.RoleArchitect); got != review {
				t.Fatalf("the owner's slot holds %q after the write-back in merging, want %q", got, review)
			}
		})
	}
}
