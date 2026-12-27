package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	legionruntime "github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	controllerSandboxComputeKey    = "cloud.google.com/compute-class"
	controllerSandboxLabel         = "legion.dev/sandbox"
	controllerSandboxShapeKey      = "legion.dev/pod-shape"
	controllerSandboxGVisorClass   = "gvisor"
	controllerSandboxMicroVMClass  = "microvm"
	controllerSandboxDefaultMemory = 256
	controllerSandboxBootTokenFile = "LEGION_BOOT_TOKEN"
	controllerSandboxMicroVMFlag   = "--microvm"
)

const (
	controllerSandboxSession     = "ses-controller-sandbox"
	controllerSandboxSessionFile = "/legion/sessions/controller-sandbox.jsonl"
	controllerSandboxOwner       = "acme"
)

const (
	controllerSandboxScaleOut     = "Scale-Out"
	controllerSandboxComputeClass = "legion-microvm"
	controllerSandboxDiskClass    = "legion-microvm-disk"
)

const controllerSandboxStep = 3 * time.Minute

const controllerSandboxPoll = 250 * time.Millisecond

const controllerSandboxSettled = 3 * time.Second

type controllerSandboxSetting struct {
	name    string
	sandbox config.SandboxConfig
}

func (s controllerSandboxSetting) microVM() bool { return s.sandbox.Type == config.SandboxMicroVM }

func controllerSandboxBlock() *config.MicroVMConfig {
	return &config.MicroVMConfig{ComputeClass: controllerSandboxComputeClass, StorageClass: controllerSandboxDiskClass,
		RuntimeClass: controllerSandboxMicroVMClass, DefaultMemory: controllerSandboxDefaultMemory}
}

func controllerSandboxScheduling() config.Scheduling {
	return config.Scheduling{
		NodeSelector: map[string]string{controllerSandboxComputeKey: controllerSandboxScaleOut, "kubernetes.io/arch": "amd64"},
		Tolerations: []config.Toleration{
			{Key: controllerSandboxComputeKey, Operator: "Equal", Value: controllerSandboxScaleOut, Effect: "NoSchedule"},
			{Key: "dedicated", Operator: "Equal", Value: "legion", Effect: "NoSchedule"},
		},
	}
}

func controllerSandboxToleration(key, value string) corev1.Toleration {
	return corev1.Toleration{Key: key, Operator: corev1.TolerationOpEqual, Value: value, Effect: corev1.TaintEffectNoSchedule}
}

type controllerSandboxPlacement struct {
	runtimeClass string
	nodeSelector map[string]string
	tolerations  []corev1.Toleration
	microVM      bool
	shape        map[string]any
}

func (s controllerSandboxSetting) placement() controllerSandboxPlacement {
	dedicated := controllerSandboxToleration("dedicated", "legion")
	if s.microVM() {
		return controllerSandboxPlacement{
			runtimeClass: controllerSandboxMicroVMClass,
			nodeSelector: map[string]string{"kubernetes.io/arch": "amd64", controllerSandboxComputeKey: controllerSandboxComputeClass},
			tolerations:  []corev1.Toleration{dedicated, controllerSandboxToleration(controllerSandboxComputeKey, controllerSandboxComputeClass)},
			microVM:      true,
			shape: map[string]any{
				"runtime_class": controllerSandboxMicroVMClass, "default_memory": float64(controllerSandboxDefaultMemory),
				"compute_class": controllerSandboxComputeClass,
			},
		}
	}
	return controllerSandboxPlacement{
		runtimeClass: controllerSandboxGVisorClass,
		nodeSelector: map[string]string{"kubernetes.io/arch": "amd64", controllerSandboxComputeKey: controllerSandboxScaleOut},
		tolerations:  []corev1.Toleration{controllerSandboxToleration(controllerSandboxComputeKey, controllerSandboxScaleOut), dedicated},
	}
}

type controllerSandboxRoute struct {
	name string
	end  func(r *controllerSandboxRig, readopted controllerSandboxServing)
}

var (
	controllerGenerationDies = controllerSandboxRoute{name: "the-generation-dies", end: func(r *controllerSandboxRig, readopted controllerSandboxServing) {
		r.endGeneration(readopted.generation)
	}}
	controllerStopped = controllerSandboxRoute{name: "the-operator-stops", end: func(r *controllerSandboxRig, _ controllerSandboxServing) {
		r.stopForTheKeeper()
	}}
)

func TestTheDaemonsControllerMovesIntoTheProjectsSandboxAtItsNextLaunch(t *testing.T) {
	t.Parallel()
	observed := time.Now()
	t.Cleanup(func() { controllerSandboxObservation(t, "parent-cleanup-last", observed) })
	gvisor := controllerSandboxSetting{name: "gvisor", sandbox: config.SandboxConfig{Type: config.SandboxGVisor, MicroVM: controllerSandboxBlock()}}
	microVM := controllerSandboxSetting{name: "microvm", sandbox: config.SandboxConfig{Type: config.SandboxMicroVM, MicroVM: controllerSandboxBlock()}}
	for _, direction := range []struct {
		name     string
		from, to controllerSandboxSetting
		routes   []controllerSandboxRoute
	}{
		{"gvisor-to-microvm", gvisor, microVM, []controllerSandboxRoute{controllerGenerationDies, controllerStopped}},
		{"microvm-to-gvisor", microVM, gvisor, []controllerSandboxRoute{controllerGenerationDies}},
	} {
		t.Run(direction.name, func(t *testing.T) {
			for _, route := range direction.routes {
				t.Run(route.name, func(t *testing.T) {
					controllerSandboxMove(t, direction.from, direction.to, route)
				})
			}
		})
	}
}

func controllerSandboxMove(t *testing.T, from, to controllerSandboxSetting, route controllerSandboxRoute) {
	observed := time.Now()
	controllerSandboxObservation(t, "route-begin", observed)
	t.Cleanup(func() { controllerSandboxObservation(t, "route-cleanup-last", observed) })
	defer func() {
		controllerSandboxObservation(t, "route-body-leave", observed)
		t.Cleanup(func() { controllerSandboxObservation(t, "route-cleanup-first", observed) })
	}()
	r := newControllerSandboxRig(t, from)
	r.boot()
	first := r.awaitServing("the controller's first launch to come up under "+from.name, "", 0)
	r.logPod(from.name, "first-boot", first.pod)
	r.requirePlaced(first.pod, from)

	r.restart(to)
	readopted := r.awaitReadopted(first)
	r.logPod(to.name, "second-boot", readopted.pod)
	r.requirePlaced(readopted.pod, from)

	route.end(r, readopted)
	relaunched := r.awaitServing("the controller's next launch to come up in a pod other than "+first.pod.uid, first.pod.uid, first.generation)
	r.logPod(to.name, "relaunch", relaunched.pod)
	r.requirePlaced(relaunched.pod, to)
	if starts := r.pods.launchers.starts(r.name); starts != 2 {
		t.Errorf("the controller's pods were started %d times, want twice: the first boot's and the relaunch's", starts)
	}
	r.kube.requireServed(t)
}

func controllerSandboxObservation(t *testing.T, event string, began time.Time) {
	t.Helper()
	now := time.Now()
	deadline, bounded := t.Deadline()
	t.Logf("controller420-observation test=%q event=%q wall=%s elapsed=%s deadline=%s bounded=%t",
		t.Name(), event, now.UTC().Format(time.RFC3339Nano), now.Sub(began), deadline.UTC().Format(time.RFC3339Nano), bounded)
}

type controllerSandboxRig struct {
	t                       *testing.T
	cfg                     config.Config
	token                   claim.Token
	name                    string
	project                 string
	kube                    *issueSandboxAPI
	pods                    *controllerSandboxPods
	legion                  string
	agent                   []string
	logs                    *syncBuffer
	d                       *daemon
	apiSocket, streamSocket *os.File
}

func newControllerSandboxRig(t *testing.T, first controllerSandboxSetting) *controllerSandboxRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	if _, err := pool.Exec(context.Background(), idleRigSessionTable()); err != nil {
		t.Fatalf("make the session table the launchers look a resume up in: %v", err)
	}
	natsURL := workflowNATS(t)
	kube := newIssueSandboxAPI()
	kube.serve(t)
	cfg := workflowConfig(t, natsURL)
	cfg.PostgresDSN = pool.Config().ConnString()
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	apiSocket := takeHeldSocket(t, net.JoinHostPort(cfg.Bind, strconv.Itoa(cfg.Port)))
	streamSocket, streamPort := heldSocket(t)
	cfg.WorkerStreamPort = streamPort
	cfg.ProbeInterval = time.Second
	cfg.Runtime = kubernetesConfig(t, kube.url).Runtime
	k := cfg.Runtime.Kubernetes
	k.Scheduling = controllerSandboxScheduling()
	k.Sandbox = first.sandbox
	k.SessionStore = ompsessions.Store{Kind: ompsessions.StoreCloudSQLIAM, Database: ompsessions.Database{
		Instance: "legion-test:us-central1:sessions", Name: idleRigDatabase(t, pool), User: idleRigUser(t, pool),
	}}
	idleRigSessionPassword(t, pool)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	tools := testtmp.Dir(t, "die-18446744073709551615")
	r := &controllerSandboxRig{t: t, cfg: cfg, token: token, name: sandbox.SandboxName(token), project: project,
		kube: kube, legion: controllerSandboxLegionTool(t, tools), agent: idleRigAgentTool(t, tools), logs: &syncBuffer{},
		apiSocket: apiSocket, streamSocket: streamSocket}
	r.pods = newControllerSandboxPods(t, kube, tools, cfg.DaemonURL, pool, k.SessionStore.Database,
		func(context.Context, sessionproxy.Signer) (sessionproxy.Dialer, error) {
			return idleRigDialer{address: idleRigHostPort(t, pool)}, nil
		})
	kube.onPodReady = r.pods.podReady
	kube.onPodGone = func(pod string) { r.pods.launchers.podGone(kube.prefix, pod) }
	kube.onSecret = r.pods.launchers.project
	kube.run(t)
	t.Cleanup(r.printObservationLogs)
	return r
}

func (r *controllerSandboxRig) boot() {
	r.t.Helper()
	observed := time.Now()
	controllerSandboxObservation(r.t, "boot-begin", observed)
	defer controllerSandboxObservation(r.t, "boot-leave", observed)
	cfg := r.cfg
	logger := slog.New(slog.NewJSONHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.d = startDaemonLogging(r.t, cfg, overrides{
		listen: heldSocketListen(r.apiSocket, cfg.Port), streamListen: heldSocketListen(r.streamSocket, cfg.WorkerStreamPort),
		runtime: r.runtimeFor(cfg), clock: stillClock{}, workflowTokens: &workflowTokenRecorder{},
		orphanSweep: 50 * time.Millisecond,
	}, logger)
	r.d.client.Timeout = controllerSandboxStep
}

func (r *controllerSandboxRig) restart(to controllerSandboxSetting) {
	r.t.Helper()
	observed := time.Now()
	controllerSandboxObservation(r.t, "restart-begin", observed)
	defer controllerSandboxObservation(r.t, "restart-leave", observed)
	r.d.stop()
	k := *r.cfg.Runtime.Kubernetes
	k.Sandbox = to.sandbox
	r.cfg.Runtime.Kubernetes = &k
	r.boot()
}

func (r *controllerSandboxRig) runtimeFor(cfg config.Config) runtimeFactory {
	return func(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source, roleApps appauth.RoleApps,
		_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository,
		held func() bool,
	) (legionruntime.Runtime, error) {
		opts, err := rigSandboxOptions(cfg, *cfg.Runtime.Kubernetes, r.project, lookup(nil),
			slog.New(slog.NewJSONHandler(r.logs, nil)))
		if err != nil {
			return nil, fmt.Errorf("sandboxOptions: %w", err)
		}
		opts.Conns, opts.StreamURL, opts.Store, opts.RoleApps, opts.ProjectReleaseHolds = listener, address, st, roleApps, held
		opts.Tokens = idleRigTokens{}
		opts.GitHubBundles = appauth.BundlesOver(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			app, err := opts.RoleApps.Of(ctx, issue, role)
			if err != nil {
				return ghconfig.Bundle{}, err
			}
			rendered := ghconfig.Render("ghs_controller_sandbox", string(app), time.Now().Add(time.Hour))
			owner := strings.ToLower(repo.Owner())
			return ghconfig.Bundle{Default: owner, Dirs: map[string]ghconfig.Rendered{owner: rendered}}, nil
		}, opts.RoleApps)
		opts.ControllerCredential = func(_ context.Context, defaultOwner string) (ghconfig.Bundle, error) {
			rendered := ghconfig.Render("ghs_controller_sandbox", string(appauth.Review), time.Now().Add(time.Hour))
			owner := controllerSandboxOwner
			if defaultOwner != "" {
				owner = defaultOwner
			}
			return ghconfig.Bundle{Default: owner, Dirs: map[string]ghconfig.Rendered{owner: rendered}}, nil
		}
		opts.GitHubDirs = func(ghrepo.Repository, []appauth.AppRole) []string { return []string{controllerSandboxOwner} }
		opts.CacheRepositories = func() []ghrepo.Repository { return nil }
		opts.Tools.Legion = r.legion
		opts.Agent = r.agent
		opts.DaemonURL, opts.EnvoyURL = cfg.DaemonURL, cfg.EnvoyURL
		rt, err := sandbox.New(ctx, sandboxRESTConfig(r.kube.url), opts)
		if err != nil {
			return nil, fmt.Errorf("sandbox.New: %w", err)
		}
		listener.SetLauncherResolver(rt.LauncherResolver())
		return rt, nil
	}
}

type controllerSandboxServing struct {
	generation uint64
	pod        controllerSandboxPodSeen
}

func (r *controllerSandboxRig) awaitServing(what, notUID string, after uint64) controllerSandboxServing {
	r.t.Helper()
	var serving controllerSandboxServing
	kept := false
	r.await(what, func() bool {
		c, listed := r.claim()
		if !listed || !claimHeldIn(c, supervise.StateIdle, r.d.stored(r.token)) || c.Pending != nil || c.Generation <= after ||
			c.Locator == nil || c.Locator.Sandbox == nil || !r.pods.shim(c.Generation).registered {
			return false
		}
		serving.generation = c.Generation
		if notUID != "" && c.Locator.Sandbox.PodUID == notUID {
			kept = true
			return true
		}
		pod, live := r.kube.controllerSandboxPodOf(r.name)
		if !live || pod.uid == notUID || c.Locator.Sandbox.PodUID != pod.uid {
			return false
		}
		serving.pod = pod
		return true
	})
	if kept {
		r.t.Fatalf("the controller's generation %d came up in the pod %s its generation %d ran in, want a new pod; %s",
			serving.generation, notUID, after, r.diagnose())
	}
	return serving
}

func (r *controllerSandboxRig) awaitReadopted(first controllerSandboxServing) controllerSandboxServing {
	r.t.Helper()
	notKept := func(pod controllerSandboxPodSeen, live bool) bool {
		return !live || pod.uid != first.pod.uid || r.pods.launchers.starts(r.name) != 1
	}
	var readopted controllerSandboxServing
	moved := false
	r.await("the second boot to re-adopt the controller's generation "+strconv.FormatUint(first.generation, 10)+" in its pod "+first.pod.uid, func() bool {
		pod, live := r.kube.controllerSandboxPodOf(r.name)
		if notKept(pod, live) {
			moved = true
			return true
		}
		if r.pods.shim(first.generation).acks < 2 {
			return false
		}
		c, listed := r.claim()
		if !listed || !claimHeldIn(c, supervise.StateIdle, r.d.stored(r.token)) || c.Generation != first.generation ||
			c.Locator == nil || c.Locator.Sandbox == nil || c.Locator.Sandbox.PodUID != first.pod.uid {
			return false
		}
		readopted = controllerSandboxServing{generation: c.Generation, pod: pod}
		return true
	})
	if !moved {
		moved = testwait.Holds(controllerSandboxSettled, controllerSandboxPoll, func() bool {
			return notKept(r.kube.controllerSandboxPodOf(r.name))
		})
	}
	if moved {
		pod, _ := r.kube.controllerSandboxPodOf(r.name)
		r.t.Fatalf("the second boot did not keep the controller's pod %s (now %q, %d launchers started), want it re-adopted until the controller's next launch; %s",
			first.pod.uid, pod.uid, r.pods.launchers.starts(r.name), r.diagnose())
	}
	return readopted
}

func (r *controllerSandboxRig) endGeneration(generation uint64) {
	r.t.Helper()
	observed := time.Now()
	controllerSandboxObservation(r.t, "generation-end-begin", observed)
	defer controllerSandboxObservation(r.t, "generation-end-leave", observed)
	if err := r.pods.die(generation); err != nil {
		r.t.Fatal(err)
	}
	r.await("the controller's generation "+strconv.FormatUint(generation, 10)+" to end", func() bool {
		return r.pods.shim(generation).ended
	})
}

func (r *controllerSandboxRig) stopForTheKeeper() {
	r.t.Helper()
	observed := time.Now()
	controllerSandboxObservation(r.t, "operator-stop-begin", observed)
	defer controllerSandboxObservation(r.t, "operator-stop-leave", observed)
	path := "/legion/v1/operator/claims/" + string(r.token)
	if status, body := r.d.request(http.MethodPost, path+"/stop", nil, true); status != http.StatusOK && status != http.StatusAccepted {
		r.t.Fatalf("stop the controller's claim = %d; body %s", status, body)
	}
}

func (r *controllerSandboxRig) claim() (api.OperatorClaim, bool) {
	r.t.Helper()
	for _, c := range r.d.claims() {
		if c.Token == r.token {
			return c, true
		}
	}
	return api.OperatorClaim{}, false
}

func (r *controllerSandboxRig) await(what string, condition func() bool) {
	r.t.Helper()
	observed := time.Now()
	controllerSandboxObservation(r.t, "await-begin: "+what, observed)
	bound := testwait.Bounded(r.t, controllerSandboxStep, 10*time.Second)
	var firstRead, readBegan, readEnded, called time.Time
	reads := 0
	read := func() bool {
		readBegan = time.Now()
		if firstRead.IsZero() {
			firstRead = readBegan
		}
		reads++
		returned := false
		defer func() {
			if !returned {
				controllerSandboxObservation(r.t, "condition-unwind: "+what, readBegan)
				r.t.Logf("controller420-observation await=%q unwound=true bound=%s reads=%d end-earliest=%s end-latest=%s last-read-begin=%s",
					what, bound, reads, called.Add(bound).UTC().Format(time.RFC3339Nano), firstRead.Add(bound).UTC().Format(time.RFC3339Nano),
					readBegan.UTC().Format(time.RFC3339Nano))
			}
		}()
		held := condition()
		readEnded = time.Now()
		returned = true
		return held
	}
	called = time.Now()
	held := testwait.Holds(bound, controllerSandboxPoll, read)
	r.t.Logf("controller420-observation await=%q held=%t bound=%s reads=%d end-earliest=%s end-latest=%s last-read-begin=%s last-read-end=%s last-read-duration=%s",
		what, held, bound, reads, called.Add(bound).UTC().Format(time.RFC3339Nano), firstRead.Add(bound).UTC().Format(time.RFC3339Nano),
		readBegan.UTC().Format(time.RFC3339Nano), readEnded.UTC().Format(time.RFC3339Nano), readEnded.Sub(readBegan))
	controllerSandboxObservation(r.t, "await-leave: "+what, observed)
	if !held {
		r.t.Fatalf("timed out waiting for %s; %s", what, r.diagnose())
	}
}

func (r *controllerSandboxRig) diagnose() string {
	observed := time.Now()
	controllerSandboxObservation(r.t, "diagnose-begin", observed)
	defer controllerSandboxObservation(r.t, "diagnose-leave", observed)
	claimLine := "not listed"
	request, err := http.NewRequest(http.MethodGet, r.d.base+"/legion/v1/operator/claims", nil)
	if err == nil {
		request.Header.Set("Authorization", "Bearer "+testOperatorToken)
		var response *http.Response
		response, err = r.d.client.Do(request)
		controllerSandboxObservation(r.t, "diagnose-headers-or-error", observed)
		if err == nil {
			var list api.OperatorClaims
			err = json.NewDecoder(response.Body).Decode(&list)
			response.Body.Close()
			controllerSandboxObservation(r.t, "diagnose-body-decoded-and-closed", observed)
			for _, c := range list.Claims {
				if c.Token == r.token {
					claimLine = fmt.Sprintf("%s at generation %d, pending %v, locator %+v", c.State, c.Generation, c.Pending != nil, c.Locator)
					if c.Locator != nil && c.Locator.Sandbox != nil {
						claimLine += fmt.Sprintf(" (pod %s)", c.Locator.Sandbox.PodUID)
					}
				}
			}
		}
	}
	if err != nil {
		claimLine = "unread: " + err.Error()
	}
	pod, live := r.kube.controllerSandboxPodOf(r.name)
	return fmt.Sprintf("the controller's claim is %s; its Sandbox %s is %s, its pod %q (live %t); launchers started: %d; stand-ins: %s",
		claimLine, r.name, r.kube.mode(r.name), pod.uid, live, r.pods.launchers.starts(r.name), r.pods.shimsLine())
}

func (r *controllerSandboxRig) printObservationLogs() {
	r.t.Logf("the launchers' log, its last %d bytes:\n%s", 16<<10, controllerSandboxTail(r.pods.launchers.log(), 16<<10))
	r.t.Logf("the daemon's log, its last %d bytes:\n%s", 48<<10, controllerSandboxTail(r.logs.String(), 48<<10))
}

func controllerSandboxTail(text string, n int) string {
	if len(text) <= n {
		return text
	}
	text = text[len(text)-n:]
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		return text[i+1:]
	}
	return text
}

func (r *controllerSandboxRig) requirePlaced(pod controllerSandboxPodSeen, setting controllerSandboxSetting) {
	r.t.Helper()
	want := setting.placement()
	spec := pod.pod.Spec
	if got := controllerSandboxRuntimeClass(spec); got != want.runtimeClass {
		r.t.Errorf("the controller's pod %s runs under the RuntimeClass %s, want %s (%s)", pod.uid, got, want.runtimeClass, setting.name)
	}
	if !maps.Equal(spec.NodeSelector, want.nodeSelector) {
		r.t.Errorf("the controller's pod %s selects %v, want exactly %v (%s)", pod.uid, spec.NodeSelector, want.nodeSelector, setting.name)
	}
	if !reflect.DeepEqual(spec.Tolerations, want.tolerations) {
		r.t.Errorf("the controller's pod %s tolerates %+v, want exactly %+v (%s)", pod.uid, spec.Tolerations, want.tolerations, setting.name)
	}
	label, labelled := pod.pod.Labels[controllerSandboxLabel]
	if labelled != want.microVM || (labelled && label != controllerSandboxMicroVMClass) {
		r.t.Errorf("the controller's pod %s is labelled %s=%q (labelled %t), want the label %t (%s)", pod.uid, controllerSandboxLabel, label, labelled, want.microVM, setting.name)
	}
	if flagged := slices.Contains(pod.command(), controllerSandboxMicroVMFlag); flagged != want.microVM {
		r.t.Errorf("the controller's pod %s runs %q, --microvm %t, want %t (%s)", pod.uid, pod.command(), flagged, want.microVM, setting.name)
	}
	member, err := pod.shapeSandbox()
	if err != nil {
		r.t.Errorf("the controller's pod %s: %v", pod.uid, err)
	}
	var got map[string]any
	if len(member) > 0 {
		if err := json.Unmarshal(member, &got); err != nil {
			r.t.Errorf("the controller's pod %s records the sandbox %s: %v", pod.uid, member, err)
		}
	}
	if !reflect.DeepEqual(got, want.shape) {
		r.t.Errorf("the controller's pod %s records the sandbox %v, want %v (%s)", pod.uid, got, want.shape, setting.name)
	}
}

func (r *controllerSandboxRig) logPod(setting, at string, pod controllerSandboxPodSeen) {
	r.t.Helper()
	spec := pod.pod.Spec
	var tolerations []string
	for _, toleration := range spec.Tolerations {
		tolerations = append(tolerations, toleration.Key+"="+toleration.Value+":"+string(toleration.Effect))
	}
	flag := "none"
	if slices.Contains(pod.command(), controllerSandboxMicroVMFlag) {
		flag = controllerSandboxMicroVMFlag
	}
	shape := "null"
	if member, err := pod.shapeSandbox(); err != nil {
		shape = "unreadable(" + err.Error() + ")"
	} else if len(member) > 0 {
		shape = string(member)
	}
	r.t.Logf("sandbox-pod config=%s pod=controller uid=%s runtimeClassName=%s nodeSelector=%s tolerations=%s labels=%s launcher=%s shape=%s at=%s",
		setting, pod.uid, controllerSandboxRuntimeClass(spec), strings.Join(environPairs(spec.NodeSelector), ","), strings.Join(tolerations, ","),
		strings.Join(environPairs(pod.pod.Labels), ","), flag, shape, at)
}

func controllerSandboxRuntimeClass(spec corev1.PodSpec) string {
	if spec.RuntimeClassName == nil {
		return "(none)"
	}
	return *spec.RuntimeClassName
}

type controllerSandboxPodSeen struct {
	uid   string
	pod   corev1.Pod
	shape string
}

func (p controllerSandboxPodSeen) command() []string {
	for _, c := range p.pod.Spec.Containers {
		if c.Name == legionruntime.ControllerPodContainer {
			return c.Command
		}
	}
	return nil
}

func (p controllerSandboxPodSeen) shapeSandbox() (json.RawMessage, error) {
	if p.shape == "" {
		return nil, errors.New("its template records no shape")
	}
	var record struct {
		Sandbox json.RawMessage `json:"sandbox"`
	}
	if err := json.Unmarshal([]byte(p.shape), &record); err != nil {
		return nil, fmt.Errorf("its recorded shape %s: %w", p.shape, err)
	}
	return record.Sandbox, nil
}

func controllerSandboxLegionTool(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "legion")
	script := "#!/bin/sh\n" +
		": >" + shellQuote(filepath.Join(dir, "run-")) + "\"$LEGION_GENERATION\"\n" +
		"while [ ! -e " + shellQuote(filepath.Join(dir, "die-")) + "\"$LEGION_GENERATION\" ]; do sleep 0.1; done\n" +
		"exit 1\n"
	if err := execfile.Write(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write the controller's legion stand-in: %v", err)
	}
	return path
}

type controllerSandboxPods struct {
	launchers *idleRigPods
	kube      *issueSandboxAPI
	tools     string
	daemonURL string
	pool      *store.Pool

	mu    sync.Mutex
	shims map[uint64]*controllerSandboxShim
}

func newControllerSandboxPods(t *testing.T, kube *issueSandboxAPI, tools, daemonURL string, pool *store.Pool, session ompsessions.Database,
	dial func(ctx context.Context, signer sessionproxy.Signer) (sessionproxy.Dialer, error),
) *controllerSandboxPods {
	t.Helper()
	p := &controllerSandboxPods{kube: kube, tools: tools, daemonURL: daemonURL, pool: pool, shims: map[uint64]*controllerSandboxShim{}}
	p.launchers = newIdleRigPods(t, p.launch, session, dial)
	return p
}

func (p *controllerSandboxPods) logf(format string, args ...any) {
	fmt.Fprintf(p.launchers.logs, "controller sandbox rig: "+format+"\n", args...)
}

func (p *controllerSandboxPods) podReady(pod, uid string, roles map[string]string) {
	role := string(claim.RoleController)
	token := roles[role]
	if token == "" {
		p.logf("the pod %s/%s holds no controller launcher token", pod, uid)
		return
	}
	p.launchers.podReady(p.kube.prefix, pod, uid, "", map[string]string{role: token}, nil, func(_, dir string, processes *idleRigPodProcesses) {
		processes.run(func(ctx context.Context) { p.watchGenerations(ctx, processes, dir) })
	})
}

func (p *controllerSandboxPods) launch(pod, uid string) (connect string, microVM, ok bool) {
	seen, live := p.kube.controllerSandboxPodOf(pod)
	if !live || seen.uid != uid {
		p.logf("the pod %s/%s was gone before its launcher could start", pod, uid)
		return "", false, false
	}
	command := seen.command()
	if connect = controllerSandboxFlag(command, "--connect"); connect == "" {
		p.logf("the pod %s/%s names no stream: %q", pod, uid, command)
		return "", false, false
	}
	return connect, slices.Contains(command, controllerSandboxMicroVMFlag), true
}

func controllerSandboxFlag(command []string, flag string) string {
	i := slices.Index(command, flag)
	if i < 0 || i+1 >= len(command) {
		return ""
	}
	return command[i+1]
}

func (p *controllerSandboxPods) watchGenerations(ctx context.Context, processes *idleRigPodProcesses, dir string) {
	address := strings.TrimPrefix(processes.connect, "tcp://")
	handled := map[uint64]bool{}
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		entries, err := os.ReadDir(p.tools)
		if err != nil {
			p.logf("read the generations' run files: %v", err)
			continue
		}
		for _, entry := range entries {
			number, isRun := strings.CutPrefix(entry.Name(), "run-")
			generation, err := strconv.ParseUint(number, 10, 64)
			if !isRun || err != nil || handled[generation] {
				continue
			}
			generationDir := filepath.Join(dir, shimwire.GenerationDir(generation))
			bootToken, err := os.ReadFile(filepath.Join(generationDir, controllerSandboxBootTokenFile))
			if err != nil {
				continue
			}
			handled[generation] = true
			shim := &controllerSandboxShim{pods: p, address: address, generation: generation, bootToken: strings.TrimSpace(string(bootToken)),
				dir: generationDir, client: &http.Client{Timeout: 20 * time.Second}}
			p.mu.Lock()
			p.shims[generation] = shim
			p.mu.Unlock()
			processes.run(shim.run)
		}
	}
}

func (p *controllerSandboxPods) die(generation uint64) error {
	path := filepath.Join(p.tools, "die-"+strconv.FormatUint(generation, 10))
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		return fmt.Errorf("tell the controller's generation %d to die: %w", generation, err)
	}
	return nil
}

type controllerSandboxShimState struct {
	acks       int
	registered bool
	ended      bool
}

func (p *controllerSandboxPods) shim(generation uint64) controllerSandboxShimState {
	p.mu.Lock()
	s := p.shims[generation]
	p.mu.Unlock()
	if s == nil {
		return controllerSandboxShimState{}
	}
	return s.state()
}

func (p *controllerSandboxPods) shimsLine() string {
	p.mu.Lock()
	generations := slices.Sorted(maps.Keys(p.shims))
	p.mu.Unlock()
	var lines []string
	for _, generation := range generations {
		s := p.shim(generation)
		lines = append(lines, fmt.Sprintf("g%d acks=%d registered=%t ended=%t", generation, s.acks, s.registered, s.ended))
	}
	return "[" + strings.Join(lines, ", ") + "]"
}

type controllerSandboxShim struct {
	pods       *controllerSandboxPods
	address    string
	generation uint64
	bootToken  string
	dir        string
	client     *http.Client

	mu         sync.Mutex
	conn       net.Conn
	acks       int
	registered bool
	ended      bool
}

func (s *controllerSandboxShim) state() controllerSandboxShimState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return controllerSandboxShimState{acks: s.acks, registered: s.registered, ended: s.ended}
}

func (s *controllerSandboxShim) end() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ended = true
	if s.conn != nil {
		_ = s.conn.Close()
	}
}

func (s *controllerSandboxShim) isEnded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ended
}

func (s *controllerSandboxShim) run(ctx context.Context) {
	var watching sync.WaitGroup
	stop := make(chan struct{})
	watching.Add(1)
	go func() {
		defer watching.Done()
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				s.end()
				return
			case <-tick.C:
				if _, err := os.Stat(s.dir); errors.Is(err, fs.ErrNotExist) {
					s.end()
					return
				}
			}
		}
	}()
	defer func() {
		close(stop)
		watching.Wait()
	}()
	for !s.isEnded() {
		err := s.connect()
		if s.isEnded() {
			return
		}
		s.pods.logf("controller shim g%d: %v; dialing again", s.generation, err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (s *controllerSandboxShim) connect() error {
	conn, err := net.DialTimeout("tcp", s.address, 5*time.Second)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		_ = conn.Close()
		return errors.New("the generation ended")
	}
	s.conn = conn
	s.mu.Unlock()
	defer conn.Close()
	writer := shimwire.NewWriter(conn)
	lines := bufio.NewReader(conn)
	if err := writer.WriteFrame(shimwire.Hello2{BootToken: s.bootToken}); err != nil {
		return fmt.Errorf("send the hello: %w", err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return err
	}
	for {
		line, err := lines.ReadBytes('\n')
		if err != nil {
			return fmt.Errorf("the stream closed before its hello_ack: %w", err)
		}
		if frame, err := shimwire.Decode(line); err == nil && frame.FrameType() == shimwire.TypeHelloAck {
			break
		}
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		return err
	}
	s.mu.Lock()
	s.acks++
	first := !s.registered
	s.mu.Unlock()
	if first {
		if err := s.register(); err != nil {
			return err
		}
	}
	for {
		line, err := lines.ReadBytes('\n')
		if err != nil {
			return err
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			continue
		}
		if err := s.answer(writer, frame); err != nil {
			return err
		}
	}
}

func (s *controllerSandboxShim) register() error {
	if _, err := s.pods.pool.Exec(context.Background(),
		`insert into omp_session_files (path, mtime_ms) values ($1, $2)
		 on conflict (path) do update set mtime_ms = excluded.mtime_ms`,
		controllerSandboxSessionFile, time.Now().UnixMilli()); err != nil {
		return fmt.Errorf("write the session's row: %w", err)
	}
	var registration api.ControllerRegisterResponse
	deadline := time.Now().Add(time.Minute)
	for {
		status, err := s.post("/legion/v1/claims/register", claim.RegisterRequest{
			BootToken: s.bootToken, SessionID: controllerSandboxSession, OmpSessionFile: controllerSandboxSessionFile,
			AgentID: controllerSandboxSession, PluginContract: api.DaemonAPIVersion(),
		}, &registration)
		if err == nil && status == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("register generation %d: %d %v", s.generation, status, err)
		}
		time.Sleep(200 * time.Millisecond)
		if s.isEnded() {
			return fmt.Errorf("register generation %d: the shim has ended: %d %v", s.generation, status, err)
		}
	}
	status, err := s.post("/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: registration.ClaimToken, SessionID: controllerSandboxSession, Secret: registration.Secret, Generation: s.generation,
	}, nil)
	if err != nil || status != http.StatusNoContent {
		return fmt.Errorf("report generation %d ready: %d %v", s.generation, status, err)
	}
	s.mu.Lock()
	s.registered = true
	s.mu.Unlock()
	return nil
}

func (s *controllerSandboxShim) post(path string, body, answer any) (int, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	response, err := s.client.Post(s.pods.daemonURL+path, "application/json", strings.NewReader(string(encoded)))
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 {
		refusal, _ := io.ReadAll(io.LimitReader(response.Body, 1<<16))
		return response.StatusCode, fmt.Errorf("%s answered %d %s", path, response.StatusCode, strings.TrimSpace(string(refusal)))
	}
	if answer == nil {
		return response.StatusCode, nil
	}
	return response.StatusCode, json.NewDecoder(response.Body).Decode(answer)
}

func (s *controllerSandboxShim) answer(writer *shimwire.Writer, frame shimwire.Frame) error {
	switch f := frame.(type) {
	case shimwire.NegotiateProtocol:
		return writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
	case shimwire.GetState:
		streaming := false
		data, err := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
		if err != nil {
			return err
		}
		return writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
	case shimwire.Prompt:
		for _, reply := range []shimwire.Frame{
			shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true},
			shimwire.AgentStart{}, shimwire.AgentEnd{},
			shimwire.PromptResult{ID: f.ID, AgentInvoked: true},
		} {
			if err := writer.WriteFrame(reply); err != nil {
				return err
			}
		}
	case shimwire.Shutdown:
		return s.pods.die(s.generation)
	}
	return nil
}
