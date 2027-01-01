package actors

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/actorrequests"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"google.golang.org/grpc/codes"
)

// v-launcher-registration: the daemon launches issue A's actor and records its UID. A hello with
// an actor token of that UID, in the project's atespace and for the launcher audience, is admitted
// for issue A's roles. A hello with no token, with a worker-for-actor token, with issue B's actor
// token, with issue A's actor token for the model gateway's audience, that names issue B from
// issue A's actor, or that names a role A's actor was never given, is refused, and the stream gets
// no access. The controls are planted resolvers: one that checks only the token's signature admits
// the hello with issue B's token; one that skips the audience admits the model gateway's token.
func TestALauncherHelloIsAdmittedOnlyWithItsOwnActorsLauncherToken(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := g.r.Spawn(g.ctx, g.spec(otherIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	a, b := g.owner(testIssue), g.owner(otherIssue)
	if a.UID == "" || b.UID == "" || a.UID == b.UID {
		t.Fatalf("the owner records of A and B hold UIDs %q and %q, want two recorded UIDs", a.UID, b.UID)
	}
	audience := g.actors.LauncherAudience()
	token := func(o Owner, aud string) string {
		return g.issuer.mint(t, g.issuer.actorClaims(o.Atespace, o.Name, o.UID, aud))
	}
	worker := g.issuer.actorClaims(a.Atespace, a.Name, a.UID, audience)
	worker["sub"] = "worker-for-actor/" + a.Atespace + "/" + a.Name
	worker["worker-for-actor.ate.dev"] = map[string]string{"atespace": a.Atespace, "actorName": a.Name, "actorUID": a.UID}

	role := func(tok string, at Owner, slot string) shimwire.LauncherHello {
		return shimwire.LauncherHello{Token: tok, Sandbox: at.Name, PodUID: at.UID, Role: slot, LauncherID: "test-" + slot}
	}
	if err := role("", a, "tester").Validate(); err == nil {
		t.Fatal("a launcher hello with no token is valid, want the stream to refuse it as malformed first")
	}
	// opened is every launcher session and link the runtime holds, in a fixed order (Sessions reads a
	// map): a refused hello adds none.
	opened := func() []string {
		var all []string
		for _, s := range g.r.Launchers().Sessions() {
			all = append(all, fmt.Sprintf("session %p", s))
		}
		for _, l := range g.r.links.All() {
			all = append(all, fmt.Sprintf("link %p", l))
		}
		slices.Sort(all)
		return all
	}
	for _, tc := range []struct {
		name  string
		hello shimwire.LauncherHello
		want  string
	}{
		{"no token", role("", a, "tester"), "launcher token is not a valid actor token"},
		{"a worker-for-actor token", role(g.issuer.mint(t, worker), a, "tester"), "launcher token is not a valid actor token"},
		{"issue B's token at issue A's actor", role(token(b, audience), a, "tester"), "launcher hello names another actor"},
		{"issue A's token for the model gateway's audience", role(token(a, config.ModelGatewayAudience), a, "tester"), "launcher token is not a valid actor token"},
		{"a hello that names issue B from issue A's actor", role(token(a, audience), b, "tester"), "launcher hello names another actor"},
		{"the controller's role at issue A's actor", role(token(a, audience), a, string(claim.RoleController)), "launcher role is not one of its actor's roles"},
		{"a role issue A's actor was never given", role(token(a, audience), a, string(claim.RoleRetro)), "launcher role is not one of its actor's roles"},
		{"a token of another atespace", role(g.issuer.mint(t, g.issuer.actorClaims("legion-other", a.Name, a.UID, audience)), a, "tester"), "launcher actor token is not of this project's atespace"},
		{"issue A's token for A's tester", role(token(a, audience), a, "tester"), ""},
		{"issue A's token for A's actor link", shimwire.LauncherHello{Token: token(a, audience), Sandbox: a.Name, PodUID: a.UID, LauncherID: "test-pid1", Actor: true}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := opened()
			handler, ack, refusal := g.resolve(tc.hello)
			switch {
			case tc.want == "" && (refusal != "" || handler == nil):
				t.Fatalf("the hello was refused (%q), want it admitted", refusal)
			case tc.want == "" && (!ack.ActorFrames || !ack.KernelKills || ack.AgentKills || ack.MemoryGuard != nil || ack.VolumeTrim != nil):
				t.Fatalf("the admitted hello's acknowledgement is %+v, want actor frames and kernel kills, and no agent kills, memory guard or volume trim", ack)
			case tc.want != "" && (refusal != tc.want || handler != nil):
				t.Fatalf("the hello got handler %v and refusal %q, want no handler and the refusal %q", handler, refusal, tc.want)
			case tc.want != "" && !slices.Equal(before, opened()):
				t.Fatalf("the refused hello changed the runtime's launcher sessions and links: %v, then %v", before, opened())
			}
		})
	}
}

// A hello with an actor token of an actor this daemon holds no live record of is refused, even
// when the token is for this project's atespace and the launcher audience.
func TestALauncherHelloFromAnActorWithNoOwnerRecordIsRefused(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	atespace := atespaceOf(testProject)
	hello := shimwire.LauncherHello{
		Token:   g.issuer.mint(t, g.issuer.actorClaims(atespace, "legion-208-abcdefgh", "uid-unowned", g.actors.LauncherAudience())),
		Sandbox: "legion-208-abcdefgh", PodUID: "uid-unowned", Role: "tester", LauncherID: "test-tester",
	}
	if handler, _, refusal := g.resolve(hello); handler != nil || refusal != "actor is not one this daemon owns" {
		t.Fatalf("the hello got handler %v and refusal %q, want the refusal for an actor with no owner record", handler, refusal)
	}
}

// Ruling 5: when the owner record is closed between CreateActor and Bind, the spawn deletes the
// actor CreateActor made, by its UID, and fails. The control is a spawn that leaves the actor.
func TestASpawnWhoseRecordClosedBeforeBindDeletesTheActorItCreated(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.owners.mu.Lock()
	g.owners.closeAtBind = true
	g.owners.mu.Unlock()
	_, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1))
	if err == nil || !strings.Contains(err.Error(), "its record was closed while it was created") {
		t.Fatalf("spawn = %v, want the refusal for a record closed before Bind", err)
	}
	actors, err := g.client.ListActors(g.ctx, atespaceOf(testProject))
	if err != nil {
		t.Fatal(err)
	}
	if len(actors) != 0 {
		t.Fatalf("Agent Substrate holds %+v after the spawn, want the created actor deleted", actors)
	}
}

// Probe, Observe and the boot's ReconcileOrphans read no actor state from Agent Substrate (plan
// v348, spec-live 216): they read the owner record and the launcher links. The rig counts each
// GetActor and ListActors on the runtime's own connection; the control is one GetActor that the
// test sends on that connection, which the count must show.
func TestProbeAndObserveReadNoActorState(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	loc, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1))
	if err != nil {
		t.Fatal(err)
	}
	before := g.reads.Load()
	observed, err := g.r.Observe(g.ctx)
	if err != nil {
		t.Fatal(err)
	}
	alive := 0
	for deadline := time.After(time.Second); alive < 5; {
		select {
		case obs := <-observed:
			if obs.Kind == runtime.Alive && obs.Locator.Incarnation == loc.Incarnation {
				alive++
			}
		case <-deadline:
			t.Fatalf("Observe reported the tester alive %d times in 1s, want 5 at its 50ms interval", alive)
		}
	}
	for range 20 {
		if obs, err := g.r.Probe(g.ctx, loc); err != nil || obs.Kind != runtime.Alive {
			t.Fatalf("probe = %+v, %v, want alive", obs, err)
		}
	}
	if err := g.r.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: loc.Claim, Locator: &loc}}, 0); err != nil {
		t.Fatal(err)
	}
	if reads := g.reads.Load() - before; reads != 0 {
		t.Fatalf("Probe, Observe and the boot's ReconcileOrphans read actor state %d times, want none", reads)
	}
	owner := g.owner(testIssue)
	if _, err := substrate.NewReader(g.runtimeConn).GetActor(g.ctx, substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}); err != nil {
		t.Fatal(err)
	}
	if reads := g.reads.Load() - before; reads != 1 {
		t.Fatalf("control: one GetActor on the runtime's connection counted %d reads, want one", reads)
	}
}

// The operator's variables, the actors block's env, reach each role's start in its actor:
// PI_CONFIG_FILES names the operator's overlays and then the role's own (role_config_files), and
// every start tells the role its issue, its role and its tree.
//
// Control: a spawn that drops Options.Start.Operator from the start tells the role neither the
// operator's variable nor its overlays.
func TestTheOperatorsVariablesReachEachRolesStartInItsActor(t *testing.T) {
	t.Parallel()
	g := newRig(t, func(o *Options) {
		o.Start.Operator = []string{"LEGION_MODEL_ROUTE=gateway", "PI_CONFIG_FILES=/etc/legion/operator.json"}
		o.Start.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {"/etc/legion/tester.json"}}
	})
	spec := g.spec(testIssue, claim.RoleTester, 1)
	if _, err := g.r.Spawn(g.ctx, spec); err != nil {
		t.Fatal(err)
	}
	start := testwait.Until(t, "the launcher start of "+string(spec.Claim), func() (shimwire.LauncherStart, bool) {
		return g.launcherStart(spec.Claim, spec.Generation)
	})
	if got := shimwire.EnvValue(start.Env, "LEGION_MODEL_ROUTE"); got != "gateway" {
		t.Errorf("LEGION_MODEL_ROUTE=%q, want the operator's gateway", got)
	}
	if got := shimwire.EnvValue(start.Env, "PI_CONFIG_FILES"); !strings.HasSuffix(got, ":/etc/legion/operator.json:/etc/legion/tester.json") {
		t.Errorf("PI_CONFIG_FILES=%q, want the operator's overlay and then the tester's own last", got)
	}
	for name, want := range map[string]string{"LEGION_ISSUE": testIssue, "LEGION_ROLE": string(claim.RoleTester), "LEGION_TREE": testTree} {
		if got := shimwire.EnvValue(start.Env, name); got != want {
			t.Errorf("%s=%q, want %q", name, got, want)
		}
	}
}

// Each adoption of an actor names the cipher token route of the actors block, from which the
// actor's launcher keeps the actor token for Cipher's audience where each role's login reads a
// pod's projected token.
func TestAnActorsAdoptionNamesTheCipherTokenRoute(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	adoptions := testwait.Until(t, "the adoption of "+owner.Name, func() ([]shimwire.LauncherAdopt, bool) {
		g.mu.Lock()
		defer g.mu.Unlock()
		return slices.Clone(g.adoptions[owner.UID]), len(g.adoptions[owner.UID]) > 0
	})
	for _, adoption := range adoptions {
		if adoption.CipherTokenURL != "https://cipher-token.legion.example" {
			t.Errorf("the adoption %s names the cipher token route %q, want the block's https://cipher-token.legion.example", adoption.ID, adoption.CipherTokenURL)
		}
	}
}

// LaunchSession answers the session a start gave its agent, the one the launcher's start frame
// names: a fresh Claude Code start's new session ID, which the frame puts in the agent's
// environment, and an Oh My Pi resume's session, which the frame's argv resumes. The later
// generation's start replaces the earlier one, so the earlier locator has no session; an Oh My Pi
// fresh start names none. The control is a runtime that answers a session other than the frame's,
// or the earlier generation's for the later locator, and the test fails there.
func TestLaunchSessionAnswersTheSessionTheStartFrameGaveTheAgent(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	fresh := g.spec(testIssue, claim.RoleTester, 1)
	fresh.Backend = runtime.BackendClaude
	first, err := g.r.Spawn(g.ctx, fresh)
	if err != nil {
		t.Fatal(err)
	}
	start := testwait.Until(t, "the launcher start of "+string(fresh.Claim)+" generation 1", func() (shimwire.LauncherStart, bool) {
		return g.launcherStart(fresh.Claim, 1)
	})
	chosen := shimwire.EnvValue(start.Env, claudelaunch.SessionVariable)
	if !claudelaunch.IsSessionID(chosen) {
		t.Fatalf("the fresh Claude Code start names the session %q in %s, want a new session ID", chosen, claudelaunch.SessionVariable)
	}
	if got, ok := g.r.LaunchSession(first); !ok || got != chosen {
		t.Fatalf("LaunchSession of the fresh Claude Code start = %q, %t; want %s, the session its start frame names", got, ok, chosen)
	}

	resumed := g.spec(testIssue, claim.RoleTester, 2)
	resumed.ResumeSession = "5f0c5a34-2b56-4d0e-9a53-6a1f0c1f7a10"
	second, err := g.r.Resume(g.ctx, &first, resumed)
	if err != nil {
		t.Fatal(err)
	}
	start = testwait.Until(t, "the launcher start of "+string(resumed.Claim)+" generation 2", func() (shimwire.LauncherStart, bool) {
		return g.launcherStart(resumed.Claim, 2)
	})
	if !slices.Contains(start.Argv, "--resume="+resumed.ResumeSession) {
		t.Fatalf("the Oh My Pi resume starts %q, want it to resume %s", start.Argv, resumed.ResumeSession)
	}
	if got, ok := g.r.LaunchSession(second); !ok || got != resumed.ResumeSession {
		t.Fatalf("LaunchSession of the Oh My Pi resume = %q, %t; want %s, the session its start frame resumes", got, ok, resumed.ResumeSession)
	}
	if got, ok := g.r.LaunchSession(first); ok {
		t.Fatalf("LaunchSession of generation 1 after generation 2 started = %q; want none: generation 2 replaced it", got)
	}

	unnamed := g.spec(testIssue, claim.RoleReviewer, 1)
	third, err := g.r.Spawn(g.ctx, unnamed)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := g.r.LaunchSession(third); ok {
		t.Fatalf("LaunchSession of an Oh My Pi fresh start = %q; want none: its start names no session", got)
	}
}

// The owner reads no actor's state from Agent Substrate over an actor's life: a spawn whose create
// lost its response, a suspend and a resume that Agent Substrate first answers ABORTED, a delete,
// and the boot's ReconcileOrphans (spec-live 216, plan v348). A create whose response was lost is
// sent again with its request ID, and binds the one actor that the first create made; an ABORTED
// call is sent again. Control: one GetActor that the test sends on the runtime's connection is
// counted.
func TestTheOwnerReadsNoActorOverItsLife(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.ate.LoseReplyAfterCommit("CreateActor")
	loc, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1))
	if err != nil {
		t.Fatalf("a spawn whose create lost its response = %v, want the same create sent again and the actor bound", err)
	}
	owner := g.owner(testIssue)
	listed, err := g.client.ListActors(g.ctx, owner.Atespace)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].UID != owner.UID {
		t.Fatalf("Agent Substrate holds %+v after the spawn, want the one actor of the record, uid %s", listed, owner.UID)
	}
	g.rolesConnected(owner.UID)
	g.stopRole(loc)

	g.ate.FailNext("SuspendActor", codes.Aborted)
	if _, err := g.r.Serve(g.ctx, actorrequests.OpSuspend, owner.Atespace, owner.UID, nil); err != nil {
		t.Fatalf("a suspend that Agent Substrate first answers ABORTED = %v, want it sent again and the actor suspended", err)
	}
	if actor, held := g.actorState(owner); !held || actor.State != substrate.StateSuspended {
		t.Fatalf("Agent Substrate's actor after the suspend = %+v (held %t), want it SUSPENDED", actor, held)
	}
	g.ate.FailNext("ResumeActor", codes.Aborted)
	loc, err = g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 2))
	if err != nil {
		t.Fatalf("a spawn whose resume Agent Substrate first answers ABORTED = %v, want it sent again and the tester started", err)
	}
	g.rolesConnected(owner.UID)
	g.stopRole(loc)
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err != nil {
		t.Fatalf("DeleteRescuedIssueActor = %v, want the actor deleted", err)
	}
	if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
		t.Fatal(err)
	}
	if reads := g.reads.Load(); reads != 0 {
		t.Fatalf("the owner read actor state %d times over the actor's life, want none", reads)
	}
	if _, err := substrate.NewReader(g.runtimeConn).ListActors(g.ctx, owner.Atespace); err != nil {
		t.Fatal(err)
	}
	if reads := g.reads.Load(); reads != 1 {
		t.Fatalf("control: one ListActors on the runtime's connection counted %d reads, want one", reads)
	}
}
