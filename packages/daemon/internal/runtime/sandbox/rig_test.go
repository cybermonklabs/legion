package sandbox

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	jsonpatch "gopkg.in/evanphx/json-patch.v4"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	kubefake "k8s.io/client-go/kubernetes/fake"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/util/flowcontrol"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	testNamespace       = "legion"
	testProject         = "legion"
	testDispatchProject = "LEGION"
	testImage           = "ghcr.io/cybermonklabs/legion-worker@sha256:1d10089a0000000000000000000000000000000000000000000000000000beef"
	testTree            = "LEGION-208"
	testRigBootTimeout  = 2 * time.Second
	testSessionDSNKey   = "SESSION_DSN"
)

var (
	rootToken   = claim.Token("legion-legion-legion-208-architect")
	workerToken = claim.Token("legion-legion-legion-208-tester")
	otherToken  = claim.Token("legion-legion-legion-208-reviewer")
	childToken  = claim.Token("legion-legion-legion-209-implementer")
)

var testLeakCheck = leakguard.Setting{Repository: ghrepo.MustParse("example-org/deployment"), ManifestSHA256: strings.Repeat("5e", 32)}

const testSlowCommandTimeout = 7 * time.Minute

func testOptions() Options {
	return Options{
		Namespace:       testNamespace,
		Project:         testProject,
		DispatchProject: testDispatchProject,
		Store:           newFakeStore(),
		Image:           testImage,
		StorageClass:    "gp2",
		IssueVolume:     resource.MustParse("20Gi"),
		Resources:       reservations(),
		SessionStore:    ompsessions.Store{Kind: ompsessions.StorePostgres, DSNSecret: testSessionDSNKey},
		StreamURL:       "tcp://192.0.2.250:13371",
		DaemonURL:       "http://192.0.2.250:13370",
		EnvoyURL:        "http://192.0.2.250:9020",
		NATSURLs:        []string{"nats://192.0.2.250:4222"},
		Tools: Tools{
			GH: "/usr/local/bin/gh", Git: "/usr/bin/git", JJ: "/usr/local/bin/jj", Legion: "/opt/legion/bin/legion",
			AgentSecrets: "/opt/legion/bin/agent-secrets",
		},
		BootTimeout:           testRigBootTimeout,
		RegistrationIntervals: 3,
		BusyBackoff:           time.Millisecond,
		TerminationGrace:      200 * time.Millisecond,
		ProbeInterval:         time.Hour,
		GitHubRefreshInterval: time.Duration(math.MaxInt64),
		SlowCommandTimeout:    testSlowCommandTimeout,
		Tokens:                staticTokens{},
		GitHubBundles:         appauth.BundlesOf(staticCredential),
		ControllerCredential:  staticControllerCredential,
		GitHubDirs:            func(ghrepo.Repository, []appauth.AppRole) []string { return staticDirs },
		Conns:                 fake.NewConns(),
		RepositoryCache: RepositoryCache{
			Volume: resource.MustParse("20Gi"), Refresh: 10 * time.Minute, Retain: 168 * time.Hour,
			Resources: reservations().Controller,
		},
		CacheRepositories: func() []ghrepo.Repository { return nil },
		LeakCheckSetting:  testLeakCheck,
		Contracts:         testContracts,
		Log:               slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})),
	}
}

type staticTokens struct{}

func (staticTokens) Token(_ context.Context, repo ghrepo.Repository) (string, error) {
	return "ghs_provision_" + repo.Owner(), nil
}

var staticCredentialExpiry = time.Date(2026, 10, 8, 13, 0, 0, 0, time.UTC)

func appOf(t testing.TB, role claim.Role) appauth.AppRole {
	t.Helper()
	app, err := appauth.AppRoleFor(role, appauth.Planned{})
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func legionApp(role claim.Role) appauth.AppRole {
	app, err := appauth.AppRoleFor(role, appauth.Planned{})
	if err != nil {
		panic(err)
	}
	return app
}

func staticCredentialToken(role claim.Role) string {
	return "ghs_" + string(legionApp(role)) + "_token"
}

func staticOwnerToken(role claim.Role, owner string) string {
	return "ghs_" + string(legionApp(role)) + "_lease_" + owner
}

func staticCredential(_ context.Context, _ string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
	app, err := appauth.AppRoleFor(role, appauth.Planned{})
	if err != nil {
		return ghconfig.Bundle{}, err
	}
	owner := strings.ToLower(repo.Owner())
	if owner == "" {
		owner = "sjawhar"
	}
	return ghconfig.Bundle{Default: owner, Dirs: map[string]ghconfig.Rendered{
		"acme": ghconfig.Render(staticOwnerToken(role, "acme"), string(app), staticCredentialExpiry),
		owner:  ghconfig.Render(staticCredentialToken(role), string(app), staticCredentialExpiry),
	}}, nil
}

func staticControllerCredential(ctx context.Context, defaultOwner string) (ghconfig.Bundle, error) {
	bundle, err := staticCredential(ctx, "", claim.RoleController, ghrepo.Repository{})
	if err != nil || defaultOwner == "" {
		return bundle, err
	}
	bundle.Default = strings.ToLower(defaultOwner)
	return bundle, nil
}

func noOwnerControllerCredential(context.Context, string) (ghconfig.Bundle, error) {
	return ghconfig.Bundle{}, fmt.Errorf("the review App for controller: %w", runtime.ErrNoGitHubOwner)
}

var staticDirs = []string{"acme", "sjawhar"}

const addedOwner = "globex"

var servedDirs = slices.Sorted(slices.Values(append(slices.Clone(staticDirs), addedOwner)))

func servingAddedOwner(o *Options) {
	o.GitHubDirs = func(ghrepo.Repository, []appauth.AppRole) []string { return servedDirs }
	credential := func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		bundle, err := staticCredential(ctx, issue, role, repo)
		if err != nil {
			return bundle, err
		}
		bundle.Dirs[addedOwner] = ghconfig.Render(staticOwnerToken(role, addedOwner), string(legionApp(role)), staticCredentialExpiry)
		return bundle, nil
	}
	o.GitHubBundles = appauth.BundlesOf(credential)
	o.ControllerCredential = func(ctx context.Context, defaultOwner string) (ghconfig.Bundle, error) {
		bundle, err := credential(ctx, "", claim.RoleController, ghrepo.Repository{})
		if err != nil || defaultOwner == "" {
			return bundle, err
		}
		bundle.Default = strings.ToLower(defaultOwner)
		return bundle, nil
	}
}

var renamedDirs = slices.Sorted(slices.Values([]string{recordedSmoke.Owner(), servingSmoke.Owner()}))

var otherOfRecordedOwner = ghrepo.MustParse(recordedSmoke.Owner() + "/other")

type installedOnServed struct{ repos func() []ghrepo.Repository }

func (i installedOnServed) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	owners := make([]string, 0, 2)
	for _, repo := range i.repos() {
		if owner := strings.ToLower(repo.Owner()); !slices.Contains(owners, owner) {
			owners = append(owners, owner)
		}
	}
	slices.Sort(owners)
	return owners, nil
}

func sourceOf(tokens appauth.Tokens, installs appauth.OwnerInstallations) appauth.Source {
	return struct {
		appauth.Tokens
		appauth.OwnerInstallations
	}{tokens, installs}
}

func servesOneOf(repos func() []ghrepo.Repository) func(ghrepo.Repository) bool {
	return func(repo ghrepo.Repository) bool {
		return slices.ContainsFunc(repos(), func(held ghrepo.Repository) bool { return sameRepository(held, repo) })
	}
}

func servingRenamed(repos ...ghrepo.Repository) func(*Options) {
	return func(o *Options) {
		listed := func() []ghrepo.Repository { return repos }
		served := servesOneOf(listed)
		renames := ghrepo.MustRenames(smokeRename)
		installed, left := appauth.NewInstalled(), appauth.NewLeftOut()
		apps := sourceOf(&namedLeases{}, installedOnServed{repos: listed})
		o.CacheRepositories = listed
		o.Tokens = servingTokens{served: served, renames: renames}
		o.GitHubBundles = appauth.GitHubBundles(apps, served, renames, installed, left, appauth.RoleApps{}, nil)
		o.ControllerCredential = appauth.ControllerCredential(apps, served, renames, installed, left, nil)
		o.GitHubDirs = func(repo ghrepo.Repository, roles []appauth.AppRole) []string {
			return appauth.GitHubDirs(served, renames, installed, left, roles, repo)
		}
	}
}

type servingTokens struct {
	served  func(ghrepo.Repository) bool
	renames ghrepo.Renames
}

func (s servingTokens) Token(_ context.Context, repo ghrepo.Repository) (string, error) {
	return "ghs_provision_" + s.renames.Serving(repo, s.served).Owner(), nil
}

func launchOf(t *testing.T, r *Runtime, spec runtime.SpawnSpec) launch {
	t.Helper()
	l, err := r.prepare(spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.gitHubBundles(context.Background(), &l); err != nil {
		t.Fatal(err)
	}
	if _, isController := l.kind.(controllerPod); isController && r.gatewayClassBoot.Load() <= 0 {
		l.gatewayMark = gatewayMark{high: true, seq: testGatewayClassBoot}
	} else if _, err := r.readGatewayMark(context.Background(), &l); err != nil {
		t.Fatal(err)
	}
	return l
}

type fakeStore struct {
	mu              sync.Mutex
	closed          map[string]bool
	running         map[string]runningClaim
	homes           map[string]string
	waiting         map[string]bool
	homeRead        func()
	live            map[claim.Token]bool
	claims          []supervise.Claim
	over            map[claim.Token]bool
	openRetros      []claim.Token
	retrosErr       error
	claimsRead      func(context.Context) error
	shownTrees      map[string]bool
	agents          map[string]map[claim.Agent]claim.Role
	planErr         error
	planReads       int
	gatewayClasses  map[string]runtime.GatewayClass
	gatewayClassErr error
	gatewayRaises   []gatewayClassRaise
	read            []string
}

type gatewayClassRaise struct {
	project      string
	issue        string
	templateSeq  int64
	templateHigh bool
}

const testGatewayClassBoot int64 = 1

func (s *fakeStore) claimsReads() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	read := s.read
	s.read = nil
	return read
}

func issueClaimsOf(claims []supervise.Claim, project string, issues ...string) []supervise.Claim {
	var of []supervise.Claim
	for _, c := range claims {
		if c.Project == project && slices.Contains(issues, c.Issue) {
			of = append(of, c)
		}
	}
	return of
}

func claimOfToken(claims []supervise.Claim, token claim.Token) (supervise.Claim, bool) {
	for _, c := range claims {
		if c.Token == token {
			return c, true
		}
	}
	return supervise.Claim{}, false
}

type runningClaim struct{ tree, claim string }

func newFakeStore() *fakeStore {
	return &fakeStore{
		closed: map[string]bool{}, running: map[string]runningClaim{}, homes: map[string]string{},
		live: map[claim.Token]bool{}, agents: map[string]map[claim.Agent]claim.Role{},
		gatewayClasses: map[string]runtime.GatewayClass{},
	}
}

func (s *fakeStore) GatewayClass(_ context.Context, _, issue string) (runtime.GatewayClass, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gatewayClassErr != nil {
		return runtime.GatewayClass{}, s.gatewayClassErr
	}
	return s.gatewayClasses[issue], nil
}

func (s *fakeStore) GatewayClasses(_ context.Context, _ string) (map[string]runtime.GatewayClass, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gatewayClassErr != nil {
		return nil, s.gatewayClassErr
	}
	return maps.Clone(s.gatewayClasses), nil
}

func (s *fakeStore) RaiseGatewayClass(_ context.Context, project, issue string, templateSeq int64, templateHigh bool) (runtime.GatewayClass, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gatewayRaises = append(s.gatewayRaises, gatewayClassRaise{
		project: project, issue: issue, templateSeq: templateSeq, templateHigh: templateHigh,
	})
	if s.gatewayClassErr != nil {
		return runtime.GatewayClass{}, s.gatewayClassErr
	}
	gc, ok := s.gatewayClasses[issue]
	if !ok || !gc.Recorded {
		return runtime.GatewayClass{}, nil
	}
	if gc.Seq < templateSeq || (gc.Seq == templateSeq && gc.High != templateHigh) {
		gc.Seq = templateSeq + 1
		s.gatewayClasses[issue] = gc
	}
	return gc, nil
}

func (s *fakeStore) setGatewayClass(issue string, gc runtime.GatewayClass) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !gc.Recorded {
		delete(s.gatewayClasses, issue)
		return
	}
	s.gatewayClasses[issue] = gc
}

func (s *fakeStore) failGatewayClass(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gatewayClassErr = err
}

func (s *fakeStore) gatewayClassRaises() []gatewayClassRaise {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.gatewayRaises)
}

func (s *fakeStore) PlanAgents(_ context.Context, _, issue string) (map[claim.Agent]claim.Role, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.planReads++
	if s.planErr != nil {
		return nil, s.planErr
	}
	return maps.Clone(s.agents[issue]), nil
}

func (*fakeStore) RunningTaskBranches(context.Context, string, string) ([]string, error) {
	return nil, nil
}

func (s *fakeStore) OpenRetroClaims(context.Context, string) ([]claim.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retrosErr != nil {
		return nil, s.retrosErr
	}
	return slices.Clone(s.openRetros), nil
}

func (s *fakeStore) planReadCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.planReads
}

func (s *fakeStore) failPlan(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.planErr = err
}

func (s *fakeStore) plan(issue string, agents map[claim.Agent]claim.Role) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agents[issue] = agents
}

func (s *fakeStore) ClaimLive(_ context.Context, token claim.Token) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.live[token], nil
}

func (s *fakeStore) IssueClaims(ctx context.Context, project, issue string) ([]supervise.Claim, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.read = append(s.read, fmt.Sprintf("IssueClaims(%s, %s)", project, issue))
	if s.claimsRead != nil {
		if err := s.claimsRead(ctx); err != nil {
			return nil, err
		}
	}
	return issueClaimsOf(s.claims, project, issue), nil
}

func (s *fakeStore) failIssueClaims(err error) {
	s.onIssueClaims(func(context.Context) error { return err })
}

func (s *fakeStore) onIssueClaims(read func(context.Context) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.claimsRead = read
}

func (s *fakeStore) IssuesClaims(_ context.Context, project string, issues []string) ([]supervise.Claim, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.read = append(s.read, fmt.Sprintf("IssuesClaims(%s, %s)", project, strings.Join(issues, ",")))
	return issueClaimsOf(s.claims, project, issues...), nil
}

func (s *fakeStore) ReadClaim(_ context.Context, token claim.Token) (supervise.Claim, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.read = append(s.read, fmt.Sprintf("ReadClaim(%s)", token))
	c, found := claimOfToken(s.claims, token)
	return c, found, nil
}

func (s *fakeStore) LongClaimIssues(_ context.Context, project, dispatchProject string, now time.Time, atLeast int) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.read = append(s.read, fmt.Sprintf("LongClaimIssues(%s, %s, %s, %d)", project, dispatchProject, now.UTC().Format(time.RFC3339Nano), atLeast))
	if dispatchProject == "" {
		return nil, errors.New("LongClaimIssues was asked with no Dispatch project")
	}
	var keys []string
	for _, c := range s.claims {
		shown := !s.over[c.Token] || s.shownTrees[c.Tree]
		if c.Project == project && shown && len(c.Issue) >= atLeast && !slices.Contains(keys, c.Issue) {
			keys = append(keys, c.Issue)
		}
	}
	slices.Sort(keys)
	return keys, nil
}

func (s *fakeStore) admit(token claim.Token) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.live[token] = true
}

func (s *fakeStore) forget(token claim.Token) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.live, token)
}

func (s *fakeStore) IssueSandboxHome(_ context.Context, _, issue string) (string, error) {
	s.mu.Lock()
	home := s.homes[issue]
	read := s.takeHomeRead()
	s.mu.Unlock()
	if read != nil {
		read()
	}
	return home, nil
}

func (s *fakeStore) ReadIssueHome(_ context.Context, _, issue string) (runtime.IssueHome, error) {
	s.mu.Lock()
	tree := s.homes[issue]
	home := runtime.IssueHome{Tree: tree, TreeLive: tree != "" && !s.closed[tree], OwnTreeLive: !s.closed[issue], TreeWaits: tree != "" && s.waiting[tree]}
	if c, ok := s.running[issue]; ok && c.tree != tree {
		home.RunsElsewhere = c.claim
	}
	read := s.takeHomeRead()
	s.mu.Unlock()
	if read != nil {
		read()
	}
	return home, nil
}

func (s *fakeStore) takeHomeRead() func() {
	read := s.homeRead
	s.homeRead = nil
	return read
}

func (s *fakeStore) afterHomeRead(read func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.homeRead = read
}

func (s *fakeStore) TreeLive(_ context.Context, _, tree string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed[tree], nil
}

func (s *fakeStore) IssueRunsElsewhere(_ context.Context, _, issue, tree string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.running[issue]; ok && c.tree != tree {
		return c.claim, nil
	}
	return "", nil
}

func (s *fakeStore) close(tree string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed[tree] = true
}

// rootWaits sets whether the root of tree waits for its slot: its tree is not live, and it opens again when the
// root is admitted.
func (s *fakeStore) rootWaits(tree string, waits bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waiting == nil {
		s.waiting = map[string]bool{}
	}
	s.waiting[tree] = waits
}

func testSpec(t *testing.T, token claim.Token, role claim.Role, issue string) runtime.SpawnSpec {
	t.Helper()
	dir := t.TempDir()
	rolePrompt := filepath.Join(dir, "role.md")
	instructions := filepath.Join(dir, "instructions.md")
	if err := os.WriteFile(rolePrompt, []byte("You are the "+string(role)+".\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(instructions, []byte("Deployment instructions.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return runtime.SpawnSpec{
		Claim: token, Project: "legion", Tree: testTree, Issue: issue, Role: role, Generation: 1,
		BootToken: "boot-" + string(token) + "-g1",
		Env:       map[string]string{"JJ_USER": "legion-implement[bot]", "JJ_EMAIL": "1+legion-implement[bot]@users.noreply.github.com"},
		Secrets:   map[string]string{"ENVOY_TOKEN": "envoy-bearer"},
		Prompt: runtime.PromptParts{
			RolePromptPaths: []string{rolePrompt}, Addressing: "Legion addressing: your role topic is `notifications.role." + string(token) + "`.",
			DeploymentInstructionsPath: instructions,
		},
		Repository:    ghrepo.MustParse("sjawhar/legion-smoke"),
		DefaultBranch: "main",
		PhaseCommits:  builtinCommits(role),
	}
}

func builtinCommits(role claim.Role) runtime.PhaseCommits {
	return runtime.PhaseCommits{Known: true, Commits: plan.Deployment{Roles: plan.BuiltinRoles()}.CommitsInPhase(role, nil)}
}

func rootSpec(t *testing.T) runtime.SpawnSpec {
	return testSpec(t, rootToken, claim.RoleArchitect, testTree)
}

func workerSpec(t *testing.T) runtime.SpawnSpec {
	return testSpec(t, workerToken, claim.RoleTester, testTree)
}

func claudeWorkerSpec(t *testing.T) runtime.SpawnSpec {
	spec := workerSpec(t)
	spec.Backend = runtime.BackendClaude
	return spec
}

const claudeTranscriptID = "9f1c2d3e-4a5b-4c6d-8e7f-0a1b2c3d4e5f"

func claudeTranscript(role claim.Role) string {
	return claudeTranscriptFor(role, claudeTranscriptID)
}

func claudeTranscriptFor(role claim.Role, conversation string) string {
	return rolestart.ClaudeConfigDir(claim.Agent(role)) + "/projects/--legion-workspaces-sjawhar-legion-smoke-legion-208--/" + conversation + ".jsonl"
}

func claudeResumeSpec(t *testing.T) runtime.SpawnSpec {
	spec := claudeWorkerSpec(t)
	slot, _ := spec.Claim.Slot()
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-g2", claudeTranscript(claim.Role(slot))
	return spec
}

func childSpec(t *testing.T) runtime.SpawnSpec {
	return testSpec(t, childToken, claim.RoleImplementer, "LEGION-209")
}

type action struct {
	verb, resource, subresource, name string
	patch                             string
	object                            k8sruntime.Object
}

func (a action) String() string {
	s := a.verb + " " + a.resource
	if a.subresource != "" {
		s += "/" + a.subresource
	}
	return s + " " + a.name
}

type rig struct {
	t         *testing.T
	ctx       context.Context
	stop      context.CancelFunc
	spanWaits bool
	r         *Runtime
	dyn       *dynamicfake.FakeDynamicClient
	kube      *kubefake.Clientset
	conns     *fake.Conns
	now       atomic.Pointer[time.Time]
	store     *fakeStore

	mu          sync.Mutex
	actions     []action
	feeds       *breakableFeeds
	uids        atomic.Int64
	watchMu     sync.Mutex
	watches     map[string]int
	watchOpened chan struct{}

	hold            atomic.Bool
	autoStart       atomic.Bool
	started, passed atomic.Int64
	suspendDelay    atomic.Int64
	noController    bool
	beforePodCreate func(*sandbox)
	trackerEdits    sync.Mutex
	hooks           *sandboxHooks
	podReads        func(ctx context.Context, name string) error
	eventWrites     func(ctx context.Context) error
	podLogs         corev1client.CoreV1Interface
	limit           flowcontrol.RateLimiter
	secretGetsAsked map[string]int
	clients         runtimeClients
	prober          bool
	p               *Prober
	opts            Options

	commandsMu            sync.Mutex
	roleWriters           sync.Map
	commands              map[claim.Token][]shimwire.Frame
	wanted                map[claim.Token]bool
	holdStart             <-chan struct{}
	adoptions             map[string][]shimwire.LauncherAdopt
	poolRefuses           atomic.Bool
	legacyCredentialHello bool
	legacyGitHubHandoff   bool
	leakCheckTag          string
	leakCheckInstalled    bool
	refuseLeakCheck       string
	silentLeakCheck       bool
	causelessLeakCheck    bool
	deafLauncher          bool
	wrapLauncherConn      func(claim.Token, net.Conn) net.Conn
	resumesBySession      bool
	readsWorkspace        bool
	taskWorktrees         bool
	agentPrograms         []string
	preparedAgentClaude   bool
	envoyProgram          bool
	givesReports          bool
	lacksTaskStart        bool
	refuseTaskCheckout    bool
	checkoutDisposition   shimwire.StartDisposition
	nestedFiles           bool
	defaultOMP            *shimwire.HarnessIdentity
	prepareHarness        func(string, shimwire.LauncherPrepareHarness) shimwire.LauncherPrepareHarnessResult
	refuseReplacement     *shimwire.LauncherHarnessRecovery
	preserveReplacement   bool
	workspaceAnswer       func(shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult
	heldStops             <-chan struct{}
	launcherStops         func(claim.Token, shimwire.LauncherStop)
	cacheDial             func(ctx context.Context, network, address string) (net.Conn, error)
	marks                 *markTransport
	startClock            clock.Clock
}

type rigOption func(*rig, *Options)

func withOptions(edit func(*Options)) rigOption { return func(_ *rig, o *Options) { edit(o) } }

func withStartClock(c clock.Clock) rigOption { return func(g *rig, _ *Options) { g.startClock = c } }

func withTestBootTimeout() rigOption {
	return func(g *rig, o *Options) {
		g.spanWaits = false
		o.BootTimeout = testRigBootTimeout
	}
}

func withMeasuredBootTimeout(bound time.Duration) rigOption {
	return func(g *rig, o *Options) {
		g.spanWaits = false
		o.BootTimeout = bound
	}
}

func withWaitsToTheirSpan() rigOption {
	return func(g *rig, o *Options) { o.BootTimeout = testwait.Remaining(g.t) }
}

func withoutController() rigOption { return func(g *rig, _ *Options) { g.noController = true } }

func withCacheDial(dial func(ctx context.Context, network, address string) (net.Conn, error)) rigOption {
	return func(g *rig, _ *Options) { g.cacheDial = dial }
}

func withHeld() rigOption { return func(g *rig, _ *Options) { g.hold.Store(true) } }

func withoutAutoStart() rigOption { return func(g *rig, _ *Options) { g.autoStart.Store(false) } }

func withLeakCheckHello(tag string, installed bool) rigOption {
	return func(g *rig, _ *Options) { g.leakCheckTag, g.leakCheckInstalled = tag, installed }
}

func withRefusedLeakCheck(cause string) rigOption {
	return func(g *rig, _ *Options) { g.refuseLeakCheck = cause }
}

func withSilentLeakCheck() rigOption { return func(g *rig, _ *Options) { g.silentLeakCheck = true } }

func withDeafLauncher() rigOption { return func(g *rig, _ *Options) { g.deafLauncher = true } }

func withCauselessLeakCheck() rigOption {
	return func(g *rig, _ *Options) { g.causelessLeakCheck = true }
}

func withResumesBySession() rigOption { return func(g *rig, _ *Options) { g.resumesBySession = true } }

func withWorkspaceRead(answer shimwire.WorkspaceWorkResult) rigOption {
	return withWorkspaceReadOf(func(shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult { return answer })
}

func withWorkspaceReadOf(answer func(shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult) rigOption {
	return withWorkspaceReading(func(request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
		result := answer(request)
		if result.OK {
			result.SideHeads = true
		}
		return result
	})
}

func withWorkspaceReading(read func(shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult) rigOption {
	return func(g *rig, _ *Options) { g.readsWorkspace, g.workspaceAnswer = true, read }
}

func withHeldStops(release <-chan struct{}) rigOption {
	return func(g *rig, _ *Options) { g.heldStops = release }
}

func withLauncherStops(stopped func(claim.Token, shimwire.LauncherStop)) rigOption {
	return func(g *rig, _ *Options) { g.launcherStops = stopped }
}

func testLaunchers() *launchers { return volumeLaunchers(nil) }

func launcherIssue(token claim.Token) string {
	issue, _ := token.Issue()
	return issue
}

type sandboxHooks struct {
	beforeDelete, afterGet func(name string)
}

func withSandboxHooks(h *sandboxHooks) rigOption { return func(g *rig, _ *Options) { g.hooks = h } }

type hookedDynamic struct {
	dynamic.Interface
	hooks *sandboxHooks
}

func (d hookedDynamic) Resource(gvr schema.GroupVersionResource) dynamic.NamespaceableResourceInterface {
	if gvr != sandboxGVR {
		return d.Interface.Resource(gvr)
	}
	return hookedResource{d.Interface.Resource(gvr), d.hooks}
}

type hookedResource struct {
	dynamic.NamespaceableResourceInterface
	hooks *sandboxHooks
}

func (h hookedResource) Namespace(ns string) dynamic.ResourceInterface {
	return hookedSandboxes{h.NamespaceableResourceInterface.Namespace(ns), h.hooks}
}

type hookedSandboxes struct {
	dynamic.ResourceInterface
	hooks *sandboxHooks
}

func (h hookedSandboxes) Delete(ctx context.Context, name string, opts metav1.DeleteOptions, subresources ...string) error {
	h.hooks.beforeDelete(name)
	return h.ResourceInterface.Delete(ctx, name, opts, subresources...)
}

func (h hookedSandboxes) Get(ctx context.Context, name string, opts metav1.GetOptions, subresources ...string) (*unstructured.Unstructured, error) {
	u, err := h.ResourceInterface.Get(ctx, name, opts, subresources...)
	h.hooks.afterGet(name)
	return u, err
}

func withPodReads(read func(ctx context.Context, name string) error) rigOption {
	return func(g *rig, _ *Options) { g.podReads = read }
}

type hookedKube struct {
	kubernetes.Interface
	read func(ctx context.Context, name string) error
}

func (k hookedKube) CoreV1() corev1client.CoreV1Interface {
	return hookedCore{k.Interface.CoreV1(), k.read}
}

type hookedCore struct {
	corev1client.CoreV1Interface
	read func(ctx context.Context, name string) error
}

func (c hookedCore) Pods(namespace string) corev1client.PodInterface {
	return hookedPods{c.CoreV1Interface.Pods(namespace), c.read}
}

type hookedPods struct {
	corev1client.PodInterface
	read func(ctx context.Context, name string) error
}

func (p hookedPods) Get(ctx context.Context, name string, opts metav1.GetOptions) (*corev1.Pod, error) {
	if err := p.read(ctx, name); err != nil {
		return nil, err
	}
	return p.PodInterface.Get(ctx, name, opts)
}

func withHeldSandboxEvents(release <-chan struct{}, hold func(watch.Event) bool) rigOption {
	return func(g *rig, _ *Options) {
		g.dyn.PrependWatchReactor("sandboxes", func(a k8stesting.Action) (bool, watch.Interface, error) {
			inner, err := sandboxTrackerWatch(g, a)
			if err != nil {
				return true, nil, err
			}
			return true, holdEvents(inner, release, hold), nil
		})
	}
}

func sandboxTrackerWatch(g *rig, a k8stesting.Action) (watch.Interface, error) {
	var opts metav1.ListOptions
	if w, ok := a.(k8stesting.WatchActionImpl); ok {
		opts = w.ListOptions
	}
	return g.dyn.Tracker().Watch(sandboxGVR, a.GetNamespace(), opts)
}

func heldDeletion(event watch.Event) bool { return event.Type == watch.Deleted }

func withHeldPodEvents(release <-chan struct{}, hold func(watch.Event) bool) rigOption {
	return func(g *rig, _ *Options) {
		g.kube.PrependWatchReactor("pods", func(a k8stesting.Action) (bool, watch.Interface, error) {
			var opts metav1.ListOptions
			if w, ok := a.(k8stesting.WatchActionImpl); ok {
				opts = w.ListOptions
			}
			inner, err := g.kube.Tracker().Watch(podsGVR, a.GetNamespace(), opts)
			if err != nil {
				return true, nil, err
			}
			return true, holdEvents(inner, release, hold), nil
		})
	}
}

func heldPodAdd(name string) func(watch.Event) bool {
	return func(event watch.Event) bool {
		pod, ok := event.Object.(*corev1.Pod)
		return ok && event.Type == watch.Added && pod.Name == name
	}
}

type heldEvents struct {
	inner   watch.Interface
	events  chan watch.Event
	done    chan struct{}
	stopped sync.Once
}

func holdEvents(inner watch.Interface, release <-chan struct{}, hold func(watch.Event) bool) *heldEvents {
	h := &heldEvents{inner: inner, events: make(chan watch.Event), done: make(chan struct{})}
	queue := make(chan watch.Event, 1<<12)
	go func() {
		defer close(queue)
		for event := range inner.ResultChan() {
			select {
			case queue <- event:
			case <-h.done:
				return
			}
		}
	}()
	go func() {
		defer close(h.events)
		for event := range queue {
			if hold(event) {
				select {
				case <-release:
				case <-h.done:
					return
				}
			}
			select {
			case h.events <- event:
			case <-h.done:
				return
			}
		}
	}()
	return h
}

func (h *heldEvents) ResultChan() <-chan watch.Event { return h.events }

func (h *heldEvents) Stop() {
	h.stopped.Do(func() {
		close(h.done)
		h.inner.Stop()
	})
}

func newRig(t *testing.T, objects []k8sruntime.Object, options ...rigOption) *rig {
	t.Helper()
	var dynamicObjects []*unstructured.Unstructured
	var kubeObjects []k8sruntime.Object
	for _, object := range objects {
		if u, ok := object.(*unstructured.Unstructured); ok {
			dynamicObjects = append(dynamicObjects, u)
		} else {
			kubeObjects = append(kubeObjects, object)
		}
	}
	g := &rig{
		t: t, spanWaits: true, conns: fake.NewConns(),
		dyn: newDynamic(t, dynamicObjects...), kube: kubefake.NewSimpleClientset(kubeObjects...),
	}
	g.autoStart.Store(true)
	start := rigNow
	g.now.Store(&start)
	g.dyn.PrependReactor("patch", "sandboxes", applySandboxPatches(generationTracker{g.dyn.Tracker()}))
	for _, client := range []*k8stesting.Fake{&g.dyn.Fake, &g.kube.Fake} {
		client.PrependReactor("*", "*", g.record)
	}
	opts := testOptions()
	opts.BootTimeout = 0
	opts.Conns = g.conns
	opts.Now = func() time.Time { return *g.now.Load() }
	for _, option := range options {
		option(g, &opts)
	}
	if opts.BootTimeout == 0 {
		withWaitsToTheirSpan()(g, &opts)
	}
	parent := context.Background()
	if g.spanWaits {
		parent = testwait.Context(t)
	}
	ctx, stop := context.WithCancel(parent)
	t.Cleanup(stop)
	g.ctx, g.stop = ctx, stop
	g.store, _ = opts.Store.(*fakeStore)
	if opts.MarkClient == nil {
		opts.MarkClient = g.rigMarkClient()
	}
	g.opts = opts
	var dyn dynamic.Interface = g.dyn
	var kube kubernetes.Interface = g.kube
	if g.hooks != nil {
		dyn = hookedDynamic{dyn, g.hooks}
	}
	if g.limit != nil {
		dyn, kube = limitedDynamic{dyn, g.limit}, limitedKube{kube, g.limit, g.askedSecret}
	}
	if g.podReads != nil {
		kube = hookedKube{kube, g.podReads}
	}
	if g.eventWrites != nil {
		kube = heldEventsKube{kube, g.eventWrites}
	}
	if g.podLogs != nil {
		kube = probeLogKube{kube, g.podLogs}
	}
	g.clients = runtimeClients{informers: kubeClients{dyn: g.dyn, kube: g.kube}, requests: kubeClients{dyn: dyn, kube: kube}}
	g.countWatches(&g.dyn.Fake, &g.kube.Fake)
	opened := g.openedWatches()
	if g.prober {
		p, err := newProber(ctx, g.clients, opts, clock.Real())
		if err != nil {
			t.Fatal(err)
		}
		g.p, g.r = p, p.r
	} else {
		r, err := configure(opts)
		if err != nil {
			t.Fatal(err)
		}
		r.gatewayClassBoot.Store(testGatewayClassBoot)
		if g.cacheDial != nil {
			r.cacheDial = g.cacheDial
		}
		if g.startClock != nil {
			r.clock = g.startClock
		}
		if err := r.start(ctx, g.clients); err != nil {
			t.Fatal(err)
		}
		g.r = r
	}
	if g.startClock == nil {
		g.r.keptSettledAfter = time.Time{}
	}
	g.awaitWatches(opened)
	if !g.noController {
		go g.control(g.trackerChanges())
	}
	return g
}

var informerResources = []string{"sandboxes", "pods", "services"}

func (g *rig) countWatches(fakes ...*k8stesting.Fake) {
	g.watches = make(map[string]int)
	g.watchOpened = make(chan struct{})
	for _, fake := range fakes {
		rest := slices.Clone(fake.WatchReactionChain)
		fake.PrependWatchReactor("*", func(a k8stesting.Action) (bool, watch.Interface, error) {
			for _, reactor := range rest {
				if !reactor.Handles(a) {
					continue
				}
				handled, w, err := reactor.React(a)
				if !handled {
					continue
				}
				if err == nil {
					g.watchMu.Lock()
					close(g.watchOpened)
					g.watchOpened = make(chan struct{})
					g.watches[a.GetResource().Resource]++
					g.watchMu.Unlock()
				}
				return true, w, err
			}
			return false, nil, nil
		})
	}
}

func (g *rig) openedWatches() map[string]int {
	g.watchMu.Lock()
	defer g.watchMu.Unlock()
	return maps.Clone(g.watches)
}

func (g *rig) awaitWatches(before map[string]int) {
	g.t.Helper()
	for {
		g.watchMu.Lock()
		ready := !slices.ContainsFunc(informerResources, func(resource string) bool {
			return g.watches[resource] <= before[resource]
		})
		opened := g.watchOpened
		g.watchMu.Unlock()
		if ready {
			return
		}
		testwait.Receive(g.t, "the runtime's informers to open their watches", opened)
	}
}

func (g *rig) startWatched(start func() error) {
	g.t.Helper()
	before := g.openedWatches()
	if err := start(); err != nil {
		g.t.Fatal(err)
	}
	g.awaitWatches(before)
}

func newDynamic(t *testing.T, objects ...*unstructured.Unstructured) *dynamicfake.FakeDynamicClient {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(k8sruntime.NewScheme(), map[schema.GroupVersionResource]string{
		sandboxGVR: "SandboxList", crdGVR: "CustomResourceDefinitionList",
	})
	for _, object := range objects {
		gvr := sandboxGVR
		if object.GetKind() == "CustomResourceDefinition" {
			gvr = crdGVR
		}
		if err := dyn.Tracker().Create(gvr, object, object.GetNamespace()); err != nil {
			t.Fatal(err)
		}
	}
	return dyn
}

type generationTracker struct{ k8stesting.ObjectTracker }

func (t generationTracker) Patch(gvr schema.GroupVersionResource, obj k8sruntime.Object, ns string, opts ...metav1.PatchOptions) error {
	if object, err := metaOf(obj); err == nil && gvr == sandboxGVR {
		specChanged, changed := t.changed(gvr, obj, ns, object.GetName())
		if specChanged {
			object.SetGeneration(object.GetGeneration() + 1)
		}
		if changed {
			object.SetResourceVersion(nextRigVersion())
		}
	}
	return t.ObjectTracker.Patch(gvr, obj, ns, opts...)
}

func (t generationTracker) changed(gvr schema.GroupVersionResource, obj k8sruntime.Object, ns, name string) (spec, any bool) {
	stored, err := t.ObjectTracker.Get(gvr, ns, name)
	if err != nil {
		return true, true
	}
	before, isBefore := stored.(*unstructured.Unstructured)
	after, isAfter := obj.(*unstructured.Unstructured)
	if !isBefore || !isAfter {
		return true, true
	}
	before, after = before.DeepCopy(), after.DeepCopy()
	unstructured.RemoveNestedField(before.Object, "metadata", "resourceVersion")
	unstructured.RemoveNestedField(after.Object, "metadata", "resourceVersion")
	return !reflect.DeepEqual(before.Object["spec"], after.Object["spec"]), !reflect.DeepEqual(before.Object, after.Object)
}

var rigVersions atomic.Int64

func nextRigVersion() string { return fmt.Sprintf("rig-rv-%d", rigVersions.Add(1)) }

func applySandboxPatches(tracker k8stesting.ObjectTracker) k8stesting.ReactionFunc {
	apply := k8stesting.ObjectReaction(tracker)
	return func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		handled, object, err := apply(a)
		if patch, ok := a.(k8stesting.PatchAction); ok && errors.Is(err, jsonpatch.ErrTestFailed) {
			return handled, nil, fenceRefused(patch.GetName())
		}
		return handled, object, err
	}
}

func (g *rig) advance(d time.Duration) {
	next := g.now.Load().Add(d)
	g.now.Store(&next)
}

func (g *rig) step(fc *clocktest.Fake, ended func() bool) {
	g.t.Helper()
	fc.Advance(recheckInterval)
	awaitArmedAt(g.t, fc, "a check of the runtime's wait", fc.Now().Add(recheckInterval), ended)
}

func awaitArmedAt(t testing.TB, fc *clocktest.Fake, what string, at time.Time, ended func() bool) {
	t.Helper()
	testwait.Eventually(t, what+", a deadline armed for "+at.Format(time.RFC3339Nano), func() bool {
		return (ended != nil && ended()) || slices.ContainsFunc(fc.Armed(), at.Equal)
	})
}

func (g *rig) record(a k8stesting.Action) (bool, k8sruntime.Object, error) {
	entry := action{verb: a.GetVerb(), resource: a.GetResource().Resource, subresource: a.GetSubresource()}
	switch typed := a.(type) {
	case k8stesting.CreateAction:
		if object, err := metaOf(typed.GetObject()); err == nil {
			entry.name = object.GetName()
			if object.GetUID() == "" {
				object.SetUID(types.UID(fmt.Sprintf("uid-%s-%d", entry.resource, g.uids.Add(1))))
			}
			if created := object.GetCreationTimestamp(); created.IsZero() {
				object.SetCreationTimestamp(metav1.NewTime(*g.now.Load()))
			}
			if entry.resource == sandboxGVR.Resource && object.GetResourceVersion() == "" || entry.resource == "secrets" && strings.HasPrefix(entry.name, poolNamePrefix) && (entry.verb == "update" || object.GetResourceVersion() == "") {
				object.SetResourceVersion(nextRigVersion())
			}
			entry.object = typed.GetObject().DeepCopyObject()
		}
	case k8stesting.PatchAction:
		entry.name, entry.patch = typed.GetName(), string(typed.GetPatch())
	case k8stesting.DeleteAction:
		entry.name = typed.GetName()
	case k8stesting.GetAction:
		entry.name = typed.GetName()
	}
	if entry.verb != "list" && entry.verb != "watch" {
		g.mu.Lock()
		g.actions = append(g.actions, entry)
		g.mu.Unlock()
	}
	return false, nil, nil
}

func metaOf(object k8sruntime.Object) (metav1.Object, error) {
	if u, ok := object.(*unstructured.Unstructured); ok {
		return u, nil
	}
	accessor, ok := object.(metav1.Object)
	if !ok {
		return nil, fmt.Errorf("%T has no metadata", object)
	}
	return accessor, nil
}

func (g *rig) writes() []action {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []action
	for _, a := range g.actions {
		if a.verb != "get" {
			out = append(out, a)
		}
	}
	return out
}

func sandboxRemakes(g *rig, name string) []string {
	var made []string
	for _, w := range g.writes() {
		if w.resource == "sandboxes" && w.name == name && (w.verb == "delete" || w.verb == "create") {
			made = append(made, w.verb)
		}
	}
	return made
}

func (g *rig) requests() []action {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.actions)
}

func (g *rig) clearActions() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.actions = nil
}

func (g *rig) control(changed <-chan struct{}) {
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	terminating := map[types.UID]time.Time{}
	services := map[string]types.UID{}
	settled, settledHold := false, false
	for {
		select {
		case <-g.ctx.Done():
			return
		case <-changed:
			settled = false
		case <-tick.C:
		}
		pass := g.started.Add(1)
		hold := g.hold.Load()
		select {
		case <-changed:
			settled = false
		default:
		}
		if !settled || hold != settledHold || len(terminating) > 0 {
			settled, settledHold = g.reconcile(hold, terminating, services), hold
		}
		g.passed.Store(pass)
	}
}

func (g *rig) trackerChanges() <-chan struct{} {
	g.t.Helper()
	changed := make(chan struct{}, 1)
	for _, watched := range []struct {
		tracker k8stesting.ObjectTracker
		gvr     schema.GroupVersionResource
	}{{g.dyn.Tracker(), sandboxGVR}, {g.kube.Tracker(), podsGVR}, {g.kube.Tracker(), servicesGVR}} {
		w, err := watched.tracker.Watch(watched.gvr, testNamespace)
		if err != nil {
			g.t.Fatal(err)
		}
		go func() {
			defer w.Stop()
			for {
				select {
				case <-g.ctx.Done():
					return
				case _, ok := <-w.ResultChan():
					if !ok {
						return
					}
					select {
					case changed <- struct{}{}:
					default:
					}
				}
			}
		}()
	}
	return changed
}

func (g *rig) reconcile(hold bool, terminating map[types.UID]time.Time, services map[string]types.UID) bool {
	list, err := g.dyn.Tracker().List(sandboxGVR, sandboxGVR.GroupVersion().WithKind("Sandbox"), testNamespace)
	if err != nil {
		return false
	}
	items, _ := list.(*unstructured.UnstructuredList)
	if items == nil {
		return false
	}
	settled := true
	seen := map[types.UID]bool{}
	live := map[types.UID]bool{}
	for i := range items.Items {
		s, err := decodeSandbox(&items.Items[i])
		if err != nil || s.DeletionTimestamp != nil {
			continue
		}
		live[s.UID] = true
		if s.Spec.Service != nil && *s.Spec.Service {
			if _, err := g.kube.Tracker().Get(servicesGVR, testNamespace, s.Name); err != nil {
				if g.kube.Tracker().Add(cacheService(s.Name, s.UID)) == nil {
					services[s.Name] = s.UID
				}
			}
		}
		pod := g.pod(s.Name)
		if pod != nil {
			seen[pod.UID] = true
		}
		owned := ownedBy(pod, s.UID)
		switch {
		case owned && pod.DeletionTimestamp != nil:
			if started, ok := terminating[pod.UID]; ok && time.Since(started) >= time.Duration(g.suspendDelay.Load()) {
				_ = g.kube.Tracker().Delete(podsGVR, testNamespace, pod.Name)
			}
		case s.mode() == modeSuspended && owned:
			if _, ok := terminating[pod.UID]; !ok && g.stillMode(s, modeSuspended) {
				terminating[pod.UID] = time.Now()
				g.update(pod, func(p *corev1.Pod) { now := metav1.Now(); p.DeletionTimestamp = &now })
			}
		case s.mode() == modeSuspended && pod == nil:
			settled = g.reportSuspended(s, items.GetResourceVersion()) && settled
		case s.mode() == modeRunning && pod == nil && !hold && g.stillMode(s, modeRunning):
			if g.beforePodCreate != nil {
				g.beforePodCreate(s)
				if g.ctx.Err() != nil {
					return false
				}
			}
			g.createPod(s)
		}
	}
	for uid := range terminating {
		if !seen[uid] {
			delete(terminating, uid)
		}
	}
	for name, uid := range services {
		if !live[uid] {
			_ = g.kube.Tracker().Delete(servicesGVR, testNamespace, name)
			delete(services, name)
		}
	}
	return settled
}

func (g *rig) stillMode(s *sandbox, mode string) bool {
	current := g.sandbox(s.Name)
	return current != nil && current.UID == s.UID && current.DeletionTimestamp == nil && current.mode() == mode
}

func (g *rig) reportSuspended(s *sandbox, listVersion string) bool {
	if c := s.condition(conditionSuspended); c != nil && c.Status == metav1.ConditionTrue {
		return true
	}
	if !g.dyn.TryLock() {
		return false
	}
	defer g.dyn.Unlock()
	g.trackerEdits.Lock()
	defer g.trackerEdits.Unlock()
	tracker := g.dyn.Tracker()
	object, err := tracker.Get(sandboxGVR, testNamespace, s.Name)
	if err != nil {
		return true
	}
	u := object.(*unstructured.Unstructured)
	if u.GetUID() != s.UID || u.GetGeneration() != s.Generation || u.GetDeletionTimestamp() != nil {
		return true
	}
	mode, _, _ := unstructured.NestedString(u.Object, "spec", "operatingMode")
	if mode != modeSuspended {
		return true
	}
	var status sandboxStatus
	if fields, ok := u.Object["status"].(map[string]any); ok {
		if err := k8sruntime.DefaultUnstructuredConverter.FromUnstructured(fields, &status); err != nil {
			g.t.Errorf("read Sandbox %s status: %v", s.Name, err)
			return true
		}
	}
	if !meta.SetStatusCondition(&status.Conditions, metav1.Condition{
		Type: conditionSuspended, Status: metav1.ConditionTrue, ObservedGeneration: s.Generation,
		LastTransitionTime: metav1.NewTime(*g.now.Load()), Reason: "PodTerminated",
		Message: "Pod has been terminated. Sandbox is suspended",
	}) {
		return true
	}
	fields, err := k8sruntime.DefaultUnstructuredConverter.ToUnstructured(&status)
	if err != nil {
		g.t.Errorf("encode Sandbox %s status: %v", s.Name, err)
		return true
	}
	u.Object["status"] = fields
	u.SetResourceVersion(listVersion)
	if err := tracker.Update(sandboxGVR, u, testNamespace); err != nil && !apierrors.IsNotFound(err) {
		g.t.Errorf("report Sandbox %s suspended: %v", s.Name, err)
	}
	return true
}

func (g *rig) setHold(on bool) {
	g.t.Helper()
	g.hold.Store(on)
	if g.noController {
		return
	}
	after := g.started.Load() + 1
	g.eventually("a pass of the controller stand-in that began after its hold changed", func() bool {
		return g.passed.Load() >= after
	})
}

var servicesGVR = corev1.SchemeGroupVersion.WithResource("services")

var podsGVR = corev1.SchemeGroupVersion.WithResource("pods")

func (g *rig) createPod(s *sandbox) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: s.Name, Namespace: testNamespace, Labels: s.Spec.PodTemplate.Metadata.Labels,
			UID:               types.UID(fmt.Sprintf("uid-pod-%d", g.uids.Add(1))),
			CreationTimestamp: metav1.NewTime(*g.now.Load()),
			OwnerReferences:   []metav1.OwnerReference{{APIVersion: "agents.x-k8s.io/v1beta1", Kind: "Sandbox", Name: s.Name, UID: s.UID, Controller: new(true)}},
		},
		Spec:   s.Spec.PodTemplate.Spec,
		Status: corev1.PodStatus{Phase: corev1.PodPending},
	}
	if g.autoStart.Load() {
		pod.Spec.NodeName = "ip-192-0-2-7"
		pod.Status = runningStatusOf(pod.Spec)
	}
	reconnect := g.wantedRolesOf(s.Name)
	_ = g.kube.Tracker().Add(pod)
	if pod.Labels[labelPool] == poolGuest {
		g.connectPool(s.Name, pod.UID)
	}
	for _, token := range reconnect {
		g.connect(token)
	}
}

func (g *rig) wantedRolesOf(name string) []claim.Token {
	g.commandsMu.Lock()
	wanted := slices.Collect(maps.Keys(g.wanted))
	g.commandsMu.Unlock()
	var reconnect []claim.Token
	for _, token := range wanted {
		if g.r.sandboxOf(token) == name {
			reconnect = append(reconnect, token)
		}
	}
	return reconnect
}

func (g *rig) connectPool(name string, uid types.UID) {
	var token string
	if v := g.secret(poolSecretName(name)); v != nil {
		token = string(v.Data[LauncherTokenFile])
	}
	g.connectPoolWithToken(name, uid, token)
}

func (g *rig) connectPoolWithToken(name string, uid types.UID, token string) {
	session := g.r.pool.accept(name, shimwire.LauncherHello{LauncherID: "pool-test-" + name, PodUID: string(uid), Pool: true, Token: token})
	g.servePool(name, session)
}

func (g *rig) servePool(name string, session *poolSession) {
	server, client := net.Pipe()
	g.t.Cleanup(func() { _ = client.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	go func() {
		writer := shimwire.NewWriter(client)
		reader := bufio.NewReader(client)
		adoptedFor := ""
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				return
			}
			adopt, ok := frame.(shimwire.LauncherAdopt)
			if !ok {
				return
			}
			g.mu.Lock()
			g.actions = append(g.actions, action{verb: "launcher_adopt", resource: "pool", name: name, patch: adopt.Issue})
			g.mu.Unlock()
			g.commandsMu.Lock()
			if g.adoptions == nil {
				g.adoptions = map[string][]shimwire.LauncherAdopt{}
			}
			g.adoptions[name] = append(g.adoptions[name], adopt)
			g.commandsMu.Unlock()
			answer := shimwire.LauncherAdoptResult{ID: adopt.ID, Issue: adoptedFor}
			first := false
			switch err := adopt.Validate(); {
			case err != nil:
				answer.Error = err.Error()
			case adoptedFor != "" && adoptedFor != adopt.Issue:
				answer.Error = "adopted for " + adoptedFor
			case g.poolRefuses.Load():
				answer.Error = "the workspace could not be provisioned"
			default:
				first = adoptedFor == ""
				adoptedFor, answer.Issue, answer.OK = adopt.Issue, adopt.Issue, true
			}
			if first {
				for _, token := range g.wantedRolesOf(name) {
					g.connect(token)
				}
			}
			if err := writer.WriteFrame(answer); err != nil {
				return
			}
		}
	}()
}

func (g *rig) adoptionsOf(name string) []shimwire.LauncherAdopt {
	g.commandsMu.Lock()
	defer g.commandsMu.Unlock()
	return slices.Clone(g.adoptions[name])
}

func runningStatus() corev1.PodStatus {
	return runningStatusOf(corev1.PodSpec{Containers: []corev1.Container{{Name: runtime.IssuePodContainer}}})
}

func runningStatusOf(spec corev1.PodSpec) corev1.PodStatus {
	status := corev1.PodStatus{
		Phase: corev1.PodRunning,
		InitContainerStatuses: []corev1.ContainerStatus{{
			Name: initContainer, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0, Reason: "Completed"}},
		}},
	}
	for _, c := range spec.Containers {
		status.ContainerStatuses = append(status.ContainerStatuses, corev1.ContainerStatus{
			Name: c.Name, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(rigNow)}},
		})
	}
	return status
}

func (g *rig) reportLauncher(token claim.Token, state shimwire.LauncherState) {
	g.t.Helper()
	pod := g.pod(g.r.sandboxOf(token))
	if pod == nil {
		g.t.Fatal("cannot report launcher state without its pod")
	}
	s := g.r.launchers.Accept(token, launcherIssue(token), g.keptSince(token), shimwire.LauncherHello{LauncherID: "test-" + string(token), PodUID: string(pod.UID)})
	launcher, _ := serveLauncherPipe(g.t, s)
	sendFrame(g.t, launcher, state)
	g.eventually("the launcher's state to be read", s.Ready)
}

func (g *rig) pod(name string) *corev1.Pod {
	object, err := g.kube.Tracker().Get(podsGVR, testNamespace, name)
	if err != nil {
		return nil
	}
	return object.(*corev1.Pod)
}

func (g *rig) update(pod *corev1.Pod, edit func(*corev1.Pod)) {
	next := pod.DeepCopy()
	edit(next)
	if err := g.kube.Tracker().Update(podsGVR, next, testNamespace); err != nil && !apierrors.IsNotFound(err) {
		g.t.Errorf("update pod %s: %v", pod.Name, err)
	}
}

func (g *rig) editPod(name, what string, edit func(*corev1.Pod)) {
	g.t.Helper()
	want := g.pod(name).DeepCopy()
	edit(want)
	g.update(g.pod(name), edit)
	g.eventually(what, func() bool {
		p := g.r.storedPod(name)
		return p != nil && reflect.DeepEqual(p.Status, want.Status) && (p.DeletionTimestamp == nil) == (want.DeletionTimestamp == nil)
	})
}

func (g *rig) suspendedCopy(name string, options ...rigOption) (*rig, *unstructured.Unstructured) {
	g.t.Helper()
	object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
	if err != nil {
		g.t.Fatal(err)
	}
	suspended := object.(*unstructured.Unstructured).DeepCopy()
	suspended.SetResourceVersion("")
	suspended.SetUID("uid-sandbox-suspended")
	if err := unstructured.SetNestedField(suspended.Object, modeSuspended, "spec", "operatingMode"); err != nil {
		g.t.Fatal(err)
	}
	pod := g.pod(name).DeepCopy()
	pod.ResourceVersion = ""
	pod.OwnerReferences[0].UID = suspended.GetUID()
	g.stop()
	return newRig(g.t, []k8sruntime.Object{suspended, pod}, append([]rigOption{withoutController()}, options...)...), suspended
}

func (g *rig) sandbox(name string) *sandbox {
	object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
	if err != nil {
		return nil
	}
	s, err := decodeSandbox(object.(*unstructured.Unstructured))
	if err != nil {
		g.t.Fatal(err)
	}
	return s
}

func (g *rig) initFailed(loc runtime.Locator) bool {
	g.t.Helper()
	v, err := g.r.view(loc.Sandbox.Name)
	if err != nil {
		g.t.Fatal(err)
	}
	return g.r.verdict(g.ctx, loc, v).initFailed
}

func (g *rig) secret(name string) *corev1.Secret {
	object, err := g.kube.Tracker().Get(corev1.SchemeGroupVersion.WithResource("secrets"), testNamespace, name)
	if err != nil {
		return nil
	}
	return object.(*corev1.Secret)
}

func (g *rig) eventually(what string, ok func() bool) {
	g.t.Helper()
	testwait.Eventually(g.t, what, ok)
}

func (g *rig) spawn(spec runtime.SpawnSpec) runtime.Locator {
	g.t.Helper()
	g.launcher(spec.Claim)
	loc, err := g.r.Spawn(g.ctx, spec)
	if err != nil {
		g.t.Fatalf("spawn %s: %v", spec.Claim, err)
	}
	return loc
}

func (g *rig) relaunchOnNewPod(prev runtime.Locator, spec *runtime.SpawnSpec) runtime.Locator {
	g.t.Helper()
	next := g.resumeNext(prev, spec)
	if next.Sandbox.PodUID == prev.Sandbox.PodUID {
		g.t.Fatalf("the relaunch kept the pod %s, want a pod of its own", prev.Sandbox.PodUID)
	}
	return next
}

func (g *rig) resumeNext(prev runtime.Locator, spec *runtime.SpawnSpec) runtime.Locator {
	g.t.Helper()
	*spec = nextGeneration(*spec, spec.Generation+1)
	resumed := *spec
	resumed.ResumeSessionFile = resumeSession
	next, err := g.r.Resume(g.ctx, &prev, resumed)
	if err != nil {
		g.t.Fatalf("relaunch at generation %d: %v", spec.Generation, err)
	}
	return next
}

func nextGeneration(spec runtime.SpawnSpec, generation uint64) runtime.SpawnSpec {
	spec.Generation, spec.BootToken = generation, fmt.Sprintf("boot-%s-g%d", spec.Claim, generation)
	return spec
}

func (g *rig) recreatePod(name, bound string) string {
	g.t.Helper()
	reconnect := g.wantedRolesOf(name)
	if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
		g.t.Fatal(err)
	}
	var recreated string
	g.eventually("the pod store to hold the pod the controller recreated", func() bool {
		pod := g.r.storedPod(name)
		if pod == nil || string(pod.UID) == bound {
			return false
		}
		recreated = string(pod.UID)
		return true
	})
	g.eventually(fmt.Sprintf("a ready, open launcher session from the recreated pod %s for each of %v", recreated, reconnect), func() bool {
		for _, token := range reconnect {
			if _, ready := g.r.launchers.State(token, recreated); !ready {
				return false
			}
		}
		return true
	})
	return recreated
}

func (g *rig) launcher(token claim.Token) {
	g.t.Helper()
	g.commandsMu.Lock()
	if g.wanted == nil {
		g.wanted = map[claim.Token]bool{}
	}
	g.wanted[token] = true
	g.commandsMu.Unlock()
	pod := g.pod(g.r.sandboxOf(token))
	if launcherSessionOf(g, token) != nil || pod == nil {
		return
	}
	if slot, ok := token.Slot(); ok {
		if secret := g.secret(roleSecretName(pod.Name, launcherOf(slot))); secret != nil {
			if bound := secret.Annotations[launcherPodUIDAnnotation]; bound != "" && bound != string(pod.UID) {
				return
			}
		}
	}
	g.connect(token)
}

func launcherSessionOf(g *rig, token claim.Token) *launcherconn.Session {
	for _, session := range g.r.launchers.Sessions() {
		if session.Token == token {
			return session
		}
	}
	return nil
}

func launcherFirstState(running uint64) shimwire.LauncherState {
	if running == 0 {
		return shimwire.LauncherState{}
	}
	return shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: running, PID: 42}}
}

func answerGeneration(command shimwire.Frame, running *uint64) (answers []shimwire.Frame, started bool) {
	switch command := command.(type) {
	case shimwire.LauncherStart:
		if *running != 0 {
			return []shimwire.Frame{shimwire.LauncherStartResult{ID: command.ID, Error: fmt.Sprintf("generation %d is still running", *running)}}, false
		}
		*running = command.Generation
		state := shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: command.Generation, PID: 42}}
		result := shimwire.LauncherStartResult{ID: command.ID, OK: true, RunningGeneration: command.Generation}
		if command.PreparedHarness != "" {
			if command.Agent != nil && command.Agent.Program == shimwire.AgentProgramClaudeCode {
				conversation := command.Agent.Conversation
				if conversation == "" {
					conversation = claudelaunch.NewSessionID()
				}
				state.Child.Agent = &shimwire.LauncherAgent{Session: conversation, Conversation: conversation}
			}
			state.LastStart = &result
			return []shimwire.Frame{state, result}, true
		}
		return []shimwire.Frame{result, state}, true
	case shimwire.LauncherStop:
		if *running != 0 && *running != command.Generation {
			return []shimwire.Frame{shimwire.LauncherStopResult{ID: command.ID, Error: fmt.Sprintf("generation %d is running, not %d", *running, command.Generation)}}, false
		}
		stopped := *running
		*running = 0
		state := shimwire.LauncherState{}
		if stopped != 0 {
			state.LastExit = &shimwire.LauncherExit{Generation: stopped, Code: 143, Signal: "terminated"}
		}
		return []shimwire.Frame{shimwire.LauncherStopResult{ID: command.ID, OK: true}, state}, false
	case shimwire.LauncherRefreshGitHub:
		return []shimwire.Frame{shimwire.LauncherRefreshGitHubResult{ID: command.ID, OK: true}}, false
	}
	return nil, false
}

func (g *rig) connect(token claim.Token) { g.connectRunning(token, 0) }

func (g *rig) connectRunning(token claim.Token, running uint64) {
	g.connectWithState(token, launcherFirstState(running))
}

func (g *rig) connectWithState(token claim.Token, initial shimwire.LauncherState) {
	g.connectWithIdentity(token, initial, "test-"+string(token))
}

func (g *rig) connectWithIdentity(token claim.Token, initial shimwire.LauncherState, identity string) {
	pod := g.pod(g.r.sandboxOf(token))
	prepareHarness := g.prepareHarness
	var credential string
	if slot, ok := token.Slot(); ok {
		if v := g.secret(roleSecretName(pod.Name, launcherOf(slot))); v != nil {
			credential = string(v.Data[LauncherTokenFile])
		}
	}
	session := g.r.launchers.Accept(token, launcherIssue(token), g.keptSince(token), shimwire.LauncherHello{
		LauncherID: identity, PodUID: string(pod.UID), Token: credential,
		LeakCheckTag: g.leakCheckTag, LeakCheckInstalled: g.leakCheckInstalled, ResumesBySession: g.resumesBySession,
		ReadsWorkspace: g.readsWorkspace, NestedFiles: g.nestedFiles,
		TaskWorktrees: g.taskWorktrees, AgentPrograms: g.agentPrograms, SendsReports: !g.givesReports,
		DispatchTaskStart:   !g.lacksTaskStart,
		CredentialWait:      !g.legacyCredentialHello,
		PreparesHarnesses:   prepareHarness != nil,
		PreparedAgentClaude: g.preparedAgentClaude && prepareHarness != nil,
		EnvoyProgram:        g.envoyProgram,
		GitHubHandoff:       prepareHarness != nil && g.legacyGitHubHandoff && !g.legacyCredentialHello,
		GitHubFileHandoff:   prepareHarness != nil && !g.legacyGitHubHandoff && !g.legacyCredentialHello,
		DefaultOMP:          g.defaultOMP,
	})
	g.serveRole(session, initial)
}

func (g *rig) serveRole(session *launcherconn.Session, initial shimwire.LauncherState) {
	token := session.Token
	var running uint64
	if initial.Child != nil {
		running = initial.Child.Generation
	}
	server, client := net.Pipe()
	if g.wrapLauncherConn != nil {
		server = g.wrapLauncherConn(token, server)
	}
	prepareHarness, refuseReplacement, preserveReplacement := g.prepareHarness, g.refuseReplacement, g.preserveReplacement
	g.t.Cleanup(func() { _ = client.Close() })
	served := make(chan struct{})
	go func() {
		defer close(served)
		session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	}()
	go func() {
		writer := shimwire.NewWriter(client)
		g.roleWriters.Store(session, writer)
		defer g.roleWriters.Delete(session)
		_ = writer.WriteFrame(initial)
		if g.deafLauncher {
			<-g.ctx.Done()
			return
		}
		checks := map[string]map[int]bool{}
		installed := g.leakCheckInstalled
		reader := bufio.NewReader(client)
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				return
			}
			g.commandsMu.Lock()
			if g.commands == nil {
				g.commands = map[claim.Token][]shimwire.Frame{}
			}
			g.commands[token] = append(g.commands[token], frame)
			holdStart := g.holdStart
			g.commandsMu.Unlock()
			switch command := frame.(type) {
			case shimwire.LauncherPrepareHarness:
				if prepareHarness == nil {
					return
				}
				_ = writer.WriteFrame(prepareHarness(session.PodUID, command))
			case shimwire.LauncherDiscardHarness:
				_ = writer.WriteFrame(shimwire.LauncherPrepareHarnessResult{ID: command.ID, OK: true})
			case shimwire.LauncherStart, shimwire.LauncherStop, shimwire.LauncherRefreshGitHub:
				if _, start := frame.(shimwire.LauncherStart); start && holdStart != nil {
					select {
					case <-holdStart:
					case <-g.ctx.Done():
						return
					}
				}
				if _, stop := frame.(shimwire.LauncherStop); stop && g.heldStops != nil {
					<-g.heldStops
				}
				if stop, ok := frame.(shimwire.LauncherStop); ok && g.launcherStops != nil {
					g.launcherStops(token, stop)
				}
				if start, ok := frame.(shimwire.LauncherStart); ok && g.refuseTaskCheckout &&
					shimwire.EnvValue(start.Env, workspace.TaskWorktreeNameVariable) != "" {
					_ = writer.WriteFrame(shimwire.LauncherStartResult{ID: start.ID, Error: "assigned checkout unavailable",
						CheckoutUnavailable: true, Disposition: g.checkoutDisposition})
					continue
				}
				start, starting := frame.(shimwire.LauncherStart)
				replacing := starting && start.Replace != nil
				if replacing && preserveReplacement {
					_ = writer.WriteFrame(shimwire.LauncherStartResult{ID: start.ID, Error: "cannot open the selected session", PreservedGeneration: running})
					continue
				}
				if replacing && start.AwaitCredential {
					running = 0
					if err := writer.WriteFrame(shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: start.Replace.Generation}}); err != nil {
						return
					}
					challenge := shimwire.LauncherStartResult{ID: start.ID, Challenge: "retirement", StoppedGeneration: start.Replace.Generation}
					if err := writer.WriteFrame(challenge); err != nil {
						return
					}
					raw, err := reader.ReadBytes('\n')
					if err != nil {
						return
					}
					frame, err := shimwire.Decode(raw)
					ready, ok := frame.(shimwire.LauncherCredentialReady)
					if err != nil || !ok || ready.ID != start.ID || ready.Challenge != challenge.Challenge {
						return
					}
					g.commandsMu.Lock()
					g.commands[token] = append(g.commands[token], ready)
					g.commandsMu.Unlock()
					if !ready.Ready && refuseReplacement == nil {
						result := shimwire.LauncherStartResult{ID: start.ID, Error: "the replacement credential was refused"}
						_ = writer.WriteFrame(shimwire.LauncherState{LastStart: &result, LastExit: &shimwire.LauncherExit{Generation: start.Replace.Generation}})
						_ = writer.WriteFrame(result)
						continue
					}
				}
				if replacing && refuseReplacement != nil {
					running = 0
					result := shimwire.LauncherStartResult{ID: start.ID, Error: "relocate session socket", Recovery: refuseReplacement}
					_ = writer.WriteFrame(shimwire.LauncherState{LastStart: &result, LastExit: &shimwire.LauncherExit{Generation: start.Replace.Generation}})
					_ = writer.WriteFrame(result)
					continue
				}
				answers, _ := answerGeneration(frame, &running)
				for _, answer := range answers {
					_ = writer.WriteFrame(answer)
				}
			case shimwire.LauncherLeakCheck:
				switch {
				case g.silentLeakCheck:
				case g.causelessLeakCheck:
					_ = writer.WriteFrame(shimwire.LauncherLeakCheckResult{ID: command.ID, Index: command.Index})
				case g.refuseLeakCheck != "":
					_ = writer.WriteFrame(shimwire.LauncherLeakCheckResult{ID: command.ID, Index: command.Index, Error: g.refuseLeakCheck})
				default:
					if checks[command.ID] == nil {
						checks[command.ID] = map[int]bool{}
					}
					checks[command.ID][command.Index] = true
					installed = installed || len(checks[command.ID]) == command.Count
					_ = writer.WriteFrame(shimwire.LauncherLeakCheckResult{ID: command.ID, Index: command.Index, OK: true, Installed: installed})
				}
			case shimwire.WorkspaceWork:
				var answer shimwire.WorkspaceWorkResult
				if g.workspaceAnswer != nil {
					answer = g.workspaceAnswer(command)
				}
				answer.ID = command.ID
				_ = writer.WriteFrame(answer)
			}
		}
	}()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	for !session.Ready() {
		select {
		case <-time.After(testwait.Poll):
		case <-served:
			return
		case <-timer.C:
			g.t.Errorf("the fake launcher of %s sent its first state, and the runtime had not read it 10s later", token)
			return
		}
	}

}

func (g *rig) keptSince(token claim.Token) time.Time {
	object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, SandboxName(token))
	if err != nil {
		return time.Time{}
	}
	u, ok := object.(*unstructured.Unstructured)
	if !ok {
		return time.Time{}
	}
	s, err := decodeSandbox(u)
	if err != nil {
		return time.Time{}
	}
	return keptVolumeSince(s)
}

func (g *rig) issueLaunchers(token claim.Token) {
	g.t.Helper()
	issue, _, ok := token.Cut()
	if !ok {
		g.t.Fatalf("%s names no role", token)
	}
	for _, sibling := range claim.Roles {
		g.launcher(claim.Token(issue + "-" + string(sibling)))
	}
}

func (g *rig) sent(token claim.Token) []shimwire.Frame {
	g.commandsMu.Lock()
	defer g.commandsMu.Unlock()
	return slices.Clone(g.commands[token])
}

func (g *rig) workspaceReadsSent() []shimwire.WorkspaceWork {
	g.commandsMu.Lock()
	defer g.commandsMu.Unlock()
	var reads []shimwire.WorkspaceWork
	for _, token := range slices.Sorted(maps.Keys(g.commands)) {
		for _, frame := range g.commands[token] {
			if read, ok := frame.(shimwire.WorkspaceWork); ok {
				reads = append(reads, read)
			}
		}
	}
	return reads
}

func sandboxObject(t *testing.T, name, uid, mode string, labels map[string]string, conditions ...metav1.Condition) *unstructured.Unstructured {
	t.Helper()
	s := sandbox{
		TypeMeta: metav1.TypeMeta{APIVersion: "agents.x-k8s.io/v1beta1", Kind: "Sandbox"},
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: testNamespace, UID: types.UID(uid), Labels: labels, Generation: 2, ResourceVersion: "1",
			CreationTimestamp: metav1.NewTime(time.Date(2026, 9, 23, 11, 0, 0, 0, time.UTC)),
		},
		Spec:   sandboxSpec{OperatingMode: mode, PodTemplate: podTemplate{Metadata: podMetadata{Labels: labels}}},
		Status: sandboxStatus{Conditions: conditions},
	}
	u, err := encodeSandbox(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func withSupersededDisk(t *testing.T, u *unstructured.Unstructured) *unstructured.Unstructured {
	t.Helper()
	return withClaimTemplate(t, u, issueVolume)
}

func withClaimTemplate(t *testing.T, u *unstructured.Unstructured, name string) *unstructured.Unstructured {
	t.Helper()
	labels := map[string]any{}
	for key, value := range u.GetLabels() {
		labels[key] = value
	}
	template := map[string]any{"metadata": map[string]any{"name": name, "labels": labels}}
	if err := unstructured.SetNestedSlice(u.Object, []any{template}, "spec", "volumeClaimTemplates"); err != nil {
		t.Fatal(err)
	}
	return u
}

func keptVolumes(kind SandboxType, canaries ...string) func(*Options) {
	return func(o *Options) {
		o.Sandbox = SandboxConfig{Type: kind, CanaryIssues: canaries, MicroVM: keptMicroVM()}
	}
}

func withKeptTemplate(t *testing.T, u *unstructured.Unstructured, kept bool, edits ...func(*corev1.PersistentVolumeClaimSpec)) *unstructured.Unstructured {
	t.Helper()
	labels := map[string]string{labelProject: u.GetLabels()[labelProject], labelIssue: u.GetLabels()[labelIssue]}
	if kept {
		labels[labelVolume] = volumeKept
	}
	class := testMicroVMStorageClass
	spec := corev1.PersistentVolumeClaimSpec{
		AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
		StorageClassName: &class,
		Resources:        corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: testOptions().IssueVolume}},
	}
	for _, edit := range edits {
		edit(&spec)
	}
	template, err := k8sruntime.DefaultUnstructuredConverter.ToUnstructured(&volumeClaimTemplate{
		Metadata: volumeClaimMetadata{Name: issueVolume, Labels: labels}, Spec: spec,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedSlice(u.Object, []any{template}, "spec", "volumeClaimTemplates"); err != nil {
		t.Fatal(err)
	}
	return u
}

func podObject(name, uid, ownerUID string, labels map[string]string, status corev1.PodStatus) *corev1.Pod {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace, UID: types.UID(uid), Labels: labels},
		Spec: corev1.PodSpec{Volumes: []corev1.Volume{{
			Name: providersVolume,
			VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
				SecretName: ProvidersSecretName(testProject),
				Items:      []corev1.KeyToPath{{Key: testSessionDSNKey, Path: ompsessions.DSNFileName}},
			}},
		}}},
		Status: status,
	}
	if ownerUID != "" {
		pod.OwnerReferences = []metav1.OwnerReference{{
			APIVersion: "agents.x-k8s.io/v1beta1", Kind: "Sandbox", Name: name, UID: types.UID(ownerUID), Controller: new(true),
		}}
	}
	return pod
}

func issueDiskName(t claim.Token) string { return SandboxName(t) + "-" + issueVolume }

func claimLabels(_ claim.Role) map[string]string {
	return map[string]string{labelProject: testProject, labelTree: testTree, labelIssue: testTree}
}

func sandboxLocator(token claim.Token, uid string) runtime.Locator {
	slot, ok := token.Slot()
	role := claim.Role(slot)
	if !ok {
		panic("test token has no role")
	}
	return runtime.Locator{
		Runtime:     runtime.RuntimeSandbox,
		Claim:       token,
		Incarnation: runtime.SandboxIncarnation(uid, 1),
		Sandbox:     &runtime.SandboxLocator{Namespace: testNamespace, Name: SandboxName(token), PodUID: uid, Container: podContainer(role), Generation: 1},
	}
}

func isMergePatch(body string) bool {
	return strings.HasPrefix(strings.TrimSpace(body), "{")
}

func addressRecordPatch(body string) bool {
	var patch struct {
		Metadata struct {
			UID         string            `json:"uid"`
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(body), &patch); err != nil || len(patch.Metadata.Annotations) != 2 || patch.Metadata.Annotations[launcherImageAnnotation] == "" {
		return false
	}
	delete(patch.Metadata.Annotations, launcherImageAnnotation)
	for key := range patch.Metadata.Annotations {
		return strings.HasPrefix(key, "legion.dev/addresses-")
	}
	return false
}

func modePatched(t *testing.T, body, mode string) bool {
	t.Helper()
	if isMergePatch(body) {
		var patch struct {
			Spec struct {
				OperatingMode string `json:"operatingMode"`
			} `json:"spec"`
		}
		if err := json.Unmarshal([]byte(body), &patch); err != nil {
			t.Fatalf("merge patch %q: %v", body, err)
		}
		return patch.Spec.OperatingMode == mode
	}
	var ops []map[string]any
	if err := json.Unmarshal([]byte(body), &ops); err != nil {
		t.Fatalf("patch %q: %v", body, err)
	}
	for _, op := range ops {
		if op["path"] == "/spec/operatingMode" && op["value"] == mode {
			return true
		}
	}
	return false
}

func withHeldSandboxInformer(hold, release <-chan struct{}) rigOption {
	return withHeldSandboxEvents(release, func(watch.Event) bool {
		select {
		case <-hold:
			return true
		default:
			return false
		}
	})
}

type breakableFeeds struct {
	mu      sync.Mutex
	watches []watch.Interface
	refusal error
	refused int
	expire  map[string]bool
}

func (f *breakableFeeds) expired(resource string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	expired := f.expire[resource]
	delete(f.expire, resource)
	return expired
}

func (f *breakableFeeds) refuse() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refusal != nil {
		f.refused++
	}
	return f.refusal
}

func withBreakableFeeds() rigOption {
	return func(g *rig, _ *Options) {
		g.feeds = &breakableFeeds{}
		for _, served := range []struct {
			fake     *k8stesting.Fake
			tracker  k8stesting.ObjectTracker
			resource string
		}{{&g.dyn.Fake, g.dyn.Tracker(), "sandboxes"}, {&g.kube.Fake, g.kube.Tracker(), "pods"}} {
			served.fake.PrependReactor("list", served.resource, func(k8stesting.Action) (bool, k8sruntime.Object, error) {
				if err := g.feeds.refuse(); err != nil {
					return true, nil, err
				}
				return false, nil, nil
			})
			served.fake.PrependWatchReactor(served.resource, func(a k8stesting.Action) (bool, watch.Interface, error) {
				if err := g.feeds.refuse(); err != nil {
					return true, nil, err
				}
				if g.feeds.expired(served.resource) {
					w := watch.NewRaceFreeFake()
					status := apierrors.NewResourceExpired("too old resource version").Status()
					w.Error(&status)
					return true, w, nil
				}
				var opts metav1.ListOptions
				if w, ok := a.(k8stesting.WatchActionImpl); ok {
					opts = w.ListOptions
				}
				w, err := served.tracker.Watch(a.GetResource(), a.GetNamespace(), opts)
				if err != nil {
					return true, nil, err
				}
				g.feeds.mu.Lock()
				g.feeds.watches = append(g.feeds.watches, w)
				g.feeds.mu.Unlock()
				return true, w, nil
			})
		}
	}
}

func (g *rig) refuseFeeds(refusal error) int {
	g.feeds.mu.Lock()
	if refusal == nil && g.feeds.refusal != nil {
		g.feeds.expire = map[string]bool{"sandboxes": true, "pods": true}
	}
	g.feeds.refusal = refusal
	refused := g.feeds.refused
	watches := g.feeds.watches
	if refusal != nil {
		g.feeds.watches = nil
	}
	g.feeds.mu.Unlock()
	if refusal != nil {
		for _, w := range watches {
			w.Stop()
		}
	}
	return refused
}

func (g *rig) rigMarkClient() rest.Interface {
	g.marks = newMarkTransport(g.dyn)
	return markClientOver(g.t, g.marks)
}

func newMarkTransport(dyn *dynamicfake.FakeDynamicClient) *markTransport {
	return &markTransport{dyn: dyn, mutations: map[string][]string{}}
}

func markClientOver(t testing.TB, marks *markTransport) rest.Interface {
	t.Helper()
	client, err := markClient(requestConfig(&rest.Config{Host: "https://sandbox-rig.invalid", Transport: marks}))
	if err != nil {
		t.Fatal(err)
	}
	return client
}

type markTransport struct {
	dyn       *dynamicfake.FakeDynamicClient
	mu        sync.Mutex
	mutations map[string][]string
	holds     []*markHold
}

func (g *rig) markWrites(name string) []string {
	g.marks.mu.Lock()
	defer g.marks.mu.Unlock()
	return slices.Clone(g.marks.mutations[name])
}

type markHold struct {
	sandbox          string
	nth              int
	reached, release chan struct{}
}

func (g *rig) holdMarkWrite(sandbox string, nth int) *markHold {
	h := &markHold{sandbox: sandbox, nth: nth, reached: make(chan struct{}), release: make(chan struct{})}
	g.marks.mu.Lock()
	defer g.marks.mu.Unlock()
	g.marks.holds = append(g.marks.holds, h)
	return h
}

func (h *markHold) awaitReached(t *testing.T) {
	t.Helper()
	testwait.Receive(t, fmt.Sprintf("mark write %d of %s to reach the rig's transport", h.nth, h.sandbox), h.reached)
}

func (h *markHold) letGo() { close(h.release) }

func (m *markTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	parts := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
	if len(parts) < 6 || parts[0] != "apis" || parts[3] != "namespaces" || parts[5] != sandboxGVR.Resource {
		return nil, fmt.Errorf("the rig's mark transport serves Sandboxes alone, not %s %s", req.Method, req.URL.Path)
	}
	name := ""
	if len(parts) > 6 {
		name = parts[6]
	}
	var body []byte
	if req.Body != nil {
		read, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		body = read
	}
	sandboxes := m.dyn.Resource(sandboxGVR).Namespace(parts[4])
	code := http.StatusOK
	var object *unstructured.Unstructured
	var err error
	switch {
	case req.Method == http.MethodGet && name != "":
		object, err = sandboxes.Get(req.Context(), name, metav1.GetOptions{})
	case req.Method == http.MethodPatch && name != "":
		if err := m.hold(req.Context(), name, body); err != nil {
			return nil, err
		}
		object, err = sandboxes.Patch(req.Context(), name, types.PatchType(req.Header.Get("Content-Type")), body, metav1.PatchOptions{})
	case req.Method == http.MethodPost && name == "":
		var created unstructured.Unstructured
		if err := created.UnmarshalJSON(body); err != nil {
			return nil, err
		}
		if err := m.hold(req.Context(), created.GetName(), body); err != nil {
			return nil, err
		}
		object, err = sandboxes.Create(req.Context(), &created, metav1.CreateOptions{})
		code = http.StatusCreated
	default:
		return nil, fmt.Errorf("the rig's mark transport serves no %s %s", req.Method, req.URL.Path)
	}
	if err != nil {
		return m.refusal(req, err)
	}
	raw, err := object.MarshalJSON()
	if err != nil {
		return nil, err
	}
	return markResponse(req, code, nil, raw), nil
}

func (m *markTransport) hold(ctx context.Context, name string, body []byte) error {
	m.mu.Lock()
	m.mutations[name] = append(m.mutations[name], string(body))
	var held *markHold
	for _, h := range m.holds {
		if h.sandbox == name && h.nth == len(m.mutations[name]) {
			held = h
		}
	}
	m.mu.Unlock()
	if held == nil {
		return nil
	}
	close(held.reached)
	select {
	case <-held.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *markTransport) refusal(req *http.Request, err error) (*http.Response, error) {
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		return nil, err
	}
	answer := status.Status()
	answer.Kind, answer.APIVersion = "Status", "v1"
	header := http.Header{}
	if answer.Details != nil && answer.Details.RetryAfterSeconds > 0 {
		header.Set("Retry-After", strconv.Itoa(int(answer.Details.RetryAfterSeconds)))
	}
	raw, err := json.Marshal(answer)
	if err != nil {
		return nil, err
	}
	return markResponse(req, cmp.Or(int(answer.Code), http.StatusInternalServerError), header, raw), nil
}

func markResponse(req *http.Request, code int, header http.Header, body []byte) *http.Response {
	if header == nil {
		header = http.Header{}
	}
	if header.Get("Content-Type") == "" {
		header.Set("Content-Type", "application/json")
	}
	return &http.Response{
		Status: fmt.Sprintf("%d %s", code, http.StatusText(code)), StatusCode: code, Header: header,
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: req,
	}
}

type patchAnswer struct {
	Code    int               `json:"code"`
	Headers map[string]string `json:"headers"`
	Body    json.RawMessage   `json:"body"`
}

func capturedAnswer(t testing.TB, name string) patchAnswer {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "patch-answers", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var answer patchAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatalf("decode the captured answer %s: %v", name, err)
	}
	return answer
}

func (a patchAnswer) header() http.Header {
	header := http.Header{}
	for key, value := range a.Headers {
		header.Set(key, value)
	}
	return header
}

func (a patchAnswer) payload() []byte {
	var text string
	if json.Unmarshal(a.Body, &text) == nil {
		return []byte(text)
	}
	return a.Body
}

func (a patchAnswer) statusError(t testing.TB) error {
	t.Helper()
	var status metav1.Status
	if err := json.Unmarshal(a.Body, &status); err != nil || status.Kind != "Status" {
		t.Fatalf("the captured answer %s is no Kubernetes Status: %v", a.Body, err)
	}
	return apierrors.FromObject(&status)
}

func (g *rig) reportGeneration(session *launcherconn.Session, generation uint64) {
	g.t.Helper()
	value, ok := g.roleWriters.Load(session)
	if !ok {
		g.t.Fatal("missing role connection")
	}
	if err := value.(*shimwire.Writer).WriteFrame(launcherFirstState(generation)); err != nil {
		g.t.Fatal(err)
	}
	g.eventually("launcher reports generation", func() bool {
		state, current := session.CurrentState()
		return current && state.Child != nil && state.Child.Generation == generation
	})
}
