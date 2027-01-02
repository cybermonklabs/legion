package actors

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/actorrequests"
	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/stream/transport"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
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
		return shimwire.LauncherHello{Token: tok, Sandbox: at.Name, PodUID: at.UID, Role: slot, LauncherID: "test-" + slot, ActivationUID: at.Activation}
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

// An issue actor's adoption carries the project's GitHub token for the spawn's repository in the
// store-token file that its launcher names to the workspace provision (launcher.ProvisionTokenFile),
// as a pod's provisioning Secret carries it. A token source that fails, and a runtime built with
// none, refuse the spawn and send no adoption. The control is a runtime whose adoption carries no
// token: the test fails at the first adoption.
func TestAnIssueActorsAdoptionCarriesTheProvisioningToken(t *testing.T) {
	t.Parallel()
	adoptions := func(g *rig) []shimwire.LauncherAdopt {
		g.mu.Lock()
		defer g.mu.Unlock()
		var all []shimwire.LauncherAdopt
		for _, frames := range g.adoptions {
			all = append(all, frames...)
		}
		return all
	}
	g := newRig(t)
	spec := g.spec(testIssue, claim.RoleTester, 1)
	if _, err := g.r.Spawn(g.ctx, spec); err != nil {
		t.Fatal(err)
	}
	sent := testwait.Until(t, "the adoption of "+g.owner(testIssue).Name, func() ([]shimwire.LauncherAdopt, bool) {
		all := adoptions(g)
		return all, len(all) > 0
	})
	want := map[string]string{launcher.ProvisionTokenFile: "ghs-provision-" + spec.Repository.String()}
	for _, adoption := range sent {
		if !maps.Equal(adoption.Provision, want) {
			t.Errorf("the adoption %s carries the provision files %v, want %v", adoption.ID, adoption.Provision, want)
		}
	}
	if got := g.tokens.repositories(); len(got) == 0 || slices.ContainsFunc(got, func(repo string) bool { return repo != spec.Repository.String() }) {
		t.Errorf("the token source was asked for %q, want %s alone", got, spec.Repository)
	}

	failing := newRig(t)
	failing.tokens.fail(errors.New("the GitHub App answered 503"))
	_, err := failing.r.Spawn(failing.ctx, failing.spec(testIssue, claim.RoleTester, 1))
	if err == nil || !strings.Contains(err.Error(), "mint the provisioning token for "+spec.Repository.String()) || !strings.Contains(err.Error(), "503") {
		t.Errorf("a spawn whose token source fails = %v, want a refusal naming the repository and the failure", err)
	}
	if sent := adoptions(failing); len(sent) != 0 {
		t.Errorf("a spawn whose token source fails sent the adoptions %+v, want none", sent)
	}

	none := newRig(t, func(o *Options) { o.Tokens = nil })
	_, err = none.r.Spawn(none.ctx, none.spec(testIssue, claim.RoleTester, 1))
	if err == nil || !strings.Contains(err.Error(), "has no GitHub token") {
		t.Errorf("a spawn in a runtime with no token source = %v, want a refusal naming the missing token", err)
	}
	if sent := adoptions(none); len(sent) != 0 {
		t.Errorf("a spawn in a runtime with no token source sent the adoptions %+v, want none", sent)
	}
}

func allAdoptions(g *rig) []shimwire.LauncherAdopt {
	g.mu.Lock()
	defer g.mu.Unlock()
	var all []shimwire.LauncherAdopt
	for _, frames := range g.adoptions {
		all = append(all, frames...)
	}
	return all
}

func setsVariable(env []string, name string) bool {
	return slices.ContainsFunc(env, func(entry string) bool { return strings.HasPrefix(entry, name+"=") })
}

// Row 12's git origin and task branches: an issue actor's workspace provision is told what a pod's
// workspace-init is told (sandbox initEnvironment). The spawn's roles are told the git origin's base
// URL and carry its CA bundle among their launch secrets; the provision gets both, and the clone's
// origin then names them, so the implementer pushes to the origin the daemon is configured with. It
// gets the branches of the issue's running tasks, whose working copies a fresh disk restores. A spawn
// on GitHub's origin tells it neither, a bundle with no base URL is not carried (GitOriginFrom
// refuses one), and a failed read of the branches refuses the spawn and sends no adoption. The
// control is a runtime that tells the provision none of them: the test fails at each of the three.
func TestAnIssueActorsProvisionIsToldTheGitOriginAndTheRunningTaskBranches(t *testing.T) {
	t.Parallel()
	const base, ca = "https://git.legion.example", "origin-ca-pem"
	branches := []string{"legion/" + testIssue + ".docs.2", "legion/" + testIssue + ".sdk"}
	g := newRig(t, func(o *Options) {
		o.TaskBranches = func(_ context.Context, issue string) ([]string, error) {
			if issue != testIssue {
				return nil, fmt.Errorf("the branches of %s were read, want %s's", issue, testIssue)
			}
			return branches, nil
		}
	})
	spec := g.spec(testIssue, claim.RoleTester, 1)
	spec.Env, spec.Secrets = maps.Clone(spec.Env), maps.Clone(spec.Secrets)
	if spec.Env == nil {
		spec.Env = map[string]string{}
	}
	if spec.Secrets == nil {
		spec.Secrets = map[string]string{}
	}
	spec.Env[workspace.GitBaseURLVariable], spec.Secrets[workspace.GitOriginCASecret] = base, ca
	if _, err := g.r.Spawn(g.ctx, spec); err != nil {
		t.Fatal(err)
	}
	sent := testwait.Until(t, "the adoption of "+g.owner(testIssue).Name, func() ([]shimwire.LauncherAdopt, bool) {
		all := allAdoptions(g)
		return all, len(all) > 0
	})
	for _, adoption := range sent {
		if got := shimwire.EnvValue(adoption.InitEnv, workspace.GitBaseURLVariable); got != base {
			t.Errorf("the adoption %s tells the provision %s=%q, want the roles' %s", adoption.ID, workspace.GitBaseURLVariable, got, base)
		}
		if got := adoption.Provision[workspace.GitOriginCASecret]; got != ca {
			t.Errorf("the adoption %s carries the provision file %s = %q, want the roles' launch secret %q", adoption.ID, workspace.GitOriginCASecret, got, ca)
		}
		if got, want := shimwire.EnvValue(adoption.InitEnv, workspace.TaskBranchesEnv), strings.Join(branches, "\n"); got != want {
			t.Errorf("the adoption %s tells the provision %s=%q, want the running tasks' %q", adoption.ID, workspace.TaskBranchesEnv, got, want)
		}
	}

	plain := newRig(t)
	github := plain.spec(testIssue, claim.RoleTester, 1)
	github.Secrets = maps.Clone(github.Secrets)
	if github.Secrets == nil {
		github.Secrets = map[string]string{}
	}
	github.Secrets[workspace.GitOriginCASecret] = ca
	if _, err := plain.r.Spawn(plain.ctx, github); err != nil {
		t.Fatal(err)
	}
	for _, adoption := range testwait.Until(t, "the adoption of "+plain.owner(testIssue).Name, func() ([]shimwire.LauncherAdopt, bool) {
		all := allAdoptions(plain)
		return all, len(all) > 0
	}) {
		_, carried := adoption.Provision[workspace.GitOriginCASecret]
		if setsVariable(adoption.InitEnv, workspace.GitBaseURLVariable) || setsVariable(adoption.InitEnv, workspace.TaskBranchesEnv) || carried {
			t.Errorf("the adoption %s on GitHub's origin tells the provision %q and carries the CA bundle %t, want no base URL, no task branches and no bundle",
				adoption.ID, adoption.InitEnv, carried)
		}
	}

	failing := newRig(t, func(o *Options) {
		o.TaskBranches = func(context.Context, string) ([]string, error) { return nil, errors.New("the store is down") }
	})
	_, err := failing.r.Spawn(failing.ctx, failing.spec(testIssue, claim.RoleTester, 1))
	if err == nil || !strings.Contains(err.Error(), "read the branches of the running tasks of "+testIssue) || !strings.Contains(err.Error(), "the store is down") {
		t.Errorf("a spawn whose read of the running task branches fails = %v, want a refusal naming the issue and the failure", err)
	}
	if sent := allAdoptions(failing); len(sent) != 0 {
		t.Errorf("a spawn whose read of the running task branches fails sent the adoptions %+v, want none", sent)
	}
}

// FindTaskProcess finds the locator the spawn of the generation recorded: an outside task's keeps
// its OutsideTask mark. The daemon adopts the found locator into the claim when it releases an
// outside launch that saved no locator (task_launch.go), and outsideTaskLease then compares the
// claim's locator with the one the runtime's credential refresh names (github.go outsideBundle).
// A task of the issue's own is found with no mark. The control is a search that builds the locator
// afresh: the outside task is found with no mark, and the test fails.
func TestAFoundTaskProcessInAnActorKeepsItsOutsideTaskMark(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	own := g.spec(testIssue, claim.RoleTester, 1)
	outside := g.spec(testIssue, claim.RoleReviewer, 1)
	outside.TaskScope = true
	for _, tc := range []struct {
		name string
		spec runtime.SpawnSpec
	}{{"the issue's own task", own}, {"an outside task", outside}} {
		spawned, err := g.r.Spawn(g.ctx, tc.spec)
		if err != nil {
			t.Fatalf("the start of %s: %v", tc.name, err)
		}
		found := testwait.Until(t, "the launcher's report of "+tc.name, func() (runtime.Locator, bool) {
			loc, ok, err := g.r.FindTaskProcess(g.ctx, tc.spec.Claim, tc.spec.Generation)
			return loc, err == nil && ok
		})
		if found.OutsideTask != tc.spec.TaskScope || found.Incarnation != spawned.Incarnation || found.Actor == nil || *found.Actor != *spawned.Actor {
			t.Errorf("%s was found as %+v (actor %+v), want the locator its spawn returned, %+v (actor %+v)", tc.name, found, found.Actor, spawned, spawned.Actor)
		}
	}
}

// The actor runtime reads no pod drift and replaces no pod: each call refuses with
// runtime.ErrNoPodReplacement, naming the claim, and ReplacePod never calls its due check, since an
// actor moves to a new template only at its next suspend. The control is a runtime that answers no
// drift and a replacement done, as the runtime did before: the test fails at the first call.
func TestTheActorRuntimeRefusesToReadPodDriftOrReplaceAPod(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	spec := g.spec(testIssue, claim.RoleTester, 1)
	loc, err := g.r.Spawn(g.ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	known := runtime.Known{Claim: spec.Claim, Locator: &loc}
	drift, err := g.r.PodDrift(g.ctx, known)
	if !errors.Is(err, runtime.ErrNoPodReplacement) || !strings.Contains(err.Error(), string(spec.Claim)) || drift != nil {
		t.Errorf("PodDrift = %v, %v; want no reasons and runtime.ErrNoPodReplacement naming %s", drift, err, spec.Claim)
	}
	called := false
	err = g.r.ReplacePod(g.ctx, known, func(context.Context) error { called = true; return nil })
	if !errors.Is(err, runtime.ErrNoPodReplacement) || !strings.Contains(err.Error(), string(spec.Claim)) || called {
		t.Errorf("ReplacePod = %v with its due check called %t; want runtime.ErrNoPodReplacement naming %s and no call", err, called, spec.Claim)
	}
}

// A task's start in an issue's actor keeps the actor the daemon selected. The runtime places a task
// in the issue's live actor and reports each slot that actor's launcher neither serves nor can add,
// and each role none of its slots names: a slot whose role names a GitHub App is added live. A
// start that names that actor runs the daemon's preparation hook with its locator before the start
// frame goes out. A start that names another actor is refused with runtime.ErrTaskPodHeld, a hook
// that refuses stops the start with runtime.ErrTaskPreparation, and neither sends a start. The
// controls are a runtime that places every slot and skips the hook, which fails at the lacking
// slot, and one that places only the issue's roles, which fails at the slots it can add.
func TestATaskStartInAnActorKeepsItsSelectedActorAndCustody(t *testing.T) {
	t.Parallel()
	g := newRig(t, func(o *Options) {
		o.IssueRoles = []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleTester}
	})
	if uid, _, err := g.r.TaskPodPlacement(g.ctx, testIssue, claim.Agent(claim.RoleTester), claim.RoleTester); uid != "" || err != nil {
		t.Fatalf("the placement before the issue has an actor = %q, %v; want none", uid, err)
	}
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleArchitect, 1)); err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	for _, tc := range []struct {
		slot claim.Agent
		role claim.Role
		want runtime.PodLack
	}{
		{claim.Agent(claim.RoleTester), claim.RoleTester, runtime.PodLack{}},
		{"implementer-2", claim.RoleImplementer, runtime.PodLack{}},
		{claim.Agent(claim.RoleReviewer), claim.RoleReviewer, runtime.PodLack{}},
		{"stranger-1", "stranger", runtime.PodLack{Slot: true, Role: true}},
	} {
		uid, lack, err := g.r.TaskPodPlacement(g.ctx, testIssue, tc.slot, tc.role)
		if err != nil || uid != owner.UID || lack != tc.want {
			t.Errorf("the placement of slot %s, role %s = %q, %+v, %v; want the actor %s lacking %+v", tc.slot, tc.role, uid, lack, err, owner.UID, tc.want)
		}
	}

	task := g.spec(testIssue, claim.RoleTester, 1)
	task.TaskPodUID = owner.UID
	var prepared []runtime.Locator
	task.PrepareTaskPodStart = func(_ context.Context, loc runtime.Locator) error {
		if _, started := g.launcherStart(task.Claim, task.Generation); started {
			t.Error("the start frame went out before the preparation hook ran")
		}
		prepared = append(prepared, loc)
		return nil
	}
	if _, err := g.r.Spawn(g.ctx, task); err != nil {
		t.Fatalf("a task start that names the issue's actor = %v, want it started", err)
	}
	if len(prepared) != 1 || prepared[0].Claim != task.Claim || prepared[0].Actor == nil || prepared[0].Actor.UID != owner.UID {
		t.Fatalf("the preparation hook ran with %+v, want once with the task's locator in actor %s", prepared, owner.UID)
	}
	testwait.Until(t, "the task's start frame", func() (shimwire.LauncherStart, bool) { return g.launcherStart(task.Claim, task.Generation) })

	other := g.spec(testIssue, claim.RoleImplementer, 1)
	other.TaskPodUID = "uid-of-another-actor"
	called := false
	other.PrepareTaskPodStart = func(context.Context, runtime.Locator) error { called = true; return nil }
	if _, err := g.r.Spawn(g.ctx, other); !errors.Is(err, runtime.ErrTaskPodHeld) || called {
		t.Errorf("a task start that names another actor = %v with the hook called %t; want runtime.ErrTaskPodHeld and no hook", err, called)
	}
	if _, started := g.launcherStart(other.Claim, other.Generation); started {
		t.Error("a task start that names another actor sent a start frame")
	}

	refused := g.spec(testIssue, claim.RoleImplementer, 2)
	refused.TaskPodUID = owner.UID
	refused.PrepareTaskPodStart = func(context.Context, runtime.Locator) error { return errors.New("the task's custody changed") }
	if _, err := g.r.Spawn(g.ctx, refused); !errors.Is(err, runtime.ErrTaskPreparation) || !strings.Contains(err.Error(), "custody changed") {
		t.Errorf("a task start whose hook refuses = %v, want runtime.ErrTaskPreparation naming the refusal", err)
	}
	if _, started := g.launcherStart(refused.Claim, refused.Generation); started {
		t.Error("a task start whose hook refused sent a start frame")
	}
}

// LaunchSession answers the session a start gave its agent, the one the launcher's start frame
// names: a fresh Claude Code start's new session ID, which the frame puts in the agent's
// environment, and an Oh My Pi resume's session, which the frame's argv resumes. The later
// generation's start replaces the earlier one, so the earlier locator has no session; an Oh My Pi
// fresh start in an actor whose roles do not enroll with the secrets broker names none. The control
// is a runtime that answers a session other than the frame's, or the earlier generation's for the
// later locator, and the test fails there.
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
		t.Fatalf("LaunchSession of an unenrolled Oh My Pi fresh start = %q; want none: its start names no session", got)
	}
}

// An Oh My Pi fresh start in an actor whose roles enroll with the secrets broker gets a new session
// ID, as a Sandbox pod's role that trades at Cipher does: its argv names the ID with --session-id,
// and LaunchSession answers it, so the daemon registers the actor's session at Cipher by that name.
// Control: a start with no session ID, which the daemon cannot register.
func TestAnEnrolledOhMyPiFreshStartNamesItsSession(t *testing.T) {
	t.Parallel()
	g := newRig(t, func(o *Options) {
		o.Start.AgentSecretsURL, o.Start.AgentSecretsKeyDir = "https://cipher.legion.example:8443", "/var/run/legion/agent-secrets"
	})
	spec := g.spec(testIssue, claim.RoleReviewer, 1)
	loc, err := g.r.Spawn(g.ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	start := testwait.Until(t, "the launcher start of "+string(spec.Claim)+" generation 1", func() (shimwire.LauncherStart, bool) {
		return g.launcherStart(spec.Claim, 1)
	})
	at := slices.Index(start.Argv, "--session-id")
	if at < 0 || at+1 >= len(start.Argv) || start.Argv[at+1] == "" {
		t.Fatalf("the enrolled Oh My Pi fresh start runs %q, want a --session-id with a new session ID", start.Argv)
	}
	named := start.Argv[at+1]
	if got, ok := g.r.LaunchSession(loc); !ok || got != named {
		t.Fatalf("LaunchSession of the enrolled Oh My Pi fresh start = %q, %t; want %q, the session its argv names", got, ok, named)
	}
}

type fakeLeakCheck struct {
	served leakguard.Served
	mu     sync.Mutex
	tags   []string
}

func (f *fakeLeakCheck) Get(_ context.Context, tag string) (leakguard.Served, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tags = append(f.tags, tag)
	return f.served, nil
}

// A role launcher in an actor whose hello names a leak check tag is sent the shared public leak check
// the daemon read at that tag, each slice, before its start, as a pod's launcher is; the role is told
// the configured checker, which the served check's manifest digest must match. A served check of
// another digest is refused with runtime.LeakCheckRefusal, and the role does not start. Control: a
// runtime that serves no check starts the role with no slice sent.
func TestAnActorsRoleLauncherIsServedTheLeakCheckBeforeItsStart(t *testing.T) {
	t.Parallel()
	const tag, digest = "leak-check-v70", "c0ffee0000000000000000000000000000000000000000000000000000000000"
	parts := []shimwire.LauncherLeakCheck{
		{ID: "lc-1", Index: 0, Count: 2, Tag: tag, SHA256: digest, Payload: []byte("first")},
		{ID: "lc-1", Index: 1, Count: 2, Tag: tag, SHA256: digest, Payload: []byte("second")},
	}
	served := func(manifest string) *fakeLeakCheck {
		return &fakeLeakCheck{served: leakguard.Served{Tag: tag, Body: []byte("firstsecond"), ManifestSHA256: manifest, Frames: parts}}
	}
	rigWith := func(check *fakeLeakCheck) *rig {
		g := newRig(t, func(o *Options) {
			o.Start.LeakCheck = leakguard.Setting{Repository: ghrepo.MustParse("sjawhar/leak-check"), ManifestSHA256: "m1"}
			o.LeakCheck = check
		})
		g.mu.Lock()
		g.leakCheckTag = tag
		g.mu.Unlock()
		return g
	}
	sent := func(g *rig, token claim.Token) (checks []shimwire.LauncherLeakCheck, startedAfter bool) {
		g.mu.Lock()
		defer g.mu.Unlock()
		for _, frame := range g.commands[token] {
			switch frame := frame.(type) {
			case shimwire.LauncherLeakCheck:
				checks = append(checks, frame)
			case shimwire.LauncherStart:
				startedAfter = len(checks) == len(parts)
			}
		}
		return checks, startedAfter
	}

	check := served("m1")
	g := rigWith(check)
	spec := g.spec(testIssue, claim.RoleTester, 1)
	if _, err := g.r.Spawn(g.ctx, spec); err != nil {
		t.Fatalf("a start whose launcher names the leak check tag %s: %v", tag, err)
	}
	checks, startedAfter := sent(g, spec.Claim)
	if len(checks) != len(parts) || !startedAfter {
		t.Fatalf("the role launcher was sent %d leak check slices, the start after them %t; want every slice of %s, then the start", len(checks), startedAfter, tag)
	}
	check.mu.Lock()
	read := slices.Clone(check.tags)
	check.mu.Unlock()
	if len(read) != 1 || read[0] != tag {
		t.Fatalf("the daemon read the leak check at %v, want once at the launcher's tag %s", read, tag)
	}

	other := rigWith(served("m2"))
	refused := other.spec(testIssue, claim.RoleTester, 1)
	_, err := other.r.Spawn(other.ctx, refused)
	if refusal := (runtime.LeakCheckRefusal{}); !errors.As(err, &refusal) || !strings.Contains(refusal.Cause, "m2") {
		t.Fatalf("a start whose served check has the manifest digest m2, not the role's m1 = %v; want runtime.LeakCheckRefusal naming m2", err)
	}
	if _, started := other.launcherStart(refused.Claim, 1); started {
		t.Fatal("the role started although its launcher was refused the leak check")
	}
}

type fakeGitHub struct {
	mu      sync.Mutex
	round   int
	outside *appauth.OutsideTaskLease
}

func (f *fakeGitHub) bundle(name string, dirs ...string) ghconfig.Bundle {
	f.mu.Lock()
	defer f.mu.Unlock()
	token := fmt.Sprintf("ghs_%s_%d", name, f.round)
	bundle := ghconfig.Bundle{Default: "sjawhar", Dirs: map[string]ghconfig.Rendered{}}
	for _, dir := range append([]string{"sjawhar"}, dirs...) {
		bundle.Dirs[dir] = ghconfig.Render(token, "legion-"+name, time.Time{})
	}
	return bundle
}

func (f *fakeGitHub) Role(_ context.Context, _ string, role claim.Role, _ ghrepo.Repository) (ghconfig.Bundle, error) {
	return f.bundle(string(role), "cybermonklabs"), nil
}

func (f *fakeGitHub) Controller(context.Context, string) (ghconfig.Bundle, error) {
	return f.bundle(string(claim.RoleController)), nil
}

func (f *fakeGitHub) Repository(_ context.Context, role runtime.TaskGitHubRole, _ ghrepo.Repository) (ghconfig.Bundle, error) {
	return f.bundle("repo_" + role.App), nil
}

func (f *fakeGitHub) OutsideTask(_ context.Context, loc runtime.Locator) (*appauth.OutsideTaskLease, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.outside == nil || !loc.OutsideTask {
		return nil, nil
	}
	lease := *f.outside
	return &lease, nil
}

func (f *fakeGitHub) OutsideTaskBundle(_ context.Context, lease appauth.OutsideTaskLease) (ghconfig.Bundle, error) {
	return f.bundle("outside_" + string(lease.Role)), nil
}

// The review's M6 GitHub credentials, ported from the Agent Sandbox runtime: before a role starts,
// its launcher writes the gh files minted from the role's App, the start names that owner's gh
// directory and waits for its hosts file to hold that token, and the actor's next adoption carries
// the files each slot last got. The control writes no gh files before the start and adopts none.
func TestAnActorsRoleIsGivenItsRolesGitHubFilesBeforeItsStart(t *testing.T) {
	t.Parallel()
	gh := &fakeGitHub{}
	g := newRig(t, func(o *Options) { o.GitHub = gh })
	spec := g.spec(testIssue, claim.RoleTester, 1)
	if _, err := g.r.Spawn(g.ctx, spec); err != nil {
		t.Fatalf("a start with the role's App credentials: %v", err)
	}
	hostsFile, hosts := "sjawhar/"+ghconfig.HostsFile, ghconfig.Hosts("ghs_tester_0")
	refreshes, startedAfter := g.gitHubSent(spec.Claim)
	if len(refreshes) != 1 || refreshes[0].GH[hostsFile] != hosts || !startedAfter {
		t.Errorf("the role launcher was sent %d gh file writes (%v), the start after them %t; want the tester App's %s, then the start",
			len(refreshes), refreshes, startedAfter, hostsFile)
	}
	start, ok := g.launcherStart(spec.Claim, 1)
	if !ok {
		t.Fatal("the role was sent no start")
	}
	if dir := "GH_CONFIG_DIR=" + launcher.FixedRoot + "/" + launcher.RoleGHDir + "/sjawhar"; !slices.Contains(start.Env, dir) {
		t.Errorf("the start's environment %v holds no %s", start.Env, dir)
	}
	if wait := start.GitHubCredential; wait == nil || wait.HostsFile != hostsFile ||
		wait.TokenDigest != shimwire.GitHubTokenDigest("ghs_tester_0") || wait.WaitMs <= 0 {
		t.Errorf("the start waits for %+v, want %s to hold the tester App's token within the start's bound", wait, hostsFile)
	}

	other := g.spec(testIssue, claim.RoleImplementer, 1)
	if _, err := g.r.Spawn(g.ctx, other); err != nil {
		t.Fatalf("a second role's start on the same actor: %v", err)
	}
	uid := g.owner(testIssue).UID
	g.mu.Lock()
	adoptions := slices.Clone(g.adoptions[uid])
	g.mu.Unlock()
	if len(adoptions) == 0 {
		t.Fatal("the actor was sent no adoption")
	}
	last := adoptions[len(adoptions)-1]
	if got := last.Roles[string(claim.RoleTester)].GH[hostsFile]; got != hosts {
		t.Errorf("the adoption after the tester's start gives its slot %s = %q, want the tester App's hosts file", hostsFile, got)
	}
	if got := last.Roles[string(claim.RoleReviewer)].GH; len(got) != 0 {
		t.Errorf("the adoption gives the reviewer slot, which never started, gh files %v", got)
	}
}

// The review's M6 GitHub credential refresh, ported from the Agent Sandbox runtime: a role that
// runs a child is sent fresh gh files minted from its App, at the owner its start named. The
// control sends a running role no refresh.
func TestAnActorsRunningRoleIsSentFreshGitHubFiles(t *testing.T) {
	t.Parallel()
	gh := &fakeGitHub{}
	g := newRig(t, func(o *Options) { o.GitHub = gh })
	spec := g.spec(testIssue, claim.RoleTester, 1)
	if _, err := g.r.Spawn(g.ctx, spec); err != nil {
		t.Fatalf("a start with the role's App credentials: %v", err)
	}
	gh.mu.Lock()
	gh.round = 1
	gh.mu.Unlock()
	hostsFile, fresh := "sjawhar/"+ghconfig.HostsFile, ghconfig.Hosts("ghs_tester_1")
	deadline := time.Now().Add(10 * time.Second)
	for {
		g.r.refreshGitHub(g.ctx)
		refreshes, _ := g.gitHubSent(spec.Claim)
		if n := len(refreshes); n >= 2 && refreshes[n-1].GH[hostsFile] == fresh {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the running role was sent %d gh file writes in 10s, want a refresh whose %s holds the tester App's fresh token", len(refreshes), hostsFile)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func awaitGitHubRefresh(t *testing.T, g *rig, token claim.Token, done func(map[string]string) bool) map[string]string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		g.r.refreshGitHub(g.ctx)
		refreshes, _ := g.gitHubSent(token)
		var last map[string]string
		if n := len(refreshes); n != 0 {
			last = refreshes[n-1].GH
		}
		if last != nil && done(last) {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s was sent %d gh file writes in 10s, the last %v; none is the refresh the test waits for", token, len(refreshes), last)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The review's M6 GitHub credentials for a task in an actor, ported from the Agent Sandbox
// runtime: a task whose spec names a repository-only credential starts with that credential alone,
// the role App's other accounts emptied in its slot, waits for that token, is located as an outside
// task, and is refreshed with the repository-only credential again. The control starts it with the
// role's App credential, refreshes it from the original task's, and locates no outside task.
func TestATaskStartInAnActorGetsOnlyItsRepositoryCredential(t *testing.T) {
	t.Parallel()
	gh := &fakeGitHub{}
	g := newRig(t, func(o *Options) { o.GitHub = gh })
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatalf("the role's first start: %v", err)
	}
	scope, err := (appauth.OutsideTaskLease{Role: claim.RoleTester}).RepositoryRole()
	if err != nil {
		t.Fatal(err)
	}
	task := g.spec(testIssue, claim.RoleTester, 2)
	task.TaskScope = true
	task.TaskRepositoryCredential = &runtime.TaskGitHubRole{App: string(scope.App), Profile: scope.Profile}
	loc, err := g.r.Spawn(g.ctx, task)
	if err != nil {
		t.Fatalf("the task's start: %v", err)
	}
	if !loc.OutsideTask {
		t.Errorf("the task's locator %+v names no outside task", loc)
	}
	hostsFile, other := "sjawhar/"+ghconfig.HostsFile, "cybermonklabs/"+ghconfig.HostsFile
	narrowed := "ghs_repo_" + string(scope.App) + "_0"
	refreshes, _ := g.gitHubSent(task.Claim)
	if len(refreshes) == 0 {
		t.Fatal("the task's slot was sent no gh files")
	}
	files := refreshes[len(refreshes)-1].GH
	if got, written := files[other]; files[hostsFile] != ghconfig.Hosts(narrowed) || !written || got != "" {
		t.Errorf("the task's start wrote %s = %q and %s = %q (written %t); want the repository-only token and the role App's other account emptied",
			hostsFile, files[hostsFile], other, got, written)
	}
	start, ok := g.launcherStart(task.Claim, 2)
	if !ok {
		t.Fatal("the task was sent no start")
	}
	if wait := start.GitHubCredential; wait == nil || wait.TokenDigest != shimwire.GitHubTokenDigest(narrowed) {
		t.Errorf("the task's start waits for %+v, want the repository-only token", wait)
	}
	gh.mu.Lock()
	gh.round, gh.outside = 1, &appauth.OutsideTaskLease{Repository: task.Repository, Role: claim.RoleTester}
	gh.mu.Unlock()
	fresh := ghconfig.Hosts("ghs_repo_" + string(scope.App) + "_1")
	files = awaitGitHubRefresh(t, g, task.Claim, func(files map[string]string) bool { return files[hostsFile] == fresh })
	if got, written := files[other]; !written || got != "" {
		t.Errorf("the task's refresh wrote %s = %q (written %t), want it kept empty", other, got, written)
	}
}

// The review's M6 GitHub credentials for an outside task, ported from the Agent Sandbox runtime:
// the task starts with its role's App credential, and its running role is refreshed from the
// authority of the original task. The control refreshes it from its role's App.
func TestAnOutsideTasksRunningRoleIsRefreshedFromItsOriginalTask(t *testing.T) {
	t.Parallel()
	gh := &fakeGitHub{}
	g := newRig(t, func(o *Options) { o.GitHub = gh })
	task := g.spec(testIssue, claim.RoleTester, 1)
	task.TaskScope = true
	gh.outside = &appauth.OutsideTaskLease{Repository: task.Repository, Role: claim.RoleReviewer}
	if _, err := g.r.Spawn(g.ctx, task); err != nil {
		t.Fatalf("the outside task's start: %v", err)
	}
	hostsFile := "sjawhar/" + ghconfig.HostsFile
	refreshes, _ := g.gitHubSent(task.Claim)
	if len(refreshes) != 1 || refreshes[0].GH[hostsFile] != ghconfig.Hosts("ghs_tester_0") {
		t.Errorf("the outside task's start wrote %v, want the tester App's credential", refreshes)
	}
	gh.mu.Lock()
	gh.round = 1
	gh.mu.Unlock()
	fresh := ghconfig.Hosts("ghs_outside_reviewer_1")
	awaitGitHubRefresh(t, g, task.Claim, func(files map[string]string) bool { return files[hostsFile] == fresh })
}

// The review's M1 fence, v-runtime-suite's negative control: a spawn of a role's next generation
// while the last one still runs, with no stop asked first, stops the running generation through its
// launcher before it starts the next, and the launcher refuses a start while a child runs, as the
// real launcher does (launcher.go's "generation %d is still running"). The control is a runtime
// that starts the next generation without that stop: its start is refused, and the test fails.
func TestAnActorsRoleReplacesItsLiveGenerationOnlyAfterStoppingIt(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	first := g.spec(testIssue, claim.RoleTester, 1)
	old, err := g.r.Spawn(g.ctx, first)
	if err != nil {
		t.Fatalf("the first generation's start: %v", err)
	}
	testwait.Eventually(t, "the launcher's report of generation 1 running", func() bool {
		state, connected := g.r.launchers.State(first.Claim, old.Actor.UID)
		return connected && state.Child != nil && state.Child.Generation == 1
	})
	next := g.spec(testIssue, claim.RoleTester, 2)
	loc, err := g.r.Spawn(g.ctx, next)
	if err != nil {
		t.Fatalf("the next generation's start while generation 1 runs: %v", err)
	}
	if loc.Incarnation == old.Incarnation {
		t.Errorf("the replacement kept the incarnation %s", old.Incarnation)
	}
	g.mu.Lock()
	var order []string
	for _, frame := range g.commands[first.Claim] {
		switch frame := frame.(type) {
		case shimwire.LauncherStart:
			order = append(order, fmt.Sprintf("start %d", frame.Generation))
		case shimwire.LauncherStop:
			order = append(order, fmt.Sprintf("stop %d", frame.Generation))
		}
	}
	g.mu.Unlock()
	if want := []string{"start 1", "stop 1", "start 2"}; !slices.Equal(order, want) {
		t.Errorf("the role's launcher was sent %v, want %v", order, want)
	}
}

// v-launcher-registration through the worker endpoint of a daemon configured with runtime actors:
// each hello goes over WSS to the daemon's TLS API server, which serves the worker stream there
// (daemonListener). Each refused hello gets no launcher_hello_ack, its connection closes, and it
// adds no launcher session or link. A role hello is admitted only in the activation of its actor's
// open link, only when the actor's owner record holds that activation, the one Agent Substrate
// answered the resume with, and only once that link's launcher has answered the daemon's adoption
// on that connection: the adoption the launcher names in its actor hello, as after a daemon
// restart, is no proof of one, so a role on a link whose launcher answers no adoption is refused. A
// record that holds no activation while the link serves has the resume sent again for it, and the
// hello is judged by the activation that answer names: admitted in act-2, refused when it names
// none, and refused on a link of none. The controls are an API server that mounts no worker stream,
// whose WSS upgrade is refused, so no hello reaches a resolver; a resolver that compares no
// activation and waits for no adoption, which admits the hello of the earlier activation; a
// resolver that reads no record's activation, which admits the hello the record refuses; a resolver
// that sends no resume again, which refuses the hello the answer admits; and a resolver that takes
// the adoption a hello names, which admits the role on the link that answered no adoption.
func TestTheDaemonListenerAdmitsARoleOnlyInItsActorsAdoptedActivation(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.activation = "act-2"
	g.r.adoptionWait = 300 * time.Millisecond
	for _, issue := range []string{testIssue, otherIssue} {
		if _, err := g.r.Spawn(g.ctx, g.spec(issue, claim.RoleTester, 1)); err != nil {
			t.Fatal(err)
		}
		g.rolesConnected(g.owner(issue).UID)
	}
	a, b := g.owner(testIssue), g.owner(otherIssue)
	logs := &lockedLog{}
	ln := g.daemonListener(logs)
	audience := g.actors.LauncherAudience()
	token := func(o Owner, aud string) string {
		return g.issuer.mint(t, g.issuer.actorClaims(o.Atespace, o.Name, o.UID, aud))
	}
	role := func(tok string, at Owner, activation string) shimwire.LauncherHello {
		return shimwire.LauncherHello{Token: tok, Sandbox: at.Name, PodUID: at.UID, Role: string(claim.RoleReviewer),
			LauncherID: "listener-reviewer", ActivationUID: activation}
	}
	actorHello := func(activation, adopted string) shimwire.LauncherHello {
		return shimwire.LauncherHello{Token: token(a, audience), Sandbox: a.Name, PodUID: a.UID, LauncherID: "listener-pid1", Actor: true,
			ActivationUID: activation, AdoptedIssue: adopted}
	}
	// recordHolds sets the activation that A's owner record holds before a row's hello, and Agent
	// Substrate's resumes answer the activation the rig set (act-2); answersNone makes them name none.
	recordHolds := func(activation string) func() {
		return func() {
			g.answerNoActivation.Store(false)
			g.owners.setActivation(a.UID, activation)
		}
	}
	answersNone := func() {
		g.answerNoActivation.Store(true)
		g.owners.setActivation(a.UID, "")
	}
	if a.Activation != "act-2" || b.Activation != "act-2" {
		t.Fatalf("the owner records of A and B hold the activations %q and %q, want act-2, which their resumes answered", a.Activation, b.Activation)
	}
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
		setup func()
	}{
		{"no token", role("", a, "act-2"), "malformed launcher hello", nil},
		{"a worker-for-actor token", role(g.issuer.mint(t, workerClaims(g, a, audience)), a, "act-2"), refuseToken, nil},
		{"issue B's token at issue A's actor", role(token(b, audience), a, "act-2"), refuseActor, nil},
		{"issue A's token for the model gateway's audience", role(token(a, config.ModelGatewayAudience), a, "act-2"), refuseToken, nil},
		{"a hello that names issue B from issue A's actor", role(token(a, audience), b, "act-2"), refuseActor, nil},
		{"A's role in an earlier activation", role(token(a, audience), a, "act-1"), refuseActivation, nil},
		{"A's role naming no activation", role(token(a, audience), a, ""), refuseActivation, nil},
		{"A's role in its link's activation, which A's owner record does not hold", role(token(a, audience), a, "act-2"), refuseRecorded, recordHolds("act-3")},
		{"A's role in its link's activation while A's owner record holds none, and the resume sent again answers none", role(token(a, audience), a, "act-2"), refuseRecorded, answersNone},
		{"A's role in its link's activation while A's owner record holds none, and the resume sent again answers act-2", role(token(a, audience), a, "act-2"), "", recordHolds("")},
		{"A's role in its actor's activation", role(token(a, audience), a, "act-2"), "", recordHolds("act-2")},
		{"A's actor hello adopted for issue B", actorHello("act-2", otherIssue), refuseOtherIssue, nil},
		{"A's actor hello before any adoption", actorHello("act-2", ""), "", nil},
		{"A's role on an actor link its launcher has not adopted", role(token(a, audience), a, "act-2"), refuseUnadopted, nil},
		{"A's actor hello that names its adoption, as after a daemon restart", actorHello("act-2", testIssue), "", nil},
		{"A's role on the link that names its adoption and answered no adoption on its connection", role(token(a, audience), a, "act-2"), refuseUnadopted, nil},
		{"A's actor hello that names no activation", actorHello("", testIssue), "", nil},
		{"A's role naming no activation on a link of none, while A's owner record holds none", role(token(a, audience), a, ""), refuseRecorded, recordHolds("")},
		{"A's role naming no activation on a link of none, while A's owner record holds act-2", role(token(a, audience), a, ""), refuseRecorded, recordHolds("act-2")},
	} {
		if tc.setup != nil {
			tc.setup()
		}
		before := opened()
		acknowledged := dialHello(t, g.ctx, ln, tc.hello)
		switch {
		case tc.want == "" && !acknowledged:
			t.Fatalf("%s: the listener closed the hello, want launcher_hello_ack; its log:\n%s", tc.name, logs)
		case tc.want != "" && acknowledged:
			t.Fatalf("%s: the listener acknowledged the hello, want it closed for %q", tc.name, tc.want)
		case tc.want != "" && !slices.Equal(before, opened()):
			t.Fatalf("%s: the refused hello changed the runtime's launcher sessions and links: %v, then %v", tc.name, before, opened())
		case tc.want != "" && !strings.Contains(logs.String(), "rejected hello ("+tc.want+")"):
			t.Fatalf("%s: the listener's log does not name the refusal %q:\n%s", tc.name, tc.want, logs)
		}
	}
}

// The review's round-2 finding 2: a role hello is admitted only once its actor's launcher has
// answered an adoption on its live connection, in the recorded activation. A fresh actor link whose
// launcher names the issue's adoption in its hello, as after a lost connection, gets the adoption
// sent again, with the issue's workspace and each role its launcher serves; until the launcher
// answers it, the role's hello is refused, and once it answers, the role is admitted. Control: a
// resolver that takes the adoption the hello names as proof, which admits the first role hello.
func TestARoleIsAdmittedOnlyOnceItsLauncherAnsweredAnAdoptionOnItsLiveConnection(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.activation = "act-2"
	g.r.adoptionWait = 300 * time.Millisecond
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	g.rolesConnected(owner.UID)
	token := g.issuer.mint(t, g.issuer.actorClaims(owner.Atespace, owner.Name, owner.UID, g.actors.LauncherAudience()))
	actorConn, refusal := g.hello(shimwire.LauncherHello{Token: token, Sandbox: owner.Name, PodUID: owner.UID, LauncherID: "pid1-reconnected", Actor: true,
		ActivationUID: "act-2", AdoptedIssue: testIssue, AdoptedRoles: []string{string(claim.RoleTester)}})
	if refusal != "" {
		t.Fatalf("the reconnected actor link that names its adoption was refused: %s", refusal)
	}
	reviewer := shimwire.LauncherHello{Token: token, Sandbox: owner.Name, PodUID: owner.UID, Role: string(claim.RoleReviewer),
		LauncherID: "reviewer-reconnected", ActivationUID: "act-2"}
	if _, refusal := g.hello(reviewer); refusal != refuseUnadopted {
		t.Fatalf("the reviewer's hello on a link whose launcher answered no adoption = refusal %q, want %q: the adoption a hello names is no proof of one", refusal, refuseUnadopted)
	}
	adopted := g.answerAdoptions(actorConn)
	frame := testwait.Receive(t, "the adoption sent again on the reconnected link", adopted)
	first := g.adoptionsOf(owner.UID)[0]
	if _, tester := frame.Roles[string(claim.RoleTester)]; frame.Issue != testIssue || frame.Workspace != first.Workspace || !tester {
		t.Fatalf("the adoption sent again = issue %q, workspace %q, roles %v; want %s, the workspace of the first adoption %q, and the tester the launcher serves among its roles",
			frame.Issue, frame.Workspace, slices.Sorted(maps.Keys(frame.Roles)), testIssue, first.Workspace)
	}
	if _, refusal := g.hello(reviewer); refusal != "" {
		t.Fatalf("the reviewer's hello once the launcher answered the adoption on its connection = refusal %q, want it admitted", refusal)
	}
}

// A resume that Agent Substrate refuses can still bring the actor's launcher, as for an actor that
// ran already. Its record then holds no activation, so once the link comes the runtime sends the
// resume again, records the activation that answer names, and the roles' hellos are admitted in it.
// The control is a runtime that sends no resume again: the roles' hellos stay refused.
func TestALinkAfterARefusedResumeHasTheResumeSentAgainForItsActivation(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.refuseResumes.Store(1)
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatalf("the spawn after a refused resume = %v, want the actor's roles admitted once the resume went again", err)
	}
	owner := g.owner(testIssue)
	g.rolesConnected(owner.UID)
	if got := g.resumes.Load(); got != 2 {
		t.Errorf("Agent Substrate took %d resumes, want the refused one and the one sent again", got)
	}
	link := g.r.links.Link(owner.UID, owner.UID)
	switch {
	case owner.Activation == "":
		t.Fatal("the owner record holds no activation after the resume went again")
	case link == nil || link.ActivationUID != owner.Activation:
		t.Fatalf("the actor link is %+v, want one in the recorded activation %s", link, owner.Activation)
	}
	if _, connected := g.r.launchers.State(g.claimOf(testIssue, claim.Agent(claim.RoleTester)), owner.UID); !connected {
		t.Error("the tester's launcher is not connected after the resume went again")
	}
}

func workerClaims(g *rig, a Owner, audience string) map[string]any {
	claims := g.issuer.actorClaims(a.Atespace, a.Name, a.UID, audience)
	claims["sub"] = "worker-for-actor/" + a.Atespace + "/" + a.Name
	claims["worker-for-actor.ate.dev"] = map[string]string{"atespace": a.Atespace, "actorName": a.Name, "actorUID": a.UID}
	delete(claims, "actor.ate.dev")
	return claims
}

type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// daemonEndpoint is the worker endpoint of a daemon as an actor's launcher dials it: the WSS address
// of the stream on the daemon's API server, and the CA file that the launcher trusts for it.
type daemonEndpoint struct {
	address, caFile string
}

// daemonListener serves the worker stream as a daemon configured with runtime actors, tls_cert_file
// and tls_key_file serves it (daemon_api.go serve): the stream's listener, opened as openSupervision
// opens it at the daemon's worker stream address, with the runtime's resolver set on it as the actor
// factory sets it (daemon/actors.go build), handed to the daemon's API server as its WorkerStream,
// which mounts it at transport.Path, and that server served over TLS with the certificate pair. The
// listener logs to log. An actor's launcher reaches it as a launcher does, over transport.NewDial's
// WSS, trusting the pair's certificate; TestTheDaemonServesTheWorkerStreamOnItsTLSAPIPort checks
// that serve builds the server so.
func (g *rig) daemonListener(log io.Writer) daemonEndpoint {
	g.t.Helper()
	host := testport.LoopbackIP().String()
	noBootTokens := func(string) (claim.Token, uint64, bool, bool, error) { return "", 0, false, false, nil }
	ln, err := stream.Listen(g.ctx, "tcp://"+net.JoinHostPort(host, "0"), noBootTokens,
		stream.Options{RPCTimeout: 5 * time.Second, Log: slog.New(slog.NewTextHandler(log, nil))})
	if err != nil {
		g.t.Fatal(err)
	}
	ln.SetLauncherResolver(g.resolve)
	certFile, keyFile := writeServingCertificate(g.t, host)
	listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		g.t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	server := api.NewServer(host, port, api.Options{WorkerStream: ln, Log: slog.New(slog.NewTextHandler(log, nil))})
	served := make(chan error, 1)
	go func() { served <- server.ServeTLS(listener, certFile, keyFile) }()
	g.t.Cleanup(func() {
		_ = server.Close()
		if err := <-served; err != nil && !errors.Is(err, http.ErrServerClosed) {
			g.t.Errorf("the daemon's API server: %v", err)
		}
	})
	return daemonEndpoint{address: "wss://" + net.JoinHostPort(host, strconv.Itoa(port)) + transport.Path, caFile: certFile}
}

// writeServingCertificate writes a self-signed certificate for the IP address host and its key, so
// the certificate is also the only CA that a client of the test needs.
func writeServingCertificate(t *testing.T, host string) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true, IsCA: true,
		IPAddresses: []net.IP{net.ParseIP(host)},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "server.pem"), filepath.Join(dir, "server.key")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

// dialHello says hello at the daemon's worker endpoint as a launcher does: over WSS to the stream on
// the API server, trusting the endpoint's CA. It reports whether the daemon acknowledged the hello;
// a refused hello's connection closes with no answer.
func dialHello(t *testing.T, ctx context.Context, endpoint daemonEndpoint, hello shimwire.LauncherHello) bool {
	t.Helper()
	dial, err := transport.NewDial("wss", endpoint.caFile)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := dial(ctx, endpoint.address)
	if err != nil {
		t.Fatalf("the launcher of %s dialled the daemon's worker endpoint %s: %v", hello.LauncherID, endpoint.address, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	body, err := json.Marshal(hello)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(append(append([]byte(`{"type":"launcher_hello",`), body[1:]...), '\n')); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	reader := shimwire.NewReader(conn)
	line, err := reader.ReadLine()
	if err != nil {
		return false
	}
	if frame, err := shimwire.Decode(line); err != nil || frame.FrameType() != (shimwire.LauncherHelloAck{}).FrameType() {
		t.Fatalf("the daemon answered the hello of %s with %q, want launcher_hello_ack or a closed connection", hello.LauncherID, line)
	}
	return true
}

type alertFunc func(context.Context, alertline.Alert) error

func (f alertFunc) Deliver(ctx context.Context, a alertline.Alert) error { return f(ctx, a) }

// The review's drain finding (B): the daemon checks a drain's activation when it takes it, and
// takes a drain, which makes the launcher forget it, only once the drain's alert is delivered. A
// drain of another activation than the one the owner record holds (act-2, the link's too) came
// before a resume: it is taken with no alert. The control takes every drain at once, whatever its
// activation or alert.
func TestADrainIsTakenInItsLinksActivationOnlyOnceItsAlertIsDelivered(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var sent []string
	failing := true
	g := newRig(t, func(o *Options) {
		o.Alerts = alertFunc(func(_ context.Context, a alertline.Alert) error {
			mu.Lock()
			defer mu.Unlock()
			sent = append(sent, a.Kind+" "+a.Issue+": "+a.Text)
			if failing {
				return errors.New("the alert topic is unreachable")
			}
			return nil
		})
	})
	g.activation = "act-2"
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	link := g.r.links.Link(owner.UID, owner.UID)
	if link == nil || link.ActivationUID != "act-2" {
		t.Fatalf("the actor link of %s is %+v, want one of activation act-2", owner.Name, link)
	}
	alerts := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(sent)
	}
	if err := g.r.drain(link, shimwire.LauncherDrain{ID: "drain-old", Reason: shimwire.LauncherDrainSIGTERM, ActivationUID: "act-1"}); err != nil || len(alerts()) != 0 {
		t.Fatalf("a drain of activation act-1 on a link of act-2 = %v with alerts %q; want it taken with no alert", err, alerts())
	}
	if err := g.r.drain(link, shimwire.LauncherDrain{ID: "drain-1", Reason: shimwire.LauncherDrainSIGTERM, ActivationUID: "act-2"}); err == nil || len(alerts()) != 1 {
		t.Fatalf("a drain whose alert was not delivered = %v with alerts %q; want an error, so the launcher keeps the notice", err, alerts())
	}
	mu.Lock()
	failing = false
	mu.Unlock()
	if err := g.r.drain(link, shimwire.LauncherDrain{ID: "drain-1", Reason: shimwire.LauncherDrainSIGTERM, ActivationUID: "act-2"}); err != nil {
		t.Fatalf("a drain whose alert was delivered = %v, want it taken", err)
	}
	if err := g.r.drain(link, shimwire.LauncherDrain{ID: "drain-2", Reason: shimwire.LauncherDrainSIGTERM}); err != nil {
		t.Fatalf("a drain that names no activation = %v, want it taken with its alert", err)
	}
	got := alerts()
	if len(got) != 3 || !strings.Contains(got[1], "in activation act-2") || !strings.Contains(got[2], "in activation UNKNOWN") {
		t.Fatalf("alerts = %q, want the resent drain's alert naming act-2 and the last naming its activation UNKNOWN", got)
	}
}

// The review's round-2 finding 15: a drain is judged by the actor's owner record, not by its link.
// A drain of the activation the link says, while the record holds a later one, came before that
// resume: it is taken with no alert. A drain while the record holds the daemon's own suspend is one
// the daemon asked for: taken with no alert. A drain the daemon did not ask for is taken only once
// its alert is delivered: a runtime with no alert route, or a route with no alert topic, takes none.
// The control is the drain that compares the link's activation and alerts every drain, and takes
// one whose alert no route took.
func TestADrainIsJudgedByTheOwnerRecordAndTakenUnaskedOnlyOnceItsAlertIsDelivered(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		alerts AlertSender
	}{
		{"no alert route", nil},
		{"an alert route with no alert topic", alertFunc(func(_ context.Context, a alertline.Alert) error {
			return fmt.Errorf("the alert %s has no recipient: %w", a.Key, alertline.ErrNoTopic)
		})},
	} {
		g := newRig(t, func(o *Options) { o.Alerts = tc.alerts })
		if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
			t.Fatal(err)
		}
		owner := g.owner(testIssue)
		link := g.r.links.Link(owner.UID, owner.UID)
		if err := g.r.drain(link, shimwire.LauncherDrain{ID: "drain-1", Reason: shimwire.LauncherDrainSIGTERM, ActivationUID: link.ActivationUID}); err == nil {
			t.Fatalf("%s: a drain the daemon did not ask for = taken, want an error, so the launcher keeps the notice until an alert is delivered", tc.name)
		}
	}

	var mu sync.Mutex
	var sent []string
	g := newRig(t, func(o *Options) {
		o.Alerts = alertFunc(func(_ context.Context, a alertline.Alert) error {
			mu.Lock()
			defer mu.Unlock()
			sent = append(sent, a.Kind+" "+a.Issue+": "+a.Text)
			return nil
		})
	})
	alerts := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(sent)
	}
	g.activation = "act-2"
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	link := g.r.links.Link(owner.UID, owner.UID)
	g.owners.setActivation(owner.UID, "act-3")
	if err := g.r.drain(link, shimwire.LauncherDrain{ID: "drain-old", Reason: shimwire.LauncherDrainSIGTERM, ActivationUID: "act-2"}); err != nil || len(alerts()) != 0 {
		t.Fatalf("a drain of act-2, the link's activation, while the record holds act-3 = %v with alerts %q; want it taken with no alert", err, alerts())
	}
	g.owners.setActivation(owner.UID, "act-2")
	g.owners.setSleep(owner.UID, Sleep{Suspended: true, Transition: "suspend/daemon", Phase: SleepSuspending})
	if err := g.r.drain(link, shimwire.LauncherDrain{ID: "drain-suspend", Reason: shimwire.LauncherDrainSIGTERM, ActivationUID: "act-2"}); err != nil || len(alerts()) != 0 {
		t.Fatalf("a drain of act-2 while the record holds the daemon's own suspend = %v with alerts %q; want it taken with no alert", err, alerts())
	}
	g.owners.setSleep(owner.UID, Sleep{})
	if err := g.r.drain(link, shimwire.LauncherDrain{ID: "drain-unasked", Reason: shimwire.LauncherDrainSIGTERM, ActivationUID: "act-2"}); err != nil {
		t.Fatalf("a drain the daemon did not ask for, whose alert was delivered = %v, want it taken", err)
	}
	if got := alerts(); len(got) != 1 || !strings.Contains(got[0], "did not ask for it") {
		t.Fatalf("alerts = %q, want one, of the drain the daemon did not ask for", got)
	}
}

// The review's finding on native starts: the actor runtime is the daemon's launcher adapter
// (taskway.Launcher, by launcherconn.Agents) and an actor locator's LauncherID is its actor's UID,
// which restoreAgentRuns keys a live run by. So a daemon that restarts reaches an enrolled agent in
// an actor again: a new Runtime over the same owner records admits the launcher's reconnected actor
// link, which names its adoption, and then the role's hello, and hands the agent's enrollment to
// that role by the locator's LauncherID. The control is a LauncherID that is empty for an actor.
func TestAnEnrolledActorAgentIsReachedAgainAfterADaemonRestart(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.activation = "act-1"
	loc, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1))
	if err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	if loc.LauncherID() != owner.UID {
		t.Fatalf("the locator's LauncherID = %q, want the actor's UID %s, which the daemon keys a live agent run by", loc.LauncherID(), owner.UID)
	}

	restarted, err := New(g.options)
	if err != nil {
		t.Fatal(err)
	}
	resolve := restarted.LauncherResolver()
	token := g.issuer.mint(t, g.issuer.actorClaims(owner.Atespace, owner.Name, owner.UID, g.actors.LauncherAudience()))
	actorConn, refusal := g.helloTo(resolve, shimwire.LauncherHello{Token: token, Sandbox: owner.Name, PodUID: owner.UID, LauncherID: "pid1-again",
		Actor: true, ActivationUID: "act-1", AdoptedIssue: testIssue})
	if refusal != "" {
		t.Fatalf("the restarted daemon refused the actor link that names its adoption: %s", refusal)
	}
	// The restarted daemon adopted nothing into the actor: it sends the adoption again, from the issue's repository.
	if frame := testwait.Receive(t, "the restarted daemon's adoption on the reconnected link", g.answerAdoptions(actorConn)); frame.Repo != "sjawhar/legion-smoke" || frame.DefaultBranch != "main" {
		t.Fatalf("the restarted daemon's adoption names %s at %s, want the issue's repository sjawhar/legion-smoke at main", frame.Repo, frame.DefaultBranch)
	}
	conn, refusal := g.helloTo(resolve, shimwire.LauncherHello{Token: token, Sandbox: owner.Name, PodUID: owner.UID, Role: string(claim.RoleTester),
		LauncherID: "tester-again", ActivationUID: "act-1", AgentPrograms: []string{shimwire.AgentProgramClaudeCode}, SendsReports: true})
	if refusal != "" {
		t.Fatalf("the restarted daemon refused the tester's hello before any new adoption: %s", refusal)
	}
	enrolled := make(chan string, 1)
	go func() {
		writer, reader := shimwire.NewWriter(conn), shimwire.NewReader(conn)
		_ = writer.WriteFrame(shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 1, PID: 42}})
		for {
			line, err := reader.ReadLine()
			if err != nil {
				return
			}
			if frame, err := shimwire.Decode(line); err == nil {
				if enrollment, ok := frame.(shimwire.AgentSecretsEnrollment); ok {
					enrolled <- enrollment.EnrollmentID
					_ = writer.WriteFrame(shimwire.AgentSecretsEnrollmentResult{ID: enrollment.ID, OK: true})
				}
			}
		}
	}()
	if _, err := restarted.Launchers().Await(g.ctx, loc.Claim, owner.UID); err != nil {
		t.Fatal(err)
	}
	if _, connected := restarted.AgentConnection(loc.Claim, loc.LauncherID(), 1); !connected {
		t.Fatalf("AgentConnection(%s, %q, 1) after the restart = not connected, want the tester's reconnected launcher", loc.Claim, loc.LauncherID())
	}
	if err := restarted.AgentEnrollment(g.ctx, loc.Claim, loc.LauncherID(), 1, "enrollment-7"); err != nil {
		t.Fatalf("AgentEnrollment after the restart = %v, want it handed to the tester's launcher", err)
	}
	if got := testwait.Receive(t, "the enrollment at the tester's launcher", enrolled); got != "enrollment-7" {
		t.Fatalf("the tester's launcher got enrollment %q, want enrollment-7", got)
	}
	if obs, err := restarted.Probe(g.ctx, loc); err != nil || obs.Kind != runtime.Alive {
		t.Fatalf("Probe after the restart = %+v, %v; want the tester's generation 1 alive", obs, err)
	}
}

// The review's restart gap in the M6 GitHub credential refresh, ported from the Agent Sandbox
// runtime, whose refresh reads the stored claims at each round: a daemon that restarts sends each
// role still running in its actor fresh gh files with no new start, from the store's record of the
// role's process. A role gets its App's credential; an outside task gets its original task's
// authority, or, where the actor's place is another repository than that task's, that repository's
// credential alone. A role whose stored process is of another generation than its launcher runs is
// sent nothing. The controls: a refresh that reads no stored process sends no running role fresh
// files; one that skips the generation check refreshes the implementer.
func TestARunningRolesGitHubFilesAreRefreshedAfterADaemonRestart(t *testing.T) {
	t.Parallel()
	gh := &fakeGitHub{}
	g := newRig(t, func(o *Options) { o.GitHub = gh })
	g.activation = "act-1"
	tester := g.spec(testIssue, claim.RoleTester, 1)
	reviewer := g.spec(testIssue, claim.RoleReviewer, 1)
	reviewer.TaskScope = true
	architect := g.spec(testIssue, claim.RoleArchitect, 1)
	architect.TaskScope = true
	implementer := g.spec(testIssue, claim.RoleImplementer, 1)
	gh.outside = &appauth.OutsideTaskLease{Repository: tester.Repository, Role: claim.RoleArchitect}
	stored := map[claim.Token]StoredProcess{}
	for _, spec := range []runtime.SpawnSpec{tester, reviewer, architect, implementer} {
		loc, err := g.r.Spawn(g.ctx, spec)
		if err != nil {
			t.Fatalf("the %s's start: %v", spec.Role, err)
		}
		process := StoredProcess{Locator: loc, Role: spec.Role, Repository: spec.Repository}
		switch spec.Role {
		case claim.RoleArchitect:
			process.Repository = ghrepo.MustParse("sjawhar/elsewhere")
		case claim.RoleImplementer:
			actor := *loc.Actor
			actor.RoleGeneration = 2
			process.Locator.Actor, process.Locator.Incarnation = &actor, runtime.ActorIncarnation(actor.UID, 2)
		}
		stored[spec.Claim] = process
	}
	options := g.options
	options.ClaimProcess = func(_ context.Context, token claim.Token) (StoredProcess, bool, error) {
		process, found := stored[token]
		return process, found, nil
	}
	restarted, err := New(options)
	if err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	resolve := restarted.LauncherResolver()
	token := g.issuer.mint(t, g.issuer.actorClaims(owner.Atespace, owner.Name, owner.UID, g.actors.LauncherAudience()))
	actorConn, refusal := g.helloTo(resolve, shimwire.LauncherHello{Token: token, Sandbox: owner.Name, PodUID: owner.UID, LauncherID: "pid1-again",
		Actor: true, ActivationUID: "act-1", AdoptedIssue: testIssue, AdoptedRoles: []string{string(claim.RoleTester), string(claim.RoleReviewer),
			string(claim.RoleArchitect), string(claim.RoleImplementer)}})
	if refusal != "" {
		t.Fatalf("the restarted daemon refused the actor link that names its adoption: %s", refusal)
	}
	testwait.Receive(t, "the restarted daemon's adoption on the reconnected link", g.answerAdoptions(actorConn))
	sent := map[claim.Role]chan map[string]string{}
	for _, spec := range []runtime.SpawnSpec{tester, reviewer, architect, implementer} {
		conn, refusal := g.helloTo(resolve, shimwire.LauncherHello{Token: token, Sandbox: owner.Name, PodUID: owner.UID, Role: string(spec.Role),
			LauncherID: string(spec.Role) + "-again", ActivationUID: "act-1", AgentPrograms: []string{shimwire.AgentProgramClaudeCode}, SendsReports: true})
		if refusal != "" {
			t.Fatalf("the restarted daemon refused the %s's hello: %s", spec.Role, refusal)
		}
		files := make(chan map[string]string, 16)
		sent[spec.Role] = files
		go func() {
			writer, reader := shimwire.NewWriter(conn), shimwire.NewReader(conn)
			_ = writer.WriteFrame(shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 1, PID: 42}})
			for {
				line, err := reader.ReadLine()
				if err != nil {
					return
				}
				if frame, err := shimwire.Decode(line); err == nil {
					if refresh, ok := frame.(shimwire.LauncherRefreshGitHub); ok {
						files <- refresh.GH
						_ = writer.WriteFrame(shimwire.LauncherRefreshGitHubResult{ID: refresh.ID, OK: true})
					}
				}
			}
		}()
		if _, err := restarted.Launchers().Await(g.ctx, spec.Claim, owner.UID); err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "the "+string(spec.Role)+"'s launcher's report of generation 1 running", func() bool {
			state, connected := restarted.launchers.State(spec.Claim, owner.UID)
			return connected && state.Child != nil && state.Child.Generation == 1
		})
	}
	scope, err := (appauth.OutsideTaskLease{Role: claim.RoleArchitect}).RepositoryRole()
	if err != nil {
		t.Fatal(err)
	}
	gh.mu.Lock()
	gh.round = 1
	gh.mu.Unlock()
	hostsFile := "sjawhar/" + ghconfig.HostsFile
	want := map[claim.Role]string{
		claim.RoleTester:    ghconfig.Hosts("ghs_tester_1"),
		claim.RoleReviewer:  ghconfig.Hosts("ghs_outside_architect_1"),
		claim.RoleArchitect: ghconfig.Hosts("ghs_repo_" + string(scope.App) + "_1"),
	}
	got := map[claim.Role]string{}
	deadline := time.Now().Add(10 * time.Second)
	for done := false; !done; {
		restarted.refreshGitHub(g.ctx)
		for role := range want {
			for drained := false; !drained; {
				select {
				case files := <-sent[role]:
					got[role] = files[hostsFile]
				default:
					drained = true
				}
			}
		}
		done = true
		for role, hosts := range want {
			done = done && got[role] == hosts
		}
		if !done && time.Now().After(deadline) {
			t.Fatalf("after the restart, the running roles' last %s in 10s = %q; want the tester App's, the outside reviewer's original authority's and the outside architect's repository-only fresh tokens",
				hostsFile, got)
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case files := <-sent[claim.RoleImplementer]:
		t.Errorf("the implementer, whose stored process is of generation 2 while its launcher runs generation 1, was sent gh files %v", files)
	default:
	}
}

// INFRA-9495 R3 and C3, the actor's store credential: each role start carries the session store's
// login that the daemon's own file holds at that start (runtime.actors.daemon_session_dsn_file),
// with the start's OMP_SESSION_SQL_DSN_FILE naming where the launcher writes it, so a rotated file
// reaches the next start. The controls: a runtime that sends no login, and one that reads the file
// only once.
func TestAnActorsRoleStartCarriesTheDaemonsCurrentSessionLogin(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	first := g.spec(testIssue, claim.RoleTester, 1)
	if _, err := g.r.Spawn(g.ctx, first); err != nil {
		t.Fatal(err)
	}
	start, ok := g.launcherStart(first.Claim, 1)
	if !ok {
		t.Fatal("the role was sent no start")
	}
	if string(start.SessionDSN) != testSessionLogin || shimwire.EnvValue(start.Env, "OMP_SESSION_SQL_DSN_FILE") != g.options.Start.SessionDSNFile {
		t.Errorf("the start carries the login %t and tells OMP_SESSION_SQL_DSN_FILE=%q; want the daemon file's login and %s",
			string(start.SessionDSN) == testSessionLogin, shimwire.EnvValue(start.Env, "OMP_SESSION_SQL_DSN_FILE"), g.options.Start.SessionDSNFile)
	}
	const rotated = "postgres://legion_actor:rotated-session-password@sessions.legion.example:6432/legion_sessions?sslmode=verify-full"
	g.setSessionLogin(rotated)
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 2)); err != nil {
		t.Fatal(err)
	}
	if next, ok := g.launcherStart(first.Claim, 2); !ok || string(next.SessionDSN) != rotated {
		t.Errorf("the start after the daemon's file was rotated carries the rotated login %t (sent %t); want the file's login at that start",
			string(next.SessionDSN) == rotated, ok)
	}
}

// INFRA-9495 R3: a start whose daemon file of the session store's login is missing, empty or more
// than one line is refused before its launcher gets a start, and the refusal holds no part of the
// file. The control is a runtime that starts the role with no login when it cannot read the file.
func TestAnActorsRoleStartWithNoSessionLoginIsRefused(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	for generation, tc := range []struct {
		name, file, want string
	}{
		{"a missing file", "", "no such file"},
		{"an empty file", "\n", "is empty"},
		{"a file of two lines", "postgres://legion_actor:two-line-password@sessions.legion.example/legion_sessions\nsecond", "more than one line"},
	} {
		if tc.file == "" {
			if err := os.Remove(g.actors.DaemonDSNFile); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(g.actors.DaemonDSNFile, []byte(tc.file), 0o600); err != nil {
			t.Fatal(err)
		}
		spec := g.spec(testIssue, claim.RoleTester, uint64(generation+1))
		_, err := g.r.Spawn(g.ctx, spec)
		if err == nil || !strings.Contains(err.Error(), "session store's login") || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: the spawn = %v; want it refused naming the session store's login and %q", tc.name, err, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), "two-line-password") {
			t.Errorf("%s: the refusal holds the file's login: %v", tc.name, err)
		}
		if _, started := g.launcherStart(spec.Claim, spec.Generation); started {
			t.Errorf("%s: the role was sent a start", tc.name)
		}
	}
}

// INFRA-9495 R3: the session store's login appears in no log line of the runtime across starts and
// a refused start, and a start frame printed by fmt or slog shows it only as [redacted]. The
// controls: a runtime that logs the login it sends, and a Secret that fmt prints.
func TestTheSessionLoginIsInNoLogOfTheRuntime(t *testing.T) {
	t.Parallel()
	logs := &lockedLog{}
	g := newRig(t, func(o *Options) {
		o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	spec := g.spec(testIssue, claim.RoleTester, 1)
	if _, err := g.r.Spawn(g.ctx, spec); err != nil {
		t.Fatal(err)
	}
	start, ok := g.launcherStart(spec.Claim, 1)
	if !ok || string(start.SessionDSN) != testSessionLogin {
		t.Fatalf("the start carries the login %t (sent %t); want it sent, so the checks below see it", string(start.SessionDSN) == testSessionLogin, ok)
	}
	if err := os.WriteFile(g.actors.DaemonDSNFile, []byte(testSessionLogin+"\nsecond"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 2)); err == nil {
		t.Fatal("a start with a login file of two lines was not refused")
	}
	printed := &bytes.Buffer{}
	slog.New(slog.NewTextHandler(printed, nil)).Info("start", "frame", start, "login", start.SessionDSN)
	fmt.Fprintf(printed, "%v %+v %#v %s %q", start, start, start, start.SessionDSN, start.SessionDSN)
	for what, text := range map[string]string{"the runtime's log": logs.String(), "the start printed by fmt and slog": printed.String()} {
		if strings.Contains(text, "rig-session-password") {
			t.Errorf("%s holds the session store's login's password: %s", what, text)
		}
	}
	if !strings.Contains(printed.String(), "[redacted]") {
		t.Errorf("the start printed by fmt and slog shows no [redacted] login: %s", printed.String())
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
