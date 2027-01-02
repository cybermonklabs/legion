package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	legionruntime "github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	controllerSandboxComputeKey    = "cloud.google.com/compute-class"
	controllerSandboxLabel         = "legion.dev/sandbox"
	controllerSandboxShapeKey      = "legion.dev/pod-shape"
	controllerSandboxGVisorClass   = "gvisor"
	controllerSandboxMicroVMClass  = "microvm"
	controllerSandboxDefaultMemory = 256
	controllerSandboxMicroVMFlag   = "--microvm"
)

const controllerSandboxOwner = "acme"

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

type controllerSandboxRig struct {
	t                       *testing.T
	cfg                     config.Config
	token                   claim.Token
	name                    string
	project                 string
	kube                    *issueSandboxAPI
	pods                    *controllerSandboxPods
	logs                    *syncBuffer
	d                       *daemon
	apiSocket, streamSocket *os.File
}

func newControllerSandboxRig(t *testing.T, first controllerSandboxSetting) *controllerSandboxRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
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
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	r := &controllerSandboxRig{t: t, cfg: cfg, token: token, name: sandbox.SandboxName(token), project: project,
		kube: kube, logs: &syncBuffer{}, apiSocket: apiSocket, streamSocket: streamSocket}
	r.pods = newControllerSandboxPods(t, kube)
	kube.onPodReady = r.pods.podReady
	kube.onPodGone = func(pod string) { r.pods.launchers.podGone(kube.prefix, pod) }
	kube.run(t)
	t.Cleanup(r.printLogsOnFailure)
	return r
}

func (r *controllerSandboxRig) boot() {
	r.t.Helper()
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
		opts.StreamURL, opts.Store, opts.RoleApps, opts.ProjectReleaseHolds = address, st, roleApps, held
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
		opts.Tools.Legion, opts.Agent = idleRigLegion, []string{idleRigAgent}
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
		if !listed || !claimHeldIn(c, supervise.StateIdle, r.d.stored(r.token)) || c.Generation <= after || c.Locator == nil || c.Locator.Sandbox == nil || !r.pods.agent(c.Generation).registered {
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
		if r.pods.agent(first.generation).connections < 2 {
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
	r.pods.launchers.agents.exit(idleRigControllerPod, string(claim.RoleController), generation)
	r.await("the controller's generation "+strconv.FormatUint(generation, 10)+" to end", func() bool {
		return r.pods.agent(generation).ended
	})
}

func (r *controllerSandboxRig) stopForTheKeeper() {
	r.t.Helper()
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
	if !testwait.Holds(testwait.Bounded(r.t, controllerSandboxStep, 10*time.Second), controllerSandboxPoll, condition) {
		r.t.Fatalf("timed out waiting for %s; %s", what, r.diagnose())
	}
}

func (r *controllerSandboxRig) diagnose() string {
	claimLine := "not listed"
	request, err := http.NewRequest(http.MethodGet, r.d.base+"/legion/v1/operator/claims", nil)
	if err == nil {
		request.Header.Set("Authorization", "Bearer "+testOperatorToken)
		var response *http.Response
		if response, err = r.d.client.Do(request); err == nil {
			var list api.OperatorClaims
			err = json.NewDecoder(response.Body).Decode(&list)
			response.Body.Close()
			for _, c := range list.Claims {
				if c.Token == r.token {
					claimLine = fmt.Sprintf("%s at generation %d, pending, locator %+v", c.State, c.Generation, c.Locator)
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
	return fmt.Sprintf("the controller's claim is %s; its Sandbox %s is %s, its pod %q (live %t); launchers started: %d; agents: %s",
		claimLine, r.name, r.kube.mode(r.name), pod.uid, live, r.pods.launchers.starts(r.name), r.pods.agentsLine())
}

func (r *controllerSandboxRig) printLogsOnFailure() {
	if !r.t.Failed() {
		return
	}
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

type controllerSandboxPods struct {
	launchers *idleRigPods
	kube      *issueSandboxAPI
}

func newControllerSandboxPods(t *testing.T, kube *issueSandboxAPI) *controllerSandboxPods {
	t.Helper()
	p := &controllerSandboxPods{kube: kube}
	agents := newIdleRigAgents(t)
	agents.unlisted = true
	p.launchers = newIdleRigPods(t, agents, p.launch)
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
	p.launchers.podReady(p.kube.prefix, pod, uid, idleRigControllerPod, map[string]string{role: token}, nil)
}

func (p *controllerSandboxPods) launch(pod, uid string) (connect string, ok bool) {
	seen, live := p.kube.controllerSandboxPodOf(pod)
	if !live || seen.uid != uid {
		p.logf("the pod %s/%s was gone before its launcher could start", pod, uid)
		return "", false
	}
	command := seen.command()
	if connect = controllerSandboxFlag(command, "--connect"); connect == "" {
		p.logf("the pod %s/%s names no stream: %q", pod, uid, command)
		return "", false
	}
	return connect, true
}

func controllerSandboxFlag(command []string, flag string) string {
	i := slices.Index(command, flag)
	if i < 0 || i+1 >= len(command) {
		return ""
	}
	return command[i+1]
}

// controllerSandboxAgent is what the controller's agent of one generation did.
type controllerSandboxAgent struct {
	connections       int
	registered, ended bool
}

func (p *controllerSandboxPods) agent(generation uint64) controllerSandboxAgent {
	seen := p.launchers.agents.role(idleRigControllerPod, string(claim.RoleController))
	agent := controllerSandboxAgent{connections: seen.Connections[generation], ended: slices.Contains(seen.Exits, generation)}
	for _, registration := range seen.Registrations {
		agent.registered = agent.registered || registration.Generation == generation
	}
	return agent
}

func (p *controllerSandboxPods) agentsLine() string {
	seen := p.launchers.agents.role(idleRigControllerPod, string(claim.RoleController))
	var lines []string
	for _, generation := range slices.Sorted(maps.Keys(seen.Connections)) {
		agent := p.agent(generation)
		lines = append(lines, fmt.Sprintf("g%d connections=%d registered=%t ended=%t", generation, agent.connections, agent.registered, agent.ended))
	}
	return "[" + strings.Join(lines, ", ") + "]"
}
