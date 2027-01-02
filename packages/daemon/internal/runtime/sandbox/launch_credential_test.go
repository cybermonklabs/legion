package sandbox

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	waitLine      = "sandbox runtime: the start waits for its slot's gh files to hold its credential"
	keptWriteLine = "sandbox runtime: a launch wrote its slot's github credential"
)

func namedAppBundle(lease string) appauth.RoleCredential {
	return func(_ context.Context, _ string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		app, err := appauth.AppRoleFor(role, appauth.Planned{})
		if err != nil {
			return ghconfig.Bundle{}, err
		}
		owner := strings.ToLower(repo.Owner())
		token := "ghs_" + string(app) + "_" + lease
		return ghconfig.Bundle{Default: owner, Dirs: map[string]ghconfig.Rendered{
			"acme": ghconfig.Render(token+"_read", string(app), staticCredentialExpiry),
			owner:  ghconfig.Render(token, string(app), staticCredentialExpiry),
		}}, nil
	}
}

func checkCredentialStart(t *testing.T, g *rig, name string, token claim.Token, generation uint64, hostsToken string) {
	t.Helper()
	start := lastStart(t, g, token)
	got := start.GitHubCredential
	if start.Generation != generation || got == nil || got.HostsFile != "sjawhar/hosts.yml" || got.TokenDigest != shimwire.GitHubTokenDigest(hostsToken) {
		t.Fatalf("generation %d names %+v, want generation %d and the slot token's digest", start.Generation, got, generation)
	}
	if wait := time.Duration(got.WaitMs) * time.Millisecond; wait <= 0 || wait > g.r.startBound(g.sandbox(name)) {
		t.Errorf("credential wait = %s, want a positive wait within the launch bound", wait)
	}
}

func TestALaunchIntoAKeptPodWritesItsSlotsCredentialAtOnce(t *testing.T) {
	t.Parallel()
	logs := &lockedLog{}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Log = slog.New(slog.NewTextHandler(logs, nil))
		o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
	}))
	root := g.spawn(rootSpec(t))
	if got := lastStart(t, g, rootToken).GitHubCredential; got != nil {
		t.Fatalf("the start that built the pod named %+v, want no wait", got)
	}
	name := root.Sandbox.Name
	slot := roleSecretName(name, claim.RoleTester)
	editSecret(g, slot, func(s *corev1.Secret) {
		s.Data[GitHubHostsKey("sjawhar")] = []byte(ghconfig.Hosts("ghs_stale"))
	})
	g.clearActions()
	spec := workerSpec(t)
	before := len(g.sent(spec.Claim))
	if loc := g.spawn(spec); loc.Sandbox.PodUID != root.Sandbox.PodUID {
		t.Fatalf("the launch started in pod %s, want %s", loc.Sandbox.PodUID, root.Sandbox.PodUID)
	}
	const token = "ghs_review_current"
	if got := slotHostsToken(t, g, name, spec.Role); got != token {
		t.Fatalf("the slot holds %q after launch, want %q", got, token)
	}
	if updates := secretUpdates(g.writes()); !slices.Equal(updates, []string{slot}) {
		t.Fatalf("the launch updated %v, want only %s", updates, slot)
	}
	if got := g.secret(slot).Annotations[launchedRoleAnnotation]; got != launchedRecord(spec.Generation, spec.Role) {
		t.Errorf("launch record = %q, want generation %d and role %s", got, spec.Generation, spec.Role)
	}
	checkCredentialStart(t, g, name, spec.Claim, spec.Generation, token)
	frames := g.sent(spec.Claim)[before:]
	start := slices.IndexFunc(frames, func(frame shimwire.Frame) bool {
		command, ok := frame.(shimwire.LauncherStart)
		return ok && command.Generation == spec.Generation
	})
	if start < 0 {
		t.Fatal("the kept pod's launcher received no start")
	}
	replays := 0
	for i, frame := range frames {
		replay, ok := frame.(shimwire.LauncherRefreshGitHub)
		if !ok {
			continue
		}
		replays++
		if i >= start {
			t.Fatalf("the credential update at frame %d must precede start at frame %d", i, start)
		}
		if got, err := ghconfig.TokenFromHosts([]byte(replay.GH["sjawhar/hosts.yml"])); err != nil || got != token {
			t.Fatalf("the tester update does not carry the new GitHub token: %v", err)
		}
	}
	if replays != 1 {
		t.Fatalf("the kept pod's launcher received %d credential updates, want one before start", replays)
	}
	if lines := linesHolding(logs.String(), waitLine); len(lines) != 1 || !strings.Contains(lines[0], "slot=tester") || !strings.Contains(lines[0], "app=review") {
		t.Fatalf("wait lines = %q, want one naming the tester slot and review App", lines)
	}
	g.clearActions()
	spec.Generation++
	g.spawn(spec)
	if updates := secretUpdates(g.writes()); len(updates) != 0 {
		t.Errorf("the unchanged credential caused Secret updates: %v", updates)
	}
	checkCredentialStart(t, g, name, spec.Claim, spec.Generation, token)
	if lines := linesHolding(logs.String(), waitLine); len(lines) != 1 {
		t.Errorf("the unchanged credential caused a second wait log: %q", lines)
	}

	editSecret(g, slot, func(s *corev1.Secret) {
		s.Data[GitHubHostsKey("sjawhar")] = []byte(ghconfig.Hosts("ghs_review_previous"))
	})
	spec.Generation++
	g.spawn(spec)
	checkCredentialStart(t, g, name, spec.Claim, spec.Generation, token)
	if lines := linesHolding(logs.String(), waitLine); len(lines) != 2 || !strings.Contains(lines[1], "app=review") {
		t.Errorf("the changed token of the same App logged %q, want a second wait for review", lines)
	}
}

func TestALaunchOfAReroledClaimWritesItsSlotsCredentialAtOnce(t *testing.T) {
	t.Parallel()
	logs := &lockedLog{}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Log = slog.New(slog.NewTextHandler(logs, nil))
		o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
	}))
	root := g.spawn(rootSpec(t))
	if got := lastStart(t, g, rootToken).GitHubCredential; got != nil {
		t.Fatalf("the start that built the pod named %+v, want no wait", got)
	}
	name := root.Sandbox.Name
	spec := reroledSpec(t)
	slot := roleSecretName(name, claim.RoleImplementer)
	g.clearActions()
	if loc := g.spawn(spec); loc.Sandbox.PodUID != root.Sandbox.PodUID {
		t.Fatalf("the launch started in pod %s, want %s", loc.Sandbox.PodUID, root.Sandbox.PodUID)
	}
	const token = "ghs_review_current"
	if got := slotHostsToken(t, g, name, claim.RoleImplementer); got != token {
		t.Fatalf("the implementer slot holds %q after launch, want %q", got, token)
	}
	if updates := secretUpdates(g.writes()); !slices.Equal(updates, []string{slot}) {
		t.Fatalf("the launch updated %v, want only %s", updates, slot)
	}
	waits := func() []string { return linesHolding(logs.String(), waitLine) }
	checkCredentialStart(t, g, name, spec.Claim, spec.Generation, token)
	if lines := waits(); len(lines) != 1 || !strings.Contains(lines[0], "slot=implementer") || !strings.Contains(lines[0], "app=review") {
		t.Fatalf("wait lines = %q, want one naming the implementer slot and review App", lines)
	}
	writes := func() []string { return linesHolding(logs.String(), keptWriteLine) }
	writesAfterLaunch := writes()
	if len(writesAfterLaunch) != 1 || !strings.Contains(writesAfterLaunch[0], "slot=implementer") ||
		!strings.Contains(writesAfterLaunch[0], "role=tester") || !strings.Contains(writesAfterLaunch[0], "app=review") {
		t.Fatalf("credential writes = %q, want one for the implementer slot running as tester with the review App", writesAfterLaunch)
	}

	g.clearActions()
	spec.Generation++
	g.spawn(spec)
	if updates := secretUpdates(g.writes()); len(updates) != 0 {
		t.Errorf("the unchanged credential caused Secret updates: %v", updates)
	}
	checkCredentialStart(t, g, name, spec.Claim, spec.Generation, token)
	if lines := waits(); len(lines) != 1 {
		t.Fatalf("the unchanged credential caused a second wait log: %q", lines)
	}

	refreshed := testSpec(t, "legion-legion-legion-208-planner", claim.RoleTester, testTree)
	editSecret(g, roleSecretName(name, claim.RolePlanner), func(s *corev1.Secret) {
		s.Data[GitHubHostsKey("sjawhar")] = []byte(ghconfig.Hosts("ghs_stale"))
	})
	g.store.mu.Lock()
	g.store.claims = append(g.store.claims, supervise.Claim{Token: refreshed.Claim, Project: testProject, Tree: testTree, Issue: testTree, Role: refreshed.Role})
	g.store.mu.Unlock()
	g.r.refreshGitHubCredentials(g.ctx)
	if got := slotHostsToken(t, g, name, claim.RolePlanner); got != token {
		t.Fatalf("the planner slot holds %q after the refresh, want %q", got, token)
	}
	g.spawn(refreshed)
	checkCredentialStart(t, g, name, refreshed.Claim, refreshed.Generation, token)
	if lines := waits(); len(lines) != 1 {
		t.Fatalf("wait lines after the refresher's write = %q, want no additional wait log", lines)
	}
	if lines := writes(); !slices.Equal(lines, writesAfterLaunch) {
		t.Fatalf("launches with a current credential logged %q, want only %q", lines, writesAfterLaunch)
	}
}

func TestIdleKeptSlotDoesNotInheritThePreviousRolesGitHubAccess(t *testing.T) {
	t.Parallel()
	for _, adopted := range []bool{false, true} {
		layout := "projected"
		if adopted {
			layout = "adopted"
		}
		for _, legacy := range []bool{false, true} {
			peer := "file_verification"
			if legacy {
				peer = "default_token_only"
			}
			t.Run(layout+"/"+peer, func(t *testing.T) {
				t.Parallel()
				checkIdleKeptSlotGitHub(t, adopted, legacy)
			})
		}
	}
}

func checkIdleKeptSlotGitHub(t *testing.T, adopted, legacy bool) {
	t.Helper()
	selection := filepath.Join(t.TempDir(), "harnesses.json")
	if err := os.WriteFile(selection, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	options := withOptions(func(o *Options) {
		o.Pod.Env = map[string]string{harnessConfigFile: selection}
		o.GitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			bundle, err := namedAppBundle("current")(ctx, issue, claim.RoleImplementer, repo)
			target := "acme/new"
			if role == claim.RoleTester {
				delete(bundle.Dirs, "acme")
				target = "sjawhar/new"
			}
			bundle.Pairs = []ghrepo.Rename{ghrepo.MustRename("example/old", target)}
			return bundle, err
		})
	})
	var g *rig
	var guest string
	if adopted {
		g = newWarmRig(t, 1, options)
		guest = g.awaitReadyGuests(1)[0].Name
	} else {
		g = newRig(t, nil, options)
	}
	g.spawn(rootSpec(t))
	old := g.spawn(testSpec(t, implementerToken, claim.RoleImplementer, testTree))
	if adopted && old.Sandbox.Name != guest {
		t.Fatal("the incumbent did not start in the adopted warm pod")
	}
	slot := roleSecretName(old.Sandbox.Name, claim.RoleImplementer)
	before := g.secret(slot).DeepCopy()
	for owner, want := range map[string]string{"sjawhar": "ghs_implement_current", "acme": "ghs_implement_current_read"} {
		if got, err := ghconfig.TokenFromHosts(before.Data[GitHubHostsKey(owner)]); err != nil || got != want {
			t.Fatalf("incumbent did not have the expected credential for %s", owner)
		}
	}
	process := exec.CommandContext(g.ctx, "/bin/cat")
	stdin, err := process.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	serving := launcherFirstState(old.Sandbox.Generation)
	serving.Child.PID = process.Process.Pid
	g.connectWithState(old.Claim, serving)
	_ = stdin.Close()
	if err := process.Wait(); err != nil {
		t.Fatalf("the incumbent did not exit normally: %v", err)
	}
	if err := os.WriteFile(selection, []byte(`{"LEGION_HARNESS_OMP_VERSION":"1.2.3","LEGION_HARNESS_OMP_SHA256":"`+strings.Repeat("a", 64)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	g.prepareHarness = func(_ string, command shimwire.LauncherPrepareHarness) shimwire.LauncherPrepareHarnessResult {
		return shimwire.LauncherPrepareHarnessResult{ID: command.ID, OK: true, Harness: command.Harness}
	}
	g.legacyGitHubHandoff = legacy
	g.connectWithState(old.Claim, shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: old.Sandbox.Generation}})
	spec := reroledSpec(t)
	spec.Generation = old.Sandbox.Generation + 1
	from, adoptions := len(g.sent(spec.Claim)), len(g.adoptionsOf(old.Sandbox.Name))
	loc, err := g.r.Spawn(g.ctx, spec)
	var start *shimwire.LauncherStart
	var delivered map[string]string
	for _, frame := range g.sent(spec.Claim)[from:] {
		switch frame := frame.(type) {
		case shimwire.LauncherStop, shimwire.LauncherCredentialReady:
			t.Errorf("an idle reuse sent %T", frame)
		case shimwire.LauncherRefreshGitHub:
			if start == nil {
				delivered = frame.GH
			}
		case shimwire.LauncherStart:
			if start != nil {
				t.Fatal("the idle reuse sent two starts")
			}
			start = &frame
		}
	}
	if legacy {
		if err == nil || start != nil {
			t.Fatalf("an older peer lacking full file verification received the narrower role's start: %v", err)
		}
		return
	}
	if err != nil || loc.Sandbox == nil || loc.Sandbox.PodUID != old.Sandbox.PodUID || start == nil {
		t.Fatalf("the narrower role did not start in its authenticated idle slot: %v", err)
	}
	if adopted {
		updates := g.adoptionsOf(old.Sandbox.Name)[adoptions:]
		if len(updates) == 0 {
			t.Fatal("the narrower role received no warm adoption")
		}
		if len(updates) != 1 {
			t.Errorf("got %d credential adoptions for the narrower launch, want one", len(updates))
		}
		delivered = updates[len(updates)-1].Roles[string(claim.RoleImplementer)].GH
	}
	after := g.secret(slot)
	if !slices.Equal(after.Data[GitHubHostsKey("sjawhar")], before.Data[GitHubHostsKey("sjawhar")]) {
		t.Fatal("the test must keep the default credential unchanged")
	}
	for _, file := range []string{"acme/hosts.yml", "acme/config.yml"} {
		body, deliveredFile := delivered[file]
		if !deliveredFile || body != "" {
			t.Errorf("the narrower role received the incumbent's %s after its natural exit", file)
		}
	}
	const routing = "example/old sjawhar/new\n"
	if delivered[ghconfig.PairsFile] != routing {
		t.Error("the narrower role did not receive the changed repository routing")
	}
	want := shimwire.GitHubFileDigests(map[string]string{
		"sjawhar/hosts.yml":              string(before.Data[GitHubHostsKey("sjawhar")]),
		"sjawhar/config.yml":             string(before.Data[GitHubConfigKey("sjawhar")]),
		"acme/hosts.yml":                 "",
		"acme/config.yml":                "",
		ghconfig.PairsFile:               routing,
		ghconfig.PrepushRepositoriesFile: string(before.Data[PrepushRepositoriesKey]),
	})
	if credential := start.GitHubCredential; start.Replace != nil || start.AwaitCredential || credential == nil ||
		credential.AfterStop || credential.TokenDigest != shimwire.GitHubTokenDigest("ghs_implement_current") ||
		!maps.Equal(credential.FileDigests, want) {
		t.Error("the idle start did not require readback of the complete narrowed credential before execution")
	}
}

func TestPreparedRoleChangeGatesGitHubAccessOnRetirement(t *testing.T) {
	t.Parallel()
	for _, adopted := range []bool{false, true} {
		layout := "projected"
		if adopted {
			layout = "adopted"
		}
		for _, outcome := range []string{"preserved", "confirmed", "secondary_removed", "denied_after_stop", "old_peer", "different_launcher", "refused_recovery"} {
			t.Run(layout+"/"+outcome, func(t *testing.T) {
				t.Parallel()
				checkPreparedRoleChangeGitHubAccess(t, adopted, outcome)
			})
		}
	}
}

func checkPreparedRoleChangeGitHubAccess(t *testing.T, adopted bool, outcome string) {
	t.Helper()
	selection := filepath.Join(t.TempDir(), "harnesses.json")
	if err := os.WriteFile(selection, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	var rotated atomic.Bool
	narrow := outcome == "secondary_removed"
	confirmed := outcome == "confirmed" || narrow
	options := withOptions(func(o *Options) {
		o.Pod.Env = map[string]string{harnessConfigFile: selection}
		o.GitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			lease := "current"
			if rotated.Load() {
				lease = "rotated"
			}
			bundle, err := namedAppBundle(lease)(ctx, issue, role, repo)
			if narrow && role == claim.RoleTester {
				delete(bundle.Dirs, "acme")
			}
			return bundle, err
		})
	})
	var g *rig
	var guest string
	if adopted {
		g = newWarmRig(t, 1, options)
		guest = g.awaitReadyGuests(1)[0].Name
	} else {
		g = newRig(t, nil, options)
	}
	g.spawn(rootSpec(t))
	serving := testSpec(t, implementerToken, claim.RoleImplementer, testTree)
	old := g.spawn(serving)
	if adopted && old.Sandbox.Name != guest {
		t.Fatal("the serving generation did not start in the adopted warm pod")
	}
	slot := roleSecretName(old.Sandbox.Name, claim.RoleImplementer)
	before := g.secret(slot).DeepCopy()
	if generation, role, ok := readLaunched(before.Annotations[launchedRoleAnnotation]); !ok || role != claim.RoleImplementer || generation != old.Sandbox.Generation {
		t.Fatal("the fixture must begin with an authenticated implementer generation")
	}
	const hosts = "sjawhar/hosts.yml"
	const secondaryHosts = "acme/hosts.yml"
	dir := t.TempDir()
	path := filepath.Join(dir, hosts)
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, before.Data[GitHubHostsKey("sjawhar")], 0o600); err != nil {
		t.Fatal(err)
	}
	secondary := filepath.Join(dir, secondaryHosts)
	if narrow {
		if err := os.Mkdir(filepath.Dir(secondary), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(secondary, before.Data[GitHubHostsKey("acme")], 0o600); err != nil {
			t.Fatal(err)
		}
	}
	privateWrite := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.Header.Get("Authorization") {
		case "Bearer " + "ghs_implement_current", "Bearer " + "ghs_implement_rotated", "Bearer " + "ghs_implement_current_read":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer privateWrite.Close()
	accessOn := func(file string) int {
		t.Helper()
		token, err := ghconfig.DirToken(filepath.Dir(file))
		if err != nil {
			return http.StatusForbidden
		}
		req, err := http.NewRequestWithContext(g.ctx, http.MethodPut, privateWrite.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		response, err := privateWrite.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		return response.StatusCode
	}
	access := func() int { return accessOn(path) }
	if narrow && accessOn(secondary) != http.StatusNoContent {
		t.Fatal("the fixture must exercise the incumbent's working secondary credential")
	}
	if access() != http.StatusNoContent {
		t.Fatal("the incumbent cannot exercise the fixture's implementer access before the attempted launch")
	}
	g.preserveReplacement = outcome == "preserved"
	g.legacyGitHubHandoff = outcome == "old_peer"
	g.prepareHarness = func(_ string, command shimwire.LauncherPrepareHarness) shimwire.LauncherPrepareHarnessResult {
		return shimwire.LauncherPrepareHarnessResult{ID: command.ID, OK: true, Harness: command.Harness}
	}
	if err := os.WriteFile(selection, []byte(`{"LEGION_HARNESS_OMP_VERSION":"1.2.3","LEGION_HARNESS_OMP_SHA256":"`+strings.Repeat("a", 64)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r := g.r
	g.connectRunning(old.Claim, old.Sandbox.Generation)
	spec := reroledSpec(t)
	spec.Generation, spec.ResumeSessionFile = old.Sandbox.Generation+1, resumeSession
	frames := len(g.sent(spec.Claim))
	adoptions := len(g.adoptionsOf(old.Sandbox.Name))
	use := func(files map[string]string) {
		t.Helper()
		if body, ok := files[hosts]; ok {
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if body, ok := files[secondaryHosts]; narrow && ok {
			if err := os.WriteFile(secondary, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	applyFiles := func() {
		t.Helper()
		for _, frame := range g.sent(spec.Claim)[frames:] {
			switch frame := frame.(type) {
			case shimwire.LauncherRefreshGitHub:
				use(frame.GH)
			case shimwire.LauncherCredentialReady:
				if frame.GitHub != nil {
					use(frame.GitHub.Files)
				}
			}
		}
		for _, frame := range g.adoptionsOf(old.Sandbox.Name)[adoptions:] {
			use(frame.Roles[string(claim.RoleImplementer)].GH)
		}
	}
	secretUntouched := func() bool {
		after := g.secret(slot)
		return maps.EqualFunc(before.Data, after.Data, slices.Equal) && before.Annotations[launchedRoleAnnotation] == after.Annotations[launchedRoleAnnotation]
	}
	ctx := g.ctx
	var callbacks int
	if outcome == "different_launcher" {
		apply, discard, err := r.PrepareHarnessStart(ctx, old, spec.Generation, func(context.Context) (runtime.Backend, error) { return runtime.BackendOmp, nil })
		if err != nil {
			t.Fatal(err)
		}
		if discard == nil {
			t.Fatal("the serving launcher did not prepare the candidate")
		}
		defer discard()
		ctx = apply(ctx)
		g.connectWithIdentity(old.Claim, launcherFirstState(old.Sandbox.Generation), "successor")
	}
	if outcome == "refused_recovery" {
		g.connect(old.Claim)
		harness := shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.3", SHA256: strings.Repeat("a", 64)}
		ctx = runtime.WithHarnessRecovery(ctx, &runtime.HarnessStartRecovery{LauncherID: "test-" + string(old.Claim), Claim: old.Claim,
			PodUID: old.Sandbox.PodUID, FailedGeneration: spec.Generation,
			Receipt: shimwire.LauncherHarnessRecovery{ID: "retained", StoppedGeneration: old.Sandbox.Generation, Harness: harness}})
		spec.Generation++
	}
	if outcome != "preserved" {
		ctx = runtime.WithHarnessCredential(ctx, func(commit context.Context) error {
			callbacks++
			applyFiles()
			if !secretUntouched() || access() != http.StatusNoContent {
				t.Error("the handoff changed the serving credential before its retirement callback")
			}
			if _, hasDeadline := commit.Deadline(); !hasDeadline {
				t.Error("the retirement publication does not share the bounded start deadline")
			}
			if outcome == "denied_after_stop" {
				return errors.New("fixture did not publish the boot credential")
			}
			return nil
		})
	}
	var loc runtime.Locator
	var err error
	if confirmed {
		gate := make(chan struct{})
		release := sync.OnceFunc(func() { close(gate) })
		defer release()
		g.commandsMu.Lock()
		g.holdStart = gate
		g.commandsMu.Unlock()
		done := make(chan error, 1)
		go func() {
			var startErr error
			loc, startErr = r.Resume(ctx, &old, spec)
			done <- startErr
		}()
		g.eventually("the candidate start to reach the launcher while its incumbent is serving", func() bool {
			return slices.ContainsFunc(g.sent(spec.Claim)[frames:], func(frame shimwire.Frame) bool {
				start, ok := frame.(shimwire.LauncherStart)
				return ok && start.Generation == spec.Generation
			})
		})
		rotated.Store(true)
		r.refreshGitHubCredentials(ctx)
		r.pushAdoptions(ctx)
		applyFiles()
		if !secretUntouched() || access() != http.StatusNoContent || narrow && accessOn(secondary) != http.StatusNoContent {
			t.Error("a concurrent refresh or adoption displaced the running implementer")
		}
		release()
		err = testwait.Receive(t, "the prepared role change", done)
	} else {
		loc, err = r.Resume(ctx, &old, spec)
	}
	applyFiles()
	sent := g.sent(spec.Claim)[frames:]
	var starts, grants int
	for _, frame := range sent {
		switch frame := frame.(type) {
		case shimwire.LauncherRefreshGitHub:
			t.Error("the candidate sent a separate GitHub refresh before its start")
		case shimwire.LauncherStart:
			starts++
			credential := frame.GitHubCredential
			if frame.Replace == nil || frame.Replace.Generation != old.Sandbox.Generation || !frame.AwaitCredential ||
				credential == nil || !credential.AfterStop ||
				credential.TokenDigest != shimwire.GitHubTokenDigest("ghs_review_current") || credential.WaitMs <= 0 {
				t.Error("the prepared start did not require the candidate's bounded post-retirement credential")
			}
		case shimwire.LauncherCredentialReady:
			grants++
			if frame.Ready != confirmed || (frame.GitHub != nil) != (!adopted && frame.Ready) {
				t.Error("retirement resumed with an unexpected GitHub grant")
			}
		}
	}
	if confirmed {
		if err != nil || loc.Sandbox == nil || loc.Sandbox.PodUID != old.Sandbox.PodUID {
			t.Fatalf("the confirmed replacement did not start on the same pod: %v", err)
		}
		if starts != 1 || grants != 1 || callbacks != 1 {
			t.Fatalf("want one start, retirement callback and grant, got %d, %d and %d", starts, callbacks, grants)
		}
		after := g.secret(slot)
		if generation, role, ok := readLaunched(after.Annotations[launchedRoleAnnotation]); !ok || role != claim.RoleTester || generation != spec.Generation {
			t.Error("the acknowledged launch did not record the candidate role and generation")
		}
		if token, err := ghconfig.DirToken(filepath.Dir(path)); err != nil || token != "ghs_review_current" || access() != http.StatusForbidden {
			t.Error("the new role did not receive the review App's lease after retirement")
		}
		if narrow {
			_, err := ghconfig.TokenFromHosts(after.Data[GitHubHostsKey("acme")])
			if err == nil || accessOn(secondary) != http.StatusForbidden {
				t.Error("the replacement inherited the incumbent's secondary GitHub access")
			}
		}
		r.refreshGitHubCredentials(ctx)
		if token, err := ghconfig.TokenFromHosts(g.secret(slot).Data[GitHubHostsKey("sjawhar")]); err != nil || token != "ghs_review_rotated" {
			t.Error("after retirement the slot refreshed the wrong role")
		}
		return
	}
	if err == nil || loc.Sandbox != nil || !secretUntouched() || access() != http.StatusNoContent {
		t.Error("the refused launch or handoff republished the serving generation's GitHub access")
	}
	switch outcome {
	case "preserved":
		var preserved *runtime.HarnessStartPreserved
		state, connected := r.launchers.State(old.Claim, old.Sandbox.PodUID)
		if !errors.As(err, &preserved) || !connected || state.Child == nil || state.Child.Generation != old.Sandbox.Generation || starts != 1 || grants != 0 {
			t.Fatalf("the active generation was not proven preserved: %v", err)
		}
	case "denied_after_stop":
		if callbacks != 1 || starts != 1 || grants != 1 {
			t.Fatalf("the denied handoff did not stop at its only retirement grant: %d, %d, %d", callbacks, starts, grants)
		}
	default:
		if starts != 0 || callbacks != 0 || grants != 0 || (outcome != "old_peer" && !errors.Is(err, runtime.ErrHarnessUnconfirmed)) {
			t.Fatal("an older or different launcher received a start or a credential grant")
		}
	}
	rotated.Store(true)
	r.refreshGitHubCredentials(ctx)
	if token, err := ghconfig.TokenFromHosts(g.secret(slot).Data[GitHubHostsKey("sjawhar")]); err != nil || token != "ghs_implement_rotated" {
		t.Error("after a refusal the slot refreshed the wrong role or retained the launch's lock")
	}
}

func TestPreparedControllerRefusesRoutingChangesOnDefaultTokenOnlyLauncher(t *testing.T) {
	t.Parallel()
	selection := filepath.Join(t.TempDir(), "harnesses.json")
	if err := os.WriteFile(selection, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Pod.Env = map[string]string{harnessConfigFile: selection}
	}))
	spec := controllerSpec(t)
	old := g.spawn(spec)
	role := roleSecretName(old.Sandbox.Name, claim.RoleController)
	before := g.secret(role).DeepCopy()
	if len(before.Data[GitHubHostsKey("sjawhar")]) == 0 {
		t.Fatal("the controller fixture has no default credential")
	}
	layout, found := ghProjectionOf(g.pod(old.Sandbox.Name), claim.RoleController)
	if !found || !layout.secret || layout.shared {
		t.Fatal("the controller fixture needs a dedicated Secret mount")
	}
	if err := os.WriteFile(selection, []byte(`{"LEGION_HARNESS_OMP_VERSION":"1.2.3","LEGION_HARNESS_OMP_SHA256":"`+strings.Repeat("a", 64)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	g.legacyGitHubHandoff = true
	g.prepareHarness = func(_ string, command shimwire.LauncherPrepareHarness) shimwire.LauncherPrepareHarnessResult {
		return shimwire.LauncherPrepareHarnessResult{ID: command.ID, OK: true, Harness: command.Harness}
	}
	r := secondRuntime(t, g, func(o *Options) {
		o.Pod.Env = map[string]string{harnessConfigFile: selection}
		o.PrepushRepositories = []string{"https://github.com/example/repository.git"}
	})()
	g.connectRunning(controllerToken, old.Sandbox.Generation)
	started := len(g.sent(controllerToken))
	if r.prepushRepositories == string(before.Data[PrepushRepositoriesKey]) {
		t.Fatal("the controller fixture did not change its routing files")
	}
	published := 0
	ctx := runtime.WithHarnessCredential(g.ctx, func(context.Context) error { published++; return nil })
	spec.Generation++
	spec.ResumeSessionFile = controllerSession
	_, err := r.Resume(ctx, &old, spec)
	if !slices.ContainsFunc(g.sent(controllerToken)[started:], func(frame shimwire.Frame) bool {
		_, ok := frame.(shimwire.LauncherPrepareHarness)
		return ok
	}) {
		t.Fatalf("the routing-only candidate did not reach preparation: %v", err)
	}
	writes := slices.ContainsFunc(g.sent(controllerToken)[started:], func(frame shimwire.Frame) bool {
		switch frame.(type) {
		case shimwire.LauncherStart, shimwire.LauncherStop, shimwire.LauncherCredentialReady, shimwire.LauncherRefreshGitHub:
			return true
		default:
			return false
		}
	})
	state, connected := r.launchers.State(controllerToken, old.Sandbox.PodUID)
	after := g.secret(role)
	if err == nil || writes || published != 0 || !connected || state.Child == nil || state.Child.Generation != old.Sandbox.Generation ||
		!maps.EqualFunc(before.Data, after.Data, slices.Equal) {
		t.Fatalf("a routing change reached a default-token-only launcher: wrote=%t published=%d preserved=%t refused=%t",
			writes, published, connected && state.Child != nil && state.Child.Generation == old.Sandbox.Generation, err != nil)
	}
}

func TestPreparedReplacementDeliversARefreshThatOnlyReachedTheSecret(t *testing.T) {
	t.Parallel()
	for _, layout := range []string{"projected", "adopted"} {
		for _, change := range []string{"default", "secondary", "routing"} {
			for _, legacy := range []bool{false, true} {
				name := layout + "/" + change
				if legacy {
					name += "/older_peer"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					checkPreparedRefreshDelivery(t, layout == "adopted", legacy, change)
				})
			}
		}
	}
}

func checkPreparedRefreshDelivery(t *testing.T, adopted, legacy bool, change string) {
	t.Helper()
	selection := filepath.Join(t.TempDir(), "harnesses.json")
	if err := os.WriteFile(selection, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	var refreshed atomic.Bool
	options := withOptions(func(o *Options) {
		o.Pod.Env = map[string]string{harnessConfigFile: selection}
		o.GitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			bundle, err := namedAppBundle("before")(ctx, issue, role, repo)
			if err == nil && refreshed.Load() {
				switch change {
				case "default":
					bundle.Dirs["sjawhar"] = ghconfig.Render("ghs_refreshed_primary", "review", staticCredentialExpiry)
				case "secondary":
					bundle.Dirs["acme"] = ghconfig.Render("ghs_refreshed_secondary", "review", staticCredentialExpiry)
				case "routing":
					bundle.Pairs = []ghrepo.Rename{ghrepo.MustRename("example/old", "acme/new")}
				}
			}
			return bundle, err
		})
	})
	var g *rig
	if adopted {
		g = newWarmRig(t, 1, options)
		g.awaitReadyGuests(1)
	} else {
		g = newRig(t, nil, options)
	}
	root := g.spawn(rootSpec(t))
	spec := workerSpec(t)
	old := g.spawn(spec)
	if old.Sandbox.PodUID != root.Sandbox.PodUID || adopted != poolGuestSpec(g.pod(old.Sandbox.Name).Spec) {
		t.Fatal("the serving generation did not start in the requested layout")
	}
	key := roleSecretName(old.Sandbox.Name, claim.RoleTester)
	before := g.secret(key).DeepCopy()
	var changedKey, path, expected string
	switch change {
	case "default":
		changedKey, path, expected = GitHubHostsKey("sjawhar"), "sjawhar/hosts.yml", ghconfig.Hosts("ghs_refreshed_primary")
	case "secondary":
		changedKey, path, expected = GitHubHostsKey("acme"), "acme/hosts.yml", ghconfig.Hosts("ghs_refreshed_secondary")
	case "routing":
		changedKey, path, expected = GitHubPairsKey, ghconfig.PairsFile, "example/old acme/new\n"
	}
	if _, exists := before.Data[changedKey]; !exists {
		t.Fatal("the incumbent does not have the file this fixture rotates")
	}
	g.legacyGitHubHandoff = legacy
	g.prepareHarness = func(_ string, cmd shimwire.LauncherPrepareHarness) shimwire.LauncherPrepareHarnessResult {
		return shimwire.LauncherPrepareHarnessResult{ID: cmd.ID, OK: true, Harness: cmd.Harness}
	}
	g.connectRunning(old.Claim, old.Sandbox.Generation)
	frames, adoptions := len(g.sent(spec.Claim)), len(g.adoptionsOf(old.Sandbox.Name))
	refreshed.Store(true)
	g.r.refreshGitHubCredentials(g.ctx)
	current := g.secret(key).DeepCopy()
	if string(current.Data[changedKey]) != expected || slices.Equal(before.Data[changedKey], current.Data[changedKey]) ||
		(change != "default" && !slices.Equal(before.Data[GitHubHostsKey("sjawhar")], current.Data[GitHubHostsKey("sjawhar")])) {
		t.Fatal("the Secret-only refresh did not create the intended file mismatch")
	}
	if err := os.WriteFile(selection, []byte(`{"LEGION_HARNESS_OMP_VERSION":"1.2.3","LEGION_HARNESS_OMP_SHA256":"`+strings.Repeat("a", 64)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	spec.Generation, spec.ResumeSessionFile = old.Sandbox.Generation+1, resumeSession
	var callback int
	ctx := runtime.WithHarnessCredential(g.ctx, func(context.Context) error {
		callback++
		return nil
	})
	var loc runtime.Locator
	var err error
	if legacy {
		loc, err = g.r.Resume(ctx, &old, spec)
	} else {
		gate := make(chan struct{})
		release := sync.OnceFunc(func() { close(gate) })
		defer release()
		g.commandsMu.Lock()
		g.holdStart = gate
		g.commandsMu.Unlock()
		done := make(chan error, 1)
		go func() {
			var startErr error
			loc, startErr = g.r.Resume(ctx, &old, spec)
			done <- startErr
		}()
		g.eventually("the prepared replacement to fence its slot", func() bool {
			return slices.ContainsFunc(g.sent(spec.Claim)[frames:], func(frame shimwire.Frame) bool {
				s, ok := frame.(shimwire.LauncherStart)
				return ok && s.Generation == spec.Generation
			})
		})
		g.r.pushAdoptions(g.ctx)
		if len(g.adoptionsOf(old.Sandbox.Name)) != adoptions {
			t.Fatal("the adopted pod delivered refreshed files before retirement")
		}
		release()
		err = testwait.Receive(t, "the prepared refresh handoff", done)
	}
	var starts, grants int
	var file string
	for _, frame := range g.sent(spec.Claim)[frames:] {
		switch frame := frame.(type) {
		case shimwire.LauncherStart:
			starts++
		case shimwire.LauncherRefreshGitHub:
			t.Fatal("the fenced projected slot received a standalone file write")
		case shimwire.LauncherCredentialReady:
			grants++
			if frame.GitHub != nil {
				file = frame.GitHub.Files[path]
			}
		}
	}
	for _, frame := range g.adoptionsOf(old.Sandbox.Name)[adoptions:] {
		file = frame.Roles[string(claim.RoleTester)].GH[path]
	}
	if legacy {
		state, connected := g.r.launchers.State(old.Claim, old.Sandbox.PodUID)
		if err == nil || starts != 0 || grants != 0 || callback != 0 || file != "" || !connected ||
			state.Child == nil || state.Child.Generation != old.Sandbox.Generation {
			t.Fatalf("unverified live files reached an older launcher's start: started=%d granted=%d published=%d refused=%t", starts, grants, callback, err != nil)
		}
	} else if err != nil || loc.Sandbox == nil || loc.Sandbox.PodUID != old.Sandbox.PodUID ||
		starts != 1 || grants != 1 || callback != 1 || file != expected {
		t.Fatalf("the Secret-only refresh did not reach the replacement: started=%d granted=%d published=%d file-delivered=%t error=%v",
			starts, grants, callback, file == expected, err)
	}
	if after := g.secret(key); !maps.EqualFunc(current.Data, after.Data, slices.Equal) ||
		after.Annotations[launchedRoleAnnotation] != current.Annotations[launchedRoleAnnotation] {
		t.Fatal("the replacement rewrote an already refreshed Secret")
	}
}

func TestAnOlderPreparingLauncherCanKeepTheSlotsUnchangedGitHubAccess(t *testing.T) {
	t.Parallel()
	for _, adopted := range []bool{false, true} {
		layout := "projected"
		if adopted {
			layout = "adopted"
		}
		t.Run(layout, func(t *testing.T) {
			t.Parallel()
			checkOlderPreparedGitHub(t, adopted)
		})
	}
}

func checkOlderPreparedGitHub(t *testing.T, adopted bool) {
	t.Helper()
	selection := filepath.Join(t.TempDir(), "harnesses.json")
	if err := os.WriteFile(selection, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	options := withOptions(func(o *Options) {
		o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
		o.Pod.Env = map[string]string{harnessConfigFile: selection}
	})
	var g *rig
	if adopted {
		g = newWarmRig(t, 1, options)
		g.awaitReadyGuests(1)
	} else {
		g = newRig(t, nil, options)
	}
	g.spawn(rootSpec(t))
	spec := workerSpec(t)
	old := g.spawn(spec)
	adoptions := len(g.adoptionsOf(old.Sandbox.Name))
	if adopted != poolGuestSpec(g.pod(old.Sandbox.Name).Spec) {
		t.Fatal("the incumbent did not start in the requested layout")
	}
	slot := roleSecretName(old.Sandbox.Name, claim.RoleTester)
	before := g.secret(slot).DeepCopy()
	g.legacyGitHubHandoff = true
	g.prepareHarness = func(_ string, command shimwire.LauncherPrepareHarness) shimwire.LauncherPrepareHarnessResult {
		return shimwire.LauncherPrepareHarnessResult{ID: command.ID, OK: true, Harness: command.Harness}
	}
	g.connectRunning(old.Claim, old.Sandbox.Generation)
	if err := os.WriteFile(selection, []byte(`{"LEGION_HARNESS_OMP_VERSION":"1.2.3","LEGION_HARNESS_OMP_SHA256":"`+strings.Repeat("a", 64)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	spec.Generation, spec.ResumeSessionFile = old.Sandbox.Generation+1, resumeSession
	frames := len(g.sent(spec.Claim))
	loc, err := g.r.Resume(g.ctx, &old, spec)
	if err != nil || loc.Sandbox == nil || loc.Sandbox.PodUID != old.Sandbox.PodUID {
		t.Fatalf("the older launcher refused an unchanged slot: %v", err)
	}
	if len(g.adoptionsOf(old.Sandbox.Name)) != adoptions {
		t.Fatal("the unchanged slot triggered a fresh adoption")
	}
	after := g.secret(slot)
	if !maps.EqualFunc(before.Data, after.Data, slices.Equal) || before.Annotations[launchedRoleAnnotation] != after.Annotations[launchedRoleAnnotation] {
		t.Fatal("the older launcher was given a different GitHub credential")
	}
	var starts, grants int
	for _, frame := range g.sent(spec.Claim)[frames:] {
		switch frame := frame.(type) {
		case shimwire.LauncherStart:
			starts++
			if frame.GitHubCredential == nil || frame.GitHubCredential.AfterStop || !frame.AwaitCredential {
				t.Fatal("the older launcher was given the new credential protocol")
			}
		case shimwire.LauncherCredentialReady:
			grants++
			if !frame.Ready || frame.GitHub != nil {
				t.Fatal("the older launcher received an unexpected retirement grant")
			}
		case shimwire.LauncherRefreshGitHub:
			t.Fatal("the unchanged slot was sent GitHub files")
		}
	}
	if starts != 1 || grants != 1 {
		t.Fatalf("want an old-protocol start and grant, got %d and %d", starts, grants)
	}
}

func TestALaunchIntoAKeptPodNamesNoCredentialToALauncherThatDoesNotWait(t *testing.T) {
	t.Parallel()
	logs := &lockedLog{}
	g := newRig(t, nil, func(g *rig, o *Options) {
		g.legacyCredentialHello = true
		o.Log = slog.New(slog.NewTextHandler(logs, nil))
		o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
	})
	root := g.spawn(rootSpec(t))
	g.clearActions()
	spec := workerSpec(t)
	if loc := g.spawn(spec); loc.Sandbox.PodUID != root.Sandbox.PodUID {
		t.Fatal("the launch did not keep the pod")
	}
	if credential := lastStart(t, g, spec.Claim).GitHubCredential; credential != nil {
		t.Fatalf("the start named %+v to a launcher that did not advertise the wait", credential)
	}
	if lines := linesHolding(logs.String(), waitLine); len(lines) != 0 {
		t.Errorf("the daemon logged a wait the launcher did not advertise: %q", lines)
	}
	if updates := secretUpdates(g.writes()); !slices.Equal(updates, []string{roleSecretName(root.Sandbox.Name, spec.Role)}) {
		t.Errorf("the launch wrote %v, want the tester slot's Secret even without a wait", updates)
	}
}

func TestARefreshLeavesTheSlotOfAKeptPodsLaunchOnTheStartsToken(t *testing.T) {
	t.Parallel()
	for _, early := range []bool{false, true} {
		name := "refresh begins during the wait"
		if early {
			name = "refresh reads the slot before the launch"
		}
		t.Run(name, func(t *testing.T) {
			var g *rig
			root := rootSpec(t)
			spec := root
			spec.Generation++
			lease, earlyLaunch := "first", false
			hold := make(chan struct{})
			release := sync.OnceFunc(func() { close(hold) })
			launched := make(chan error, 1)
			launch := func() {
				g.commandsMu.Lock()
				g.holdStart = hold
				g.commandsMu.Unlock()
				go func() { _, err := g.r.Spawn(g.ctx, spec); launched <- err }()
				testwait.WithinPolling(t, 10*time.Second, 5*time.Millisecond, "generation 2's start", func() bool {
					return slices.ContainsFunc(g.sent(spec.Claim), func(frame shimwire.Frame) bool {
						start, ok := frame.(shimwire.LauncherStart)
						return ok && start.Generation == spec.Generation
					})
				})
			}
			g = newRig(t, nil, withOptions(func(o *Options) {
				o.GitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
					if earlyLaunch && role == spec.Role {
						earlyLaunch = false
						launch()
						lease = "next"
					}
					return namedAppBundle(lease)(ctx, issue, role, repo)
				})
			}))
			t.Cleanup(release)
			pod := g.spawn(root).Sandbox.Name
			if early {
				earlyLaunch = true
			} else {
				launch()
				lease = "next"
			}
			g.r.refreshGitHubCredentials(g.ctx)
			if earlyLaunch {
				t.Fatal("the refresh never reached the launch barrier")
			}
			const first = "ghs_review_first"
			if start := lastStart(t, g, spec.Claim); start.Generation != spec.Generation || start.GitHubCredential == nil ||
				start.GitHubCredential.TokenDigest != shimwire.GitHubTokenDigest(first) {
				t.Fatalf("the start at generation %d names %+v, want generation %d and the first lease's digest", start.Generation, start.GitHubCredential, spec.Generation)
			}
			if got := slotHostsToken(t, g, pod, spec.Role); got != first {
				t.Fatalf("the refresh left %q while the launcher waits for %q", got, first)
			}
			release()
			if err := testwait.Receive(t, "the kept pod launch's result", launched); err != nil {
				t.Fatal(err)
			}
			g.r.refreshGitHubCredentials(g.ctx)
			if got := slotHostsToken(t, g, pod, spec.Role); got != "ghs_review_next" {
				t.Errorf("the next refresh left %q, want the new lease", got)
			}
		})
	}
}

func TestOutsideWorkerCredentialsStayOnTheSourceRepositoryAcrossRefresh(t *testing.T) {
	t.Parallel()
	const source = "acme/source"
	leases := []string{"ghs_source_first", "ghs_source_second", "ghs_source_revoked"}
	leaseNumber := 0
	var loc runtime.Locator
	var revoked bool
	var duringMint func()
	var watchBroadMints bool
	var broadMints int
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubBundles = appauth.BundlesOver(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			if watchBroadMints && role == claim.RoleTester {
				broadMints++
			}
			return staticCredential(ctx, issue, role, repo)
		}, appauth.RoleApps{
			OutsideTask: func(_ context.Context, got runtime.Locator) (*appauth.OutsideTaskLease, error) {
				if got.Claim != loc.Claim || got.Incarnation != loc.Incarnation || revoked {
					return nil, errors.New("the slot does not have the current original task")
				}
				return &appauth.OutsideTaskLease{
					Repository: ghrepo.MustParse(source), Role: claim.RoleTester,
				}, nil
			},
		})
		o.GitHubRepositoryCredential = func(_ context.Context, who appauth.RepositoryLeaseRole, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			if who.App != appauth.Review || who.Profile != "tester" || repo.String() != source {
				t.Errorf("credential request = %+v on %s, want the tester's App/profile on %s", who, repo, source)
			}
			token := leases[leaseNumber]
			if duringMint != nil {
				duringMint()
			}
			return ghconfig.Bundle{Default: "acme", Dirs: map[string]ghconfig.Rendered{
				"acme": ghconfig.Render(token, string(who.App), staticCredentialExpiry),
			}}, nil
		}
	}))
	root := g.spawn(rootSpec(t))
	name := roleSecretName(root.Sandbox.Name, claim.RoleTester)
	worker := workerSpec(t)
	worker.TaskScope = true
	worker.TaskRepositoryCredential = &runtime.TaskGitHubRole{App: "review", Profile: "tester"}
	worker.Repository = ghrepo.MustParse(source)
	l, err := g.r.prepare(worker)
	if err != nil {
		t.Fatal(err)
	}
	pod := g.pod(root.Sandbox.Name)
	verify := func(want string) {
		t.Helper()
		secret := g.secret(name)
		sourceToken, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey("acme")])
		if err != nil || sourceToken != want {
			t.Fatalf("the exact slot did not project its source credential: %v", err)
		}
		for dir := range secret.Data {
			if exposed, named := GitHubHostsDir(dir); named && exposed != "acme" {
				if got, err := ghconfig.TokenFromHosts(secret.Data[dir]); err == nil && got != want {
					t.Errorf("outside slot still exposes another credential at %s", exposed)
				}
			}
		}
	}
	g.launcher(worker.Claim)
	session := launcherSessionOf(g, worker.Claim)
	if session == nil {
		t.Fatal("the task slot has no launcher")
	}
	wrong := &launcherconn.Session{Token: worker.Claim, PodUID: session.PodUID, Issue: session.Issue, CredentialWait: true}
	_, _, release, err := g.r.launchCredential(g.ctx, pod, &l, wrong, true, time.Now().Add(time.Minute))
	release()
	if !errors.Is(err, runtime.ErrSiblingInUse) {
		t.Fatalf("a different launcher received the task credential: %v", err)
	}
	start, _, release, err := g.r.launchCredential(g.ctx, pod, &l, session, false, time.Now().Add(time.Minute))
	release()
	if err != nil || start == nil || start.TokenDigest != shimwire.GitHubTokenDigest(leases[0]) {
		t.Fatalf("credential handoff did not wait for the scoped token: %v", err)
	}
	verify(leases[0])
	loc = g.r.locatorFor(worker.Claim, worker.Role, pod.UID, worker.Generation)
	loc.OutsideTask = true
	g.store.mu.Lock()
	g.store.claims = append(g.store.claims, supervise.Claim{
		Token: worker.Claim, Project: testProject, Tree: testTree, Issue: testTree, Role: worker.Role,
		Generation: worker.Generation, Locator: &loc,
	})
	g.store.mu.Unlock()
	leaseNumber++
	g.r.refreshGitHubCredentials(g.ctx)
	verify(leases[1])
	secrets := g.r.kube.CoreV1().Secrets(g.r.namespace)
	held := g.secret(name)
	record := held.Annotations[launchedRoleAnnotation]
	updateRecord := func(value string) {
		t.Helper()
		secret := g.secret(name).DeepCopy()
		secret.Annotations[launchedRoleAnnotation] = value
		if _, err := secrets.Update(g.ctx, secret, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	updateRecord(launchedRecord(worker.Generation, worker.Role))
	watchBroadMints = true
	g.r.refreshGitHubCredentials(g.ctx)
	watchBroadMints = false
	if broadMints != 0 {
		t.Fatalf("missing scope let the outside slot request %d broader credentials", broadMints)
	}
	verify(leases[1])
	updateRecord(record)
	duringMint = func() {
		revoked = true
		duringMint = nil
	}
	leaseNumber++
	g.r.refreshGitHubCredentials(g.ctx)
	verify(leases[1])
	if !revoked {
		t.Fatal("the refresh did not reach the repository-only mint")
	}
	g.r.refreshGitHubCredentials(g.ctx)
	verify(leases[1])
	if got := slotHostsToken(t, g, root.Sandbox.Name, claim.RoleArchitect); got != staticCredentialToken(claim.RoleArchitect) {
		t.Fatal("the outside worker changed the architect's ordinary GitHub credential")
	}
	ordinary := workerSpec(t)
	ordinary.Generation++
	l, err = g.r.prepare(ordinary)
	if err != nil {
		t.Fatal(err)
	}
	_, _, release, err = g.r.launchCredential(g.ctx, pod, &l, session, false, time.Now().Add(time.Minute))
	release()
	if err != nil {
		t.Fatal(err)
	}
	if got := slotHostsToken(t, g, root.Sandbox.Name, claim.RoleTester); got != staticCredentialToken(claim.RoleTester) {
		t.Fatal("the next ordinary worker inherited the previous task's GitHub credential")
	}
}

func TestOutsideSpawnKeepsTheSelectedTeamPodAndItsArchitect(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubRepositoryCredential = func(_ context.Context, role appauth.RepositoryLeaseRole, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			if repo.String() != "acme/source" || role.App != appauth.Review {
				t.Errorf("launch requested the wrong source role credential: %v %s", role, repo)
			}
			return ghconfig.Bundle{Default: "acme", Dirs: map[string]ghconfig.Rendered{
				"acme": ghconfig.Render("ghs_task_source", string(role.App), staticCredentialExpiry),
			}}, nil
		}
	}))
	architect := g.spawn(rootSpec(t))
	worker := workerSpec(t)
	worker.TaskScope, worker.TaskPodUID = true, architect.Sandbox.PodUID
	worker.Repository = ghrepo.MustParse("acme/source")
	worker.TaskRepositoryCredential = &runtime.TaskGitHubRole{App: "review", Profile: "tester"}
	var bound runtime.Locator
	worker.PrepareTaskPodStart = func(_ context.Context, loc runtime.Locator) error {
		bound = loc
		return nil
	}
	loc := g.spawn(worker)
	if loc.Sandbox.PodUID != architect.Sandbox.PodUID || bound.Claim != worker.Claim || bound.Incarnation != loc.Incarnation {
		t.Fatalf("placed worker = %+v, reserved worker = %+v, architect = %+v", loc, bound, architect)
	}
	start := lastStart(t, g, worker.Claim)
	if env := startEnv(start); env[workspace.TaskRepositoryVariable] != "acme/source" || env["LEGION_WORKSPACE"] == "" {
		t.Fatalf("the selected slot did not receive its workspace inputs: %+v", env)
	}
	if old, err := g.r.Probe(g.ctx, architect); err != nil || old.Kind != runtime.Alive {
		t.Fatalf("outside launch interrupted the team architect: %v, %v", old.Kind, err)
	}
	busy := worker
	busy.Generation++
	busy.PrepareTaskPodStart = func(context.Context, runtime.Locator) error {
		t.Error("a busy slot reached process reservation")
		return nil
	}
	if _, err := g.r.Spawn(g.ctx, busy); !errors.Is(err, runtime.ErrTaskPodHeld) {
		t.Fatalf("outside spawn into the same occupied slot = %v, want a placement hold", err)
	}
	if last := lastStart(t, g, worker.Claim); last.Generation != worker.Generation {
		t.Fatalf("busy slot received another start at generation %d", last.Generation)
	}
}

func TestLocalOwnerReviewReservesTheSelectedRoleBeforeItsStart(t *testing.T) {
	t.Parallel()
	refused := errors.New("the exact review lost its launch")
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{name: "bind the exact role", want: "start 1"},
		{name: "a refused binding sends no start", err: refused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil)
			original := g.spawn(workerSpec(t))
			spec := rootSpec(t)
			spec.TaskScope, spec.ReviewTask = true, new(true)
			g.launcher(spec.Claim)
			var prepared []runtime.Locator
			spec.PrepareTaskPodStart = func(_ context.Context, loc runtime.Locator) error {
				prepared = append(prepared, loc)
				if commandsOf(g.sent(spec.Claim)) != "" {
					t.Error("the launcher started before the task bound its role")
				}
				return tc.err
			}
			loc, err := g.r.Spawn(g.ctx, spec)
			if !errors.Is(err, tc.err) || tc.err != nil && !errors.Is(err, runtime.ErrTaskPreparation) {
				t.Fatalf("spawn = %v, want %v", err, tc.err)
			}
			if commands := commandsOf(g.sent(spec.Claim)); commands != tc.want ||
				len(prepared) != 1 || prepared[0].Sandbox == nil || prepared[0].Claim != spec.Claim ||
				prepared[0].Sandbox.Generation != spec.Generation || prepared[0].Sandbox.PodUID != original.Sandbox.PodUID {
				t.Fatalf("start commands = %q, prepared = %+v, want %q and one binding for %s generation %d",
					commands, prepared, tc.want, spec.Claim, spec.Generation)
			}
			if tc.err == nil && (loc.Sandbox == nil || prepared[0].Sandbox.PodUID != loc.Sandbox.PodUID ||
				prepared[0].Incarnation != loc.Incarnation) {
				t.Fatalf("reserved role = %+v, started role = %+v", prepared[0], loc)
			}
		})
	}
}

type refusedLaunchWriteDeadline struct {
	net.Conn
	err   error
	armed *atomic.Bool
}

func (c refusedLaunchWriteDeadline) SetWriteDeadline(when time.Time) error {
	if c.armed.Load() {
		return c.err
	}
	return c.Conn.SetWriteDeadline(when)
}

func TestNativeTaskRechecksItsPodAfterLaunchConfirmation(t *testing.T) {
	t.Parallel()
	deadlineRefused := errors.New("the launcher write deadline could not be set")
	for _, change := range []string{"unchanged", "pod deleting", "sandbox deleting", "launcher closed", "write deadline refused"} {
		t.Run(change, func(t *testing.T) {
			var refuseDeadline atomic.Bool
			spec := workerSpec(t)
			g := newRig(t, nil, func(g *rig, o *Options) {
				o.BootTimeout = 3 * time.Second
				g.wrapLauncherConn = func(token claim.Token, conn net.Conn) net.Conn {
					if token != spec.Claim {
						return conn
					}
					return refusedLaunchWriteDeadline{Conn: conn, err: deadlineRefused, armed: &refuseDeadline}
				}
			})
			original := g.spawn(rootSpec(t))
			spec.TaskScope, spec.ReviewTask = true, new(true)
			g.launcher(spec.Claim)
			var prepared runtime.Locator
			spec.PrepareTaskPodStart = func(_ context.Context, loc runtime.Locator) error {
				prepared = loc
				switch change {
				case "pod deleting":
					g.update(g.pod(loc.Sandbox.Name), func(pod *corev1.Pod) {
						now := metav1.Now()
						pod.DeletionTimestamp = &now
					})
				case "sandbox deleting":
					object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, loc.Sandbox.Name)
					if err != nil {
						return err
					}
					s := object.(*unstructured.Unstructured).DeepCopy()
					now := metav1.Now()
					s.SetDeletionTimestamp(&now)
					s.SetResourceVersion(nextRigVersion())
					return g.dyn.Tracker().Update(sandboxGVR, s, testNamespace)
				case "launcher closed":
					session := launcherSessionOf(g, spec.Claim)
					if session == nil {
						t.Fatal("the selected launcher was not connected at confirmation")
					}
					session.Close()
				case "write deadline refused":
					refuseDeadline.Store(true)
				}
				return nil
			}
			loc, err := g.r.Spawn(g.ctx, spec)
			if prepared.Sandbox == nil || prepared.Claim != spec.Claim || prepared.Sandbox.PodUID != original.Sandbox.PodUID {
				t.Fatalf("the test never prepared the task's exact process: %+v, %v", prepared, err)
			}
			starts := startsSent(g, spec.Claim, 0)
			if change == "unchanged" {
				if err != nil || len(starts) != 1 || loc.Sandbox == nil || loc.Sandbox.PodUID != prepared.Sandbox.PodUID {
					t.Fatalf("unchanged selected Pod start: locator %+v, frames %v, error %v", loc, starts, err)
				}
				return
			}
			if change == "write deadline refused" && !errors.Is(err, deadlineRefused) {
				t.Fatalf("the launcher did not reach the injected write-deadline failure: %v", err)
			}
			if len(starts) != 0 || loc.Sandbox != nil || !errors.Is(err, runtime.ErrTaskPreparation) {
				t.Fatalf("want a definite refusal before Start after %s, got locator %+v, %d Start frames and error %v",
					change, loc, len(starts), err)
			}
		})
	}
}

func TestAnArchitectStoppedWhileItsPodPreparesSendsNoStartFrame(t *testing.T) {
	t.Parallel()
	stop := errors.New("the architect lost its admission while its pod prepared")
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{name: "a stopped issue sends no command", err: stop},
		{name: "the same eligible issue starts once", want: "start 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil)
			spec := rootSpec(t)
			g.launcher(spec.Claim)
			checks := 0
			spec.CheckProcessStart = func(_ context.Context) error {
				checks++
				if len(g.requests()) == 0 || commandsOf(g.sent(spec.Claim)) != "" {
					t.Error("the check must run after pod provision and before the first launcher command")
				}
				return tc.err
			}
			_, err := g.r.Spawn(g.ctx, spec)
			if !errors.Is(err, tc.err) {
				t.Fatalf("spawn = %v, want %v", err, tc.err)
			}
			if got := commandsOf(g.sent(spec.Claim)); got != tc.want || checks != 1 {
				t.Fatalf("the architect received %q with %d final checks, want %q and one check", got, checks, tc.want)
			}
		})
	}
}

func TestArchitectStopBeforeAuthenticatedStart(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := rootSpec(t)
	g.launcher(spec.Claim)
	var checked, finished bool
	var revoke func(context.Context) (bool, error)
	spec.CheckProcessStart = func(context.Context) error {
		checked = true
		return nil
	}
	spec.OrderProcessStart = func(_ context.Context, issue string, cut func(context.Context) (bool, error)) (runtime.FinishProcessStart, error) {
		if issue != spec.Issue || !checked || cut == nil {
			t.Fatalf("the start of %s did not register after its callback", issue)
		}
		revoke = cut
		return func(unknown func(context.Context) error) { finished = unknown == nil }, nil
	}
	g.r.launchers.beforeStart = func(ctx context.Context, _ claim.Token) {
		if revoked, err := revoke(ctx); !revoked || err != nil {
			t.Fatalf("stop before the authenticated write = %t, %v", revoked, err)
		}
	}
	if _, err := g.r.Spawn(g.ctx, spec); !errors.Is(err, runtime.ErrProcessStartStopped) || !finished {
		t.Fatalf("spawn = %v, confirmed refusal = %t", err, finished)
	}
	if got := commandsOf(g.sent(spec.Claim)); got != "" {
		t.Fatalf("the launcher received %q for a start that was never issued", got)
	}
}

func TestProjectReleaseCancellationBeforeStartWriteProvesNoProcessStarted(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	spec := rootSpec(t)
	g.launcher(spec.Claim)
	ctx, cancel := context.WithCancel(g.ctx)
	defer cancel()
	var ordered, finished bool
	spec.OrderProcessStart = func(context.Context, string, func(context.Context) (bool, error)) (runtime.FinishProcessStart, error) {
		ordered = true
		return func(unresolved func(context.Context) error) { finished = unresolved == nil }, nil
	}
	g.r.launchers.beforeStart = func(context.Context, claim.Token) {
		if !ordered {
			t.Fatal("the Start reached the write before the release ordered it")
		}
		cancel()
	}
	_, err := g.r.Spawn(ctx, spec)
	if got := commandsOf(g.sent(spec.Claim)); strings.Contains(got, "start ") {
		t.Errorf("the launcher received %q after the project-release context was canceled before the write", got)
	}
	if !errors.Is(err, context.Canceled) || !errors.Is(err, runtime.ErrNoProcessStarted) || !finished {
		t.Fatalf("spawn = %v, settled = %t, want cancellation with proof that no process started", err, finished)
	}
}

func TestUnansweredArchitectStartNeedsItsGenerationStop(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	spec := rootSpec(t)
	g.spawn(spec)
	dropLauncher(t, g, spec.Claim)
	lost := redial(t, g, spec.Claim, 0, true)
	spec = nextGeneration(spec, 2)
	var settle func(context.Context) error
	spec.OrderProcessStart = func(context.Context, string, func(context.Context) (bool, error)) (runtime.FinishProcessStart, error) {
		return func(retry func(context.Context) error) { settle = retry }, nil
	}
	done := awaitLaunch(t, spawnAsync(g, spec))
	if got := lost.commands(); got != "start 2" || done.err == nil || settle == nil {
		t.Fatalf("the disconnected launcher got %q, launch = %v, unresolved = %t", got, done.err, settle != nil)
	}
	again := redial(t, g, spec.Claim, 2, false)
	if err := settle(g.ctx); err != nil {
		t.Fatal(err)
	}
	if got := again.commands(); got != "stop 2" {
		t.Fatalf("reconnected launcher got %q, want only the unanswered generation stopped", got)
	}
}
