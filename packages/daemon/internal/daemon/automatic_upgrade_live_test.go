//go:build e2e

// The automatic-upgrade proof runs the whole daemon and real Oh My Pi workers on a throwaway
// kind cluster with Agent Sandbox and gVisor. The driver's model scripts real workspace commands.
// No project controller runs.
//
// Image-only drift keeps the existing pod on its old image. A controlled daemon clock crosses
// the former quiet periods with work first unpushed and then pushed; the pod, session, task and
// person's open question must stay. TestAdmittedPodsStayRunningWithoutIdleRelease owns the full
// lifecycle and historical-recovery matrix; this proof observes the real-cluster upgrade path.
//
// A plan then names implementer-2, a slot the pod lacks. The first update round must keep the
// pod's unpushed work. A later push permits another round to replace the pod on the new image,
// with both commits, the original session and the open question recovered.
//
// LEGION_E2E_UPGRADE_CONTROL selects a fault whose expected failing step is in upgradeControls.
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
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The variables the script hands the driver beyond the ones role-profile-kind.sh hands its own.
const (
	upgradeControlEnv  = "LEGION_E2E_UPGRADE_CONTROL"
	upgradeNewImageEnv = "LEGION_E2E_IMAGE_NEW"
)

// upgradeControls is each negative control of the proof, by name, and the step a run of it must
// fail at. scripts/e2e/automatic-upgrade-kind.sh holds the same table.
var upgradeControls = map[string]string{
	"controller-minute": "part1-the-controller-agrees-the-upgrade-minute",
	"replace-unsafe":    "part1-the-unpushed-task-stays-across-former-quiet-periods",
}

// upgradeTick keeps the run's passes at seconds rather than the production minute.
const upgradeTick = 10 * time.Second

// The first jump crosses the former ten-minute idle default; the second crosses the configured
// backstop after any release that the first could have made.
var upgradeQuietJumps = [...]time.Duration{11 * time.Minute, 3 * time.Minute}

// upgradeClock moves the daemon's time forward without waiting. Its timers also run on the wall
// clock because the real cluster still needs launch waits and retries between jumps.
type upgradeClock struct {
	mu     sync.Mutex
	offset time.Duration
	timers []*upgradeTimer
}

type upgradeTimer struct {
	clock *upgradeClock
	due   time.Time
	f     func()
	wall  *time.Timer
	done  bool
}

func (c *upgradeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.offset)
}

func (c *upgradeClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	return c.At(c.Now().Add(d), f)
}

func (c *upgradeClock) At(at time.Time, f func()) supervise.Cancel {
	c.mu.Lock()
	defer c.mu.Unlock()
	armed := c.timers[:0]
	for _, timer := range c.timers {
		if !timer.done {
			armed = append(armed, timer)
		}
	}
	timer := &upgradeTimer{clock: c, due: at, f: f}
	timer.wall = time.AfterFunc(at.Sub(time.Now().Add(c.offset)), timer.fire)
	c.timers = append(armed, timer)
	return timer
}

func (c *upgradeClock) Sleep(ctx context.Context, d time.Duration) error {
	return supervise.RealClock{}.Sleep(ctx, d)
}

func (c *upgradeClock) advance(by time.Duration) {
	c.mu.Lock()
	c.offset += by
	now := time.Now().Add(c.offset)
	var due []*upgradeTimer
	for _, timer := range c.timers {
		switch {
		case timer.done:
		case timer.due.After(now):
			timer.wall.Reset(timer.due.Sub(now))
		default:
			timer.wall.Stop()
			due = append(due, timer)
		}
	}
	c.mu.Unlock()
	slices.SortFunc(due, func(a, b *upgradeTimer) int { return a.due.Compare(b.due) })
	for _, timer := range due {
		go timer.fire()
	}
}

func (t *upgradeTimer) fire() {
	t.clock.mu.Lock()
	if t.done {
		t.clock.mu.Unlock()
		return
	}
	t.done = true
	t.clock.mu.Unlock()
	t.f()
}

func (t *upgradeTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	if t.done {
		return false
	}
	t.done = true
	t.wall.Stop()
	return true
}

// upgradeRouteConfigMap is the ConfigMap holding the pods' model route.
const upgradeRouteConfigMap = "automatic-upgrade-route"

// upgradeRepository is the repository the run's git server serves and the task is on.
var upgradeRepository = ghrepo.MustParse("legion-e2e/automatic-upgrade")

// TestAnAutomaticUpgradeKeepsAndResumesTheTaskLive is the proof (the file's header).
func TestAnAutomaticUpgradeKeepsAndResumesTheTaskLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment (fixtureenv.Live).
	fixtureenv.Live(t)
	r := newUpgradeRun(t)
	defer r.writeReport()
	r.step("boot-on-the-image-the-run-starts-from", func(s *upgradeStep) { r.boot(s, r.images[0]) })
	r.step("the-task-holds-unpushed-work-and-an-open-person-request", r.startTask)
	if r.control == "controller-minute" {
		r.step(upgradeControls["controller-minute"], r.awaitControllerMinute)
	}
	r.step("part1-the-daemon-and-worker-image-upgrade-drains-the-pod", r.upgrade)
	r.step("part1-the-unpushed-task-stays-across-former-quiet-periods", r.retainedUnpushed)
	r.step("part1-the-role-pushes-without-a-release", r.pushRetainedWork)
	r.step("part1-the-pushed-task-stays-across-former-quiet-periods", r.retainedPushed)
	r.step("part1-the-session-continues-with-its-work-in-the-retained-pod", r.continueTask)
	r.step("part2-the-plan-names-a-slot-the-pod-was-built-without", r.planSlot)
	r.step("part2-the-first-round-keeps-the-pod-with-unpushed-work", r.firstRoundKeeps)
	r.step("part2-the-role-pushes-the-work-in-a-later-turn", r.pushAfterKeep)
	r.step("part2-a-second-round-replaces-the-pod", r.secondRoundReplaces)
	r.step("part2-the-task-resumes-in-its-session-with-its-work", r.resumedAfterRound)
	r.step("no-controller-took-a-turn", r.noController)
	if r.control != "" {
		r.step("control-"+r.control+"-failed-where-it-must", func(s *upgradeStep) {
			s.fail("the control %s ran to the end; it must fail at %s", r.control, upgradeControls[r.control])
		})
	}
}

// ---- the run ------------------------------------------------------------------------------------

// upgradeRun is one run of the proof.
type upgradeRun struct {
	t        *testing.T
	control  string
	evidence string
	work     string
	// host is the driver container's address on the kind network, which every pod reaches the
	// run's services at, and bind the address they listen on.
	host, bind string
	// tools is the role-profile proof's run, used for its secret files, its NATS server, its
	// listener and its writes to the cluster alone.
	tools       *roleProfileRun
	dsn         string
	st          *store.Store
	kube        kubernetes.Interface
	kubeconfig  string
	kubeContext string
	// images is the worker image the run starts from and the one it upgrades to.
	images     [2]string
	sessionDSN string
	origin     *upgradeOrigin
	github     string
	board      *liveDispatch
	front      *roleProfileDispatch
	model      *upgradeModel
	natsURL    string
	listener   string

	project, ptoken, stateDir, issue, ask string
	implementer, controller               claim.Token
	instructions, operatorTokenFile       string
	envoyTokenFile, dispatchTokenFile     string
	apiSocket, streamSocket               *os.File
	apiPort, streamPort                   int
	cfg                                   config.Config
	d                                     *daemon
	boots                                 int
	clock                                 *upgradeClock

	// What the run read, in the order it read it.
	work1, work2 string
	commit1Call  string
	session      string
	generation   uint64
	pod1, pod2   upgradePod
	incarnation  any
	part2Since   time.Time
	keepMark     int
	replacedMark int
	round1       upgradeRound
	report       upgradeReport
}

// upgradeReport is report.json: the run's record of every step, every snapshot and every person's
// act the run made.
type upgradeReport struct {
	Control     string               `json:"control"`
	Project     string               `json:"project"`
	Issue       string               `json:"issue"`
	Implementer string               `json:"implementer"`
	Ask         string               `json:"ask"`
	Images      [2]string            `json:"images"`
	Origin      string               `json:"origin"`
	Work        map[string]string    `json:"work"`
	Rounds      []upgradeRound       `json:"rounds"`
	Steps       []*upgradeStepResult `json:"steps"`
	Snapshots   []upgradeSnapshot    `json:"snapshots"`
	PersonActs  []string             `json:"personActs"`
	Controller  string               `json:"controller"`
	Failure     string               `json:"failure,omitempty"`
}

// upgradeStepResult is one step as the report holds it.
type upgradeStepResult struct {
	Name    string   `json:"name"`
	OK      bool     `json:"ok"`
	Seconds int      `json:"seconds"`
	Notes   []string `json:"notes"`
}

// upgradeSnapshot is the task, its session, its pods, the decline and the round on record, the
// open request and origin's branches at one moment of the run.
type upgradeSnapshot struct {
	Moment  string            `json:"moment"`
	At      time.Time         `json:"at"`
	Claim   map[string]any    `json:"claim"`
	Pods    []upgradePod      `json:"pods"`
	Decline *upgradeDecline   `json:"decline"`
	Round   upgradeRound      `json:"round"`
	Ask     *record.RootAsk   `json:"ask"`
	Issue   map[string]any    `json:"issue"`
	Origin  map[string]string `json:"origin"`
}

// upgradePod is one pod of the task's issue as the cluster shows it.
type upgradePod struct {
	Name       string    `json:"name"`
	UID        string    `json:"uid"`
	Phase      string    `json:"phase"`
	Created    time.Time `json:"created"`
	Deleting   bool      `json:"deleting"`
	Images     []string  `json:"images"`
	Containers []string  `json:"containers"`
	// spec is the pod's spec, which the slot read searches as JSON.
	spec corev1.PodSpec
}

// Update rounds keep the shared idle_release_declines row when a workspace read prevents replacement.
type upgradeDecline struct {
	DeclinedAt time.Time `json:"declinedAt"`
	CheckedAt  time.Time `json:"checkedAt"`
	Role       string    `json:"role"`
	Reason     string    `json:"reason"`
	Head       string    `json:"head"`
	Commits    int       `json:"commits"`
	Changed    bool      `json:"changed"`
	PodUID     string    `json:"podUid"`
}

// work is whether the row names work origin does not hold.
func (d *upgradeDecline) work() bool { return d != nil && (d.Commits > 0 || d.Changed) }

// keeps is whether the row keeps the pod uid over work origin does not hold, checked at or after
// since.
func (d *upgradeDecline) keeps(uid string, since time.Time) bool {
	return d.work() && d.PodUID == uid && !d.CheckedAt.Before(since)
}

// upgradeRound is the implementer's claim's update round as the claims row holds it.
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
	r := &upgradeRun{t: t, control: os.Getenv(upgradeControlEnv), evidence: filepath.Dir(daemonLog), work: t.TempDir(), bind: "0.0.0.0",
		clock: &upgradeClock{}}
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
	if r.st, err = store.Open(ctx, r.dsn); err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(r.st.Close)
	if _, err := r.st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the store: %v", err)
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
	r.dispatchTokenFile = r.tools.secretFile("dispatch-token", "automatic-upgrade-dispatch-"+upgradeHex(t, 8))
	r.instructions = filepath.Join(r.work, "instructions.md")
	writeProofFile(t, r.instructions, "Automatic upgrade proof: these are the deployment's instructions.\n")
	r.report = upgradeReport{Control: r.control, Project: r.project, Issue: r.issue, Implementer: string(r.implementer), Ask: r.ask,
		Images: r.images, Controller: string(r.controller), Work: map[string]string{}}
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
	r.model.enqueue(upgradeAction{kind: "commit", n: 1, holdEnd: true})
	return r
}

// upgradeHex is n random bytes in hex.
func upgradeHex(t *testing.T, n int) string {
	t.Helper()
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw)
}

// holdSocket holds a listening socket on a port of the bind address for the whole run and answers
// a descriptor of it and its port. Each boot of the daemon serves on a descriptor of its own of it
// (upgradeSocketListen), so both boots listen on the one port a pod's launcher dials for its life,
// and no other program can take the port between the two.
func (r *upgradeRun) holdSocket() (*os.File, int) {
	listener, port := heldPort(r.t, r.bind)
	socket, err := listener.File()
	if err != nil {
		r.t.Fatalf("take the socket of port %d: %v", port, err)
	}
	r.t.Cleanup(func() { _ = socket.Close(); _ = listener.Close() })
	return socket, port
}

// upgradeSocketListen is a daemon's listen of the port the run holds socket on: a fresh listener on
// a descriptor of that socket, and a refusal of any other address.
func upgradeSocketListen(socket *os.File, port int) func(network, address string) (net.Listener, error) {
	want := strconv.Itoa(port)
	return func(network, address string) (net.Listener, error) {
		if _, got, err := net.SplitHostPort(address); err != nil || got != want || !strings.HasPrefix(network, "tcp") {
			return nil, &net.AddrError{Err: "the proof holds a socket for port " + want + " alone", Addr: address}
		}
		return net.FileListener(socket)
	}
}

// ---- steps --------------------------------------------------------------------------------------

// upgradeStep is one step of the run.
type upgradeStep struct {
	r       *upgradeRun
	name    string
	started time.Time
	result  *upgradeStepResult
}

// step runs body as the step named name: it prints `== name`, each note, and `ok name` once body
// returns; a failure prints `FAIL name: why` and ends the run (upgradeStep.fail).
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

// fail ends the run at this step.
func (s *upgradeStep) fail(format string, args ...any) {
	why := fmt.Sprintf(format, args...)
	s.result.Seconds = int(time.Since(s.started).Seconds())
	s.r.report.Failure = s.name + ": " + why
	fmt.Printf("FAIL %s: %s\n", s.name, why)
	s.r.t.FailNow()
}

// await reads met every two seconds until it answers true, and fails the step once bound has
// passed, naming what did not happen and the last read. It answers met's last read.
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

// writeReport writes report.json into the evidence.
func (r *upgradeRun) writeReport() {
	body, err := json.MarshalIndent(r.report, "", "  ")
	if err == nil {
		err = os.WriteFile(filepath.Join(r.evidence, "report.json"), body, 0o644)
	}
	if err != nil {
		r.t.Errorf("write the report: %v", err)
	}
}

// boot writes the boot's legion.yaml on image, loads it as `legion start` does, seeds the task at
// the first boot, and starts the daemon on the run's two held sockets.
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
		EnvoyTokenFile: r.envoyTokenFile, OperatorTokenFile: r.operatorTokenFile, DispatchFile: r.dispatchTokenFile,
		Instructions: r.instructions, Image: image, Kubeconfig: r.kubeconfig, Context: r.kubeContext,
		RouteConfigMap: upgradeRouteConfigMap, GitBaseURL: r.origin.base, GitCAFile: r.origin.caFile,
	})
	r.cfg = loadRoleProfileConfig(t, path)
	if r.boots == 1 {
		r.seed(s)
	}
	log := slog.New(slog.NewJSONHandler(evidenceFile(t, filepath.Join(dir, "daemon.log")), &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.d = startDaemonLoggingFor(t, t, r.cfg, overrides{
		listen: upgradeSocketListen(r.apiSocket, r.apiPort), streamListen: upgradeSocketListen(r.streamSocket, r.streamPort),
		workflowTokens: roleProfileTokens{&workflowTokenRecorder{}}, githubAPI: r.github, clock: r.clock,
		idleTick: upgradeTick, orphanSweep: upgradeTick,
	}, log)
	s.note("boot %d serves at %s on the worker image %s, its file %s and its log %s", r.boots, r.cfg.DaemonURL, image, path, filepath.Join(dir, "daemon.log"))
}

// seed records the task as the daemon's start path leaves it, in one transaction whose commit runs
// its hooks (seedTransact): one root of its own tree in implementing, on an open pull request at
// its own branch, its design gate approved (as Dispatch shows it too), holding a slot, its owner's
// plan in force at version 1 (one task, running at its one step, the implementer's, whose agent is
// the role's own name: the plan nameSecondImplementer writes the next version of), and its
// implementer started on that step as a promoted member's phase worker is.
func (r *upgradeRun) seed(s *upgradeStep) {
	t := r.t
	ctx := context.Background()
	artifact := "spec-" + r.issue
	r.board.show(r.issue, workflow.PhaseStatus(phase.Implementing))
	r.board.approve(artifact, 1, 1)
	records := record.NewStore()
	engine := workflow.New(records, engineConfig(r.cfg, "", nil), quietLogger())
	proof := &liveProof{t: t, cfg: r.cfg, board: r.board, st: r.st, records: records, project: r.ptoken}
	head := r.origin.head(r.origin.branch)
	issue := record.Issue{
		Key: r.issue, Repo: upgradeRepository.String(), DefaultBranch: r.origin.branch, GitHubRepo: upgradeRepository.String(),
		Tree: r.issue, Project: r.project, Title: "automatic upgrade proof: " + r.issue, Phase: phase.Implementing, Generation: 1,
		Status: workflow.PhaseStatus(phase.Implementing), DispatchStatus: workflow.PhaseStatus(phase.Implementing), Rank: "A",
		LastDispatchSeq: 1, HandedOver: true,
	}
	approved := 1
	if err := seedTransact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutIssue(ctx, tx, issue); err != nil {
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
		if err := records.PutPlan(ctx, tx,
			record.PlanVersion{Issue: r.issue, Generation: issue.Generation, Version: 1, ArtifactID: "plan-" + r.issue, Source: record.PlanSourceOwner,
				GivenBy: architect, GivenAt: time.Now()},
			[]record.PlanTask{{Issue: r.issue, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: issue.Title,
				State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}},
			[]record.PlanStep{{Issue: r.issue, Generation: issue.Generation, Task: "a", Position: 1, Role: string(claim.RoleImplementer),
				Type: record.BuiltinDeployment.Roles[string(claim.RoleImplementer)].Type, Agent: claim.RoleAgentName(claim.RoleImplementer)}},
		); err != nil {
			return err
		}
		return startRoles(ctx, tx, records, engine, issue, []claim.Role{claim.RoleImplementer})
	}); err != nil {
		s.fail("seed the task through the daemon's start path: %v", err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.ptoken, r.issue, treelifecycle.AuthorityWorkflow); err != nil {
		s.fail("open the lifecycle of %s: %v", r.issue, err)
	}
	r.generation = issue.Generation
	s.note("seeded %s in implementing, its implementer %s started; origin's %s is at %s", r.issue, r.implementer, claim.IssueBranch(r.issue), head)
}

// startTask waits for the implementer's first turn and its commit of work 1, which it does not
// push, opens a person's question on the task as Dispatch publishes one, and records the task
// before the upgrade.
func (r *upgradeRun) startTask(s *upgradeStep) {
	read := s.await(20*time.Minute, "the implementer's first turn and its commit of work 1", func() (bool, string) {
		turns := r.model.since(0, "implementer")
		for _, req := range turns {
			if id, out, ok := r.model.output(req.seq); ok && strings.HasPrefix(id, "upgrade_commit_") {
				r.commit1Call = id
				return true, out
			}
		}
		return false, fmt.Sprintf("%d requests of the implementer; the daemon lists it %s", len(turns), r.claimLine())
	})
	if r.work1 = workOf(read, 1); r.work1 == "" {
		s.fail("the implementer's commit printed no commit of work 1: %q", read)
	}
	r.report.Work["1"] = r.work1
	s.note("the implementer committed work 1, %s, in its workspace and has not pushed it (its call %s)", r.work1, r.commit1Call)
	r.publishAsk(s)
	s.await(2*time.Minute, "the daemon's record of the person's open question", func() (bool, string) {
		ask, err := r.rootAsk()
		return err == nil && ask != nil && ask.Open && ask.WithHuman(), fmt.Sprintf("%+v %v", ask, err)
	})
	pods := r.livePods(s)
	if len(pods) != 1 || !slices.Contains(pods[0].Images, r.images[0]) {
		s.fail("the task runs in %d pods, %+v, where one pod on %s is wanted", len(pods), pods, r.images[0])
	}
	r.pod1 = pods[0]
	if r.session, _ = r.listed(r.implementer)["session"].(string); r.session == "" {
		s.fail("the daemon lists no session of the implementer: %s", r.claimLine())
	}
	if held := r.origin.holds(r.work1); len(held) > 0 {
		s.fail("origin holds work 1 already, on %v: the work is not unpushed", held)
	}
	r.snapshot(s, "before-the-upgrade")
	s.note("the task runs in the pod %s (%s), its implementer in session %s, with work 1 unpushed and the question %s open",
		r.pod1.Name, r.pod1.UID, r.session, r.ask)
}

// publishAsk publishes Dispatch's ask.opened of a person's question on the task, on the stream the
// daemon consumes, as Dispatch's publisher does once the run's board stores it
// (liveDispatch.storeNext): under the board's next event id and the event id dispatch-<id>, which
// the daemon reads it back by.
func (r *upgradeRun) publishAsk(s *upgradeStep) {
	person := map[string]any{"kind": "user", "id": "automatic-upgrade-person"}
	event, id := r.board.storeNext(map[string]any{
		"issue_key": r.issue, "project": r.project, "seq": int64(2), "type": "ask.opened", "actor": person,
		"notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"payload": map[string]any{"id": r.ask, "kind": record.AskQuestion, "author": person},
	})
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
	s.note("published Dispatch's %s: a person's question %s on %s, on the person's turn", subject, r.ask, r.issue)
}

// awaitControllerMinute is the control controller-minute: the upgrade waits for the project's
// controller to agree its minute, which only a controller's turn can do. No controller runs in
// this run, so the wait runs out.
func (r *upgradeRun) awaitControllerMinute(s *upgradeStep) {
	s.note("control controller-minute: the upgrade waits for the project's controller to agree its minute")
	s.await(3*time.Minute, "a turn of the project's controller agreeing the upgrade's minute", func() (bool, string) {
		requests, launches := len(r.model.since(0, "controller")), r.launches(r.controller)
		return requests > 0 || launches > 0, fmt.Sprintf("%d requests of the controller and %d launches of it", requests, launches)
	})
}

// The worker image changes only for future pods; image-only drift must not open an update round.
func (r *upgradeRun) upgrade(s *upgradeStep) {
	if r.model.holding() == 0 {
		s.fail("the implementer's first turn ended before the upgrade")
	}
	r.d.stop()
	s.note("the daemon of boot %d stopped; the pod %s keeps running", r.boots, r.pod1.UID)
	r.boot(s, r.images[1])
	pods := r.livePods(s)
	if len(pods) != 1 || pods[0].UID != r.pod1.UID || !slices.Contains(pods[0].Images, r.images[0]) {
		s.fail("after the upgrade the task runs in %+v, where the pod %s on %s is wanted", pods, r.pod1.UID, r.images[0])
	}
	r.noRound(s)
	r.model.let()
	r.awaitBetweenTurns(s)
	if r.incarnation = r.listed(r.implementer)["generation"]; r.incarnation == nil {
		s.fail("the daemon lists no launch generation of the implementer: %s", r.claimLine())
	}
	r.snapshot(s, "after-the-upgrade")
	s.note("the pod %s runs on %s under a daemon configured with %s, and no round is open; the implementer's first turn ended",
		r.pod1.UID, r.images[0], r.images[1])
}

func (r *upgradeRun) awaitBetweenTurns(s *upgradeStep) {
	s.await(5*time.Minute, "the implementer between turns", func() (bool, string) {
		state := r.listed(r.implementer)["state"]
		return (state == string(supervise.StateReady) || state == string(supervise.StateIdle)) && r.model.holding() == 0, r.claimLine()
	})
}

func (r *upgradeRun) retainedUnpushed(s *upgradeStep) {
	r.quietPeriods(s, func() {
		if held := r.origin.holds(r.work1); len(held) > 0 {
			s.fail("origin holds work 1 on %v before the role pushed it", held)
		}
	})
}

func (r *upgradeRun) retainedPushed(s *upgradeStep) {
	branch := "refs/heads/" + claim.IssueBranch(r.issue)
	r.quietPeriods(s, func() {
		if !slices.Contains(r.origin.holds(r.work1), branch) {
			s.fail("origin's %s no longer reaches work 1: %v", branch, r.origin.holds(r.work1))
		}
	})
}

func (r *upgradeRun) quietPeriods(s *upgradeStep, origin func()) {
	r.awaitBetweenTurns(s)
	for i, by := range upgradeQuietJumps {
		r.clock.advance(by)
		s.note("advanced the daemon clock by %s to %s without a quiet-period sleep", by, r.clock.Now().UTC().Format(time.RFC3339Nano))
		if i == 0 && r.control == "replace-unsafe" && s.name == upgradeControls["replace-unsafe"] {
			zero := int64(0)
			if err := r.kube.CoreV1().Pods(roleProfileNamespace).Delete(context.Background(), r.pod1.Name, metav1.DeleteOptions{GracePeriodSeconds: &zero}); err != nil {
				s.fail("control replace-unsafe could not delete pod %s: %v", r.pod1.Name, err)
			}
			s.note("control replace-unsafe: deleted the pod %s behind the daemon's back while work 1 is unpushed", r.pod1.Name)
		}
		end := time.NewTimer(3 * upgradeTick)
		poll := time.NewTicker(upgradeTick)
		for done := false; !done; {
			r.retained(s)
			origin()
			select {
			case <-end.C:
				done = true
			case <-poll.C:
			}
		}
		poll.Stop()
		r.snapshot(s, "retained-after-"+r.clock.Now().UTC().Format(time.RFC3339Nano))
	}
}

func (r *upgradeRun) retained(s *upgradeStep) {
	pods := r.livePods(s)
	if len(pods) != 1 || pods[0].UID != r.pod1.UID || !slices.Contains(pods[0].Images, r.images[0]) {
		s.fail("the task no longer runs in the retained pod %s on %s: %+v", r.pod1.UID, r.images[0], pods)
	}
	listed := r.listed(r.implementer)
	if listed["session"] != r.session || listed["state"] == string(supervise.StateSuspended) || listed["generation"] != r.incarnation {
		s.fail("quietness changed the implementer's session, process or suspension: %s", r.claimLine())
	}
	var releases, declines int
	err := r.st.Pool().QueryRow(context.Background(), `select
		(select count(*) from issue_releases where issue = $1) +
		(select count(*) from pod_releases where issue = $1),
		(select count(*) from idle_release_declines where issue = $1)`, r.issue).Scan(&releases, &declines)
	if err != nil {
		s.fail("read the release and decline records of %s: %v", r.issue, err)
	}
	if releases != 0 || declines != 0 {
		s.fail("quietness wrote %d release records and %d workspace declines for %s", releases, declines, r.issue)
	}
	r.noRound(s)
	r.taskKept(s)
}

func (r *upgradeRun) pushRetainedWork(s *upgradeStep) {
	mark := r.model.last()
	r.model.enqueue(upgradeAction{kind: "push"})
	r.deliver(s, "Automatic upgrade proof: push the work your retained workspace holds to your issue's branch.")
	var push *upgradeRequest
	s.await(5*time.Minute, "the implementer's push from the retained pod", func() (bool, string) {
		for _, req := range r.model.since(mark, "implementer") {
			if req.opensTurn() && strings.HasPrefix(req.toolUse, "upgrade_push_") {
				push = req
				return true, req.file
			}
		}
		return false, r.claimLine()
	})
	out := r.awaitOutput(s, push.seq, "the push of work 1")
	branch := "refs/heads/" + claim.IssueBranch(r.issue)
	if pushed := upgradePushedLine.FindStringSubmatch(out); pushed == nil || pushed[1] != r.work1 ||
		!slices.Contains(r.origin.holds(r.work1), branch) {
		s.fail("the push did not leave origin's %s at work 1: %q", branch, out)
	}
	if !push.carries(r.commit1Call) {
		s.fail("the push turn %s lost the session's earlier work", push.file)
	}
	r.retained(s)
	s.note("the implementer pushed work 1 from the same pod and session, with no release")
}

func (r *upgradeRun) continueTask(s *upgradeStep) {
	mark := r.model.last()
	// A round's keep can predate the working turn by a microsecond, so mark before opening it.
	r.part2Since = r.clock.Now()
	r.model.enqueue(upgradeAction{kind: "commit", n: 2, held: []string{r.work1}, holdEnd: true})
	r.deliver(s, "Automatic upgrade proof: continue the task in the retained workspace.")
	var turn *upgradeRequest
	s.await(5*time.Minute, "the implementer's next workspace command in the retained pod", func() (bool, string) {
		for _, req := range r.model.since(mark, "implementer") {
			if req.opensTurn() && strings.HasPrefix(req.toolUse, "upgrade_commit_") {
				turn = req
				return true, req.file
			}
		}
		return false, r.claimLine()
	})
	out := r.awaitOutput(s, turn.seq, "the commit of work 2")
	if !turn.carries(r.commit1Call) || !outputHolds(out, r.work1) {
		s.fail("the retained session or workspace lost work 1: request %s, output %q", turn.file, out)
	}
	if r.work2 = workOf(out, 2); r.work2 == "" {
		s.fail("the implementer's commit printed no commit of work 2: %q", out)
	}
	s.await(time.Minute, "the stand-in holding the end of the work-2 turn", func() (bool, string) {
		return r.model.holding() != 0, r.claimLine()
	})
	r.report.Work["2"], r.report.Work["afterRetention"] = r.work2, out
	r.retained(s)
	r.snapshot(s, "part1-after")
	s.note("the retained pod and session hold work 1 and unpushed work 2, %s; the task and question stay", r.work2)
}

// taskKept reads that the task stands in implementing at its generation, its implementer is the
// claim it was and has not failed, and the person's question is still open on the person's turn.
func (r *upgradeRun) taskKept(s *upgradeStep) {
	issue, err := r.issueRecord()
	if err != nil || issue == nil || issue.Phase != phase.Implementing || issue.Generation != r.generation {
		s.fail("the task's record reads %+v (%v), where %s in implementing at generation %d is wanted", issue, err, r.issue, r.generation)
	}
	listed := r.listed(r.implementer)
	if listed == nil || listed["state"] == string(supervise.StateFailed) {
		s.fail("the daemon lists the implementer %v", listed)
	}
	ask, err := r.rootAsk()
	if err != nil || ask == nil || !ask.Open || !ask.WithHuman() {
		s.fail("the person's question %s reads %+v (%v), where it is open on the person's turn", r.ask, ask, err)
	}
}

// planSlot writes the plan in force of the task with a later step whose agent is the second
// implementer, a slot the pod was built without, as a later build's register_plan would store
// it, and waits for the update round the walk opens over the pod for it.
func (r *upgradeRun) planSlot(s *upgradeStep) {
	if r.model.holding() == 0 {
		s.fail("the implementer's turn of work 2 ended before the plan names the slot")
	}
	agent := r.nameSecondImplementer(s)
	// The push answers only a turn that opens once the first round's keep is on record.
	r.model.enqueue(upgradeAction{kind: "push", gate: r.declinedIn(r.pod1.UID, &r.part2Since)})
	read := s.await(5*time.Minute, "the update round the plan's slot opens over the pod", func() (bool, string) {
		round := r.round()
		return round.Round == "pod:"+r.pod1.UID && round.OpenedAt != nil, fmt.Sprintf("%+v", round)
	})
	r.round1 = r.round()
	r.report.Rounds = append(r.report.Rounds, r.round1)
	s.note("the plan names %s, and the daemon opened the round %s: %s", agent, r.round1.Round, read)
}

// nameSecondImplementer writes the plan in force of the task again with one step more, after its
// last: the implementer's role, under the second implementer agent's name, at a version one above
// the one in force. It answers that name.
func (r *upgradeRun) nameSecondImplementer(s *upgradeStep) claim.Agent {
	agent := claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber)
	records := record.NewStore()
	err := seedTransact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Plan(ctx, tx, r.issue, r.generation)
		if err != nil {
			return err
		}
		if stored == nil {
			return fmt.Errorf("the task has no plan at generation %d", r.generation)
		}
		task, err := stored.Task()
		if err != nil {
			return err
		}
		steps := slices.Clone(stored.Steps[task.Task])
		at := slices.IndexFunc(steps, func(step record.PlanStep) bool { return step.Role == string(claim.RoleImplementer) })
		if at < 0 {
			return fmt.Errorf("the plan of %s runs no implementer step: %+v", r.issue, steps)
		}
		added := steps[at]
		added.AgentKey, added.Agent = "", agent
		for _, step := range steps {
			added.Position = max(added.Position, step.Position+1)
		}
		version := stored.Version
		version.Version++
		version.GivenAt = time.Now()
		tasks := slices.Clone(stored.Tasks)
		for i := range tasks {
			tasks[i].PlanVersion = version.Version
		}
		return records.PutPlan(ctx, tx, version, tasks, append(steps, added))
	})
	if err != nil {
		s.fail("write the plan that names %s: %v", agent, err)
	}
	return agent
}

// firstRoundKeeps waits for the first round's read, which finds work 2, keeps the pod and ends the
// round with no replacement, and then lets the implementer's turn end.
func (r *upgradeRun) firstRoundKeeps(s *upgradeStep) {
	read := s.await(8*time.Minute, "the first round's read and its keep of the pod", func() (bool, string) {
		decline, round := r.decline(), r.round()
		kept := decline.keeps(r.pod1.UID, r.part2Since)
		return kept && round.Round == "", fmt.Sprintf("decline %+v, round %+v", decline, round)
	})
	pods := r.livePods(s)
	if len(pods) != 1 || pods[0].UID != r.pod1.UID {
		s.fail("the round that kept the pod %s did not keep it: the task runs in %+v", r.pod1.UID, pods)
	}
	if held := r.origin.holds(r.work2); len(held) > 0 {
		s.fail("origin holds work 2 on %v before the role pushed it", held)
	}
	r.snapshot(s, "the-first-round-keeps-the-pod")
	s.note("the round %s ended with no replacement and the pod %s stays with work 2 unpushed: %s", r.round1.Round, r.pod1.UID, read)
	r.keepMark = r.model.last()
	r.model.let()
	s.note("the implementer's turn of work 2 ends now")
}

// pushAfterKeep waits for the implementer's push of work 2 in a turn that opened after the keep.
func (r *upgradeRun) pushAfterKeep(s *upgradeStep) {
	var push *upgradeRequest
	s.await(8*time.Minute, "the implementer's turn after the keep that pushes work 2", func() (bool, string) {
		for _, req := range r.model.since(r.keepMark, "implementer") {
			if req.opensTurn() && strings.HasPrefix(req.toolUse, "upgrade_push_") {
				push = req
				return true, req.file
			}
		}
		return false, fmt.Sprintf("implementer %s", r.claimLine())
	})
	out := r.awaitOutput(s, push.seq, "the push of work 2")
	branch := "refs/heads/" + claim.IssueBranch(r.issue)
	if pushed := upgradePushedLine.FindStringSubmatch(out); pushed == nil || pushed[1] != r.work2 || !slices.Contains(r.origin.holds(r.work2), branch) {
		s.fail("the push did not leave origin's %s at work 2: %q; origin holds it on %v", branch, out, r.origin.holds(r.work2))
	}
	s.note("the implementer pushed work 2 to origin's %s at request #%d, a turn that opened after the keep", branch, push.seq)
}

// secondRoundReplaces waits for the round the slot opens again once the keep has ended, and for
// its replacement of the pod by one built with the slot.
func (r *upgradeRun) secondRoundReplaces(s *upgradeStep) {
	var second upgradeRound
	var replacement upgradePod
	s.await(15*time.Minute, "a second round over the pod and its replacement", func() (bool, string) {
		round := r.round()
		if round.Round == "pod:"+r.pod1.UID && round.OpenedAt != nil && round.OpenedAt.After(*r.round1.OpenedAt) && second.OpenedAt == nil {
			second = round
		}
		pods := r.livePods(s)
		gone := !slices.ContainsFunc(pods, func(p upgradePod) bool { return p.UID == r.pod1.UID })
		for _, p := range pods {
			if p.UID != r.pod1.UID {
				replacement = p
			}
		}
		return second.OpenedAt != nil && gone && replacement.UID != "", fmt.Sprintf("round %+v, pods %+v", round, pods)
	})
	r.replacedMark = r.model.last()
	r.pod2 = replacement
	r.report.Rounds = append(r.report.Rounds, second)
	agent := claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber)
	spec, _ := json.Marshal(r.pod2.spec)
	if !strings.Contains(string(spec), string(agent)) {
		s.fail("the pod %s that replaced %s is built without the slot %s", r.pod2.UID, r.pod1.UID, agent)
	}
	if !slices.Contains(r.pod2.Images, r.images[1]) || slices.Contains(r.pod2.Images, r.images[0]) {
		s.fail("the replacement pod %s uses %v, want the upgraded image %s alone", r.pod2.UID, r.pod2.Images, r.images[1])
	}
	r.snapshot(s, "the-second-round-replaces-the-pod")
	s.note("the second round, opened %s, replaced the pod %s by %s, which is built with the slot %s",
		second.OpenedAt.UTC().Format(time.RFC3339), r.pod1.UID, r.pod2.UID, agent)
	r.model.enqueue(upgradeAction{kind: "verify", held: []string{r.work1, r.work2}})
}

// resumedAfterRound waits for the implementer's first turn in the replacement pod, reads that it
// is of the session it had and that the pod's workspace holds both works. A turn the daemon's own
// resume does not open within eight minutes is opened by a task the operator delivers, which the
// report records as a person's act letting the task continue.
func (r *upgradeRun) resumedAfterRound(s *upgradeStep) {
	find := func() *upgradeRequest {
		for _, req := range r.model.since(r.replacedMark, "implementer") {
			if req.opensTurn() && strings.HasPrefix(req.toolUse, "upgrade_verify_") {
				return req
			}
		}
		return nil
	}
	if !testwait.Holds(8*time.Minute, 2*time.Second, func() bool { return find() != nil }) {
		r.deliver(s, "Automatic upgrade proof: go on with the task.")
	}
	var turn *upgradeRequest
	s.await(8*time.Minute, "the implementer's first turn in the replacement pod", func() (bool, string) {
		turn = find()
		return turn != nil, fmt.Sprintf("pods %+v, implementer %s", r.livePods(s), r.claimLine())
	})
	if !turn.carries(r.commit1Call) {
		s.fail("the implementer's turn in the replacement pod (%s) carries none of its earlier turns: it did not resume in its session", turn.file)
	}
	if session, _ := r.listed(r.implementer)["session"].(string); session != r.session {
		s.fail("the daemon lists the implementer's session %q after the round, where it was %q", session, r.session)
	}
	out := r.awaitOutput(s, turn.seq, "the read of the replacement pod's workspace")
	r.report.Work["afterRound"] = out
	if !outputHolds(out, r.work1) || !outputHolds(out, r.work2) {
		s.fail("the replacement pod's workspace does not hold both works: %q", out)
	}
	pods := r.livePods(s)
	if len(pods) != 1 || pods[0].UID != r.pod2.UID {
		s.fail("the task runs in %+v, where the replacement pod %s alone is wanted", pods, r.pod2.UID)
	}
	r.taskKept(s)
	r.snapshot(s, "part2-after")
	s.note("the implementer resumed in its session %s in the pod %s, whose workspace holds work 1 and work 2; the task and the open question are kept",
		r.session, r.pod2.UID)
}

// noController reads that the project's controller took no turn and was never launched.
func (r *upgradeRun) noController(s *upgradeStep) {
	requests, launches := r.model.since(0, "controller"), r.launches(r.controller)
	if len(requests) > 0 || launches > 0 {
		s.fail("the project's controller took %d model requests and was launched %d times", len(requests), launches)
	}
	s.note("the project's controller %s sent no model request and was never launched; the person's acts the run made: %v",
		r.controller, r.report.PersonActs)
}

// ---- reads and acts -----------------------------------------------------------------------------

// noRound fails the step where an update round is open over the implementer's claim: part 1's
// image change drains, and nothing of part 1 may open one.
func (r *upgradeRun) noRound(s *upgradeStep) {
	if round := r.round(); round.Round != "" {
		s.fail("an update round is open over the implementer's claim (%+v), where an image change drains and opens none", round)
	}
}

// keptMoment can date a round's keep just before its working turn began.
func (r *upgradeRun) declinedIn(uid string, since *time.Time) func() bool {
	return func() bool {
		return r.decline().keeps(uid, *since)
	}
}

// awaitOutput waits for the result of the act the request numbered seq was answered with.
func (r *upgradeRun) awaitOutput(s *upgradeStep, seq int, what string) string {
	var out string
	s.await(5*time.Minute, "the result of "+what, func() (bool, string) {
		id, text, ok := r.model.output(seq)
		out = text
		return ok, fmt.Sprintf("request #%d, call %q", seq, id)
	})
	return out
}

// livePods is every pod of the task's issue the cluster holds that is not ending.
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

// upgradePodOf is pod as the report holds it.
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
	p.spec = pod.Spec
	return p
}

// decline is the issue's row of idle_release_declines, nil where none is on record.
func (r *upgradeRun) decline() *upgradeDecline {
	var d upgradeDecline
	err := r.st.Pool().QueryRow(context.Background(), `select declined_at, checked_at, role, reason, head, commits, changed, pod_uid
		from idle_release_declines where issue = $1`, r.issue).Scan(&d.DeclinedAt, &d.CheckedAt, &d.Role, &d.Reason, &d.Head, &d.Commits, &d.Changed, &d.PodUID)
	if err != nil {
		return nil
	}
	return &d
}

// round is the implementer's claim's update round on record.
func (r *upgradeRun) round() upgradeRound {
	var round upgradeRound
	_ = r.st.Pool().QueryRow(context.Background(), `select update_round, update_reasons, update_opened_at from claims where token = $1`,
		string(r.implementer)).Scan(&round.Round, &round.Reasons, &round.OpenedAt)
	return round
}

// launches is how many launches of token the store records.
func (r *upgradeRun) launches(token claim.Token) int {
	var n int
	_ = r.st.Pool().QueryRow(context.Background(), `select count(*) from claim_launches where claim = $1`, string(token)).Scan(&n)
	return n
}

// rootAsk is the daemon's record of the person's question on the task.
func (r *upgradeRun) rootAsk() (*record.RootAsk, error) {
	var ask *record.RootAsk
	err := store.TransactWith(context.Background(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ask, err = record.NewStore().RootAsk(ctx, tx, r.issue, r.ask)
		return err
	})
	return ask, err
}

// issueRecord is the daemon's record of the task.
func (r *upgradeRun) issueRecord() (*record.Issue, error) {
	var issue *record.Issue
	err := store.TransactWith(context.Background(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = record.NewStore().Issue(ctx, tx, r.issue)
		return err
	})
	return issue, err
}

// listed is token as the operator's claim listing shows it now, nil where it shows none or the
// daemon does not answer.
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

// claimLine is the implementer as the operator's listing shows it, in one line.
func (r *upgradeRun) claimLine() string { return upgradeClaimLine(r.listed(r.implementer)) }

// upgradeClaimLine is a claim as one read of the operator's listing shows it, in one line.
func upgradeClaimLine(listed map[string]any) string {
	return fmt.Sprintf("state %v, session %v", listed["state"], listed["session"])
}

// operator posts op on the implementer's claim through the operator's API.
func (r *upgradeRun) operator(s *upgradeStep, op string, body any) {
	status, answer := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.implementer)+"/"+op, body, true)
	if status != http.StatusOK && status != http.StatusAccepted && status != http.StatusCreated && status != http.StatusNoContent {
		s.fail("the operator's %s of %s answered %d %s", op, r.implementer, status, answer)
	}
}

// deliver gives the implementer task through the operator's API, a person's act the report records.
func (r *upgradeRun) deliver(s *upgradeStep, task string) {
	r.operator(s, "deliver", api.DeliverRequest{Task: task})
	act := fmt.Sprintf("%s: at %s the operator delivered %q", s.name, time.Now().UTC().Format(time.RFC3339), task)
	r.report.PersonActs = append(r.report.PersonActs, act)
	s.note("%s", act)
}

// snapshot records the task, its session, its pods, the decline and the round on record, the open
// question and origin's branches at the moment named moment, and answers what it recorded.
func (r *upgradeRun) snapshot(s *upgradeStep, moment string) upgradeSnapshot {
	issue, _ := r.issueRecord()
	issueFields := map[string]any{}
	if issue != nil {
		issueFields = map[string]any{"phase": issue.Phase, "status": issue.Status, "generation": issue.Generation}
	}
	ask, _ := r.rootAsk()
	recorded := upgradeSnapshot{
		Moment: moment, At: time.Now().UTC(), Claim: r.listed(r.implementer), Pods: r.livePods(s), Decline: r.decline(),
		Round: r.round(), Ask: ask, Issue: issueFields,
		Origin: map[string]string{
			r.origin.branch:            r.origin.head(r.origin.branch),
			claim.IssueBranch(r.issue): r.origin.head(claim.IssueBranch(r.issue)),
		},
	}
	r.report.Snapshots = append(r.report.Snapshots, recorded)
	return recorded
}
