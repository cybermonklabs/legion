package daemon

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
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

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/actorrequests"
	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/actorstart"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	authn "k8s.io/api/authentication/v1"
	authz "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/scheme"
)

// alertTopic is the environment of a daemon with an alert route.
func alertTopic(name string) string {
	if name == alertline.TopicVariable {
		return "projects/legion-test/topics/legion-alerts"
	}
	return ""
}

func testActorsBlock() *config.Actors {
	return &config.Actors{
		APIAddress: "https://substrate.legion.example", APITokenFile: "/var/run/secrets/substrate-api/token",
		IssueTemplate: "legion-issue", ControllerTemplate: "legion-controller", WorkerStreamHost: "stream.legion.example",
		WorkerStreamCAFile: "/etc/legion/worker-stream-ca.pem", SessionDSNFile: "/var/run/legion/session-store/dsn", DaemonDSNFile: "/etc/legion/actor-store/dsn",
		Env:               map[string]string{"PI_CONFIG_FILES": "/etc/legion/operator.json", "LEGION_MODEL_ROUTE": "gateway"},
		ActorTokenIssuers: []config.ActorTokenIssuer{{URL: "https://issuer.legion.example"}},
		TokenRoutes: config.ActorTokenRoutes{
			Launcher: "https://launcher-token.legion.example", ModelGateway: "https://model-token.legion.example",
			Cipher: "https://cipher-token.legion.example",
		},
		Egress: config.ActorEgress{
			EnvoyWSS: config.ActorEndpoint{Host: "envoy-wss.legion.example", Port: 443}, EnvoyListener: config.ActorEndpoint{Host: "envoy.legion.example", Port: 443},
			Dispatch: config.ActorEndpoint{Host: "dispatch.legion.example", Port: 443}, CipherAPI: config.ActorEndpoint{Host: "cipher.legion.example", Port: 8443},
		},
	}
}

// The daemon reads the actors block into the runtime's build: the verifier of each launcher's
// actor token, and a start that dials the worker stream over WSS at the stream's DNS name. A Codex
// start reads the Responses gateway's base URL and model from the block's env, as a pod's Codex
// start reads them from the pod's env. The plan builds the runtime when the supervision opens, or
// takes an override. The runtime reads the issue's plan agents, the slots of its claims that are
// not over and name a role, and the Apps of its roles, which an actor's slots come from, and the
// branches of its running tasks, which its workspace provision restores (sandbox initEnvironment).
// It reads a claim's stored process, whose end is not recorded, to refresh a running role's gh
// files after a restart (sandbox refreshGitHubCredentials reads the stored claims).
func TestTheDaemonBuildsTheActorRuntimeFromItsActorsBlock(t *testing.T) {
	t.Parallel()
	cfg := config.Config{
		Project: "LEGION", Bind: "127.0.0.1", WorkerStreamPort: 13371, DaemonURL: "http://legion-daemon.legion.svc.cluster.local:8080",
		EnvoyURL: "http://envoy-listener.envoy.svc.cluster.local:9020", NatsURLs: []string{"nats://envoy-hub.envoy.svc.cluster.local:4222"},
		DispatchURL:       "http://dispatch-stg.dispatch.svc.cluster.local:8766",
		WorkerBootTimeout: 2 * time.Minute, WorkerBootRegistrationDeadlineIntervals: 3, WorkerStopTimeout: 45 * time.Second,
		Runtime:         config.Runtime{Name: config.RuntimeActors, Actors: testActorsBlock()},
		RoleConfigFiles: map[claim.Role][]string{claim.RoleReviewer: {"/etc/legion/reviewer.json"}},
	}
	if _, err := readActors(config.Config{Runtime: config.Runtime{Name: config.RuntimeActors}}, alertTopic); err == nil {
		t.Fatal("control: readActors of a config with no actors block took it, want a refusal")
	}
	// The review's round-2 finding 15: a daemon with no alert route would take no drain that it did not ask for, so
	// its actors runtime is refused at load, naming the variables that set the route. Control: readActors that reads
	// no alert route.
	for _, env := range []func(string) string{
		func(string) string { return "" },
		func(name string) string { return map[string]string{"LEGION_ALERT_SNS_TOPIC_ARN": ""}[name] },
	} {
		if _, err := readActors(cfg, env); err == nil || !strings.Contains(err.Error(), "LEGION_ALERT_TOPIC") || !strings.Contains(err.Error(), "LEGION_ALERT_SNS_TOPIC_ARN") {
			t.Fatalf("readActors of a daemon whose environment names no alert route = %v, want a refusal naming LEGION_ALERT_TOPIC and LEGION_ALERT_SNS_TOPIC_ARN", err)
		}
	}
	if _, err := readActors(cfg, func(name string) string {
		return map[string]string{"LEGION_ALERT_SNS_TOPIC_ARN": "arn:aws:sns:us-west-2:123456789012:legion-alerts"}[name]
	}); err != nil {
		t.Fatalf("readActors of a daemon whose environment names an SNS alert topic = %v, want it read", err)
	}
	reads, err := readActors(cfg, alertTopic)
	if err != nil {
		t.Fatal(err)
	}
	if reads.verifier == nil || reads.block != cfg.Runtime.Actors {
		t.Fatalf("reads = %+v, want the block and a verifier of its issuers", reads)
	}
	start := reads.start
	switch {
	case start.Connect != "wss://stream.legion.example:443/stream":
		t.Errorf("Connect = %q, want WSS to the stream's DNS name at 443 and the stream's path", start.Connect)
	case start.Legion != "/opt/legion/bin/legion" || start.GH != "/usr/local/bin/gh":
		t.Errorf("Legion, GH = %q, %q, want the worker image's", start.Legion, start.GH)
	case start.DaemonURL != "https://stream.legion.example" || start.EnvoyURL != "https://envoy.legion.example" ||
		start.DispatchURL != "https://dispatch.legion.example" || !slices.Equal(start.NATSURLs, []string{"wss://envoy-wss.legion.example:443"}):
		t.Errorf("start addresses = %q, %q, %q, %q; want the block's: the worker stream's name, Envoy's listener, Dispatch and Envoy's WSS",
			start.DaemonURL, start.EnvoyURL, start.DispatchURL, start.NATSURLs)
	case start.BootTimeout != cfg.WorkerBootTimeout || start.RegistrationIntervals != 3:
		t.Errorf("BootTimeout, RegistrationIntervals = %s, %d, want the config's", start.BootTimeout, start.RegistrationIntervals)
	case start.ModelToken.Route != "https://model-token.legion.example":
		t.Errorf("ModelToken = %+v, want the model gateway's token route", start.ModelToken)
	case start.StreamCAFile != "/etc/legion/worker-stream-ca.pem" || start.SessionDSNFile != "/var/run/legion/session-store/dsn":
		t.Errorf("StreamCAFile, SessionDSNFile = %q, %q, want the block's files", start.StreamCAFile, start.SessionDSNFile)
	case !slices.Equal(start.Operator, []string{"LEGION_MODEL_ROUTE=gateway", "PI_CONFIG_FILES=/etc/legion/operator.json"}):
		t.Errorf("Operator = %q, want the block's env as NAME=value, by name", start.Operator)
	case !slices.Equal(start.RoleConfigFiles[claim.RoleReviewer], []string{"/etc/legion/reviewer.json"}):
		t.Errorf("RoleConfigFiles = %v, want the config's role_config_files", start.RoleConfigFiles)
	case start.AgentSecretsURL != "https://cipher.legion.example:8443" || start.AgentSecretsKeyDir != "/var/run/legion/agent-secrets":
		t.Errorf("AgentSecretsURL, AgentSecretsKeyDir = %q, %q, want the origin of egress.cipher_api and a pod's broker key directory",
			start.AgentSecretsURL, start.AgentSecretsKeyDir)
	}
	if start.Codex.BaseURL != "" || start.Codex.Model != "" {
		t.Errorf("a block whose env names no Responses gateway gives the start Codex %+v, want none", start.Codex)
	}
	codex := *cfg.Runtime.Actors
	codex.Env = map[string]string{runtime.CodexURLVariable: "https://models.legion.example/v1", runtime.CodexModelVariable: "codex-example"}
	if got := actorStartInput(cfg, &codex).Codex; got.BaseURL != "https://models.legion.example/v1" || got.Model != "codex-example" {
		t.Errorf("a block whose env names the Responses gateway gives the start Codex %+v, want its base URL and model", got)
	}
	p := &plan{project: "legion"}
	prepareActors(cfg, overrides{}, reads, quietLogger(), p)
	if p.newRuntime == nil || p.setAgentRuns == nil || p.stream != "tcp://127.0.0.1:13371" || p.probe != nil {
		t.Fatalf("plan stream %q, runtime set %t, agent runs set %t, probe set %t; want the stream, the actor factory and no image probe",
			p.stream, p.newRuntime != nil, p.setAgentRuns != nil, p.probe != nil)
	}
	called := false
	override := func(context.Context, *stream.Listener, string, appauth.Source, appauth.RoleApps,
		func(context.Context, string) (ghrepo.Repository, string, error), *store.Store, func() []ghrepo.Repository, func() bool) (runtime.Runtime, error) {
		called = true
		return nil, nil
	}
	overridden := &plan{project: "legion"}
	prepareActors(cfg, overrides{runtime: override}, reads, quietLogger(), overridden)
	if _, _ = overridden.newRuntime(context.Background(), nil, "", nil, appauth.RoleApps{}, nil, nil, nil, nil); !called {
		t.Fatal("the plan did not take the runtime override")
	}
	projectToken, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	slotToken := func(slot claim.Agent) claim.Token {
		token, err := claim.AgentToken(projectToken, "LEGION-7", slot)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	held := heldSlots([]supervise.Claim{
		{Token: slotToken("reviewer-2"), Role: claim.RoleReviewer},
		{Token: slotToken("auditor-1"), Role: "auditor", State: supervise.StateQueued, Over: true},
		{Token: slotToken("tester-3")},
	})
	if len(held) != 1 || held["reviewer-2"] != claim.RoleReviewer {
		t.Errorf("the held slots are %v, want only reviewer-2's: a claim that is over, or names no role, holds no slot", held)
	}
	repo := ghrepo.MustParse("sjawhar/legion")
	loc := &runtime.Locator{Runtime: runtime.RuntimeActors, Claim: slotToken("tester-3"), Incarnation: "actor-1/2"}
	running := supervise.Claim{Token: loc.Claim, Role: claim.RoleTester, Generation: 2, Locator: loc, WorkingRepository: &repo}
	if process, found, err := storedProcess(running, true, nil); err != nil || !found || process.Locator != *loc || process.Role != claim.RoleTester || process.Repository != repo {
		t.Errorf("the stored process of a running claim = %+v, %t, %v; want its locator, role and repository", process, found, err)
	}
	ended := running
	ended.ProcessEnded = supervise.EndedProcess{At: time.Unix(1, 0), Generation: 2, Incarnation: loc.Incarnation}
	if _, found, err := storedProcess(ended, true, nil); found || err != nil {
		t.Errorf("the stored process of a claim whose process ended = found %t, %v; want none", found, err)
	}
	factory := prepareActors(cfg, overrides{}, reads, quietLogger(), &plan{project: "legion"})
	factory.roleApps = appauth.RoleApps{Plan: func(context.Context, string, claim.Role) (appauth.Planned, error) { return appauth.Planned{}, nil }}
	if opts := factory.options(substrate.New(nil), nil, nil); opts.PlanAgents == nil || opts.HeldSlots == nil || opts.RoleApps.Plan == nil || opts.TaskBranches == nil || opts.ClaimProcess == nil {
		t.Errorf("the runtime reads plan agents %t, held slots %t, role Apps %t, running task branches %t, stored processes %t; want each",
			opts.PlanAgents != nil, opts.HeldSlots != nil, opts.RoleApps.Plan != nil, opts.TaskBranches != nil, opts.ClaimProcess != nil)
	}
}

// A role in an actor is told the addresses an actor reaches through the egress gateway, from the
// actors block: the daemon's API at the worker stream's DNS name, which the gateway passes through
// to the daemon's API server, Envoy's listener, Envoy's WSS and Dispatch. The daemon's own addresses
// in its config are cluster-local, which no actor reaches, and none of them reaches the start frame.
func TestARoleInAnActorIsToldTheAddressesAnActorReaches(t *testing.T) {
	t.Parallel()
	cfg := config.Config{
		Project: "LEGION", DaemonURL: "http://legion-daemon.legion.svc.cluster.local:8080",
		EnvoyURL: "http://envoy-listener.envoy.svc.cluster.local:9020", NatsURLs: []string{"nats://envoy-hub.envoy.svc.cluster.local:4222"},
		DispatchURL: "http://dispatch-stg.dispatch.svc.cluster.local:8766",
		Runtime:     config.Runtime{Name: config.RuntimeActors, Actors: testActorsBlock()},
	}
	block := *cfg.Runtime.Actors
	block.Egress.Dispatch.Port = 8766
	rolePrompt := filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(rolePrompt, []byte("You are the controller.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name     string
		block    *config.Actors
		dispatch string
	}{
		{"the block's Dispatch at 443", cfg.Runtime.Actors, "https://dispatch.legion.example"},
		{"the block's Dispatch at another port", &block, "https://dispatch.legion.example:8766"},
	} {
		in := actorStartInput(cfg, c.block)
		in.Spec = runtime.SpawnSpec{Claim: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController, Generation: 1,
			BootToken: "boot-controller-g1", Prompt: runtime.PromptParts{RolePromptPaths: []string{rolePrompt},
				Addressing: "Legion addressing: your role topic is `notifications.role.controller`."}}
		in.Project, in.ActorUID, in.StopGrace = "legion", "5b1f3c9e-0000-4000-8000-000000000001", 45*time.Second
		frame, err := actorstart.Frame(in)
		if err != nil {
			t.Fatalf("%s: Frame = %v", c.name, err)
		}
		for name, want := range map[string]string{
			"LEGION_DAEMON_URL": "https://stream.legion.example",
			"ENVOY_URL":         "https://envoy.legion.example",
			"ENVOY_NATS_URL":    "wss://envoy-wss.legion.example:443",
			"DISPATCH_URL":      c.dispatch,
		} {
			if !slices.Contains(frame.Env, name+"="+want) {
				t.Errorf("%s: the start frame's env does not hold %s=%s", c.name, name, want)
			}
		}
		encoded, err := json.Marshal(frame)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(encoded), "svc.cluster.local") {
			t.Errorf("%s: the start frame names a cluster-local address of the daemon's config, which no actor reaches: %s", c.name, encoded)
		}
	}
}

const operatorsKubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: agent-infra
  cluster: {server: "https://127.0.0.1:6443", insecure-skip-tls-verify: true}
users:
- name: legion
  user: {token: daemon-token}
contexts:
- name: ops
  context: {cluster: agent-infra, user: legion}
current-context: ops
`

// The daemon reads the actors block's operators into the operator route, which it serves beside the
// worker stream over its actor runtime, and into the runtime's rescue: the claim writer's client with
// the daemon's token file and the block's roots, the copy, and the rescue placement of each worker
// class the block names. A daemon whose block names no operators, or that serves no worker stream,
// serves no route and rescues nothing.
func TestTheDaemonServesTheOperatorRouteFromItsActorsBlock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	kubeconfig, caFile := filepath.Join(dir, "kubeconfig"), filepath.Join(dir, "claims-ca.pem")
	writer := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(writer.Close)
	if err := os.WriteFile(kubeconfig, []byte(operatorsKubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: writer.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	withOps := func(edit func(*config.ActorOperators)) config.Config {
		block := testActorsBlock()
		block.Operators = &config.ActorOperators{
			Kubeconfig: kubeconfig, Context: "ops", ClaimWriter: writer.URL, ClaimWriterCAFile: caFile,
			ClaimTokenFile: "/var/run/secrets/actor-claim-writer/token",
			RescueImage:    "us-docker.pkg.dev/theorem/rescue/tar@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			RescuePlacements: map[string]config.RescuePlacement{"mvm-8g": {
				NodeSelector: map[string]string{"ate.theorem.dev/worker-class": "mvm-8g"},
				Tolerations:  []config.RescueToleration{{Key: "ate.dev/sandboxClass", Operator: "Equal", Value: "microvm", Effect: "NoSchedule"}},
			}},
		}
		if edit != nil {
			edit(block.Operators)
		}
		return config.Config{Project: "LEGION", Bind: "127.0.0.1", WorkerStreamPort: 13373, WorkerStopTimeout: 45 * time.Second,
			Runtime: config.Runtime{Name: config.RuntimeActors, Actors: block}}
	}

	plainCfg := withOps(nil)
	plainCfg.Runtime.Actors.Operators = nil
	plain, err := readActors(plainCfg, alertTopic)
	if err != nil || plain.operators != nil {
		t.Fatalf("control: a block with no operators: operators = %+v, %v, want none", plain.operators, err)
	}
	plainPlan := &plan{project: "legion"}
	if opts := prepareActors(plainCfg, overrides{}, plain, quietLogger(), plainPlan).options(substrate.New(nil), nil, nil); opts.Rescue != nil || plainPlan.actorOperators != nil {
		t.Fatalf("control: a block with no operators gives the runtime a rescue (%t) or the plan a route (%t)", opts.Rescue != nil, plainPlan.actorOperators != nil)
	}

	cfg := withOps(nil)
	reads, err := readActors(cfg, alertTopic)
	if err != nil {
		t.Fatal(err)
	}
	ops := reads.operators
	if ops == nil || ops.caller == nil || ops.rescue == nil || ops.rescue.Copy == nil || ops.rescue.RemovePod == nil {
		t.Fatalf("operators = %+v, want the route's admission and a rescue's claims, copy and pod removal", ops)
	}
	wantPlacement := actorrequests.Placement{NodeSelector: map[string]string{"ate.theorem.dev/worker-class": "mvm-8g"},
		Tolerations: []corev1.Toleration{{Key: "ate.dev/sandboxClass", Operator: corev1.TolerationOpEqual, Value: "microvm", Effect: corev1.TaintEffectNoSchedule}}}
	if class, placement, err := ops.rescue.Placements.For("mvm-8g-default"); err != nil || class != "mvm-8g" ||
		!reflect.DeepEqual(placement, wantPlacement) {
		t.Fatalf("the rescue's placement of the pool mvm-8g-default = %q, %+v, %v; want the class mvm-8g and %+v", class, placement, err, wantPlacement)
	}
	claims, ok := ops.rescue.Claims.(actorrequests.ClaimClient)
	if !ok || claims.Origin != writer.URL || claims.TokenFile != "/var/run/secrets/actor-claim-writer/token" || claims.HTTP == nil {
		t.Fatalf("the rescue's claims = %#v, want the claim writer's client with the daemon's token file", ops.rescue.Claims)
	}
	if response, err := claims.HTTP.Get(writer.URL); err != nil {
		t.Errorf("the claim writer's client does not trust the block's roots: %v", err)
	} else {
		_ = response.Body.Close()
	}
	p := &plan{project: "legion"}
	factory := prepareActors(cfg, overrides{}, reads, quietLogger(), p)
	if p.actorOperators != ops || factory.options(substrate.New(nil), nil, nil).Rescue != ops.rescue {
		t.Fatal("the plan or the actor runtime does not take the block's operators")
	}
	rt, err := factory.runtime(substrate.New(nil), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		tls bool
		ops *actorOperators
	}{"a daemon with no worker stream": {false, ops}, "a block with no operators": {true, nil}} {
		if route, err := operatorRoute(tc.tls, tc.ops, rt, quietLogger()); route != nil || err != nil {
			t.Errorf("%s: operatorRoute = %v, %v, want no route", name, route, err)
		}
	}
	if _, err := operatorRoute(true, ops, nil, quietLogger()); err == nil || !strings.Contains(err.Error(), "serves no operator requests") {
		t.Errorf("operatorRoute over a runtime that serves no operator requests = %v, want a refusal", err)
	}
	route, err := operatorRoute(true, ops, rt, quietLogger())
	if err != nil || route == nil {
		t.Fatalf("operatorRoute = %v, %v, want the route", route, err)
	}
	recorder := httptest.NewRecorder()
	route.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, actorrequests.Path, strings.NewReader(`{"op":"suspend"}`)))
	if recorder.Code != http.StatusUnauthorized {
		t.Errorf("the route's answer to a request with no token = %d %s, want 401", recorder.Code, recorder.Body)
	}

	for name, tc := range map[string]struct {
		edit func(*config.ActorOperators)
		want string
	}{
		"a kubeconfig that is missing":  {func(o *config.ActorOperators) { o.Kubeconfig = filepath.Join(dir, "absent") }, "runtime.actors.operators.kubeconfig"},
		"a CA file with no certificate": {func(o *config.ActorOperators) { o.ClaimWriterCAFile = kubeconfig }, "claim_writer_ca_file " + kubeconfig + " holds no PEM certificate"},
		"a copy image by tag":           {func(o *config.ActorOperators) { o.RescueImage = "us-docker.pkg.dev/theorem/rescue/tar:v1" }, "is not pinned by digest"},
		"no rescue placement":           {func(o *config.ActorOperators) { o.RescuePlacements = nil }, "rescue_placements names no worker class"},
		"a toleration by Exists": {func(o *config.ActorOperators) {
			o.RescuePlacements = map[string]config.RescuePlacement{"mvm-8g": {NodeSelector: map[string]string{"ate.theorem.dev/worker-class": "mvm-8g"},
				Tolerations: []config.RescueToleration{{Key: "ate.dev/sandboxClass", Operator: "Exists", Effect: "NoSchedule"}}}}
		}, "rescue_placements.mvm-8g: the rescue placement's toleration"},
	} {
		if _, err := readActors(withOps(tc.edit), alertTopic); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: readActors = %v, want an error naming %q", name, err, tc.want)
		}
	}
}

// The actor runtime that the daemon builds answers SuspendHold from the daemon's one read of own-job
// waits, the read the task reconcile updates: an actor is held while an agent in it waits for its own
// job, and free once the read finds the wait ended.
//
// Control: a factory that gives the runtime no read holds the actor after the wait ended.
func TestTheActorRuntimeHoldsASuspendByTheDaemonsOwnJobRead(t *testing.T) {
	t.Parallel()
	cfg := config.Config{
		Project: "LEGION", Bind: "127.0.0.1", WorkerStreamPort: 13372, WorkerStopTimeout: 45 * time.Second,
		Runtime: config.Runtime{Name: config.RuntimeActors, Actors: testActorsBlock()},
	}
	reads, err := readActors(cfg, alertTopic)
	if err != nil {
		t.Fatal(err)
	}
	p := &plan{project: "legion", ownJobPods: &ownJobPods{}}
	factory := prepareActors(cfg, overrides{}, reads, quietLogger(), p)
	if factory == nil || factory.ownJob != p.ownJobPods {
		t.Fatal("the actor factory does not take the plan's read of own-job waits")
	}
	rt, err := factory.runtime(substrate.New(nil), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	launch := ownJobLaunch("LEGION-404")
	if got := rt.SuspendHold(launch.Issue); got != actors.HoldOwnJob {
		t.Fatalf("SuspendHold of an issue the task reconcile has not read = %q, want %q", got, actors.HoldOwnJob)
	}
	p.ownJobPods.read(waitsOn(launch, openWaitOf(launch, &yes)), []store.SavedTaskLaunch{launch})
	if got := rt.SuspendHold(launch.Issue); got != actors.HoldOwnJob {
		t.Fatalf("SuspendHold while the agent waits for its own job = %q, want %q", got, actors.HoldOwnJob)
	}
	ended := openWaitOf(launch, &yes)
	ended.Current = false
	p.ownJobPods.read(waitsOn(launch, ended), []store.SavedTaskLaunch{launch})
	if got := rt.SuspendHold(launch.Issue); got != "" {
		t.Fatalf("SuspendHold after the wait ended = %q, want none", got)
	}
}

// The actor runtime's owner store over the daemon's store keeps the store's records of the
// project and answers each refusal with the runtime's own error, which the runtime reads.
func TestTheActorOwnerStoreRefusesAsTheActorRuntimeReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	for _, issue := range []struct{ key, tree string }{{"TEST-1", "TEST-1"}, {"TEST-2", "TEST-1"}, {"TEST-3", "TEST-3"}} {
		putOutboxIssue(t, pool, records, record.Issue{Key: issue.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: testpg.Project, Tree: issue.tree, Title: issue.key, Phase: phase.Planning, Generation: 1, Status: "in_progress"})
	}
	owners := actorOwners{st: st, project: testpg.Project}
	const atespace = "legion-test"
	reserve := func(kind actors.OwnerKind, key, name string) (actors.Owner, bool, error) {
		return owners.Reserve(ctx, actors.Owner{Atespace: atespace, Name: name, RequestID: uuid.NewString(), Kind: kind, Key: key, Template: "legion-issue"})
	}
	if _, _, err := owners.Reserve(ctx, actors.Owner{Atespace: atespace, Name: "test-1-eeeeeeee", Kind: actors.OwnerIssue, Key: "TEST-1",
		Template: "legion-issue"}); err == nil {
		t.Fatal("Reserve with no request ID = nil, want a refusal: the record holds its create's request ID before the create")
	}
	if _, _, err := reserve(actors.OwnerIssue, "TEST-9", "test-9-aaaaaaaa"); !errors.Is(err, actors.ErrIssueNotInProject) {
		t.Fatalf("Reserve of an issue the project has not = %v, want ErrIssueNotInProject", err)
	}
	first, inserted, err := reserve(actors.OwnerIssue, "TEST-1", "test-1-aaaaaaaa")
	if err != nil || !inserted || first.UID != "" || first.Deleting() || first.Revision == 0 || first.CreatedAt.IsZero() {
		t.Fatalf("Reserve = %+v, %t, %v; want a new unbound record", first, inserted, err)
	}
	if again, inserted, err := reserve(actors.OwnerIssue, "TEST-1", "test-1-bbbbbbbb"); err != nil || inserted || again.Name != first.Name {
		t.Fatalf("a second Reserve of TEST-1 = %+v, %t, %v; want its live record", again, inserted, err)
	}
	if _, _, err := reserve(actors.OwnerIssue, "TEST-2", "test-1-aaaaaaaa"); !errors.Is(err, actors.ErrNameTaken) {
		t.Fatalf("Reserve of a name another record holds = %v, want ErrNameTaken", err)
	}
	if controller, _, err := reserve(actors.OwnerController, testpg.Project, "controller-aaaaaaaa"); err != nil || controller.Key != testpg.Project {
		t.Fatalf("Reserve of the controller = %+v, %v; want its record keyed by the project", controller, err)
	}
	if live, ok, err := owners.Live(ctx, actors.OwnerController, testpg.Project); err != nil || !ok || live.Name != "controller-aaaaaaaa" {
		t.Fatalf("Live of the controller = %+v, %t, %v", live, ok, err)
	}

	if first.RequestID == "" {
		t.Fatalf("Reserve = %+v, want the record's create request ID", first)
	}
	bound, err := owners.Bind(ctx, atespace, first.Name, "uid-1")
	if err != nil || bound.UID != "uid-1" || bound.RequestID != first.RequestID {
		t.Fatalf("Bind = %+v, %v; want uid-1 and the reservation's request ID %s", bound, err, first.RequestID)
	}
	answer := actors.Answer{Activation: "activation-1", Volumes: []string{"volume-1"}, WorkerPool: "mvm-8g-a"}
	if _, err := owners.RecordActor(ctx, "uid-1", bound.Revision-1, answer); !errors.Is(err, actors.ErrOwnerChanged) {
		t.Fatalf("RecordActor at a stale revision = %v, want ErrOwnerChanged", err)
	}
	answered, err := owners.RecordActor(ctx, "uid-1", bound.Revision, answer)
	if err != nil || answered.Activation != "activation-1" || !slices.Equal(answered.Volumes, []string{"volume-1"}) || answered.WorkerPool != "mvm-8g-a" ||
		answered.Revision == bound.Revision {
		t.Fatalf("RecordActor = %+v, %v; want activation-1, [volume-1] and the worker pool mvm-8g-a at a new revision", answered, err)
	}
	if read, ok, err := owners.ByUID(ctx, "uid-1"); err != nil || !ok || read.Activation != "activation-1" || !slices.Equal(read.Volumes, []string{"volume-1"}) ||
		read.WorkerPool != "mvm-8g-a" {
		t.Fatalf("ByUID after RecordActor = %+v, %t, %v; want the recorded activation, volumes and worker pool", read, ok, err)
	}
	bound = answered
	if _, err := owners.Bind(ctx, atespace, first.Name, "uid-other"); !errors.Is(err, actors.ErrUIDBound) {
		t.Fatalf("Bind of another UID = %v, want ErrUIDBound", err)
	}
	if byUID, ok, err := owners.ByUID(ctx, "uid-1"); err != nil || !ok || byUID.Key != "TEST-1" {
		t.Fatalf("ByUID = %+v, %t, %v", byUID, ok, err)
	}
	if tree, err := owners.Tree(ctx, "TEST-1"); err != nil || len(tree) != 1 || tree[0].UID != "uid-1" {
		t.Fatalf("Tree TEST-1 = %+v, %v; want the one bound record", tree, err)
	}
	if _, err := owners.MarkDeleted(ctx, "uid-1", actors.DeleteCleanup); !errors.Is(err, actors.ErrNotDeleting) {
		t.Fatalf("MarkDeleted of a record not intended deleted = %v, want ErrNotDeleting", err)
	}
	if _, err := owners.MarkDeleting(ctx, "uid-1", bound.Revision-1, actors.DeleteCleanup); !errors.Is(err, actors.ErrOwnerChanged) {
		t.Fatalf("MarkDeleting at a stale revision = %v, want ErrOwnerChanged", err)
	}
	deleting, err := owners.MarkDeleting(ctx, "uid-1", bound.Revision, actors.DeleteCleanup)
	if err != nil || deleting.DeleteReason != actors.DeleteCleanup {
		t.Fatalf("MarkDeleting = %+v, %v; want intended deleted for cleanup", deleting, err)
	}
	if _, err := owners.MarkDeleting(ctx, "uid-1", deleting.Revision, actors.DeleteRescued); !errors.Is(err, actors.ErrDeleteReason) {
		t.Fatalf("MarkDeleting for another reason = %v, want ErrDeleteReason", err)
	}
	if _, _, err := reserve(actors.OwnerIssue, "TEST-1", "test-1-cccccccc"); !errors.Is(err, actors.ErrOwnerDeleting) {
		t.Fatalf("Reserve while the live record is intended deleted = %v, want ErrOwnerDeleting", err)
	}
	if _, err := owners.MarkDeleted(ctx, "uid-1", actors.DeleteRescued); !errors.Is(err, actors.ErrDeleteReason) {
		t.Fatalf("MarkDeleted for another reason = %v, want ErrDeleteReason", err)
	}
	if still, ok, err := owners.ByUID(ctx, "uid-1"); err != nil || !ok || !still.Deleting() {
		t.Fatalf("after MarkDeleted for another reason, ByUID = %+v, %t, %v; want the record live and intended deleted", still, ok, err)
	}
	if _, err := owners.MarkDeleted(ctx, "uid-1", actors.DeleteCleanup); err != nil {
		t.Fatalf("MarkDeleted = %v", err)
	}
	if _, ok, err := owners.ByUID(ctx, "uid-1"); err != nil || ok {
		t.Fatalf("ByUID of a closed record = %t, %v; want none", ok, err)
	}
	if _, err := owners.Bind(ctx, atespace, first.Name, "uid-1"); !errors.Is(err, actors.ErrOwnerClosed) {
		t.Fatalf("Bind of a closed record = %v, want ErrOwnerClosed", err)
	}

	next, inserted, err := reserve(actors.OwnerIssue, "TEST-1", "test-1-dddddddd")
	if err != nil || !inserted {
		t.Fatalf("Reserve after the close = %+v, %t, %v; want a new record", next, inserted, err)
	}
	if _, err := owners.Bind(ctx, atespace, next.Name, "uid-1"); !errors.Is(err, actors.ErrUIDTaken) {
		t.Fatalf("Bind of a UID a closed record holds = %v, want ErrUIDTaken", err)
	}
	if closed, err := owners.CloseUnbound(ctx, atespace, next.Name); err != nil || closed.UID != "" {
		t.Fatalf("CloseUnbound = %+v, %v", closed, err)
	}
	if list, err := owners.List(ctx); err != nil || len(list) != 1 || list[0].Kind != actors.OwnerController {
		t.Fatalf("List = %+v, %v; want the controller's record alone", list, err)
	}
	if _, err := owners.CloseUnbound(ctx, atespace, "nobody-aaaaaaaa"); !errors.Is(err, actors.ErrNoOwner) {
		t.Fatalf("CloseUnbound of a name no record holds = %v, want ErrNoOwner", err)
	}
}

// The owner store records each phase of a transition and reads back, for the daemon's start, each
// live record that holds one or is intended suspended, of an issue and of the controller; a record
// of an actor that runs with no transition is not read back. A transition keeps the activation and
// the volumes that a lifecycle answer wrote. Control: the record of the issue actor that runs, with
// no transition, is not among the sleeps.
func TestTheActorOwnerStoreRecordsTransitionsAndKeepsWhatAgentSubstrateAnswered(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	for _, key := range []string{"TEST-1", "TEST-2"} {
		putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: testpg.Project, Tree: key, Title: key, Phase: phase.Planning, Generation: 1, Status: "in_progress"})
	}
	owners := actorOwners{st: st, project: testpg.Project}
	const atespace = "legion-test"
	bind := func(kind actors.OwnerKind, key, name, uid string) actors.Owner {
		t.Helper()
		if _, _, err := owners.Reserve(ctx, actors.Owner{Atespace: atespace, Name: name, RequestID: uuid.NewString(), Kind: kind, Key: key,
			Template: "legion-issue"}); err != nil {
			t.Fatal(err)
		}
		bound, err := owners.Bind(ctx, atespace, name, uid)
		if err != nil {
			t.Fatal(err)
		}
		return bound
	}
	issue := bind(actors.OwnerIssue, "TEST-1", "test-1-aaaaaaaa", "uid-1")
	running := bind(actors.OwnerIssue, "TEST-2", "test-2-aaaaaaaa", "uid-2")
	controller := bind(actors.OwnerController, testpg.Project, "controller-aaaaaaaa", "uid-c")

	issue, err = owners.RecordActor(ctx, issue.UID, issue.Revision, actors.Answer{Activation: "activation-1", Volumes: []string{"volume-1"}})
	if err != nil {
		t.Fatal(err)
	}
	suspending := actors.Sleep{Suspended: true, Transition: "suspend/one", Phase: actors.SleepSuspending}
	issue, err = owners.RecordSleep(ctx, issue.UID, issue.Revision, suspending)
	if err != nil {
		t.Fatal(err)
	}
	if issue.Activation != "activation-1" || !slices.Equal(issue.Volumes, []string{"volume-1"}) {
		t.Fatalf("the record after RecordSleep holds activation %q and volumes %q, want the answer's activation-1 and [volume-1]", issue.Activation, issue.Volumes)
	}
	if _, err := owners.RecordSleep(ctx, issue.UID, issue.Revision-1, actors.Sleep{}); !errors.Is(err, actors.ErrOwnerChanged) {
		t.Fatalf("RecordSleep at a stale revision = %v, want ErrOwnerChanged", err)
	}
	deadline := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	if _, err := owners.RecordSleep(ctx, controller.UID, controller.Revision, actors.Sleep{Suspended: true, Deadline: deadline}); err != nil {
		t.Fatal(err)
	}
	if _, err := owners.RecordSleep(ctx, running.UID, running.Revision, actors.Sleep{}); err != nil {
		t.Fatal(err)
	}
	sleeps, err := owners.Sleeps(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]actors.Sleep{}
	for _, sleep := range sleeps {
		got[sleep.Owner.UID] = sleep.Sleep
	}
	issueSleep := got["uid-1"]
	since := issueSleep.Since
	issueSleep.Since = time.Time{}
	if len(got) != 2 || issueSleep != suspending || since.IsZero() || !got["uid-c"].Suspended || !got["uid-c"].Deadline.Equal(deadline) || got["uid-c"].Transition != "" {
		t.Fatalf("Sleeps = %+v, want the issue's suspend in its phase, with the time it took the suspend, and the controller suspended until %s", got, deadline)
	}
	if _, ok := got["uid-2"]; ok {
		t.Fatalf("control: Sleeps holds the record of the actor that runs with no transition: %+v", got["uid-2"])
	}
}

// actorSuspends is the Agent Substrate of a booted daemon's actor runtime in a test: SuspendActor
// answers the actor SUSPENDED, with no activation, and counts each call. No other call is expected,
// and each is refused.
type actorSuspends struct {
	mu        sync.Mutex
	suspended []substrate.Ref
}

var errOnlySuspends = errors.New("this test's Agent Substrate serves only SuspendActor")

func (s *actorSuspends) CreateActor(context.Context, string, string, string, string) (substrate.Actor, error) {
	return substrate.Actor{}, errOnlySuspends
}

func (s *actorSuspends) DeleteActor(context.Context, substrate.Ref) error { return errOnlySuspends }

func (s *actorSuspends) SuspendActor(_ context.Context, ref substrate.Ref) (substrate.Actor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.suspended = append(s.suspended, ref)
	return substrate.Actor{Ref: ref, Template: "legion-controller", State: substrate.StateSuspended, Volumes: []string{"volume-1"}, WorkerPool: "mvm-8g-default"}, nil
}

func (s *actorSuspends) ResumeActor(context.Context, substrate.Ref) (substrate.Actor, error) {
	return substrate.Actor{}, errOnlySuspends
}

func (s *actorSuspends) RevertActor(context.Context, substrate.Ref) (substrate.Actor, error) {
	return substrate.Actor{}, errOnlySuspends
}

func (s *actorSuspends) UpdateActor(context.Context, substrate.Ref, string, string) (substrate.Actor, error) {
	return substrate.Actor{}, errOnlySuspends
}

func (s *actorSuspends) PutEgressPolicy(context.Context, substrate.Ref, []substrate.Rule) error {
	return errOnlySuspends
}

func (s *actorSuspends) calls() []substrate.Ref {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.suspended)
}

// reviewingCluster is the Kubernetes API of an operators block's cluster, over TLS, as far as the
// operator route asks it: it answers each TokenReview and SubjectAccessReview as a kube-apiserver
// does, in whichever encoding the client sends. dev-box-token is dev-box@theorem-agent-infra's. A
// review is allowed only for atespace: sessions suspend, and operators operate while operate holds.
func reviewingCluster(t *testing.T, atespace string, operate *atomic.Bool) *httptest.Server {
	t.Helper()
	decode := scheme.Codecs.UniversalDeserializer()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		object, _, err := decode.Decode(body, nil, nil)
		if err != nil {
			t.Errorf("the cluster could not read the body of %s %s (%s): %v", r.Method, r.URL.Path, r.Header.Get("Content-Type"), err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var answer any
		switch review := object.(type) {
		case *authn.TokenReview:
			review.APIVersion, review.Kind = "authentication.k8s.io/v1", "TokenReview"
			review.Status = authn.TokenReviewStatus{Authenticated: review.Spec.Token == "dev-box-token",
				User: authn.UserInfo{Username: "dev-box@theorem-agent-infra.iam.gserviceaccount.com", Groups: []string{"system:authenticated"}}}
			answer = review
		case *authz.SubjectAccessReview:
			a := review.Spec.ResourceAttributes
			review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SubjectAccessReview"
			review.Status = authz.SubjectAccessReviewStatus{Allowed: a != nil && a.Name == atespace &&
				(a.Resource == "sessions" && a.Verb == "suspend" || a.Resource == "operators" && a.Verb == "operate" && operate.Load())}
			answer = review
		default:
			t.Errorf("the cluster was sent a %T at %s %s, want a TokenReview or a SubjectAccessReview", object, r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(server.Close)
	return server
}

const reviewingKubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: agent-infra
  cluster: {server: %q, insecure-skip-tls-verify: true}
users:
- name: legion
  user: {token: daemon-token}
contexts:
- name: ops
  context: {cluster: agent-infra, user: legion}
current-context: ops
`

// An operator's suspend reaches the daemon's actor runtime through the operator route that the
// daemon mounts on its TLS API. The daemon boots from its config, with runtime actors and an
// operators block whose cluster answers the reviews, and its own actor runtime over an Agent
// Substrate that serves SuspendActor. dev-box's suspend of the project's controller actor, which
// its record holds RUNNING, is sent over HTTPS to the daemon's API port. It is admitted by a
// TokenReview and two SubjectAccessReviews, the runtime sends SuspendActor for that actor, the answer
// is 200 with the actor SUSPENDED, and the owner's record then holds the actor suspended. The same
// request with the operate review refused is answered 403 and suspends nothing more.
//
// Control: a runtime whose operator suspend answers SUSPENDED and does not suspend the actor (no
// SuspendActor, the record still RUNNING), or a daemon that mounts no operator route on its API
// (404), fails this test.
func TestAnOperatorsSuspendReachesTheRealRuntimeThroughTheOperatorRoute(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	atespace, err := actors.Atespace(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	var operate atomic.Bool
	operate.Store(true)
	cluster := reviewingCluster(t, atespace, &operate)
	writer := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(writer.Close)
	dir := t.TempDir()
	kubeconfig, caFile := filepath.Join(dir, "kubeconfig"), filepath.Join(dir, "claims-ca.pem")
	if err := os.WriteFile(kubeconfig, fmt.Appendf(nil, reviewingKubeconfig, cluster.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: writer.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	block := testActorsBlock()
	block.Operators = &config.ActorOperators{
		Kubeconfig: kubeconfig, Context: "ops", ClaimWriter: writer.URL, ClaimWriterCAFile: caFile,
		ClaimTokenFile: "/var/run/secrets/actor-claim-writer/token",
		RescueImage:    "us-docker.pkg.dev/theorem/rescue/tar@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		RescuePlacements: map[string]config.RescuePlacement{"mvm-8g": {
			NodeSelector: map[string]string{"ate.theorem.dev/worker-class": "mvm-8g"},
			Tolerations:  []config.RescueToleration{{Key: "ate.dev/sandboxClass", Operator: "Equal", Value: "microvm", Effect: "NoSchedule"}},
		}},
	}
	certFile, keyFile := writeDaemonCertificate(t)
	port := strconv.Itoa(cfg.Port)
	cfg.TLSCertFile, cfg.TLSKeyFile, cfg.DaemonURL = certFile, keyFile, "https://127.0.0.1:"+port
	cfg.Runtime = config.Runtime{Name: config.RuntimeActors, Actors: block}

	suspends := &actorSuspends{}
	kept := &syncBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the daemon's log:\n%s", kept.String())
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, cfg, slog.New(slog.NewJSONHandler(kept, nil)),
			bootEnviron(cfg, overrides{listen: heldListen, getenv: alertTopic, actorSubstrate: suspends}))
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(testwait.Bounded(t, testwait.DefaultSpan, 30*time.Second)):
			t.Error("the daemon did not stop after the test ended it")
		}
	})
	caPEM, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		t.Fatal("the test's certificate is no PEM certificate")
	}
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}
	base := "https://127.0.0.1:" + port
	var last error
	if !testwait.Holds(testwait.Remaining(t), testwait.Poll, func() bool {
		select {
		case exited := <-done:
			done <- exited
			t.Fatalf("the daemon exited before it answered https /healthz: %v", exited)
		default:
		}
		response, err := client.Get(base + "/healthz")
		if err != nil {
			last = err
			return false
		}
		response.Body.Close()
		return response.StatusCode == http.StatusOK
	}) {
		t.Fatalf("the daemon never answered https /healthz: %v", last)
	}

	st, err := store.Open(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open a store on the daemon's database: %v", err)
	}
	t.Cleanup(st.Close)
	owners := actorOwners{st: st, project: cfg.Project}
	uid := uuid.NewString()
	if _, _, err := owners.Reserve(ctx, actors.Owner{Atespace: atespace, Name: "controller-aaaaaaaa", RequestID: uuid.NewString(),
		Kind: actors.OwnerController, Key: cfg.Project, Template: "legion-controller"}); err != nil {
		t.Fatal(err)
	}
	bound, err := owners.Bind(ctx, atespace, "controller-aaaaaaaa", uid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owners.RecordActor(ctx, uid, bound.Revision, actors.Answer{Activation: "activation-1", Volumes: []string{"volume-1"}, WorkerPool: "mvm-8g-default"}); err != nil {
		t.Fatal(err)
	}

	suspend := func() (int, []byte) {
		t.Helper()
		body := `{"op":"suspend","atespace":"` + atespace + `","actor_uid":"` + uid + `"}`
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, base+actorrequests.Path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer dev-box-token")
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("POST %s on the daemon's API: %v", actorrequests.Path, err)
		}
		defer response.Body.Close()
		answer, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, answer
	}
	code, answer := suspend()
	var outcome struct {
		Result actors.Outcome `json:"result"`
	}
	if code != http.StatusOK || json.Unmarshal(answer, &outcome) != nil || outcome.Result != (actors.Outcome{Actor: "controller-aaaaaaaa", UID: uid, State: "SUSPENDED"}) {
		t.Fatalf("the daemon's answer to dev-box's suspend = %d %s, want 200 with the controller actor SUSPENDED", code, answer)
	}
	want := []substrate.Ref{{Atespace: atespace, Name: "controller-aaaaaaaa", UID: uid}}
	if got := suspends.calls(); !slices.Equal(got, want) {
		t.Fatalf("Agent Substrate was sent SuspendActor for %+v, want the controller actor once: %+v", got, want)
	}
	sleeps, err := owners.Sleeps(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(sleeps, func(s actors.OwnerSleep) bool {
		return s.Owner.UID == uid && s.Sleep.Suspended && s.Sleep.Transition == ""
	}) {
		t.Fatalf("the owner records after the suspend = %+v, want the controller actor %s suspended with no transition", sleeps, uid)
	}

	operate.Store(false)
	if code, answer := suspend(); code != http.StatusForbidden {
		t.Fatalf("control: the daemon's answer with the operate review refused = %d %s, want 403", code, answer)
	}
	if got := suspends.calls(); !slices.Equal(got, want) {
		t.Fatalf("control: a refused suspend sent SuspendActor: %+v, want only the first call", got)
	}
}

// scopeEnds answers NativeTaskScopeEnd with end and err, and records the generation it was asked.
type scopeEnds struct {
	end   bool
	err   error
	asked []uint64
}

func (s *scopeEnds) NativeIssuePod(context.Context, string) (string, error) { return "", nil }

func (s *scopeEnds) NativeTaskScopeEnd(_ context.Context, _ runtime.Locator, generation uint64, _ *time.Time) (bool, error) {
	s.asked = append(s.asked, generation)
	return s.end, s.err
}

// A task waits for what an actor's former agent left until its launcher says it has ended, as for a
// pod: the check asks for the actor role's generation and names the actor while it waits. A pane
// names no launcher's run, so no check asks for it.
func TestATaskWaitsForWhatAnActorsFormerAgentLeft(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	w := &workflowRuntime{bootStore: st}
	token := claim.Token("legion-legion-legion-208-implementer")
	actor := runtime.Locator{Runtime: runtime.RuntimeActors, Claim: token, Incarnation: runtime.ActorIncarnation("uid-a", 3),
		Actor: &runtime.ActorLocator{Atespace: "legion-legion", Name: "legion-208-abcdefgh", UID: "uid-a", Role: claim.RoleImplementer, RoleGeneration: 3}}
	pane := runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Tmux: &runtime.TmuxLocator{Window: "w", Pane: "%1"}}
	if !launcherRun(actor) || launcherRun(pane) {
		t.Fatalf("launcherRun(actor), launcherRun(pane) = %t, %t; want true, false", launcherRun(actor), launcherRun(pane))
	}

	running := &scopeEnds{}
	err = w.formerPodScopeEnded(ctx, running, actor)
	if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "the actor legion-legion/legion-208-abcdefgh does not say") {
		t.Fatalf("formerPodScopeEnded while the actor's launcher has not said = %v, want a wait that names the actor", err)
	}
	if len(running.asked) != 1 || running.asked[0] != 3 {
		t.Fatalf("the check asked for generations %v, want the actor role's generation 3", running.asked)
	}
	if err := w.formerPodScopeEnded(ctx, &scopeEnds{end: true}, actor); err != nil {
		t.Fatalf("formerPodScopeEnded once the launcher says it ended = %v, want nil", err)
	}
	if err := w.formerPodScopeEnded(ctx, &scopeEnds{err: runtime.ErrPodGone}, actor); err != nil {
		t.Fatalf("formerPodScopeEnded of a gone actor = %v, want nil", err)
	}
}

type actorScopeRuntime struct {
	runtime.Runtime
	*scopeEnds
}

// A closed task grant waits for the native task scope of a task that ran in an issue's actor, as
// for one in its pod: the check asks the actor runtime whether the generation drained and names the
// claim while it has not, and passes once it has. The control is the check as it was, which read
// Sandbox locators alone: it asks nothing for the actor's launch and the test fails there.
func TestAClosedTaskGrantWaitsForAnActorsNativeTaskScope(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	token := claim.Token("legion-legion-legion-208-implementer")
	issue, ok := token.Issue()
	if !ok {
		t.Fatalf("the claim %s names no issue", token)
	}
	actor := runtime.Locator{Runtime: runtime.RuntimeActors, Claim: token, Incarnation: runtime.ActorIncarnation("uid-a", 3),
		Actor: &runtime.ActorLocator{Atespace: "legion-legion", Name: "legion-208-abcdefgh", UID: "uid-a", Role: claim.RoleImplementer, RoleGeneration: 3}}
	launches := []store.SavedTaskLaunch{{Claim: token, Issue: issue, ProcessGeneration: 3, ProcessLocator: &actor}}
	check := func(scopes *scopeEnds) (string, error) {
		w := &workflowRuntime{bootStore: st, projectID: "legion",
			outbox: &outbox{supervisor: &supervisor{deps: supervise.Deps{Runtime: actorScopeRuntime{scopeEnds: scopes}}}}}
		return w.nativeTaskScopeWait(ctx, issue, launches)
	}

	running := &scopeEnds{}
	waiting, err := check(running)
	if err != nil || !strings.Contains(waiting, "the native task scope of claim "+string(token)+" generation 3 has not drained") {
		t.Fatalf("the check while the actor's launcher has not said = %q, %v; want a wait naming the claim and generation", waiting, err)
	}
	if !slices.Equal(running.asked, []uint64{3}) {
		t.Fatalf("the check asked for generations %v, want the actor role's generation 3", running.asked)
	}
	if waiting, err := check(&scopeEnds{end: true}); waiting != "" || err != nil {
		t.Fatalf("the check once the launcher says the scope drained = %q, %v; want no wait", waiting, err)
	}
}

// heldReplayRuntime is a runtime whose replay holds one actor's resume: it ends only once the actor's
// launcher reaches the daemon's API server, where the worker endpoint that an actor's launcher dials is
// served, and the test then releases it.
type heldReplayRuntime struct {
	*fake.Runtime
	endpoint  string
	reach     time.Duration
	connected chan struct{}
	release   chan struct{}
	replayed  chan error
	once      sync.Once
}

func (r *heldReplayRuntime) ReplayTransitions(ctx context.Context, _ time.Duration) error {
	err := r.resume(ctx)
	select {
	case r.replayed <- err:
	default:
	}
	return err
}

func (r *heldReplayRuntime) resume(ctx context.Context) error {
	reaching, cancel := context.WithTimeout(ctx, r.reach)
	defer cancel()
	for {
		request, err := http.NewRequestWithContext(reaching, http.MethodGet, r.endpoint, nil)
		if err != nil {
			return err
		}
		answer, err := http.DefaultClient.Do(request)
		if err == nil {
			answer.Body.Close()
			break
		}
		select {
		case <-reaching.Done():
			return fmt.Errorf("the held resume's launcher did not reach the daemon's worker endpoint %s within %s: %w", r.endpoint, r.reach, err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	r.once.Do(func() { close(r.connected) })
	select {
	case <-r.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// The daemon replays what an earlier daemon recorded of its actors in the background, once its API,
// where the worker endpoint that each actor's launcher dials is served, serves. One actor's resume is
// held until its launcher connects there, and then held on: meanwhile the daemon serves its API and
// launches a claim of another issue. Control: the replay called at the runtime's build, before the
// API serves, as before. Its held resume's launcher never reaches the endpoint, so the replay ends
// with that error.
func TestTheDaemonReplaysItsActorsOnceItsWorkerEndpointServesAndServesMeanwhile(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	rt := &heldReplayRuntime{
		Runtime: fake.NewRuntime(), endpoint: "http://127.0.0.1:" + strconv.Itoa(cfg.Port) + "/healthz", reach: 10 * time.Second,
		connected: make(chan struct{}), release: make(chan struct{}), replayed: make(chan error, 4),
	}
	d := startDaemon(t, cfg, fakeRuntime(rt, &built{}))
	wait := testwait.Context(t)
	select {
	case <-rt.connected:
	case err := <-rt.replayed:
		t.Fatalf("the replay ended with %v before its held resume's launcher connected, want it held", err)
	case <-wait.Done():
		t.Fatal("the daemon did not start the replay of its actors, or the held resume's launcher did not connect, before testwait.Context ended")
	}

	token := d.spawn(architect())
	testwait.Eventually(t, "the launch of a claim of another issue while the replay holds a resume", func() bool {
		return slices.ContainsFunc(rt.Calls(), func(call fake.Call) bool {
			return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token
		})
	})
	select {
	case err := <-rt.replayed:
		t.Fatalf("the replay ended with %v while the test held its resume, want it still held", err)
	default:
	}

	close(rt.release)
	select {
	case err := <-rt.replayed:
		if err != nil {
			t.Errorf("the released replay = %v, want nil", err)
		}
	case <-wait.Done():
		t.Fatal("the released replay did not end before testwait.Context ended")
	}
}
