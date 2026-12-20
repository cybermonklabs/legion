//go:build e2e

// The gateway-class mark's live proof's driver (scripts/e2e/gateway-class-kind.sh, which builds it
// with `-tags e2e`, owns the throwaway kind cluster, the Postgres and the NATS server it runs
// against, and runs it once from the checkout and once from each of three scratch copies that plant
// a fault, its negative controls). It runs the script's check c-kind-mark.
//
// The daemon is the whole daemon: run, the function `legion start` calls, through this package's
// whole-daemon harness (startDaemonLoggingFor), booted from the `controller: daemon` legion.yaml
// the daemon's own loader reads (config.Load, gateway_class_kind_test.go writes it) with `runtime:
// kubernetes` on the kind cluster, so its boot runs the cluster check, the gateway-class step of
// the boot and its lane, and its Sandbox runtime makes every pod: the controller's and each
// issue's, under gVisor, from the checkout's worker image. Facts reach it only as production's do:
// Dispatch's issue.updated events on the ENVOY_NOTIFICATIONS stream of the run's own JetStream,
// which its real intake decodes and handles, and the operator's P0 bound route. What the proof
// stands in for lies outside the mark: every role's agent is a sleep stub, so no pod dials a model
// (gatewayClassKindStub, through overrides.editSandboxOptions), the boot's image probe is a stand-in
// (gatewayClassKindProbe, overrides.probe), since the cluster has no route for the agents' models
// the real one resolves, the App tokens are placeholders (gatewayClassLiveTokens), the project's
// providers Secret holds placeholders (putLiveProvidersSecret), Dispatch is this package's board
// (liveDispatch) answering every issue on a public repository (gatewayClassBoard), GitHub and the
// shared leak check are stand-ins in this process (gatewayClassGitHub), and Envoy's listener is the
// package's noticeListener.
//
// The driver watches every pod and every Sandbox of its namespace from before the boot, so a pod's
// first watch event (ADDED) is the pod as Agent Sandbox created it, and writes each event, each
// observation and the daemon's own log to its evidence directory. GATEWAY_CLASS_CONTROL names the
// negative control a driver was built as ("" for the checkout's), which picks the cases it runs
// (gatewayLiveControls) and the project it runs them for: each control runs only the case or cases
// it must fail (control (a) runs two), and prints a `FAILING OBSERVATION <case> <kind>: …` line
// where it does.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
	watchtools "k8s.io/client-go/tools/watch"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The mark as an operator reading a live object spells it: the pod template's label and its value,
// and the counter annotation beside it.
const (
	gatewayLiveLabel = "legion.dev/gateway-class"
	gatewayLiveHigh  = "high"
	gatewayLiveSeq   = "legion.dev/gateway-class-seq"
)

// gatewayLivePolicy is case 8's ValidatingAdmissionPolicy and its binding, both of this name.
const gatewayLivePolicy = "legion-gateway-class-refusal"

// gatewayLiveControls are the drivers the script builds, by GATEWAY_CLASS_CONTROL: the checkout's,
// which runs every case, its end reads and control (d); and each negative control, which runs the
// case or cases it must fail, under a project of its own. Control (a) launches with no mark and
// must fail cases 1 and 2 at each pod's first watch event; control (b)'s write of the mark on a
// started pod does nothing and must fail case 3; control (c) decides by the own priority alone and
// must fail case 4.
var gatewayLiveControls = map[string]struct {
	project string
	cases   []int
}{
	"":  {project: "GWMARK", cases: []int{1, 2, 3, 4, 5, 6, 7, 8}},
	"a": {project: "GWCTLA", cases: []int{1, 2}},
	"b": {project: "GWCTLB", cases: []int{3}},
	"c": {project: "GWCTLC", cases: []int{4}},
}

// The issues of the run, by the number of their key (<project>-<n>). case 4's two are the numbers
// of internal/intake/testdata/dispatch-resolved/resolved-only.json, whose events name ACME-13 under
// ACME-7, rewritten to the run's issues 13 and 12.
const (
	issueHolder      = 1  // case 2: the P0 root that fills the P0 bound of 1
	issueHeld        = 2  // case 2: the P0 root the bound holds, launched once the bound is lifted
	issueOwn         = 3  // case 3: the root whose own priority moves
	issueParent      = 7  // case 2's P1 root; case 8's refused write
	issueChildParent = 12 // case 4: the Dispatch parent of case 4's issue, never handed to Legion, so admission starts case 4's issue as a root of its own while Dispatch still resolves its priority through this parent
	issueChild       = 13 // case 4: the issue with no priority of its own, under issueChildParent; case 8's deleted Sandbox
	issueFirstDemote = 21 // case 5, first hold: P0 demoted to P1
	issueFirstRaise  = 22 // case 5, first hold: P1 promoted to P0
	issueLastDemote  = 23 // case 5, second hold: P0 demoted to P1
	issueLastRaise   = 24 // case 5, second hold: P1 promoted to P0
	issueSuspended   = 31 // case 6: promoted while its Sandbox is Suspended
	// boot: a P1 root of the run's repository that the store records, admitted, before the daemon
	// boots, as a root an earlier start recorded, and the board holds at the same status, priority
	// and sequence (seedBootRoot). The controller's gh directories are the owners of the
	// repositories the project's live records name (appauth.ControllerCredential over
	// repositories.liveRepositories), and the daemon replaces the controller's pod the first time it
	// serves an owner that pod lacks (sandbox's movedGhDirs, a moved address of a pod no round
	// covers). With no live record at boot, the controller's first pod would hold no directory and be
	// replaced at case 2's first issue, which the end's uid comparison reads as a changed pod. The
	// boot's listing could not give it one: it records no issue of a repository the daemon has not
	// read yet, and leaves that repository to the recovery after the boot (prepareRead).
	issueBoot = 41
)

var (
	ownP0 = liveDispatchPriority{own: new(0), resolved: new(0)}
	ownP1 = liveDispatchPriority{own: new(1), resolved: new(1)}
)

// TestTheGatewayClassMarkLive runs the cases of c-kind-mark that GATEWAY_CLASS_CONTROL picks
// against one booted daemon, each a subtest of its own, so a negative control that fails its first
// case still runs its second; the checkout's driver then reads the run's end and runs control (d).
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestTheGatewayClassMarkLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newMarkLive(t)
	if !r.check(t, "boot", r.boot) {
		t.Fatal("the daemon did not boot, so no case ran")
	}
	cases := map[int]struct {
		name string
		run  func(*testing.T)
	}{
		1: {"case-1-controller", r.caseController},
		2: {"case-2-launch", r.caseLaunch},
		3: {"case-3-own-priority", r.caseOwnPriority},
		4: {"case-4-inherited-priority", r.caseInheritedPriority},
		5: {"case-5-launch-overlapping-a-change", r.caseOverlap},
		6: {"case-6-suspended-sandbox", r.caseSuspended},
		7: {"case-7-start-of-the-daemon", r.caseRestart},
		8: {"case-8-refused-write", r.caseRefused},
	}
	for _, n := range r.cases {
		r.check(t, cases[n].name, cases[n].run)
	}
	if r.control != "" {
		return
	}
	r.check(t, "end-invariants", r.endInvariants)
	r.check(t, "control-d-replaced-pod", r.controlReplacedPod)
}

// markLive is one run of the proof: what the driver was handed, the daemon it boots and the
// stand-ins around it, the cluster's clients and the watches of its pods and Sandboxes, and what
// each case leaves for the cases and the end reads after it.
type markLive struct {
	t         *testing.T
	ctx       context.Context
	control   string
	cases     []int
	cfg       config.Config
	o         overrides
	log       *slog.Logger
	logs      *syncBuffer
	d         *daemon
	project   string
	namespace string
	evidence  string
	resolved  string
	board     *liveDispatch
	js        jetstream.JetStream
	st        *store.Store
	kube      kubernetes.Interface
	dyn       dynamic.Interface
	holds     *launchHolds
	pods      *liveEvents
	sandboxes *liveEvents
	observed  *os.File

	mu sync.Mutex
	// seq is the last Dispatch sequence of each issue's events; high is the class the record of
	// each issue the run drove holds after its last event (record.Issue.StartsNow).
	seq  map[string]int
	high map[string]bool
	// kept is the first read of each pod the run reads, by pod name, which the end compares with a
	// last read; deleted names each Sandbox whose pod the proof deleted itself, which it leaves out.
	kept    map[string]podKept
	deleted map[string]bool
	// edits are the template states the proof wrote itself (case 7), by Sandbox name, which no line
	// of the daemon's names.
	edits map[string][]string
	// controllerClaim is the controller's volume claim as case 1 read it.
	controllerClaim string
}

// newMarkLive reads what the script hands the driver, readies the stand-ins, the store, the
// stream and the watches, and writes the proof's legion.yaml and loads it as `legion start` does.
// The daemon is booted by the boot subtest.
func newMarkLive(t *testing.T) *markLive {
	t.Helper()
	env := map[string]string{}
	for _, name := range []string{"LEGION_E2E_KUBECONFIG", "LEGION_E2E_KUBE_CONTEXT", "LEGION_E2E_IMAGE", "LEGION_E2E_STREAM_HOST", "LEGION_E2E_WORK",
		"LEGION_E2E_STORE_DSN", liveNATSURLEnv, "LEGION_E2E_NAMESPACE", "LEGION_E2E_EVIDENCE", "LEGION_E2E_RESOLVED_ONLY"} {
		if env[name] = os.Getenv(name); env[name] == "" {
			t.Fatalf("%s is unset; scripts/e2e/gateway-class-kind.sh sets it", name)
		}
	}
	// The proof creates, patches and deletes Sandboxes and pods, so it runs only on a kind
	// cluster, the one its script made, and never on whatever the operator's current context is.
	if !strings.HasPrefix(env["LEGION_E2E_KUBE_CONTEXT"], "kind-") {
		t.Fatalf("LEGION_E2E_KUBE_CONTEXT %q is no kind cluster's context (kind-<name>); the proof runs only on the cluster its script creates", env["LEGION_E2E_KUBE_CONTEXT"])
	}
	control := os.Getenv("GATEWAY_CLASS_CONTROL")
	pick, ok := gatewayLiveControls[control]
	if !ok {
		t.Fatalf("GATEWAY_CLASS_CONTROL is %q, want empty for the checkout's driver, or a, b or c", control)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	t.Cleanup(cancel)
	r := &markLive{t: t, ctx: ctx, control: control, cases: pick.cases, namespace: env["LEGION_E2E_NAMESPACE"], evidence: env["LEGION_E2E_EVIDENCE"],
		resolved: env["LEGION_E2E_RESOLVED_ONLY"], logs: &syncBuffer{}, seq: map[string]int{}, high: map[string]bool{}, kept: map[string]podKept{},
		deleted: map[string]bool{}, edits: map[string][]string{}, holds: newLaunchHolds()}
	r.observed = evidenceFile(t, filepath.Join(r.evidence, "observations.txt"))
	r.note("driver %q (control %q): cases %v, namespace %s", pick.project, control, pick.cases, r.namespace)

	// The stand-ins the pods are handed listen on the container's own address on the kind
	// network: the loader refuses a loopback dispatch_url or envoy_url under runtime: kubernetes.
	host := env["LEGION_E2E_STREAM_HOST"]
	r.board = newLiveDispatch(t, pick.project)
	r.board.lists = true
	dispatchURL := serveOnHost(t, host, gatewayClassBoard{board: r.board, repo: gatewayClassKindRepository.String()})
	envoyURL := serveOnHost(t, host, newNoticeListener())
	r.js = workflowJetStream(t, env[liveNATSURLEnv])
	testnats.CreateStream(t, r.js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})

	path := writeGatewayClassKindConfig(t, filepath.Join(env["LEGION_E2E_WORK"], "daemon"), gatewayClassKindFile{
		project: pick.project, namespace: r.namespace, dsn: env["LEGION_E2E_STORE_DSN"], host: host, image: env["LEGION_E2E_IMAGE"],
		kubeconfig: env["LEGION_E2E_KUBECONFIG"], kubeContext: env["LEGION_E2E_KUBE_CONTEXT"], natsURL: env[liveNATSURLEnv],
		dispatchURL: dispatchURL, envoyURL: envoyURL, broker: kindBrokerFromEnv(t),
	})
	if body, err := os.ReadFile(path); err == nil {
		_ = os.WriteFile(filepath.Join(r.evidence, "legion.yaml"), body, 0o600)
	}
	var err error
	if r.cfg, err = config.Load(path, nil); err != nil {
		t.Fatalf("load %s as `legion start` does: %v", path, err)
	}
	if r.project, err = claim.ProjectToken(r.cfg.Project); err != nil {
		t.Fatal(err)
	}
	rc, err := kubeClient(*r.cfg.Runtime.Kubernetes)
	if err != nil {
		t.Fatal(err)
	}
	if r.kube, err = kubernetes.NewForConfig(rc); err != nil {
		t.Fatal(err)
	}
	if r.dyn, err = dynamic.NewForConfig(rc); err != nil {
		t.Fatal(err)
	}
	putLiveProvidersSecret(ctx, t, r.cfg, quietLogger())

	if r.st, err = store.Open(ctx, r.cfg.PostgresDSN); err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(r.st.Close)
	if _, err := r.st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the store: %v", err)
	}
	r.watchRows()
	t.Cleanup(r.dumpRows)
	r.pods = r.watch(t, "pod", filepath.Join(r.evidence, "pod-events.jsonl"))
	r.sandboxes = r.watch(t, "sandbox", filepath.Join(r.evidence, "sandbox-events.jsonl"))

	daemonLog := evidenceFile(t, filepath.Join(r.evidence, "daemon.log"))
	r.log = slog.New(slog.NewMultiHandler(slog.NewTextHandler(daemonLog, &slog.HandlerOptions{Level: slog.LevelDebug}),
		slog.NewJSONHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelInfo})))
	r.o = overrides{
		workflowTokens:     gatewayClassLiveTokens{idleRigAppTokens{workflowTokenRecorder: &workflowTokenRecorder{}}},
		githubAPI:          gatewayClassGitHub(t),
		editSandboxOptions: gatewayClassKindEdit(r.holds.hook("after-template"), r.holds.hook("before-running")),
		probe:              gatewayClassKindProbe,
	}
	return r
}

// check runs one of the proof's checks as a subtest between its `== name` line and its `ok name
// (<s>s)` or `FAIL name (<s>s)` line, and answers whether it passed.
func (r *markLive) check(t *testing.T, name string, body func(*testing.T)) bool {
	t.Helper()
	started := time.Now()
	fmt.Printf("== %s\n", name)
	passed := t.Run(name, body)
	verdict := "ok"
	if !passed {
		verdict = "FAIL"
	}
	fmt.Printf("%s %s (%ds)\n", verdict, name, int(time.Since(started).Seconds()))
	return passed
}

// note prints one line under the running check.
func (r *markLive) note(format string, args ...any) {
	fmt.Printf("   "+format+"\n", args...)
}

// observe prints one observation the evidence keeps, `observe <key=value>…`, and keeps it in
// observations.txt.
func (r *markLive) observe(format string, args ...any) {
	line := "   observe " + fmt.Sprintf(format, args...)
	fmt.Println(line)
	r.mu.Lock()
	_, _ = fmt.Fprintln(r.observed, time.Now().UTC().Format(time.RFC3339Nano)+line)
	r.mu.Unlock()
}

// failAt ends the case with its failing observation (failing).
func (r *markLive) failAt(t *testing.T, which, kind, format string, args ...any) {
	t.Helper()
	r.failing(t, which, kind, format, args...)
	t.FailNow()
}

// failing fails the case with its failing observation, printed and kept as the line a negative
// control's check reads (`FAILING OBSERVATION <case> <kind>: …`), and lets it go on; it answers
// the observation.
func (r *markLive) failing(t *testing.T, which, kind, format string, args ...any) string {
	t.Helper()
	msg := fmt.Sprintf(format, args...)
	line := fmt.Sprintf("   FAILING OBSERVATION %s %s: %s", which, kind, msg)
	fmt.Println(line)
	r.mu.Lock()
	_, _ = fmt.Fprintln(r.observed, time.Now().UTC().Format(time.RFC3339Nano)+line)
	r.mu.Unlock()
	t.Errorf("%s %s: %s", which, kind, msg)
	return msg
}

// key is the run's issue numbered n.
func (r *markLive) key(n int) string { return r.cfg.Project + "-" + strconv.Itoa(n) }

// sandboxOf is the name of key's issue Sandbox and of its pod.
func (r *markLive) sandboxOf(t *testing.T, key string) string {
	t.Helper()
	token, err := claim.NewToken(r.project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	return sandbox.SandboxName(token)
}

// controllerSandbox is the name of the project controller's Sandbox and of its pod.
func (r *markLive) controllerSandbox() string {
	return sandbox.SandboxName(claim.ControllerToken(r.project))
}

// boot records the boot's root (seedBootRoot), boots the whole daemon from the loaded
// configuration, waits for its first /readyz 200, requires the one count line of the boot's
// gateway-class step, which the daemon has logged by then, and requires the state to show the
// boot's root.
func (r *markLive) boot(t *testing.T) {
	key := r.seedBootRoot(t)
	r.d = startDaemonLoggingFor(r.t, t, r.cfg, r.o, r.log)
	// A launch held when the run ends is let go before the daemon's stop, which a cleanup
	// registered earlier runs after this one.
	r.t.Cleanup(r.holds.releaseAll)
	ready := r.awaitReady(t)
	ids := r.bootIDs(t)
	lines := r.logLines(t, gatewayClassBootLine)
	if len(ids) != 1 || len(lines) != 1 {
		t.Fatalf("the daemon logged boots %v and %d lines of the boot's gateway-class step, want one of each", ids, len(lines))
	}
	// A root the boot released (done) is no live record, so the controller's first pod would hold
	// no gh directory of its owner and be replaced at case 2's first issue: the boot fails here
	// instead, naming why.
	root, recorded := r.state(t).Issues[key]
	if !recorded || root.Phase != phase.Implementing || root.Slot == nil {
		t.Fatalf("the state shows %s, the P1 root of %s the store recorded before the boot, recorded %t at phase %q with a slot %t at the daemon's first /readyz 200, want it at %s in a slot",
			key, gatewayClassKindRepository, recorded, root.Phase, root.Slot != nil, phase.Implementing)
	}
	r.observe("boot=%d readyz_200=%s gateway_class_step_rows=%v step_at=%s boot_root=%s phase=%s repo=%s", ids[0], stamp(ready), lines[0].fields["rows"], stamp(lines[0].at),
		key, root.Phase, gatewayClassKindRepository)
}

// seedBootRoot records the boot's root (issueBoot) before the daemon boots: a P1 root of the run's
// repository standing at implementing on the plan and run that put it there (seedIssueAt), in the
// next free admission slot, its tree's lifecycle held by the workflow, as a root an earlier start
// of the daemon recorded and admitted. The board holds it in progress at P1 and at the record's
// sequence. The daemon's first read of the live records names the run's repository, so the
// controller's first pod holds its owner's gh directory. It answers the root's key.
func (r *markLive) seedBootRoot(t *testing.T) string {
	t.Helper()
	key := r.key(issueBoot)
	records := record.NewStore()
	repo := gatewayClassKindRepository.String()
	if err := store.Transact(r.ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Repo: repo, DefaultBranch: gatewayClassKindDefaultBranch, GitHubRepo: repo,
			Project: r.cfg.Project, Tree: key, Title: key, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
			HandedOver: true, Rank: "U", Priority: record.P1, LastDispatchSeq: 1}, phase.Implementing); err != nil {
			return err
		}
		taken, err := records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		index := 0
		for _, slot := range taken {
			index = max(index, slot.Index+1)
		}
		return records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: index, AdmittedAt: time.Now()})
	}); err != nil {
		t.Fatalf("record %s, the boot's root: %v", key, err)
	}
	if _, err := r.st.OpenTreeLifecycle(r.ctx, r.project, key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s, the boot's root: %v", key, err)
	}
	r.board.place(key, "in_progress", "", true)
	r.board.prioritize(key, ownP1)
	r.board.sequence(key, "U", 1)
	r.setClass(key, 1, false)
	return key
}

// caseController is case 1: the controller's Sandbox carries the mark when the daemon makes it,
// and its pod carries the label at its first watch event, before it runs.
func (r *markLive) caseController(t *testing.T) {
	name := r.controllerSandbox()
	made, ok := r.sandboxes.await(t, 5*time.Minute, func(e liveEvent) bool { return e.Name == name && e.Type == string(watch.Added) })
	if !ok {
		t.Fatalf("the daemon made no controller Sandbox %s within 5 minutes", name)
	}
	r.observe("case=1 sandbox=%s uid=%s made=%s template_label=%q template_counter=%s mode=%s", name, made.UID, stamp(made.At), made.Label, made.Seq, made.Mode)
	if !made.high() {
		r.failing(t, "case-1", "sandbox-made", "the controller's Sandbox %s (uid %s) was made at %s with template labels carrying %s=%q, want %q",
			name, made.UID, stamp(made.At), gatewayLiveLabel, made.Label, gatewayLiveHigh)
	}
	added, ok := r.pods.await(t, 5*time.Minute, func(e liveEvent) bool { return e.Name == name && e.Type == string(watch.Added) })
	if !ok {
		t.Fatalf("the controller's pod %s never appeared within 5 minutes", name)
	}
	r.observe("case=1 pod=%s uid=%s first_event=ADDED at=%s phase=%s running=%t label=%q counter=%s", name, added.UID, stamp(added.At), added.Phase, added.Running, added.Label, added.Seq)
	if !added.high() {
		r.failAt(t, "case-1", "first-watch-event", "the controller's pod %s (uid %s) carries %s=%q at its first watch event (ADDED, %s, phase %s), want %q",
			name, added.UID, gatewayLiveLabel, added.Label, stamp(added.At), added.Phase, gatewayLiveHigh)
	}
	if added.Running {
		t.Fatalf("the controller's pod %s already ran at its first watch event", name)
	}
	r.awaitRunning(t, name)
	claimName := sandbox.IssueClaimName(claim.ControllerToken(r.project))
	pvc, err := r.kube.CoreV1().PersistentVolumeClaims(r.namespace).Get(r.ctx, claimName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("read the controller's volume claim %s: %v", claimName, err)
	}
	r.mu.Lock()
	r.controllerClaim = string(pvc.UID)
	r.mu.Unlock()
	for _, line := range r.markLines(t, markWrittenLog, name, time.Time{}) {
		r.observe("case=1 written=%s sandbox=%s value=%v counter=%v cause=%v controller=%v", stamp(line.at), name, line.fields["value"], line.fields["counter"],
			line.fields["cause"], line.fields["controller"])
	}
	r.observe("case=1 volume_claim=%s uid=%s", claimName, pvc.UID)
}

// caseLaunch is case 2, in the order that leaves no other writer of the mark to hide a launch that
// writes none (control (a)): a P0 root fills the P0 bound of 1, so the next P0 root's record is
// committed while the bound holds it; once that record's own row has run and found no Sandbox, the
// operator lifts the bound, which admits and launches it, and its pod's first watch event carries
// the label. A P1 root's pod carries none at its first.
func (r *markLive) caseLaunch(t *testing.T) {
	holder, held, plain := r.key(issueHolder), r.key(issueHeld), r.key(issueParent)
	r.handOver(t, holder, "", ownP0)
	r.awaitAdmitted(t, holder)
	r.awaitRunning(t, r.sandboxOf(t, holder))

	sent := r.handOver(t, held, "", ownP0)
	name := r.sandboxOf(t, held)
	if !r.until(t, 2*time.Minute, func() bool { return waitsFirst(r.state(t), held) }) {
		t.Fatalf("%s did not wait first in the line at the P0 bound of 1 within 2 minutes", held)
	}
	holdLines := slices.DeleteFunc(r.logLines(t, p0HoldLine), func(line markLogLine) bool { return line.fields["issue"] != held })
	gone, ok := r.awaitLine(t, markGoneLog, name, sent, time.Minute)
	if !ok {
		t.Fatalf("no line of the daemon's says the row of %s's record ran and found no Sandbox %s within a minute of its event", held, name)
	}
	if _, err := r.dyn.Resource(controllerSweepLiveSandboxes).Namespace(r.namespace).Get(r.ctx, name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("Sandbox %s exists (read: %v) while the bound holds %s", name, err, held)
	}
	r.observe("case=2 issue=%s sandbox=%s sent=%s held_lines=%d row_ran_no_sandbox=%s found=%v", held, name, stamp(sent), len(holdLines), stamp(gone.at), gone.fields["found"])

	status, body := r.operatorPost(t, p0BoundOperatorRoute, api.OperatorP0BoundRequest{Unbounded: true, Reason: "c-kind-mark case 2: start the P0 root the bound holds"})
	if status != http.StatusOK {
		t.Fatalf("POST %s = %d %s, want 200", p0BoundOperatorRoute, status, body)
	}
	lifted := time.Now()
	added, ok := r.pods.await(t, 5*time.Minute, func(e liveEvent) bool { return e.Name == name && e.Type == string(watch.Added) })
	if !ok {
		t.Fatalf("no pod %s appeared within 5 minutes of the bound's lift", name)
	}
	r.observe("case=2 issue=%s pod=%s uid=%s bound_lifted=%s first_event=ADDED at=%s phase=%s label=%q counter=%s", held, name, added.UID, stamp(lifted), stamp(added.At),
		added.Phase, added.Label, added.Seq)
	// No other writer of the mark came between the row that found no Sandbox and the pod: no row of
	// the record was queued, so the launch's own writes alone made the template the pod took.
	if rows := r.rows(t, held, gone.at); slices.ContainsFunc(rows, func(row rowSeen) bool { return row.at.Before(added.At) }) {
		t.Errorf("a gateway_class row of %s was queued between its row that found no Sandbox (%s) and its pod's first watch event (%s): %v", held, stamp(gone.at), stamp(added.At), rows)
	}
	if !added.high() {
		r.failAt(t, "case-2", "first-watch-event", "the pod %s (uid %s) of %s, whose record resolves to P0, carries %s=%q at its first watch event (ADDED, %s), want %q",
			name, added.UID, held, gatewayLiveLabel, added.Label, stamp(added.At), gatewayLiveHigh)
	}
	r.awaitRunning(t, name)

	r.handOver(t, plain, "", ownP1)
	name = r.sandboxOf(t, plain)
	added, ok = r.pods.await(t, 5*time.Minute, func(e liveEvent) bool { return e.Name == name && e.Type == string(watch.Added) })
	if !ok {
		t.Fatalf("no pod %s appeared within 5 minutes of %s's hand-over", name, plain)
	}
	r.observe("case=2 issue=%s pod=%s uid=%s first_event=ADDED at=%s label=%q labelled=%t counter=%s", plain, name, added.UID, stamp(added.At), added.Label, added.Labelled, added.Seq)
	if added.Labelled {
		r.failAt(t, "case-2", "first-watch-event", "the pod %s (uid %s) of %s, whose record resolves to P1, carries %s=%q at its first watch event (ADDED, %s), want no label of that key",
			name, added.UID, plain, gatewayLiveLabel, added.Label, stamp(added.At))
	}
	r.awaitRunning(t, name)
}

// caseOwnPriority is case 3: on a running pod, an event that sets the issue's own priority to P0
// sets the label and the next, to P1, takes it off, each within 30 seconds of the record's
// commit; first as a Dispatch that sends no resolved_priority field, then with it.
func (r *markLive) caseOwnPriority(t *testing.T) {
	key := r.key(issueOwn)
	r.handOver(t, key, "", ownP1)
	r.awaitRunning(t, r.sandboxOf(t, key))
	for _, step := range []struct {
		what   string
		high   bool
		older  bool
		own    int
		chosen liveDispatchPriority
	}{
		{what: "own P1 to P0, no resolved_priority", high: true, older: true, own: 0},
		{what: "own P0 to P1, no resolved_priority", high: false, older: true, own: 1},
		{what: "own P1 to P0", high: true, chosen: ownP0},
		{what: "own P0 to P1", high: false, chosen: ownP1},
	} {
		var sent time.Time
		if step.older {
			sent = r.olderPriorityEvent(t, key, step.own)
		} else {
			sent = r.priorityEvent(t, key, &step.chosen, "priority", "resolved_priority")
		}
		r.measure(t, "case-3", step.what, key, step.high, sent)
	}
}

// caseInheritedPriority is case 4: a todo issue with no priority of its own, under a Dispatch
// parent never handed to Legion, runs in a pod the daemon's admission starts as a root of its own;
// the two events of resolved-only.json, captured from a real Dispatch, with their keys rewritten to
// the run's issues, resolve it to P0 from an issue above it and then to no priority, and its pod's
// label follows each within 30 seconds of the commit.
func (r *markLive) caseInheritedPriority(t *testing.T) {
	parent, child := r.key(issueChildParent), r.key(issueChild)
	r.board.place(parent, "todo", "", false)
	raw, err := os.ReadFile(r.resolved)
	if err != nil {
		t.Fatalf("read resolved-only.json: %v", err)
	}
	rewritten := strings.NewReplacer(
		`"ACME-7"`, `"`+parent+`"`,
		`"ACME-13"`, `"`+child+`"`,
		`"ACME"`, `"`+r.cfg.Project+`"`,
	).Replace(string(raw))
	var events []map[string]any
	if err := json.Unmarshal([]byte(rewritten), &events); err != nil {
		t.Fatalf("decode resolved-only.json: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("resolved-only.json holds %d events, want 2", len(events))
	}
	for i, event := range events {
		payload, _ := event["payload"].(map[string]any)
		changed, _ := payload["changed"].([]any)
		if event["issue_key"] != child || payload["parent"] != parent || payload["priority"] != nil || len(changed) == 0 {
			t.Fatalf("resolved-only.json event %d is of %v under %v at own priority %v, want an event of %s under %s with no own priority", i+1, event["issue_key"], payload["parent"], payload["priority"], child, parent)
		}
		for _, field := range changed {
			if field != "resolved_priority" && field != "priority_from" {
				t.Fatalf("resolved-only.json event %d changes %v, want resolved_priority and priority_from alone", i+1, changed)
			}
		}
	}

	r.handOver(t, child, parent, liveDispatchPriority{})
	name := r.sandboxOf(t, child)
	r.awaitRunningWithin(t, name, 6*time.Minute, func() string {
		issue := r.state(t).Issues[child]
		return fmt.Sprintf("the state shows %s at phase %s with slot %v and waiting line %+v", child, issue.Phase, issue.Slot, issue.WaitingLine)
	})
	for i, step := range []struct {
		what  string
		high  bool
		board liveDispatchPriority
	}{
		{what: "resolved P0 from OTHER-5", high: true, board: liveDispatchPriority{resolved: new(0), from: "OTHER-5"}},
		{what: "resolved to no priority", high: false, board: liveDispatchPriority{}},
	} {
		seq := int(events[i]["seq"].(float64))
		r.board.prioritize(child, step.board)
		r.board.sequence(child, "U", int64(seq))
		r.setClass(child, seq, step.high)
		sent := r.publish(t, child, events[i])
		r.measure(t, "case-4", step.what, child, step.high, sent)
	}
}

// caseOverlap is case 5: four launches, each held at one of the launch's two holds while a change
// of its issue's record commits. Held before step 2's last read (LaunchAfterTemplate), the pod is
// created with the changed mark, as its first watch event shows; held after it
// (LaunchBeforeRunning) and released only once the change's own row has logged its run, the pod
// carries the changed mark within 30 seconds of the commit, and the launch logs no read of the
// record after the hold. The four run at once, each on an issue of its own.
func (r *markLive) caseOverlap(t *testing.T) {
	for _, launch := range []struct {
		name, point string
		n           int
		from, to    liveDispatchPriority
		high        bool
	}{
		{"first-hold-p0-to-p1", "after-template", issueFirstDemote, ownP0, ownP1, false},
		{"first-hold-p1-to-p0", "after-template", issueFirstRaise, ownP1, ownP0, true},
		{"second-hold-p0-to-p1", "before-running", issueLastDemote, ownP0, ownP1, false},
		{"second-hold-p1-to-p0", "before-running", issueLastRaise, ownP1, ownP0, true},
	} {
		t.Run(launch.name, func(t *testing.T) {
			t.Parallel()
			key := r.key(launch.n)
			name := r.sandboxOf(t, key)
			hold := r.holds.arm(launch.point, key)
			defer hold.release()
			r.handOver(t, key, "", launch.from)
			var reached markHeld
			select {
			case reached = <-hold.reached:
			case <-time.After(5 * time.Minute):
				t.Fatalf("the launch of %s never reached its %s hold within 5 minutes", key, launch.point)
			}
			before := r.sandbox(t, name)
			r.observe("case=5 launch=%s issue=%s held=%s at=%s sandbox_uid=%s mode=%s template_label=%q template_counter=%s", launch.name, key, launch.point,
				stamp(reached.at), reached.target.SandboxUID, before.Mode, before.Label, before.Seq)
			if before.Mode != "Suspended" {
				t.Fatalf("Sandbox %s is %s at the launch's %s hold, want Suspended", name, before.Mode, launch.point)
			}
			sent := r.priorityEvent(t, key, &launch.to, "priority", "resolved_priority")
			row, ok := r.awaitRow(t, key, sent)
			if !ok {
				t.Fatalf("no gateway_class row of %s was queued within 30 seconds of its change, sent at %s", key, stamp(sent))
			}
			var ran markLogLine
			if launch.point == "before-running" {
				if ran, ok = r.awaitRowRun(t, name, row.at, launch.high); !ok {
					t.Fatalf("the daemon's log shows no run of %s's change's row (its write of %s, or its line that the template already carries the mark) within 30 seconds of its commit at %s",
						key, gatewayLiveValue(launch.high), stamp(row.at))
				}
			}
			released := time.Now()
			hold.release()
			added, ok := r.pods.await(t, 5*time.Minute, func(e liveEvent) bool { return e.Name == name && e.Type == string(watch.Added) })
			if !ok {
				t.Fatalf("no pod %s appeared within 5 minutes of the release of its launch", name)
			}
			r.observe("case=5 launch=%s issue=%s pod=%s uid=%s sent=%s committed=%s row_ran=%s released=%s first_event=ADDED at=%s label=%q counter=%s", launch.name, key, name, added.UID,
				stamp(sent), stamp(row.at), stamp(ran.at), stamp(released), stamp(added.At), added.Label, added.Seq)
			if launch.point == "after-template" {
				if !added.wants(launch.high) {
					r.failAt(t, "case-5", "first-watch-event", "the pod %s (uid %s) of %s, whose change to %s committed at %s while its launch was held before step 2's last read, carries %s=%q at its first watch event (ADDED, %s)",
						name, added.UID, key, gatewayLiveValue(launch.high), stamp(row.at), gatewayLiveLabel, added.Label, stamp(added.At))
				}
				r.awaitRunning(t, name)
				return
			}
			labelled, ok := r.pods.await(t, time.Until(row.at.Add(markBound)), func(e liveEvent) bool {
				return e.Name == name && e.UID == added.UID && e.wants(launch.high) && !e.At.After(row.at.Add(markBound))
			})
			if !ok {
				r.failAt(t, "case-5", "within-30s", "the pod %s (uid %s) of %s, whose change to %s committed at %s after its launch's last read, does not carry it by %s",
					name, added.UID, key, gatewayLiveValue(launch.high), stamp(row.at), stamp(row.at.Add(markBound)))
			}
			// The launch reads the record no more after its last pass: no line of a write of the
			// mark, nor of a read that found nothing to write, names its Sandbox after the release.
			time.Sleep(liveSettle)
			late := slices.Concat(r.markLines(t, markWrittenLog, name, released), r.markLines(t, markUnneededPrefix, name, released))
			if len(late) != 0 {
				t.Errorf("the daemon's log names Sandbox %s in %d lines of the mark after the launch's release at %s, a read of the record by the launch after its hold: %v",
					name, len(late), stamp(released), late)
			}
			r.observe("case=5 launch=%s issue=%s labelled=%s commit_to_label=%s mark_lines_after_release=%d", launch.name, key, stamp(labelled.At), labelled.At.Sub(row.at).Round(time.Millisecond), len(late))
			r.awaitRunning(t, name)
		})
	}
}

// caseSuspended is case 6: while an issue's Sandbox is Suspended, between its launch's template
// and the launch's passes (LaunchAfterTemplate holds the launch there), a promotion to P0 writes
// the template and starts no pod; once the launch goes on, its pod's first watch event carries the
// label.
func (r *markLive) caseSuspended(t *testing.T) {
	key := r.key(issueSuspended)
	name := r.sandboxOf(t, key)
	hold := r.holds.arm("after-template", key)
	r.handOver(t, key, "", ownP1)
	var reached markHeld
	select {
	case reached = <-hold.reached:
	case <-time.After(5 * time.Minute):
		t.Fatalf("the launch of %s never reached its hold within 5 minutes", key)
	}
	defer hold.release()
	before := r.sandbox(t, name)
	if before.Mode != "Suspended" || before.Labelled {
		t.Fatalf("Sandbox %s is %s with label %q at the hold, want Suspended with none", name, before.Mode, before.Label)
	}
	sent := r.priorityEvent(t, key, &ownP0, "priority", "resolved_priority")
	row, ok := r.awaitRow(t, key, sent)
	if !ok {
		t.Fatalf("no gateway_class row of %s was queued within 30 seconds of its promotion", key)
	}
	written, ok := r.awaitWritten(t, name, row.at, true, markBound)
	if !ok {
		t.Fatalf("the daemon's log shows no write of %s on Suspended Sandbox %s within 30 seconds of the commit at %s", gatewayLiveHigh, name, stamp(row.at))
	}
	time.Sleep(liveSettle)
	after := r.sandbox(t, name)
	_, err := r.kube.CoreV1().Pods(r.namespace).Get(r.ctx, name, metav1.GetOptions{})
	if !apierrors.IsNotFound(err) || slices.ContainsFunc(r.pods.all(), func(e liveEvent) bool { return e.Name == name }) {
		t.Fatalf("a pod %s exists (read: %v) after the promotion of %s, whose Sandbox was Suspended", name, err, key)
	}
	r.observe("case=6 issue=%s sandbox=%s uid=%s sent=%s committed=%s written=%s mode=%s template_label=%q template_counter=%s pods=none", key, name, reached.target.SandboxUID,
		stamp(sent), stamp(row.at), stamp(written.at), after.Mode, after.Label, after.Seq)
	if after.Mode != "Suspended" || !after.high() {
		t.Fatalf("Sandbox %s is %s with template label %q after the promotion, want Suspended carrying %q", name, after.Mode, after.Label, gatewayLiveHigh)
	}
	hold.release()
	added, ok := r.pods.await(t, 5*time.Minute, func(e liveEvent) bool { return e.Name == name && e.Type == string(watch.Added) })
	if !ok {
		t.Fatalf("no pod %s appeared within 5 minutes of the launch going on", name)
	}
	r.observe("case=6 issue=%s pod=%s uid=%s first_event=ADDED at=%s label=%q counter=%s", key, name, added.UID, stamp(added.At), added.Label, added.Seq)
	if !added.high() {
		r.failAt(t, "case-6", "first-watch-event", "the pod %s (uid %s) of %s carries %s=%q at its first watch event (ADDED, %s), want %q",
			name, added.UID, key, gatewayLiveLabel, added.Label, stamp(added.At), gatewayLiveHigh)
	}
	r.awaitRunning(t, name)
}

// Missing counters model templates from a release before gateway-class marking; the P1 template
// separately exercises repair of a stale high label.
func (r *markLive) caseRestart(t *testing.T) {
	p0, p1 := r.sandboxOf(t, r.key(issueHolder)), r.sandboxOf(t, r.key(issueOwn))
	controller := r.controllerSandbox()
	for _, name := range []string{p0, p1, controller} {
		if _, kept := r.keptOf(name); !kept {
			t.Fatalf("case 7 reads the pods cases 1 to 3 started, and %s is none of them", name)
		}
	}
	if !r.classOf(r.key(issueHolder)) || r.classOf(r.key(issueOwn)) {
		t.Fatalf("case 7 wants %s at P0 and %s at P1", r.key(issueHolder), r.key(issueOwn))
	}
	stopped := r.stopDaemon(t)
	path := "/spec/podTemplate/metadata/labels/" + strings.ReplaceAll(gatewayLiveLabel, "/", "~1")
	counterPath := "/spec/podTemplate/metadata/annotations/" + strings.ReplaceAll(gatewayLiveSeq, "/", "~1")
	for _, edit := range []struct {
		name string
		ops  string
	}{
		{p0, `[{"op":"remove","path":"` + path + `"},{"op":"remove","path":"` + counterPath + `"}]`},
		{controller, `[{"op":"remove","path":"` + path + `"},{"op":"remove","path":"` + counterPath + `"}]`},
		{p1, `[{"op":"add","path":"` + path + `","value":"high"}]`},
	} {
		before := r.sandbox(t, edit.name)
		patched, err := r.dyn.Resource(controllerSweepLiveSandboxes).Namespace(r.namespace).Patch(r.ctx, edit.name, types.JSONPatchType, []byte(edit.ops), metav1.PatchOptions{})
		if err != nil {
			t.Fatalf("patch Sandbox %s's template as an earlier release left it: %v", edit.name, err)
		}
		after := sandboxEvent(watch.Modified, patched)
		if edit.name != p1 {
			_, counted, err := unstructured.NestedString(patched.Object, "spec", "podTemplate", "metadata", "annotations", gatewayLiveSeq)
			if err != nil || after.Labelled || counted {
				t.Fatalf("case 7 wants Sandbox %s's template without the label or counter before restart: label present %t, counter present %t, read error %v",
					edit.name, after.Labelled, counted, err)
			}
			r.observe("case=7 counterless sandbox=%s uid=%s label_present=%t counter_present=%t", edit.name, after.UID, after.Labelled, counted)
		}
		r.mu.Lock()
		r.edits[edit.name] = append(r.edits[edit.name], after.markState())
		r.mu.Unlock()
		r.observe("case=7 edit sandbox=%s before_label=%q before_counter=%s after_label=%q after_counter=%s", edit.name, before.Label, before.Seq, after.Label, after.Seq)
	}
	for _, edit := range []struct {
		name string
		high bool
	}{{p0, false}, {controller, false}, {p1, true}} {
		pod, _ := r.keptOf(edit.name)
		if _, ok := r.pods.await(t, time.Minute, func(e liveEvent) bool {
			return e.Name == edit.name && e.UID == pod.podUID && e.At.After(stopped) && e.wants(edit.high)
		}); !ok {
			t.Fatalf("Agent Sandbox did not copy the edited template label onto pod %s within a minute", edit.name)
		}
	}
	restarted := time.Now()
	r.d = startDaemonLoggingFor(r.t, t, r.cfg, r.o, r.log)
	r.t.Cleanup(r.holds.releaseAll)
	ready := r.awaitReady(t)
	ids := r.bootIDs(t)
	lines := r.logLines(t, gatewayClassBootLine)
	if len(ids) != 2 || len(lines) != 2 {
		t.Fatalf("the daemon logged boots %v and %d lines of the boot's gateway-class step after its restart, want two of each", ids, len(lines))
	}
	r.observe("case=7 restarted=%s readyz_200=%s boots=%v gateway_class_step_rows=%v", stamp(restarted), stamp(ready), ids, lines[1].fields["rows"])
	bound := ready.Add(markRestartBound)
	for _, want := range []struct {
		name string
		high bool
	}{{p0, true}, {controller, true}, {p1, false}} {
		pod, _ := r.keptOf(want.name)
		right, ok := r.pods.await(t, time.Until(bound), func(e liveEvent) bool {
			return e.Name == want.name && e.UID == pod.podUID && e.At.After(restarted) && e.wants(want.high) && !e.At.After(bound)
		})
		if !ok {
			r.failAt(t, "case-7", "within-2m", "pod %s (uid %s) does not carry %s by %s, two minutes after the restarted daemon's first /readyz 200 at %s",
				want.name, pod.podUID, gatewayLiveValue(want.high), stamp(bound), stamp(ready))
		}
		written, _ := r.awaitWritten(t, want.name, restarted, want.high, 0)
		r.observe("case=7 pod=%s uid=%s wants=%s written=%s labelled=%s from_readyz=%s", want.name, pod.podUID, gatewayLiveValue(want.high), stamp(written.at), stamp(right.At),
			right.At.Sub(ready).Round(time.Millisecond))
	}
}

// caseRefused is case 8: while a ValidatingAdmissionPolicy of the run refuses each Sandbox patch
// that changes the label, a promotion leaves the pod unlabelled and the daemon's log names
// Kubernetes' answer; a demotion and a second promotion follow; the Sandbox of another issue whose
// write was refused is deleted, and the daemon stops that write naming the Sandbox gone; and once
// the policy goes, the first pod carries the label within 30 seconds, with one line for the write
// that landed.
func (r *markLive) caseRefused(t *testing.T) {
	key, other := r.key(issueParent), r.key(issueChild)
	name, otherName := r.sandboxOf(t, key), r.sandboxOf(t, other)
	for _, sandboxName := range []string{name, otherName} {
		if _, kept := r.keptOf(sandboxName); !kept {
			t.Fatalf("case 8 reads the pods cases 2 and 4 started, and %s is none of them", sandboxName)
		}
	}
	policyAt := r.installPolicy(t, name)
	r.t.Cleanup(func() { r.removePolicy(nil) })

	refused := func(what, issue, sandboxName string, change liveDispatchPriority) time.Time {
		sent := r.priorityEvent(t, issue, &change, "priority", "resolved_priority")
		row, ok := r.awaitRow(t, issue, sent)
		if !ok {
			t.Fatalf("%s: no gateway_class row of %s was queued within 30 seconds", what, issue)
		}
		line, ok := r.awaitLine(t, markRefusedLog, sandboxName, row.at, markBound)
		if !ok {
			t.Fatalf("%s: no line of the daemon's names Kubernetes' refusal of the write on %s within 30 seconds of the commit at %s", what, sandboxName, stamp(row.at))
		}
		answer, _ := line.fields["answer"].(string)
		if !strings.Contains(answer, "ValidatingAdmissionPolicy") {
			t.Fatalf("%s: the daemon's refusal line names %q, not the ValidatingAdmissionPolicy's answer", what, answer)
		}
		r.observe("case=8 %s issue=%s sandbox=%s sent=%s committed=%s refused=%s code=%v answer=%q", what, issue, sandboxName, stamp(sent), stamp(row.at), stamp(line.at), line.fields["code"], answer)
		return row.at
	}
	refused("promotion", key, name, ownP0)
	r.unlabelledFor(t, name, liveSettle)
	sent := r.priorityEvent(t, key, &ownP1, "priority", "resolved_priority")
	if row, ok := r.awaitRow(t, key, sent); ok {
		time.Sleep(liveSettle)
		r.observe("case=8 demotion issue=%s committed=%s lines=%d", key, stamp(row.at),
			len(slices.Concat(r.markLines(t, markWrittenLog, name, row.at), r.markLines(t, markRefusedLog, name, row.at), r.markLines(t, markUnneededPrefix, name, row.at))))
	}
	refused("second promotion", key, name, ownP0)
	r.unlabelledFor(t, name, liveSettle)

	refused("promotion of the issue whose Sandbox goes", other, otherName, ownP0)
	doomed := r.sandbox(t, otherName)
	r.mu.Lock()
	r.deleted[otherName] = true
	r.mu.Unlock()
	deleting := time.Now()
	if err := r.dyn.Resource(controllerSweepLiveSandboxes).Namespace(r.namespace).Delete(r.ctx, otherName, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("delete Sandbox %s: %v", otherName, err)
	}
	gone, ok := r.until2(t, markBound, func() (markLogLine, bool) {
		for _, line := range r.markLines(t, markGoneLog, otherName, deleting) {
			if line.fields["uid"] == doomed.UID {
				return line, true
			}
		}
		return markLogLine{}, false
	})
	if !ok {
		t.Fatalf("no line of the daemon's names Sandbox %s (uid %s) gone within 30 seconds of its delete at %s", otherName, doomed.UID, stamp(deleting))
	}
	time.Sleep(3 * liveSettle)
	after := slices.DeleteFunc(r.markLines(t, markRefusedLog, otherName, gone.at), func(line markLogLine) bool { return line.fields["uid"] != doomed.UID })
	if len(after) != 0 {
		t.Fatalf("the daemon went on writing Sandbox %s (uid %s) after it named it gone at %s: %v", otherName, doomed.UID, stamp(gone.at), after)
	}
	r.observe("case=8 deleted sandbox=%s uid=%s deleting=%s gone=%s found=%v refusals_after=0", otherName, doomed.UID, stamp(deleting), stamp(gone.at), gone.fields["found"])

	removed := r.removePolicy(t)
	pod, _ := r.keptOf(name)
	labelledBy := removed.Add(markBound)
	labelled, ok := r.pods.await(t, time.Until(labelledBy), func(e liveEvent) bool {
		return e.Name == name && e.UID == pod.podUID && e.At.After(removed) && e.high() && !e.At.After(labelledBy)
	})
	if !ok {
		r.failAt(t, "case-8", "within-30s", "pod %s (uid %s) does not carry %s by %s, 30 seconds after the policy's removal", name, pod.podUID, gatewayLiveHigh, stamp(removed.Add(markBound)))
	}
	time.Sleep(liveSettle)
	landed := slices.DeleteFunc(r.markLines(t, markWrittenLog, name, policyAt), func(line markLogLine) bool { return line.fields["value"] != gatewayLiveHigh })
	if len(landed) != 1 {
		t.Fatalf("the daemon's log holds %d lines of a write of %s on %s since the policy stood, want one, for the write that landed: %v", len(landed), gatewayLiveHigh, name, landed)
	}
	r.observe("case=8 removed=%s written=%s labelled=%s removal_to_label=%s counter=%v cause=%v", stamp(removed), stamp(landed[0].at), stamp(labelled.At),
		labelled.At.Sub(removed).Round(time.Millisecond), landed[0].fields["counter"], landed[0].fields["cause"])
}

// endInvariants reads the run's end, before control (d): every pod the proof read and did not
// delete keeps its Sandbox's uid, its own uid, and each container's restarts and start, and the
// controller's volume claim its uid; the store holds no update round and the daemon's log no line
// of one; nothing the daemon made but the controller's pod and the pods of P0 issues carries the
// label; and every line of a write of the mark names its Sandbox, its target, the value, the
// counter and the cause, and matches a mark the Sandbox's template took, as every label the
// daemon put on or took off a template has its line.
func (r *markLive) endInvariants(t *testing.T) {
	r.mu.Lock()
	kept := keptInOrder(r.kept)
	deleted := maps.Clone(r.deleted)
	claimUID := r.controllerClaim
	r.mu.Unlock()
	for _, first := range kept {
		if deleted[first.name] {
			r.observe("end pod=%s left out: the proof deleted its Sandbox", first.name)
			continue
		}
		last, err := r.read(t, first.name)
		if err != nil {
			t.Errorf("read pod %s: %v", first.name, err)
			continue
		}
		if changed := first.differences(last); len(changed) != 0 {
			t.Errorf("pod %s changed between its first read at %s and its last at %s: %s", first.name, stamp(first.readAt), stamp(last.readAt), strings.Join(changed, "; "))
		}
		r.observe("end pod=%s sandbox_uid=%s pod_uid=%s containers=%s unchanged_since=%s", last.name, last.sandboxUID, last.podUID, last.containersShown(), stamp(first.readAt))
	}
	if claimUID != "" {
		claimName := sandbox.IssueClaimName(claim.ControllerToken(r.project))
		pvc, err := r.kube.CoreV1().PersistentVolumeClaims(r.namespace).Get(r.ctx, claimName, metav1.GetOptions{})
		if err != nil || string(pvc.UID) != claimUID {
			t.Errorf("the controller's volume claim %s is %v (read: %v), want uid %s", claimName, pvc.GetUID(), err, claimUID)
		}
		r.observe("end volume_claim=%s uid=%s unchanged", claimName, claimUID)
	}

	rounds, err := r.st.Pool().Query(r.ctx, `select token, update_round from claims where update_round <> ''`)
	if err != nil {
		t.Fatalf("read the claims' update rounds: %v", err)
	}
	var open []string
	for rounds.Next() {
		var token, round string
		if err := rounds.Scan(&token, &round); err != nil {
			t.Fatal(err)
		}
		open = append(open, token+" "+round)
	}
	rounds.Close()
	roundLines := slices.DeleteFunc(loggedLines(t, r.logs.String(), "update round"), func(line map[string]any) bool {
		msg, _ := line["msg"].(string)
		return !strings.Contains(strings.ToLower(msg), "update round")
	})
	if len(open) != 0 || len(roundLines) != 0 {
		t.Errorf("the store records update rounds %v and the daemon's log %d lines of one: %v", open, len(roundLines), roundLines)
	}
	r.observe("end update_rounds=%d update_round_lines=%d", len(open), len(roundLines))

	r.labelOnlyWhereDue(t)
	r.writesHaveTheirLines(t)
	if body, err := json.MarshalIndent(r.state(t), "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(r.evidence, "state-end.json"), body, 0o600)
	}
}

// controlReplacedPod is control (d): the proof deletes a P0 issue's pod; the uid comparison of the
// end reads it as a new pod, and the pod Agent Sandbox makes again from the template carries the
// label at its first watch event, so neither a replaced pod nor a mark written on a pod alone can
// pass.
func (r *markLive) controlReplacedPod(t *testing.T) {
	name := r.sandboxOf(t, r.key(issueHolder))
	first, kept := r.keptOf(name)
	if !kept {
		t.Fatalf("control (d) deletes the pod case 2 started, and the run kept no read of %s", name)
	}
	r.mu.Lock()
	r.deleted[name] = true
	r.mu.Unlock()
	deleting := time.Now()
	if err := r.kube.CoreV1().Pods(r.namespace).Delete(r.ctx, name, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("delete pod %s: %v", name, err)
	}
	added, ok := r.pods.await(t, 5*time.Minute, func(e liveEvent) bool {
		return e.Name == name && e.Type == string(watch.Added) && e.UID != first.podUID && e.At.After(deleting)
	})
	if !ok {
		t.Fatalf("Agent Sandbox made no new pod %s within 5 minutes of the delete", name)
	}
	r.awaitRunning(t, name)
	last, err := r.read(t, name)
	if err != nil {
		t.Fatal(err)
	}
	changed := first.differences(last)
	r.observe("control=d pod=%s old_uid=%s new_uid=%s first_event=ADDED at=%s label=%q counter=%s comparison=%q", name, first.podUID, added.UID, stamp(added.At), added.Label, added.Seq,
		strings.Join(changed, "; "))
	if !slices.ContainsFunc(changed, func(change string) bool { return strings.HasPrefix(change, "pod uid ") }) {
		t.Fatalf("the uid comparison reads the replaced pod %s as kept: %v", name, changed)
	}
	if !added.high() {
		t.Fatalf("the pod %s Agent Sandbox made again (uid %s) carries %s=%q at its first watch event, want %q", name, added.UID, gatewayLiveLabel, added.Label, gatewayLiveHigh)
	}
}

// labelOnlyWhereDue holds every object the daemon made in the namespace to the mark's one place:
// no Sandbox's own labels, no volume claim template, no claim and no Secret carry the key, and
// the only pods that carry it are the controller's and those of issues the record resolves to P0
// now, as the run's events left them and as the state shows them.
func (r *markLive) labelOnlyWhereDue(t *testing.T) {
	sandboxes, err := r.dyn.Resource(controllerSweepLiveSandboxes).Namespace(r.namespace).List(r.ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatalf("list the Sandboxes: %v", err)
	}
	for _, s := range sandboxes.Items {
		if _, own := s.GetLabels()[gatewayLiveLabel]; own {
			t.Errorf("Sandbox %s carries %s among its own labels", s.GetName(), gatewayLiveLabel)
		}
		templates, _, _ := unstructured.NestedSlice(s.Object, "spec", "volumeClaimTemplates")
		for _, template := range templates {
			labels, _, _ := unstructured.NestedStringMap(template.(map[string]any), "metadata", "labels")
			if _, carried := labels[gatewayLiveLabel]; carried {
				t.Errorf("a volume claim template of Sandbox %s carries %s", s.GetName(), gatewayLiveLabel)
			}
		}
	}
	claims, err := r.kube.CoreV1().PersistentVolumeClaims(r.namespace).List(r.ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatalf("list the volume claims: %v", err)
	}
	for _, pvc := range claims.Items {
		if _, carried := pvc.Labels[gatewayLiveLabel]; carried {
			t.Errorf("volume claim %s carries %s", pvc.Name, gatewayLiveLabel)
		}
	}
	secrets, err := r.kube.CoreV1().Secrets(r.namespace).List(r.ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatalf("list the Secrets: %v", err)
	}
	for _, secret := range secrets.Items {
		if _, carried := secret.Labels[gatewayLiveLabel]; carried {
			t.Errorf("Secret %s carries %s", secret.Name, gatewayLiveLabel)
		}
	}
	due := map[string]string{r.controllerSandbox(): "the controller"}
	state := r.state(t)
	r.mu.Lock()
	classes := maps.Clone(r.high)
	r.mu.Unlock()
	for _, key := range slices.Sorted(maps.Keys(classes)) {
		high, issue := classes[key], state.Issues[key]
		resolved := priorityText(issue.ResolvedPriority)
		if high {
			due[r.sandboxOf(t, key)] = key
		}
		r.observe("end issue=%s record_high=%t state_own=%s state_resolved=%s", key, high, priorityText(issue.Priority), resolved)
		if high && priorityText(issue.Priority) != "P0" && resolved != "P0" {
			t.Errorf("the run's events left %s at P0, and the state gives it own %s, resolved %s", key, priorityText(issue.Priority), resolved)
		}
	}
	pods, err := r.kube.CoreV1().Pods(r.namespace).List(r.ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatalf("list the pods: %v", err)
	}
	carriers := 0
	for _, pod := range pods.Items {
		label, carried := pod.Labels[gatewayLiveLabel]
		whose, isDue := due[pod.Name]
		switch {
		case carried && !isDue:
			t.Errorf("pod %s carries %s=%q, and it is neither the controller's nor a P0 issue's", pod.Name, gatewayLiveLabel, label)
		case isDue && pod.DeletionTimestamp == nil && (!carried || label != gatewayLiveHigh):
			t.Errorf("pod %s, %s's, carries %s=%q (labelled %t), want %q", pod.Name, whose, gatewayLiveLabel, label, carried, gatewayLiveHigh)
		}
		if carried {
			carriers++
		}
	}
	r.observe("end objects sandboxes=%d claims=%d secrets=%d pods=%d labelled_pods=%d due=%d", len(sandboxes.Items), len(claims.Items), len(secrets.Items), len(pods.Items), carriers, len(due))
}

// writesHaveTheirLines holds the daemon's lines of a write of the mark to the Sandboxes' templates
// the watch saw: each line names its Sandbox, the issue or the controller, the value, the counter
// and the cause, and the Sandbox's template took that value at that counter; and each change of a
// template's label, the creation of a Sandbox carrying it among them, that the proof did not make
// itself (case 7's edits) has a line of the daemon's naming that Sandbox, value and counter.
func (r *markLive) writesHaveTheirLines(t *testing.T) {
	written := r.logLines(t, markWrittenLog)
	events := r.sandboxes.all()
	for _, line := range written {
		name, _ := line.fields["sandbox"].(string)
		value, _ := line.fields["value"].(string)
		counter, _ := line.fields["counter"].(string)
		_, issue := line.fields["issue"].(string)
		controller, _ := line.fields["controller"].(bool)
		cause, _ := line.fields["cause"].(string)
		if name == "" || value == "" || counter == "" || cause == "" || (!issue && !controller) {
			t.Errorf("a line of a write of the mark lacks its Sandbox, value, counter, cause, or issue or controller: %v", line.fields)
			continue
		}
		// A write by rule (b) says its counter removed: the template then carries none.
		if counter == "removed" {
			counter = ""
		}
		state := markStateOf(value == gatewayLiveHigh, counter)
		if !slices.ContainsFunc(events, func(e liveEvent) bool { return e.Name == name && e.markState() == state }) {
			t.Errorf("the daemon logged a write of %s at counter %s on Sandbox %s at %s, and the watch never saw its template carry it", value, counter, name, stamp(line.at))
		}
	}
	r.mu.Lock()
	edits := maps.Clone(r.edits)
	r.mu.Unlock()
	previous := map[string]liveEvent{}
	transitions := 0
	for _, e := range events {
		if e.Type == "LISTED" || e.Type == string(watch.Deleted) {
			previous[e.UID] = e
			continue
		}
		before, seen := previous[e.UID]
		previous[e.UID] = e
		if (seen && before.Labelled == e.Labelled && before.Label == e.Label) || (!seen && !e.Labelled) {
			continue
		}
		transitions++
		if slices.Contains(edits[e.Name], e.markState()) {
			continue
		}
		value := "removed"
		if e.high() {
			value = gatewayLiveHigh
		}
		counter := e.Seq
		if counter == "" {
			// A write by rule (b) took the counter off with the label: its line says removed.
			counter = "removed"
		}
		if !slices.ContainsFunc(written, func(line markLogLine) bool {
			return line.fields["sandbox"] == e.Name && line.fields["value"] == value && line.fields["counter"] == counter
		}) {
			t.Errorf("Sandbox %s's template took %s=%q at counter %s at %s, and no line of the daemon's names that write", e.Name, gatewayLiveLabel, e.Label, e.Seq, stamp(e.At))
		}
	}
	r.observe("end written_lines=%d template_label_changes=%d proof_edits=%d", len(written), transitions, len(edits))
}

// measure waits for the gateway_class row a change of key's record queued in the commit after sent,
// then for the label of key's pod to agree with high, and fails the case where 30 seconds pass from
// the commit to the label on the pod; it prints the event's send, the record's commit, the daemon's
// write and the label's arrival on the pod.
func (r *markLive) measure(t *testing.T, which, what, key string, high bool, sent time.Time) {
	t.Helper()
	name := r.sandboxOf(t, key)
	pod, kept := r.keptOf(name)
	if !kept {
		t.Fatalf("%s: the run read no running pod %s of %s", which, name, key)
	}
	row, ok := r.awaitRow(t, key, sent)
	if !ok {
		t.Fatalf("%s %s: no gateway_class row of %s was queued within 30 seconds of its event, sent at %s; the state gives it own %s, resolved %s", which, what, key, stamp(sent),
			priorityText(r.state(t).Issues[key].Priority), priorityText(r.state(t).Issues[key].ResolvedPriority))
	}
	labelled, ok := r.pods.await(t, time.Until(row.at.Add(markBound)), func(e liveEvent) bool {
		return e.Name == name && e.UID == pod.podUID && !e.At.Before(row.at) && e.wants(high) && !e.At.After(row.at.Add(markBound))
	})
	written, wrote := r.awaitWritten(t, name, row.at, high, 5*time.Second)
	if !ok {
		last, _ := r.pods.last(name)
		template := r.sandbox(t, name)
		r.failAt(t, which, "within-30s", "%s: pod %s (uid %s) of %s does not carry %s by %s, 30 seconds after the record's commit at %s (event sent %s); its last watch event at %s carries %s=%q counter %s, its template %s=%q counter %s; the daemon's write: %v",
			what, name, pod.podUID, key, gatewayLiveValue(high), stamp(row.at.Add(markBound)), stamp(row.at), stamp(sent), stamp(last.At), gatewayLiveLabel, last.Label, last.Seq,
			gatewayLiveLabel, template.Label, template.Seq, r.linesShown(t, name, row.at))
	}
	if !wrote {
		t.Errorf("%s %s: the pod %s carries %s, and no line of the daemon's names its write", which, what, name, gatewayLiveValue(high))
	}
	r.observe("case=%s change=%q issue=%s sandbox=%s pod_uid=%s sent=%s committed=%s written=%s counter=%v labelled=%s commit_to_label=%s", strings.TrimPrefix(which, "case-"), what, key, name,
		pod.podUID, stamp(sent), stamp(row.at), stamp(written.at), written.fields["counter"], stamp(labelled.At), labelled.At.Sub(row.at).Round(time.Millisecond))
}

// handOver is a person handing key to Legion as a root of its own, or a child of parent, at
// priority: the board shows it todo with Legion's label, and Dispatch's issue.updated of that
// move, at sequence 2, goes out on the stream; the daemon admits it and launches its architect. It
// answers the moment the event went out.
func (r *markLive) handOver(t *testing.T, key, parent string, priority liveDispatchPriority) time.Time {
	t.Helper()
	r.board.place(key, "todo", parent, true)
	r.board.prioritize(key, priority)
	r.board.sequence(key, "U", 2)
	at := time.Now().UTC().Format(time.RFC3339Nano)
	var parentKey any
	ancestors := []string{}
	if parent != "" {
		parentKey, ancestors = parent, []string{parent}
	}
	number, _ := strconv.Atoi(strings.TrimPrefix(key, r.cfg.Project+"-"))
	issue := map[string]any{
		"key": key, "title": key, "number": number, "project": r.cfg.Project, "parent": parentKey, "ancestors": ancestors,
		"status": "todo", "changed": []string{"status", "labels"}, "rank": "U", "labels": liveDispatchLabels(true),
		"claim": nil, "blocked_by": []string{}, "last_seq": 2, "resolved_repo": gatewayClassKindRepository.String(), "closed_at": nil,
		"created_at": at, "updated_at": at,
	}
	maps.Copy(issue, priority.fields())
	r.setClass(key, 2, resolvesToP0(priority))
	sent := r.publish(t, key, issueUpdatedEvent(r.cfg.Project, key, 2, issue, at))
	r.observe("handed_over issue=%s parent=%q priority=%s sent=%s", key, parent, priorityShown(priority), stamp(sent))
	return sent
}

// priorityEvent publishes Dispatch's issue.updated of key at its next sequence, the issue as the
// board holds it, at priority, its `changed` naming changed, and answers the moment it went out.
func (r *markLive) priorityEvent(t *testing.T, key string, priority *liveDispatchPriority, changed ...string) time.Time {
	t.Helper()
	seq, stored, eventID := r.storeNextEvent(key, priority, func(body map[string]any) {}, changed...)
	high := false
	if priority != nil {
		high = resolvesToP0(*priority)
	}
	r.setClass(key, seq, high)
	sent := r.publishStored(t, key, stored, eventID)
	shown := "none of the three keys"
	if priority != nil {
		shown = priorityShown(*priority)
	}
	r.observe("event issue=%s seq=%d priority=%s changed=%v sent=%s", key, seq, shown, changed, stamp(sent))
	return sent
}

// olderPriorityEvent publishes the issue.updated of key at its next sequence in the form a
// Dispatch that sends no resolved_priority gives it: own priority own, and no resolved_priority
// or priority_from, the board answering a read of key with none of the three keys.
func (r *markLive) olderPriorityEvent(t *testing.T, key string, own int) time.Time {
	t.Helper()
	seq, stored, eventID := r.storeNextEvent(key, nil, func(body map[string]any) { body["priority"] = own }, "priority")
	r.setClass(key, seq, own == 0)
	sent := r.publishStored(t, key, stored, eventID)
	r.observe("event issue=%s seq=%d priority=own:P%d,no-resolved_priority changed=[priority] sent=%s", key, seq, own, stamp(sent))
	return sent
}

// storeNextEvent makes and stores key's next issue.updated on the board in one step
// (liveDispatch.storeIssueUpdateNext): at the next sequence, as Dispatch numbers each event of an
// issue after the one before it, whoever wrote it, 2 for an issue the run has sent no event of, as
// a Dispatch issue's first event after its creation is, else one past the run's last, and in each
// case past the newest the board answers, which the daemon's own status writes and posts move on
// (appendEvent); the issue as the board then holds it at priority, edited by edit, in the run's
// repository, its `changed` naming changed. An event numbered at or below the board's newest would
// read as one the daemon had already read where a catch-up after case 7's restart took the board's
// sequence for the issue's. It answers the sequence, the stored event and its envelope id.
func (r *markLive) storeNextEvent(key string, priority *liveDispatchPriority, edit func(body map[string]any), changed ...string) (int, json.RawMessage, string) {
	r.mu.Lock()
	own := r.seq[key] + 1
	if r.seq[key] == 0 {
		own = 2
	}
	r.mu.Unlock()
	seq, stored, eventID := r.board.storeIssueUpdateNext(key, int64(own), priority, func(seq int64, body map[string]any) map[string]any {
		at := time.Now().UTC().Format(time.RFC3339Nano)
		payload := priorityBody(body, int(seq), at, changed...)
		edit(payload)
		payload["resolved_repo"] = gatewayClassKindRepository.String()
		return issueUpdatedEvent(r.cfg.Project, key, int(seq), payload, at)
	})
	return int(seq), stored, eventID
}

// publish puts Dispatch's event of key on the stream the daemon consumes, once the board stores it
// under its next global id (liveDispatch.storeNext), and answers the moment it was sent
// (publishStored).
func (r *markLive) publish(t *testing.T, key string, event map[string]any) time.Time {
	t.Helper()
	stored, eventID := r.board.storeNext(event)
	return r.publishStored(t, key, stored, eventID)
}

// publishStored puts the event of key the board stored as stored under eventID on the stream the
// daemon consumes, under the event id dispatch-<id> that the daemon reads it back by, and answers
// the moment it was sent.
func (r *markLive) publishStored(t *testing.T, key string, stored json.RawMessage, eventID string) time.Time {
	t.Helper()
	subject := "notifications.dispatch.issue." + key + ".issue.updated"
	envelope, err := json.Marshal(map[string]any{
		"event_id": eventID, "source": "dispatch", "source_event_id": eventID, "topic": subject, "dedupe_key": eventID,
		"issued_at": time.Now().UnixMilli(), "payload_summary": subject, "payload": string(stored), "trace_id": eventID,
	})
	if err != nil {
		t.Fatalf("encode the %s envelope: %v", subject, err)
	}
	ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
	defer cancel()
	sent := time.Now()
	if _, err := r.js.Publish(ctx, subject, envelope); err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}
	return sent
}

// setClass keeps that key's record is at seq and resolves to P0 where high is.
func (r *markLive) setClass(key string, seq int, high bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq[key], r.high[key] = seq, high
}

// classOf is the class the run's last event of key left its record at.
func (r *markLive) classOf(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.high[key]
}

// resolvesToP0 is whether priority resolves to P0: the resolved priority Dispatch sends.
func resolvesToP0(priority liveDispatchPriority) bool {
	return priority.resolved != nil && *priority.resolved == 0
}

// priorityShown is priority as the observations print it.
func priorityShown(priority liveDispatchPriority) string {
	level := func(p *int) string {
		if p == nil {
			return "none"
		}
		return "P" + strconv.Itoa(*p)
	}
	return fmt.Sprintf("own:%s,resolved:%s,from:%q", level(priority.own), level(priority.resolved), priority.from)
}

// awaitAdmitted waits until the state shows key holding an admission slot.
func (r *markLive) awaitAdmitted(t *testing.T, key string) {
	t.Helper()
	if !r.until(t, 2*time.Minute, func() bool { return holdsSlot(r.state(t), key) }) {
		t.Fatalf("%s holds no admission slot within 2 minutes of its hand-over", key)
	}
}

// awaitRunning waits until pod name runs, every container of it running, and answers the read,
// kept as the pod's first read where it is the run's first of the pod.
func (r *markLive) awaitRunning(t *testing.T, name string) podKept {
	t.Helper()
	return r.awaitRunningWithin(t, name, 5*time.Minute, nil)
}

// awaitRunningWithin is awaitRunning bounded by limit, whose failure prints why, where why is set.
func (r *markLive) awaitRunningWithin(t *testing.T, name string, limit time.Duration, why func() string) podKept {
	t.Helper()
	var read podKept
	var err error
	if !r.until(t, limit, func() bool {
		read, err = r.read(t, name)
		return err == nil && read.running
	}) {
		said := ""
		if why != nil {
			said = "; " + why()
		}
		t.Fatalf("pod %s does not run within %s (last read %+v, %v)%s", name, limit, read, err, said)
	}
	r.mu.Lock()
	if _, kept := r.kept[name]; !kept {
		r.kept[name] = read
	}
	r.mu.Unlock()
	r.observe("pod=%s running pod_uid=%s sandbox_uid=%s containers=%s", name, read.podUID, read.sandboxUID, read.containersShown())
	return read
}

// keptOf is the first read of pod name the run kept.
func (r *markLive) keptOf(name string) (podKept, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	pod, kept := r.kept[name]
	return pod, kept
}

// awaitReady waits for the daemon's first /readyz 200 and answers when it came.
func (r *markLive) awaitReady(t *testing.T) time.Time {
	t.Helper()
	client := &http.Client{Timeout: 5 * time.Second}
	var ready time.Time
	if !r.until(t, 10*time.Minute, func() bool {
		response, err := client.Get(r.base() + "/readyz")
		if err != nil {
			return false
		}
		response.Body.Close()
		ready = time.Now()
		return response.StatusCode == http.StatusOK
	}) {
		t.Fatal("the daemon never answered /readyz 200 within 10 minutes")
	}
	return ready
}

// stopDaemon stops the running daemon as a signal stops `legion start` and waits for its run to
// return, failing t, the running case, where it does not; it answers when the run returned.
func (r *markLive) stopDaemon(t *testing.T) time.Time {
	t.Helper()
	d := r.d
	if d.stopped.Swap(true) {
		t.Fatal("the daemon was already stopped")
	}
	d.transport.CloseIdleConnections()
	d.cancel()
	select {
	case err := <-d.done:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(3 * time.Minute):
		t.Fatal("the daemon's run did not return within 3 minutes of its stop")
	}
	stopped := time.Now()
	r.observe("case=7 daemon_stopped=%s", stamp(stopped))
	return stopped
}

// base is the daemon's API as the driver reaches it.
func (r *markLive) base() string { return "http://127.0.0.1:" + strconv.Itoa(r.cfg.Port) }

// state is GET /legion/v1/state now, presenting the operator's bearer as every state read needs.
func (r *markLive) state(t *testing.T) api.State {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second}
	response, err := operatorGet(context.Background(), client, r.base()+"/legion/v1/state")
	if err != nil {
		t.Fatalf("GET /legion/v1/state: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("GET /legion/v1/state = %d %s (%v)", response.StatusCode, body, err)
	}
	var state api.State
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state: %v", err)
	}
	return state
}

// operatorPost sends one operator request, under the operator's bearer.
func (r *markLive) operatorPost(t *testing.T, path string, body any) (int, []byte) {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(r.ctx, http.MethodPost, r.base()+path, strings.NewReader(string(encoded)))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	request.Header.Set("Content-Type", "application/json")
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	return response.StatusCode, answer
}

// until polls cond every half second for limit and answers whether it held.
func (r *markLive) until(t *testing.T, limit time.Duration, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		if cond() {
			return true
		}
		if !time.Now().Before(deadline) || r.ctx.Err() != nil {
			return false
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// until2 is until for a read that answers what it found.
func (r *markLive) until2(t *testing.T, limit time.Duration, read func() (markLogLine, bool)) (markLogLine, bool) {
	t.Helper()
	var found markLogLine
	held := r.until(t, limit, func() bool {
		var ok bool
		found, ok = read()
		return ok
	})
	return found, held
}

// markLogLine is one line of the daemon's JSON log: when it was written, its message and its fields.
type markLogLine struct {
	at     time.Time
	msg    string
	fields map[string]any
}

// String is the line as a failure names it.
func (l markLogLine) String() string {
	return fmt.Sprintf("%s %q %v", stamp(l.at), l.msg, l.fields)
}

// logLines is every line of the daemon's log whose message starts with prefix.
func (r *markLive) logLines(t *testing.T, prefix string) []markLogLine {
	t.Helper()
	var lines []markLogLine
	for _, entry := range loggedMessages(t, r.logs.String(), prefix) {
		text, _ := entry["time"].(string)
		at, _ := time.Parse(time.RFC3339Nano, text)
		msg, _ := entry["msg"].(string)
		lines = append(lines, markLogLine{at: at, msg: msg, fields: entry})
	}
	return lines
}

// markLines is every line of the daemon's log whose message starts with prefix, naming Sandbox
// name, written at since or later.
func (r *markLive) markLines(t *testing.T, prefix, name string, since time.Time) []markLogLine {
	t.Helper()
	return slices.DeleteFunc(r.logLines(t, prefix), func(line markLogLine) bool { return line.fields["sandbox"] != name || line.at.Before(since) })
}

// linesShown is every line of the mark naming Sandbox name since since, for a failure to print.
func (r *markLive) linesShown(t *testing.T, name string, since time.Time) []markLogLine {
	t.Helper()
	return slices.DeleteFunc(r.logLines(t, "sandbox runtime: "), func(line markLogLine) bool { return line.fields["sandbox"] != name || line.at.Before(since) })
}

// awaitLine waits, for limit, for the first line whose message starts with prefix naming Sandbox
// name at since or later.
func (r *markLive) awaitLine(t *testing.T, prefix, name string, since time.Time, limit time.Duration) (markLogLine, bool) {
	t.Helper()
	return r.until2(t, limit, func() (markLogLine, bool) {
		lines := r.markLines(t, prefix, name, since)
		if len(lines) == 0 {
			return markLogLine{}, false
		}
		return lines[0], true
	})
}

// awaitWritten waits, for limit, for the daemon's line of a write of the mark that leaves high on
// Sandbox name at since or later; with no limit it reads the log once.
func (r *markLive) awaitWritten(t *testing.T, name string, since time.Time, high bool, limit time.Duration) (markLogLine, bool) {
	t.Helper()
	return r.until2(t, limit, func() (markLogLine, bool) {
		for _, line := range r.markLines(t, markWrittenLog, name, since) {
			if line.fields["value"] == gatewayLiveValue(high) {
				return line, true
			}
		}
		return markLogLine{}, false
	})
}

// awaitRowRun waits, for 30 seconds, for the line of the run of a change's row on Sandbox name
// committed at committed: its write of high, or its line that the template already carries the
// mark the record needs (the Sandbox runtime's WriteGatewayClass).
func (r *markLive) awaitRowRun(t *testing.T, name string, committed time.Time, high bool) (markLogLine, bool) {
	t.Helper()
	return r.until2(t, markBound, func() (markLogLine, bool) {
		if line, ok := r.awaitWritten(t, name, committed, high, 0); ok {
			return line, true
		}
		if lines := r.markLines(t, markUnneededPrefix, name, committed); len(lines) != 0 {
			return lines[0], true
		}
		return markLogLine{}, false
	})
}

// bootIDs is the boot id of every boot the daemon's log says started, in order.
func (r *markLive) bootIDs(t *testing.T) []int64 {
	t.Helper()
	var ids []int64
	for _, line := range r.logLines(t, "legion daemon started") {
		if id, ok := line.fields["boot"].(float64); ok {
			ids = append(ids, int64(id))
		}
	}
	return ids
}

// gatewayLiveValue is the value a line of a write of the mark names for a class.
func gatewayLiveValue(high bool) string {
	if high {
		return gatewayLiveHigh
	}
	return "removed"
}

// watchRows has the store keep the moment each gateway_class row was inserted, in the transaction
// that commits it, so a mark's bound is read from the commit of the change that queued its row
// (awaitRow): the row is inserted in that transaction, so its moment is the commit's or just before
// it, and a bound read from it is never shorter than one read from the commit. The database is the
// run's own.
func (r *markLive) watchRows() {
	r.t.Helper()
	if _, err := r.st.Pool().Exec(r.ctx, `
		create table gateway_rows_seen (issue text not null, payload jsonb not null, at timestamptz not null default clock_timestamp());
		create function gateway_rows_seen() returns trigger language plpgsql as $$
		begin
			if new.kind = 'gateway_class' then
				insert into gateway_rows_seen (issue, payload) values (new.issue, new.payload);
			end if;
			return new;
		end $$;
		create trigger gateway_rows_seen after insert on outbox for each row execute function gateway_rows_seen();`); err != nil {
		r.t.Fatalf("record the gateway_class rows' inserts: %v", err)
	}
}

// rowSeen is one gateway_class row's insert: when, and the Sandbox uid it names ("" for a change's
// own row, which names none).
type rowSeen struct {
	at  time.Time
	uid string
}

// rows is every change's own gateway_class row of key inserted at since or later, in order.
func (r *markLive) rows(t *testing.T, key string, since time.Time) []rowSeen {
	t.Helper()
	found, err := r.st.Pool().Query(r.ctx, `select at, coalesce(payload->>'sandboxUid', '') from gateway_rows_seen
		where payload->>'issue' = $1 and coalesce(payload->>'sandboxUid', '') = '' and at >= $2 order by at`, key, since)
	if err != nil {
		t.Fatalf("read the gateway_class rows of %s: %v", key, err)
	}
	defer found.Close()
	var rows []rowSeen
	for found.Next() {
		var row rowSeen
		if err := found.Scan(&row.at, &row.uid); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	return rows
}

// awaitRow waits, for 30 seconds, for the first change's own row of key inserted at sent or later.
func (r *markLive) awaitRow(t *testing.T, key string, sent time.Time) (rowSeen, bool) {
	t.Helper()
	var row rowSeen
	held := r.until(t, markBound, func() bool {
		rows := r.rows(t, key, sent)
		if len(rows) == 0 {
			return false
		}
		row = rows[0]
		return true
	})
	return row, held
}

// dumpRows writes every gateway_class row the run saw to the evidence, at the end.
func (r *markLive) dumpRows() {
	found, err := r.st.Pool().Query(context.Background(), `select at, issue, payload::text from gateway_rows_seen order by at`)
	if err != nil {
		return
	}
	defer found.Close()
	var b strings.Builder
	for found.Next() {
		var at time.Time
		var issue, payload string
		if found.Scan(&at, &issue, &payload) == nil {
			fmt.Fprintf(&b, "%s\t%s\t%s\n", stamp(at), issue, payload)
		}
	}
	_ = os.WriteFile(filepath.Join(r.evidence, "gateway-rows.tsv"), []byte(b.String()), 0o600)
}

// installPolicy installs case 8's ValidatingAdmissionPolicy and its binding, the CEL of
// sandbox-patch-answers-kind.sh's, which refuse every Sandbox update that changes the template's
// gateway-class label in the run's namespace, and answers once a dry run of such a change of
// Sandbox name is refused, which shows the policy in force.
func (r *markLive) installPolicy(t *testing.T, name string) time.Time {
	t.Helper()
	label := func(object string) string {
		return fmt.Sprintf("has(%[1]s.spec.podTemplate) && has(%[1]s.spec.podTemplate.metadata) && has(%[1]s.spec.podTemplate.metadata.labels) && '%[2]s' in %[1]s.spec.podTemplate.metadata.labels ? %[1]s.spec.podTemplate.metadata.labels['%[2]s'] : ''",
			object, gatewayLiveLabel)
	}
	fail := admissionv1.Fail
	policies := r.kube.AdmissionregistrationV1()
	if _, err := policies.ValidatingAdmissionPolicies().Create(r.ctx, &admissionv1.ValidatingAdmissionPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: gatewayLivePolicy},
		Spec: admissionv1.ValidatingAdmissionPolicySpec{
			FailurePolicy: &fail,
			MatchConstraints: &admissionv1.MatchResources{ResourceRules: []admissionv1.NamedRuleWithOperations{{RuleWithOperations: admissionv1.RuleWithOperations{
				Operations: []admissionv1.OperationType{admissionv1.Update},
				Rule:       admissionv1.Rule{APIGroups: []string{"agents.x-k8s.io"}, APIVersions: []string{"*"}, Resources: []string{"sandboxes"}},
			}}}},
			Variables:   []admissionv1.Variable{{Name: "before", Expression: label("oldObject")}, {Name: "after", Expression: label("object")}},
			Validations: []admissionv1.Validation{{Expression: "variables.after == variables.before", Message: "the pod template's legion.dev/gateway-class label may not change"}},
		},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create the ValidatingAdmissionPolicy %s: %v", gatewayLivePolicy, err)
	}
	if _, err := policies.ValidatingAdmissionPolicyBindings().Create(r.ctx, &admissionv1.ValidatingAdmissionPolicyBinding{
		ObjectMeta: metav1.ObjectMeta{Name: gatewayLivePolicy},
		Spec: admissionv1.ValidatingAdmissionPolicyBindingSpec{
			PolicyName: gatewayLivePolicy, ValidationActions: []admissionv1.ValidationAction{admissionv1.Deny},
			MatchResources: &admissionv1.MatchResources{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": r.namespace}}},
		},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create the ValidatingAdmissionPolicyBinding %s: %v", gatewayLivePolicy, err)
	}
	path := "/spec/podTemplate/metadata/labels/" + strings.ReplaceAll(gatewayLiveLabel, "/", "~1")
	probe := []byte(`[{"op":"add","path":"` + path + `","value":"probe"}]`)
	var answer error
	if !r.until(t, time.Minute, func() bool {
		_, answer = r.dyn.Resource(controllerSweepLiveSandboxes).Namespace(r.namespace).Patch(r.ctx, name, types.JSONPatchType, probe, metav1.PatchOptions{DryRun: []string{metav1.DryRunAll}})
		return answer != nil && strings.Contains(answer.Error(), "ValidatingAdmissionPolicy")
	}) {
		t.Fatalf("the policy refused no dry run of a change of Sandbox %s's label within a minute: the last answered %v", name, answer)
	}
	inForce := time.Now()
	r.observe("case=8 policy=%s in_force=%s dry_run_answer=%q", gatewayLivePolicy, stamp(inForce), answer.Error())
	return inForce
}

// removePolicy deletes case 8's binding and then its policy, and answers the moment before the
// binding's delete went out: the binding's delete alone can let a patch through, so case 8's clock
// starts there, and a slow delete of the policy does not stretch it. It prints when each delete
// returned. A nil t, the run's cleanup, ignores what it cannot delete.
func (r *markLive) removePolicy(t *testing.T) time.Time {
	policies := r.kube.AdmissionregistrationV1()
	ctx := context.Background()
	removing := time.Now()
	errBinding := policies.ValidatingAdmissionPolicyBindings().Delete(ctx, gatewayLivePolicy, metav1.DeleteOptions{})
	bindingGone := time.Now()
	errPolicy := policies.ValidatingAdmissionPolicies().Delete(ctx, gatewayLivePolicy, metav1.DeleteOptions{})
	policyGone := time.Now()
	if t != nil {
		if err := errors.Join(errBinding, errPolicy); err != nil {
			t.Fatalf("delete the policy %s and its binding: %v", gatewayLivePolicy, err)
		}
		r.observe("case=8 policy=%s removing=%s binding_deleted=%s policy_deleted=%s", gatewayLivePolicy, stamp(removing), stamp(bindingGone), stamp(policyGone))
	}
	return removing
}

// unlabelledFor holds pod name to no label of the key for d: no event of it from the start of the
// wait carries one, and the last event it ever had carries none.
func (r *markLive) unlabelledFor(t *testing.T, name string, d time.Duration) {
	t.Helper()
	pod, _ := r.keptOf(name)
	since := time.Now()
	time.Sleep(d)
	if seen, ok := r.pods.await(t, 0, func(e liveEvent) bool {
		return e.Name == name && e.UID == pod.podUID && !e.At.Before(since) && e.Labelled
	}); ok {
		t.Fatalf("pod %s (uid %s) carried %s=%q at %s while the policy refuses every change of it", name, pod.podUID, gatewayLiveLabel, seen.Label, stamp(seen.At))
	}
	if last, ok := r.pods.last(name); ok && last.Labelled {
		t.Fatalf("pod %s (uid %s) carries %s=%q at %s while the policy refuses every change of it", name, pod.podUID, gatewayLiveLabel, last.Label, stamp(last.At))
	}
	r.observe("case=8 pod=%s uid=%s unlabelled_from=%s to=%s", name, pod.podUID, stamp(since), stamp(time.Now()))
}

// sandbox is Sandbox name as the API server holds it now, as its watch event would show it.
func (r *markLive) sandbox(t *testing.T, name string) liveEvent {
	t.Helper()
	s, err := r.dyn.Resource(controllerSweepLiveSandboxes).Namespace(r.namespace).Get(r.ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("read Sandbox %s: %v", name, err)
	}
	return sandboxEvent("READ", s)
}

// podKept is one read of a pod and its Sandbox: their uids and each container's restarts and
// start, which the end compares with a later read.
type podKept struct {
	name, podUID, sandboxUID string
	running                  bool
	containers               map[string]containerKept
	readAt                   time.Time
}

// containerKept is one container's restart count and its running start, "" where it runs none.
type containerKept struct {
	restarts  int32
	startedAt string
}

// read reads pod name and its Sandbox from the API server.
func (r *markLive) read(t *testing.T, name string) (podKept, error) {
	t.Helper()
	pod, err := r.kube.CoreV1().Pods(r.namespace).Get(r.ctx, name, metav1.GetOptions{})
	if err != nil {
		return podKept{}, err
	}
	s, err := r.dyn.Resource(controllerSweepLiveSandboxes).Namespace(r.namespace).Get(r.ctx, name, metav1.GetOptions{})
	if err != nil {
		return podKept{}, err
	}
	read := podKept{name: name, podUID: string(pod.UID), sandboxUID: string(s.GetUID()), containers: map[string]containerKept{}, readAt: time.Now(),
		running: pod.Status.Phase == corev1.PodRunning && pod.DeletionTimestamp == nil && len(pod.Status.ContainerStatuses) > 0}
	for _, c := range pod.Status.ContainerStatuses {
		kept := containerKept{restarts: c.RestartCount}
		if c.State.Running != nil {
			kept.startedAt = c.State.Running.StartedAt.UTC().Format(time.RFC3339)
		} else {
			read.running = false
		}
		read.containers[c.Name] = kept
	}
	return read, nil
}

// differences is what changed from p, a first read, to later, a later read of the same pod name.
func (p podKept) differences(later podKept) []string {
	var changed []string
	if p.sandboxUID != later.sandboxUID {
		changed = append(changed, fmt.Sprintf("sandbox uid %s to %s", p.sandboxUID, later.sandboxUID))
	}
	if p.podUID != later.podUID {
		changed = append(changed, fmt.Sprintf("pod uid %s to %s", p.podUID, later.podUID))
	}
	for name, first := range p.containers {
		last, ok := later.containers[name]
		switch {
		case !ok:
			changed = append(changed, "container "+name+" gone")
		case first.restarts != last.restarts:
			changed = append(changed, fmt.Sprintf("container %s restarts %d to %d", name, first.restarts, last.restarts))
		case first.startedAt != last.startedAt:
			changed = append(changed, fmt.Sprintf("container %s started at %s, then at %s", name, first.startedAt, last.startedAt))
		}
	}
	return changed
}

// containersShown is each container's restarts and start, as the observations print them.
func (p podKept) containersShown() string {
	var shown []string
	for _, name := range slices.Sorted(maps.Keys(p.containers)) {
		c := p.containers[name]
		shown = append(shown, fmt.Sprintf("%s:restarts=%d:startedAt=%s", name, c.restarts, c.startedAt))
	}
	return strings.Join(shown, ",")
}

// keptInOrder is the values of kept in name order.
func keptInOrder(kept map[string]podKept) []podKept {
	var pods []podKept
	for _, name := range slices.Sorted(maps.Keys(kept)) {
		pods = append(pods, kept[name])
	}
	return pods
}

// liveEvent is one watch event of a pod or a Sandbox of the namespace, as received: its type, the
// object's name, uid and resourceVersion, the mark its labels and annotations carry (a pod's own,
// or a Sandbox's pod template's), a pod's phase and whether every container of it runs, a
// Sandbox's operatingMode and whether its own labels carry the key, and whether it is being
// deleted. LISTED is an object the watch's first list held.
type liveEvent struct {
	At          time.Time `json:"at"`
	Type        string    `json:"type"`
	Name        string    `json:"name"`
	UID         string    `json:"uid"`
	RV          string    `json:"resourceVersion"`
	Labelled    bool      `json:"labelled"`
	Label       string    `json:"label,omitempty"`
	Seq         string    `json:"seq,omitempty"`
	Phase       string    `json:"phase,omitempty"`
	Running     bool      `json:"running,omitempty"`
	Mode        string    `json:"mode,omitempty"`
	OwnLabelled bool      `json:"ownLabelled,omitempty"`
	Deleting    bool      `json:"deleting,omitempty"`
}

// high is whether the object carries the mark: the label with the value high.
func (e liveEvent) high() bool { return e.Labelled && e.Label == gatewayLiveHigh }

// wants is whether the object carries what class high asks for: the label high, or none of the key.
func (e liveEvent) wants(high bool) bool {
	if high {
		return e.high()
	}
	return !e.Labelled
}

// markState is the label and counter the object carries, as one comparable word.
func (e liveEvent) markState() string { return markStateOf(e.high(), e.Seq) }

// markStateOf is markState of a label (high or none) and a counter.
func markStateOf(high bool, seq string) string { return fmt.Sprintf("%t@%s", high, seq) }

// podEvent is the watch event typ of pod.
func podEvent(typ string, pod *corev1.Pod) liveEvent {
	label, labelled := pod.Labels[gatewayLiveLabel]
	running := pod.Status.Phase == corev1.PodRunning && len(pod.Status.ContainerStatuses) > 0
	for _, c := range pod.Status.ContainerStatuses {
		if c.State.Running == nil {
			running = false
		}
	}
	return liveEvent{At: time.Now(), Type: typ, Name: pod.Name, UID: string(pod.UID), RV: pod.ResourceVersion, Labelled: labelled, Label: label,
		Seq: pod.Annotations[gatewayLiveSeq], Phase: string(pod.Status.Phase), Running: running, Deleting: pod.DeletionTimestamp != nil}
}

// sandboxEvent is the watch event typ of Sandbox s.
func sandboxEvent(typ watch.EventType, s *unstructured.Unstructured) liveEvent {
	labels, _, _ := unstructured.NestedStringMap(s.Object, "spec", "podTemplate", "metadata", "labels")
	annotations, _, _ := unstructured.NestedStringMap(s.Object, "spec", "podTemplate", "metadata", "annotations")
	mode, _, _ := unstructured.NestedString(s.Object, "spec", "operatingMode")
	label, labelled := labels[gatewayLiveLabel]
	_, own := s.GetLabels()[gatewayLiveLabel]
	return liveEvent{At: time.Now(), Type: string(typ), Name: s.GetName(), UID: string(s.GetUID()), RV: s.GetResourceVersion(), Labelled: labelled, Label: label,
		Seq: annotations[gatewayLiveSeq], Mode: mode, OwnLabelled: own, Deleting: s.GetDeletionTimestamp() != nil}
}

// liveEvents is every event one watch received, in order, each also written to the evidence.
type liveEvents struct {
	mu     sync.Mutex
	events []liveEvent
	file   *os.File
	added  chan struct{}
}

// add keeps e and wakes every wait.
func (l *liveEvents) add(e liveEvent) {
	l.mu.Lock()
	l.events = append(l.events, e)
	if encoded, err := json.Marshal(e); err == nil {
		_, _ = l.file.Write(append(encoded, '\n'))
	}
	close(l.added)
	l.added = make(chan struct{})
	l.mu.Unlock()
}

// all is every event received so far.
func (l *liveEvents) all() []liveEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

// last is the latest event of the object named name.
func (l *liveEvents) last(name string) (liveEvent, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.events) - 1; i >= 0; i-- {
		if l.events[i].Name == name {
			return l.events[i], true
		}
	}
	return liveEvent{}, false
}

// await waits, for limit, for the first event received that match holds of, and answers it.
func (l *liveEvents) await(t *testing.T, limit time.Duration, match func(liveEvent) bool) (liveEvent, bool) {
	t.Helper()
	deadline := time.After(max(limit, 0))
	for {
		l.mu.Lock()
		added := l.added
		for _, e := range l.events {
			if match(e) {
				l.mu.Unlock()
				return e, true
			}
		}
		l.mu.Unlock()
		select {
		case <-added:
		case <-deadline:
			return liveEvent{}, false
		}
	}
}

// watch starts the watch of every pod (kind "pod") or every Sandbox ("sandbox") of the namespace,
// from a list it keeps as LISTED events, through client-go's RetryWatcher, which watches again
// from the last resourceVersion it saw whenever the API server ends a watch, so no event between
// two watches is lost and no object's first event is read twice. Its events go to path too.
func (r *markLive) watch(t *testing.T, kind, path string) *liveEvents {
	t.Helper()
	events := &liveEvents{file: evidenceFile(t, path), added: make(chan struct{})}
	var listed string
	var watcher cache.ListWatch
	switch kind {
	case "pod":
		pods := r.kube.CoreV1().Pods(r.namespace)
		list, err := pods.List(r.ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatalf("list the pods of %s: %v", r.namespace, err)
		}
		for i := range list.Items {
			events.add(podEvent("LISTED", &list.Items[i]))
		}
		listed = list.ResourceVersion
		watcher.WatchFuncWithContext = func(ctx context.Context, options metav1.ListOptions) (watch.Interface, error) {
			return pods.Watch(ctx, options)
		}
	default:
		sandboxes := r.dyn.Resource(controllerSweepLiveSandboxes).Namespace(r.namespace)
		list, err := sandboxes.List(r.ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatalf("list the Sandboxes of %s: %v", r.namespace, err)
		}
		for i := range list.Items {
			events.add(sandboxEvent("LISTED", &list.Items[i]))
		}
		listed = list.GetResourceVersion()
		watcher.WatchFuncWithContext = func(ctx context.Context, options metav1.ListOptions) (watch.Interface, error) {
			return sandboxes.Watch(ctx, options)
		}
	}
	retry, err := watchtools.NewRetryWatcherWithContext(r.ctx, listed, &watcher)
	if err != nil {
		t.Fatalf("watch the %ss of %s: %v", kind, r.namespace, err)
	}
	t.Cleanup(retry.Stop)
	go func() {
		for event := range retry.ResultChan() {
			switch object := event.Object.(type) {
			case *corev1.Pod:
				events.add(podEvent(string(event.Type), object))
			case *unstructured.Unstructured:
				events.add(sandboxEvent(event.Type, object))
			default:
				if event.Type == watch.Error {
					fmt.Printf("   the %s watch answered an error: %v\n", kind, apierrors.FromObject(event.Object))
				}
			}
		}
	}()
	return events
}

// launchHolds are the proof's two holds of a launch (sandbox.Options.LaunchAfterTemplate and
// LaunchBeforeRunning): a case arms a point for an issue, and the next launch of that issue that
// reaches the point tells it so and waits until the case lets it go. A launch no case armed passes.
type launchHolds struct {
	mu    sync.Mutex
	armed map[string]*heldPoint
	all   []*heldPoint
}

// heldPoint is one armed hold: where the launch that reached it tells the case, and what lets it go.
type heldPoint struct {
	reached chan markHeld
	free    chan struct{}
	once    sync.Once
}

// markHeld is a launch at its hold: when it got there, and the target it holds.
type markHeld struct {
	at     time.Time
	target runtime.GatewayClassTarget
}

func newLaunchHolds() *launchHolds { return &launchHolds{armed: map[string]*heldPoint{}} }

// arm makes the next launch of issue that reaches point wait there.
func (h *launchHolds) arm(point, issue string) *heldPoint {
	h.mu.Lock()
	defer h.mu.Unlock()
	held := &heldPoint{reached: make(chan markHeld, 1), free: make(chan struct{})}
	h.armed[point+" "+issue] = held
	h.all = append(h.all, held)
	return held
}

// release lets the launch at the hold go on, once.
func (p *heldPoint) release() { p.once.Do(func() { close(p.free) }) }

// releaseAll lets every hold go, as the run ends.
func (h *launchHolds) releaseAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, held := range h.all {
		held.release()
	}
}

// hook is the runtime's call at point: a launch of an armed issue waits there until released or
// until its own context ends.
func (h *launchHolds) hook(point string) func(context.Context, runtime.GatewayClassTarget) {
	return func(ctx context.Context, target runtime.GatewayClassTarget) {
		h.mu.Lock()
		held := h.armed[point+" "+target.Issue]
		delete(h.armed, point+" "+target.Issue)
		h.mu.Unlock()
		if held == nil {
			return
		}
		held.reached <- markHeld{at: time.Now(), target: target}
		select {
		case <-held.free:
		case <-ctx.Done():
		}
	}
}

// gatewayClassBoard is the run's Dispatch: the package's board (liveDispatch), whose every issue a
// read answers on the run's public repository, since the daemon records a root on the repository
// its own read of the issue gives (prepareIssue) and every pod clones it.
type gatewayClassBoard struct {
	board *liveDispatch
	repo  string
}

func (b gatewayClassBoard) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet || !strings.HasPrefix(req.URL.Path, "/api/v1/issues") && !strings.HasPrefix(req.URL.Path, "/api/v2/issues/") {
		b.board.ServeHTTP(w, req)
		return
	}
	recorded := httptest.NewRecorder()
	b.board.ServeHTTP(recorded, req)
	body := recorded.Body.Bytes()
	var decoded any
	if recorded.Code == http.StatusOK && json.Unmarshal(body, &decoded) == nil {
		b.rewrite(decoded)
		if encoded, err := json.Marshal(decoded); err == nil {
			body = encoded
		}
	}
	for name, values := range recorded.Header() {
		w.Header()[name] = values
	}
	w.Header().Del("Content-Length")
	w.WriteHeader(recorded.Code)
	_, _ = w.Write(body)
}

// rewrite sets resolved_repo to the run's repository in every issue object of decoded.
func (b gatewayClassBoard) rewrite(decoded any) {
	switch value := decoded.(type) {
	case map[string]any:
		if _, ok := value["resolved_repo"]; ok {
			value["resolved_repo"] = b.repo
		}
	case []any:
		for _, item := range value {
			b.rewrite(item)
		}
	}
}

// serveOnHost serves handler on host, the driver container's address on the kind network, and
// answers its URL, closed with the test.
func serveOnHost(t *testing.T, host string, handler http.Handler) string {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatalf("listen on %s: %v", host, err)
	}
	server := httptest.NewUnstartedServer(handler)
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	return "http://" + listener.Addr().String()
}

// gatewayClassGitHub is GitHub as the run's daemon reads it: every repository with its default
// branch (the run's repository's own, master, and main for any other) at one commit, each issue
// branch the workflow creates taken, a GraphQL root that knows no pull request, and the shared leak
// check's tarball at any tag (the proofs' stand-in check, liveLeakCheckMembers). Nothing else is
// answered, and nothing reaches github.com.
func gatewayClassGitHub(t *testing.T) string {
	t.Helper()
	setting, err := liveLeakCheckSetting()
	if err != nil {
		t.Fatal(err)
	}
	tarball := leakguardtest.GitHubTarball(t, liveLeakCheckMembers())
	tarballs := "/repos/" + setting.Repository.String() + "/tarball/"
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		rest, isRepository := strings.CutPrefix(req.URL.Path, "/repos/")
		parts := strings.Split(rest, "/")
		branch := "main"
		if isRepository && len(parts) >= 2 && strings.EqualFold(parts[0]+"/"+parts[1], gatewayClassKindRepository.String()) {
			branch = gatewayClassKindDefaultBranch
		}
		switch {
		case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, tarballs):
			_, _ = w.Write(tarball)
		case req.Method == http.MethodPost && req.URL.Path == "/graphql":
			_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":null}}}`)
		case req.Method == http.MethodGet && isRepository && len(parts) == 2:
			_, _ = io.WriteString(w, `{"full_name":"`+parts[0]+"/"+parts[1]+`","default_branch":"`+branch+`","private":false}`)
		case req.Method == http.MethodGet && isRepository && len(parts) >= 5 && parts[2] == "git" && parts[3] == "ref" && parts[4] == "heads":
			_, _ = io.WriteString(w, `{"ref":"refs/heads/`+strings.Join(parts[5:], "/")+`","object":{"sha":"`+strings.Repeat("0", 39)+`1"}}`)
		case req.Method == http.MethodPost && isRepository && strings.HasSuffix(rest, "/git/refs"):
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}})
}

// gatewayClassLiveTokens is the package's placeholder App tokens (idleRigAppTokens) installed on the
// owner of the run's repository, which every pod's gh bundle and the boot's proof of each App's key
// read (appauth.Source.InstalledOwners).
type gatewayClassLiveTokens struct{ idleRigAppTokens }

func (gatewayClassLiveTokens) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return []string{strings.ToLower(gatewayClassKindRepository.Owner())}, nil
}

// stamp is a moment as the observations print it, "-" for none.
func stamp(at time.Time) string {
	if at.IsZero() {
		return "-"
	}
	return at.UTC().Format("15:04:05.000")
}
