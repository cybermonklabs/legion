//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const upgradeNewImageEnv = "LEGION_E2E_IMAGE_NEW"
const upgradeCaseEnv = "LEGION_E2E_UPGRADE_CASE"

const upgradeTick = 10 * time.Second

const upgradeRouteConfigMap = "automatic-upgrade-route"

var upgradeRepository = ghrepo.MustParse("legion-e2e/automatic-upgrade")

const upgradePlanDocument = "5d0f3c8e-2b7a-4c91-8e46-a13f9b0d7c25"

//nolint:paralleltest // it gives the process back the operator's own environment (fixtureenv.Live).
func TestAnAutomaticUpgradeKeepsAndResumesTheTaskLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newUpgradeRun(t)
	defer r.writeReport()
	runs := r.stepRuns()
	for _, name := range upgradeStepPlan(r.fixture, r.fault) {
		run, ok := runs[name]
		if !ok {
			t.Fatalf("the step plan names %s, which the driver has no step for", name)
		}
		r.step(name, run)
	}
}

func (r *upgradeRun) stepRuns() map[string]func(*upgradeStep) {
	replace, resume := r.replace, r.resumedAfterRound
	if r.due() {
		replace, resume = r.replaceDue, r.resumedOnItsOwn
	}
	return map[string]func(*upgradeStep){
		"boot-with-the-first-image":          func(s *upgradeStep) { r.boot(s, r.images[0]) },
		"prepare-the-first-pod":              r.startTask,
		"boot-with-the-new-image":            r.upgrade,
		"ordinary-image-drift-keeps-the-pod": r.ordinaryDrift,
		"replace-the-" + r.fixture + "-pod":  replace,
		"resume-the-task-in-the-new-pod":     resume,
		"create-dirty-work-in-the-child-pod": r.startChild,
		"close-the-child-pod":                r.closeChild,
		"prepare-the-project-release":        r.prepareRelease,
		"dry-run-the-project-release":        r.dryRunRelease,
		"release-the-project":                r.releaseProject,
		"no-controller-took-a-turn":          r.noController,
		"no-checkout-records":                r.noCheckoutRecords,
	}
}

func (r *upgradeRun) noCheckoutRecords(s *upgradeStep) {
	ctx, cancel := context.WithTimeout(r.t.Context(), 10*time.Second)
	defer cancel()
	var notices int
	err := r.st.Pool().QueryRow(ctx, `select count(*) from outbox where issue in ($1, $2) and kind in ('notice', 'controller_notice')
			and payload->>'kind' in ('workspace-kept', 'workspace-taken', 'workspace-no-reader')`, r.issue, r.child).Scan(&notices)
	if err != nil {
		s.fail("could not read checkout notices: %v", err)
	}
	// Task E port (INFRA-9487): B's release migration drops two of these tables, so each count runs only
	// where the table exists, and the absence is recorded.
	counts := map[string]int{}
	var absent []string
	for _, table := range []string{"pod_holds", "workspace_release_confirmations", "issue_pod_disks"} {
		var exists bool
		if err := r.st.Pool().QueryRow(ctx, `select to_regclass('public.' || $1) is not null`, table).Scan(&exists); err != nil {
			s.fail("could not read whether table %s exists: %v", table, err)
		}
		if !exists {
			absent = append(absent, table)
			continue
		}
		var n int
		if err := r.st.Pool().QueryRow(ctx, `select count(*) from `+pgx.Identifier{table}.Sanitize()+` where issue in ($1, $2)`, r.issue, r.child).Scan(&n); err != nil {
			s.fail("could not count %s: %v", table, err)
		}
		counts[table] = n
	}
	if notices != 0 || counts["pod_holds"] != 0 || counts["workspace_release_confirmations"] != 0 || counts["issue_pod_disks"] != 0 {
		s.fail("found %d checkout notices and these pod hold, release confirmation and preserved pod disk rows: %v", notices, counts)
	}
	s.note("no stored checkout notice, pod hold, consent or preservation record for %s or %s (rows %v; tables absent from the schema: %v)",
		r.issue, r.child, counts, absent)
}

type upgradeRun struct {
	t                *testing.T
	fixture          string
	notifications    upgradeTraffic
	dispatchCalls    upgradeTraffic
	evidence         string
	work             string
	host, bind       string
	tools            *roleProfileRun
	dsn              string
	st               *store.Store
	kube             kubernetes.Interface
	kubeconfig       string
	kubeContext      string
	daemonKubeconfig string
	wire             upgradeTraffic
	kubeCalls        upgradeTraffic
	drifts           upgradeTraffic
	fault            string
	staleAttempt     chan upgradeStaleAttempt
	kubeOperations   []upgradeKubeOperation
	kubeMu           sync.Mutex
	images           [2]string
	sessionDSN       string
	origin           *upgradeOrigin
	github           string
	board            *liveDispatch
	front            *roleProfileDispatch
	model            *upgradeModel
	natsURL          string
	cli, configPath  string
	listener         string

	project, ptoken, stateDir, issue, ask string
	implementer, controller               claim.Token
	instructions, operatorTokenFile       string
	envoyTokenFile                        string
	broker                                kindBroker
	apiSocket, streamSocket               *os.File
	apiPort, streamPort                   int
	cfg                                   config.Config
	d                                     *daemon
	boots                                 int

	work1, work2, commit1Call string
	session                   string
	generation                uint64
	pod1, pod2, childPod      upgradePod
	child                     string
	childRole                 claim.Token
	replacedMark              int
	report                    upgradeReport
}

type upgradeReport struct {
	Project     string                 `json:"project"`
	Fixture     string                 `json:"fixture"`
	Issue       string                 `json:"issue"`
	Implementer string                 `json:"implementer"`
	Ask         string                 `json:"ask"`
	Images      [2]string              `json:"images"`
	Origin      string                 `json:"origin"`
	Work        map[string]string      `json:"work"`
	Steps       []*upgradeStepResult   `json:"steps"`
	Snapshots   []upgradeSnapshot      `json:"snapshots"`
	PersonActs  []string               `json:"personActs"`
	Controller  string                 `json:"controller"`
	Failure     string                 `json:"failure,omitempty"`
	Trigger     string                 `json:"trigger,omitempty"`
	Compared    []upgradeCompared      `json:"compared,omitempty"`
	Coverage    map[string]uint64      `json:"coverage"`
	Kubernetes  []upgradeKubeOperation `json:"kubernetes"`
}

type upgradeStepResult struct {
	Name    string   `json:"name"`
	OK      bool     `json:"ok"`
	Seconds int      `json:"seconds"`
	Notes   []string `json:"notes"`
}

type upgradeSnapshot struct {
	Moment string            `json:"moment"`
	At     time.Time         `json:"at"`
	Claim  map[string]any    `json:"claim"`
	Pods   []upgradePod      `json:"pods"`
	Ask    *record.RootAsk   `json:"ask"`
	Issue  map[string]any    `json:"issue"`
	Origin map[string]string `json:"origin"`
}

type upgradePod struct {
	Name       string    `json:"name"`
	UID        string    `json:"uid"`
	Sandbox    string    `json:"sandbox,omitempty"`
	Phase      string    `json:"phase"`
	Created    time.Time `json:"created"`
	Deleting   bool      `json:"deleting"`
	Images     []string  `json:"images"`
	Containers []string  `json:"containers"`
	spec       corev1.PodSpec
}

func newUpgradeRun(t *testing.T) *upgradeRun {
	t.Helper()
	daemonLog := os.Getenv(liveDaemonLogEnv)
	if daemonLog == "" {
		t.Skipf("%s is unset, so this driver runs outside its script; scripts/e2e/automatic-upgrade-kind.sh sets it", liveDaemonLogEnv)
	}
	r := &upgradeRun{t: t, evidence: filepath.Dir(daemonLog), work: t.TempDir(), bind: "0.0.0.0"}
	r.fixture = os.Getenv(upgradeCaseEnv)
	if r.fixture == "" {
		r.fixture = "dirty"
	}
	switch r.fixture {
	case "published", "dirty", "dirty-reachable", "unpushed", "ordinary", "turn", "background", "stale", "due", "due-pushed":
	default:
		t.Fatalf("unknown upgrade fixture %q", r.fixture)
	}
	r.staleAttempt = make(chan upgradeStaleAttempt, 1)
	r.fault = os.Getenv("LEGION_E2E_UPGRADE_FAULT")
	r.cli = roleProfileEnv(t, "LEGION_E2E_UPGRADE_CLI")
	if err := os.MkdirAll(filepath.Join(r.evidence, "requests"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.host = upgradeHostIP(t)
	r.kubeconfig, r.kubeContext = roleProfileEnv(t, "LEGION_E2E_KUBECONFIG"), roleProfileEnv(t, "LEGION_E2E_KUBE_CONTEXT")
	if !strings.HasPrefix(r.kubeContext, "kind-") {
		t.Fatalf("LEGION_E2E_KUBE_CONTEXT %q is no kind cluster's context (kind-<name>): the proof makes and deletes Sandboxes", r.kubeContext)
	}
	r.images = [2]string{roleProfileEnv(t, "LEGION_E2E_IMAGE"), roleProfileEnv(t, upgradeNewImageEnv)}
	if r.images[0] == r.images[1] {
		t.Fatalf("the image the run starts from and the one it upgrades to are both %s", r.images[0])
	}
	r.sessionDSN = roleProfileEnv(t, "LEGION_E2E_SESSION_DSN")
	r.dsn = testDSN(t)
	ctx := context.Background()
	var err error
	if r.st, err = testpg.OpenStore(ctx, r.dsn); err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(r.st.Close)
	migrateTestStore(t, ctx, r.dsn, r.st)
	r.project = "U" + strings.ToUpper(upgradeHex(t, 4))
	if r.ptoken, err = claim.ProjectToken(r.project); err != nil {
		t.Fatal(err)
	}
	r.issue = r.project + "-1"
	r.child = r.project + "-2"
	if r.childRole, err = claim.NewToken(r.ptoken, r.child, claim.RoleImplementer); err != nil {
		t.Fatal(err)
	}
	if r.implementer, err = claim.NewToken(r.ptoken, r.issue, claim.RoleImplementer); err != nil {
		t.Fatal(err)
	}
	r.controller = claim.ControllerToken(r.ptoken)
	r.ask = "00000000-0000-4000-8000-" + upgradeHex(t, 6)
	r.stateDir = shortTempDir(t)
	envoyToken := "automatic-upgrade-" + upgradeHex(t, 8)
	r.tools = &roleProfileRun{t: t, runtime: "kubernetes", evidence: r.evidence, work: r.work, host: r.host, bind: r.bind, envoyToken: envoyToken}
	r.operatorTokenFile = r.tools.secretFile("operator-token", testOperatorToken)
	r.envoyTokenFile = r.tools.secretFile("envoy-token", envoyToken)
	r.broker = kindBrokerFromEnv(t)
	r.instructions = filepath.Join(r.work, "instructions.md")
	writeProofFile(t, r.instructions, "Automatic upgrade proof: these are the deployment's instructions.\n")
	r.report = upgradeReport{Project: r.project, Fixture: r.fixture, Issue: r.issue, Implementer: string(r.implementer), Ask: r.ask,
		Images: r.images, Controller: string(r.controller), Work: map[string]string{}, Coverage: map[string]uint64{}}
	r.generation = 1
	fmt.Printf("   project %s, task %s, implementer %s; images %s then %s; services at %s; evidence %s\n",
		r.project, r.issue, r.implementer, r.images[0], r.images[1], r.host, r.evidence)

	r.origin = serveUpgradeOrigin(t, r.work, r.evidence, r.bind, r.host, upgradeRepository)
	r.origin.setBranch(claim.IssueBranch(r.issue), r.origin.head(r.origin.branch))
	r.origin.setBranch(claim.IssueBranch(r.child), r.origin.head(r.origin.branch))
	r.github = r.origin.serveGitHub(r.evidence)
	r.report.Origin = r.origin.base
	r.model = serveUpgradeModel(t, r.bind, r.host, filepath.Join(r.evidence, "requests"), r.issue, upgradeHex(t, 4),
		string(r.implementer), string(r.controller))
	r.board = newLiveDispatch(t, r.project)
	r.front = &roleProfileDispatch{log: evidenceFile(t, filepath.Join(r.evidence, "dispatch-pane-calls.log")), repo: upgradeRepository.String()}
	r.front.url = r.watchDispatch(r.front)
	r.front.use(r.board, r.project)
	r.natsURL = r.tools.startNATS()
	r.tools.natsURL = r.natsURL
	r.tools.startListener()
	r.listener = r.watchListener(r.tools.listener)

	rc, err := kubeClient(config.Kubernetes{Kubeconfig: r.kubeconfig, Context: r.kubeContext})
	if err != nil {
		t.Fatal(err)
	}
	if err := sandbox.CheckInstalled(ctx, rc, agentSandbox); err != nil {
		t.Fatalf("the cluster check: %v", err)
	}
	if r.kube, err = kubernetes.NewForConfig(rc); err != nil {
		t.Fatal(err)
	}
	r.tools.kube = r.kube
	r.daemonKubeconfig = r.watchKubernetes(rc)
	r.tools.apply(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: upgradeRouteConfigMap, Namespace: roleProfileNamespace},
		Data:       map[string]string{"models.yml": roleProfileModels(r.model.url), "overlay.yml": roleProfileOverlay(roleProfileModel)},
	})
	r.tools.apply(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: sandbox.ProvidersSecretName(r.ptoken), Namespace: roleProfileNamespace},
		Data:       map[string][]byte{"SESSION_DSN": []byte(r.sessionDSN)},
	})
	r.apiSocket, r.apiPort = r.holdSocket()
	r.streamSocket, r.streamPort = r.holdSocket()
	r.model.enqueue(upgradeAction{kind: "verify", holdEnd: true})
	return r
}

func upgradeHex(t *testing.T, n int) string {
	t.Helper()
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw)
}

func (r *upgradeRun) holdSocket() (*os.File, int) {
	listener, port := heldPort(r.t, r.bind)
	socket, err := listener.File()
	if err != nil {
		r.t.Fatalf("take the socket of port %d: %v", port, err)
	}
	r.t.Cleanup(func() { _ = socket.Close(); _ = listener.Close() })
	return socket, port
}

func upgradeSocketListen(socket *os.File, port int) func(network, address string) (net.Listener, error) {
	want := strconv.Itoa(port)
	return func(network, address string) (net.Listener, error) {
		if _, got, err := net.SplitHostPort(address); err != nil || got != want || !strings.HasPrefix(network, "tcp") {
			return nil, &net.AddrError{Err: "the proof holds a socket for port " + want + " alone", Addr: address}
		}
		return net.FileListener(socket)
	}
}

type upgradeStep struct {
	r       *upgradeRun
	name    string
	started time.Time
	result  *upgradeStepResult
}

func (r *upgradeRun) step(name string, body func(s *upgradeStep)) {
	s := &upgradeStep{r: r, name: name, started: time.Now(), result: &upgradeStepResult{Name: name, Notes: []string{}}}
	r.report.Steps = append(r.report.Steps, s.result)
	fmt.Printf("== %s\n", name)
	body(s)
	s.result.OK, s.result.Seconds = true, int(time.Since(s.started).Seconds())
	fmt.Printf("ok %s (%ds)\n", name, s.result.Seconds)
}

func (s *upgradeStep) note(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	s.result.Notes = append(s.result.Notes, line)
	fmt.Printf("   %s\n", line)
}

func (s *upgradeStep) fail(format string, args ...any) {
	why := fmt.Sprintf(format, args...)
	if len(why) > 4096 {
		why = why[:4096] + " (truncated)"
	}
	s.result.Seconds = int(time.Since(s.started).Seconds())
	s.r.report.Failure = s.name + ": " + why
	fmt.Printf("FAIL %s: %s\n", s.name, why)
	s.r.t.FailNow()
}

func (s *upgradeStep) await(bound time.Duration, what string, met func() (bool, string)) string {
	var read string
	if !testwait.Holds(bound, 2*time.Second, func() bool {
		var done bool
		done, read = met()
		return done
	}) {
		s.fail("%s did not happen within %s; the last read: %s", what, bound, read)
	}
	return read
}

func (r *upgradeRun) writeReport() {
	r.kubeMu.Lock()
	r.report.Kubernetes = slices.Clone(r.kubeOperations)
	r.kubeMu.Unlock()
	body, err := json.MarshalIndent(r.report, "", "  ")
	if err == nil {
		err = os.WriteFile(filepath.Join(r.evidence, "report.json"), body, 0o644)
	}
	if err != nil {
		r.t.Errorf("write the report: %v", err)
	}
}

func (r *upgradeRun) boot(s *upgradeStep, image string) {
	t := r.t
	r.boots++
	dir := filepath.Join(r.evidence, "boot-"+strconv.Itoa(r.boots))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := writeUpgradeConfig(t, upgradeFile{
		Dir: dir, Project: r.project, StateDir: r.stateDir, DSN: r.dsn, Bind: r.bind, AdvertiseHost: r.host,
		Port: r.apiPort, WorkerStreamPort: r.streamPort, DaemonURL: "http://" + net.JoinHostPort(r.host, strconv.Itoa(r.apiPort)),
		EnvoyURL: r.listener, DispatchURL: r.front.url, NatsURLs: []string{r.natsURL},
		EnvoyTokenFile: r.envoyTokenFile, OperatorTokenFile: r.operatorTokenFile, Broker: r.broker,
		Instructions: r.instructions, Image: image, Context: r.kubeContext,
		RouteConfigMap: upgradeRouteConfigMap, GitBaseURL: r.origin.base, GitCAFile: r.origin.caFile,
		Kubeconfig: r.daemonKubeconfig,
	})
	r.configPath = path
	r.cfg = loadRoleProfileConfig(t, path)
	if r.boots == 1 {
		r.seedIssue(s, r.issue)
	}
	sink := &upgradeBoundedLog{w: evidenceFile(t, filepath.Join(dir, "daemon.log")), remaining: 32 << 20}
	log := slog.New(slog.NewJSONHandler(sink, &slog.HandlerOptions{Level: slog.LevelDebug}))
	o := overrides{
		listen: upgradeSocketListen(r.apiSocket, r.apiPort), streamListen: r.listenWorkerStream,
		workflowTokens: roleProfileTokens{&workflowTokenRecorder{}}, githubAPI: r.github, orphanSweep: upgradeTick,
	}
	// Task E port to C4 (INFRA-9487): only the stale and ordinary fixtures need the audited runtime, so the
	// other arms run the composition's runtime unwrapped.
	if r.fixture == "stale" || r.fixture == "ordinary" {
		o.wrapRuntime = func(rt runtime.Runtime) runtime.Runtime {
			kube, ok := rt.(*sandbox.Runtime)
			if !ok {
				t.Fatalf("automatic upgrade proof requires the real Sandbox runtime, got %T", rt)
			}
			return &upgradeAuditRuntime{Runtime: kube, run: r}
		}
	}
	r.d = startDaemonLoggingFor(t, t, r.cfg, o, log)
	s.note("boot %d serves at %s on the worker image %s, its file %s and its log %s", r.boots, r.cfg.DaemonURL, image, path, filepath.Join(dir, "daemon.log"))
}

func (r *upgradeRun) seedIssue(s *upgradeStep, key string) {
	t := r.t
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	var parent *string
	parentKey := ""
	if key != r.issue {
		parent = &r.issue
		parentKey = r.issue
	}
	status := workflow.PhaseStatus(phase.Implementing)
	artifact := "spec-" + r.issue
	r.board.place(key, status, parentKey, true)
	r.board.approve(artifact, 1, 1)
	records := record.NewStore()
	engine := workflow.New(records, engineConfig(r.cfg, "", nil), quietLogger(), workflowtest.Core)
	proof := &liveProof{t: t, cfg: r.cfg, board: r.board, st: r.st, records: records, project: r.ptoken}
	head := r.origin.head(r.origin.branch)
	issue := record.Issue{
		Key: key, Repo: upgradeRepository.String(), DefaultBranch: r.origin.branch, GitHubRepo: upgradeRepository.String(),
		Tree: r.issue, Parent: parent, Project: r.project, Title: "Automatic upgrade proof: " + key, Phase: phase.Implementing, Generation: r.generation,
		Status: workflow.PhaseStatus(phase.Implementing), DispatchStatus: workflow.PhaseStatus(phase.Implementing), Rank: "A",
		LastDispatchSeq: 1, HandedOver: true,
	}
	approved := 1
	if err := seedTransact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
			return err
		}
		if parent == nil {
			if err := records.PutGate(ctx, tx, record.DesignGate{Issue: key, ArtifactID: artifact, LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true}); err != nil {
				return err
			}
			if err := records.PutPullRequest(ctx, tx, record.PullRequest{
				State: record.PullRequestOpen, Issue: key, Repo: upgradeRepository.String(), Number: 1, Branch: claim.IssueBranch(key),
				HeadSHA: head, Base: r.origin.branch, Failing: []string{},
			}); err != nil {
				return err
			}
		}
		if err := proof.admit(ctx, tx, key); err != nil {
			return err
		}
		architect, err := claim.NewToken(r.ptoken, r.issue, claim.RoleArchitect)
		if err != nil {
			return err
		}
		given := r.upgradePlan()
		version := record.PlanVersion{Issue: key, Generation: issue.Generation, Version: given.Version, ArtifactID: given.ArtifactID,
			Source: record.PlanSourceOwner, GivenBy: architect, GivenAt: time.Now()}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, task := range given.Tasks {
			version.Added = append(version.Added, task.ID)
			row := record.PlanTask{Issue: key, Generation: issue.Generation, Task: task.ID, PlanVersion: given.Version, BlockText: task.Text,
				Needs: task.Needs, State: record.TaskWaiting}
			if len(task.Needs) == 0 {
				row.State, row.Place = record.TaskRunning, record.TaskPlace{Kind: record.PlaceStep, Position: 1}
			}
			tasks = append(tasks, row)
			for i, step := range task.Steps {
				steps = append(steps, record.PlanStep{Issue: key, Generation: issue.Generation, Task: task.ID, Position: i + 1, Role: step.Role,
					Type: record.BuiltinDeployment.Roles[step.Role].Type, Agent: claim.RoleAgentName(claim.Role(step.Role))})
			}
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		running, ok := stored.TaskOf("a")
		if !ok {
			return fmt.Errorf("the plan of %s at generation %d holds no task a", key, issue.Generation)
		}
		if _, err := records.AssignTaskBranch(ctx, tx, running.ID); err != nil {
			return err
		}
		seeded, err := seedIssueAt(ctx, tx, records, issue, phase.Implementing)
		if err != nil {
			return err
		}
		return startRoles(ctx, tx, records, engine, seeded, []claim.Role{claim.RoleImplementer})
	}); err != nil {
		s.fail("seed the task through the daemon's start path: %v", err)
	}
	if parent == nil {
		if _, err := r.st.OpenTreeLifecycle(ctx, r.ptoken, key, treelifecycle.AuthorityWorkflow); err != nil {
			s.fail("open the lifecycle of %s: %v", key, err)
		}
	}
	s.note("seeded %s in implementing; origin's %s is at %s", key, claim.IssueBranch(key), head)
}

func (r *upgradeRun) startTask(s *upgradeStep) {
	s.await(8*time.Minute, "the implementer's first open turn", func() (bool, string) {
		for _, req := range r.model.since(0, "implementer") {
			if id, _, ok := r.model.output(req.seq); ok && strings.HasPrefix(id, "upgrade_verify_") {
				r.commit1Call = id
				return true, id
			}
		}
		return false, r.claimLine()
	})
	r.publishAsk(s)
	s.await(2*time.Minute, "the daemon's record of the person's open question", func() (bool, string) {
		ask, err := r.rootAsk()
		return err == nil && ask != nil && ask.Open && ask.WithHuman(), fmt.Sprintf("%+v %v", ask, err)
	})
	pods := r.livePods(s, r.issue)
	if len(pods) != 1 || !slices.Contains(pods[0].Images, r.images[0]) {
		s.fail("want one pod on %s, saw %+v", r.images[0], pods)
	}
	r.pod1 = pods[0]
	if r.session, _ = r.listed(r.implementer)["session"].(string); r.session == "" {
		s.fail("the daemon lists no session of the implementer: %s", r.claimLine())
	}
	branch := claim.IssueBranch(r.issue)
	want := r.origin.head(branch)
	if want == "" {
		s.fail("fixture origin ref %s is missing", branch)
	}
	switch r.fixture {
	case "published", "unpushed", "due", "due-pushed":
		r.work1 = r.makeLocalCommit(s, r.pod1)
		if r.fixture != "unpushed" {
			r.podExec(s, r.pod1, `jj bookmark track "$1" --remote origin
jj bookmark set "$1" -r "$2"
jj git push --bookmark "$1"`, branch, r.work1)
			want = r.work1
		}
		if r.fixture == "due" {
			r.work2 = r.makeLocalCommitIn(s, r.pod1, "automatic-upgrade-unpushed.txt")
		}
	case "dirty", "dirty-reachable":
		// Task E port (INFRA-9487): the dirty fixture holds uncommitted tracked changes and a commit on no
		// remote branch; dirty-reachable holds the tracked changes alone, over origin's head (control K-C2).
		if r.fixture == "dirty" {
			r.work1 = r.makeLocalCommit(s, r.pod1)
		}
		r.dirtyTrackedFile(s, r.pod1)
	}
	if got := r.origin.head(branch); got != want {
		s.fail("origin ref %s is %s, want %s", branch, got, want)
	}
	parent := r.podExec(s, r.pod1, `jj log --no-graph -r '@-' -T commit_id`)
	wantParent := want
	switch r.fixture {
	case "unpushed":
		wantParent = r.work1
	case "due":
		wantParent = r.work2
	case "dirty":
		wantParent = r.work1
	}
	if parent != wantParent {
		s.fail("workspace head %s does not match the %s fixture at %s (origin %s)", parent, r.fixture, wantParent, want)
	}
	if r.fixture != "dirty" && r.fixture != "dirty-reachable" {
		if dirty := r.podExec(s, r.pod1, `jj diff --name-only`); dirty != "" {
			s.fail("the %s fixture has a dirty working copy: %q", r.fixture, dirty)
		}
	} else {
		r.requireLocalOnlyWork(s, r.pod1, "before the upgrade")
	}
	r.report.Work["fixture-head"] = parent
	r.report.Work["fixture-origin-head"] = want
	r.snapshot(s, "before-the-upgrade")
	s.note("%s fixture: pod %s, checkout %s, origin %s at %s", r.fixture, r.pod1.UID, parent, branch, want)
	if r.due() {
		r.report.Work["pushed"], r.report.Work["unpushed"] = r.work1, r.work2
		s.note("before the upgrade: task %s in pod %s (%s) on %s, implementer session %s in its first turn, pushed commit %s on origin's %s, unpushed local commit %q, open request %s",
			r.issue, r.pod1.Name, r.pod1.UID, r.images[0], r.session, r.work1, branch, r.work2, r.ask)
	}
}

// requireLocalOnlyWork reads the pod's tracked diff and live checkout parent and requires the parent to be
// absent from every origin branch whose head is known (Task E c-sandbox subject and control K-C2).
func (r *upgradeRun) requireLocalOnlyWork(s *upgradeStep, pod upgradePod, moment string) {
	changed := r.podExec(s, pod, `jj diff --name-only`)
	if changed != "README.md" {
		s.fail("the pod %s tracked diff %s is %q, want only the tracked README.md edit", pod.UID, moment, changed)
	}
	parent := r.podExec(s, pod, `jj log --no-graph -r '@-' -T commit_id`)
	heads := strings.Fields(r.origin.must("", "--git-dir="+r.origin.bare, "for-each-ref", "--format=%(objectname)", "refs/heads"))
	reachable := strings.Fields(r.origin.must("", "--git-dir="+r.origin.bare, "rev-list", "--branches"))
	if len(heads) == 0 || len(reachable) == 0 {
		s.fail("origin names %d branch heads and %d reachable commits, so no absence can be read", len(heads), len(reachable))
	}
	if slices.Contains(reachable, parent) {
		s.fail("the checkout parent %s of pod %s %s is reachable from an origin branch (%d heads, %d reachable commits), so the pod holds no commit on no remote branch",
			parent, pod.UID, moment, len(heads), len(reachable))
	}
	s.note("pod %s %s: tracked diff %q; checkout parent %s is on none of origin's %d branch heads (%d reachable commits)",
		pod.UID, moment, changed, parent, len(heads), len(reachable))
}

func (r *upgradeRun) publishAsk(s *upgradeStep) {
	r.publishEvent(s, r.issue, "ask.opened", map[string]any{
		"id": r.ask, "kind": record.AskQuestion, "author": map[string]any{"kind": "user", "id": "automatic-upgrade-person"},
	})
}

func (r *upgradeRun) publishEvent(s *upgradeStep, issue, kind string, payload map[string]any) {
	event, id := r.board.storeNext(map[string]any{
		"issue_key": issue, "project": r.project, "seq": int64(2), "type": kind,
		"actor":  map[string]any{"kind": "user", "id": "automatic-upgrade-person"},
		"notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano), "payload": payload,
	})
	subject := "notifications.dispatch.issue." + issue + "." + kind
	envelope, err := json.Marshal(map[string]any{
		"event_id": id, "source": "dispatch", "source_event_id": id, "topic": subject, "dedupe_key": id,
		"issued_at": time.Now().UnixMilli(), "payload_summary": subject, "payload": string(event), "trace_id": id,
	})
	if err != nil {
		s.fail("encode the ask's envelope: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := workflowJetStream(r.t, r.natsURL).Publish(ctx, subject, envelope); err != nil {
		s.fail("publish %s: %v", subject, err)
	}
	s.note("published %s", subject)
}

func (r *upgradeRun) upgrade(s *upgradeStep) {
	if r.model.holding() == 0 {
		s.fail("the first turn did not stay open until the new boot")
	}
	r.d.stop()
	r.boot(s, r.images[1])
	pods := r.livePods(s, r.issue)
	if len(pods) != 1 || pods[0].UID != r.pod1.UID || !slices.Contains(pods[0].Images, r.images[0]) {
		s.fail("the image change replaced the busy pod at boot: %+v", pods)
	}
}

func (r *upgradeRun) requestUpdate(s *upgradeStep) {
	status, raw := r.d.request(http.MethodPost, "/legion/v1/grants", struct{}{}, true)
	var grant api.GrantResponse
	if status != http.StatusOK || json.Unmarshal(raw, &grant) != nil || grant.GrantID == "" {
		s.fail("the operator could not obtain a controller grant (status %d)", status)
	}
	status, raw = r.d.request(http.MethodPost, "/legion/v1/issues/pod-update", api.PodUpdateRequest{
		GrantID: grant.GrantID, Issue: r.issue,
	}, false)
	var round api.PodUpdateResponse
	if status != http.StatusOK || json.Unmarshal(raw, &round) != nil || !round.Opened ||
		round.Round != supervise.PodRound(r.pod1.UID) || round.Reasons != requestedPodUpdateReasons {
		s.fail("the operator's request did not authorize replacement of %s (status %d): %s", r.pod1.UID, status, raw)
	}
	r.report.Trigger = fmt.Sprintf("the operator identity (the daemon's operator token) minted grant %s and asked POST /legion/v1/issues/pod-update for %s; no controller session took part",
		grant.GrantID, r.issue)
	s.note("explicitly authorized round %s for %s: %s", round.Round, r.issue, round.Reasons)
}

func (r *upgradeRun) replace(s *upgradeStep) {
	firstOp := r.kubePosition()
	r.model.let()
	s.await(time.Minute, "the original turn to end in its pod", func() (bool, string) {
		role := r.listed(r.implementer)
		return role["inTurn"] == false, upgradeClaimLine(role)
	})
	round := supervise.PodRound(r.pod1.UID)
	answer := upgradeAction{kind: "answer", round: round, holdEnd: true}
	if r.fixture == "background" {
		answer.then = &upgradeAction{kind: "writer"}
	}
	r.model.enqueue(answer)
	if r.fixture == "dirty" {
		r.requireLocalOnlyWork(s, r.pod1, "immediately before the authorized replacement")
	}
	r.requestUpdate(s)
	var deadline time.Time
	s.await(4*upgradeTick, "the update round to open on the stored claim", func() (bool, string) {
		c := r.storedWorker(s)
		if c.UpdateRound == round && c.UpdateOpenedAt != nil {
			deadline = c.UpdateOpenedAt.Add(time.Duration(upgradeRoundGraceMinutes) * time.Minute)
			return true, fmt.Sprintf("round %q opened at %s, deadline %s", round, c.UpdateOpenedAt, deadline)
		}
		if r.podGone(s, r.pod1) {
			s.fail("pod %s was removed before its update round %s opened", r.pod1.UID, round)
		}
		return false, fmt.Sprintf("round %q, opened at %v", c.UpdateRound, c.UpdateOpenedAt)
	})
	s.await(4*upgradeTick, "the worker's answer to the actual update request", func() (bool, string) {
		c := r.storedWorker(s)
		if r.podGone(s, r.pod1) {
			if r.fixture == "turn" && c.UpdateSignalledAt != nil && r.model.holding() != 0 {
				r.requireReplacedBeforeTheBound(s, round, r.requireKubeReplacement(s, firstOp, r.pod1), deadline)
				s.fail("Kubernetes removed pod %s with its active turn still running", r.pod1.UID)
			}
			s.fail("pod %s was removed before its worker answered %s", r.pod1.UID, round)
		}
		return c.UpdateRound == round && c.UpdateSignalledAt != nil && r.model.holding() != 0,
			fmt.Sprintf("round %q, answered at %v", c.UpdateRound, c.UpdateSignalledAt)
	})
	if r.fixture != "turn" {
		r.model.let()
	}
	var writerStoppedAt time.Time
	switch r.fixture {
	case "turn":
		r.holdActivity(s, firstOp, deadline, "active turn", func() bool {
			return r.model.holding() != 0 && r.listed(r.implementer)["inTurn"] == true
		})
		r.model.let()
	case "background":
		s.await(3*upgradeTick, "the writer the answering turn started after its answer to be reported running", func() (bool, string) {
			c := r.storedWorker(s)
			if r.podGone(s, r.pod1) && c.ActivityBackground && !c.ActivityAt.Before(c.LastTurnStart) {
				r.requireReplacedBeforeTheBound(s, round, r.requireKubeReplacement(s, firstOp, r.pod1), deadline)
				s.fail("Kubernetes removed pod %s with its background writer still running", r.pod1.UID)
			}
			return r.listed(r.implementer)["inTurn"] == false && c.ActivityBackground &&
				!c.ActivityAt.Before(c.LastTurnStart), fmt.Sprintf("activity at %s after turn start %s", c.ActivityAt, c.LastTurnStart)
		})
		heartbeat := r.podExec(s, r.pod1, `cat `+upgradeWriterHeartbeat)
		r.holdActivity(s, firstOp, deadline, "background writer", func() bool {
			c := r.storedWorker(s)
			return r.listed(r.implementer)["inTurn"] == false && c.ActivityBackground &&
				slices.Contains(c.ActivityKinds, "async-job") && !c.ActivityAt.Before(c.LastTurnStart)
		})
		if last := r.podExec(s, r.pod1, `cat `+upgradeWriterHeartbeat); last == heartbeat {
			s.fail("the real writer did not make progress during the hold")
		}
		writerStoppedAt = time.Now().UTC()
		r.podExec(s, r.pod1, `touch `+upgradeWriterStop)
	}
	if r.fixture == "stale" {
		r.requireStaleTargetStayed(s)
		return
	}
	if r.fault == "replacement-dirty-old-hold" && r.fixture == "dirty" {
		const marker = "control replacement-dirty-old-hold reached its guard"
		s.await(4*upgradeTick, "the due operation to find and hold the dirty checkout", func() (bool, string) {
			log, err := os.ReadFile(filepath.Join(r.evidence, "boot-2", "daemon.log"))
			if err != nil {
				s.fail("read the actual replacement operation's log: %v", err)
			}
			for _, line := range loggedMessages(r.t, string(log), marker) {
				if line["pod"] == r.pod1.UID && line["changed"] == "README.md" && strings.Contains(fmt.Sprint(line["unpushed"]), r.work1) {
					return true, r.pod1.UID
				}
			}
			return false, r.pod1.UID
		})
		if r.podGone(s, r.pod1) || r.kubeCalls.count("exec") == 0 {
			s.fail("the read-and-hold control did not keep the original pod after actually inspecting it")
		}
		s.fail("the old checkout-dependent hold kept %s after finding the tracked README.md edit", r.pod1.UID)
	}
	var quietAt time.Time
	s.await(5*time.Minute, "a replacement pod on the new image", func() (bool, string) {
		if r.fixture == "background" && quietAt.IsZero() {
			if c := r.storedWorker(s); c.ActivityAt.After(writerStoppedAt) && !c.ActivityBackground {
				quietAt = c.ActivityAt
			}
		}
		pods := r.livePods(s, r.issue)
		if len(pods) == 1 && pods[0].UID != r.pod1.UID && pods[0].Phase == string(corev1.PodRunning) &&
			slices.Contains(pods[0].Images, r.images[1]) && r.podGone(s, r.pod1) {
			r.pod2 = pods[0]
			return true, pods[0].UID
		}
		return false, fmt.Sprintf("pods: %+v", pods)
	})
	s.note("Kubernetes removed pod %s and started %s on %s", r.pod1.UID, r.pod2.UID, r.images[1])
	suspendedAt := r.requireKubeReplacement(s, firstOp, r.pod1)
	if r.fixture == "background" {
		if quietAt.IsZero() || quietAt.After(suspendedAt) {
			s.fail("the daemon suspended pod %s at %s with no report after the writer's stop at %s that no background work runs (first such report: %s)",
				r.pod1.UID, suspendedAt, writerStoppedAt, quietAt)
		}
		r.requireReplacedBeforeTheBound(s, round, suspendedAt, deadline)
	}
	if r.fault == "replacement-dirty-old-hold" && r.fixture == "published" {
		if r.kubeCalls.count("exec") == 0 {
			s.fail("the hold control's published fixture replaced without exercising the old inspection")
		}
		return
	}
	r.replacedMark = r.model.last()
	r.model.enqueue(upgradeAction{kind: "verify"})
	r.snapshot(s, "replacement")
	r.noInspection(s)
}

func (r *upgradeRun) storedWorker(s *upgradeStep) supervise.Claim {
	ctx, cancel := context.WithTimeout(r.t.Context(), 10*time.Second)
	defer cancel()
	c, found, err := r.st.ReadClaim(ctx, r.implementer)
	if err != nil || !found {
		s.fail("read the stored claim of %s: found=%t, err=%v", r.issue, found, err)
	}
	return c
}

func (r *upgradeRun) holdActivity(s *upgradeStep, firstOp int, deadline time.Time, name string, active func() bool) {
	marker := "supervise: every worker of this update round has answered; the replacement waits for the turns still running, or for the round's bound"
	if r.fixture == "background" {
		marker = "supervise: every worker of this update round has answered and no turn runs; the replacement waits for the background work its roles report, or for the round's bound"
	}
	round := supervise.PodRound(r.pod1.UID)
	s.await(3*upgradeTick, "two update sweeps while the acknowledged round still has an "+name, func() (bool, string) {
		if r.podGone(s, r.pod1) {
			r.requireReplacedBeforeTheBound(s, round, r.requireKubeReplacement(s, firstOp, r.pod1), deadline)
			s.fail("Kubernetes removed pod %s with its %s still running", r.pod1.UID, name)
		}
		if !active() {
			return false, name + " not yet reported"
		}
		raw, err := os.ReadFile(filepath.Join(r.evidence, "boot-2", "daemon.log"))
		if err != nil {
			s.fail("read the daemon's activity judgments: %v", err)
		}
		n := 0
		for _, line := range loggedMessages(r.t, string(raw[:bytes.LastIndexByte(raw, '\n')+1]), marker) {
			if line["issue"] == r.issue && line["round"] == round && (r.fixture != "background" || line["background"] != nil && line["unreported"] == nil) {
				n++
			}
		}
		return n >= 2, fmt.Sprintf("the daemon recognized the %s on %d sweeps of %s", name, n, round)
	})
	r.snapshot(s, "held-by-"+r.fixture)
}

func (r *upgradeRun) ordinaryDrift(s *upgradeStep) {
	firstOp := r.kubePosition()
	r.model.let()
	r.model.enqueue(upgradeAction{kind: "answer", round: supervise.PodRound(r.pod1.UID)})
	s.await(time.Minute, "the old image's role to reach a quiet moment", func() (bool, string) {
		role := r.listed(r.implementer)
		return role["inTurn"] == false && role["locator"] != nil, upgradeClaimLine(role)
	})
	s.await(4*upgradeTick, "the scheduler to read image-only drift through the old pod's real locator", func() (bool, string) {
		count := r.drifts.count("image-only")
		return count > 0, fmt.Sprintf("%d image-only decisions for %s", count, r.pod1.UID)
	})
	until := time.Now().Add(2 * time.Duration(upgradeRoundGraceMinutes) * time.Minute)
	s.await(2*time.Duration(upgradeRoundGraceMinutes)*time.Minute+upgradeTick, "the observation window over quiet image-only drift", func() (bool, string) {
		if r.podGone(s, r.pod1) {
			r.requireKubeReplacement(s, firstOp, r.pod1)
			s.fail("ordinary image drift replaced healthy pod %s without an authorized request", r.pod1.UID)
		}
		return !time.Now().Before(until), r.pod1.UID
	})
	if other := r.drifts.count("other"); other != 0 {
		s.fail("the ordinary fixture saw %d drift reads with additional reasons", other)
	}
	r.snapshot(s, "ordinary-drift-kept-the-original-pod")
	r.noInspection(s)
}

func (r *upgradeRun) taskKept(s *upgradeStep) {
	issue, err := r.issueRecord()
	if err != nil || issue == nil || issue.Phase != phase.Implementing || issue.Generation != r.generation {
		s.fail("the task's record reads %+v (%v), where %s in implementing at generation %d is wanted", issue, err, r.issue, r.generation)
	}
	listed := r.listed(r.implementer)
	if listed == nil || claimHeldIn(operatorClaimOf(listed), supervise.StateFailed, nil) {
		s.fail("the daemon lists the implementer %v", listed)
	}
	ask, err := r.rootAsk()
	if err != nil || ask == nil || !ask.Open || !ask.WithHuman() {
		s.fail("the person's question %s reads %+v (%v), where it is open on the person's turn", r.ask, ask, err)
	}
}

func (r *upgradeRun) taskTitle() string { return "automatic upgrade proof: " + r.issue }

func (r *upgradeRun) upgradePlan() planmodel.Plan {
	reviewer := []planmodel.Step{{Role: string(claim.RoleReviewer)}}
	a := planmodel.Task{ID: "a", Text: r.taskTitle(), Steps: []planmodel.Step{{Role: string(claim.RoleImplementer)}}}
	b := planmodel.Task{ID: "b", Text: "automatic upgrade proof: the work after " + r.issue, Needs: []string{"a"}, Steps: reviewer}
	return planmodel.Plan{ArtifactID: upgradePlanDocument, Version: 1, Tasks: []planmodel.Task{a, b}}
}

func (r *upgradeRun) startChild(s *upgradeStep) {
	r.seedIssue(s, r.child)
	s.await(5*time.Minute, "the child's running pod and role", func() (bool, string) {
		pods := r.livePods(s, r.child)
		listed := r.listed(r.childRole)
		if len(pods) == 1 && pods[0].Phase == string(corev1.PodRunning) && listed["locator"] != nil &&
			listed["state"] == string(api.ClaimRunning) && listed["inTurn"] == false {
			r.childPod = pods[0]
			return true, r.childPod.UID
		}
		return false, fmt.Sprintf("pods %+v; role %+v", pods, listed)
	})
	if r.childPod.UID == r.pod2.UID {
		s.fail("the child has no pod of its own")
	}
	r.report.Work["child"] = r.makeLocalCommit(s, r.childPod)
	r.dirtyTrackedFile(s, r.childPod)
	s.note("child pod %s holds local commit %s", r.childPod.UID, r.report.Work["child"])
}

func (r *upgradeRun) closeChild(s *upgradeStep) {
	firstOp := r.kubePosition()
	r.assertLocalCommit(s, r.childPod, r.report.Work["child"])
	r.assertDirtyTrackedFile(s, r.childPod)
	r.board.place(r.child, record.DoneStatus, r.issue, true)
	r.publishEvent(s, r.child, "issue.closed", map[string]any{
		"key": r.child, "status": record.DoneStatus, "title": r.child, "parent": r.issue, "rank": "B",
		"labels": liveDispatchLabels(true), "last_seq": 2, "project": r.project,
		"resolved_repo": upgradeRepository.String(), "changed": []string{"status"},
	})
	ctx, cancel := context.WithTimeout(r.t.Context(), 6*time.Minute)
	defer cancel()
	s.await(time.Minute, "the child close to reach the daemon", func() (bool, string) {
		var status string
		err := r.st.Pool().QueryRow(ctx, `select dispatch_status from issues where key = $1`, r.child).Scan(&status)
		if err != nil {
			s.fail("read the child's Dispatch status: %v", err)
		}
		return status == record.DoneStatus, status
	})
	s.await(5*time.Minute, "the closed child pod to disappear", func() (bool, string) {
		r.noInspection(s)
		return r.podGone(s, r.childPod), r.childPod.UID
	})
	pods := r.livePods(s, r.issue)
	if len(pods) != 1 || pods[0].UID != r.pod2.UID {
		s.fail("the close also replaced or deleted the root pod %s: %+v", r.pod2.UID, pods)
	}
	r.requireKubeAct(s, firstOp, r.childPod)
	s.note("closed child %s and removed pod %s without a checkout read or consent", r.child, r.childPod.UID)
}

func (r *upgradeRun) resumedAfterRound(s *upgradeStep) {
	find := func() *upgradeRequest {
		for _, req := range r.model.since(r.replacedMark, "implementer") {
			id, _, output := r.model.output(req.seq)
			if req.opensTurn() && output && strings.HasPrefix(id, "upgrade_verify_") {
				return req
			}
		}
		return nil
	}
	if !testwait.Holds(time.Minute, 2*time.Second, func() bool { return find() != nil }) {
		r.deliver(s, "Automatic upgrade proof: go on with the task.")
	}
	var turn *upgradeRequest
	s.await(4*time.Minute, "the implementer's first turn in the replacement pod", func() (bool, string) {
		turn = find()
		return turn != nil, fmt.Sprintf("pods %+v, implementer %s", r.livePods(s, r.issue), r.claimLine())
	})
	if !turn.carries(r.commit1Call) {
		s.fail("the implementer's turn in the replacement pod (%s) carries none of its earlier turns: it did not resume in its session", turn.file)
	}
	if session, _ := r.listed(r.implementer)["session"].(string); session != r.session {
		s.fail("the daemon lists the implementer's session %q after the round, where it was %q", session, r.session)
	}
	pods := r.livePods(s, r.issue)
	if len(pods) != 1 || pods[0].UID != r.pod2.UID {
		s.fail("the task runs in %+v, where the replacement pod %s alone is wanted", pods, r.pod2.UID)
	}
	r.taskKept(s)
	r.noInspection(s)
	r.snapshot(s, "resumed")
	s.note("the task and open question survived in session %s, now on pod %s", r.session, r.pod2.UID)
}

func (r *upgradeRun) due() bool { return r.fixture == "due" || r.fixture == "due-pushed" }

type upgradeCompared struct {
	What   string `json:"what"`
	Before string `json:"before"`
	After  string `json:"after"`
}

func (r *upgradeRun) heldWork() []string {
	if r.work2 == "" {
		return []string{r.work1}
	}
	return []string{r.work1, r.work2}
}

func (r *upgradeRun) pod1Gone() bool {
	ctx, cancel := context.WithTimeout(r.t.Context(), 10*time.Second)
	defer cancel()
	pod, err := r.kube.CoreV1().Pods(roleProfileNamespace).Get(ctx, r.pod1.Name, metav1.GetOptions{})
	return apierrors.IsNotFound(err) || err == nil && string(pod.UID) != r.pod1.UID
}

func (r *upgradeRun) replaceDue(s *upgradeStep) {
	firstOp := r.kubePosition()
	if listed := r.listed(r.implementer); r.model.holding() == 0 || listed["inTurn"] != true {
		s.fail("the implementer's first task is not in its turn before the update request (%s), so a replacement would cut off no running task",
			upgradeClaimLine(listed))
	}
	r.replacedMark = r.model.last()
	r.model.enqueue(upgradeAction{kind: "verify", held: r.heldWork(), gate: r.pod1Gone})
	round := supervise.PodRound(r.pod1.UID)
	r.requestUpdate(s)
	var deadline time.Time
	s.await(4*upgradeTick, "the update round to open on the stored claim", func() (bool, string) {
		c := r.storedWorker(s)
		if c.UpdateRound == round && c.UpdateOpenedAt != nil {
			deadline = c.UpdateOpenedAt.Add(time.Duration(upgradeRoundGraceMinutes) * time.Minute)
			return true, fmt.Sprintf("round %q opened at %s, deadline %s", round, c.UpdateOpenedAt, deadline)
		}
		return false, fmt.Sprintf("round %q, opened at %v", c.UpdateRound, c.UpdateOpenedAt)
	})
	bound := time.Duration(upgradeRoundGraceMinutes)*time.Minute + 5*time.Minute
	until := time.Now().Add(bound)
	discarded := false
	replaced := func() (bool, string) {
		gone := r.podGone(s, r.pod1)
		if gone && r.fault == "replacement-loses-the-pushed-work" && !discarded {
			r.origin.setBranch(claim.IssueBranch(r.issue), r.origin.head(r.origin.branch))
			discarded = true
			s.note("control replacement-loses-the-pushed-work: origin's %s is set back to %s once pod %s is gone, so the replacement's workspace gets no pushed commit",
				claim.IssueBranch(r.issue), r.origin.branch, r.pod1.UID)
		}
		pods := r.livePods(s, r.issue)
		if gone && len(pods) == 1 && pods[0].UID != r.pod1.UID && pods[0].Phase == string(corev1.PodRunning) &&
			slices.Contains(pods[0].Images, r.images[1]) {
			r.pod2 = pods[0]
			return true, pods[0].UID
		}
		return false, fmt.Sprintf("pods: %+v", pods)
	}
	if r.fault == "replacement-unpushed-old-hold" && r.fixture == "due" {
		r.unpushedHoldKept(s, firstOp, until, replaced)
	}
	s.await(bound, "a replacement pod on the new image", replaced)
	suspendedAt := r.requireKubeReplacement(s, firstOp, r.pod1)
	if suspendedAt.Before(deadline) {
		s.fail("the daemon replaced pod %s at %s, before the round's bound %s, while the task's turn still ran in it and no worker had answered",
			r.pod1.UID, suspendedAt, deadline)
	}
	if r.fault == "replacement-unpushed-old-hold" {
		if r.kubeCalls.count("exec") == 0 {
			s.fail("the hold control's all-pushed case replaced pod %s without the old read", r.pod1.UID)
		}
		s.note("the same build with the old hold read pod %s, whose work is all on origin, and replaced it by %s", r.pod1.UID, r.pod2.UID)
		return
	}
	if r.work2 != "" {
		r.assertAbsentFromOrigin(s, r.work2)
	}
	r.snapshot(s, "replacement")
	r.noInspection(s)
	s.note("Kubernetes accepted the round's act on pod %s at %s, at the bound %s of round %s, while the task's first turn still ran and local commit %q was not on origin; pod %s runs %s",
		r.pod1.UID, suspendedAt.UTC().Format(time.RFC3339), deadline.UTC().Format(time.RFC3339), round, r.work2, r.pod2.UID, r.images[1])
}

func (r *upgradeRun) unpushedHoldKept(s *upgradeStep, first int, until time.Time, replaced func() (bool, string)) {
	const marker = "control replacement-unpushed-old-hold reached its guard"
	s.await(time.Duration(upgradeRoundGraceMinutes)*time.Minute+4*upgradeTick, "the due replacement to read and hold the unpushed commit", func() (bool, string) {
		raw, err := os.ReadFile(filepath.Join(r.evidence, "boot-2", "daemon.log"))
		if err != nil {
			s.fail("read the replacement operation's log: %v", err)
		}
		for _, line := range loggedMessages(r.t, string(raw[:bytes.LastIndexByte(raw, '\n')+1]), marker) {
			if line["pod"] == r.pod1.UID && strings.Contains(fmt.Sprint(line["unpushed"]), r.work2) {
				return true, r.pod1.UID
			}
		}
		return false, r.pod1.UID
	})
	if r.podGone(s, r.pod1) || r.kubeCalls.count("exec") == 0 {
		s.fail("the unpushed-work hold control did not keep the original pod after it read it")
	}
	var read string
	if testwait.Holds(time.Until(until), 2*time.Second, func() bool {
		gone := r.podGone(s, r.pod1)
		var done bool
		done, read = replaced()
		return gone || done || r.evictedBy(first, r.pod1, until)
	}) {
		s.fail("the unpushed-work hold control did not keep pod %s: by %s it was evicted, gone or replaced; the last read: %s",
			r.pod1.UID, until.UTC().Format(time.RFC3339), read)
	}
	s.fail("the old unpushed-work hold kept %s after it found the unpushed local commit %s: by %s, the bound of the due case's replacement, "+
		"Kubernetes accepted no eviction of pod %s by that UID, the pod stood, and no pod with another UID ran on %s; the last read: %s",
		r.pod1.UID, r.work2, until.UTC().Format(time.RFC3339), r.pod1.Name, r.images[1], read)
}

func (r *upgradeRun) resumedOnItsOwn(s *upgradeStep) {
	var turn *upgradeRequest
	s.await(8*time.Minute, "the implementer's first turn in the replacement pod with no prompt", func() (bool, string) {
		for _, req := range r.model.since(r.replacedMark, "implementer") {
			if id, _, _ := r.model.output(req.seq); req.opensTurn() && strings.HasPrefix(id, "upgrade_verify_") {
				turn = req
				return true, req.file
			}
		}
		return false, fmt.Sprintf("pods %+v, implementer %s", r.livePods(s, r.issue), r.claimLine())
	})
	r.model.let()
	if len(r.report.PersonActs) > 0 {
		s.fail("a person acted on the task in the run: %v", r.report.PersonActs)
	}
	if !turn.carries(r.commit1Call) {
		s.fail("the implementer's turn in the replacement pod (%s) carries none of its earlier turns: it did not resume in its session", turn.file)
	}
	session, _ := r.listed(r.implementer)["session"].(string)
	if session != r.session {
		s.fail("the daemon lists the implementer's session %q after the replacement, where it was %q", session, r.session)
	}
	if pods := r.livePods(s, r.issue); len(pods) != 1 || pods[0].UID != r.pod2.UID || r.pod2.UID == r.pod1.UID {
		s.fail("the task runs in %+v, where the replacement pod %s alone is wanted in place of %s", pods, r.pod2.UID, r.pod1.UID)
	}
	var out string
	s.await(5*time.Minute, "the result of the read of the replacement pod's workspace", func() (bool, string) {
		id, text, ok := r.model.output(turn.seq)
		out = text
		return ok, fmt.Sprintf("request #%d, call %q", turn.seq, id)
	})
	r.report.Work["afterReplacement"] = out
	if !outputHolds(out, r.work1) {
		s.fail("the replacement pod's workspace does not hold the pushed commit %s: %q", r.work1, out)
	}
	unpushed := "none was made"
	if r.work2 != "" {
		unpushed = "not in the replacement workspace"
		if outputHolds(out, r.work2) {
			unpushed = "in the replacement workspace"
		}
	}
	r.taskKept(s)
	r.noInspection(s)
	r.snapshot(s, "resumed")
	issue, _ := r.issueRecord()
	r.report.Compared = []upgradeCompared{
		{"pod", r.pod1.UID + " on " + r.images[0], r.pod2.UID + " on " + r.images[1]},
		{"task", fmt.Sprintf("%s in %s at generation %d", r.issue, phase.Implementing, r.generation),
			fmt.Sprintf("%s in %s at generation %d", issue.Key, issue.Phase, issue.Generation)},
		{"session", r.session, session},
		{"first turn after the replacement", "call " + r.commit1Call + " in the first turn", filepath.Base(turn.file) + " carries call " + r.commit1Call},
		{"pushed commit", r.work1 + " on origin's " + claim.IssueBranch(r.issue), r.work1 + " in the replacement workspace"},
		{"unpushed local commit", r.work2, unpushed},
		{"request", r.ask + " open on the person's turn", r.ask + " open on the person's turn"},
	}
	for _, c := range r.report.Compared {
		s.note("%s: before %s; after %s", c.What, c.Before, c.After)
	}
}

func (r *upgradeRun) noController(s *upgradeStep) {
	requests, launches := r.model.since(0, upgradeControllerTurns...), r.launches(r.controller)
	if len(requests) > 0 || launches > 0 {
		files := make([]string, 0, len(requests))
		for _, req := range requests {
			files = append(files, filepath.Base(req.file))
		}
		s.fail("the project's controller, or a turn no worker addressing names, took %d model requests %v, and the controller was launched %d times",
			len(requests), files, launches)
	}
	s.note("the project's controller %s sent no model request and was never launched; the person's acts the run made: %v",
		r.controller, r.report.PersonActs)
	if r.report.Trigger != "" {
		s.note("the update request: %s", r.report.Trigger)
	}
}

func (r *upgradeRun) livePods(s *upgradeStep, issue string) []upgradePod {
	ctx, cancel := context.WithTimeout(r.t.Context(), 10*time.Second)
	defer cancel()
	list, err := r.kube.CoreV1().Pods(roleProfileNamespace).List(ctx,
		metav1.ListOptions{LabelSelector: "legion.dev/issue=" + issue})
	if err != nil {
		s.fail("list the pods of %s: %v", issue, err)
	}
	var pods []upgradePod
	for _, pod := range list.Items {
		if pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		pods = append(pods, upgradePodOf(pod))
	}
	return pods
}

func upgradePodOf(pod corev1.Pod) upgradePod {
	p := upgradePod{Name: pod.Name, UID: string(pod.UID), Phase: string(pod.Status.Phase), Created: pod.CreationTimestamp.UTC(),
		Deleting: pod.DeletionTimestamp != nil}
	for _, owner := range pod.OwnerReferences {
		if owner.Kind == "Sandbox" && owner.Controller != nil && *owner.Controller {
			p.Sandbox = owner.Name
		}
	}
	for _, container := range slices.Concat(pod.Spec.InitContainers, pod.Spec.Containers) {
		if !slices.Contains(p.Images, container.Image) {
			p.Images = append(p.Images, container.Image)
		}
	}
	for _, status := range pod.Status.ContainerStatuses {
		started := ""
		if status.State.Running != nil {
			started = status.State.Running.StartedAt.UTC().Format(time.RFC3339)
		}
		p.Containers = append(p.Containers, fmt.Sprintf("%s %s started %s", status.Name, status.ContainerID, started))
	}
	p.spec = pod.Spec
	return p
}

func (r *upgradeRun) launches(token claim.Token) int {
	var n int
	_ = r.st.Pool().QueryRow(context.Background(), `select count(*) from claim_launches where claim = $1`, string(token)).Scan(&n)
	return n
}

func (r *upgradeRun) rootAsk() (*record.RootAsk, error) {
	var ask *record.RootAsk
	err := store.TransactWith(context.Background(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ask, err = record.NewStore().RootAsk(ctx, tx, r.issue, r.ask)
		return err
	})
	return ask, err
}

func (r *upgradeRun) issueRecord() (*record.Issue, error) {
	var issue *record.Issue
	err := store.TransactWith(context.Background(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = record.NewStore().Issue(ctx, tx, r.issue)
		return err
	})
	return issue, err
}

func (r *upgradeRun) listed(token claim.Token) map[string]any {
	status, body := r.d.request(http.MethodGet, "/legion/v1/operator/claims", nil, true)
	if status != http.StatusOK {
		return nil
	}
	var list struct {
		Claims []map[string]any `json:"claims"`
	}
	if json.Unmarshal(body, &list) != nil {
		return nil
	}
	for _, held := range list.Claims {
		if held["token"] == string(token) {
			return held
		}
	}
	return nil
}

func (r *upgradeRun) claimLine() string { return upgradeClaimLine(r.listed(r.implementer)) }

func upgradeClaimLine(listed map[string]any) string {
	return fmt.Sprintf("state %v, session %v", listed["state"], listed["session"])
}

func (r *upgradeRun) operator(s *upgradeStep, op string, body any) {
	status, answer := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.implementer)+"/"+op, body, true)
	if status != http.StatusOK && status != http.StatusAccepted && status != http.StatusCreated && status != http.StatusNoContent {
		s.fail("the operator's %s of %s answered %d %s", op, r.implementer, status, answer)
	}
}

func (r *upgradeRun) deliver(s *upgradeStep, task string) {
	r.operator(s, "deliver", api.DeliverRequest{Task: task})
	act := fmt.Sprintf("%s: at %s the operator delivered %q", s.name, time.Now().UTC().Format(time.RFC3339), task)
	r.report.PersonActs = append(r.report.PersonActs, act)
	s.note("%s", act)
}

func (r *upgradeRun) snapshot(s *upgradeStep, moment string) {
	issue, _ := r.issueRecord()
	issueFields := map[string]any{}
	if issue != nil {
		issueFields = map[string]any{"phase": issue.Phase, "status": issue.Status, "generation": issue.Generation}
	}
	ask, _ := r.rootAsk()
	recorded := upgradeSnapshot{
		Moment: moment, At: time.Now().UTC(), Claim: r.listed(r.implementer), Pods: r.livePods(s, r.issue),
		Ask: ask, Issue: issueFields,
		Origin: map[string]string{
			r.origin.branch:            r.origin.head(r.origin.branch),
			claim.IssueBranch(r.issue): r.origin.head(claim.IssueBranch(r.issue)),
		},
	}
	r.report.Snapshots = append(r.report.Snapshots, recorded)
}

func (r *upgradeRun) podGone(s *upgradeStep, target upgradePod) bool {
	ctx, cancel := context.WithTimeout(r.t.Context(), 10*time.Second)
	defer cancel()
	pod, err := r.kube.CoreV1().Pods(roleProfileNamespace).Get(ctx, target.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return true
	}
	if err != nil {
		s.fail("read pod %s: %v", target.Name, err)
	}
	return string(pod.UID) != target.UID
}

func (r *upgradeRun) podExec(s *upgradeStep, pod upgradePod, body string, args ...string) string {
	if r.podGone(s, pod) || len(pod.spec.Containers) != 1 {
		s.fail("exec requires the original single-container pod: %s (%s)", pod.Name, pod.UID)
	}
	ctx, cancel := context.WithTimeout(r.t.Context(), 30*time.Second)
	defer cancel()
	kubeArgs := []string{"--kubeconfig", r.kubeconfig, "--context", r.kubeContext,
		"-n", roleProfileNamespace, "exec", pod.Name, "-c", pod.spec.Containers[0].Name, "--",
		"bash", "-euo", "pipefail", "-c", body, "upgrade-driver"}
	var output bytes.Buffer
	cmd := exec.CommandContext(ctx, "kubectl", append(kubeArgs, args...)...)
	cmd.Stdout = &upgradeBoundedLog{w: &output, remaining: 64 << 10}
	var stderr bytes.Buffer
	cmd.Stderr = &upgradeBoundedLog{w: &stderr, remaining: 64 << 10}
	err := cmd.Run()
	if err != nil {
		s.fail("driver exec in pod %s (%s): %v: %.1024s", pod.Name, pod.UID, err, stderr.Bytes())
	}
	return strings.TrimSpace(output.String())
}

func (r *upgradeRun) dirtyTrackedFile(s *upgradeStep, pod upgradePod) {
	r.podExec(s, pod, `printf '%s\n' 'fixture: uncommitted tracked edit' >> README.md`)
	r.assertDirtyTrackedFile(s, pod)
}

func (r *upgradeRun) assertDirtyTrackedFile(s *upgradeStep, pod upgradePod) {
	if got := r.podExec(s, pod, `jj diff --name-only`); got != "README.md" {
		s.fail("pod %s working-copy changes: %q, want only the tracked README.md edit", pod.UID, got)
	}
	if diff := r.podExec(s, pod, `jj diff --git README.md`); !strings.Contains(diff, "+fixture: uncommitted tracked edit") {
		s.fail("pod %s does not contain the tracked fixture edit: %s", pod.UID, diff)
	}
	s.note("fixture client observed the tracked README.md edit in %s", pod.UID)
}

func (r *upgradeRun) makeLocalCommit(s *upgradeStep, pod upgradePod) string {
	return r.makeLocalCommitIn(s, pod, "automatic-upgrade-local-only.txt")
}

func (r *upgradeRun) makeLocalCommitIn(s *upgradeStep, pod upgradePod, file string) string {
	commit := r.podExec(s, pod, `printf '%s\n' 'not on origin' > "$1"
	jj --config user.name=Fixture --config user.email=fixture@example.invalid commit -m 'Local work for the lifecycle proof' >&2
	jj log --no-graph --limit 1 -r @- -T commit_id`, file)
	r.assertLocalCommit(s, pod, commit)
	return commit
}

func (r *upgradeRun) assertLocalCommit(s *upgradeStep, pod upgradePod, commit string) {
	decoded, err := hex.DecodeString(commit)
	if err != nil || len(decoded) != 20 {
		s.fail("pod %s produced invalid commit ID %q", pod.Name, commit)
	}
	if read := r.podExec(s, pod, `jj log --no-graph --limit 1 -r "$1" -T commit_id`, commit); read != commit {
		s.fail("driver exec in %s read commit %q, want %s", pod.Name, read, commit)
	}
	r.assertAbsentFromOrigin(s, commit)
}

func (r *upgradeRun) assertAbsentFromOrigin(s *upgradeStep, commit string) {
	reachable := strings.Fields(r.origin.must("", "--git-dir="+r.origin.bare, "rev-list", "--branches"))
	if len(reachable) == 0 {
		s.fail("origin's branch scan found no reachable commits")
	}
	if slices.Contains(reachable, commit) {
		s.fail("commit %s is already on an origin branch", commit)
	}
}

type upgradeReleaseResult struct {
	ID         int64      `json:"id"`
	DryRun     bool       `json:"dryRun"`
	FinishedAt *time.Time `json:"finishedAt"`
	Result     struct {
		Sandboxes []struct {
			Issue   string `json:"issue"`
			Outcome string `json:"outcome"`
		} `json:"sandboxes"`
		Claims []struct {
			Token string `json:"token"`
			Ended string `json:"ended"`
		} `json:"claims"`
	} `json:"result"`
}

func (r *upgradeRun) prepareRelease(s *upgradeStep) {
	r.report.Work["release"] = r.makeLocalCommit(s, r.pod2)
	r.dirtyTrackedFile(s, r.pod2)
	mark := r.model.last()
	r.model.enqueue(upgradeAction{kind: "verify", holdEnd: true})
	r.deliver(s, "Keep this turn open for the project release proof.")
	s.await(time.Minute, "the implementer to enter the release turn", func() (bool, string) {
		held := r.model.holding()
		role := r.listed(r.implementer)
		return held > mark && role["inTurn"] == true && role["locator"] != nil, fmt.Sprintf("model request %d, role %s", held, upgradeClaimLine(role))
	})
}

func (r *upgradeRun) runRelease(s *upgradeStep, dryRun bool) upgradeReleaseResult {
	ctx, cancel := context.WithTimeout(r.t.Context(), 4*time.Minute)
	defer cancel()
	args := []string{"project", "release", "--config", r.configPath, "--operator-token-file", r.operatorTokenFile,
		"--json", "--bound", "1m", "--wait", "3m"}
	if dryRun {
		args = append(args, "--dry-run")
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, r.cli, args...)
	cmd.Stdout = &upgradeBoundedLog{w: &stdout, remaining: 1 << 20}
	cmd.Stderr = &upgradeBoundedLog{w: &stderr, remaining: 1 << 20}
	err := cmd.Run()
	if writeErr := os.WriteFile(filepath.Join(r.evidence, s.name+".json"), stdout.Bytes(), 0o600); writeErr != nil {
		s.fail("save project release response: %v", writeErr)
	}
	r.noInspection(s)
	if err != nil {
		s.fail("legion project release (dry run %t): %v: %.4096s", dryRun, err, stderr.Bytes())
	}
	var result upgradeReleaseResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil || result.DryRun != dryRun {
		s.fail("decode project release response (dry run %t): %v: %.4096s", dryRun, err, stdout.Bytes())
	}
	if !slices.ContainsFunc(result.Result.Sandboxes, func(sandbox struct {
		Issue   string `json:"issue"`
		Outcome string `json:"outcome"`
	}) bool {
		return sandbox.Issue == r.issue && sandbox.Outcome == "deleted"
	}) {
		s.fail("the release response does not name the pod of %s deleted: %.4096s", r.issue, stdout.Bytes())
	}
	return result
}

func (r *upgradeRun) releaseRecords(s *upgradeStep) int {
	ctx, cancel := context.WithTimeout(r.t.Context(), 10*time.Second)
	defer cancel()
	var count int
	if err := r.st.Pool().QueryRow(ctx, `select count(*) from project_releases where project = $1`, r.ptoken).Scan(&count); err != nil {
		s.fail("read the project release records: %v", err)
	}
	return count
}

func (r *upgradeRun) roleProcesses(s *upgradeStep) string {
	out := r.podExec(s, r.pod2, `ps -eo pid=,comm= | awk '$2 == "legion" || $2 ~ /^omp($|-)/ {print $1, $2}'`)
	if len(strings.Split(out, "\n")) < 2 {
		s.fail("the root pod did not show a launcher and a role process: %q", out)
	}
	return out
}

func (r *upgradeRun) dryRunRelease(s *upgradeStep) {
	r.assertLocalCommit(s, r.pod2, r.report.Work["release"])
	r.assertDirtyTrackedFile(s, r.pod2)
	before := r.listed(r.implementer)
	processes := r.roleProcesses(s)
	stops := r.wire.count("shutdown") + r.wire.count("launcher_stop")
	pushes := r.notifications.count("push-request")
	if recorded := r.releaseRecords(s); recorded != 0 {
		s.fail("the fixture starts with %d release records, want none", recorded)
	}
	if result := r.runRelease(s, true); result.ID != 0 {
		s.fail("dry run returned stored release %d", result.ID)
	}
	till := time.Now().Add(2 * upgradeTick)
	s.await(3*upgradeTick, "the dry-run observation window to end", func() (bool, string) {
		r.noInspection(s)
		if r.wire.count("shutdown")+r.wire.count("launcher_stop") != stops {
			s.fail("dry run stopped a role: the launcher or shim received a stop")
		}
		pods := r.livePods(s, r.issue)
		if len(pods) != 1 || pods[0].UID != r.pod2.UID {
			s.fail("dry run changed the root pod %s: %+v", r.pod2.UID, pods)
		}
		after := r.listed(r.implementer)
		for _, key := range []string{"state", "inTurn", "session", "generation", "locator", "processGone", "suspendedBy"} {
			if !reflect.DeepEqual(before[key], after[key]) {
				s.fail("dry run stopped a role or changed its claim: %s changed from %v to %v", key, before[key], after[key])
			}
		}
		if r.notifications.count("push-request") != pushes || r.releaseRecords(s) != 0 {
			s.fail("dry run sent a push request or stored a release")
		}
		return !time.Now().Before(till), r.pod2.UID
	})
	if after := r.roleProcesses(s); after != processes {
		s.fail("dry run stopped a role: process IDs changed from %q to %q", processes, after)
	}
	s.note("dry run kept pod %s, its role processes and the active claim, and sent and stored nothing", r.pod2.UID)
}

func (r *upgradeRun) releaseProject(s *upgradeStep) {
	defer r.model.let()
	firstOp := r.kubePosition()
	r.assertLocalCommit(s, r.pod2, r.report.Work["release"])
	r.assertDirtyTrackedFile(s, r.pod2)
	stops := r.wire.count("shutdown") + r.wire.count("launcher_stop")
	pushes := r.notifications.count("push-request")
	result := r.runRelease(s, false)
	if result.ID == 0 || result.FinishedAt == nil || r.releaseRecords(s) != 1 {
		s.fail("real project release did not finish and record one release: id %d, finished %v", result.ID, result.FinishedAt)
	}
	if r.notifications.count("push-request") != pushes {
		s.fail("real project release published a push request")
	}
	if r.wire.count("shutdown")+r.wire.count("launcher_stop") <= stops {
		s.fail("real project release sent no stop to the running role")
	}
	for _, claim := range result.Result.Claims {
		if claim.Token == string(r.implementer) && claim.Ended == "project_release" {
			s.await(time.Minute, "the released root pod to disappear", func() (bool, string) {
				return r.podGone(s, r.pod2), r.pod2.UID
			})
			r.requireKubeAct(s, firstOp, r.pod2)
			r.noInspection(s)
			s.note("release %d asked the role nothing, stopped it at the bound and deleted pod %s", result.ID, r.pod2.UID)
			return
		}
	}
	s.fail("release %d did not record a stop of %s: %+v", result.ID, r.implementer, result.Result.Claims)
}

type upgradeBoundedLog struct {
	w         io.Writer
	remaining int
}

func (w *upgradeBoundedLog) Write(p []byte) (int, error) {
	n := min(len(p), w.remaining)
	if n != 0 {
		if _, err := w.w.Write(p[:n]); err != nil {
			return 0, err
		}
		w.remaining -= n
	}
	return len(p), nil
}

type upgradeTraffic struct {
	mu     sync.Mutex
	counts map[string]uint64
}

func (a *upgradeTraffic) add(kind string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.counts == nil {
		a.counts = make(map[string]uint64)
	}
	a.counts[kind]++
}

func (a *upgradeTraffic) count(kind string) uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.counts[kind]
}

func (r *upgradeRun) noInspection(s *upgradeStep) {
	for _, kind := range []string{"workspace-work", "read-unpushed"} {
		if n := r.wire.count(kind); n != 0 {
			s.fail("daemon sent checkout-read frame %s (%d observed)", kind, n)
		}
	}
	if n := r.kubeCalls.count("exec"); n != 0 {
		s.fail("daemon pod exec observed (%d); driver exec uses a separate Kubernetes client", n)
	}
	if r.wire.count("unreadable") != 0 || r.kubeCalls.count("unreadable") != 0 || r.notifications.count("unreadable") != 0 {
		s.fail("the daemon traffic observer could not identify a frame or notice")
	}
	if r.notifications.count("consent") != 0 || r.dispatchCalls.count("ask-create") != 0 {
		s.fail("the daemon sent a workspace notice or created a Dispatch ask")
	}
	wire := r.wire.count("frame")
	kube := r.kubeCalls.count("request")
	if wire == 0 || kube == 0 {
		s.fail("observers did not see the running system (worker frames %d, Kubernetes requests %d)", wire, kube)
	}
	r.report.Coverage[s.name+"-worker-frames"] = wire
	r.report.Coverage[s.name+"-kubernetes-requests"] = kube
}

type upgradeWireListener struct {
	net.Listener
	seen *upgradeTraffic
}

func (l upgradeWireListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &upgradeWireConn{Conn: c, seen: l.seen}, nil
}

type upgradeWireConn struct {
	net.Conn
	seen    *upgradeTraffic
	mu      sync.Mutex
	pending []byte
	chunks  shimwire.Reassembler
}

func (c *upgradeWireConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, err := c.Conn.Write(p)
	for sent := p[:n]; len(sent) != 0; {
		line, rest, complete := bytes.Cut(sent, []byte{'\n'})
		if len(line)+len(c.pending) > 1<<20 {
			c.seen.add("unreadable")
			c.pending = nil
			break
		}
		if !complete {
			c.pending = append(c.pending, line...)
			break
		}
		if len(c.pending) != 0 {
			line = append(c.pending, line...)
		}
		c.observeFrame(line)
		c.pending = c.pending[:0]
		sent = rest
	}
	return n, err
}
func (c *upgradeWireConn) observeFrame(line []byte) {
	typ, err := upgradeFrameType(line)
	if err != nil {
		c.seen.add("unreadable")
		return
	}
	if typ == shimwire.TypeRPCChunk {
		var chunk shimwire.RPCChunk
		if err := json.Unmarshal(line, &chunk); err != nil {
			c.seen.add("unreadable")
			return
		}
		frame, err := c.chunks.Push(chunk)
		if err != nil {
			c.seen.add("unreadable")
			return
		}
		if frame == nil {
			return
		}
		typ, err = upgradeFrameType(frame)
		if err != nil || typ == shimwire.TypeRPCChunk {
			c.seen.add("unreadable")
			return
		}
	} else if err := c.chunks.Interrupt(); err != nil {
		c.seen.add("unreadable")
	}
	c.seen.add("frame")
	switch typ {
	case "workspace-work", "read-unpushed", "shutdown", "launcher_stop":
		c.seen.add(typ)
	}
}

func upgradeFrameType(data []byte) (string, error) {
	var frame struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &frame); err != nil {
		return "", err
	}
	if frame.Type == "" {
		return "", fmt.Errorf("worker stream frame has no type")
	}
	return frame.Type, nil
}

func (r *upgradeRun) listenWorkerStream(network, address string) (net.Listener, error) {
	l, err := upgradeSocketListen(r.streamSocket, r.streamPort)(network, address)
	if err != nil {
		return nil, err
	}
	return upgradeWireListener{Listener: l, seen: &r.wire}, nil
}

type upgradeKubeOperation struct {
	At          time.Time `json:"at"`
	Method      string    `json:"method"`
	Path        string    `json:"path"`
	Action      string    `json:"action"`
	UID         string    `json:"uid,omitempty"`
	RoundPodUID string    `json:"roundPodUid,omitempty"`
	Status      int       `json:"status"`
}

func (r *upgradeRun) kubePosition() int {
	r.kubeMu.Lock()
	defer r.kubeMu.Unlock()
	return len(r.kubeOperations)
}

func (r *upgradeRun) requireKubeAct(s *upgradeStep, first int, pod upgradePod) {
	r.kubeMu.Lock()
	ops := slices.Clone(r.kubeOperations[first:])
	r.kubeMu.Unlock()
	for _, op := range ops {
		if op.Status < 200 || op.Status >= 300 {
			continue
		}
		if strings.HasSuffix(op.Path, "/pods/"+pod.Name) ||
			(pod.Sandbox != "" && strings.HasSuffix(op.Path, "/sandboxes/"+pod.Sandbox)) {
			s.note("Kubernetes accepted %s %s %s (HTTP %d, request UID %q) on target pod %s",
				op.Action, op.Method, op.Path, op.Status, op.UID, pod.UID)
			return
		}
	}
	s.fail("pod %s disappeared without an observed daemon Kubernetes operation targeting pod %s or Sandbox %s: %+v",
		pod.UID, pod.Name, pod.Sandbox, ops)
}

func (r *upgradeRun) requireKubeReplacement(s *upgradeStep, first int, pod upgradePod) time.Time {
	var ops []upgradeKubeOperation
	var act, eviction *upgradeKubeOperation
	testwait.Holds(2*upgradeTick, time.Second, func() bool {
		r.kubeMu.Lock()
		ops = slices.Clone(r.kubeOperations[first:])
		r.kubeMu.Unlock()
		act, eviction = nil, nil
		for i := range ops {
			op := &ops[i]
			if act == nil && op.Status >= 200 && op.Status < 300 && (op.Action == "suspend" || op.Action == "mark") &&
				strings.HasSuffix(op.Path, "/sandboxes/"+pod.Sandbox) && op.RoundPodUID == pod.UID {
				act = op
			} else if act != nil && acceptedEviction(*op, pod) {
				eviction = op
				return true
			}
		}
		return false
	})
	if act == nil {
		s.fail("Kubernetes did not accept a round's suspension or mark of %s (UID %s): %+v", pod.Sandbox, pod.UID, ops)
		return time.Time{}
	}
	if eviction == nil {
		s.fail("no eviction of pod %s (UID %s) followed the round's %s at %s: %+v", pod.Name, pod.UID, act.Action, act.At.Format(time.RFC3339Nano), ops)
		return time.Time{}
	}
	s.note("Kubernetes accepted the round's %s naming pod UID %s at %s, then the eviction of pod %s by that UID at %s (HTTP %d)",
		act.Action, pod.UID, act.At.Format(time.RFC3339Nano), pod.Name, eviction.At.Format(time.RFC3339Nano), eviction.Status)
	return act.At
}

func acceptedEviction(op upgradeKubeOperation, pod upgradePod) bool {
	return op.Status >= 200 && op.Status < 300 && op.Action == "evict" && op.UID == pod.UID &&
		strings.HasSuffix(op.Path, "/pods/"+pod.Name+"/eviction")
}

func (r *upgradeRun) evictedBy(first int, pod upgradePod, until time.Time) bool {
	r.kubeMu.Lock()
	defer r.kubeMu.Unlock()
	return slices.ContainsFunc(r.kubeOperations[first:], func(op upgradeKubeOperation) bool {
		return acceptedEviction(op, pod) && !op.At.After(until)
	})
}

func (r *upgradeRun) requireReplacedBeforeTheBound(s *upgradeStep, round string, suspendedAt, deadline time.Time) {
	early := false
	s.await(2*upgradeTick, "the daemon's record that it replaced the pod of "+round, func() (bool, string) {
		raw, err := os.ReadFile(filepath.Join(r.evidence, "boot-2", "daemon.log"))
		if err != nil {
			s.fail("read the daemon's record of the round: %v", err)
		}
		var ended bool
		ended, early = roundReplacedBeforeItsBound(r.t, string(raw[:bytes.LastIndexByte(raw, '\n')+1]), r.issue, round, suspendedAt, deadline)
		return ended, round
	})
	if !early {
		s.fail("the daemon replaced the pod of %s at the round's bound, not once its roles had finished: Kubernetes accepted its suspension or mark at %s, and the round's deadline is %s",
			round, suspendedAt, deadline)
	}
}

func (r *upgradeRun) roundSuspensionsSince(first int, sandbox string) []string {
	r.kubeMu.Lock()
	defer r.kubeMu.Unlock()
	var displaced []string
	for _, op := range r.kubeOperations[first:] {
		if op.Status >= 200 && op.Status < 300 && (op.Action == "suspend" || op.Action == "mark") &&
			strings.HasSuffix(op.Path, "/sandboxes/"+sandbox) && op.RoundPodUID != "" {
			displaced = append(displaced, op.RoundPodUID)
		}
	}
	return displaced
}

type upgradeKubeAuditKey struct{}

func upgradeEviction(req *http.Request) bool {
	parts := strings.Split(req.URL.Path, "/")
	return req.Method == http.MethodPost && len(parts) >= 4 && parts[len(parts)-1] == "eviction" && parts[len(parts)-3] == "pods"
}

func upgradeLifecycleRequest(req *http.Request, data []byte) (action, uid, roundPod string) {
	parts := strings.Split(req.URL.Path, "/")
	if upgradeEviction(req) {
		var eviction struct {
			DeleteOptions *metav1.DeleteOptions `json:"deleteOptions"`
		}
		if json.Unmarshal(data, &eviction) != nil || (eviction.DeleteOptions != nil && len(eviction.DeleteOptions.DryRun) > 0) || req.URL.Query().Has("dryRun") {
			return "", "", ""
		}
		if eviction.DeleteOptions != nil && eviction.DeleteOptions.Preconditions != nil && eviction.DeleteOptions.Preconditions.UID != nil {
			uid = string(*eviction.DeleteOptions.Preconditions.UID)
		}
		return "evict", uid, ""
	}
	if len(parts) < 3 || (parts[len(parts)-2] != "pods" && parts[len(parts)-2] != "sandboxes") {
		return "", "", ""
	}
	if req.Method == http.MethodDelete {
		var opts metav1.DeleteOptions
		if json.Unmarshal(data, &opts) == nil && opts.Preconditions != nil && opts.Preconditions.UID != nil {
			uid = string(*opts.Preconditions.UID)
		}
		return "delete", uid, ""
	}
	if req.Method != http.MethodPatch && req.Method != http.MethodPut {
		return "", "", ""
	}
	var patch []struct {
		Op, Path, Value string
	}
	if json.Unmarshal(data, &patch) == nil {
		for _, item := range patch {
			if item.Op == "test" && item.Path == "/metadata/uid" {
				uid = item.Value
			}
			if (item.Op == "replace" || item.Op == "add") && item.Path == "/spec/operatingMode" && item.Value == "Suspended" {
				action = "suspend"
			}
		}
		return action, uid, ""
	}
	var merged struct {
		Spec     struct{ OperatingMode string }
		Metadata struct {
			UID         string
			Annotations map[string]string
		}
	}
	if json.Unmarshal(data, &merged) != nil {
		return "", "", ""
	}
	round := merged.Metadata.Annotations["legion.dev/round-displaced-pod"]
	switch {
	case merged.Spec.OperatingMode == "Suspended":
		return "suspend", merged.Metadata.UID, round
	case req.Method == http.MethodPatch && round != "":
		return "mark", merged.Metadata.UID, round
	}
	return "", "", ""
}

func (r *upgradeRun) watchKubernetes(config *rest.Config) string {
	target, err := url.Parse(config.Host)
	if err != nil {
		r.t.Fatal(err)
	}
	transport, err := rest.TransportFor(config)
	if err != nil {
		r.t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = transport
	proxy.ModifyResponse = func(resp *http.Response) error {
		if action, ok := resp.Request.Context().Value(upgradeKubeAuditKey{}).(upgradeKubeOperation); ok {
			action.At, action.Status = time.Now().UTC(), resp.StatusCode
			r.kubeMu.Lock()
			r.kubeOperations = append(r.kubeOperations, action)
			r.kubeMu.Unlock()
		}
		return nil
	}
	address := serveRoleProfileHTTP(r.t, "127.0.0.1", "127.0.0.1", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.kubeCalls.add("request")
		if strings.HasSuffix(req.URL.Path, "/exec") {
			r.kubeCalls.add("exec")
		}
		if req.Method == http.MethodPatch || req.Method == http.MethodPut || req.Method == http.MethodDelete || upgradeEviction(req) {
			if req.Body != nil {
				body, err := io.ReadAll(io.LimitReader(req.Body, (1<<20)+1))
				req.Body = struct {
					io.Reader
					io.Closer
				}{io.MultiReader(bytes.NewReader(body), req.Body), req.Body}
				if err != nil || len(body) > 1<<20 {
					r.kubeCalls.add("unreadable")
				} else if action, uid, roundPod := upgradeLifecycleRequest(req, body); action != "" {
					req = req.WithContext(context.WithValue(req.Context(), upgradeKubeAuditKey{}, upgradeKubeOperation{
						Method: req.Method, Path: req.URL.Path, Action: action, UID: uid, RoundPodUID: roundPod,
					}))
				}
			} else if action, uid, roundPod := upgradeLifecycleRequest(req, nil); action != "" {
				req = req.WithContext(context.WithValue(req.Context(), upgradeKubeAuditKey{}, upgradeKubeOperation{
					Method: req.Method, Path: req.URL.Path, Action: action, UID: uid, RoundPodUID: roundPod,
				}))
			}
		}
		proxy.ServeHTTP(w, req)
	}))
	file := filepath.Join(r.work, "daemon-kubeconfig")
	cfg := clientcmdapi.Config{
		Clusters:       map[string]*clientcmdapi.Cluster{"kind": {Server: address}},
		Contexts:       map[string]*clientcmdapi.Context{r.kubeContext: {Cluster: "kind"}},
		CurrentContext: r.kubeContext,
	}
	if err := clientcmd.WriteToFile(cfg, file); err != nil {
		r.t.Fatal(err)
	}
	r.t.Setenv("LEGION_E2E_UPGRADE_KUBE_AUDIT", file)
	return file
}

func (r *upgradeRun) watchDispatch(front http.Handler) string {
	return serveRoleProfileHTTP(r.t, r.bind, r.host, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/asks") {
			r.dispatchCalls.add("ask-create")
		}
		front.ServeHTTP(w, req)
	}))
}

func (r *upgradeRun) watchListener(address string) string {
	target, err := url.Parse(address)
	if err != nil {
		r.t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	return serveRoleProfileHTTP(r.t, r.bind, r.host, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && (req.URL.Path == "/v1/messages/publish" || req.URL.Path == "/v1/messages/send") {
			r.observeNotice(req)
		}
		proxy.ServeHTTP(w, req)
	}))
}

func (r *upgradeRun) observeNotice(req *http.Request) {
	const bound = 1 << 20
	body, err := io.ReadAll(io.LimitReader(req.Body, bound+1))
	req.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(body), req.Body), req.Body}
	if err != nil || len(body) > bound {
		r.notifications.add("unreadable")
		return
	}
	var envelope struct {
		Payload string `json:"payload"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		r.notifications.add("unreadable")
		return
	}
	for _, marker := range []string{"workspace-kept", "workspace-taken", "workspace-no-reader", "confirm_pod_release", "confirm-pod-release"} {
		if strings.Contains(envelope.Payload, marker) || strings.Contains(envelope.Message, marker) {
			r.notifications.add("consent")
			return
		}
	}
	if strings.Contains(envelope.Payload, `"release:`) {
		r.notifications.add("push-request")
	}
}
