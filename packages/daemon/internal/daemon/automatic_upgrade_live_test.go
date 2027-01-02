//go:build e2e

package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"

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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	upgradeControlEnv   = "LEGION_E2E_UPGRADE_CONTROL"
	upgradePublishedEnv = "LEGION_E2E_UPGRADE_ALL_PUBLISHED"
	upgradeNewImageEnv  = "LEGION_E2E_IMAGE_NEW"
)

var upgradeControls = map[string]string{
	"controller-minute":  "part1-the-controller-agrees-the-upgrade-minute",
	"replace-unsafe":     "the-task-stays-in-its-pod-on-the-first-image",
	"discard-task":       "the-task-resumes-in-its-session-with-its-unpushed-work",
	"discard-work":       "the-task-resumes-in-its-session-with-its-unpushed-work",
	"old-workspace-hold": "the-due-upgrade-evicts-the-original-pod",
	"discard-pushed":     "the-successors-first-turn-keeps-the-task-and-pushed-work",
}

const upgradeStand = 3 * time.Minute

const upgradeTick = 10 * time.Second

const upgradeRouteConfigMap = "automatic-upgrade-route"

var upgradeRepository = ghrepo.MustParse("legion-e2e/automatic-upgrade")

const upgradePlanDocument = "5d0f3c8e-2b7a-4c91-8e46-a13f9b0d7c25"

//nolint:paralleltest // it gives the process back the operator's own environment (fixtureenv.Live).
func TestAnAutomaticUpgradeKeepsAndResumesTheTaskLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newUpgradeRun(t)
	defer r.writeReport()
	r.step("boot-on-the-image-the-run-starts-from", func(s *upgradeStep) { r.boot(s, r.images[0]) })
	r.step("the-task-holds-work-and-an-open-person-request", r.startTask)
	if r.control == "controller-minute" {
		r.step(upgradeControls["controller-minute"], r.awaitControllerMinute)
	}
	r.step("the-daemon-and-worker-image-upgrade-drains-the-pod", r.upgrade)
	switch r.control {
	case "replace-unsafe":
		r.step("control-replaces-the-draining-pod", r.replaceDrainingPod)
	case "discard-task":
		r.step("control-retries-with-a-fresh-session", r.discardSession)
		fallthrough
	default:
		r.step("the-task-resumes-in-its-session-with-its-unpushed-work", r.resume)
	}
	r.step("the-task-stays-in-its-pod-on-the-first-image", r.stands)
	r.step("a-start-in-a-missing-slot-makes-the-upgrade-due", r.makeDue)
	r.step("the-worker-exits-while-its-pod-and-task-stay", r.exitOriginal)
	r.step("the-due-upgrade-evicts-the-original-pod", r.awaitEviction)
	r.step("the-successors-first-turn-keeps-the-task-and-pushed-work", r.successor)
	r.step("no-controller-took-a-turn", r.noController)
	if r.control != "" {
		r.step("control-"+r.control+"-failed-where-it-must", func(s *upgradeStep) {
			s.fail("the control %s ran to the end; it must fail at %s", r.control, upgradeControls[r.control])
		})
	}
}

type upgradeRun struct {
	t            *testing.T
	control      string
	allPublished bool
	evidence     string
	work         string
	host, bind   string
	tools        *roleProfileRun
	dsn          string
	st           *store.Store
	kube         kubernetes.Interface
	kubeconfig   string
	kubeContext  string
	images       [2]string
	sessionDSN   string
	origin       *upgradeOrigin
	github       string
	board        *liveDispatch
	front        *roleProfileDispatch
	model        *upgradeModel
	natsURL      string
	listener     string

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
	native                                *upgradeNative

	work1       string
	pushed      string
	commit1Call string
	session     string
	taskRef     record.StepRef
	turnStart   time.Time
	heldRequest int
	askSeq      int64
	generation  uint64
	pod1        upgradePod
	process1    releasePodProcess
	exitAt      time.Time
	afterExit   int
	eviction    watch.Interface
	report      upgradeReport
}

type upgradeReport struct {
	Control         string               `json:"control"`
	AllPublished    bool                 `json:"allPublished"`
	Project         string               `json:"project"`
	Issue           string               `json:"issue"`
	Implementer     string               `json:"implementer"`
	Ask             string               `json:"ask"`
	Images          [2]string            `json:"images"`
	Origin          string               `json:"origin"`
	Work            map[string]string    `json:"work"`
	Steps           []*upgradeStepResult `json:"steps"`
	Snapshots       []upgradeSnapshot    `json:"snapshots"`
	Controller      string               `json:"controller"`
	OriginalProcess releasePodProcess    `json:"originalProcess"`
	OriginalExited  *time.Time           `json:"originalExited,omitempty"`
	OriginalVolume  string               `json:"originalVolume,omitempty"`
	VolumeOwnerUID  string               `json:"volumeOwnerUID,omitempty"`
	EvictedAt       *time.Time           `json:"evictedAt,omitempty"`
	OriginalGoneAt  *time.Time           `json:"originalGoneAt,omitempty"`
	EvictedUID      string               `json:"evictedUID,omitempty"`
	Successor       *upgradePod          `json:"successor,omitempty"`
	SuccessorTurn   int                  `json:"successorTurn,omitempty"`
	Failure         string               `json:"failure,omitempty"`
	DaemonBoots     []upgradeDaemonBoot  `json:"daemonBoots,omitempty"`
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
	Round  upgradeRound      `json:"round"`
	Ask    *record.RootAsk   `json:"ask"`
	Task   record.NoticeStep `json:"task"`
	Issue  map[string]any    `json:"issue"`
	Origin map[string]string `json:"origin"`
}

type upgradePod struct {
	Name       string    `json:"name"`
	UID        string    `json:"uid"`
	Phase      string    `json:"phase"`
	Created    time.Time `json:"created"`
	Deleting   bool      `json:"deleting"`
	Images     []string  `json:"images"`
	Containers []string  `json:"containers"`
}

type upgradeRound struct {
	Round    string     `json:"round"`
	Reasons  string     `json:"reasons"`
	OpenedAt *time.Time `json:"openedAt"`
}

func newUpgradeRun(t *testing.T) *upgradeRun {
	t.Helper()
	daemonLog := os.Getenv(liveDaemonLogEnv)
	if daemonLog == "" {
		t.Skipf("%s is unset, so this driver runs outside its script; scripts/e2e/automatic-upgrade-kind.sh sets it", liveDaemonLogEnv)
	}
	r := &upgradeRun{t: t, control: os.Getenv(upgradeControlEnv), allPublished: os.Getenv(upgradePublishedEnv) == "1",
		evidence: filepath.Dir(daemonLog), work: t.TempDir(), bind: "0.0.0.0"}
	r.native = upgradeNativeFromEnv(t)
	if _, known := upgradeControls[r.control]; r.control != "" && !known {
		t.Fatalf("%s is %q, which names no control of this proof", upgradeControlEnv, r.control)
	}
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
	if r.native == nil {
		migrateTestStore(t, ctx, r.dsn, r.st)
	}
	r.project = "U" + strings.ToUpper(upgradeHex(t, 4))
	if r.ptoken, err = claim.ProjectToken(r.project); err != nil {
		t.Fatal(err)
	}
	r.issue = r.project + "-1"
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
	r.report = upgradeReport{Control: r.control, AllPublished: r.allPublished, Project: r.project, Issue: r.issue,
		Implementer: string(r.implementer), Ask: r.ask, Images: r.images, Controller: string(r.controller), Work: map[string]string{}}
	fmt.Printf("   project %s, task %s, implementer %s; images %s then %s; services at %s; evidence %s\n",
		r.project, r.issue, r.implementer, r.images[0], r.images[1], r.host, r.evidence)
	if r.control != "" {
		fmt.Printf("   negative control %q: this run must fail at %s\n", r.control, upgradeControls[r.control])
	}

	r.origin = serveUpgradeOrigin(t, r.work, r.evidence, r.bind, r.host, upgradeRepository)
	r.origin.setBranch(claim.IssueBranch(r.issue), r.origin.head(r.origin.branch))
	r.github = r.origin.serveGitHub(r.evidence)
	r.report.Origin = r.origin.base
	r.model = serveUpgradeModel(t, r.bind, r.host, filepath.Join(r.evidence, "requests"), r.issue, upgradeHex(t, 4),
		string(r.implementer), string(r.controller))
	r.board = newLiveDispatch(t, r.project)
	r.front = &roleProfileDispatch{log: evidenceFile(t, filepath.Join(r.evidence, "dispatch-pane-calls.log")), repo: upgradeRepository.String()}
	r.front.url = serveRoleProfileHTTP(t, r.bind, r.host, r.front)
	r.front.use(r.board, r.project)
	r.natsURL = r.tools.startNATS()
	r.tools.natsURL = r.natsURL
	r.tools.startListener()
	r.listener = r.tools.listener

	rc, err := kubeClient(config.Kubernetes{Kubeconfig: r.kubeconfig, Context: r.kubeContext})
	if err != nil {
		t.Fatal(err)
	}
	if r.native != nil {
		r.configureNativeGitHub(rc.Host)
	}
	if err := sandbox.CheckInstalled(ctx, rc, agentSandbox); err != nil {
		t.Fatalf("the cluster check: %v", err)
	}
	if r.kube, err = kubernetes.NewForConfig(rc); err != nil {
		t.Fatal(err)
	}
	r.tools.kube = r.kube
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
	r.model.enqueue(upgradeAction{kind: "commit", holdEnd: true, publishAll: r.allPublished})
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
	defer listener.Close()
	socket, err := listener.File()
	if err != nil {
		r.t.Fatalf("take the socket of port %d: %v", port, err)
	}
	r.t.Cleanup(func() { _ = socket.Close() })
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
		Instructions: r.instructions, Image: image, Kubeconfig: r.kubeconfig, Context: r.kubeContext,
		RouteConfigMap: upgradeRouteConfigMap, GitBaseURL: r.origin.base, GitCAFile: r.origin.caFile,
		UseTokenCommands: r.native != nil,
	})
	r.cfg = loadRoleProfileConfig(t, path)
	if r.native != nil {
		r.bootNative(s, path, dir, image)
		if r.boots == 1 {
			r.seed(s)
		}
		return
	}
	if r.boots == 1 {
		r.seed(s)
	}
	log := slog.New(slog.NewJSONHandler(evidenceFile(t, filepath.Join(dir, "daemon.log")), &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.d = startDaemonLoggingFor(t, t, r.cfg, overrides{
		listen: upgradeSocketListen(r.apiSocket, r.apiPort), streamListen: upgradeSocketListen(r.streamSocket, r.streamPort),
		workflowTokens: roleProfileTokens{&workflowTokenRecorder{}}, githubAPI: r.github, idleTick: upgradeTick, orphanSweep: upgradeTick,
	}, log)
	s.note("boot %d serves at %s on the worker image %s, its file %s and its log %s", r.boots, r.cfg.DaemonURL, image, path, filepath.Join(dir, "daemon.log"))
}

func (r *upgradeRun) seed(s *upgradeStep) {
	t := r.t
	ctx := context.Background()
	artifact := "spec-" + r.issue
	r.board.show(r.issue, workflow.PhaseStatus(phase.Implementing))
	r.board.feed(r.issue, 1)
	r.board.approve(artifact, 1, 1)
	records := record.NewStore()
	engine := workflow.New(records, engineConfig(r.cfg, "", nil), quietLogger(), workflowtest.Core)
	proof := &liveProof{t: t, cfg: r.cfg, board: r.board, st: r.st, records: records, project: r.ptoken}
	head := r.origin.head(r.origin.branch)
	issue := record.Issue{
		Key: r.issue, Repo: upgradeRepository.String(), DefaultBranch: r.origin.branch, GitHubRepo: upgradeRepository.String(),
		Tree: r.issue, Project: r.project, Title: r.taskTitle(), Phase: phase.Implementing, Generation: 1,
		Status: workflow.PhaseStatus(phase.Implementing), DispatchStatus: workflow.PhaseStatus(phase.Implementing), Rank: "A",
		LastDispatchSeq: 1, HandedOver: true,
	}
	approved := 1
	if err := seedTransact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
			return err
		}
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: r.issue, ArtifactID: artifact, LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true}); err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{
			State: record.PullRequestOpen, Issue: r.issue, Repo: upgradeRepository.String(), Number: 1, Branch: claim.IssueBranch(r.issue),
			HeadSHA: head, Base: r.origin.branch, Failing: []string{},
		}); err != nil {
			return err
		}
		if err := proof.admit(ctx, tx, r.issue); err != nil {
			return err
		}
		architect, err := claim.NewToken(r.ptoken, r.issue, claim.RoleArchitect)
		if err != nil {
			return err
		}
		given := r.upgradePlan()
		version := record.PlanVersion{Issue: r.issue, Generation: issue.Generation, Version: given.Version, ArtifactID: given.ArtifactID,
			Source: record.PlanSourceOwner, GivenBy: architect, GivenAt: time.Now()}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, task := range given.Tasks {
			version.Added = append(version.Added, task.ID)
			row := record.PlanTask{Issue: r.issue, Generation: issue.Generation, Task: task.ID, PlanVersion: given.Version, BlockText: task.Text,
				Needs: task.Needs, State: record.TaskWaiting}
			if len(task.Needs) == 0 {
				row.State, row.Place = record.TaskRunning, record.TaskPlace{Kind: record.PlaceStep, Position: 1}
			}
			tasks = append(tasks, row)
			for i, step := range task.Steps {
				steps = append(steps, record.PlanStep{Issue: r.issue, Generation: issue.Generation, Task: task.ID, Position: i + 1, Role: step.Role,
					Type: record.BuiltinDeployment.Roles[step.Role].Type, Agent: claim.RoleAgentName(claim.Role(step.Role))})
			}
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, r.issue, issue.Generation)
		if err != nil {
			return err
		}
		running, ok := stored.TaskOf("a")
		if !ok {
			return fmt.Errorf("the plan of %s at generation %d holds no task a", r.issue, issue.Generation)
		}
		if _, err := records.AssignTaskBranch(ctx, tx, running.ID); err != nil {
			return err
		}
		seeded, err := seedIssueAt(ctx, tx, records, issue, phase.Implementing)
		if err != nil {
			return err
		}
		if _, err := treelifecycle.Open(ctx, tx, r.ptoken, r.issue, treelifecycle.AuthorityWorkflow); err != nil {
			return fmt.Errorf("open the lifecycle of %s: %w", r.issue, err)
		}
		return startRoles(ctx, tx, records, engine, seeded, []claim.Role{claim.RoleImplementer})
	}); err != nil {
		s.fail("seed the task through the daemon's start path: %v", err)
	}
	r.generation = issue.Generation
	s.note("seeded %s in implementing, its implementer %s started; origin's %s is at %s", r.issue, r.implementer, claim.IssueBranch(r.issue), head)
}

func (r *upgradeRun) startTask(s *upgradeStep) {
	read := s.await(20*time.Minute, "the implementer's first turn and its two commits", func() (bool, string) {
		turns := r.model.since(0, "implementer")
		for _, req := range turns {
			if id, out, ok := r.model.output(req.seq); ok && strings.HasPrefix(id, "upgrade_commit_") {
				r.commit1Call = id
				return true, out
			}
		}
		return false, fmt.Sprintf("%d requests of the implementer; the daemon lists it %s", len(turns), r.claimLine())
	})
	r.pushed, r.work1 = workOf(read, 0), workOf(read, 1)
	if r.pushed == "" || r.work1 == "" || r.pushed == r.work1 {
		s.fail("the implementer did not produce two distinct commits: %q", read)
	}
	r.report.Work["pushed"], r.report.Work["1"] = r.pushed, r.work1
	s.note("the implementer committed work %s and %s in its workspace (call %s)", r.pushed, r.work1, r.commit1Call)
	served := operatorClaimOf(r.listed(r.implementer))
	if served.Session == "" || served.LastTurnStart == nil {
		s.fail("the daemon lists no session or turn start for the implementer: %s", r.claimLine())
	}
	// Recovery reads the turn start back from PostgreSQL, which keeps microseconds.
	r.session, r.turnStart = served.Session, served.LastTurnStart.Truncate(time.Microsecond)
	r.taskRef = r.activeTask(s)
	r.publishAsk(s)
	s.await(2*time.Minute, "the daemon's record of the implementer's open question", func() (bool, string) {
		ask, err := r.rootAsk()
		return err == nil && r.keptAsk(ask), fmt.Sprintf("%+v %v", ask, err)
	})
	pods := r.livePods(s)
	if len(pods) != 1 || !slices.Contains(pods[0].Images, r.images[0]) {
		s.fail("the task runs in %d pods, %+v, where one pod on %s is wanted", len(pods), pods, r.images[0])
	}
	r.pod1 = pods[0]
	r.process1 = r.process(s, r.pod1)
	r.report.OriginalProcess = r.process1
	r.workCustody(s)
	r.snapshot(s, "before-the-upgrade")
	s.note("the task runs in pod %s (%s), process %d started %s, session %s, with question %s open",
		r.pod1.Name, r.pod1.UID, r.process1.PID, r.process1.Started, r.session, r.ask)
}

func (r *upgradeRun) publishAsk(s *upgradeStep) {
	author := map[string]any{"kind": "session", "id": r.session, "proven": true}
	seq, event, id := r.board.storeNextOf(r.issue, func(seq int64) map[string]any {
		return map[string]any{
			"issue_key": r.issue, "project": r.project, "seq": seq, "type": "ask.opened", "actor": author,
			"notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
			"payload": map[string]any{"id": r.ask, "kind": record.AskQuestion, "author": author, "state": "open"},
		}
	})
	r.askSeq = seq
	subject := "notifications.dispatch.issue." + r.issue + ".ask.opened"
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
	s.note("published Dispatch's %s at issue revision %d: session %s asked question %s, on the person's turn", subject, seq, r.session, r.ask)
}

func (r *upgradeRun) awaitControllerMinute(s *upgradeStep) {
	s.note("control controller-minute: the upgrade waits for the project's controller to agree its minute")
	s.await(3*time.Minute, "a turn of the project's controller agreeing the upgrade's minute", func() (bool, string) {
		requests, pods := len(r.model.since(0, "controller")), r.controllerPods(s)
		return requests > 0 || pods > 0, fmt.Sprintf("%d requests and %d pods of the controller", requests, pods)
	})
}

func (r *upgradeRun) upgrade(s *upgradeStep) {
	r.heldRequest = r.model.holding()
	if r.heldRequest == 0 {
		s.fail("the implementer's first turn ended before the upgrade, so the upgrade did not meet the role in a turn")
	}
	r.d.stop()
	s.note("the daemon of boot %d stopped; the pod %s keeps running", r.boots, r.pod1.UID)
	r.boot(s, r.images[1])
	r.sameProcess(s)
	pods := r.livePods(s)
	if len(pods) != 1 || pods[0].UID != r.pod1.UID || !slices.Contains(pods[0].Images, r.images[0]) {
		s.fail("after the upgrade the task runs in %+v, where the pod %s on %s is wanted", pods, r.pod1.UID, r.images[0])
	}
	r.noRound(s)
	r.snapshot(s, "after-the-upgrade")
	s.note("the pod %s runs on %s under a daemon configured with %s, and no round is open",
		r.pod1.UID, r.images[0], r.images[1])
}

func (r *upgradeRun) stands(s *upgradeStep) {
	began := time.Now()
	if !testwait.Holds(upgradeStand+upgradeTick, upgradeTick, func() bool {
		pods := r.livePods(s)
		if len(pods) != 1 || pods[0].UID != r.pod1.UID || !slices.Contains(pods[0].Images, r.images[0]) {
			s.fail("the original issue pod is absent or changed: after %s got %+v, want the pod %s on %s",
				time.Since(began).Round(time.Second), pods, r.pod1.UID, r.images[0])
		}
		r.noRound(s)
		listed := r.listed(r.implementer)
		if served := operatorClaimOf(listed); claimHeldIn(served, supervise.StateQueued, nil) || claimHeldIn(served, supervise.StateFailed, nil) {
			s.fail("%s after the upgrade the daemon lists the implementer %s, where it stays in its pod",
				time.Since(began).Round(time.Second), upgradeClaimLine(listed))
		}
		return time.Since(began) >= upgradeStand
	}) {
		s.fail("the stand of %s after the upgrade did not end within %s", upgradeStand, upgradeStand+upgradeTick)
	}
	r.sameProcess(s)
	if session, _ := r.listed(r.implementer)["session"].(string); session != r.session {
		s.fail("the daemon lists the implementer's session %q after the upgrade, where it was %q", session, r.session)
	}
	r.workCustody(s)
	r.taskKept(s)
	r.snapshot(s, "after-the-drain")
	s.note("for %s the task stayed in pod %s on %s, in session %s, and no round opened",
		upgradeStand, r.pod1.UID, r.images[0], r.session)
}

func (r *upgradeRun) activeTask(s *upgradeStep) record.StepRef {
	records := record.NewStore()
	var task record.PlanTask
	var run record.Run
	err := store.TransactWith(r.t.Context(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		plan, err := records.Plan(ctx, tx, r.issue, r.generation)
		if err != nil {
			return err
		}
		var found bool
		if task, found = plan.TaskOf("a"); !found {
			return fmt.Errorf("the plan of %s has no task a", r.issue)
		}
		run, found, err = records.RunOfClaim(ctx, tx, r.issue, r.generation, r.implementer)
		if err == nil && !found {
			return fmt.Errorf("claim %s has no task run", r.implementer)
		}
		return err
	})
	if err != nil {
		s.fail("read the implementer's active task: %v", err)
	}
	if task.State != record.TaskRunning || task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) ||
		task.Branch != claim.IssueBranch(r.issue) || run.Mark != record.RunOpen || run.Role != claim.RoleImplementer ||
		run.Ref.Task() != task.ID || run.Ref.Place() != task.Place.StepPlace(task.Task) || run.Branch != task.Branch ||
		run.Ref.Starts() <= 0 {
		s.fail("claim %s opens run %+v on task %+v, want the active implementer attempt of task a on the issue branch", r.implementer, run, task)
	}
	return run.Ref
}

func (r *upgradeRun) keptAsk(ask *record.RootAsk) bool {
	return ask != nil && ask.Open && ask.ByTree && ask.Kind == record.AskQuestion &&
		ask.WaitingOn == "human" && ask.Seq == r.askSeq && ask.WaitingOnSeq == r.askSeq
}

func (r *upgradeRun) workCustody(s *upgradeStep) {
	branch := claim.IssueBranch(r.issue)
	head := r.origin.head(branch)
	want := r.pushed
	if r.allPublished {
		want = r.work1
	}
	if head != want {
		s.fail("origin's %s is at %s, want the last published commit %s", branch, head, want)
	}
	if _, err := r.origin.try("", "--git-dir="+r.origin.bare, "merge-base", "--is-ancestor", r.pushed, head); err != nil {
		s.fail("origin's %s does not contain the pushed commit %s: %v", branch, r.pushed, err)
	}
	commits, err := r.origin.try("", "--git-dir="+r.origin.bare, "rev-list", "--all")
	if err != nil || commits == "" {
		s.fail("read commits in origin: %v (%s)", err, commits)
	}
	if got := slices.Contains(strings.Fields(commits), r.work1); got != r.allPublished {
		s.fail("origin contains the second commit %s: %t, want %t", r.work1, got, r.allPublished)
	}
	s.note("origin holds pushed work %s and second work %s is published: %t", r.pushed, r.work1, r.allPublished)
}

func (r *upgradeRun) taskKept(s *upgradeStep) {
	issue, err := r.issueRecord()
	if err != nil || issue == nil || issue.Phase != phase.Implementing || issue.Generation != r.generation {
		s.fail("the task's record reads %+v (%v), where %s in implementing at generation %d is wanted", issue, err, r.issue, r.generation)
	}
	if served := operatorClaimOf(r.listed(r.implementer)); served.Session != r.session || claimHeldIn(served, supervise.StateFailed, nil) {
		s.fail("the daemon lists session %q, state %q for %s, want its original session %s", served.Session, served.State, r.implementer, r.session)
	}
	if active := r.activeTask(s); active != r.taskRef {
		s.fail("the task's active implementer attempt is %+v, want the original %+v", active.Notice(), r.taskRef.Notice())
	}
	ask, err := r.rootAsk()
	if err != nil || !r.keptAsk(ask) {
		s.fail("the person's question %s reads %+v (%v), where it is open on the person's turn", r.ask, ask, err)
	}
}

func (r *upgradeRun) taskTitle() string { return "automatic upgrade proof: " + r.issue }

func (r *upgradeRun) upgradePlan() planmodel.Plan {
	a := planmodel.Task{ID: "a", Text: r.taskTitle(), Steps: []planmodel.Step{{Role: string(claim.RoleImplementer)}}}
	b := planmodel.Task{ID: "b", Text: "automatic upgrade proof: the work after " + r.issue, Needs: []string{"a"},
		Steps: []planmodel.Step{{Role: string(claim.RoleReviewer)}}}
	return planmodel.Plan{ArtifactID: upgradePlanDocument, Version: 1, Tasks: []planmodel.Task{a, b}}
}

func (r *upgradeRun) replaceDrainingPod(s *upgradeStep) {
	zero, uid := int64(0), types.UID(r.pod1.UID)
	err := r.kube.CoreV1().Pods(roleProfileNamespace).Delete(r.t.Context(), r.pod1.Name, metav1.DeleteOptions{
		GracePeriodSeconds: &zero, Preconditions: &metav1.Preconditions{UID: &uid},
	})
	if err != nil {
		s.fail("delete the control's pod %s: %v", uid, err)
	}
	s.note("the control deleted the draining pod %s", uid)
}

func (r *upgradeRun) discardSession(s *upgradeStep) {
	if !r.model.let(r.heldRequest, nil) {
		s.fail("the original model request %d was no longer open", r.heldRequest)
	}
	r.awaitTurnEnd(s)
	r.operator(s, "retry", api.RetryRequest{FreshSession: true})
	s.await(3*time.Minute, "the operator's fresh session of the implementer", func() (bool, string) {
		listed := r.listed(r.implementer)
		fresh, _ := listed["session"].(string)
		return fresh != "" && fresh != r.session, upgradeClaimLine(listed)
	})
	s.note("the operator asked for a fresh session, leaving session %s behind", r.session)
}

func (r *upgradeRun) resume(s *upgradeStep) {
	s.await(3*time.Minute, "the new daemon to see the implementer working in its original session", func() (bool, string) {
		listed := r.listed(r.implementer)
		if session, _ := listed["session"].(string); session != "" && session != r.session {
			s.fail("the daemon lists a different session after the upgrade: got %q, want the task's session %q", session, r.session)
		}
		served := operatorClaimOf(listed)
		return served.Session == r.session && claimHeldIn(served, supervise.StateWorking, nil) &&
				served.LastTurnStart != nil && served.LastTurnStart.Truncate(time.Microsecond).Equal(r.turnStart),
			fmt.Sprintf("%s, want turn start %s", upgradeClaimLine(listed), r.turnStart.Format(time.RFC3339Nano))
	})
	mark := r.model.last()
	action := upgradeAction{kind: "verify", held: []string{r.work1, r.pushed}}
	if r.control == "discard-work" {
		action.discardCommit = r.work1
	}
	if !r.model.let(r.heldRequest, &action) {
		s.fail("the original model request %d did not stay open through the upgrade", r.heldRequest)
	}
	verifyCall := fmt.Sprintf("upgrade_verify_%d", r.heldRequest)
	var result *upgradeRequest
	out := s.await(3*time.Minute, "the implementer's read of its workspace after the upgrade", func() (bool, string) {
		for _, req := range r.model.since(mark, "implementer") {
			if output, ok := req.results[verifyCall]; ok {
				result = req
				return true, output
			}
		}
		return false, r.claimLine()
	})
	if !result.carries(r.commit1Call) {
		s.fail("the implementer's request %s carries none of its earlier work in session %s", result.file, r.session)
	}
	r.report.Work["afterUpgrade"] = out
	switch upgradeAncestry(out, r.work1) {
	case r.work1:
	case "absent":
		if r.control == "discard-work" && strings.Contains(out, "UPGRADE-DISCARDED") {
			s.note("the control abandoned the local commit %s", r.work1)
		}
		s.fail("the resumed task's workspace does not hold unpushed work %s: %q", r.work1, out)
	default:
		s.fail("the resumed task's workspace ancestry query gave no result for %s: %q", r.work1, out)
	}
	if upgradeAncestry(out, r.pushed) != r.pushed {
		s.fail("the resumed task's workspace does not hold pushed work %s: %q", r.pushed, out)
	}
	r.awaitTurnEnd(s)
	pods := r.livePods(s)
	if len(pods) != 1 || pods[0].UID != r.pod1.UID {
		s.fail("the resumed task runs in %+v, want the original issue pod %s", pods, r.pod1.UID)
	}
	if session, _ := r.listed(r.implementer)["session"].(string); session != r.session {
		s.fail("the resumed task runs in session %q, want %q", session, r.session)
	}
	r.sameProcess(s)
	r.workCustody(s)
	r.taskKept(s)
	r.snapshot(s, "after-resume")
	s.note("task %s attempt %d continued with %s in session %s, pod %s, and question %s open",
		r.taskRef.Task(), r.taskRef.Starts(), r.implementer, r.session, r.pod1.UID, r.ask)
}

func (r *upgradeRun) process(s *upgradeStep, pod upgradePod) releasePodProcess {
	process, running, err := readPodRoleProcess(r.kubeconfig, r.kubeContext, roleProfileNamespace, pod.Name, claim.RoleImplementer)
	if err != nil || !running {
		s.fail("read the running implementer process of pod %s (%s): present %t, error %v", pod.Name, pod.UID, running, err)
	}
	return process
}

func (r *upgradeRun) sameProcess(s *upgradeStep) {
	pods := r.livePods(s)
	if len(pods) != 1 || pods[0].UID != r.pod1.UID {
		s.fail("the original issue pod is absent or changed: got %+v, want %s", pods, r.pod1.UID)
	}
	if process := r.process(s, pods[0]); process != r.process1 {
		s.fail("the original process changed in pod %s: got %+v, want %+v", r.pod1.UID, process, r.process1)
	}
}

func (r *upgradeRun) makeDue(s *upgradeStep) {
	const slot = claim.Agent("implementer-2")
	token, err := claim.AgentToken(r.ptoken, r.issue, slot)
	if err != nil {
		s.fail("name the additional implementer slot: %v", err)
	}
	row, err := record.NewOutboxRow(r.issue, record.SuperviseRequest{
		Op: "start", Tree: r.issue, Role: claim.RoleImplementer, Claim: token, Generation: r.generation,
	}, time.Now().UTC())
	if err != nil {
		s.fail("make the start of %s: %v", token, err)
	}
	records := record.NewStore()
	if err := store.Transact(r.t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.Enqueue(ctx, tx, row)
	}); err != nil {
		s.fail("queue the start of %s: %v", token, err)
	}
	wantRound := supervise.PodRound(r.pod1.UID)
	s.await(3*time.Minute, "an automatic update round for the missing slot on the original pod", func() (bool, string) {
		round := r.round(s)
		return round.Round == wantRound && strings.Contains(round.Reasons, string(slot)), fmt.Sprintf("%+v", round)
	})
	r.sameProcess(s)
	r.taskKept(s)
	r.snapshot(s, "round-open-between-turns")
	s.note("the daemon opened round %s through a real start of %s: %s", wantRound, token, r.round(s).Reasons)
}

func (r *upgradeRun) exitOriginal(s *upgradeStep) {
	r.sameProcess(s)
	pods := r.kube.CoreV1().Pods(roleProfileNamespace)
	pod, err := pods.Get(r.t.Context(), r.pod1.Name, metav1.GetOptions{})
	if err != nil || string(pod.UID) != r.pod1.UID {
		s.fail("read original pod %s before process exit: %v", r.pod1.UID, err)
	}
	disk := slices.ContainsFunc(pod.Spec.Volumes, func(volume corev1.Volume) bool {
		return volume.Name == "issue" && volume.Ephemeral != nil
	})
	if !disk {
		s.fail("the original pod %s has no ephemeral issue volume", r.pod1.UID)
	}
	pvc, err := r.kube.CoreV1().PersistentVolumeClaims(roleProfileNamespace).Get(r.t.Context(), pod.Name+"-issue", metav1.GetOptions{})
	if err != nil || !slices.ContainsFunc(pvc.OwnerReferences, func(owner metav1.OwnerReference) bool {
		return owner.Kind == "Pod" && owner.Name == pod.Name && owner.UID == pod.UID
	}) {
		s.fail("read the issue claim owned by original pod %s: %v", r.pod1.UID, err)
	}
	r.report.OriginalVolume, r.report.VolumeOwnerUID = pvc.Name, r.pod1.UID
	r.eviction, err = pods.Watch(r.t.Context(), metav1.ListOptions{
		FieldSelector: "metadata.name=" + pod.Name, ResourceVersion: pod.ResourceVersion,
	})
	if err != nil {
		s.fail("watch the original pod for eviction: %v", err)
	}
	r.t.Cleanup(r.eviction.Stop)
	r.workCustody(s)
	r.afterExit = r.model.last()
	action := upgradeAction{kind: "successor", held: []string{r.pushed, r.work1}, holdEnd: true}
	if r.control == "discard-pushed" {
		action.discardCommit = r.pushed
	}
	r.model.enqueue(action)
	pid := strconv.Itoa(r.process1.PID)
	ctx, cancel := context.WithTimeout(r.t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", "--kubeconfig", r.kubeconfig, "--context", r.kubeContext, "-n", roleProfileNamespace,
		"exec", pod.Name, "-c", runtime.IssuePodContainer, "--", "sh", "-ec",
		`test "$(ps -p "$1" -o lstart= | xargs)" = "$2"
kill -KILL "$1"
while ps -p "$1" -o pid= | grep -q '[0-9]'; do sleep 0.1; done`, "exit-role", pid, r.process1.Started)
	if out, err := cmd.CombinedOutput(); err != nil {
		s.fail("end original process %s in pod %s and observe it gone: %v: %s", pid, r.pod1.UID, err, out)
	}
	r.exitAt = time.Now().UTC()
	r.report.OriginalExited = &r.exitAt
	r.taskKept(s)
	still, err := pods.Get(r.t.Context(), pod.Name, metav1.GetOptions{})
	if err != nil || string(still.UID) != r.pod1.UID || still.DeletionTimestamp != nil || upgradeEvictionAccepted(still) {
		s.fail("the original pod %s did not stand without eviction after the process exited: %v", r.pod1.UID, err)
	}
	s.note("the original role process %s started %s exited at %s in pod %s, with its task and open request preserved",
		pid, r.process1.Started, r.exitAt.Format(time.RFC3339Nano), r.pod1.UID)
}

func upgradeEvictionAccepted(pod *corev1.Pod) bool {
	return slices.ContainsFunc(pod.Status.Conditions, func(condition corev1.PodCondition) bool {
		return condition.Type == corev1.DisruptionTarget && condition.Status == corev1.ConditionTrue &&
			condition.Reason == "EvictionByEvictionAPI"
	})
}

func (r *upgradeRun) awaitEviction(s *upgradeStep) {
	defer r.eviction.Stop()
	ctx, cancel := context.WithTimeout(r.t.Context(), 3*time.Minute)
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			if r.control == "old-workspace-hold" {
				r.retainedByOldWorkspaceHold(s)
			}
			s.fail("Kubernetes did not report eviction and removal of original pod %s after the worker exited: %v", r.pod1.UID, ctx.Err())
		case event, ok := <-r.eviction.ResultChan():
			if !ok || event.Type == watch.Error {
				s.fail("Kubernetes stopped the original pod watch: %+v", event)
			}
			pod, ok := event.Object.(*corev1.Pod)
			if !ok || string(pod.UID) != r.pod1.UID {
				continue
			}
			if r.report.EvictedAt == nil && upgradeEvictionAccepted(pod) {
				at := time.Now().UTC()
				r.report.EvictedAt, r.report.EvictedUID = &at, r.pod1.UID
				s.note("Kubernetes recorded an eviction API disruption of the original pod %s", r.pod1.UID)
			}
			if r.report.EvictedAt == nil && (event.Type == watch.Deleted || pod.DeletionTimestamp != nil) {
				s.fail("original pod %s disappeared without an eviction by the Kubernetes eviction API", r.pod1.UID)
			}
			if event.Type == watch.Deleted {
				at := time.Now().UTC()
				r.report.OriginalGoneAt = &at
				r.workCustody(s)
				s.note("the eviction removed the original pod %s while the origin still held %s", r.pod1.UID, r.origin.head(claim.IssueBranch(r.issue)))
				return
			}
		}
	}
}

func (r *upgradeRun) retainedByOldWorkspaceHold(s *upgradeStep) {
	body, err := os.ReadFile(filepath.Join(r.evidence, "boot-"+strconv.Itoa(r.boots), "daemon.log"))
	if err != nil {
		s.fail("read the old workspace hold's daemon log: %v", err)
	}
	holds := loggedMessages(r.t, string(body), "upgrade control: original workspace holds unpublished work")
	caught := slices.ContainsFunc(holds, func(line map[string]any) bool {
		stamp, _ := line["time"].(string)
		at, _ := time.Parse(time.RFC3339Nano, stamp)
		commits, _ := line["commits"].([]any)
		return at.After(r.exitAt) && line["issue"] == r.issue && line["pod"] == r.pod1.UID && slices.Contains(commits, any(r.work1))
	})
	if !caught {
		s.fail("the old workspace reader did not find unpublished commit %s after exit in pod %s", r.work1, r.pod1.UID)
	}
	pods := r.livePods(s)
	if len(pods) != 1 || pods[0].UID != r.pod1.UID || r.round(s).Round != supervise.PodRound(r.pod1.UID) {
		s.fail("the restored hold did not leave the original pod and its due round in place: pods %+v", pods)
	}
	r.taskKept(s)
	s.note("the old workspace reader found unpublished commit %s in pod %s after the original process exited", r.work1, r.pod1.UID)
	s.fail("the restored workspace hold kept the original pod %s", r.pod1.UID)
}

func (r *upgradeRun) successor(s *upgradeStep) {
	var pod upgradePod
	s.await(10*time.Minute, "one successor pod on the new image", func() (bool, string) {
		pods := r.livePods(s)
		if len(pods) == 1 && pods[0].UID != r.pod1.UID && pods[0].Phase == string(corev1.PodRunning) &&
			slices.Contains(pods[0].Images, r.images[1]) {
			pod = pods[0]
			return true, pod.UID
		}
		return false, fmt.Sprintf("%+v", pods)
	})
	r.report.Successor = &pod
	var first *upgradeRequest
	var held int
	out := s.await(3*time.Minute, "the successor's first turn to read its workspace", func() (bool, string) {
		for _, req := range r.model.since(r.afterExit, "implementer") {
			if !req.opensTurn() {
				continue
			}
			first = req
			id, out, ok := r.model.output(req.seq)
			if ok && strings.HasPrefix(id, "upgrade_successor_") {
				held = r.model.holdingResult(id)
				if held == 0 {
					return false, fmt.Sprintf("request %d's workspace result is waiting for its model hold", req.seq)
				}
				return true, out
			}
			return false, fmt.Sprintf("request %d, action %s, %s", req.seq, id, r.claimLine())
		}
		return false, r.claimLine()
	})
	if !first.carries(r.commit1Call) || !first.at.After(r.exitAt) {
		s.fail("the first subsequent turn %d at %s did not resume original session history after exit at %s",
			first.seq, first.at.Format(time.RFC3339Nano), r.exitAt.Format(time.RFC3339Nano))
	}
	if !slices.Contains(strings.Split(out, "\n"), "UPGRADE-POD-UID "+pod.UID) {
		s.fail("the first turn %d did not read the workspace of successor pod %s: %s", first.seq, pod.UID, out)
	}
	s.await(30*time.Second, "the successor's first turn to be recorded on the replacement pod", func() (bool, string) {
		recorded, found, err := r.st.ReadClaim(r.t.Context(), r.implementer)
		inSuccessor := found && recorded.Locator != nil && recorded.Locator.Sandbox != nil &&
			recorded.Locator.Sandbox.PodUID == pod.UID
		started := recorded.LastTurnStart.After(r.turnStart)
		return err == nil && inSuccessor && started && recorded.State == supervise.StateWorking,
			fmt.Sprintf("claim in successor pod %t, state %s, turn start %v, error %v", inSuccessor, recorded.State, recorded.LastTurnStart, err)
	})
	process := r.process(s, pod)
	r.taskKept(s)
	r.report.SuccessorTurn = first.seq
	r.report.Work["afterReplacement"] = out
	if upgradeAncestry(out, r.pushed) != r.pushed {
		if r.control == "discard-pushed" && strings.Contains(out, "UPGRADE-DISCARDED") {
			s.note("the control abandoned pushed commit %s in the successor", r.pushed)
		}
		s.fail("the successor's workspace does not hold pushed work %s: %s", r.pushed, out)
	}
	if r.allPublished && upgradeAncestry(out, r.work1) != r.work1 {
		s.fail("the successor's workspace does not hold the second published commit %s: %s", r.work1, out)
	}
	r.workCustody(s)
	r.snapshot(s, "successor-first-turn")
	if held == 0 || !r.model.let(held, nil) {
		s.fail("the successor's first turn ended before its workspace and task were checked")
	}
	s.note("successor pod %s on %s, process %d started %s, first turn %d, task %s attempt %d, session %s, pushed work %s and question %s open",
		pod.UID, r.images[1], process.PID, process.Started, first.seq, r.taskRef.Task(), r.taskRef.Starts(), r.session, r.pushed, r.ask)
}

func (r *upgradeRun) awaitTurnEnd(s *upgradeStep) {
	s.await(3*time.Minute, "the new daemon to record the implementer's turn end", func() (bool, string) {
		listed := r.listed(r.implementer)
		served := operatorClaimOf(listed)
		return served.Session == r.session && served.LastTurnStart != nil &&
			served.LastTurnStart.Truncate(time.Microsecond).Equal(r.turnStart) &&
			served.LastTurnEnd != nil && served.LastTurnEnd.After(r.turnStart) &&
			(claimHeldIn(served, supervise.StateReady, nil) || claimHeldIn(served, supervise.StateIdle, nil)), upgradeClaimLine(listed)
	})
}

func (r *upgradeRun) noController(s *upgradeStep) {
	requests, pods := r.model.since(0, "controller"), r.controllerPods(s)
	if len(requests) > 0 || pods > 0 {
		s.fail("the project's controller sent %d model requests and has %d pods", len(requests), pods)
	}
	s.note("the project's controller %s sent no model request and has no pod", r.controller)
}

func (r *upgradeRun) noRound(s *upgradeStep) {
	if round := r.round(s); round.Round != "" {
		s.fail("an update round is open over the implementer's claim (%+v), where an image change drains and opens none", round)
	}
}

func (r *upgradeRun) livePods(s *upgradeStep) []upgradePod {
	list, err := r.kube.CoreV1().Pods(roleProfileNamespace).List(context.Background(),
		metav1.ListOptions{LabelSelector: "legion.dev/issue=" + r.issue})
	if err != nil {
		s.fail("list the pods of %s: %v", r.issue, err)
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
	return p
}

func (r *upgradeRun) round(s *upgradeStep) upgradeRound {
	var round upgradeRound
	if err := r.st.Pool().QueryRow(r.t.Context(), `select update_round, update_reasons, update_opened_at from claims where token = $1`,
		string(r.implementer)).Scan(&round.Round, &round.Reasons, &round.OpenedAt); err != nil {
		s.fail("read the update round of claim %s: %v", r.implementer, err)
	}
	return round
}

func (r *upgradeRun) controllerPods(s *upgradeStep) int {
	pods, err := r.kube.CoreV1().Pods(roleProfileNamespace).List(r.t.Context(),
		metav1.ListOptions{LabelSelector: "legion.dev/role=" + string(claim.RoleController)})
	if err != nil {
		s.fail("list the project's controller pods: %v", err)
	}
	return len(pods.Items)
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
	return fmt.Sprintf("state %v, session %v, last turn start %v, last turn end %v",
		listed["state"], listed["session"], listed["lastTurnStart"], listed["lastTurnEnd"])
}

func (r *upgradeRun) operator(s *upgradeStep, op string, body any) {
	status, answer := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.implementer)+"/"+op, body, true)
	if status != http.StatusOK && status != http.StatusAccepted && status != http.StatusCreated && status != http.StatusNoContent {
		s.fail("the operator's %s of %s answered %d %s", op, r.implementer, status, answer)
	}
}

func (r *upgradeRun) snapshot(s *upgradeStep, moment string) upgradeSnapshot {
	issue, _ := r.issueRecord()
	issueFields := map[string]any{}
	if issue != nil {
		issueFields = map[string]any{"phase": issue.Phase, "status": issue.Status, "generation": issue.Generation}
	}
	ask, _ := r.rootAsk()
	recorded := upgradeSnapshot{
		Moment: moment, At: time.Now().UTC(), Claim: r.listed(r.implementer), Pods: r.livePods(s),
		Round: r.round(s), Ask: ask, Issue: issueFields,
		Task: r.activeTask(s).Notice(),
		Origin: map[string]string{
			r.origin.branch:            r.origin.head(r.origin.branch),
			claim.IssueBranch(r.issue): r.origin.head(claim.IssueBranch(r.issue)),
		},
	}
	r.report.Snapshots = append(r.report.Snapshots, recorded)
	return recorded
}
