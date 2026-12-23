//go:build e2e

// The first replacement of a Claude Code worker pod across the upgrade, run by
// scripts/e2e/upgrade-row-kind.sh on a kind cluster of its own with Agent Sandbox v1.0.3 and
// gVisor: from the worker image every deployment on record runs (built at f050e034, whose
// `legion claude-bridge` keeps no journal) onto the image of this checkout's head, whose bridge does.
// The pod runs its image's bridge and its image's claude-envoy; the resumed session's transcript is
// the one the new pod's launcher restores from the session store, not a file the old pod left.
//
// The whole daemon, booted as `legion start` boots it, runs one task of a scratch project whose
// implementer is on Claude Code, in a pod of the deployed image, its model this file's stand-in
// (upgrade_row_kind_world_live_test.go). Every Send is a person's, posted to the run's real
// Dispatch, which delivers it through the run's Envoy listener to the session's claude-envoy; every
// call a pod makes to Dispatch reaches that same Dispatch. The daemon is on dispatch_token_broker:
// each role trades its pod's exchange identity at the run's secrets broker
// (scripts/e2e/lib/kind-broker.sh) for a Dispatch token of its own session, and the run's Dispatch
// reads that token back at the same broker. The daemon then stops and boots again on
// the head's image, as a deployment's upgrade moves both: an image change drains, so the pod keeps
// running on the deployed image. The driver writes the task's plan in force with a second
// implementer step, a slot the pod was built without, and the daemon opens an update round over the
// pod, as automatic_upgrade_live_test.go's part 2 does. The stand-in answers no round's ask, so the
// round ends at its bound (pod_update_grace_minutes, upgrade_row_kind_config_test.go) and replaces
// the pod; the implementer resumes in its session in a pod of the head's image.
//
// Whether the round's wait for no running turn keeps a Send from being in flight at the
// replacement: before the bound it does. A turn that runs holds the replacement (readReplacement's
// waitsForTurn), and the last word the runtime asks one statement before it suspends the pod
// (replacementDue) refuses a turn that runs or one that started after the workspace read. Two
// windows are left. At the bound, the round no longer waits for a turn (roundEnd.holding), and a
// turn that started before the read runs on into the replacement. And after the last word,
// whatever the bound, a Send that reaches the pod between the suspension's write and the old
// bridge's SIGTERM to Claude Code, which that bridge follows with SIGKILL 3 s later, meets a pod
// that is going, which no reading of the round can see. The driver stages both:
//   - A0, an anchor before the upgrade, and A1, an anchor after the resume;
//   - S1, sent 45 s before the bound, starts the turn the bound steps over: its answer is held;
//   - S3, sent 25 s before the bound while S1's answer is held, queues in the old bridge; S1's
//     answer goes 10 s before the bound, Claude Code takes S3 as the turn's next input, and the
//     stand-in holds S3's answer until the pod is killed: taken just before the kill;
//   - S2, sent the moment the pod's deletion begins: it arrives during the stop grace.
//
// The verdict (per-send-verdict) has four gates: no person's Send is lost, none reaches the model
// twice, none comes back as a card in place of the person's own turn, and the session resumes as
// the same session. A Send is lost where no model request that carried it as
// its newest input was answered and no request of the resumed session carries it at all. Every step
// prints `== <name>`, what it read, and `ok <name>` or `FAIL <name>: <why>`; the evidence holds
// report.json, table.json and table.md, every model request, the transcripts as the session store
// held them once the old pod was gone and at the end, the new pod's transcript file, the bridge
// journal, each Send's Dispatch record and each boot's daemon log.
package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// rowKDispatchBinEnv names the static Dispatch the script builds, which runs in the driver's
// container beside the listener.
const rowKDispatchBinEnv = "UPGRADE_ROW_KIND_DISPATCH_BIN"

// rowKTick is how often the driver's daemon sweeps its claims and carries every update round one
// step (overrides.orphanSweep, idleTick), so the round reads its bound within ten seconds of it.
const rowKTick = 10 * time.Second

// The Sends staged at the round's bound, by how long before the bound each act is.
const (
	rowKS1Before      = 45 * time.Second
	rowKS3Before      = 25 * time.Second
	rowKReleaseBefore = 10 * time.Second
)

// TestUpgradeRowCaseKLive is the driver (the file's header).
func TestUpgradeRowCaseKLive(t *testing.T) {
	// Not parallel: fixtureenv.Live restores the process environment, and t.Setenv fixes stall timers.
	fixtureenv.Live(t)
	if os.Getenv("LEGION_E2E_CAPTURE_DIR") == "" {
		t.Skip("scripts/e2e/upgrade-row-kind.sh supplies the private cluster and the evidence directory")
	}
	for _, name := range layoutStallTimers {
		t.Setenv(name, layoutStallTimer)
	}
	if deadline, ok := t.Deadline(); !ok || time.Until(deadline) > 110*time.Minute {
		t.Fatal("the driver needs -test.timeout of at most 110m, below the two-hour stall timers")
	}
	r := newRowKRun(t)
	defer r.finish()
	r.step("boot-on-the-deployed-image", func(s *rowKStep) { r.boot(s, r.images[0]) })
	r.step("the-implementer-runs-claude-code-on-the-deployed-image", r.firstLaunch)
	r.step("anchor-A0-before-the-upgrade", func(s *rowKStep) { r.anchor(s, "A0", "an anchor before the upgrade") })
	r.step("the-daemon-and-image-upgrade-keeps-the-pod", r.upgrade)
	r.step("the-plan-names-a-slot-and-a-round-opens-over-the-pod", r.openRound)
	r.step("the-sends-meet-the-replacement-at-the-round-bound", r.stageSends)
	r.step("the-implementer-resumes-in-its-session-on-the-head-image", r.resumed)
	r.step("anchor-A1-after-the-replacement", r.anchorAfter)
	r.step("no-late-delivery-within-two-quiet-minutes", r.quiet)
	r.step("per-send-verdict", r.verdict)
}

// ---- the run ------------------------------------------------------------------------------------

type rowKPod struct {
	Name     string    `json:"name"`
	UID      string    `json:"uid"`
	Image    string    `json:"image"`
	ImageID  string    `json:"imageId"`
	Runtime  string    `json:"runtimeClass"`
	Created  time.Time `json:"created"`
	Deleting bool      `json:"deleting"`
}

type rowKMoment struct {
	What string    `json:"what"`
	At   time.Time `json:"at"`
}

type rowKStepResult struct {
	Name    string   `json:"name"`
	OK      bool     `json:"ok"`
	Seconds int      `json:"seconds"`
	Notes   []string `json:"notes"`
}

type rowKReport struct {
	Project        string             `json:"project"`
	Issue          string             `json:"issue"`
	Implementer    string             `json:"implementer"`
	Images         [2]string          `json:"images"`
	Session        string             `json:"session"`
	SessionAfter   string             `json:"sessionAfter"`
	Pods           map[string]rowKPod `json:"pods"`
	Round          upgradeRound       `json:"round"`
	Bound          time.Time          `json:"bound"`
	Timeline       []rowKMoment       `json:"timeline"`
	DaemonLines    []string           `json:"daemonLines"`
	TranscriptPath string             `json:"transcriptPath"`
	Steps          []*rowKStepResult  `json:"steps"`
	Rows           []rowKRow          `json:"rows"`
	Failure        string             `json:"failure,omitempty"`
}

type rowKRun struct {
	t        *testing.T
	ctx      context.Context
	evidence string
	work     string
	host     string
	bind     string
	// images is the deployed image the run starts from and the head's image it upgrades to.
	images                  [2]string
	kubectl                 string
	kubeconfig, kubeContext string
	sessionDSN              string
	broker                  kindBroker
	tools                   *roleProfileRun
	board                   *liveDispatch
	dispatch                *scratchDispatch
	front                   *rowKDispatchFront
	model                   *rowKModel
	github, leakCheck       string
	st                      *store.Store
	rc                      *rest.Config
	kube                    kubernetes.Interface
	apiSocket, streamSocket *os.File
	apiPort, streamPort     int
	cfg                     config.Config
	d                       *daemon
	boots                   int

	project, ptoken, issue string
	implementer            claim.Token
	generation             uint64

	// What the run read, in the order it read it.
	session        string
	launch         uint64
	pod1, pod2     rowKPod
	bound          time.Time
	goneAt         time.Time
	sends          []*rowKSend
	transcriptPath string
	restored       []byte
	newPodFile     []byte
	tableWritten   bool
	// dsn is the daemon's store, which both boots name.
	dsn    string
	report rowKReport
}

func newRowKRun(t *testing.T) *rowKRun {
	r := &rowKRun{t: t, ctx: testwait.Context(t), evidence: roleProfileEnv(t, "LEGION_E2E_CAPTURE_DIR"), work: t.TempDir(), bind: "0.0.0.0",
		host: upgradeHostIP(t), kubectl: roleProfileEnv(t, "LEGION_E2E_KUBECTL_BIN"),
		kubeconfig: roleProfileEnv(t, "LEGION_E2E_KUBECONFIG"), kubeContext: roleProfileEnv(t, "LEGION_E2E_KUBE_CONTEXT"),
		images: [2]string{roleProfileEnv(t, "LEGION_E2E_OLD_IMAGE"), roleProfileEnv(t, "LEGION_E2E_IMAGE")}}
	if r.images[0] != rowKDeployedImage {
		t.Fatalf("LEGION_E2E_OLD_IMAGE is %s; the case is the deployed image, %s", r.images[0], rowKDeployedImage)
	}
	if r.images[1] == r.images[0] || !strings.HasPrefix(r.kubeContext, "kind-") {
		t.Fatal("the run needs the head's own image and its own kind context")
	}
	r.sessionDSN = roleProfileEnv(t, "LEGION_E2E_SESSION_DSN")
	r.project = "URK" + strings.ToUpper(rowKHex(t, 3))
	var err error
	if r.ptoken, err = claim.ProjectToken(r.project); err != nil {
		t.Fatal(err)
	}
	r.issue = r.project + "-1"
	if r.implementer, err = claim.NewToken(r.ptoken, r.issue, claim.RoleImplementer); err != nil {
		t.Fatal(err)
	}
	r.report = rowKReport{Project: r.project, Issue: r.issue, Implementer: string(r.implementer), Images: r.images, Pods: map[string]rowKPod{}}
	dsn := testDSN(t)
	if r.st, err = store.Open(r.ctx, dsn); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.st.Close)
	if _, err := r.st.Migrate(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.dsn = dsn
	envoyToken := "upgrade-row-k-" + rowKHex(t, 8)
	r.tools = &roleProfileRun{t: t, runtime: "kubernetes", work: r.work, evidence: r.evidence, host: r.host, bind: r.bind,
		envoyToken: envoyToken, repo: burstableLiveRepository}
	r.tools.operatorTokenFile = r.tools.secretFile("operator-token", testOperatorToken)
	r.tools.envoyTokenFile = r.tools.secretFile("envoy-token", envoyToken)
	r.broker = kindBrokerFromEnv(t)
	r.board = newLiveDispatch(t, r.project)
	r.model = serveRowKModel(t, r.bind, r.host, filepath.Join(r.evidence, "model"))
	r.tools.natsURL = r.tools.startNATS()
	var dispatchIdentity []string
	r.tools.envoyEnv, dispatchIdentity = rowKDispatchIdentity(t, r.work)
	r.tools.startListener()
	nats, err := url.Parse(r.tools.natsURL)
	if err != nil {
		t.Fatal(err)
	}
	// Dispatch runs in this container, so it reaches the run's nats-server on loopback, which the
	// bus takes with no remote opt-in.
	nats.Host = net.JoinHostPort("127.0.0.1", nats.Port())
	root := roleProfileEnv(t, testbuild.RootEnv)
	// The pods' calls present the tokens their roles trade at the run's broker, so Dispatch reads
	// tokens back there; the broker never reads the account token Dispatch presents.
	r.dispatch = startScratchDispatchOn(t, scratchDispatchOptions{root: root, binary: roleProfileEnv(t, rowKDispatchBinEnv),
		natsURL: nats.String(), log: evidenceFile(t, filepath.Join(r.evidence, "dispatch.log")),
		env: append([]string{"ENVOY_URL=" + r.tools.listener, "ENVOY_TOKEN=" + envoyToken,
			"DISPATCH_AGENT_SECRETS_URL=" + r.broker.URL,
			"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + filepath.Join(root, "packages", "dispatch", "e2e", "fake-broker-account-token")}, dispatchIdentity...)})
	r.front = serveRowKDispatchFront(t, r.bind, r.host, r.dispatch.base, filepath.Join(r.evidence, "dispatch-pod-calls.log"),
		r.board, r.project, burstableLiveRepository.String())
	// A pod signs each Dispatch request for the URL it calls, the front's, which Dispatch refuses
	// unless DISPATCH_PROOF_ORIGINS names it.
	r.dispatch.acceptProofsAt(r.front.url)
	r.github = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		prefix := "/repos/" + burstableLiveRepository.String()
		pull := stepRecordsPull{number: 1, branch: claim.IssueBranch(r.issue), repo: burstableLiveRepository.String(), base: "master",
			head: repositoriesGitHubHead, updated: stepRecordsPullUpdated}
		switch req.URL.Path {
		case prefix:
			_, _ = fmt.Fprintf(w, `{"full_name":%q,"default_branch":"master"}`, burstableLiveRepository.String())
		case prefix + "/git/ref/heads/master":
			_, _ = fmt.Fprintf(w, `{"ref":"refs/heads/master","object":{"sha":%q,"type":"commit"}}`, repositoriesGitHubHead)
		case prefix + "/git/trees/" + repositoriesGitHubHead:
			_, _ = fmt.Fprintf(w, `{"sha":%q,"tree":[],"truncated":false}`, repositoriesGitHubHead)
		case prefix + "/pulls":
			_, _ = fmt.Fprintf(w, "[%s]", pull.answer())
		case prefix + "/pulls/1":
			_, _ = fmt.Fprint(w, pull.answer())
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"message":"Not Found"}`)
		}
	}})
	r.leakCheck = serveLiveLeakCheck(t)
	r.apiSocket, r.apiPort = r.holdSocket()
	r.streamSocket, r.streamPort = r.holdSocket()
	r.cfg = r.configuration(filepath.Join(r.work, "boot-0"), r.images[0])
	if r.rc, err = kubeClient(*r.cfg.Runtime.Kubernetes); err != nil {
		t.Fatal(err)
	}
	if err := sandbox.CheckInstalled(r.ctx, r.rc, agentSandbox); err != nil {
		t.Fatalf("the cluster check: %v", err)
	}
	if r.kube, err = kubernetes.NewForConfig(r.rc); err != nil {
		t.Fatal(err)
	}
	secret, err := liveProvidersSecret(r.cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	secret.Data[r.cfg.Runtime.Kubernetes.SessionStore.DSNSecretKey()] = []byte(r.sessionDSN)
	if _, err := r.kube.CoreV1().Secrets(roleProfileNamespace).Create(r.ctx, secret, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create the project's providers Secret: %v", err)
	}
	fmt.Printf("   project %s, task %s, implementer %s on Claude Code; images %s then %s; Dispatch %s behind %s; listener %s; evidence %s\n",
		r.project, r.issue, r.implementer, r.images[0], r.images[1], r.dispatch.base, r.front.url, r.tools.listener, r.evidence)
	return r
}

// The audience and the principal of Dispatch's identity at the listener, as
// scripts/e2e/lib/dispatch-identity.sh gives the tmux rigs theirs.
const (
	rowKDispatchAudience  = "envoy-listener-e2e"
	rowKDispatchPrincipal = "system:serviceaccount:e2e:dispatch"
)

// rowKDispatchIdentity starts dev-oidc-issuer, the stand-in for a cluster's ServiceAccount token
// issuer, which keeps Dispatch's token for the listener's audience in a file of dir and rewrites
// it before it lapses, as scripts/e2e/lib/dispatch-identity.sh does: a Dispatch that presents no
// identity of its own refuses every person's Send before it calls the listener, and the listener
// takes a send's source dispatch from that identity alone. It answers the listener's settings
// (the issuer, the audience and Dispatch's principal) and Dispatch's (its token file). The issuer
// serves on loopback, which the listener and Dispatch, both in this container, reach.
func rowKDispatchIdentity(t *testing.T, dir string) (listener, dispatch []string) {
	t.Helper()
	tokenFile := filepath.Join(dir, "dispatch-listener-token")
	command := exec.Command(testbuild.EnvoyBinary(t, "./cmd/dev-oidc-issuer"), "--token", rowKDispatchAudience+"="+rowKDispatchPrincipal+"="+tokenFile)
	command.Dir, command.Env = dir, []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH")}
	output := &syncBuffer{}
	command.Stdout, command.Stderr = output, output
	if err := command.Start(); err != nil {
		t.Fatalf("start dev-oidc-issuer: %v", err)
	}
	t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
	listening := regexp.MustCompile(`issuer listening url=(\S+)`)
	var match []string
	if !testwait.Holds(time.Minute, 100*time.Millisecond, func() bool {
		match = listening.FindStringSubmatch(output.String())
		info, err := os.Stat(tokenFile)
		return match != nil && err == nil && info.Size() > 0
	}) {
		t.Fatalf("dev-oidc-issuer named no URL or wrote no token into %s within a minute:\n%s", tokenFile, output.String())
	}
	fmt.Printf("   Dispatch's identity at the listener: %s, minted by dev-oidc-issuer at %s\n", rowKDispatchPrincipal, match[1])
	return []string{"ENVOY_OIDC_ISSUER=" + match[1], "ENVOY_OIDC_AUDIENCE=" + rowKDispatchAudience, "ENVOY_DISPATCH_PRINCIPAL=" + rowKDispatchPrincipal},
		[]string{"ENVOY_ACCOUNT_TOKEN_FILE=" + tokenFile}
}

func rowKHex(t *testing.T, n int) string {
	t.Helper()
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw)
}

// holdSocket holds a listening socket on a port of the bind address for the whole run, so both
// boots serve on the one port a pod's launcher dials (upgradeSocketListen).
func (r *rowKRun) holdSocket() (*os.File, int) {
	listener, port := heldPort(r.t, r.bind)
	socket, err := listener.File()
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = socket.Close(); _ = listener.Close() })
	return socket, port
}

// configuration writes one boot's legion.yaml on image into dir and loads it.
func (r *rowKRun) configuration(dir, image string) config.Config {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	podEnv := map[string]string{"ANTHROPIC_BASE_URL": r.model.url, "ANTHROPIC_MODEL": stepModelsClaudeModel}
	for _, pair := range stepModelsClaudeQuiet {
		key, value, _ := strings.Cut(pair, "=")
		podEnv[key] = value
	}
	path := writeRowKConfig(r.t, rowKFile{
		Dir: dir, Project: r.project, StateDir: filepath.Join(r.work, "state"), DSN: r.dsn,
		Bind: r.bind, AdvertiseHost: r.host, Port: r.apiPort, WorkerStreamPort: r.streamPort,
		DaemonURL: "http://" + net.JoinHostPort(r.host, strconv.Itoa(r.apiPort)), EnvoyURL: r.tools.listener, DispatchURL: r.front.url,
		NatsURLs: []string{r.tools.natsURL}, EnvoyTokenFile: r.tools.envoyTokenFile, OperatorTokenFile: r.tools.operatorTokenFile,
		Broker: r.broker, Image: image, Kubeconfig: r.kubeconfig, Context: r.kubeContext, PodEnv: podEnv,
		ProviderKeys: map[string]string{claudeKeyVariable: "ANTHROPIC_API_KEY_STANDIN"},
	})
	cfg, err := config.LoadForValidation(path, nil)
	if err != nil {
		r.t.Fatalf("load %s: %v", path, err)
	}
	if cfg.LeakCheck, err = liveLeakCheckSetting(); err != nil {
		r.t.Fatal(err)
	}
	return cfg
}

// ---- steps --------------------------------------------------------------------------------------

type rowKStep struct {
	r       *rowKRun
	name    string
	started time.Time
	result  *rowKStepResult
}

func (r *rowKRun) step(name string, body func(s *rowKStep)) {
	s := &rowKStep{r: r, name: name, started: time.Now(), result: &rowKStepResult{Name: name, Notes: []string{}}}
	r.report.Steps = append(r.report.Steps, s.result)
	fmt.Printf("== %s\n", name)
	body(s)
	s.result.OK, s.result.Seconds = true, int(time.Since(s.started).Seconds())
	fmt.Printf("ok %s (%ds)\n", name, s.result.Seconds)
}

func (s *rowKStep) note(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	s.result.Notes = append(s.result.Notes, line)
	fmt.Printf("   %s\n", line)
}

func (s *rowKStep) fail(format string, args ...any) {
	why := fmt.Sprintf(format, args...)
	s.result.Seconds = int(time.Since(s.started).Seconds())
	s.r.report.Failure = s.name + ": " + why
	fmt.Printf("FAIL %s: %s\n", s.name, why)
	s.r.t.FailNow()
}

// await reads met every second until it answers true, and fails the step once bound has passed,
// naming what did not happen and the last read.
func (s *rowKStep) await(bound time.Duration, what string, met func() (bool, string)) {
	var read string
	if !testwait.Holds(bound, time.Second, func() bool {
		var done bool
		done, read = met()
		return done
	}) {
		s.fail("%s did not happen within %s; the last read: %s", what, bound, read)
	}
}

// soft is await for a wait whose running out is a finding, not the end of the run: it notes the
// timeout and answers false.
func (s *rowKStep) soft(bound time.Duration, what string, met func() bool) bool {
	if testwait.Holds(bound, 250*time.Millisecond, met) {
		return true
	}
	s.note("NOTE: %s did not happen within %s", what, bound)
	return false
}

func (r *rowKRun) mark(what string) time.Time {
	at := time.Now().UTC()
	r.report.Timeline = append(r.report.Timeline, rowKMoment{What: what, At: at})
	return at
}

// boot writes the boot's legion.yaml on image, seeds the task at the first boot, and starts the
// daemon on the run's two held sockets with the Sandbox runtime of claude-plugin-layout-kind.sh's
// driver: the image's own Claude Code, bridge and claude-envoy, no image probe (the deployed image's
// plugins speak an older contract than this daemon, which only the probe refuses), and each role's
// Dispatch credential the token it trades at the run's broker.
func (r *rowKRun) boot(s *rowKStep, image string) {
	t := r.t
	r.boots++
	dir := filepath.Join(r.evidence, "boot-"+strconv.Itoa(r.boots))
	r.cfg = r.configuration(dir, image)
	cfg := r.cfg
	if r.boots == 1 {
		r.seed(s)
	}
	log := slog.New(slog.NewJSONHandler(evidenceFile(t, filepath.Join(dir, "daemon.log")), &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.d = startDaemonLogging(t, cfg, overrides{
		listen: upgradeSocketListen(r.apiSocket, r.apiPort), streamListen: upgradeSocketListen(r.streamSocket, r.streamPort),
		workflowTokens: idleRigAppTokens{workflowTokenRecorder: &workflowTokenRecorder{}}, githubAPI: r.github,
		idleTick: rowKTick, orphanSweep: rowKTick,
		runtime: func(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source, roleApps appauth.RoleApps,
			_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository, _ func() bool) (runtime.Runtime, error) {
			rt, _, err := burstableLiveRuntime(ctx, cfg, r.rc, listener, r.leakCheck, log, burstableLiveRepository, func(opts *sandbox.Options) {
				opts.Store, opts.StreamURL, opts.Agent = st, address, nil
				opts.KeptPodStart = keptPodStart(st, opts.Project)
				opts.RoleApps = roleApps
				opts.GitHubBundles = appauth.GitHubBundles(layoutBundleTokens{}, func(repo ghrepo.Repository) bool {
					return strings.EqualFold(repo.String(), burstableLiveRepository.String())
				}, ghrepo.Renames{}, nil, nil, opts.RoleApps, opts.Log)
			})
			return rt, err
		},
	}, log)
	s.note("boot %d serves at %s on the worker image %s; its file and log are in %s", r.boots, cfg.DaemonURL, image, dir)
}

// seed records the task as the daemon's start path leaves it, as automatic_upgrade_live_test.go's
// seed does: one root of its own tree in implementing, its design gate approved, an open pull
// request at its branch, holding a slot, its owner's plan in force at version 1 (one task at its
// one step, the implementer's, under the role's own agent name), and its implementer started.
func (r *rowKRun) seed(s *rowKStep) {
	t := r.t
	artifact := "spec-" + r.issue
	r.board.show(r.issue, workflow.PhaseStatus(phase.Implementing))
	r.board.approve(artifact, 1, 1)
	records := record.NewStore()
	engine := workflow.New(records, engineConfig(r.cfg, "", nil), quietLogger(), workflowtest.Core)
	repo := burstableLiveRepository.String()
	issue := record.Issue{
		Key: r.issue, Repo: repo, DefaultBranch: "master", GitHubRepo: repo, Tree: r.issue, Project: r.project,
		Title: "Row Upgrade case K: " + r.issue, Phase: phase.Implementing, Generation: 1,
		Status: workflow.PhaseStatus(phase.Implementing), DispatchStatus: workflow.PhaseStatus(phase.Implementing), Rank: "A",
		LastDispatchSeq: 1, HandedOver: true,
	}
	approved := 1
	if err := seedTransact(r.ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
			return err
		}
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: r.issue, ArtifactID: artifact, LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true}); err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: r.issue, Repo: repo, Number: 1,
			Branch: claim.IssueBranch(r.issue), HeadSHA: repositoriesGitHubHead, Base: "master", MergeState: record.MergeStateClean, Failing: []string{}}); err != nil {
			return err
		}
		if err := (&liveProof{records: records}).admit(ctx, tx, r.issue); err != nil {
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
	if _, err := r.st.OpenTreeLifecycle(r.ctx, r.ptoken, r.issue, treelifecycle.AuthorityWorkflow); err != nil {
		s.fail("open the lifecycle of %s: %v", r.issue, err)
	}
	writePrompt(t, r.cfg, r.implementer)
	r.generation = issue.Generation
	s.note("seeded %s in implementing with its implementer %s started", r.issue, r.implementer)
}

// firstLaunch waits for the implementer's first launch to register in a pod of the deployed image,
// for the listener to list its session live and for Dispatch to list it among the agents a person
// can send to.
func (r *rowKRun) firstLaunch(s *rowKStep) {
	s.await(25*time.Minute, "the implementer's registration on the deployed image, at rest", func() (bool, string) {
		c := r.claim(s)
		return r.atRestWith(c) && c.Session != "" && c.Locator != nil && c.Locator.Sandbox != nil, rowKClaimLine(c)
	})
	c := r.claim(s)
	r.session, r.launch = c.Session, c.Generation
	r.report.Session = r.session
	r.pod1 = r.claimPod(s, c, r.images[0])
	r.report.Pods["deployed"] = r.pod1
	s.await(3*time.Minute, "the listener's live registration of the session", func() (bool, string) {
		return r.envoyLive(r.session), "session " + r.session
	})
	s.await(3*time.Minute, "Dispatch's listing of the session among a person's agents", func() (bool, string) {
		return rowKAgentListed(r.dispatch.base, r.session), "session " + r.session
	})
	s.note("the implementer runs at launch %d in session %s, in the pod %s (%s) of %s; plugin contract %d; Dispatch and the listener list the session",
		r.launch, r.session, r.pod1.Name, r.pod1.UID, r.pod1.Image, c.PluginContract)
}

// upgrade stops the daemon and boots it again on the head's image. The pod of the deployed image
// keeps running, the claim is adopted at the launch it had, and no round opens: an image change
// drains.
func (r *rowKRun) upgrade(s *rowKStep) {
	r.d.stop()
	s.note("the daemon of boot %d stopped; the pod %s keeps running", r.boots, r.pod1.UID)
	r.boot(s, r.images[1])
	s.await(5*time.Minute, "the restarted daemon's adoption of the implementer at its launch", func() (bool, string) {
		c := r.claim(s)
		return c.Generation == r.launch && c.Session == r.session && r.atRestWith(c) && !c.ProcessGone, rowKClaimLine(c)
	})
	if pod := r.claimPod(s, r.claim(s), r.images[0]); pod.UID != r.pod1.UID {
		s.fail("after the upgrade the implementer runs in the pod %s, where %s is wanted", pod.UID, r.pod1.UID)
	}
	if round := r.round(); round.Round != "" {
		s.fail("an update round is open over the implementer (%+v), where an image change drains and opens none", round)
	}
	s.note("the pod %s runs on %s under a daemon configured with %s, the implementer at launch %d, and no round is open",
		r.pod1.UID, r.images[0], r.images[1], r.launch)
}

// openRound writes the plan in force with a second implementer step and waits for the round the
// daemon opens over the pod for that slot, and for the round's ask turn to end.
func (r *rowKRun) openRound(s *rowKStep) {
	agent := r.nameSecondImplementer(s)
	var round upgradeRound
	s.await(5*time.Minute, "the update round the plan's slot opens over the pod", func() (bool, string) {
		round = r.round()
		return round.Round == supervise.PodRoundPrefix+r.pod1.UID && round.OpenedAt != nil, fmt.Sprintf("%+v", round)
	})
	r.report.Round = round
	r.bound = round.OpenedAt.Add(rowKRoundGraceMinutes * time.Minute)
	r.report.Bound = r.bound
	r.mark("the round opened")
	s.note("the plan names %s; the daemon opened the round %s at %s over %q; its bound is %s", agent, round.Round,
		round.OpenedAt.UTC().Format(time.RFC3339), round.Reasons, r.bound.UTC().Format(time.RFC3339))
	if time.Until(r.bound) < rowKS1Before+5*time.Second {
		s.fail("the round's bound %s leaves no room to stage S1 %s before it", r.bound.UTC().Format(time.RFC3339), rowKS1Before)
	}
	s.await(time.Until(r.bound.Add(-rowKS1Before-5*time.Second)), "the implementer at rest after the round's ask", func() (bool, string) {
		c := r.claim(s)
		return r.atRestWith(c), rowKClaimLine(c)
	})
}

// nameSecondImplementer writes the plan in force again with one step more, after its last: the
// implementer's role under the second implementer agent's name, at the next version, as
// automatic_upgrade_live_test.go's nameSecondImplementer does. It answers that name.
func (r *rowKRun) nameSecondImplementer(s *rowKStep) claim.Agent {
	agent := claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber)
	records := record.NewStore()
	err := seedTransact(r.ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Plan(ctx, tx, r.issue, r.generation)
		if err != nil {
			return err
		}
		if stored == nil {
			return fmt.Errorf("the task has no plan at generation %d", r.generation)
		}
		task, ok := stored.TaskOf("a")
		if !ok {
			return fmt.Errorf("the plan at generation %d holds no task a", r.generation)
		}
		steps := append([]record.PlanStep(nil), stored.Steps[task.Task]...)
		at := -1
		for i, step := range steps {
			if step.Role == string(claim.RoleImplementer) {
				at = i
				break
			}
		}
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
		tasks := append([]record.PlanTask(nil), stored.Tasks...)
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

// stageSends stages S1, S3 and S2 at the round's bound (the file's header), waits for the old pod
// to be gone, and reads the transcript the session store holds then, which the new pod's launcher
// restores.
func (r *rowKRun) stageSends(s *rowKStep) {
	s1 := r.newSend("S1", "starts the turn the round's bound steps over")
	s3 := r.newSend("S3", "taken just before the kill")
	s2 := r.newSend("S2", "arrives during the stop grace")
	r.model.hold(s1.Token, s3.Token)

	rowKSleepUntil(r.bound.Add(-rowKS1Before))
	r.post(s, s1)
	s.await(90*time.Second, "S1's turn reaching the stand-in", func() (bool, string) {
		return r.model.heldOpen(s1.Token), rowKClaimLine(r.claim(s))
	})
	r.mark("S1's request is held")
	s.note("S1's turn runs: its request is held, and the daemon lists the implementer %s", rowKClaimLine(r.claim(s)))

	rowKSleepUntil(r.bound.Add(-rowKS3Before))
	r.post(s, s3)
	if s.soft(15*time.Second, "an attempt of S3 in Dispatch", func() bool { return len(rowKReadDeliveries(r.dispatch.base, s3.ID).Deliveries) > 0 }) {
		s.note("Dispatch records an attempt of S3 while S1's answer is held")
	}

	rowKSleepUntil(r.bound.Add(-rowKReleaseBefore))
	r.model.release(s1.Token)
	r.mark("S1's answer let go")
	if s.soft(time.Until(r.bound.Add(20*time.Second)), "Claude Code's take of S3 (a held request for it)", func() bool { return r.model.heldOpen(s3.Token) }) {
		r.mark("S3 is taken: its request is held")
		s.note("S1's answer went; Claude Code took S3 into the turn and its request is held, the turn running into the bound: %s", rowKClaimLine(r.claim(s)))
	}

	// Polled every 100 ms rather than at await's second: S2 is to reach the pod inside its stop
	// grace, and the old bridge sends Claude Code SIGTERM as soon as the pod's own stop reaches it.
	var read string
	if !testwait.Holds(time.Until(r.bound.Add(8*time.Minute)), 100*time.Millisecond, func() bool {
		pod, err := r.kube.CoreV1().Pods(roleProfileNamespace).Get(r.ctx, r.pod1.Name, metav1.GetOptions{})
		deleting := apierrors.IsNotFound(err) || (err == nil && (string(pod.UID) != r.pod1.UID || pod.DeletionTimestamp != nil))
		round := r.round()
		if !deleting && round.Round == "" {
			if decline := r.decline(); decline != nil && !decline.CheckedAt.Before(*r.report.Round.OpenedAt) {
				s.fail("the round ended with no replacement: its read of the workspace kept the pod (%+v), so no Send meets a replacement", *decline)
			}
		}
		read = fmt.Sprintf("pod %s, round %+v, err %v", r.pod1.Name, round, err)
		return deleting
	}) {
		s.fail("the round's replacement of the pod at its bound did not begin within 8 minutes of the bound; the last read: %s", read)
	}
	r.mark("the old pod's deletion begins")
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		postRowKSend(r.dispatch.base, s2, 2*time.Minute)
	}()
	s.note("the old pod's deletion began at %s; S2 goes now", time.Now().UTC().Format(time.RFC3339Nano))
	s.await(5*time.Minute, "the old pod gone", func() (bool, string) {
		pod, err := r.kube.CoreV1().Pods(roleProfileNamespace).Get(r.ctx, r.pod1.Name, metav1.GetOptions{})
		return apierrors.IsNotFound(err) || (err == nil && string(pod.UID) != r.pod1.UID), fmt.Sprintf("err %v", err)
	})
	r.goneAt = r.mark("the old pod is gone")
	r.model.releaseAll()
	path, restored, err := r.storedTranscript()
	if err != nil {
		s.fail("read the transcript the session store holds once the old pod is gone: %v", err)
	}
	r.transcriptPath, r.restored = path, restored
	r.report.TranscriptPath = path
	r.keep(filepath.Join("transcript", "restored.jsonl"), restored)
	<-sent
	r.sends = append(r.sends, s2)
	r.keepJSON(filepath.Join("sends", s2.Label+".json"), s2)
	s.note("S2: %s, id %s, %d attempts, first try %s", s2.Outcome, s2.ID, s2.Attempts, s2.FirstTryAt.Format(time.RFC3339Nano))
	r.report.DaemonLines = rowKDaemonLines(filepath.Join(r.evidence, "boot-"+strconv.Itoa(r.boots), "daemon.log"))
	for _, line := range r.report.DaemonLines {
		s.note("daemon: %s", line[:min(len(line), 600)])
	}
	if !strings.Contains(strings.Join(r.report.DaemonLines, "\n"), "supervise pod update replaced at the bound") {
		s.note("NOTE: the daemon wrote no `replaced at the bound` line: no turn, answer or report held the replacement when the bound let it through")
	}
	s.note("the session store holds %d bytes of %s once the old pod is gone, the transcript the new pod's launcher restores", len(restored), path)
}

// resumed waits for the implementer's launch in a new pod of the head's image and reads that its
// session is the one it had (a gate), and keeps the transcript file the new pod's launcher restored.
func (r *rowKRun) resumed(s *rowKStep) {
	s.await(20*time.Minute, "the implementer's launch in a new pod after the replacement", func() (bool, string) {
		c := r.claim(s)
		running := c.State == string(supervise.StateIdle) || c.State == string(supervise.StateReady) || c.State == string(supervise.StateWorking)
		return c.Generation > r.launch && running && c.Session != "" && c.Locator != nil && c.Locator.Sandbox != nil &&
			c.Locator.Sandbox.PodUID != r.pod1.UID, rowKClaimLine(c)
	})
	r.mark("the implementer is registered in the new pod")
	c := r.claim(s)
	r.report.SessionAfter = c.Session
	r.pod2 = r.claimPod(s, c, r.images[1])
	r.report.Pods["head"] = r.pod2
	if c.Session != r.session {
		s.fail("the implementer resumed in session %s, where it had %s", c.Session, r.session)
	}
	if out, err := r.podFile(r.pod2.Name, r.transcriptPath); err != nil {
		s.note("NOTE: read %s in the new pod: %v", r.transcriptPath, err)
	} else {
		r.newPodFile = out
		r.keep(filepath.Join("transcript", "new-pod.jsonl"), out)
	}
	s.note("the implementer resumed at launch %d in its session %s, in the pod %s (%s) of %s; the new pod's transcript holds %d bytes",
		c.Generation, c.Session, r.pod2.Name, r.pod2.UID, r.pod2.Image, len(r.newPodFile))
}

// anchorAfter sends A1 and reads that the request that carries it holds A0's turn: the resumed
// session is the conversation it was, the second half of the same-session gate.
func (r *rowKRun) anchorAfter(s *rowKStep) {
	a1 := r.anchor(s, "A1", "an anchor after the replacement")
	request, ok := r.model.newestFor(a1.Token)
	if !ok || request.History[r.sends[0].Token] == 0 {
		s.fail("the request that carries A1 (#%d) holds no turn of A0 (%s): the resumed session is not the conversation it was", request.Seq, r.sends[0].Token)
	}
	s.note("A1's request #%d holds A0's turn: the resumed session is the conversation it was", request.Seq)
}

// quiet waits, bounded, for two minutes with no new main model request while the implementer is
// at rest: what a late redelivery would break. Its running out is a finding.
func (r *rowKRun) quiet(s *rowKStep) {
	if s.soft(10*time.Minute, "two minutes with no model request and the implementer at rest", func() bool {
		return time.Since(r.model.lastMainAt()) >= 2*time.Minute && r.atRestWith(r.claim(s))
	}) {
		s.note("two minutes passed with no model request and the implementer at rest")
	}
}

// verdict reads the store's final transcript and the bridge's journal, joins every Send to what
// carried it, writes the table, and fails where a Send is lost, reached the model twice or came back
// as a card.
func (r *rowKRun) verdict(s *rowKStep) {
	rows := r.writeTable()
	var failed []string
	for _, row := range rows {
		s.note("%s: %s", row.Label, row.Verdict)
		if row.Verdict != "PASS" {
			failed = append(failed, row.Label+" "+row.Verdict)
		}
	}
	verdicts := make([]string, 0, len(rows))
	for _, row := range rows {
		verdicts = append(verdicts, "K/"+row.Label+" "+row.Verdict)
	}
	fmt.Printf("upgrade row: %s\n", strings.Join(verdicts, ", "))
	if len(failed) > 0 {
		s.fail("a person's Send is lost, reached the model twice or came back as a card across the replacement: %s", strings.Join(failed, "; "))
	}
}

// writeTable writes table.json and table.md from what the run read so far and prints the table.
func (r *rowKRun) writeTable() []rowKRow {
	var final, journal []byte
	if r.session != "" {
		if _, content, err := r.storedTranscript(); err != nil {
			r.t.Errorf("read the final transcript from the session store, so its transcript-row check cannot run: %v", err)
		} else {
			final = content
			r.keep(filepath.Join("transcript", "final.jsonl"), final)
		}
		if r.transcriptPath != "" {
			journal = r.storedFile(claudelaunch.JournalPath(filepath.Dir(filepath.Dir(filepath.Dir(r.transcriptPath))), r.session))
			r.keep(filepath.Join("transcript", "journal-final.jsonl"), journal)
		}
	}
	rows := rowKRows(r.sends, r.model.snapshot(), rowKTranscript(r.restored), rowKTranscript(r.newPodFile), rowKTranscript(final), journal, r.goneAt, r.dispatch.base)
	for _, row := range rows {
		r.keepJSON(filepath.Join("dispatch", row.Label+".json"), row.Dispatch)
	}
	r.report.Rows = rows
	r.keepJSON("table.json", map[string]any{"rows": rows, "goneAt": r.goneAt, "bound": r.bound, "timeline": r.report.Timeline})
	table := rowKTable(rows)
	r.keep("table.md", []byte(table))
	fmt.Print(table)
	r.tableWritten = true
	return rows
}

// ---- reads and acts -----------------------------------------------------------------------------

// claim is the implementer as the operator's listing shows it now, or the zero claim, which no wait
// of the driver takes as met, while the daemon lists none: the seed records the role's start, and
// the claim is listed only once the booted daemon has run that start, after the boot serves. A
// failed or retired implementer fails the step.
func (r *rowKRun) claim(s *rowKStep) api.OperatorClaim {
	for _, c := range r.d.claims() {
		if c.Token != r.implementer {
			continue
		}
		if c.State == string(supervise.StateFailed) || c.State == string(supervise.StateRetired) {
			s.fail("the implementer is %s (start failure %q; death %q)", c.State, c.LastStartFailure, c.LastDeathCause)
		}
		return c
	}
	return api.OperatorClaim{}
}

func (r *rowKRun) atRestWith(c api.OperatorClaim) bool {
	return (c.State == string(supervise.StateIdle) || c.State == string(supervise.StateReady)) && c.Pending == nil
}

func rowKClaimLine(c api.OperatorClaim) string {
	return fmt.Sprintf("state %s, launch %d, session %q, round %q", c.State, c.Generation, c.Session, c.UpdateRound)
}

// claimPod is the pod c's locator names, which must run image under gVisor.
func (r *rowKRun) claimPod(s *rowKStep, c api.OperatorClaim, image string) rowKPod {
	if c.Locator == nil || c.Locator.Sandbox == nil {
		s.fail("the implementer has no Sandbox locator: %s", rowKClaimLine(c))
	}
	pods, err := r.kube.CoreV1().Pods(roleProfileNamespace).List(r.ctx, metav1.ListOptions{})
	if err != nil {
		s.fail("list the pods: %v", err)
	}
	for _, pod := range pods.Items {
		if string(pod.UID) != c.Locator.Sandbox.PodUID {
			continue
		}
		got := rowKPod{Name: pod.Name, UID: string(pod.UID), Created: pod.CreationTimestamp.UTC(), Deleting: pod.DeletionTimestamp != nil}
		if pod.Spec.RuntimeClassName != nil {
			got.Runtime = *pod.Spec.RuntimeClassName
		}
		for _, container := range pod.Spec.Containers {
			if container.Name == runtime.IssuePodContainer {
				got.Image = container.Image
			}
		}
		for _, status := range pod.Status.ContainerStatuses {
			if status.Name == runtime.IssuePodContainer {
				got.ImageID = status.ImageID
			}
		}
		if got.Image != image || got.Runtime != "gvisor" {
			s.fail("the implementer's pod is %+v, where one of %s under gVisor is wanted", got, image)
		}
		return got
	}
	s.fail("no pod has the implementer's uid %s", c.Locator.Sandbox.PodUID)
	return rowKPod{}
}

// envoyLive is whether the run's listener lists session live.
func (r *rowKRun) envoyLive(session string) bool {
	request, err := http.NewRequest(http.MethodGet, r.tools.listener+"/v1/registry/"+url.PathEscape(session)+"?include=unresponsive", nil)
	if err != nil {
		return false
	}
	request.Header.Set("Authorization", "Bearer "+r.tools.envoyToken)
	response, err := pollClient.Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	var entry struct {
		State string `json:"state"`
	}
	return response.StatusCode == http.StatusOK && json.NewDecoder(response.Body).Decode(&entry) == nil && entry.State == "live"
}

// newSend is a Send of label to the implementer's session, with a token of its own, not yet posted.
func (r *rowKRun) newSend(label, purpose string) *rowKSend {
	token := "URK" + label + "-" + rowKHex(r.t, 5)
	return &rowKSend{Label: label, Purpose: purpose, Token: token, Session: r.session,
		Body: fmt.Sprintf("Upgrade row case K, Send %s (%s): reply with %s.", label, purpose, token)}
}

// post posts send as the person's and fails the step where Dispatch did not store it.
func (r *rowKRun) post(s *rowKStep, send *rowKSend) {
	postRowKSend(r.dispatch.base, send, time.Minute)
	r.sends = append(r.sends, send)
	r.keepJSON(filepath.Join("sends", send.Label+".json"), send)
	if send.Outcome != "stored" {
		s.fail("Dispatch did not store the Send %s: %s after %d attempts (%s)", send.Label, send.Outcome, send.Attempts, send.Last)
	}
	r.mark(send.Label + " stored")
	s.note("%s stored as %s after %d attempts: %q", send.Label, send.ID, send.Attempts, send.Body)
}

// anchor posts an ordinary Send and waits until the stand-in answered it, the implementer is at
// rest and Dispatch holds an outcome for it.
func (r *rowKRun) anchor(s *rowKStep, label, purpose string) *rowKSend {
	send := r.newSend(label, purpose)
	r.post(s, send)
	s.await(6*time.Minute, "the stand-in's answer to "+label, func() (bool, string) {
		return r.model.answered(send.Token), rowKClaimLine(r.claim(s))
	})
	s.await(3*time.Minute, "the implementer at rest after "+label, func() (bool, string) {
		c := r.claim(s)
		return r.atRestWith(c), rowKClaimLine(c)
	})
	if s.soft(time.Minute, "Dispatch's outcome for "+label, func() bool { return rowKSettled(r.dispatch.base, send.ID) }) {
		s.note("Dispatch holds an outcome for %s", label)
	}
	return send
}

// round is the implementer's update round on record.
func (r *rowKRun) round() upgradeRound {
	var round upgradeRound
	_ = r.st.Pool().QueryRow(r.ctx, `select update_round, update_reasons, update_opened_at from claims where token = $1`,
		string(r.implementer)).Scan(&round.Round, &round.Reasons, &round.OpenedAt)
	return round
}

// decline is the issue's row of idle_release_declines, which a round's keep of the pod writes.
func (r *rowKRun) decline() *upgradeDecline {
	var d upgradeDecline
	if err := r.st.Pool().QueryRow(r.ctx, `select declined_at, checked_at, role, reason, head, commits, changed, pod_uid
		from idle_release_declines where issue = $1`, r.issue).Scan(&d.DeclinedAt, &d.CheckedAt, &d.Role, &d.Reason, &d.Head, &d.Commits, &d.Changed, &d.PodUID); err != nil {
		return nil
	}
	return &d
}

// storedTranscript is the implementer's Claude Code transcript as the session store holds it now:
// the newest row whose path is a transcript of the session (claudelaunch.Transcript), read as the
// launcher restores it. The head bridge's journal is stored under the same `<session>.jsonl` name
// and is written after the transcript, so the name alone picks the journal at the end of the run.
func (r *rowKRun) storedTranscript() (string, []byte, error) {
	ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, r.sessionDSN)
	if err != nil {
		return "", nil, err
	}
	defer conn.Close(context.Background())
	suffix := "/" + r.session + ".jsonl"
	rows, err := conn.Query(ctx, `select path from public.omp_session_files where right(path, $1) = $2 order by mtime_ms desc, path`,
		len(suffix), suffix)
	if err != nil {
		return "", nil, fmt.Errorf("find the rows of %s: %w", suffix, err)
	}
	paths, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", nil, fmt.Errorf("read the rows of %s: %w", suffix, err)
	}
	for _, path := range paths {
		if session, ok := claudelaunch.Transcript(path); !ok || session != r.session {
			continue
		}
		content := r.storedFile(path)
		if content == nil {
			return path, nil, errors.New("the session store holds no content at " + path)
		}
		return path, content, nil
	}
	return "", nil, fmt.Errorf("the session store holds no Claude Code transcript among its rows of %s: %q", suffix, paths)
}

// storedFile is the session store's row at path, nil where it holds none or cannot be read.
func (r *rowKRun) storedFile(path string) []byte {
	ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
	defer cancel()
	conn, err := ompsessions.ConnectURL(ctx, r.sessionDSN)
	if err != nil {
		return nil
	}
	defer func() { _ = conn.Close(context.Background()) }()
	content, ok, err := ompsessions.Read(ctx, conn, path)
	if err != nil || !ok {
		return nil
	}
	return content
}

// podFile is path in the roles container of the pod named pod, read with the host's kubectl
// (the driver's container has none of its own).
func (r *rowKRun) podFile(pod, path string) ([]byte, error) {
	if path == "" {
		return nil, errors.New("no transcript path is known")
	}
	ctx, cancel := context.WithTimeout(r.ctx, time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, r.kubectl, "--kubeconfig", r.kubeconfig, "--context", r.kubeContext, "-n", roleProfileNamespace,
		"exec", pod, "-c", runtime.IssuePodContainer, "--", "cat", "--", path).Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return nil, fmt.Errorf("%w: %s", err, exit.Stderr)
	}
	return out, err
}

// rowKDaemonLines is every line of the daemon log at path that names the round's replacement, its
// last word's refusal or its keep of the pod.
func rowKDaemonLines(path string) []string {
	body, err := os.ReadFile(path)
	if err != nil {
		return []string{"read " + path + ": " + err.Error()}
	}
	var lines []string
	for line := range strings.Lines(string(body)) {
		if strings.Contains(line, "replaced at the bound") || strings.Contains(line, "update round is replaced") ||
			strings.Contains(line, "no longer due") || strings.Contains(line, "did not replace this issue's pod") ||
			strings.Contains(line, roundOpensLine) {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return lines
}

func rowKSleepUntil(at time.Time) {
	if wait := time.Until(at); wait > 0 {
		time.Sleep(wait)
	}
}

// keep writes body into the evidence at name; a failed write is an error of the run, not its end.
func (r *rowKRun) keep(name string, body []byte) {
	path := filepath.Join(r.evidence, name)
	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err == nil {
		err = os.WriteFile(path, body, 0o644)
	}
	if err != nil {
		r.t.Errorf("keep %s: %v", path, err)
	}
}

func (r *rowKRun) keepJSON(name string, value any) {
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		r.t.Errorf("encode %s: %v", name, err)
		return
	}
	r.keep(name, append(body, '\n'))
}

// finish writes the table where the run stopped before it, report.json, and on a failure each of
// the project's pods' metadata and status and its roles container's log.
func (r *rowKRun) finish() {
	if !r.tableWritten && len(r.sends) > 0 {
		r.writeTable()
	}
	r.keepJSON("report.json", r.report)
	if !r.t.Failed() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pods, err := r.kube.CoreV1().Pods(roleProfileNamespace).List(ctx, metav1.ListOptions{LabelSelector: "legion.dev/project=" + r.ptoken})
	if err != nil {
		r.t.Errorf("read the pods at the failure: %v", err)
		return
	}
	var metadata []map[string]any
	for _, pod := range pods.Items {
		metadata = append(metadata, map[string]any{"name": pod.Name, "uid": pod.UID, "status": pod.Status})
		logs, err := r.kube.CoreV1().Pods(roleProfileNamespace).GetLogs(pod.Name, &corev1.PodLogOptions{Container: runtime.IssuePodContainer, Timestamps: true}).DoRaw(ctx)
		if err == nil {
			r.keep(filepath.Join("failure", pod.Name+".log"), logs)
		}
	}
	r.keepJSON(filepath.Join("failure", "pods.json"), metadata)
}
