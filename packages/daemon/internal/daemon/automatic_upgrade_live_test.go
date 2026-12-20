//go:build e2e

// The automatic-upgrade live proof, run by scripts/e2e/automatic-upgrade-kind.sh on a throwaway
// kind cluster: the whole daemon,
// booted as `legion start` boots it, on its Agent Sandbox runtime, with one task of a scratch
// project in a pod under gVisor, on the worker image the run starts from. The task's implementer,
// on Oh My Pi, scripted by the run's model stand-in (automatic_upgrade_world_live_test.go), commits
// work in its workspace that it does not push, and a person's question on the task stays open in
// the daemon's record of it. The project's controller is the operator's, and no controller runs
// at any point of the run, so nothing of it can agree a minute or forward an approval.
//
// Part 1 is the ordinary automatic upgrade: the daemon stops and boots again on a configuration
// whose worker image is another (the script builds it from the first and loads it into the kind
// node), as a deployment's upgrade moves both. An image change drains (runtime.driftDeclarations),
// so no update round opens: the pod keeps working on the old image until its idle release. That
// release reads the workspace, finds the unpushed work and is refused (the decline, which keeps
// the pod); the role, told so, pushes in the turn that message opens; the next release reads a
// clean workspace and takes the pod; the released worker's backstop brings the implementer back,
// in a pod built from the new image, in its own session, and its workspace holds the work.
//
// Part 2 is the rounds the daemon opens itself. The implementer commits new work it does not
// push. The owner's plan holds two tasks from the seed on: task a, whose implementer runs, and
// task b, which needs a and so is the one task that merges, waiting with a step of the reviewer.
// The driver then gives version 2 of that plan through register_plan's own checks and fact
// (plan.Refusals, plan.UnattestedSince against version 1, intake.PlanGiven): a as it was, waiting
// b changed to a step of the implementer's role under a key of its own, whose agent the workflow
// names `implementer-2` (record.NameAgents), and a new task c, which needs a and b and reviews
// both. The pod was built without that slot: the daemon's runtime reads it as drift of the kind a
// start waits on (runtime.DriftRoles), which drains, and the walk opens an update round over the
// pod at once (planSlotsDrift), while b and c still wait for a. From that version on, every act is the
// daemon's own. The first round's read finds the unpushed work and keeps the pod (roundKeeps,
// keepPodForRound): the round ends with no replacement. The role pushes in a later turn, which the
// stand-in holds open after the push; the slot still lacking opens a second round, whose clean
// read lets it replace the pod at its bound, in the middle of that turn. The daemon takes back the
// task whose turn the replacement cut off (supervise's displaced) and sends it again to the
// implementer, resumed in its session in the new pod, which holds both works.
//
// Each part records the task, the session, the pod and the open request before and after
// (report.json in the evidence). Every step prints `== <name>`, what it read, and `ok <name>` or
// `FAIL <name>: <why>`; the first failure ends the run. LEGION_E2E_UPGRADE_CONTROL names one
// negative control of the check, and a run of it must fail at the step upgradeControls names:
//   - controller-minute: the upgrade waits for the project's controller to agree its minute,
//     which no controller of this run ever does;
//   - replace-unsafe: the pod the refused release keeps is deleted behind the daemon's back
//     before the refusal is read, a worker replaced silently while its work is not safe;
//   - discard-task: the operator forgets the implementer's session while it is released, so the
//     task comes back with nothing of what it did;
//   - discard-work: origin's issue branch is set back to the default branch while the pod is
//     released, so the replacement's workspace does not hold the work.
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
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
	"replace-unsafe":    "part1-the-unsafe-release-is-refused-and-the-pod-kept",
	"discard-task":      "part1-the-task-resumes-in-its-session",
	"discard-work":      "part1-the-work-is-recovered-after-the-release",
}

// upgradeTick is how often the proof's daemon decides every pod, fires its due backstops and
// sweeps its claims (overrides.idleTick and orphanSweep), so the run waits out its own clocks
// (automatic_upgrade_config_test.go) rather than the production minute between two reads.
const upgradeTick = 10 * time.Second

// upgradeRouteConfigMap is the ConfigMap holding the pods' model route.
const upgradeRouteConfigMap = "automatic-upgrade-route"

// upgradeRepository is the repository the run's git server serves and the task is on.
var upgradeRepository = ghrepo.MustParse("legion-e2e/automatic-upgrade")

// upgradePlanDocument is the artifact id of the owner's plan document: a UUID, the only id
// register_plan takes.
const upgradePlanDocument = "5d0f3c8e-2b7a-4c91-8e46-a13f9b0d7c25"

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
	r.step("part1-the-unsafe-release-is-refused-and-the-pod-kept", r.refusedRelease)
	r.step("part1-the-role-pushes-the-work-in-the-turn-the-refusal-opens", r.pushAfterRefusal)
	r.step("part1-the-release-takes-the-pod-after-the-push", r.released)
	r.step("part1-the-task-resumes-in-its-session", r.resumedAfterRelease)
	r.step("part1-the-work-is-recovered-after-the-release", r.recoveredAfterRelease)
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
	envoyTokenFile                        string
	broker                                kindBroker
	apiSocket, streamSocket               *os.File
	apiPort, streamPort                   int
	cfg                                   config.Config
	d                                     *daemon
	boots                                 int

	// What the run read, in the order it read it.
	work1, work2     string
	commit1Call      string
	session          string
	generation       uint64
	pod1, pod2, pod3 upgradePod
	part1Since       time.Time
	part2Since       time.Time
	releaseMark      int
	keepMark         int
	replacedMark     int
	round1           upgradeRound
	report           upgradeReport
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

// upgradeDecline is the issue's row of idle_release_declines: the idle release's refusal, or an
// update round's keep of the pod, which is the same row.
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
	r := &upgradeRun{t: t, control: os.Getenv(upgradeControlEnv), evidence: filepath.Dir(daemonLog), work: t.TempDir(), bind: "0.0.0.0"}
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
	r.broker = kindBrokerFromEnv(t)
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
	// The implementer's first turn commits work 1 and stays in its turn until the driver has
	// upgraded the daemon, so no release reads the pod before the upgrade.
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
		EnvoyTokenFile: r.envoyTokenFile, OperatorTokenFile: r.operatorTokenFile, Broker: r.broker,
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
		workflowTokens: roleProfileTokens{&workflowTokenRecorder{}}, githubAPI: r.github, idleTick: upgradeTick, orphanSweep: upgradeTick,
	}, log)
	s.note("boot %d serves at %s on the worker image %s, its file %s and its log %s", r.boots, r.cfg.DaemonURL, image, path, filepath.Join(dir, "daemon.log"))
}

// seed records the task as the daemon's start path leaves it, in one transaction whose commit runs
// its hooks (seedTransact): one root of its own tree in implementing, on an open pull request at
// its own branch, its design gate approved (as Dispatch shows it too), holding a slot, its owner's
// plan in force at version 1 (upgradePlan: task a running at its one step, the implementer's, whose
// agent is the role's own name, and task b waiting on a, the plan nameSecondImplementer gives the
// next version of), and its implementer started on a's step as a promoted member's phase worker
// is. Task a takes its branch as a task's first start gives it (record.Store.AssignTaskBranch):
// the issue's own, which the pull request is on and every push of the run goes to. The issue
// stands in implementing on the rows the daemon computes it from (seedIssueAt), and the
// implementer starts on the issue the store reads back: a release rereads that standing to find
// the step that takes work, and arms the claim's backstop only for such a step
// (outbox.armBackstops).
func (r *upgradeRun) seed(s *upgradeStep) {
	t := r.t
	ctx := context.Background()
	artifact := "spec-" + r.issue
	r.board.show(r.issue, workflow.PhaseStatus(phase.Implementing))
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
		given := r.upgradePlan(1)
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
		return startRoles(ctx, tx, records, engine, seeded, []claim.Role{claim.RoleImplementer})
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

// upgrade stops the daemon and boots it again on the image the run upgrades to, as a deployment's
// upgrade moves the daemon and its worker image together. The pod built from the old image keeps
// running and no round opens over it: an image change drains. The implementer's first turn ends
// only now, under the upgraded daemon.
func (r *upgradeRun) upgrade(s *upgradeStep) {
	if r.model.holding() == 0 {
		s.fail("the implementer's first turn ended before the upgrade, so a release of the old daemon may have read the pod")
	}
	r.d.stop()
	s.note("the daemon of boot %d stopped; the pod %s keeps running", r.boots, r.pod1.UID)
	r.boot(s, r.images[1])
	pods := r.livePods(s)
	if len(pods) != 1 || pods[0].UID != r.pod1.UID || !slices.Contains(pods[0].Images, r.images[0]) {
		s.fail("after the upgrade the task runs in %+v, where the pod %s on %s is wanted", pods, r.pod1.UID, r.images[0])
	}
	r.noRound(s)
	r.part1Since = time.Now()
	// The push answers only the turn that opens once the refusal is on record, and that turn is
	// held until the driver has read the refusal.
	r.model.enqueue(upgradeAction{kind: "push", gate: r.declinedIn(r.pod1.UID, &r.part1Since), holdTurn: true})
	r.model.let()
	r.snapshot(s, "after-the-upgrade")
	s.note("the pod %s runs on %s under a daemon configured with %s, and no round is open; the implementer's first turn ends now",
		r.pod1.UID, r.images[0], r.images[1])
}

// refusedRelease waits for the idle release's read of the quiet pod, which finds work 1 and is
// refused, and reads that the pod and its work are kept.
func (r *upgradeRun) refusedRelease(s *upgradeStep) {
	read := s.await(10*time.Minute, "the idle release's refusal of the pod, whose workspace holds work origin does not", func() (bool, string) {
		r.noRound(s)
		decline := r.decline()
		return decline.keeps(r.pod1.UID, r.part1Since), fmt.Sprintf("%+v", decline)
	})
	s.note("the release is refused: %s", read)
	r.awaitHeldTurn(s, "the turn the refusal's message opens")
	if r.control == "replace-unsafe" {
		zero := int64(0)
		err := r.kube.CoreV1().Pods(roleProfileNamespace).Delete(context.Background(), r.pod1.Name, metav1.DeleteOptions{GracePeriodSeconds: &zero})
		s.note("control replace-unsafe: deleted the pod %s behind the daemon's back (%v)", r.pod1.Name, err)
	}
	time.Sleep(15 * time.Second)
	pods := r.livePods(s)
	if len(pods) != 1 || pods[0].UID != r.pod1.UID {
		s.fail("the refused release did not keep the pod %s: the task runs in %+v", r.pod1.UID, pods)
	}
	if held := r.origin.holds(r.work1); len(held) > 0 {
		s.fail("origin holds work 1 on %v before the role pushed it", held)
	}
	r.noRound(s)
	r.snapshot(s, "the-release-is-refused")
	s.note("the pod %s stays with work 1 in its workspace, origin does not hold it, and no round is open", r.pod1.UID)
}

// awaitHeldTurn waits for the stand-in to hold a turn of the implementer that opened once the
// refusal was on record. A turn the daemon's own message does not open within three minutes is
// opened by a task the operator delivers, which the report records as a person's act.
func (r *upgradeRun) awaitHeldTurn(s *upgradeStep, what string) {
	if !testwait.Holds(3*time.Minute, 2*time.Second, func() bool { return r.model.holding() != 0 }) {
		r.deliver(s, "Automatic upgrade proof: push the work your workspace holds to your issue's branch.")
	}
	s.await(5*time.Minute, what, func() (bool, string) {
		return r.model.holding() != 0, fmt.Sprintf("the daemon lists the implementer %s", r.claimLine())
	})
	s.note("%s is held at request #%d", what, r.model.holding())
}

// pushAfterRefusal lets the held turn push work 1 to the issue's branch and reads origin.
func (r *upgradeRun) pushAfterRefusal(s *upgradeStep) {
	seq := r.model.holding()
	r.model.let()
	out := r.awaitOutput(s, seq, "the push of work 1")
	if pushed := upgradePushedLine.FindStringSubmatch(out); pushed == nil || pushed[1] != r.work1 {
		s.fail("the push did not leave origin's issue branch at work 1: %q", out)
	}
	branch := "refs/heads/" + claim.IssueBranch(r.issue)
	if !slices.Contains(r.origin.holds(r.work1), branch) {
		s.fail("origin's %s does not reach work 1 after the push; origin holds it on %v", branch, r.origin.holds(r.work1))
	}
	r.noRound(s)
	s.note("the implementer pushed work 1 to origin's %s in the turn the refusal opened", branch)
}

// released waits for the next release, whose read finds the workspace clean, to take the pod and
// release the implementer, and then runs a control that discards the task or the work while the
// pod is gone.
func (r *upgradeRun) released(s *upgradeStep) {
	s.await(10*time.Minute, "the release of the pod once its work is on origin", func() (bool, string) {
		r.noRound(s)
		pods := r.livePods(s)
		gone := !slices.ContainsFunc(pods, func(p upgradePod) bool { return p.UID == r.pod1.UID })
		listed := r.listed(r.implementer)
		state, _ := listed["state"].(string)
		return gone && state == string(supervise.StateSuspended), fmt.Sprintf("pods %+v, implementer %s", pods, upgradeClaimLine(listed))
	})
	r.releaseMark = r.model.last()
	// Part 2's reads of the decline count from here, before the implementer's first turn back
	// opens: that turn runs at the first round's read, and the round's keep dates its decline a
	// microsecond before the turn's start (keptMoment), so a moment taken once the turn is open
	// is later than the keep's.
	r.part2Since = time.Now()
	released := r.snapshot(s, "released")
	s.note("the pod %s is gone and the implementer is released: %s", r.pod1.UID, upgradeClaimLine(released.Claim))
	switch r.control {
	case "discard-work":
		r.origin.setBranch(claim.IssueBranch(r.issue), r.origin.head(r.origin.branch))
		s.note("control discard-work: origin's %s is set back to %s, discarding work 1", claim.IssueBranch(r.issue), r.origin.branch)
	case "discard-task":
		r.operator(s, "forget-session", api.ForgetSessionRequest{Session: r.session})
		s.note("control discard-task: the operator forgot the implementer's session %s", r.session)
	}
	// The implementer's first turn back reads whether its workspace holds work 1, then commits
	// work 2, and stays in that turn until the driver has opened part 2's round.
	r.model.enqueue(upgradeAction{kind: "commit", n: 2, held: []string{r.work1}, holdEnd: true})
}

// resumedAfterRelease waits for the released implementer's first turn back, which its backstop
// brings in a pod built from the new image, and reads that the turn is of the session it had.
func (r *upgradeRun) resumedAfterRelease(s *upgradeStep) {
	var first *upgradeRequest
	s.await(20*time.Minute, "the implementer's first turn after the release", func() (bool, string) {
		for _, req := range r.model.since(r.releaseMark, "implementer") {
			if req.opensTurn() {
				first = req
				return true, req.file
			}
		}
		return false, fmt.Sprintf("pods %+v, implementer %s", r.livePods(s), r.claimLine())
	})
	if !first.carries(r.commit1Call) {
		s.fail("the implementer's turn after the release (%s) carries none of its turns before it: the task did not resume in its session", first.file)
	}
	if session, _ := r.listed(r.implementer)["session"].(string); session != r.session {
		s.fail("the daemon lists the implementer's session %q after the release, where it was %q", session, r.session)
	}
	pods := r.livePods(s)
	if len(pods) != 1 || pods[0].UID == r.pod1.UID || !slices.Contains(pods[0].Images, r.images[1]) || slices.Contains(pods[0].Images, r.images[0]) {
		s.fail("the implementer came back in %+v, where one new pod on %s alone is wanted", pods, r.images[1])
	}
	r.pod2 = pods[0]
	s.note("the implementer came back in its session %s, at request #%d, in the pod %s on %s", r.session, first.seq, r.pod2.UID, r.images[1])
	out := r.awaitOutput(s, first.seq, "the commit of work 2")
	if r.work2 = workOf(out, 2); r.work2 == "" {
		s.fail("the implementer's commit printed no commit of work 2: %q", out)
	}
	r.report.Work["2"] = r.work2
	r.report.Work["afterRelease"] = out
}

// recoveredAfterRelease reads that the new pod's workspace holds work 1, that origin does, and
// that the task, its claim and the person's open question are as they were.
func (r *upgradeRun) recoveredAfterRelease(s *upgradeStep) {
	if !outputHolds(r.report.Work["afterRelease"], r.work1) {
		s.fail("the pod %s built after the release does not hold work 1 in its workspace: %q", r.pod2.UID, r.report.Work["afterRelease"])
	}
	if len(r.origin.holds(r.work1)) == 0 {
		s.fail("origin holds work 1 on no branch after the release")
	}
	r.taskKept(s)
	r.snapshot(s, "part1-after")
	s.note("the new pod's workspace holds work 1, origin holds it, and the task, its claim and the open question are kept; work 2, %s, is unpushed", r.work2)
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

// planSlot gives the next version of the owner's plan, whose waiting task b names a second
// implementer agent, a slot the pod was built without, and waits for the update round the walk
// opens over the pod for it.
func (r *upgradeRun) planSlot(s *upgradeStep) {
	if r.model.holding() == 0 {
		s.fail("the implementer's turn of work 2 ended before the plan names the slot, so a release may have read the pod first")
	}
	agent := r.nameSecondImplementer(s)
	// The push answers only a turn that opens once the first round's keep is on record. That turn
	// stays open after the push, so the second round's bound replaces the pod in the middle of it.
	r.model.enqueue(upgradeAction{kind: "push", gate: r.declinedIn(r.pod2.UID, &r.part2Since), holdEnd: true})
	read := s.await(5*time.Minute, "the update round the plan's slot opens over the pod", func() (bool, string) {
		round := r.round()
		return round.Round == "pod:"+r.pod2.UID && round.OpenedAt != nil, fmt.Sprintf("%+v", round)
	})
	r.round1 = r.round()
	r.report.Rounds = append(r.report.Rounds, r.round1)
	s.note("the plan names %s, and the daemon opened the round %s: %s", agent, r.round1.Round, read)
}

// taskTitle is the issue's title, which is also the text of its plan's task a.
func (r *upgradeRun) taskTitle() string { return "automatic upgrade proof: " + r.issue }

// upgradePlan is the owner's plan at version, as its document gives it. Version 1 holds task a,
// whose one step is the implementer's, and task b, which needs a and so is the plan's one task that
// merges, whose one step is the reviewer's, which attests a's work. Every later version keeps a,
// changes b to a step of the implementer's role under a key of its own, and adds task c, which
// needs a and b and so is the plan's one task that merges, whose one step is the reviewer's: once b
// implements, c's reviewer attests the work of both (plan's unattestedReasons). So register_plan
// takes such a version while a runs and b and c wait. The workflow names b's agent implementer-2
// (record.NameAgents), since a's agent holds the role's own name, and c's agent reviewer, the name
// version 1 gave b's agent, so implementer-2 is the one slot a later version adds.
func (r *upgradeRun) upgradePlan(version int) planmodel.Plan {
	reviewer := []planmodel.Step{{Role: string(claim.RoleReviewer)}}
	a := planmodel.Task{ID: "a", Text: r.taskTitle(), Steps: []planmodel.Step{{Role: string(claim.RoleImplementer)}}}
	b := planmodel.Task{ID: "b", Text: "automatic upgrade proof: the work after " + r.issue, Needs: []string{"a"}, Steps: reviewer}
	if version == 1 {
		return planmodel.Plan{ArtifactID: upgradePlanDocument, Version: version, Tasks: []planmodel.Task{a, b}}
	}
	b.Steps = []planmodel.Step{{Role: string(claim.RoleImplementer), Key: "followup"}}
	c := planmodel.Task{ID: "c", Text: "automatic upgrade proof: the review of the work of " + r.issue, Needs: []string{"a", "b"}, Steps: reviewer}
	return planmodel.Plan{ArtifactID: upgradePlanDocument, Version: version, Tasks: []planmodel.Task{a, b, c}}
}

// nameSecondImplementer gives version 2 of the owner's plan (upgradePlan) as register_plan gives
// it once its reads are made: the plan's checks (planmodel.Refusals, on the deployment the daemon
// serves, then planmodel.UnattestedSince against version 1, the plan in force the route read),
// then the fact under the route's own id, carrying version 1 as that plan in force
// (intake.HeldPlanOf), applied through the workflow, which judges it against the stored plan and
// names its agents. It answers the name of the new key's agent.
func (r *upgradeRun) nameSecondImplementer(s *upgradeStep) claim.Agent {
	agent := claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber)
	given, held := r.upgradePlan(2), r.upgradePlan(1)
	if refused := planmodel.Refusals(given, r.cfg.Deployment()); len(refused) > 0 {
		s.fail("register_plan's checks refuse version %d of the plan: %+v", given.Version, refused)
	}
	if refused, _ := planmodel.UnattestedSince(given, &held, r.cfg.Deployment()); len(refused) > 0 {
		s.fail("register_plan's check of attestation refuses version %d of the plan: %+v", given.Version, refused)
	}
	owner, err := claim.NewToken(r.ptoken, r.issue, claim.RoleArchitect)
	if err != nil {
		s.fail("the token of the architect of %s: %v", r.issue, err)
	}
	fact := intake.PlanGiven{Issue: r.issue, Generation: r.generation, Plan: given, GivenBy: owner, Held: intake.HeldPlanOf(held)}
	id := fmt.Sprintf("plan:%s:%d:%s:%d", r.issue, r.generation, given.ArtifactID, given.Version)
	engine := workflow.New(record.NewStore(), engineConfig(r.cfg, "", nil), quietLogger(), workflowtest.Core)
	result, err := intake.ApplyFact(context.Background(), r.st.Pool(), "api", id, fact, engine)
	if err != nil || result.Refusal != nil {
		s.fail("give version %d of the plan, which names %s: %+v (%v)", given.Version, agent, result.Refusal, err)
	}
	return agent
}

// firstRoundKeeps waits for the first round's read, which finds work 2, keeps the pod and ends the
// round with no replacement, and then lets the implementer's turn end.
func (r *upgradeRun) firstRoundKeeps(s *upgradeStep) {
	read := s.await(8*time.Minute, "the first round's read and its keep of the pod", func() (bool, string) {
		decline, round := r.decline(), r.round()
		kept := decline.keeps(r.pod2.UID, r.part2Since)
		return kept && round.Round == "", fmt.Sprintf("decline %+v, round %+v", decline, round)
	})
	pods := r.livePods(s)
	if len(pods) != 1 || pods[0].UID != r.pod2.UID {
		s.fail("the round that kept the pod %s did not keep it: the task runs in %+v", r.pod2.UID, pods)
	}
	if held := r.origin.holds(r.work2); len(held) > 0 {
		s.fail("origin holds work 2 on %v before the role pushed it", held)
	}
	r.snapshot(s, "the-first-round-keeps-the-pod")
	s.note("the round %s ended with no replacement and the pod %s stays with work 2 unpushed: %s", r.round1.Round, r.pod2.UID, read)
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
// its replacement of the pod by one built with the slot, which cuts off the push's turn.
func (r *upgradeRun) secondRoundReplaces(s *upgradeStep) {
	var second upgradeRound
	var replacement upgradePod
	s.await(15*time.Minute, "a second round over the pod and its replacement", func() (bool, string) {
		round := r.round()
		if round.Round == "pod:"+r.pod2.UID && round.OpenedAt != nil && round.OpenedAt.After(*r.round1.OpenedAt) && second.OpenedAt == nil {
			second = round
		}
		pods := r.livePods(s)
		gone := !slices.ContainsFunc(pods, func(p upgradePod) bool { return p.UID == r.pod2.UID })
		for _, p := range pods {
			if p.UID != r.pod1.UID && p.UID != r.pod2.UID {
				replacement = p
			}
		}
		return second.OpenedAt != nil && gone && replacement.UID != "", fmt.Sprintf("round %+v, pods %+v", round, pods)
	})
	r.replacedMark = r.model.last()
	r.pod3 = replacement
	r.report.Rounds = append(r.report.Rounds, second)
	agent := claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber)
	spec, _ := json.Marshal(r.pod3.spec)
	if !strings.Contains(string(spec), string(agent)) {
		s.fail("the pod %s that replaced %s is built without the slot %s", r.pod3.UID, r.pod2.UID, agent)
	}
	r.snapshot(s, "the-second-round-replaces-the-pod")
	s.note("the second round, opened %s, replaced the pod %s by %s, which is built with the slot %s",
		second.OpenedAt.UTC().Format(time.RFC3339), r.pod2.UID, r.pod3.UID, agent)
	r.model.enqueue(upgradeAction{kind: "verify", held: []string{r.work1, r.work2}})
}

// resumedAfterRound waits for the implementer's first turn in the replacement pod, which the task
// the replacement took back opens, and reads that it is of the session it had and that the pod's
// workspace holds both works. A turn the daemon's own send does not open within eight minutes is
// opened by a task the operator delivers, which the report records as a person's act letting the
// task continue.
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
	// The push's turn the stand-in holds is let go only now: its pod is gone, so its end can no
	// longer reach the daemon and retire the task the replacement took back.
	r.model.let()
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
	if len(pods) != 1 || pods[0].UID != r.pod3.UID {
		s.fail("the task runs in %+v, where the replacement pod %s alone is wanted", pods, r.pod3.UID)
	}
	r.taskKept(s)
	r.snapshot(s, "part2-after")
	s.note("the implementer resumed in its session %s in the pod %s, whose workspace holds work 1 and work 2; the task and the open question are kept",
		r.session, r.pod3.UID)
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

// declinedIn is the gate of a push: the issue's decline on record is of the pod uid, names work,
// and was checked at or after *since. A decline that names new work writes its moment as both
// declined_at and checked_at (store's recordDecline). An idle release's refusal takes the moment
// its read of the quiet pod began, but a round's keep takes a microsecond before the start of the
// turn that ran at its read (keptMoment), so for a keep *since is a moment before that turn
// opened (released).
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
	s.note("no turn opened on its own, so %s", act)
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
