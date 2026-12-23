//go:build e2e

// The Stage 4a live proof: this package's runtime driven on a real cluster through the Legion
// daemon's own restricted identity, with the operator's admin identity only for what an operator
// does beside it — exec, PVC reads, a Secret's hash, the namespace list. Build it with `-tags e2e`.
//
// Each check prints what it observed, each line naming the identity that observed it, and then
// `CHECK <name>: PASS`. The first check that does not hold prints `CHECK <name>: FAIL: <why>` and
// ends the run. The agent every pod runs is a stub (decision 7): the Go shim bridges it as it would
// Oh My Pi, and it appends its own role, pod uid and generation to a marker file on the issue pod's
// own disk, and sleeps. That disk is the pod's own ephemeral volume and dies with it (INFRA-80), so
// the marker proves a role's identity within one pod and nothing across pods. Within the pod it is
// shared: SandboxName (see names.go) is one name for every role claim of an issue, so one issue
// pod's resident roles each append their own launches to the same file, and a check reads only its
// own claim's lines back out of it (roleIncarnations); a pod replacement leaves a fresh, empty one.
// Continuity across a pod replacement is the session table's instead. Every runtime of the run keeps
// sessions in the scratch Postgres the caller started (session_store postgres, liveSessionsSecretKey),
// the harness records each claim's session there as `legion sessions import` copies one
// (recordSession), and every resume names that recorded path, which the role launcher looks up in the
// table — never on the disk — before any child runs.
//
// This file is the rig: the run's inputs, the boot-token registry, the observation and log
// records, the runtime's lifecycle, and the launches and reads every check shares. The checks
// live beside it: live_install_test.go (identity and install), live_lifecycle_test.go (the claims'
// lifecycle), live_setup_test.go (runtime.kubernetes.setup), and live_app_test.go (the implement
// App the provisioning token comes from).
package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type liveCheck struct {
	name    string
	run     func(*liveRig) error
	blocked func(*liveRig) string
}

var liveChecks = []liveCheck{
	{"identity", (*liveRig).checkIdentity, nil},
	{"installed", (*liveRig).checkInstalled, nil},
	{"boot-refusal-negative", (*liveRig).checkBootRefusal, nil},
	{"image-probe", (*liveRig).checkImageProbe, nil},
	{"image-probe-negative", (*liveRig).checkImageProbeRefusal, nil},
	{"image-probe-capability-negative", (*liveRig).checkImageProbeCapabilityRefusal, nil},
	{"image-probe-missing-volume-negative", (*liveRig).checkImageProbeMissingVolumeRefusal, nil},
	{"root-ready", (*liveRig).checkRootReady, nil},
	{"gvisor", (*liveRig).checkGVisor, nil},
	{"resources", (*liveRig).checkResources, nil},
	{"operator-token", (*liveRig).checkOperatorToken, nil},
	{"pod-baseline", (*liveRig).checkPodBaseline, nil},
	{"setup-ran", (*liveRig).checkSetupRan, nil},
	{"setup-negative", (*liveRig).checkSetupNegative, nil},
	{"worker-shares-issue-pod", (*liveRig).checkWorkerSharesIssuePod, nil},
	{"secrets-two-roles-enrolled", (*liveRig).checkSecretsTwoRolesEnrolled, secretsBlocked},
	{"secrets-automatic-grant", (*liveRig).checkSecretsAutomaticGrant, secretsBlocked},
	{"secrets-cross-pod-negative", (*liveRig).checkSecretsCrossPodNegative, secretsBlocked},
	{"secrets-copied-token-negative", (*liveRig).checkSecretsCopiedTokenNegative, secretsBlocked},
	{"secrets-self-enroll-negative", (*liveRig).checkSecretsSelfEnrollNegative, secretsBlocked},
	{"secrets-approval-ask", (*liveRig).checkSecretsApprovalAsk, secretsBlocked},
	{"suspend", (*liveRig).checkSuspend, nil},
	{"role-isolation", (*liveRig).checkRoleIsolation, nil},
	{"resume", (*liveRig).checkResume, nil},
	{"stale-plugin-install", (*liveRig).checkStalePluginInstall, stalePluginBlocked},
	{"same-agent-negative", (*liveRig).checkSameAgentNegative, nil},
	{"kill-role-init", (*liveRig).checkKillRoleInit, nil},
	{"stale-incarnation", (*liveRig).checkStaleIncarnation, nil},
	{"secrets-old-uid-and-revocation", (*liveRig).checkSecretsOldUIDAndRevocation, secretsBlocked},
	{"respawn-before-register", (*liveRig).checkRespawnBeforeRegister, nil},
	{"independent-provision", (*liveRig).checkIndependentProvision, nil},
	{"second-owner", (*liveRig).checkSecondOwner, nil},
	{"repository-cache", (*liveRig).checkRepositoryCache, nil},
	{"cache-second-pod", (*liveRig).checkCacheSecondPod, nil},
	{"cache-lost-volume", (*liveRig).checkCacheLostVolume, nil},
	{"re-adopt", (*liveRig).checkReAdopt, nil},
	{"orphan-sweep", (*liveRig).checkOrphanSweep, nil},
	{"cleanup-reaps-the-issue", (*liveRig).checkCleanupReapsTheIssue, nil},
	{"displaced", (*liveRig).checkDisplaced, nil},
	{"pod-update", (*liveRig).checkPodUpdate, nil},
	{"pod-update-fleet", (*liveRig).checkPodUpdateFleet, nil},
	{"previous-layout", (*liveRig).checkPreviousLayout, previousLayoutBlocked},
	{"postgres-resume", (*liveRig).checkPostgresResume, nil},
	{"issue-suspend-resume", (*liveRig).checkIssueSuspendResume, nil},
}

const (
	liveBootTimeout        = 5 * time.Minute
	liveGrace              = 15 * time.Second
	liveProbeInterval      = 10 * time.Second
	liveSlowCommandTimeout = time.Minute
	liveRunningLimit       = 15 * time.Minute
	liveGoneLimit          = 5 * time.Minute
	liveSettle             = 2*liveProbeInterval + 5*time.Second
)

var liveIssueVolume = resource.MustParse("20Gi")

func liveRepositoryCache() RepositoryCache {
	return RepositoryCache{
		Volume: resource.MustParse("20Gi"), Refresh: 10 * time.Minute, Retain: 168 * time.Hour,
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("4Gi"), corev1.ResourceEphemeralStorage: resource.MustParse("1Gi")},
			Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("4Gi"), corev1.ResourceEphemeralStorage: resource.MustParse("2Gi")},
		},
	}
}

func (r *liveRig) cacheRepositories() []ghrepo.Repository {
	r.cachedMu.Lock()
	defer r.cachedMu.Unlock()
	return slices.Clone(r.cached)
}

func (r *liveRig) cacheRepository(repo ghrepo.Repository) {
	r.cachedMu.Lock()
	defer r.cachedMu.Unlock()
	if !slices.Contains(r.cached, repo) {
		r.cached = append(r.cached, repo)
	}
}

var liveIssueOverride = config.Reservation{CPU: "2500m", Memory: "4Gi", EphemeralStorage: "10Gi", EphemeralStorageRequest: "10Gi"}

func (r *liveRig) liveResources() PodResources {
	resources := reservations()
	issue := *resources.Issue.DeepCopy()
	for name, value := range map[corev1.ResourceName]string{corev1.ResourceCPU: liveIssueOverride.CPU, corev1.ResourceMemory: liveIssueOverride.Memory} {
		quantity := resource.MustParse(value)
		issue.Requests[name] = quantity
		issue.Limits[name] = quantity.DeepCopy()
	}
	issue.Limits[corev1.ResourceEphemeralStorage] = resource.MustParse(liveIssueOverride.EphemeralStorage)
	issue.Requests[corev1.ResourceEphemeralStorage] = resource.MustParse(liveIssueOverride.EphemeralStorageRequest)
	resources.Issue = issue
	return resources
}

const (
	liveProviderKey          = "STAGE4A_PROVIDER_KEY"
	liveProvidersSecretKey   = "stage4a"
	liveAnthropicKeyVariable = "ANTHROPIC_API_KEY"
)

const fixtureConfigMap = "legion-operator-route"

var stubAgent = []string{"/bin/sh", "-c", `printf '%s:%s/%s\n' "$LEGION_ROLE" "$POD_UID" "$LEGION_GENERATION" >>"$LEGION_E2E_MARKER" && exec sleep infinity`, "stage4a-stub"}

type liveEnv struct {
	runtimeKubeconfig, runtimeContext, operatorContext                           string
	namespace, project, claimProject, image                                      string
	repo                                                                         ghrepo.Repository
	podReachability                                                              string
	streamHost, streamAdvertiseHost, streamPort                                  string
	appID, appSecret, appTokenCommand                                            string
	storageClass                                                                 string
	modelRoute                                                                   string
	platform                                                                     string
	runtimeIdentityKind                                                          string
	repoSecondOwner                                                              ghrepo.Repository
	record, work, from                                                           string
	operatorPodFile, operatorConfigMap                                           string
	agentSecretsURL, agentSecretsAutoSHA, agentSecretsBin, agentSecretsTokenFile string
	agentSecretsAudience                                                         string
	sessionDSNFile, sessionDBAddress, sessionDSNLocalFile                        string
	piLegionTarball, piEnvoyTarball, piLegionVersion, piEnvoyVersion             string
	previousHarness, previousImage                                               string
}

func readLiveEnv(t *testing.T) liveEnv {
	t.Helper()
	get := func(name string) string {
		value := os.Getenv(name)
		if value == "" {
			fmt.Printf("CHECK identity: FAIL: %s is unset; the harness refuses to start\n", name)
			t.FailNow()
		}
		return value
	}
	env := liveEnv{
		runtimeKubeconfig:     get("LEGION_E2E_RUNTIME_KUBECONFIG"),
		runtimeContext:        get("LEGION_E2E_RUNTIME_CONTEXT"),
		operatorContext:       get("LEGION_E2E_OPERATOR_CONTEXT"),
		namespace:             get("LEGION_E2E_NAMESPACE"),
		project:               get("LEGION_E2E_PROJECT"),
		image:                 get("LEGION_E2E_IMAGE"),
		podReachability:       get("LEGION_E2E_POD_REACHABILITY"),
		streamHost:            get("LEGION_E2E_STREAM_HOST"),
		streamAdvertiseHost:   get("LEGION_E2E_STREAM_ADVERTISE_HOST"),
		streamPort:            get("LEGION_E2E_STREAM_PORT"),
		storageClass:          get("LEGION_E2E_STORAGE_CLASS"),
		modelRoute:            get("LEGION_E2E_MODEL_ROUTE"),
		platform:              get("LEGION_E2E_PLATFORM"),
		runtimeIdentityKind:   get("LEGION_E2E_RUNTIME_IDENTITY_KIND"),
		appID:                 get("LEGION_E2E_IMPLEMENT_APP_ID"),
		appSecret:             get("LEGION_E2E_IMPLEMENT_APP_SECRET"),
		appTokenCommand:       get("LEGION_E2E_IMPLEMENT_APP_TOKEN_COMMAND"),
		record:                get("LEGION_E2E_RECORD"),
		work:                  get("LEGION_E2E_WORK"),
		from:                  os.Getenv("LEGION_E2E_FROM"),
		operatorPodFile:       get("LEGION_E2E_OPERATOR_POD"),
		operatorConfigMap:     get("LEGION_E2E_OPERATOR_CONFIGMAP"),
		agentSecretsURL:       os.Getenv("LEGION_E2E_AGENT_SECRETS_URL"),
		agentSecretsAutoSHA:   os.Getenv("LEGION_E2E_AGENT_SECRETS_AUTO_SHA256"),
		agentSecretsBin:       os.Getenv("LEGION_E2E_AGENT_SECRETS_BIN"),
		agentSecretsTokenFile: os.Getenv("LEGION_E2E_AGENT_SECRETS_TOKEN_FILE"),
		sessionDSNFile:        get("LEGION_E2E_SESSION_DSN_FILE"),
		sessionDBAddress:      get("LEGION_E2E_SESSION_DB_ADDRESS"),
		sessionDSNLocalFile:   get("LEGION_E2E_SESSION_DSN_LOCAL_FILE"),
		piLegionTarball:       os.Getenv("LEGION_E2E_PI_LEGION_TARBALL"),
		piEnvoyTarball:        os.Getenv("LEGION_E2E_PI_ENVOY_TARBALL"),
		piLegionVersion:       os.Getenv("LEGION_E2E_PI_LEGION_VERSION"),
		piEnvoyVersion:        os.Getenv("LEGION_E2E_PI_ENVOY_VERSION"),
		previousHarness:       os.Getenv("LEGION_E2E_PREVIOUS_HARNESS"),
		previousImage:         os.Getenv("LEGION_E2E_PREVIOUS_IMAGE"),
	}
	repo, err := ghrepo.Parse("LEGION_E2E_REPO", get("LEGION_E2E_REPO"))
	if err != nil {
		fmt.Printf("CHECK identity: FAIL: %v\n", err)
		t.FailNow()
	}
	env.repo = repo
	if env.modelRoute != "gateway" && env.modelRoute != "key-file" {
		fmt.Printf("CHECK identity: FAIL: LEGION_E2E_MODEL_ROUTE must be gateway or key-file, not %q\n", env.modelRoute)
		t.FailNow()
	}
	if env.runtimeIdentityKind != "aws-iam-role" && env.runtimeIdentityKind != "kubernetes-service-account" {
		fmt.Printf("CHECK identity: FAIL: LEGION_E2E_RUNTIME_IDENTITY_KIND must be aws-iam-role or kubernetes-service-account, not %q\n", env.runtimeIdentityKind)
		t.FailNow()
	}
	if env.platform != "gke-autopilot" && env.platform != "eks" {
		fmt.Printf("CHECK identity: FAIL: LEGION_E2E_PLATFORM must be gke-autopilot or eks, not %q\n", env.platform)
		t.FailNow()
	}
	if env.podReachability != "aws-private-ip" && env.podReachability != "bridge" {
		fmt.Printf("CHECK identity: FAIL: LEGION_E2E_POD_REACHABILITY must be aws-private-ip or bridge, not %q\n", env.podReachability)
		t.FailNow()
	}
	if env.repoSecondOwner, err = ghrepo.Parse("LEGION_E2E_REPO_SECOND_OWNER", get("LEGION_E2E_REPO_SECOND_OWNER")); err != nil {
		fmt.Printf("CHECK identity: FAIL: %v\n", err)
		t.FailNow()
	}
	if strings.EqualFold(env.repoSecondOwner.Owner(), repo.Owner()) {
		fmt.Printf("CHECK identity: FAIL: LEGION_E2E_REPO_SECOND_OWNER %s is under %s, LEGION_E2E_REPO's owner\n", env.repoSecondOwner, repo.Owner())
		t.FailNow()
	}
	if !strings.HasPrefix(env.project, "s4a-") {
		fmt.Printf("CHECK identity: FAIL: the run project %q lacks the reserved prefix s4a-\n", env.project)
		t.FailNow()
	}
	env.claimProject = strings.ReplaceAll(env.project, "-", "")
	entry := func(check liveCheck) bool { return check.name == env.from }
	if env.from != "" && (env.from == "identity" || env.from == "stale-incarnation" || !slices.ContainsFunc(liveChecks, entry)) {
		fmt.Printf("CHECK identity: FAIL: STAGE4A_FROM=%s is not an entry point (any check but identity and stale-incarnation, which rides kill-role-init)\n", env.from)
		t.FailNow()
	}
	return env
}

func readOperatorPod(env liveEnv) (Pod, error) {
	pod, err := config.ReadPodFile(env.operatorPodFile)
	if err != nil {
		return Pod{}, err
	}
	renamed := 0
	for _, volume := range pod.Volumes {
		if volume.ConfigMap != nil && volume.ConfigMap.Name == fixtureConfigMap {
			volume.ConfigMap.Name = env.operatorConfigMap
			renamed++
		}
	}
	if renamed != 1 {
		return Pod{}, fmt.Errorf("%s names ConfigMap %s in %d volumes, want one", env.operatorPodFile, fixtureConfigMap, renamed)
	}
	return Pod(pod), nil
}

type claimState int

const (
	stateNone claimState = iota
	stateRunning
	stateSuspended
	stateDead
	stateReleased
)

type liveClaim struct {
	token             claim.Token
	tree, issue, name string
	role              claim.Role
	repo              ghrepo.Repository
	marker            string
	session           string
	recorded          bool
	state             claimState
	gen               uint64
	bootToken         string
	loc, last         *runtime.Locator
}

type minted struct {
	claim claim.Token
	gen   uint64
	hash  string
	armed bool
}

type registration struct {
	claim    claim.Token
	gen      uint64
	hash     string
	at       time.Time
	identity *stream.AgentSecretsIdentity
}

type registry struct {
	mu       sync.Mutex
	byToken  map[string]minted
	current  map[claim.Token]uint64
	pending  map[claim.Token]string
	accepted []registration
	refused  map[claim.Token]int
	changed  chan struct{}
}

func newRegistry() *registry {
	return &registry{
		byToken: map[string]minted{}, current: map[claim.Token]uint64{}, pending: map[claim.Token]string{},
		refused: map[claim.Token]int{}, changed: make(chan struct{}),
	}
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (g *registry) mint(c claim.Token, armed bool) (string, uint64) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		panic(err)
	}
	token := hex.EncodeToString(raw)
	g.mu.Lock()
	defer g.mu.Unlock()
	gen := g.current[c] + 1
	g.current[c] = gen
	g.byToken[token] = minted{claim: c, gen: gen, hash: tokenHash(token), armed: armed}
	return token, gen
}

func (g *registry) resolve(bootToken string) (claim.Token, uint64, bool, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	m, ok := g.byToken[bootToken]
	switch {
	case !ok:
		return "", 0, false, false, nil
	case !m.armed:
		g.refused[m.claim]++
		return "", 0, false, false, nil
	case m.gen != g.current[m.claim]:
		g.refused[m.claim]++
		return m.claim, m.gen, true, true, nil
	}
	g.pending[m.claim] = m.hash
	return m.claim, m.gen, false, true, nil
}

func (g *registry) hello(event stream.Hello) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.accepted = append(g.accepted, registration{
		claim: event.Claim, gen: event.Generation, hash: g.pending[event.Claim], at: time.Now(), identity: event.AgentSecrets,
	})
	close(g.changed)
	g.changed = make(chan struct{})
}

func (g *registry) await(c claim.Token, gen uint64, since time.Time, limit time.Duration) (registration, bool) {
	deadline := time.After(limit)
	for {
		g.mu.Lock()
		for _, reg := range g.accepted {
			if reg.claim == c && reg.gen == gen && !reg.at.Before(since) {
				g.mu.Unlock()
				return reg, true
			}
		}
		changed := g.changed
		g.mu.Unlock()
		select {
		case <-changed:
		case <-deadline:
			return registration{}, false
		}
	}
}

func (g *registry) registrations(c claim.Token) []registration {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []registration
	for _, reg := range g.accepted {
		if reg.claim == c {
			out = append(out, reg)
		}
	}
	return out
}

func (g *registry) refusals(c claim.Token) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.refused[c]
}

type observed struct {
	runtime.Observation
	seq int
}

type observations struct {
	mu      sync.Mutex
	list    []observed
	changed chan struct{}
}

func (o *observations) add(obs runtime.Observation) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.list = append(o.list, observed{Observation: obs, seq: len(o.list) + 1})
	close(o.changed)
	o.changed = make(chan struct{})
}

func (o *observations) mark() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.list)
}

func (o *observations) since(after int) []observed {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.list[after:])
}

func (o *observations) await(after int, limit time.Duration, match func(runtime.Observation) bool) (observed, bool) {
	deadline := time.After(limit)
	for {
		o.mu.Lock()
		for _, obs := range o.list[after:] {
			if match(obs.Observation) {
				o.mu.Unlock()
				return obs, true
			}
		}
		changed := o.changed
		o.mu.Unlock()
		select {
		case <-changed:
		case <-deadline:
			return observed{}, false
		}
	}
}

type logRecorder struct {
	mu      sync.Mutex
	json    slog.Handler
	records []map[string]string
}

type recordingHandler struct {
	rec   *logRecorder
	attrs []slog.Attr
}

func (h recordingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h recordingHandler) WithGroup(string) slog.Handler            { return h }
func (h recordingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return recordingHandler{rec: h.rec, attrs: append(slices.Clone(h.attrs), attrs...)}
}

func (h recordingHandler) Handle(ctx context.Context, record slog.Record) error {
	fields := map[string]string{"msg": record.Message, "level": record.Level.String()}
	add := func(a slog.Attr) bool { fields[a.Key] = a.Value.String(); return true }
	for _, a := range h.attrs {
		add(a)
	}
	record.Attrs(add)
	h.rec.mu.Lock()
	defer h.rec.mu.Unlock()
	h.rec.records = append(h.rec.records, fields)
	return h.rec.json.WithAttrs(h.attrs).Handle(ctx, record)
}

func (l *logRecorder) find(msg string) (map[string]string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.records) - 1; i >= 0; i-- {
		if l.records[i]["msg"] == msg {
			return l.records[i], true
		}
	}
	return nil, false
}

type liveEnrollment struct {
	id, incarnation string
}

type liveRig struct {
	t      *testing.T
	env    liveEnv
	ctx    context.Context
	cancel context.CancelFunc

	rc   *rest.Config
	kube kubernetes.Interface
	dyn  dynamic.Interface

	tokens                             implementTokens
	identity                           runtime.GitIdentity
	defaultBranch, secondDefaultBranch string
	prompt                             string
	pod                                Pod
	reg                                *registry
	obs                                *observations
	logs                               *logRecorder
	log                                *slog.Logger
	trees                              *fakeStore
	cachedMu                           sync.Mutex
	cached                             []ghrepo.Repository

	rt      *Runtime
	ln      *stream.Listener
	stop    context.CancelFunc
	stopped sync.WaitGroup

	claims []*liveClaim
	killed struct {
		old, fresh runtime.Locator
		gone       observed
	}

	secrets            *cipher.Client
	secretsBlockReason string
	enrollments        map[claim.Token]liveEnrollment
	grants             map[claim.Token]string
	requests           map[claim.Token]string
	sessionStore       ompsessions.Store
}

//nolint:paralleltest // it sets environment variables of the whole process (fixtureenv.Live).
func TestStage4aSandboxRuntimeLive(t *testing.T) {
	fixtureenv.Live(t)
	env := readLiveEnv(t)
	r := newLiveRig(t, env)
	defer r.close()

	skipping := env.from != ""
	for _, check := range liveChecks {
		if skipping && check.name == env.from {
			skipping = false
		}
		if skipping && check.name != "identity" {
			fmt.Printf("CHECK %s: SKIPPED (development run from %s)\n", check.name, env.from)
			continue
		}
		r.run(check)
	}
	fmt.Println("stage 4a harness: every check passed")
}

func (r *liveRig) run(check liveCheck) {
	if check.blocked != nil {
		if reason := check.blocked(r); reason != "" {
			fmt.Printf("CHECK %s: SKIPPED-BLOCKED: %s\n", check.name, reason)
			return
		}
	}
	fmt.Printf("== %s\n", check.name)
	started := time.Now()
	if err := check.run(r); err != nil {
		fmt.Printf("CHECK %s: FAIL: %v\n", check.name, err)
		r.t.FailNow()
	}
	fmt.Printf("CHECK %s: PASS (%s)\n", check.name, time.Since(started).Round(time.Second))
}

func note(who, format string, args ...any) {
	fmt.Printf("   [%s] %s\n", who, fmt.Sprintf(format, args...))
}

func newLiveRig(t *testing.T, env liveEnv) *liveRig {
	ctx, cancel := context.WithCancel(context.Background())
	r := &liveRig{
		t: t, env: env, ctx: ctx, cancel: cancel, reg: newRegistry(), obs: &observations{changed: make(chan struct{})}, trees: newFakeStore(),
		enrollments: map[claim.Token]liveEnrollment{}, grants: map[claim.Token]string{},
		sessionStore: ompsessions.Store{Kind: ompsessions.StorePostgres, DSNSecret: liveSessionsSecretKey},
	}
	fail := func(format string, args ...any) {
		fmt.Printf("CHECK identity: FAIL: "+format+"\n", args...)
		t.FailNow()
	}
	logFile, err := os.OpenFile(filepath.Join(env.work, "runtime.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		fail("%v", err)
	}
	t.Cleanup(func() { logFile.Close() })
	r.logs = &logRecorder{json: slog.NewJSONHandler(logFile, &slog.HandlerOptions{Level: slog.LevelDebug})}
	r.log = slog.New(recordingHandler{rec: r.logs})

	rules := &clientcmd.ClientConfigLoadingRules{ExplicitPath: env.runtimeKubeconfig}
	rc, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: env.runtimeContext}).ClientConfig()
	if err != nil {
		fail("the runtime context %s in %s: %v", env.runtimeContext, env.runtimeKubeconfig, err)
	}
	r.rc = rc
	own := rest.CopyConfig(rc)
	own.QPS, own.Burst = 50, 100
	if r.kube, err = kubernetes.NewForConfig(own); err != nil {
		fail("%v", err)
	}
	if r.dyn, err = dynamic.NewForConfig(own); err != nil {
		fail("%v", err)
	}
	if env.agentSecretsURL != "" {
		configMaps, err := r.kubectl("get", "configmaps", "-o", "json")
		if err != nil {
			fail("%v", err)
		}
		if r.env.agentSecretsAudience, err = deploymentBrokerAudience([]byte(configMaps)); err != nil {
			fail("%v", err)
		}
		note("operator", "the namespace's daemons enroll their pods for the broker audience %s, and so does the run", r.env.agentSecretsAudience)
	}
	if agentSecretsBlockReason(env.agentSecretsURL, env.agentSecretsAutoSHA, env.agentSecretsBin, env.agentSecretsTokenFile) == "" {
		client := &cipher.Client{URL: env.agentSecretsURL, TokenFile: env.agentSecretsTokenFile, Log: r.log}
		if err := client.Start(r.ctx); err != nil {
			r.secretsBlockReason = fmt.Sprintf("the token login was refused: %v", err)
		} else {
			r.secrets = client
		}
	}

	if r.pod, err = readOperatorPod(env); err != nil {
		fail("%v", err)
	}
	note("operator", "pod from %s: service account %s, %d volumes, %d mounts, ConfigMap %s",
		env.operatorPodFile, r.pod.ServiceAccount, len(r.pod.Volumes), len(r.pod.VolumeMounts), env.operatorConfigMap)

	prompt := filepath.Join(env.work, "role-prompt.md")
	if err := os.WriteFile(prompt, []byte("The Stage 4a stub agent; no model reads this.\n"), 0o600); err != nil {
		fail("%v", err)
	}
	r.prompt = prompt

	cacheIssue, updateIssue, fleetIssue := cacheRunIssue(env.project), podUpdateRunIssue(env.project), podUpdateFleetRunIssue(env.project)
	for _, c := range []struct {
		name, tree, issue string
		role              claim.Role
	}{
		{"root", "S4A-1", "S4A-1", claim.RoleArchitect},
		{"worker", "S4A-1", "S4A-1", claim.RoleImplementer},
		{"second", "S4A-1", "S4A-1", claim.RoleTester},
		{"fresh", "S4A-1", "S4A-1", claim.RoleReviewer},
		{"orphan", "S4A-4", "S4A-4", claim.RoleArchitect},
		{"sessions", "S4A-5", "S4A-5", claim.RoleArchitect},
		{"root2", "S4A-2", "S4A-2", claim.RoleArchitect},
		{"child2", "S4A-2", "S4A-3", claim.RolePlanner},
		{"displaced", "S4A-6", "S4A-6", claim.RoleArchitect},
		{"displacer", "S4A-6", "S4A-6", claim.RoleImplementer},
		{"update-a", updateIssue, updateIssue, claim.RoleArchitect},
		{"update-b", updateIssue, updateIssue, claim.RoleImplementer},
		{"fleet-a", fleetIssue, fleetIssue, claim.RoleArchitect},
		{"fleet-b", fleetIssue, fleetIssue, claim.RoleImplementer},
		{"cache-b", cacheIssue, cacheIssue, claim.RoleArchitect},
		{"second-owner", "S4A-7", "S4A-7", claim.RoleImplementer},
		{"setup-negative", "S4A-8", "S4A-8", claim.RoleArchitect},
		{"closed", "S4A-9", "S4A-9", claim.RoleArchitect},
	} {
		token, err := claim.NewToken(env.claimProject, c.issue, c.role)
		if err != nil {
			fail("%v", err)
		}
		r.claims = append(r.claims, &liveClaim{
			token: token, tree: c.tree, issue: c.issue, role: c.role, name: c.name,
			marker:  TreeRoot + "/" + SandboxName(token) + ".marker",
			session: ompSessionsDir + "/" + SandboxName(token) + "-" + string(c.role) + ".jsonl",
		})
	}
	r.claim("second-owner").repo = env.repoSecondOwner
	return r
}

func (r *liveRig) claim(name string) *liveClaim {
	i := slices.IndexFunc(r.claims, func(c *liveClaim) bool { return c.name == name })
	return r.claims[i]
}

func (r *liveRig) close() {
	r.stopRuntime()
	r.cancel()
	if r.tokens.apps != nil {
		r.tokens.apps.Close()
	}
}

func sameLocator(a, b runtime.Locator) bool {
	return a.Runtime == b.Runtime && a.Claim == b.Claim && a.Incarnation == b.Incarnation &&
		(a.Sandbox == nil) == (b.Sandbox == nil) && (a.Sandbox == nil || *a.Sandbox == *b.Sandbox)
}

func (r *liveRig) runtimeOptions(address string, ln *stream.Listener) Options {
	providerKeys := map[string]string{liveProviderKey: liveProvidersSecretKey}
	if r.env.modelRoute == "key-file" {
		providerKeys[liveAnthropicKeyVariable] = liveAnthropicKeyVariable
	}
	opts := Options{
		Namespace: r.env.namespace, Project: r.env.project, DispatchProject: "S4A", Image: r.env.image, StorageClass: r.env.storageClass, IssueVolume: liveIssueVolume,
		Resources: r.liveResources(),
		StreamURL: address,
		Tools: Tools{
			GH: "/usr/local/bin/gh", Git: "/usr/bin/git", JJ: "/usr/local/bin/jj", Legion: "/opt/legion/bin/legion",
			AgentSecrets: "/opt/legion/bin/agent-secrets",
		},
		Store:                 r.trees,
		Pod:                   r.pod,
		ProviderKeys:          providerKeys,
		Agent:                 stubAgent,
		Setup:                 liveSetup(r.env.repo),
		BootTimeout:           liveBootTimeout,
		RegistrationIntervals: 3,
		BusyBackoff:           250 * time.Millisecond,
		TerminationGrace:      liveGrace,
		ProbeInterval:         liveProbeInterval,
		SlowCommandTimeout:    liveSlowCommandTimeout,
		Tokens:                r.tokens,
		GitHubBundles:         appauth.BundlesOf(r.tokens.Credential),
		ControllerCredential:  r.tokens.ControllerCredential,
		GitHubDirs:            r.tokens.ProjectDirs,
		Contracts:             Contracts{Daemon: api.DaemonAPIVersion(), Floor: api.DaemonAPIFloor(), FirstFloor: api.DaemonAPIFirstFloor},
		Conns:                 ln,
		Log:                   r.log,
		SessionStore:          r.sessionStore,
		RepositoryCache:       liveRepositoryCache(),
		CacheRepositories:     r.cacheRepositories,
	}
	if r.env.agentSecretsURL != "" {
		opts.AgentSecrets = &AgentSecrets{URL: r.env.agentSecretsURL, Audience: r.env.agentSecretsAudience, TokenExpiry: time.Hour}
	}
	return opts
}

func (r *liveRig) streamBindAddress() string {
	return "tcp://" + r.env.streamHost + ":" + r.env.streamPort
}

func (r *liveRig) streamAddress() string {
	return "tcp://" + r.env.streamAdvertiseHost + ":" + r.env.streamPort
}

func (r *liveRig) startRuntime() error {
	if r.tokens.apps == nil {
		if err := r.resolveApp(); err != nil {
			return err
		}
	}
	ctx, stop := context.WithCancel(r.ctx)
	bind := r.streamBindAddress()
	ln, err := stream.Listen(ctx, bind, r.reg.resolve, stream.Options{RPCTimeout: 30 * time.Second, Log: r.log})
	if err != nil {
		stop()
		holder, _ := exec.Command("ss", "-Hltnp", "sport = :"+r.env.streamPort).CombinedOutput()
		return fmt.Errorf("the worker stream cannot bind %s: %v; the port's holder: %s", bind, err, strings.TrimSpace(string(holder)))
	}
	opts := r.runtimeOptions(r.streamAddress(), ln)
	rt, err := New(ctx, r.rc, opts)
	if err != nil {
		stop()
		return err
	}
	ln.SetLauncherResolver(rt.LauncherResolver())
	observe, err := rt.Observe(ctx)
	if err != nil {
		stop()
		return err
	}
	r.rt, r.ln, r.stop = rt, ln, stop
	r.stopped.Add(2)
	go func() {
		defer r.stopped.Done()
		for obs := range observe {
			r.obs.add(obs)
		}
	}()
	go func() {
		defer r.stopped.Done()
		for event := range ln.Events() {
			if hello, ok := event.(stream.Hello); ok {
				r.reg.hello(hello)
			}
		}
	}()
	return nil
}

func (r *liveRig) startRuntimeOnce() error {
	if r.rt != nil {
		return nil
	}
	return r.startRuntime()
}

func (r *liveRig) stopRuntime() {
	if r.stop == nil {
		return
	}
	r.stop()
	testwait.Returns(r.t, "the runtime's readers to end", r.stopped.Wait)
	r.rt, r.ln, r.stop = nil, nil, nil
}

func (r *liveRig) recordSandbox(name string) error {
	f, err := os.OpenFile(r.env.record, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintln(f, name)
	return err
}

func (r *liveRig) kubectl(args ...string) (string, error) {
	run := func() (string, error) {
		ctx, cancel := context.WithTimeout(r.ctx, 2*time.Minute)
		defer cancel()
		full := append([]string{"--context", r.env.operatorContext, "-n", r.env.namespace}, args...)
		var stdout, stderr bytes.Buffer
		cmd := exec.CommandContext(ctx, "kubectl", full...)
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			return stdout.String(), fmt.Errorf("kubectl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
		}
		return stdout.String(), nil
	}
	out, err := run()
	if err != nil && strings.Contains(err.Error(), "gke-gcloud-auth-plugin") {
		time.Sleep(2 * time.Second)
		out, err = run()
	}
	return out, err
}

const roleEnter = `role=$1; shift
found=
for d in /proc/[0-9]*; do
  args=$(tr '\0' '\n' <"$d/cmdline" 2>/dev/null) || continue
  [ "$(printf '%s\n' "$args" | sed -n 2,3p | tr '\n' ' ')" = "launcher role-init " ] || continue
  [ "$(printf '%s\n' "$args" | sed -n '/^--$/q; /^--role$/{n;p;q;}')" = "$role" ] || continue
  [ -z "$found" ] || { echo "role $role runs two role-inits, pids $found and ${d#/proc/}" >&2; exit 125; }
  found=${d#/proc/}
done
[ -n "$found" ] || { echo "role $role runs no role-init in this container" >&2; exit 125; }
[ "$1" != pid ] || { echo "$found"; exit 0; }
exec nsenter -t "$found" -U -m -p -i --preserve-credentials -- sh -c '
shim=
for d in /proc/[0-9]*; do
  [ "$(sed -n "s/^PPid:[[:space:]]*//p" "$d/status" 2>/dev/null)" = 1 ] || continue
  [ "$(tr "\0" "\n" <"$d/cmdline" 2>/dev/null | sed -n 2p)" = worker-shim ] || continue
  [ -z "$shim" ] || { echo "the role runs two worker-shims under its role-init" >&2; exit 125; }
  shim=${d#/proc/}
done
[ -n "$shim" ] || { echo "the role runs no worker-shim under its role-init" >&2; exit 125; }
exec nsenter -t "$shim" -U --preserve-credentials -- "$@"' role "$@"`

func (r *liveRig) exec(c *liveClaim, command ...string) (string, error) {
	return r.execPod(c, append([]string{"sh", "-c", roleEnter, "role-enter", string(c.role)}, command...)...)
}

func (r *liveRig) rolePid(c *liveClaim) (string, error) {
	return r.execPod(c, "sh", "-c", roleEnter, "role-enter", string(c.role), "pid")
}

func (r *liveRig) execPod(c *liveClaim, command ...string) (string, error) {
	out, err := r.kubectl(append([]string{"exec", SandboxName(c.token), "-c", runtime.IssuePodContainer, "--"}, command...)...)
	return strings.TrimSpace(out), err
}

type liveDisk struct {
	name, phase, uid, owner string
}

func (r *liveRig) issueDisk(c *liveClaim) (disk liveDisk, found bool, err error) {
	out, err := r.kubectl("get", "pvc", issueDiskName(c.token), "--ignore-not-found",
		"-o", `jsonpath={.metadata.name} {.status.phase} {.metadata.uid} {.metadata.ownerReferences[?(@.controller==true)].kind}/{.metadata.ownerReferences[?(@.controller==true)].name}`)
	if err != nil {
		return liveDisk{}, false, err
	}
	fields := strings.Fields(out)
	if len(fields) == 0 {
		return liveDisk{}, false, nil
	}
	if len(fields) != 4 {
		return liveDisk{}, false, fmt.Errorf("the operator read %s as %q, want its name, phase, uid and owner", issueDiskName(c.token), strings.TrimSpace(out))
	}
	return liveDisk{name: fields[0], phase: fields[1], uid: fields[2], owner: fields[3]}, true, nil
}

func (r *liveRig) assertPodOwnedDisk(c *liveClaim) (liveDisk, error) {
	disk, found, err := r.issueDisk(c)
	if err != nil {
		return liveDisk{}, err
	}
	if !found {
		return liveDisk{}, fmt.Errorf("the issue pod %s has no disk %s", SandboxName(c.token), issueDiskName(c.token))
	}
	pod, err := r.getPod(SandboxName(c.token))
	if err != nil {
		return liveDisk{}, err
	}
	if disk.phase != "Bound" || disk.owner != "Pod/"+pod.Name {
		return liveDisk{}, fmt.Errorf("the disk %s is %s owned by %s, want Bound owned by its own pod %s", disk.name, disk.phase, disk.owner, "Pod/"+pod.Name)
	}
	return disk, nil
}

func (r *liveRig) awaitDiskGone(c *liveClaim) error {
	return r.poll(liveGoneLimit, "the disk "+issueDiskName(c.token)+" of issue "+c.issue+" to go with its pod", func() (bool, error) {
		_, found, err := r.issueDisk(c)
		return !found, err
	})
}

func (r *liveRig) markerLines(c *liveClaim) ([]string, error) {
	out, err := r.execPod(c, "sh", "-c", `test ! -e "$1" || cat -- "$1"`, "sh", containerHomePath(c.marker))
	if err != nil {
		return nil, err
	}
	return strings.Fields(out), nil
}

func roleIncarnations(lines []string, role claim.Role) []string {
	prefix := string(role) + ":"
	var own []string
	for _, line := range lines {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			own = append(own, rest)
		}
	}
	return own
}

func (r *liveRig) recordSession(c *liveClaim) error {
	if c.recorded {
		return nil
	}
	content := `{"type":"session","version":3,"id":"` + string(c.token) + `"}` + "\n"
	if err := r.writeSession(c.session, content, time.Now()); err != nil {
		return fmt.Errorf("record %s's session %s in the table: %w", c.name, c.session, err)
	}
	c.recorded = true
	return nil
}

func (r *liveRig) writeSession(path, content string, written time.Time) error {
	ctx, cancel := context.WithTimeout(r.ctx, time.Minute)
	defer cancel()
	conn, err := ompsessions.Connect(ctx, r.env.sessionDSNLocalFile)
	if err != nil {
		return fmt.Errorf("the scratch database (LEGION_E2E_SESSION_DSN_LOCAL_FILE=%s): %w", r.env.sessionDSNLocalFile, err)
	}
	defer conn.Close(context.Background())
	outcome, err := ompsessions.Import(ctx, conn, path, []byte(content), written)
	if err != nil {
		return err
	}
	if outcome != ompsessions.Copied {
		return fmt.Errorf("the session table already held %s (%s), want a fresh copy", path, outcome)
	}
	return nil
}

func (r *liveRig) getSandbox(name string) (*sandbox, error) {
	ctx, cancel := call(r.ctx)
	defer cancel()
	u, err := r.dyn.Resource(sandboxGVR).Namespace(r.env.namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return decodeSandbox(u)
}

func (r *liveRig) getPod(name string) (*corev1.Pod, error) {
	ctx, cancel := call(r.ctx)
	defer cancel()
	return r.kube.CoreV1().Pods(r.env.namespace).Get(ctx, name, metav1.GetOptions{})
}

func (r *liveRig) initLog(name string) (string, error) {
	ctx, cancel := call(r.ctx)
	defer cancel()
	raw, err := r.kube.CoreV1().Pods(r.env.namespace).GetLogs(name, &corev1.PodLogOptions{Container: initContainer}).DoRaw(ctx)
	return string(raw), err
}

func (r *liveRig) poll(limit time.Duration, what string, cond func() (bool, error)) error {
	deadline := time.Now().Add(limit)
	for {
		ok, err := cond()
		if err != nil || ok {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s waiting for %s", limit, what)
		}
		select {
		case <-r.ctx.Done():
			return r.ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func (r *liveRig) spec(c *liveClaim, resume string) runtime.SpawnSpec {
	repo, branch := r.claimRepository(c), r.defaultBranch
	if !c.repo.IsZero() {
		branch = r.secondDefaultBranch
	}
	return runtime.SpawnSpec{
		Claim: c.token, Project: r.env.claimProject, Tree: c.tree, Issue: c.issue, Role: c.role,
		Generation: c.gen, BootToken: c.bootToken, Env: map[string]string{"LEGION_E2E_MARKER": c.marker},
		Prompt: runtime.PromptParts{RolePromptPaths: []string{r.prompt}}, Repository: repo, DefaultBranch: branch,
		ResumeSessionFile: resume, PhaseCommits: builtinCommits(c.role),
	}
}

func (r *liveRig) claimRepository(c *liveClaim) ghrepo.Repository {
	if !c.repo.IsZero() {
		return c.repo
	}
	return r.env.repo
}

func (r *liveRig) spawn(c *liveClaim, armed bool) (runtime.Locator, error) {
	if err := r.startRuntimeOnce(); err != nil {
		return runtime.Locator{}, err
	}
	if err := r.recordSandbox(SandboxName(c.token)); err != nil {
		return runtime.Locator{}, err
	}
	c.bootToken, c.gen = r.reg.mint(c.token, armed)
	loc, err := r.rt.Spawn(r.ctx, r.spec(c, ""))
	if err != nil {
		return runtime.Locator{}, err
	}
	c.loc, c.last, c.state = &loc, &loc, stateRunning
	return loc, nil
}

func (r *liveRig) resume(c *liveClaim, file string) (runtime.Locator, error) {
	if err := r.startRuntimeOnce(); err != nil {
		return runtime.Locator{}, err
	}
	c.bootToken, c.gen = r.reg.mint(c.token, true)
	loc, err := r.rt.Resume(r.ctx, c.last, r.spec(c, file))
	if err != nil {
		return runtime.Locator{}, err
	}
	c.loc, c.last, c.state = &loc, &loc, stateRunning
	return loc, nil
}

func (r *liveRig) resumeWithPlugins(c *liveClaim, file string, plugins *runtime.PluginInstall) (runtime.Locator, error) {
	if err := r.startRuntimeOnce(); err != nil {
		return runtime.Locator{}, err
	}
	c.bootToken, c.gen = r.reg.mint(c.token, true)
	spec := r.spec(c, file)
	spec.Plugins = plugins
	loc, err := r.rt.Resume(r.ctx, c.last, spec)
	if err != nil {
		return runtime.Locator{}, err
	}
	c.loc, c.last, c.state = &loc, &loc, stateRunning
	return loc, nil
}

func (r *liveRig) awaitRunning(c *liveClaim, since time.Time) (registration, error) {
	name := SandboxName(c.token)
	var pod *corev1.Pod
	err := r.poll(liveRunningLimit, "pod "+name+" to run with its Sandbox Ready", func() (bool, error) {
		p, err := r.getPod(name)
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if string(p.UID) != c.loc.Sandbox.PodUID {
			return false, fmt.Errorf("pod %s is uid %s, not the pod uid %s the launch returned in process %s", name, p.UID, c.loc.Sandbox.PodUID, c.loc.Incarnation)
		}
		if terminal(p) {
			log, _ := r.initLog(name)
			return false, fmt.Errorf("pod %s (uid %s) ended %s before it ran: %s; init log: %s", name, p.UID, p.Status.Phase, containerStates(p), strings.TrimSpace(log))
		}
		s, err := r.getSandbox(name)
		if err != nil {
			return false, err
		}
		ready := s.condition(conditionReady)
		pod = p
		return p.Status.Phase == corev1.PodRunning && ready != nil && ready.Status == metav1.ConditionTrue, nil
	})
	if err != nil {
		return registration{}, err
	}
	reg, ok := r.reg.await(c.token, c.gen, since, liveBootTimeout)
	if !ok {
		return registration{}, r.networkPathFailure(pod)
	}
	wrote := string(c.role) + ":" + c.loc.Incarnation
	if err := r.poll(liveBootTimeout, "marker "+c.marker+" to hold "+wrote, func() (bool, error) {
		lines, err := r.markerLines(c)
		if err != nil {
			return false, err
		}
		return slices.Contains(lines, wrote), nil
	}); err != nil {
		return registration{}, err
	}
	if err := r.checkSetupRecord(c); err != nil {
		return registration{}, err
	}
	if err := r.recordSession(c); err != nil {
		return registration{}, err
	}
	return reg, nil
}

func (r *liveRig) awaitHelloAgain(c *liveClaim, since time.Time) (registration, error) {
	reg, ok := r.reg.await(c.token, c.gen, since, 2*time.Minute)
	if !ok || reg.hash != tokenHash(c.bootToken) {
		return reg, fmt.Errorf("%s's shim did not say hello again with its generation-%d token", c.name, c.gen)
	}
	return reg, nil
}

func (r *liveRig) networkPathFailure(pod *corev1.Pod) error {
	if r.env.podReachability != "aws-private-ip" {
		return fmt.Errorf("network path: pod %s (uid %s) runs on node %s but no hello reached tcp://%s:%s within %s; check that the reverse-tunnel bridge is still up (its chisel client and kubectl port-forward processes, and the bridge pod's log)",
			pod.Name, pod.UID, pod.Spec.NodeName, r.env.streamAdvertiseHost, r.env.streamPort, liveBootTimeout)
	}
	nodeClass, err := r.kubectl("get", "node", pod.Spec.NodeName, "-o", `jsonpath={.metadata.labels.karpenter\.k8s\.aws/ec2nodeclass}`)
	groups := "(unknown: " + fmt.Sprint(err) + ")"
	if err == nil {
		out, err := r.kubectl("get", "ec2nodeclass", strings.TrimSpace(nodeClass), "-o", "jsonpath={.status.securityGroups[*].id}")
		groups = strings.TrimSpace(out)
		if err != nil {
			groups = "(unknown: " + err.Error() + ")"
		}
	}
	return fmt.Errorf("network path: pod %s (uid %s) runs on node %s but no hello reached tcp://%s:%s within %s; the node's security groups are [%s], and the devbox's security group must admit %s from them",
		pod.Name, pod.UID, pod.Spec.NodeName, r.env.streamAdvertiseHost, r.env.streamPort, liveBootTimeout, groups, r.env.streamPort)
}

func (r *liveRig) suspend(c *liveClaim) error {
	if err := r.rt.Suspend(r.ctx, *c.loc); err != nil {
		return err
	}
	c.loc, c.state = nil, stateSuspended
	return nil
}

func (r *liveRig) ensureRunning(c *liveClaim) error {
	if c.state == stateRunning {
		return nil
	}
	since := time.Now()
	var err error
	if c.state == stateNone {
		_, err = r.spawn(c, true)
	} else {
		_, err = r.resume(c, c.session)
	}
	if err == nil {
		_, err = r.awaitRunning(c, since)
	}
	if err != nil {
		return fmt.Errorf("setup: %s running: %w", c.name, err)
	}
	note("runtime", "setup: %s running at generation %d", c.name, c.gen)
	return nil
}

func (r *liveRig) ensureSuspended(c *liveClaim) error {
	if c.state == stateSuspended {
		return nil
	}
	if err := r.ensureRunning(c); err != nil {
		return err
	}
	if err := r.suspend(c); err != nil {
		return fmt.Errorf("setup: suspend %s: %w", c.name, err)
	}
	note("runtime", "setup: %s suspended", c.name)
	return nil
}

func containerStates(p *corev1.Pod) string {
	var parts []string
	for _, statuses := range [][]corev1.ContainerStatus{p.Status.InitContainerStatuses, p.Status.ContainerStatuses} {
		for _, s := range statuses {
			switch {
			case s.State.Terminated != nil:
				parts = append(parts, fmt.Sprintf("%s terminated %s exit %d", s.Name, s.State.Terminated.Reason, s.State.Terminated.ExitCode))
			case s.State.Waiting != nil:
				parts = append(parts, fmt.Sprintf("%s waiting %s", s.Name, s.State.Waiting.Reason))
			case s.State.Running != nil:
				parts = append(parts, s.Name+" running")
			}
		}
	}
	return strings.Join(parts, "; ")
}

func short(uid string) string {
	if len(uid) > 8 {
		return uid[:8]
	}
	return uid
}

func ignoreNotFound(err error) error {
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func (r *liveRig) live() []*liveClaim {
	var out []*liveClaim
	for _, c := range r.claims {
		if c.state == stateRunning {
			out = append(out, c)
		}
	}
	return out
}

func (r *liveRig) known(skip *liveClaim) []runtime.Known {
	var out []runtime.Known
	for _, c := range r.claims {
		if c == skip || c.state == stateNone || c.state == stateReleased {
			continue
		}
		out = append(out, runtime.Known{Claim: c.token, Locator: c.loc})
	}
	return out
}
