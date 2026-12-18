package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/configdigest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/stream"
)

// The ConfigMap rollout live proof (scripts/e2e/configmap-rollout-kind.sh, whose driver is
// configmap_rollout_live_test.go, built with -tags e2e) writes every file a stage of its deployment
// is made of with the functions here: the daemon's legion.yaml, the ConfigMaps its pods mount, the
// run's own startup configuration bundle (configdigest.ReadBundle's manifest and payloads) and the
// environment the daemon's container starts with. It builds the invalid bundles its bundle-refusals
// check holds configdigest.ReadBundle to here too, from that genuine bundle, and, for the published
// mode, the stale-digest control of an after case and the fixture derived from a producer's bundle
// with its substitution record. They are untagged so `go test` holds those files to the loader, to
// configdigest and to the proof's coverage and change rules on every run: a change that refuses a
// stage's file, moves its digest off its data, drops a consumed input, changes a stage beyond its
// data, lets an invalid bundle through or lets the derivation touch the producer binding fails this
// package's tests, not the live proof the next time a kind cluster runs it.

// configMapRolloutProject is the proof's project, and configMapRolloutMutantProject the fresh
// project its mutant case runs on in the same cluster, with a store, a Dispatch stand-in,
// ConfigMaps and pods of its own. Each has one issue, its key and "-1" (configMapRolloutRun.issue):
// a root handed to Legion, implementing, on burstableLiveRepository, a public repository every pod
// clones with no credential.
const (
	configMapRolloutProject       = "CMROLL"
	configMapRolloutMutantProject = "CMMUT"
	configMapRolloutNamespace     = "legion"
)

// configMapRolloutProjects is every project a run can deploy, in the order the stand-ins serve
// them.
var configMapRolloutProjects = []string{configMapRolloutProject, configMapRolloutMutantProject}

// The ports of the services every pod and the daemon reach, each on the run's one services address
// (configMapRolloutRun.Host): the script puts every service of the run in one network namespace on
// the kind network, so every daemon container it starts on a stage's file finds each at the
// address the last one did, and no pod's recorded address moves under a restart. The worker stream
// is the daemon's port plus one, the default. Each project has a Dispatch stand-in of its own, since
// a board answers one project's boot (configMapRolloutRun.dispatchPort).
const (
	configMapRolloutAPIPort            = "13370"
	configMapRolloutListenerPort       = "9020"
	configMapRolloutNATSPort           = "4222"
	configMapRolloutPostgresPort       = "5432"
	configMapRolloutDispatchPort       = "8090"
	configMapRolloutMutantDispatchPort = "8092"
	configMapRolloutBundleDispatchPort = "8093"
	configMapRolloutModelPort          = "8091"
	configMapRolloutProxyPort          = "3128"
)

// configMapRolloutModelProvider is the operator route's one provider, the scripted model the run
// serves. The model it serves is the project's and the stage's own (configMapRolloutRun.model), so
// a Messages request at the stand-in names the stage whose operator route the role that sent it
// read: a pod that read another stage's route asks for another model.
const configMapRolloutModelProvider = "cmroll"

// The parts of the names of a project's ConfigMaps, after its key and a dash
// (configMapRolloutRun.mapName), all in configMapRolloutNamespace. configMapRolloutNamespaceMap is
// the name a deployment's namespace ConfigMap has, whose `namespace` key a projected volume
// carries, the same for every project.
const (
	configMapRolloutRoutePart    = "operator-route"
	configMapRolloutProjectPart  = "project"
	configMapRolloutWholePart    = "whole"
	configMapRolloutClusterPart  = "kubeconfigs"
	configMapRolloutNamespaceMap = "legion-kube-namespace"
)

// configMapRolloutModelsKey is the operator route's provider file's key: the file sub_path input
// whose key is not its projected path (models.yml), which the hold stage changes alone, the exec
// check reads in each final pod, and the bystanders mount.
const configMapRolloutModelsKey = "operator-models"

// Where each pod reads each consumed input. The operator route's models.yml is where the image's Oh
// My Pi profile reads it, and the subagent rules file is that profile's RULES.md, which Oh My Pi
// gives every task subagent; the rest sit in directories no path Legion or the image owns reaches.
const (
	configMapRolloutModelsPath      = "/home/legion/.omp/profiles/legion/agent/models.yml"
	configMapRolloutOperatorOverlay = "/etc/legion-operator/overlay.yml"
	configMapRolloutProjectDir      = "/etc/legion-project"
	configMapRolloutProjectOverlay  = configMapRolloutProjectDir + "/project.yml"
	configMapRolloutRoleOverlay     = configMapRolloutProjectDir + "/roles/implementer.yml"
	configMapRolloutControlOverlay  = configMapRolloutProjectDir + "/roles/controller.yml"
	configMapRolloutMemoryOverlay   = configMapRolloutProjectDir + "/memory.yml"
	configMapRolloutArmOverlay      = configMapRolloutProjectDir + "/experiments/arm-a.yml"
	configMapRolloutRulesPath       = "/home/legion/.omp/profiles/legion/agent/RULES.md"
	configMapRolloutWholeDir        = "/etc/legion-whole"
	configMapRolloutClusterDir      = "/etc/legion-cluster"
)

// configMapRolloutStages are the stages the proof writes, in the order a run deploys them: one pod
// configuration, and the ConfigMap data each stage's ConfigMaps hold under it. before is the
// deployment the run boots on; after changes the data of every family of startup data a pod
// consumes; hold changes the after stage's operator route models.yml, the file sub_path input,
// alone (configMapRolloutChanges).
var configMapRolloutStages = []string{"before", "after", "hold"}

// configMapRolloutEdition is which stage's bytes each group of a stage's ConfigMap values carries,
// and the model the stage's operator route serves and selects. models is the operator route's
// provider file, route its settings overlay, project the project's overlays (project, roles,
// memory, experiment arm), rules the subagent rules, whole the whole-map mount's text and binary
// keys, and cluster the kubeconfig. model is the model's id after the project's key and a dash.
type configMapRolloutEdition struct {
	models, route, project, rules, whole, cluster, model string
}

// configMapRolloutEditions is each stage's edition. after carries its own bytes in every family a
// pod consumes, and before's in the two routes that are no family (the whole map and the
// kubeconfig); its operator route serves and selects a model of its own, so a request at the
// stand-in tells a role that read after's route from one that read before's. hold is after with
// the provider file's bytes its own: the same model, so the route after's overlay selects is still
// served.
var configMapRolloutEditions = map[string]configMapRolloutEdition{
	"before": {models: "before", route: "before", project: "before", rules: "before", whole: "before", cluster: "before", model: "model"},
	"after":  {models: "after", route: "after", project: "after", rules: "after", whole: "before", cluster: "before", model: "model-after"},
	"hold":   {models: "hold", route: "after", project: "after", rules: "after", whole: "before", cluster: "before", model: "model-after"},
}

// configMapRolloutChanges is, for each stage a run deploys over another, that stage and every
// ConfigMap value the stage changes there, each as <part>/<key> (the ConfigMap's name with the
// project's key and its dash left off): after, every family of startup data the baseline wires,
// the operator route's provider file and overlay, the project's overlay, both roles' overlays, the
// memory group's and the experiment arm's overlays and the subagent rules; hold, the operator
// route's provider file, the file sub_path input, alone. No stage changes the whole map, the
// kubeconfig or the namespace ConfigMap.
var configMapRolloutChanges = map[string]struct {
	over string
	keys []string
}{
	"after": {over: "before", keys: []string{
		configMapRolloutRoutePart + "/" + configMapRolloutModelsKey, configMapRolloutRoutePart + "/overlay.yml",
		configMapRolloutProjectPart + "/experiment.arm-a.yml", configMapRolloutProjectPart + "/memory-overlay.yml",
		configMapRolloutProjectPart + "/project-overlay.yml", configMapRolloutProjectPart + "/role-overlay-controller.yml",
		configMapRolloutProjectPart + "/role-overlay-implementer.yml", configMapRolloutProjectPart + "/rules.md",
	}},
	"hold": {over: "after", keys: []string{configMapRolloutRoutePart + "/" + configMapRolloutModelsKey}},
}

// The two lines of the receipt the setup hook prints for each start of each role
// (configMapRolloutSetupScript): one for each consumed input, naming the pod, the role, the
// generation, the destination, the sha256 of the bytes read and the bytes as base64 ("missing" and
// "-" where no file is there), and one naming the PI_CONFIG_FILES the role started with, as base64.
// An empty field is printed as "-".
const (
	configMapRolloutReceiptMark = "cmroll-receipt"
	configMapRolloutConfigMark  = "cmroll-receipt-config"
)

// configMapRolloutSetupScript is the start of the setup hook every stage's file names
// (runtime.kubernetes.setup), its arguments being every destination the stage's pods consume. It
// runs in each role before each start of its Oh My Pi, with the role's own environment, and its
// output reaches the pod's container log (sandbox's setupBlock, the launcher's role log), so the
// receipt is what the role itself read at that start, not a later read of the pod. It reads, and
// exits 0 whatever it found, so the role always starts: a missing file is a receipt the observe
// act refuses, never a role that does not start. It is a fixture of the proof's: the hook is the
// production route, and this command, identical across every stage, stands in for the setup a
// deployment runs there.
const configMapRolloutSetupScript = `for f do ` +
	`if [ -f "$f" ]; then sum=$(sha256sum <"$f" | cut -c1-64); data=$(base64 -w0 <"$f"); else sum=missing; data=; fi; ` +
	`printf '%s %s %s %s %s %s %s\n' ` + configMapRolloutReceiptMark + ` "${POD_UID:--}" "${LEGION_ROLE:--}" "${LEGION_GENERATION:--}" "$f" "$sum" "${data:--}"; ` +
	`done; ` +
	`files=$(printf %s "${PI_CONFIG_FILES:-}" | base64 -w0); ` +
	`printf '%s %s %s %s %s\n' ` + configMapRolloutConfigMark + ` "${POD_UID:--}" "${LEGION_ROLE:--}" "${LEGION_GENERATION:--}" "${files:--}"; ` +
	`exit 0`

// configMapRolloutPod is the project's runtime.kubernetes.pod volumes and mounts, the same in
// every stage. Between them they read ConfigMap data by every route the canonical records cover: a
// file sub_path mount whose key is not its projected path (the operator route's models.yml), a
// directory mount with selected items (the project's overlays), a whole-map mount holding a
// binaryData key, a projected volume of two ConfigMap sources, one the namespace ConfigMap's
// `namespace` key, and the project rules volume, mounted by sub_path at the profile's RULES.md.
func configMapRolloutPod(run configMapRolloutRun) string {
	return `      volumes:
        - name: cmroll-operator-route
          config_map:
            name: ` + run.mapName(configMapRolloutRoutePart) + `
            items: [{key: ` + configMapRolloutModelsKey + `, path: models.yml}, {key: overlay.yml, path: overlay.yml}]
        - name: cmroll-project
          config_map:
            name: ` + run.mapName(configMapRolloutProjectPart) + `
            items:
              - {key: project-overlay.yml, path: project.yml}
              - {key: role-overlay-implementer.yml, path: roles/implementer.yml}
              - {key: role-overlay-controller.yml, path: roles/controller.yml}
              - {key: memory-overlay.yml, path: memory.yml}
              - {key: experiment.arm-a.yml, path: experiments/arm-a.yml}
        - name: cmroll-rules
          config_map:
            name: ` + run.mapName(configMapRolloutProjectPart) + `
            items: [{key: rules.md, path: rules.md}]
        - name: cmroll-whole
          config_map: {name: ` + run.mapName(configMapRolloutWholePart) + `}
        - name: cmroll-cluster
          projected:
            sources:
              - config_map: {name: ` + configMapRolloutNamespaceMap + `, items: [{key: namespace, path: namespace}]}
              - config_map: {name: ` + run.mapName(configMapRolloutClusterPart) + `, items: [{key: central, path: kubeconfigs/central}]}
      volume_mounts:
        - {volume: cmroll-operator-route, mount_path: ` + configMapRolloutModelsPath + `, sub_path: models.yml}
        - {volume: cmroll-operator-route, mount_path: ` + configMapRolloutOperatorOverlay + `, sub_path: overlay.yml}
        - {volume: cmroll-project, mount_path: ` + configMapRolloutProjectDir + `}
        - {volume: cmroll-rules, mount_path: ` + configMapRolloutRulesPath + `, sub_path: rules.md}
        - {volume: cmroll-whole, mount_path: ` + configMapRolloutWholeDir + `}
        - {volume: cmroll-cluster, mount_path: ` + configMapRolloutClusterDir + `}
`
}

// configMapRolloutRun is what one project's files of a run are written from: the run's work
// directory, the services address, the worker image, the cluster as the internal kubeconfig's
// context names it with its node's name, the checkout's commit, which the bundle names as its
// producer, the project, and the project's daemon store's URL, which reaches the daemon through
// its environment and never its file.
type configMapRolloutRun struct {
	Work, Host, Image, Kubeconfig, KubeContext, KindNode, Commit, Project, StoreDSN string
}

// key is the project's key in lower case, which names its ConfigMaps, its directories and its
// models.
func (run configMapRolloutRun) key() string { return strings.ToLower(run.Project) }

// issue is the project's one issue.
func (run configMapRolloutRun) issue() string { return run.Project + "-1" }

// mapName is the name of the project's ConfigMap of part.
func (run configMapRolloutRun) mapName(part string) string { return run.key() + "-" + part }

// model is the id of the model stage's operator route serves and selects.
func (run configMapRolloutRun) model(stage string) string {
	return run.key() + "-" + configMapRolloutEditions[stage].model
}

// dispatchPort is the port of the project's Dispatch stand-in: the proof's own projects' each, and
// configMapRolloutBundleDispatchPort for the project of a producer's bundle, which a published run
// deploys alone.
func (run configMapRolloutRun) dispatchPort() string {
	switch run.Project {
	case configMapRolloutProject:
		return configMapRolloutDispatchPort
	case configMapRolloutMutantProject:
		return configMapRolloutMutantDispatchPort
	}
	return configMapRolloutBundleDispatchPort
}

// stagesDir is where the project's stages and its bundle are written, stateDir its daemon's
// state_dir, and secretsDir the run's token files and daemon environments, which the evidence
// never copies.
func (run configMapRolloutRun) stagesDir() string {
	return filepath.Join(run.Work, "stages", run.key())
}

func (run configMapRolloutRun) stateDir() string {
	return filepath.Join(run.Work, "state", run.key())
}

func (run configMapRolloutRun) secretsDir() string {
	return filepath.Join(run.Work, "secrets")
}

// manifest is the project's own bundle's manifest: the stages directory holds the manifest and
// each stage's payload, so its paths are the stages' own relative ones.
func (run configMapRolloutRun) manifest() string {
	return filepath.Join(run.stagesDir(), "manifest.json")
}

func (run configMapRolloutRun) legionYAML(stage string) string {
	return filepath.Join(run.stagesDir(), stage, "legion.yaml")
}

// daemonEnv is the environment file every daemon container of the project starts with, in the
// secrets directory, which the evidence never copies: it holds the store's URL.
func (run configMapRolloutRun) daemonEnv() string {
	return filepath.Join(run.secretsDir(), "daemon-"+run.key()+".env")
}

// gitHubCA is the certificate the stand-in GitHub serves under, which the stand-ins act writes and
// the daemon's container trusts alone (SSL_CERT_FILE).
func (run configMapRolloutRun) gitHubCA() string {
	return filepath.Join(run.Work, "standins", "github-ca.pem")
}

// configMapRolloutTokens are the token files the file names, in the secrets directory: the
// listener's bearer, which the script also gives the listener, the operator's, which the observe
// act presents, and the Dispatch token, which the stand-in reads nothing of.
var configMapRolloutTokens = []string{"envoy-token", "operator-token", "dispatch-token"}

func (run configMapRolloutRun) url(port string) string { return "http://" + run.Host + ":" + port }

// configMapRolloutDaemonEnv is the environment of every daemon container of the project, as
// KEY=VALUE lines a `docker run --env-file` reads: the store's URL (LEGION_POSTGRES_DSN, which the
// file then leaves out), and GitHub's REST root reached through the stand-in's CONNECT proxy under
// the stand-in's certificate alone, as delivery_rank_base_live_test.go's startBase reaches its
// archived daemon's GitHub. NO_PROXY keeps the cluster's API server, which the internal kubeconfig
// names by the node's name, and every service of the run off the proxy.
func configMapRolloutDaemonEnv(run configMapRolloutRun) []string {
	proxy := run.url(configMapRolloutProxyPort)
	direct := strings.Join([]string{"127.0.0.0/8", "localhost", run.Host, run.KindNode}, ",")
	return []string{
		"HOME=/tmp",
		"LEGION_POSTGRES_DSN=" + run.StoreDSN,
		"HTTPS_PROXY=" + proxy, "https_proxy=" + proxy,
		"HTTP_PROXY=", "http_proxy=", "ALL_PROXY=", "all_proxy=",
		"NO_PROXY=" + direct, "no_proxy=" + direct,
		"SSL_CERT_FILE=" + run.gitHubCA(), "GIT_SSL_CAINFO=" + run.gitHubCA(),
	}
}

// configMapRolloutEnvLookup reads the environment file at path back as config.Load's lookup: the
// run's environment, every variable it does not set read as unset.
func configMapRolloutEnvLookup(path string) (func(string) string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the daemon's environment: %w", err)
	}
	values := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		name, value, ok := strings.Cut(line, "=")
		if !ok || name == "" {
			return nil, fmt.Errorf("%s holds the line %q, which is no KEY=VALUE", path, line)
		}
		values[name] = value
	}
	return func(name string) string { return values[name] }, nil
}

// configMapRolloutConfigMaps is the project's ConfigMaps of stage, every one of them nonsecret:
// the operator route (models.yml on the run's scripted model, and the overlay that selects its
// model for every model role), the project's overlays, role overlays, memory and experiment
// overlays and its subagent rules, a whole map of a text and a binary key, the namespace
// ConfigMap, and a kubeconfig ConfigMap. Each value opens with the mark of the stage whose bytes
// it carries (configMapRolloutEditions), so a stage's bytes, and so its digest, differ from
// another's exactly where its edition does, while every name, key and mount stays.
func configMapRolloutConfigMaps(run configMapRolloutRun, stage string) ([]corev1.ConfigMap, error) {
	edition, ok := configMapRolloutEditions[stage]
	if !ok {
		return nil, fmt.Errorf("the proof writes no stage %q: its stages are %v", stage, configMapRolloutStages)
	}
	mark := func(of, what string) string { return "# configmap-rollout-kind " + of + ": " + what + "\n" }
	model := configMapRolloutModelProvider + "/" + run.model(stage)
	var roles strings.Builder
	for _, role := range []string{"default", "plan", "slow", "smol", "task", "vision", "commit", "tiny", "advisor", "review", "oracle", "deep"} {
		fmt.Fprintf(&roles, "  %s: %s\n", role, model)
	}
	object := func(name string, data map[string]string, binary map[string][]byte) corev1.ConfigMap {
		return corev1.ConfigMap{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
			ObjectMeta: metav1.ObjectMeta{Namespace: configMapRolloutNamespace, Name: name},
			Data:       data,
			BinaryData: binary,
		}
	}
	return []corev1.ConfigMap{
		object(run.mapName(configMapRolloutRoutePart), map[string]string{
			configMapRolloutModelsKey: mark(edition.models, "the operator route's provider file") + "providers:\n" +
				"  " + configMapRolloutModelProvider + ":\n" +
				"    baseUrl: http://" + run.Host + ":" + configMapRolloutModelPort + "\n" +
				"    api: anthropic-messages\n" +
				"    apiKey: a-literal-key-the-stand-in-never-checks\n" +
				"    models:\n" +
				"      - id: " + run.model(stage) + "\n" +
				"        name: ConfigMap rollout stand-in\n" +
				"        input: [text]\n" +
				"        contextWindow: 200000\n" +
				"        maxTokens: 8192\n",
			"overlay.yml": mark(edition.route, "the operator route's settings overlay") +
				"enabledModels:\n  - " + model + "\n" +
				"disabledProviders: [amazon-bedrock, bedrock-mantle, google, ollama, llama.cpp, lm-studio, openai]\n" +
				"modelRoles:\n" + roles.String() +
				"retry:\n  modelFallback: true\n" +
				"extensionHandlers:\n  toolCallTimeoutMs: 120000\n",
		}, nil),
		object(run.mapName(configMapRolloutProjectPart), map[string]string{
			"project-overlay.yml":          mark(edition.project, "the project's overlay") + "compaction:\n  keepRecentTokens: 20000\n",
			"role-overlay-implementer.yml": mark(edition.project, "the implementer's role overlay") + "retry:\n  enabled: true\n",
			"role-overlay-controller.yml":  mark(edition.project, "the controller's role overlay") + "retry:\n  enabled: true\n",
			"memory-overlay.yml":           mark(edition.project, "the memory group's overlay") + "task:\n  softRequestBudget: 100\n",
			"experiment.arm-a.yml":         mark(edition.project, "the rollout experiment's arm-a overlay") + "task:\n  softRequestBudget: 101\n",
			"rules.md":                     mark(edition.rules, "the project's subagent rules") + "\nRun one build at a time.\n",
		}, nil),
		object(run.mapName(configMapRolloutWholePart),
			map[string]string{"notes.txt": mark(edition.whole, "a whole-map mount's text key")},
			map[string][]byte{"blob.bin": append([]byte{0x00, 0x01, 0x02, 0xff}, edition.whole...)}),
		object(configMapRolloutNamespaceMap, map[string]string{"namespace": configMapRolloutNamespace}, nil),
		object(run.mapName(configMapRolloutClusterPart), map[string]string{
			"central": mark(edition.cluster, "a kubeconfig ConfigMap") + "apiVersion: v1\nkind: Config\nclusters: []\ncontexts: []\nusers: []\n",
		}, nil),
	}, nil
}

// configMapRolloutLegionYAML is the project's legion.yaml: a `controller: daemon` deployment on the
// run's cluster, its services at the run's address, its App tokens from a token command that
// prints a fixture installation release on burstableLiveRepository's owner (the stand-in GitHub
// answers that release's tokens), the project's memory group and experiment on, each role's
// overlay named by role_config_files, the operator's and the project's overlays in PI_CONFIG_FILES,
// and setup and config_digest where they are given: the first pass of a stage's write gives
// neither, since both are read from that pass's records.
func configMapRolloutLegionYAML(run configMapRolloutRun, setup []string, digest string) (string, error) {
	owner := burstableLiveRepository.Owner()
	tokenCommand := func(app string) (string, error) {
		command := `printf '{"installations":{"` + owner + `":{"installation_id":77,"token":"ghs_` + app +
			`_fixture","expires_at":"%s"}}}\n' "$(date -u -d '+1 hour' +%Y-%m-%dT%H:%M:%SZ)"`
		encoded, err := json.Marshal(command)
		return string(encoded), err
	}
	implement, err := tokenCommand("implement")
	if err != nil {
		return "", err
	}
	review, err := tokenCommand("review")
	if err != nil {
		return "", err
	}
	var setupLine, digestLine string
	if setup != nil {
		encoded, err := json.Marshal(setup)
		if err != nil {
			return "", err
		}
		setupLine = "    setup: " + string(encoded) + "\n"
	}
	if digest != "" {
		digestLine = "      config_digest: " + digest + "\n"
	}
	secret := func(name string) string { return filepath.Join(run.secretsDir(), name) }
	return fmt.Sprintf(`# The ConfigMap rollout proof's legion.yaml (packages/daemon/internal/daemon/configmap_rollout_kind_test.go).
# Every stage of a run is this file, its config_digest line apart.
project: %[1]s
controller: daemon
state_dir: %[2]s
bind: 0.0.0.0
advertise_host: %[3]s
daemon_url: %[4]s
envoy_url: %[5]s
envoy_token_file: %[6]s
operator_token_file: %[7]s
dispatch_url: %[8]s
dispatch_token_file: %[9]s
nats_urls: [nats://%[3]s:%[10]s]
worker_wakes_per_minute: 0
worker_boot_timeout_seconds: 300
pod_update_grace_minutes: 1
role_config_files:
  implementer: [%[11]s]
  controller: [%[12]s]
projects:
  %[1]s:
    memory:
      mode: on
      config_files: [%[13]s]
    experiments:
      rollout:
        mode: on
        on_variant: arm-a
        variants:
          - name: arm-a
            config_files: [%[14]s]
          - name: control
github_apps:
  implement: {app_id: "1", token_command: %[15]s}
  review: {app_id: "2", token_command: %[16]s}
runtime:
  kubernetes:
    namespace: %[17]s
    image: %[18]s
    storage_class: standard
    kubeconfig: %[19]s
    context: %[20]s
    session_store: postgres
    session_dsn_secret: SESSION_DSN
    idle_release: {idle_minutes: 0}
    resources:
      issue: {cpu: 2, cpu_request: 500m, memory: 6Gi, memory_request: 2Gi, ephemeral_storage: 20Gi, ephemeral_storage_request: 2Gi}
      controller: {cpu: 1, cpu_request: 250m, memory: 3Gi, memory_request: 1Gi, ephemeral_storage: 10Gi, ephemeral_storage_request: 1Gi}
    repository_cache:
      resources: {cpu: 1, cpu_request: 250m, memory: 2Gi, memory_request: 512Mi, ephemeral_storage: 4Gi, ephemeral_storage_request: 1Gi}
%[21]s    pod:
      env:
        PI_CONFIG_FILES: "%[22]s:%[23]s"
        CLAUDE_CODE_USE_FOUNDRY: "0"
%[24]s%[25]s`,
		run.Project, run.stateDir(), run.Host, run.url(configMapRolloutAPIPort),
		run.url(configMapRolloutListenerPort), secret("envoy-token"), secret("operator-token"),
		run.url(run.dispatchPort()), secret("dispatch-token"), configMapRolloutNATSPort,
		configMapRolloutRoleOverlay, configMapRolloutControlOverlay, configMapRolloutMemoryOverlay, configMapRolloutArmOverlay,
		implement, review, configMapRolloutNamespace, run.Image, run.Kubeconfig, run.KubeContext,
		setupLine, configMapRolloutOperatorOverlay, configMapRolloutProjectOverlay, digestLine, configMapRolloutPod(run)), nil
}

// configMapRolloutStageFiles is a stage as its write left it: its three payload files, the
// ConfigMaps it holds, the records its pods consume, sorted, and their canonical digest, which its
// legion.yaml configures.
type configMapRolloutStageFiles struct {
	Stage, LegionYAML, ConfigMaps, Inputs string
	Objects                               []corev1.ConfigMap
	Records                               []configdigest.Record
	Digest                                string
}

// writeConfigMapRolloutStage writes stage's payload under the project's stages directory. It
// writes the legion.yaml first with neither setup nor digest, reads its kubernetes block back with
// the daemon's own reader (config.ReadKubernetesFile), resolves the records its pods consume
// against the stage's ConfigMaps (configdigest.Records) and digests them (configdigest.Digest),
// then writes the file again with the setup hook reading every one of those destinations and the
// digest, and the ConfigMaps and the input references beside it as the bundle's payload files.
// The records come from what the daemon loads, never from this file's own idea of its mounts.
func writeConfigMapRolloutStage(run configMapRolloutRun, stage string) (configMapRolloutStageFiles, error) {
	objects, err := configMapRolloutConfigMaps(run, stage)
	if err != nil {
		return configMapRolloutStageFiles{}, err
	}
	dir := filepath.Join(run.stagesDir(), stage)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return configMapRolloutStageFiles{}, err
	}
	files := configMapRolloutStageFiles{
		Stage: stage, LegionYAML: filepath.Join(dir, "legion.yaml"),
		ConfigMaps: filepath.Join(dir, "configmaps.json"), Inputs: filepath.Join(dir, "inputs.json"), Objects: objects,
	}
	draft, err := configMapRolloutLegionYAML(run, nil, "")
	if err != nil {
		return configMapRolloutStageFiles{}, err
	}
	if err := os.WriteFile(files.LegionYAML, []byte(draft), 0o644); err != nil {
		return configMapRolloutStageFiles{}, err
	}
	block, err := config.ReadKubernetesFile(files.LegionYAML)
	if err != nil {
		return configMapRolloutStageFiles{}, err
	}
	if files.Records, err = configdigest.Records(block.Namespace, block.Pod.Volumes, block.Pod.VolumeMounts, objects); err != nil {
		return configMapRolloutStageFiles{}, fmt.Errorf("the records of stage %s: %w", stage, err)
	}
	if files.Digest, err = configdigest.Digest(files.Records); err != nil {
		return configMapRolloutStageFiles{}, fmt.Errorf("the digest of stage %s: %w", stage, err)
	}
	setup := []string{"/bin/sh", "-c", configMapRolloutSetupScript, configMapRolloutReceiptMark}
	inputs := make([]configdigest.Input, len(files.Records))
	for i, record := range files.Records {
		setup = append(setup, record.Destination)
		inputs[i] = record.Input
	}
	final, err := configMapRolloutLegionYAML(run, setup, files.Digest)
	if err != nil {
		return configMapRolloutStageFiles{}, err
	}
	if err := os.WriteFile(files.LegionYAML, []byte(final), 0o644); err != nil {
		return configMapRolloutStageFiles{}, err
	}
	for _, payload := range []struct {
		path  string
		value any
	}{{files.ConfigMaps, objects}, {files.Inputs, inputs}} {
		encoded, err := json.MarshalIndent(payload.value, "", "  ")
		if err != nil {
			return configMapRolloutStageFiles{}, err
		}
		if err := os.WriteFile(payload.path, append(encoded, '\n'), 0o644); err != nil {
			return configMapRolloutStageFiles{}, err
		}
	}
	return files, nil
}

// writeConfigMapRolloutBundle writes the project's own bundle's manifest over the stages written:
// before, and each other stage as an after case of the family it is named for.
func writeConfigMapRolloutBundle(run configMapRolloutRun, stages []string) error {
	payload := func(stage string) configdigest.Files {
		return configdigest.Files{
			LegionYAML: path.Join(stage, "legion.yaml"), ConfigMaps: path.Join(stage, "configmaps.json"), Inputs: path.Join(stage, "inputs.json"),
		}
	}
	manifest := configdigest.Manifest{
		SchemaVersion: 1, Project: run.Project, ProducerCommit: run.Commit,
		Before: payload("before"), After: []configdigest.AfterFiles{},
	}
	for _, stage := range stages {
		if stage != "before" {
			manifest.After = append(manifest.After, configdigest.AfterFiles{Family: stage, Files: payload(stage)})
		}
	}
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(run.manifest(), append(encoded, '\n'), 0o644)
}

// writeConfigMapRolloutDaemonEnv writes the project's daemon environment
// (configMapRolloutDaemonEnv), readable by the run's user alone.
func writeConfigMapRolloutDaemonEnv(run configMapRolloutRun) error {
	if err := os.MkdirAll(run.secretsDir(), 0o700); err != nil {
		return err
	}
	return os.WriteFile(run.daemonEnv(), []byte(strings.Join(configMapRolloutDaemonEnv(run), "\n")+"\n"), 0o600)
}

// readConfigMapRolloutObjects reads a stage's configmaps.json back.
func readConfigMapRolloutObjects(path string) ([]corev1.ConfigMap, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var objects []corev1.ConfigMap
	if err := json.Unmarshal(raw, &objects); err != nil {
		return nil, fmt.Errorf("decode %s: %w", path, err)
	}
	return objects, nil
}

// configMapRolloutCovers is every rule of the proof's coverage the loaded configuration cfg, its
// stage's ConfigMaps objects and the records its pods consume break, joined: each route the
// canonical records cover is one a mount of the stage reads (a file sub_path whose key is not its
// projected path, a directory mount with selected items, a whole-map mount, a binaryData key, a
// projected volume whose sources include the namespace ConfigMap's `namespace`), each family of
// startup data is a consumed input wired through the key that consumes it (the operator route's
// models.yml and its overlay in PI_CONFIG_FILES, the project overlay in PI_CONFIG_FILES, the
// implementer's and the controller's role_config_files, the memory group's config_files, the
// experiment arm's config_files, and the project rules volume at the profile's RULES.md), and the
// setup hook reads every consumed destination, in the records' order, after the receipt's script.
func configMapRolloutCovers(cfg config.Config, objects []corev1.ConfigMap, records []configdigest.Record) error {
	k := cfg.Runtime.Kubernetes
	if k == nil {
		return errors.New("the configuration has no runtime.kubernetes block")
	}
	consumed := map[string]configdigest.Record{}
	for _, record := range records {
		consumed[record.Destination] = record
	}
	volumes := map[string]corev1.Volume{}
	for _, volume := range k.Pod.Volumes {
		volumes[volume.Name] = volume
	}
	under := func(dir string) bool {
		for destination := range consumed {
			if strings.HasPrefix(destination, dir+"/") {
				return true
			}
		}
		return false
	}
	var refusals []error
	var subPathKey, selectedItems, wholeMap, projectedNamespace bool
	for _, mount := range k.Pod.VolumeMounts {
		volume := volumes[mount.Name]
		switch {
		case mount.SubPath != "":
			if record, ok := consumed[mount.MountPath]; ok && record.Key != mount.SubPath {
				subPathKey = true
			}
		case volume.ConfigMap != nil && len(volume.ConfigMap.Items) > 0 && under(mount.MountPath):
			selectedItems = true
		case volume.ConfigMap != nil && len(volume.ConfigMap.Items) == 0 && under(mount.MountPath):
			wholeMap = true
		case volume.Projected != nil:
			for _, record := range records {
				if record.ConfigMap == configMapRolloutNamespaceMap && record.Key == "namespace" && strings.HasPrefix(record.Destination, mount.MountPath+"/") {
					projectedNamespace = true
				}
			}
		}
	}
	binary := false
	for _, object := range objects {
		for key := range object.BinaryData {
			for _, record := range records {
				if record.ConfigMap == object.Name && record.Key == key {
					binary = true
				}
			}
		}
	}
	for _, shape := range []struct {
		held bool
		what string
	}{
		{subPathKey, "a file sub_path mount whose ConfigMap key is not its projected path"},
		{selectedItems, "a directory mount of a ConfigMap's selected items"},
		{wholeMap, "a whole-map mount"},
		{binary, "a binaryData key"},
		{projectedNamespace, "a projected volume carrying " + configMapRolloutNamespaceMap + "'s namespace key"},
	} {
		if !shape.held {
			refusals = append(refusals, fmt.Errorf("no consumed input is read through %s", shape.what))
		}
	}
	wired := func(family, key string, files []string) {
		if len(files) == 0 {
			refusals = append(refusals, fmt.Errorf("the %s is wired through %s to no file", family, key))
		}
		for _, file := range files {
			if _, ok := consumed[file]; !ok {
				refusals = append(refusals, fmt.Errorf("the %s's file %s, which %s names, is no consumed input", family, file, key))
			}
		}
	}
	operatorFiles := strings.Split(k.Pod.Env["PI_CONFIG_FILES"], ":")
	wired("operator route's provider file", "the image's Oh My Pi profile", []string{configMapRolloutModelsPath})
	if !slices.Contains(operatorFiles, configMapRolloutOperatorOverlay) {
		refusals = append(refusals, fmt.Errorf("PI_CONFIG_FILES %q names no operator overlay %s", k.Pod.Env["PI_CONFIG_FILES"], configMapRolloutOperatorOverlay))
	}
	if !slices.Contains(operatorFiles, configMapRolloutProjectOverlay) {
		refusals = append(refusals, fmt.Errorf("PI_CONFIG_FILES %q names no project overlay %s", k.Pod.Env["PI_CONFIG_FILES"], configMapRolloutProjectOverlay))
	}
	wired("operator and project overlays", "runtime.kubernetes.pod.env's PI_CONFIG_FILES", operatorFiles)
	wired("implementer's role overlay", "role_config_files.implementer", cfg.RoleConfigFiles[claim.RoleImplementer])
	wired("controller's role overlay", "role_config_files.controller", cfg.RoleConfigFiles[claim.RoleController])
	project := cfg.Projects[cfg.Project]
	if project.Memory.Word() != config.ExperimentOn {
		refusals = append(refusals, fmt.Errorf("projects.%s.memory.mode is %s, not on", cfg.Project, project.Memory.Word()))
	}
	wired("memory group's overlay", "projects."+cfg.Project+".memory.config_files", project.Memory.ConfigFiles)
	var arms []string
	for _, experiment := range project.Experiments {
		for _, variant := range experiment.Variants {
			if experiment.Mode == config.ExperimentOn && variant.Name == experiment.OnVariant {
				arms = append(arms, variant.ConfigFiles...)
			}
		}
	}
	wired("experiment arm's overlay", "projects."+cfg.Project+".experiments", arms)
	wired("project's subagent rules", "the project rules volume", []string{configMapRolloutRulesPath})
	want := []string{"/bin/sh", "-c", configMapRolloutSetupScript, configMapRolloutReceiptMark}
	for _, record := range records {
		want = append(want, record.Destination)
	}
	if !slices.Equal(k.Setup, want) {
		refusals = append(refusals, fmt.Errorf("runtime.kubernetes.setup is %q, not the receipt reading every consumed destination %q", k.Setup, want))
	}
	return errors.Join(refusals...)
}

// configMapRolloutSameShape is every way the stage whose file is other and whose ConfigMaps are
// otherObjects differs from the before stage other than in its ConfigMap values and its
// config_digest line, joined: a line of the file beyond that one, a ConfigMap one has and the other
// does not, or a key one ConfigMap holds that the other does not hold in the same map.
func configMapRolloutSameShape(before, other []byte, beforeObjects, otherObjects []corev1.ConfigMap) error {
	var refusals []error
	digestLine := func(line string) bool { return strings.HasPrefix(line, "      config_digest: ") }
	a, b := strings.Split(string(before), "\n"), strings.Split(string(other), "\n")
	if len(a) != len(b) {
		refusals = append(refusals, fmt.Errorf("the file has %d lines, the before stage's %d", len(b), len(a)))
	} else {
		for i := range a {
			if a[i] != b[i] && !(digestLine(a[i]) && digestLine(b[i])) {
				refusals = append(refusals, fmt.Errorf("line %d is %q, the before stage's %q", i+1, b[i], a[i]))
			}
		}
	}
	shape := func(objects []corev1.ConfigMap) map[string][]string {
		keys := map[string][]string{}
		for _, object := range objects {
			name := object.Namespace + "/" + object.Name
			for key := range object.Data {
				keys[name] = append(keys[name], "data/"+key)
			}
			for key := range object.BinaryData {
				keys[name] = append(keys[name], "binaryData/"+key)
			}
			slices.Sort(keys[name])
		}
		return keys
	}
	beforeShape, otherShape := shape(beforeObjects), shape(otherObjects)
	for name, keys := range beforeShape {
		if !slices.Equal(keys, otherShape[name]) {
			refusals = append(refusals, fmt.Errorf("ConfigMap %s holds %v, the before stage's %v", name, otherShape[name], keys))
		}
	}
	for name := range otherShape {
		if _, ok := beforeShape[name]; !ok {
			refusals = append(refusals, fmt.Errorf("ConfigMap %s is no ConfigMap of the before stage", name))
		}
	}
	return errors.Join(refusals...)
}

// configMapRolloutChanged is every value whose bytes differ between the ConfigMaps from and to of
// one shape (configMapRolloutSameShape), sorted, each as <part>/<key>: the ConfigMap's name with
// the project's key and its dash left off, and its key.
func configMapRolloutChanged(run configMapRolloutRun, from, to []corev1.ConfigMap) []string {
	value := func(object corev1.ConfigMap, key string) []byte {
		if text, ok := object.Data[key]; ok {
			return []byte(text)
		}
		return object.BinaryData[key]
	}
	var changed []string
	for _, object := range to {
		at := slices.IndexFunc(from, func(o corev1.ConfigMap) bool { return o.Namespace == object.Namespace && o.Name == object.Name })
		keys := slices.Concat(slices.Collect(maps.Keys(object.Data)), slices.Collect(maps.Keys(object.BinaryData)))
		for _, key := range keys {
			if at < 0 || !bytes.Equal(value(from[at], key), value(object, key)) {
				changed = append(changed, strings.TrimPrefix(object.Name, run.key()+"-")+"/"+key)
			}
		}
	}
	slices.Sort(changed)
	return changed
}

// configMapRolloutChangesFrom refuses the ConfigMaps objects of stage where they change the
// ConfigMaps over of the stage it is deployed over (configMapRolloutChanges) in other values than
// the ones that stage changes, naming each value changed and each one left as it was. A stage
// deployed over none, before, changes nothing to compare.
func configMapRolloutChangesFrom(run configMapRolloutRun, stage string, over, objects []corev1.ConfigMap) error {
	rule, ok := configMapRolloutChanges[stage]
	if !ok {
		return nil
	}
	if changed := configMapRolloutChanged(run, over, objects); !slices.Equal(changed, rule.keys) {
		return fmt.Errorf("stage %s changes %v over stage %s, where it changes exactly %v", stage, changed, rule.over, rule.keys)
	}
	return nil
}

// configMapRolloutReceipt is one line the setup hook printed: a consumed input as one start of a
// role read it (Destination set), or the PI_CONFIG_FILES that start was given (Files set).
type configMapRolloutReceipt struct {
	PodUID, Role, Generation, Destination, SHA256 string
	Bytes                                         []byte
	Files                                         []string
}

// parseConfigMapRolloutReceipts reads every receipt line of a pod's container log, wherever on the
// line the launcher's role prefix leaves its mark, and refuses a receipt line it cannot read.
func parseConfigMapRolloutReceipts(log []byte) ([]configMapRolloutReceipt, error) {
	field := func(value string) string {
		if value == "-" {
			return ""
		}
		return value
	}
	var receipts []configMapRolloutReceipt
	for _, line := range strings.Split(string(log), "\n") {
		fields := strings.Fields(line)
		at := slices.IndexFunc(fields, func(f string) bool {
			return f == configMapRolloutReceiptMark || f == configMapRolloutConfigMark
		})
		if at < 0 {
			continue
		}
		fields = fields[at:]
		switch {
		case fields[0] == configMapRolloutReceiptMark && len(fields) == 7:
			data, err := base64.StdEncoding.DecodeString(field(fields[6]))
			if err != nil {
				return nil, fmt.Errorf("the receipt %q holds no base64 bytes: %w", line, err)
			}
			receipts = append(receipts, configMapRolloutReceipt{PodUID: field(fields[1]), Role: field(fields[2]), Generation: field(fields[3]),
				Destination: fields[4], SHA256: fields[5], Bytes: data})
		case fields[0] == configMapRolloutConfigMark && len(fields) == 5:
			files, err := base64.StdEncoding.DecodeString(field(fields[4]))
			if err != nil {
				return nil, fmt.Errorf("the receipt %q holds no base64 PI_CONFIG_FILES: %w", line, err)
			}
			receipt := configMapRolloutReceipt{PodUID: field(fields[1]), Role: field(fields[2]), Generation: field(fields[3]), Files: []string{}}
			if len(files) > 0 {
				receipt.Files = strings.Split(string(files), ":")
			}
			receipts = append(receipts, receipt)
		default:
			return nil, fmt.Errorf("the receipt line %q has %d fields after its mark, which is no receipt's shape", line, len(fields))
		}
	}
	return receipts, nil
}

// The canonical vectors the approved contract gives configdigest.Digest: no records, and the three
// records of configMapRolloutVectorRecords in any order.
const (
	configMapRolloutEmptyVector = "e0bdfc8539f6b877208e91f8661cb683f06b09ff75aedc8f7387a0c0a6d1bbf7"
	configMapRolloutThreeVector = "b52058c35b5e3cf53ac2ced04fa24807860de6d7f0b99a49a07325c4f109972b"
)

// configMapRolloutVectorRecords is the contract's three-record vector, in an order that is not its
// sorted one, so Digest's sort is part of what the vector holds.
func configMapRolloutVectorRecords() []configdigest.Record {
	file := func(name, key, destination string, value []byte) configdigest.Record {
		return configdigest.Record{Input: configdigest.Input{Namespace: "legion-acme", ConfigMap: name, Key: key,
			DestinationKind: configdigest.KindFile, Destination: destination}, Value: value}
	}
	return []configdigest.Record{
		file("operator-route", "models.json", "/etc/legion/route/models.json", []byte("{\"default\":\"m1\"}\n")),
		file("legion-kubeconfigs", "central", "/etc/legion/kubeconfigs/central", []byte("apiVersion: v1\n")),
		file("operator-route", "blob.bin", "/etc/legion/route/blob.bin", []byte{0x00, 0x01, 0x02, 0xff}),
	}
}

// configMapRolloutVector is one canonical vector as the proof reproduced it.
type configMapRolloutVector struct {
	Records int    `json:"records"`
	Want    string `json:"want"`
	Digest  string `json:"digest"`
	Error   string `json:"error,omitempty"`
}

// configMapRolloutVectors reproduces both canonical vectors with configdigest.Digest.
func configMapRolloutVectors() []configMapRolloutVector {
	var vectors []configMapRolloutVector
	for _, vector := range []struct {
		records []configdigest.Record
		want    string
	}{{nil, configMapRolloutEmptyVector}, {configMapRolloutVectorRecords(), configMapRolloutThreeVector}} {
		digest, err := configdigest.Digest(vector.records)
		reproduced := configMapRolloutVector{Records: len(vector.records), Want: vector.want, Digest: digest}
		if err != nil {
			reproduced.Error = err.Error()
		}
		vectors = append(vectors, reproduced)
	}
	return vectors
}

// configMapRolloutRefusal is one invalid bundle the proof built from the project's own genuine
// bundle, the cause it carries, the sentinel error of that cause configdigest.ReadBundle must
// refuse it with, and what ReadBundle answered: Refused is whether that answer is the sentinel
// (errors.Is). One row checks configdigest.Digest itself, where a duplicate record is refused
// (Manifest empty).
type configMapRolloutRefusal struct {
	Case     string `json:"case"`
	Cause    string `json:"cause"`
	Want     string `json:"want"`
	Manifest string `json:"manifest,omitempty"`
	Refused  bool   `json:"refused"`
	Error    string `json:"error"`
}

// configMapRolloutPayloadEdit is one payload's three files as an invalid bundle's edit changes
// them: its legion.yaml, its ConfigMaps and its input references. records and digest are the
// genuine payload's, which an edit that recomputes the claimed digest starts from.
type configMapRolloutPayloadEdit struct {
	legionYAML string
	objects    []corev1.ConfigMap
	inputs     []configdigest.Input
	records    []configdigest.Record
	digest     string
}

// claim sets the config_digest the payload's legion.yaml configures to the canonical digest of
// records: the claimed digest of an invalid list, recomputed over it.
func (p *configMapRolloutPayloadEdit) claim(records []configdigest.Record) error {
	digest, err := configdigest.Digest(slices.Clone(records))
	if err != nil {
		return err
	}
	line := "      config_digest: "
	if strings.Count(p.legionYAML, line+p.digest+"\n") != 1 {
		return fmt.Errorf("the genuine legion.yaml holds no one line %q", line+p.digest)
	}
	p.legionYAML = strings.Replace(p.legionYAML, line+p.digest+"\n", line+digest+"\n", 1)
	return nil
}

// object is the payload's ConfigMap named name, or an error naming it.
func (p *configMapRolloutPayloadEdit) object(name string) (*corev1.ConfigMap, error) {
	at := slices.IndexFunc(p.objects, func(o corev1.ConfigMap) bool { return o.Name == name })
	if at < 0 {
		return nil, fmt.Errorf("the genuine payload holds no ConfigMap %s", name)
	}
	return &p.objects[at], nil
}

// configMapRolloutRefusalCase is one invalid bundle the bundle-refusals check builds: its name, the
// cause it carries, the sentinel error of that cause, and the edit of the genuine before payload
// that makes it.
type configMapRolloutRefusalCase struct {
	name, cause string
	want        error
	edit        func(*configMapRolloutPayloadEdit) error
}

// configMapRolloutRefusalCases is every invalid bundle the bundle-refusals check builds, each an
// edit of the genuine before payload and the sentinel of its cause: the consumed
// legion-kube-namespace/namespace record omitted, with the claimed digest recomputed over the
// shortened list; the file sub_path record's destination moved to mount_path plus the projected
// path, and to the bare key, each with its digest recomputed; a referenced ConfigMap missing, and a
// referenced key; a reference named twice; a key in both data and binaryData; and changed raw bytes
// under the claimed digest unchanged. subPath is the file sub_path mount the loaded pod
// configuration names at the operator route's models.yml: its sub_path is the projected path.
func configMapRolloutRefusalCases(run configMapRolloutRun, subPath corev1.VolumeMount) []configMapRolloutRefusalCase {
	moveSubPath := func(destination func(configdigest.Record) string) func(*configMapRolloutPayloadEdit) error {
		return func(p *configMapRolloutPayloadEdit) error {
			at := slices.IndexFunc(p.records, func(r configdigest.Record) bool { return r.Destination == subPath.MountPath })
			if at < 0 {
				return fmt.Errorf("the genuine payload consumes nothing at the sub_path mount %s", subPath.MountPath)
			}
			records := slices.Clone(p.records)
			moved := records[at]
			moved.Destination = destination(moved)
			records[at] = moved
			for i := range p.inputs {
				if p.inputs[i] == p.records[at].Input {
					p.inputs[i] = moved.Input
				}
			}
			return p.claim(records)
		}
	}
	return []configMapRolloutRefusalCase{
		{name: "omitted-namespace-record", want: configdigest.ErrOmittedInput,
			cause: "the consumed " + configMapRolloutNamespaceMap + "/namespace record omitted, its claimed digest recomputed over the shortened list",
			edit: func(p *configMapRolloutPayloadEdit) error {
				omitted := func(in configdigest.Input) bool {
					return in.ConfigMap == configMapRolloutNamespaceMap && in.Key == "namespace"
				}
				if !slices.ContainsFunc(p.inputs, omitted) {
					return errors.New("the genuine payload names no " + configMapRolloutNamespaceMap + "/namespace input")
				}
				p.inputs = slices.DeleteFunc(p.inputs, omitted)
				return p.claim(slices.DeleteFunc(slices.Clone(p.records), func(r configdigest.Record) bool { return omitted(r.Input) }))
			}},
		{name: "sub-path-destination-joined", want: configdigest.ErrUnconsumedInput,
			cause: "the file sub_path record's destination moved to mount_path plus its projected path, its claimed digest recomputed",
			edit:  moveSubPath(func(configdigest.Record) string { return path.Join(subPath.MountPath, subPath.SubPath) })},
		{name: "sub-path-destination-key", want: configdigest.ErrUnconsumedInput,
			cause: "the file sub_path record's destination moved to its bare key, its claimed digest recomputed",
			edit:  moveSubPath(func(r configdigest.Record) string { return r.Key })},
		{name: "missing-configmap", want: configdigest.ErrMissingConfigMap,
			cause: "the referenced ConfigMap " + run.mapName(configMapRolloutWholePart) + " missing",
			edit: func(p *configMapRolloutPayloadEdit) error {
				if _, err := p.object(run.mapName(configMapRolloutWholePart)); err != nil {
					return err
				}
				p.objects = slices.DeleteFunc(p.objects, func(o corev1.ConfigMap) bool { return o.Name == run.mapName(configMapRolloutWholePart) })
				return nil
			}},
		{name: "missing-key", want: configdigest.ErrMissingKey,
			cause: "the referenced key project-overlay.yml missing from " + run.mapName(configMapRolloutProjectPart),
			edit: func(p *configMapRolloutPayloadEdit) error {
				object, err := p.object(run.mapName(configMapRolloutProjectPart))
				if err != nil {
					return err
				}
				delete(object.Data, "project-overlay.yml")
				return nil
			}},
		{name: "duplicate-record", want: configdigest.ErrDuplicateReference,
			cause: "one consumed input's record named twice in the inputs",
			edit: func(p *configMapRolloutPayloadEdit) error {
				p.inputs = append(p.inputs, p.inputs[0])
				return nil
			}},
		{name: "data-and-binary-data", want: configdigest.ErrDataAndBinaryData,
			cause: "the key notes.txt of " + run.mapName(configMapRolloutWholePart) + " in both data and binaryData",
			edit: func(p *configMapRolloutPayloadEdit) error {
				object, err := p.object(run.mapName(configMapRolloutWholePart))
				if err != nil {
					return err
				}
				object.BinaryData["notes.txt"] = []byte{0x00}
				return nil
			}},
		{name: "changed-bytes", want: configdigest.ErrDigestMismatch,
			cause: "the raw bytes of rules.md changed under the claimed digest unchanged",
			edit: func(p *configMapRolloutPayloadEdit) error {
				object, err := p.object(run.mapName(configMapRolloutProjectPart))
				if err != nil {
					return err
				}
				object.Data["rules.md"] += "A changed line.\n"
				return nil
			}},
	}
}

// configMapRolloutSentinel is the name of err among the sentinels the refusal cases want.
func configMapRolloutSentinel(err error) string {
	for name, sentinel := range map[string]error{
		"ErrOmittedInput": configdigest.ErrOmittedInput, "ErrUnconsumedInput": configdigest.ErrUnconsumedInput,
		"ErrMissingConfigMap": configdigest.ErrMissingConfigMap, "ErrMissingKey": configdigest.ErrMissingKey,
		"ErrDuplicateReference": configdigest.ErrDuplicateReference, "ErrDataAndBinaryData": configdigest.ErrDataAndBinaryData,
		"ErrDigestMismatch": configdigest.ErrDigestMismatch, "ErrDuplicateRecord": configdigest.ErrDuplicateRecord,
	} {
		if err == sentinel {
			return "configdigest." + name
		}
	}
	return err.Error()
}

// configMapRolloutRefusals builds each invalid bundle of configMapRolloutRefusalCases under dir,
// one directory a case, from the project's own genuine bundle, which configdigest.ReadBundle must
// accept first: every payload file the manifest names copied as it is, the manifest as it is, and
// the before payload's files as the case's edit leaves them. It answers each case with what
// ReadBundle answered for it, and one row more for configdigest.Digest over the genuine records with
// one record twice, which must refuse it ErrDuplicateRecord. An error is a bundle the proof could not
// build, never a refusal.
func configMapRolloutRefusals(run configMapRolloutRun, dir string) ([]configMapRolloutRefusal, error) {
	bundle, err := configdigest.ReadBundle(run.manifest())
	if err != nil {
		return nil, fmt.Errorf("the run's own bundle: %w", err)
	}
	manifest := bundle.Manifest
	before := filepath.Join(run.stagesDir(), filepath.FromSlash(manifest.Before.LegionYAML))
	genuine, err := os.ReadFile(before)
	if err != nil {
		return nil, err
	}
	block, err := config.ReadKubernetesFile(before)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(block.Pod.VolumeMounts, func(m corev1.VolumeMount) bool { return m.MountPath == configMapRolloutModelsPath })
	if at < 0 || block.Pod.VolumeMounts[at].SubPath == "" {
		return nil, fmt.Errorf("%s mounts no file by sub_path at %s", before, configMapRolloutModelsPath)
	}
	subPath := block.Pod.VolumeMounts[at]
	objects, err := readConfigMapRolloutObjects(filepath.Join(run.stagesDir(), filepath.FromSlash(manifest.Before.ConfigMaps)))
	if err != nil {
		return nil, err
	}
	var inputs []configdigest.Input
	raw, err := os.ReadFile(filepath.Join(run.stagesDir(), filepath.FromSlash(manifest.Before.Inputs)))
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &inputs); err != nil {
		return nil, err
	}
	payloads := []configdigest.Files{manifest.Before}
	for _, after := range manifest.After {
		payloads = append(payloads, after.Files)
	}
	write := func(name string, value []byte) error {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		return os.WriteFile(name, value, 0o644)
	}
	encode := func(value any) ([]byte, error) {
		encoded, err := json.MarshalIndent(value, "", "  ")
		return append(encoded, '\n'), err
	}
	var refusals []configMapRolloutRefusal
	for _, c := range configMapRolloutRefusalCases(run, subPath) {
		caseDir := filepath.Join(dir, c.name)
		for _, files := range payloads {
			for _, name := range []string{files.LegionYAML, files.ConfigMaps, files.Inputs} {
				value, err := os.ReadFile(filepath.Join(run.stagesDir(), filepath.FromSlash(name)))
				if err != nil {
					return nil, err
				}
				if err := write(filepath.Join(caseDir, filepath.FromSlash(name)), value); err != nil {
					return nil, err
				}
			}
		}
		encoded, err := encode(manifest)
		if err != nil {
			return nil, err
		}
		if err := write(filepath.Join(caseDir, "manifest.json"), encoded); err != nil {
			return nil, err
		}
		edit := &configMapRolloutPayloadEdit{legionYAML: string(genuine), inputs: slices.Clone(inputs),
			records: slices.Clone(bundle.Before.Records), digest: bundle.Before.Digest}
		for _, object := range objects {
			edit.objects = append(edit.objects, *object.DeepCopy())
		}
		if err := c.edit(edit); err != nil {
			return nil, fmt.Errorf("build the invalid bundle %s: %w", c.name, err)
		}
		edited := map[string]any{manifest.Before.ConfigMaps: edit.objects, manifest.Before.Inputs: edit.inputs}
		for name, value := range edited {
			encoded, err := encode(value)
			if err != nil {
				return nil, err
			}
			if err := write(filepath.Join(caseDir, filepath.FromSlash(name)), encoded); err != nil {
				return nil, err
			}
		}
		if err := write(filepath.Join(caseDir, filepath.FromSlash(manifest.Before.LegionYAML)), []byte(edit.legionYAML)); err != nil {
			return nil, err
		}
		refusal := configMapRolloutRefusal{Case: c.name, Cause: c.cause, Want: configMapRolloutSentinel(c.want), Manifest: filepath.Join(caseDir, "manifest.json")}
		if _, err := configdigest.ReadBundle(refusal.Manifest); err != nil {
			refusal.Refused, refusal.Error = errors.Is(err, c.want), err.Error()
		}
		refusals = append(refusals, refusal)
	}
	duplicate := configMapRolloutRefusal{Case: "duplicate-record-digest", Want: configMapRolloutSentinel(configdigest.ErrDuplicateRecord),
		Cause: "configdigest.Digest over the genuine before payload's records with its first record twice"}
	if _, err := configdigest.Digest(append(slices.Clone(bundle.Before.Records), bundle.Before.Records[0])); err != nil {
		duplicate.Refused, duplicate.Error = errors.Is(err, configdigest.ErrDuplicateRecord), err.Error()
	}
	return append(refusals, duplicate), nil
}

// configMapRolloutSentinels is the name of every sentinel error of configdigest's that err carries
// (errors.Is), in a fixed order: what a refused bundle is refused for, as the run names it.
func configMapRolloutSentinels(err error) []string {
	names := []string{}
	for _, sentinel := range []struct {
		name string
		err  error
	}{
		{"ErrMalformedJSON", configdigest.ErrMalformedJSON}, {"ErrSchemaVersion", configdigest.ErrSchemaVersion},
		{"ErrMissingField", configdigest.ErrMissingField}, {"ErrDuplicateFamily", configdigest.ErrDuplicateFamily},
		{"ErrPayloadPath", configdigest.ErrPayloadPath}, {"ErrOmittedInput", configdigest.ErrOmittedInput},
		{"ErrUnconsumedInput", configdigest.ErrUnconsumedInput}, {"ErrDuplicateReference", configdigest.ErrDuplicateReference},
		{"ErrDigestMismatch", configdigest.ErrDigestMismatch}, {"ErrDuplicateRecord", configdigest.ErrDuplicateRecord},
		{"ErrDestinationKind", configdigest.ErrDestinationKind}, {"ErrConfigMapIdentity", configdigest.ErrConfigMapIdentity},
		{"ErrDuplicateConfigMap", configdigest.ErrDuplicateConfigMap}, {"ErrDataAndBinaryData", configdigest.ErrDataAndBinaryData},
		{"ErrMissingConfigMap", configdigest.ErrMissingConfigMap}, {"ErrMissingKey", configdigest.ErrMissingKey},
		{"ErrUncoveredRoute", configdigest.ErrUncoveredRoute}, {"ErrSecretShadow", configdigest.ErrSecretShadow},
	} {
		if errors.Is(err, sentinel.err) {
			names = append(names, "configdigest."+sentinel.name)
		}
	}
	return names
}

// ---- the published mode's stale-digest control --------------------------------------------------

// configMapRolloutControlStage is the directory, beside the project's stages, of the stale-digest
// control of the after case family: the published mode's --control stale-digest.
func configMapRolloutControlStage(family string) string { return "stale-digest-" + family }

// configMapRolloutControl is the stale-digest control of one after case as its write left it: its
// legion.yaml, the after case's ConfigMaps it deploys, the before payload's digest, which its
// legion.yaml configures, the after payload's, which it does not, and the one line, counted from
// 1, where its legion.yaml differs from the after case's.
type configMapRolloutControl struct {
	Family       string `json:"family"`
	LegionYAML   string `json:"legionYaml"`
	ConfigMaps   string `json:"configMaps"`
	BeforeDigest string `json:"beforeDigest"`
	AfterDigest  string `json:"afterDigest"`
	Line         int    `json:"line"`
}

// writeConfigMapRolloutControl writes the stale-digest control of the after case family of the
// project's bundle, once configdigest.ReadBundle has accepted that bundle whole: the after case's
// legion.yaml with its runtime.kubernetes.pod.config_digest line alone set to the before payload's
// digest, so the after case's data deploys under the before digest. The control is never part of
// a bundle and never goes through ReadBundle, which would refuse it (ErrDigestMismatch): it is the
// deliberate mismatch of the approved negative control, made only from inputs already validated.
// It holds the file to that one change, read back with the daemon's own reader.
func writeConfigMapRolloutControl(run configMapRolloutRun, family string) (configMapRolloutControl, error) {
	bundle, err := configdigest.ReadBundle(run.manifest())
	if err != nil {
		return configMapRolloutControl{}, fmt.Errorf("the run's bundle, which a control is written over only once it is valid: %w", err)
	}
	at := slices.IndexFunc(bundle.Manifest.After, func(after configdigest.AfterFiles) bool { return after.Family == family })
	if at < 0 {
		return configMapRolloutControl{}, fmt.Errorf("the run's bundle holds no after case %s", family)
	}
	files := bundle.Manifest.After[at].Files
	source := filepath.Join(run.stagesDir(), filepath.FromSlash(files.LegionYAML))
	raw, err := os.ReadFile(source)
	if err != nil {
		return configMapRolloutControl{}, err
	}
	lines := strings.Split(string(raw), "\n")
	node, depth, err := configMapRolloutYAMLFind(lines, []string{"runtime", "kubernetes", "pod", "config_digest"})
	switch {
	case err != nil:
		return configMapRolloutControl{}, fmt.Errorf("%s: %w", source, err)
	case depth != 4 || node.End != node.Start+1:
		return configMapRolloutControl{}, fmt.Errorf("%s holds no one line of runtime.kubernetes.pod.config_digest", source)
	}
	control := configMapRolloutControl{
		Family: family, ConfigMaps: filepath.Join(run.stagesDir(), filepath.FromSlash(files.ConfigMaps)),
		BeforeDigest: bundle.Before.Digest, AfterDigest: bundle.After[at].Digest, Line: node.Start + 1,
	}
	if control.BeforeDigest == control.AfterDigest {
		return configMapRolloutControl{}, fmt.Errorf("the after case %s has the before payload's digest %s, so it leaves no stale digest to hold", family, control.BeforeDigest)
	}
	lines[node.Start] = strings.Repeat(" ", node.Indent) + "config_digest: " + control.BeforeDigest
	dir := filepath.Join(run.stagesDir(), configMapRolloutControlStage(family))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return configMapRolloutControl{}, err
	}
	control.LegionYAML = filepath.Join(dir, "legion.yaml")
	if err := os.WriteFile(control.LegionYAML, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		return configMapRolloutControl{}, err
	}
	after, err := config.ReadKubernetesFile(source)
	if err != nil {
		return configMapRolloutControl{}, err
	}
	held, err := config.ReadKubernetesFile(control.LegionYAML)
	if err != nil {
		return configMapRolloutControl{}, err
	}
	if held.Pod.ConfigDigest != control.BeforeDigest {
		return configMapRolloutControl{}, fmt.Errorf("%s configures config_digest %s, not the before payload's %s", control.LegionYAML, held.Pod.ConfigDigest, control.BeforeDigest)
	}
	held.Pod.ConfigDigest = after.Pod.ConfigDigest
	want, err := configMapRolloutBinding(after)
	if err != nil {
		return configMapRolloutControl{}, err
	}
	got, err := configMapRolloutBinding(held)
	if err != nil {
		return configMapRolloutControl{}, err
	}
	if !bytes.Equal(got, want) {
		return configMapRolloutControl{}, fmt.Errorf("%s reads other volumes, mounts or namespace than the after case %s's %s", control.LegionYAML, family, source)
	}
	return control, nil
}

// configMapRolloutBinding is the producer binding of a payload's legion.yaml as the daemon's own
// reader holds it (config.ReadKubernetesFile), as JSON: runtime.kubernetes.namespace, which every
// record names, and runtime.kubernetes.pod's volumes, mounts and config_digest.
func configMapRolloutBinding(block *config.Kubernetes) ([]byte, error) {
	return json.Marshal(struct {
		Namespace    string               `json:"namespace"`
		Volumes      []corev1.Volume      `json:"volumes"`
		VolumeMounts []corev1.VolumeMount `json:"volumeMounts"`
		ConfigDigest string               `json:"configDigest"`
	}{block.Namespace, block.Pod.Volumes, block.Pod.VolumeMounts, block.Pod.ConfigDigest})
}

// ---- the published mode's producer bundle ------------------------------------------------------

// configMapRolloutHashSetupScript is configMapRolloutSetupScript printing no bytes: each receipt
// names the sha256 of what the role read and "-" where the bytes would be. A run on a producer's
// bundle names it as its setup hook, since that bundle's values are private and a pod's container
// log reaches the evidence on a failure (lib/kind-sandbox.sh's teardown).
const configMapRolloutHashSetupScript = `for f do ` +
	`if [ -f "$f" ]; then sum=$(sha256sum <"$f" | cut -c1-64); else sum=missing; fi; ` +
	`printf '%s %s %s %s %s %s -\n' ` + configMapRolloutReceiptMark + ` "${POD_UID:--}" "${LEGION_ROLE:--}" "${LEGION_GENERATION:--}" "$f" "$sum"; ` +
	`done; ` +
	`files=$(printf %s "${PI_CONFIG_FILES:-}" | base64 -w0); ` +
	`printf '%s %s %s %s %s\n' ` + configMapRolloutConfigMark + ` "${POD_UID:--}" "${LEGION_ROLE:--}" "${LEGION_GENERATION:--}" "${files:--}"; ` +
	`exit 0`

// configMapRolloutFamilyName is the shape of an after case's family the run names a stage by, a
// directory beside the project's stages: lowercase words of letters and digits joined by dashes.
var configMapRolloutFamilyName = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// configMapRolloutFamilyRefused is why the run cannot name a stage by family, nil where it can:
// the family is no directory name of configMapRolloutFamilyName's shape, it is the before stage's,
// or it would name another family's stale-digest control.
func configMapRolloutFamilyRefused(family string) error {
	switch {
	case !configMapRolloutFamilyName.MatchString(family):
		return fmt.Errorf("the after case's family %q is no stage name the run can give a directory: lowercase letters and digits in words joined by dashes", family)
	case family == "before":
		return errors.New("an after case's family is before, the name of the before payload's stage")
	case strings.HasPrefix(family, configMapRolloutControlStage("")):
		return fmt.Errorf("the after case's family %q starts as a stale-digest control's directory does", family)
	}
	return nil
}

// configMapRolloutEnvironmentKeys are the settings of a producer's legion.yaml that name its real
// deployment's environment, which a kind run cannot reach: its daemon's state directory, store,
// ports and addresses, the token files, Dispatch and its broker, the listener, NATS and its
// credentials, its private-name rules file and its leak check's repository, both on its own hosts,
// its GitHub Apps, and in runtime.kubernetes its worker image, storage class, cluster credentials,
// scheduling, resources (the kind node's capacity), session store, agent secrets, repository
// cache, setup hook (the proof's reader), Sandbox runtime and its pods' service accounts. The
// derivation sets each of them as the run's own legion.yaml for the project sets it, or removes it
// where that file sets none. Nothing else is touched: runtime.kubernetes.namespace and
// runtime.kubernetes.pod's volumes, mounts, environment and config_digest, the projects, the role
// files, every timing and every other key stay as the producer wrote them.
var configMapRolloutEnvironmentKeys = []string{
	"state_dir", "postgres_dsn", "port", "worker_stream_port", "bind", "advertise_host", "daemon_url",
	"operator_token_file", "dispatch_url", "dispatch_token_file", "dispatch_token_broker", "dispatch_token_transition_file",
	"envoy_url", "envoy_token_file", "nats_urls", "nats_nkey_seed_file", "nats_daemon_nkey_seed_file",
	"nats_daemon_service_token_file", "private_name_rules_file", "leak_check", "github_apps",
	"runtime.kubernetes.image", "runtime.kubernetes.storage_class", "runtime.kubernetes.kubeconfig", "runtime.kubernetes.context",
	"runtime.kubernetes.scheduling", "runtime.kubernetes.resources", "runtime.kubernetes.session_store",
	"runtime.kubernetes.session_dsn_secret", "runtime.kubernetes.session_database", "runtime.kubernetes.agent_secrets",
	"runtime.kubernetes.repository_cache", "runtime.kubernetes.setup", "runtime.kubernetes.sandbox",
	"runtime.kubernetes.pod.service_account", "runtime.kubernetes.pod.controller_service_account",
}

// configMapRolloutSubstitution is one environment setting the derivation substituted, as the
// substitution record keeps it: the key, what the derivation did (replaced, removed or added), the
// sha256 of the producer's value as its legion.yaml writes it, never the value ("" where the
// producer sets none), and the fixture's value as the run's own legion.yaml writes it ("" where
// removed).
type configMapRolloutSubstitution struct {
	Key            string `json:"key"`
	Action         string `json:"action"`
	ProducerSHA256 string `json:"producerSha256,omitempty"`
	Fixture        string `json:"fixture,omitempty"`
}

// configMapRolloutDerivedPayload is one payload of a producer's bundle as the derivation holds it:
// its case (before or the family), its digest and its records' count, the sha256 of the producer's
// legion.yaml and of the fixture's, of its ConfigMaps file and its inputs file, each copied byte for
// byte, and of its binding (configMapRolloutBinding), the same in the producer's file and the
// fixture's.
type configMapRolloutDerivedPayload struct {
	Case             string `json:"case"`
	Digest           string `json:"digest"`
	Records          int    `json:"records"`
	ProducerYAML     string `json:"producerLegionYamlSha256"`
	FixtureYAML      string `json:"fixtureLegionYamlSha256"`
	ConfigMaps       string `json:"configMapsSha256"`
	Inputs           string `json:"inputsSha256"`
	Binding          string `json:"bindingSha256"`
	BindingIdentical bool   `json:"bindingIdentical"`
}

// configMapRolloutDerivation is the substitution record of a fixture derived from a producer's
// bundle: its project and producer commit, each payload (configMapRolloutDerivedPayload), the
// substitutions, the same for every payload, and the producer's top-level keys kept as written.
type configMapRolloutDerivation struct {
	Project        string                           `json:"project"`
	ProducerCommit string                           `json:"producerCommit"`
	Payloads       []configMapRolloutDerivedPayload `json:"payloads"`
	Substitutions  []configMapRolloutSubstitution   `json:"substitutions"`
	Kept           []string                         `json:"kept"`
}

// configMapRolloutSHA256 is the sha256 of value, in lowercase hex.
func configMapRolloutSHA256(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

// configMapRolloutHashSetup is the setup hook a run on a producer's bundle names: the hash-only
// reader (configMapRolloutHashSetupScript) of every destination any payload of bundle consumes,
// sorted, so every stage's file names one hook.
func configMapRolloutHashSetup(bundle configdigest.Bundle) []string {
	var destinations []string
	for _, payload := range append([]configdigest.Payload{bundle.Before}, bundle.After...) {
		for _, record := range payload.Records {
			destinations = append(destinations, record.Destination)
		}
	}
	slices.Sort(destinations)
	return append([]string{"/bin/sh", "-c", configMapRolloutHashSetupScript, configMapRolloutReceiptMark}, slices.Compact(destinations)...)
}

// deriveConfigMapRolloutBundle derives the run's fixture from the producer's bundle whose manifest
// is at genuine, which configdigest.ReadBundle must accept whole first: under the project's stages
// directory, one directory a payload (before and each family), each holding the producer's
// legion.yaml with every environment setting (configMapRolloutEnvironmentKeys) set as the run's
// own legion.yaml for the project sets it (configMapRolloutSubstitute), and the producer's
// ConfigMaps and inputs files copied byte for byte, and a manifest naming them. It then holds the
// producer binding to what it was, with the run's own readers: each payload's binding
// (configMapRolloutBinding) is byte for byte the producer's, and ReadBundle reads the derived
// bundle at the producer's digests and records. It answers the substitution record.
func deriveConfigMapRolloutBundle(run configMapRolloutRun, genuine string) (configMapRolloutDerivation, error) {
	bundle, err := configdigest.ReadBundle(genuine)
	if err != nil {
		return configMapRolloutDerivation{}, fmt.Errorf("the producer's bundle: %w", err)
	}
	manifest := bundle.Manifest
	if manifest.Project != run.Project {
		return configMapRolloutDerivation{}, fmt.Errorf("the producer's bundle is project %s, and the run derives project %s", manifest.Project, run.Project)
	}
	fixture, err := configMapRolloutLegionYAML(run, configMapRolloutHashSetup(bundle), "")
	if err != nil {
		return configMapRolloutDerivation{}, err
	}
	type payload struct {
		name  string
		files configdigest.Files
		read  configdigest.Payload
	}
	payloads := []payload{{"before", manifest.Before, bundle.Before}}
	for i, after := range manifest.After {
		if err := configMapRolloutFamilyRefused(after.Family); err != nil {
			return configMapRolloutDerivation{}, err
		}
		payloads = append(payloads, payload{after.Family, after.Files, bundle.After[i]})
	}
	record := configMapRolloutDerivation{Project: manifest.Project, ProducerCommit: manifest.ProducerCommit}
	derived := configdigest.Manifest{SchemaVersion: 1, Project: manifest.Project, ProducerCommit: manifest.ProducerCommit, After: []configdigest.AfterFiles{}}
	directory := filepath.Dir(genuine)
	for _, p := range payloads {
		dir := filepath.Join(run.stagesDir(), p.name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return configMapRolloutDerivation{}, err
		}
		files := configdigest.Files{LegionYAML: path.Join(p.name, "legion.yaml"), ConfigMaps: path.Join(p.name, "configmaps.json"), Inputs: path.Join(p.name, "inputs.json")}
		held := configMapRolloutDerivedPayload{Case: p.name, Digest: p.read.Digest, Records: len(p.read.Records)}
		producer := filepath.Join(directory, filepath.FromSlash(p.files.LegionYAML))
		raw, err := os.ReadFile(producer)
		if err != nil {
			return configMapRolloutDerivation{}, err
		}
		text, substitutions, kept, err := configMapRolloutSubstitute(string(raw), fixture)
		if err != nil {
			return configMapRolloutDerivation{}, fmt.Errorf("the %s payload's legion.yaml: %w", p.name, err)
		}
		if p.name == "before" {
			record.Substitutions, record.Kept = substitutions, kept
		} else if !slices.Equal(substitutions, record.Substitutions) || !slices.Equal(kept, record.Kept) {
			return configMapRolloutDerivation{}, fmt.Errorf("the %s payload's legion.yaml sets other environment settings or other keys than the before payload's, where a payload differs from before in its startup data and its config_digest alone", p.name)
		}
		held.ProducerYAML, held.FixtureYAML = configMapRolloutSHA256(raw), configMapRolloutSHA256([]byte(text))
		if err := os.WriteFile(filepath.Join(run.stagesDir(), filepath.FromSlash(files.LegionYAML)), []byte(text), 0o644); err != nil {
			return configMapRolloutDerivation{}, err
		}
		for _, copied := range []struct {
			from, to string
			sum      *string
		}{{p.files.ConfigMaps, files.ConfigMaps, &held.ConfigMaps}, {p.files.Inputs, files.Inputs, &held.Inputs}} {
			value, err := os.ReadFile(filepath.Join(directory, filepath.FromSlash(copied.from)))
			if err != nil {
				return configMapRolloutDerivation{}, err
			}
			*copied.sum = configMapRolloutSHA256(value)
			if err := os.WriteFile(filepath.Join(run.stagesDir(), filepath.FromSlash(copied.to)), value, 0o644); err != nil {
				return configMapRolloutDerivation{}, err
			}
		}
		bindings := make([][]byte, 2)
		for i, file := range []string{producer, filepath.Join(run.stagesDir(), filepath.FromSlash(files.LegionYAML))} {
			block, err := config.ReadKubernetesFile(file)
			if err != nil {
				return configMapRolloutDerivation{}, err
			}
			if bindings[i], err = configMapRolloutBinding(block); err != nil {
				return configMapRolloutDerivation{}, err
			}
		}
		held.Binding, held.BindingIdentical = configMapRolloutSHA256(bindings[0]), bytes.Equal(bindings[0], bindings[1])
		if !held.BindingIdentical {
			return configMapRolloutDerivation{}, fmt.Errorf("the fixture of the %s payload reads another runtime.kubernetes.namespace or other pod volumes, mounts or config_digest than the producer's legion.yaml: the substitution changed the producer binding", p.name)
		}
		record.Payloads = append(record.Payloads, held)
		if p.name == "before" {
			derived.Before = files
		} else {
			derived.After = append(derived.After, configdigest.AfterFiles{Family: p.name, Files: files})
		}
	}
	encoded, err := json.MarshalIndent(derived, "", "  ")
	if err != nil {
		return configMapRolloutDerivation{}, err
	}
	if err := os.WriteFile(run.manifest(), append(encoded, '\n'), 0o644); err != nil {
		return configMapRolloutDerivation{}, err
	}
	check, err := configdigest.ReadBundle(run.manifest())
	if err != nil {
		return configMapRolloutDerivation{}, fmt.Errorf("the derived fixture's bundle: %w", err)
	}
	same := func(a, b configdigest.Payload) bool {
		return a.Digest == b.Digest && slices.EqualFunc(a.Records, b.Records, func(x, y configdigest.Record) bool {
			return x.Input == y.Input && bytes.Equal(x.Value, y.Value)
		})
	}
	if !same(check.Before, bundle.Before) || !slices.EqualFunc(check.After, bundle.After, same) {
		return configMapRolloutDerivation{}, errors.New("configdigest.ReadBundle reads the derived fixture at other digests or records than the producer's bundle")
	}
	return record, nil
}

// configMapRolloutFixtureHolds is every way the configuration cfg, loaded from a payload the
// derivation wrote for run, is not the fixture it set, joined: another project than run's, a
// controller the daemon does not launch, which the proof's controller case needs, or a substituted
// address, file, image, cluster or setup hook other than the run's own.
func configMapRolloutFixtureHolds(run configMapRolloutRun, cfg config.Config, setup []string) error {
	var refusals []error
	if cfg.Project != run.Project {
		refusals = append(refusals, fmt.Errorf("the fixture is project %s, not %s", cfg.Project, run.Project))
	}
	if cfg.ControllerLaunch != config.ControllerLaunchDaemon {
		refusals = append(refusals, fmt.Errorf("the producer's legion.yaml launches the controller as %q, and the proof's controller case is a daemon-launched controller (controller: %s)", cfg.ControllerLaunch, config.ControllerLaunchDaemon))
	}
	k := cfg.Runtime.Kubernetes
	if k == nil {
		return errors.Join(append(refusals, errors.New("the fixture has no runtime.kubernetes block"))...)
	}
	for _, held := range []struct{ key, got, want string }{
		{"state_dir", cfg.StateDir, run.stateDir()}, {"daemon_url", cfg.DaemonURL, run.url(configMapRolloutAPIPort)},
		{"envoy_url", cfg.EnvoyURL, run.url(configMapRolloutListenerPort)}, {"dispatch_url", cfg.DispatchURL, run.url(run.dispatchPort())},
		{"runtime.kubernetes.image", k.Image, run.Image}, {"runtime.kubernetes.kubeconfig", k.Kubeconfig, run.Kubeconfig},
		{"runtime.kubernetes.context", k.Context, run.KubeContext},
	} {
		if held.got != held.want {
			refusals = append(refusals, fmt.Errorf("the fixture's %s is %q, not the run's %q", held.key, held.got, held.want))
		}
	}
	if !slices.Equal(k.Setup, setup) {
		refusals = append(refusals, fmt.Errorf("the fixture's runtime.kubernetes.setup is %q, not the run's reader %q", k.Setup, setup))
	}
	return errors.Join(refusals...)
}

// configMapRolloutYAMLKey is one line of a block mapping that opens a key: its indentation, the key
// bare or quoted, and what follows the colon on the line.
var configMapRolloutYAMLKey = regexp.MustCompile(`^( *)(?:"([^"\\]*)"|'([^']*)'|([A-Za-z0-9_][A-Za-z0-9_./\-]*)) *:(?:[ \t]+(.*))?$`)

// configMapRolloutYAMLNode is one key's node in the lines of a YAML file: lines[Start] opens the
// key, lines[Start:End] are its node, Indent is the key line's indentation, and Inline is what
// follows the colon on that line, trimmed: "" or a comment for a node whose value is the lines
// below it.
type configMapRolloutYAMLNode struct {
	Start, End, Indent int
	Key, Inline        string
}

// block is whether the node's value is the lines below its key's line.
func (n configMapRolloutYAMLNode) block() bool {
	return n.Inline == "" || strings.HasPrefix(n.Inline, "#")
}

// configMapRolloutYAMLContent is whether line holds YAML content: not blank, no comment and no
// document marker.
func configMapRolloutYAMLContent(line string) bool {
	trimmed := strings.TrimSpace(line)
	return trimmed != "" && !strings.HasPrefix(trimmed, "#") && trimmed != "---" && trimmed != "..."
}

func configMapRolloutYAMLIndent(line string) int { return len(line) - len(strings.TrimLeft(line, " ")) }

// configMapRolloutYAMLChildren is each key's node of the block mapping lines[lo:hi] holds, in file
// order. A node runs over every line indented deeper than its key, and over the items of a block
// sequence written at its key's own indentation. A line of the mapping's indentation that opens no
// key, or a line indented otherwise, is an error: the derivation edits block mappings alone.
func configMapRolloutYAMLChildren(lines []string, lo, hi int) ([]configMapRolloutYAMLNode, error) {
	var nodes []configMapRolloutYAMLNode
	indent := -1
	for i := lo; i < hi; {
		if !configMapRolloutYAMLContent(lines[i]) {
			i++
			continue
		}
		at := configMapRolloutYAMLIndent(lines[i])
		if indent < 0 {
			indent = at
		}
		if at != indent {
			return nil, fmt.Errorf("line %d is indented %d spaces where its mapping's keys are indented %d", i+1, at, indent)
		}
		match := configMapRolloutYAMLKey.FindStringSubmatch(lines[i])
		if match == nil {
			return nil, fmt.Errorf("line %d opens no key of a block mapping", i+1)
		}
		node := configMapRolloutYAMLNode{Start: i, Indent: at, Key: match[2] + match[3] + match[4], Inline: strings.TrimSpace(match[5])}
		last := i
		for j := i + 1; j < hi; j++ {
			if !configMapRolloutYAMLContent(lines[j]) {
				continue
			}
			inner := configMapRolloutYAMLIndent(lines[j])
			if inner > at || (inner == at && node.block() && strings.HasPrefix(strings.TrimSpace(lines[j]), "-")) {
				last = j
				continue
			}
			break
		}
		node.End = last + 1
		nodes = append(nodes, node)
		i = node.End
	}
	return nodes, nil
}

// configMapRolloutYAMLFind is the node of the key path names in lines, and how many of path's keys
// were found on the way: len(path) where the node is found, and otherwise the number of leading
// keys found, the node then being the last of them (none for 0). A key on the way written in flow
// style, whose members no line of their own holds, is an error.
func configMapRolloutYAMLFind(lines []string, path []string) (configMapRolloutYAMLNode, int, error) {
	lo, hi := 0, len(lines)
	var found configMapRolloutYAMLNode
	for depth, key := range path {
		children, err := configMapRolloutYAMLChildren(lines, lo, hi)
		if err != nil {
			return found, depth, err
		}
		at := slices.IndexFunc(children, func(n configMapRolloutYAMLNode) bool { return n.Key == key })
		if at < 0 {
			return found, depth, nil
		}
		found = children[at]
		if depth < len(path)-1 {
			if !found.block() {
				return found, depth + 1, fmt.Errorf("%s is written in flow style on line %d, and the derivation edits block mappings alone", strings.Join(path[:depth+1], "."), found.Start+1)
			}
			lo, hi = found.Start+1, found.End
		}
	}
	return found, len(path), nil
}

// configMapRolloutYAMLValue is node's value as lines writes it: what follows its key's colon and
// every line of its node below that.
func configMapRolloutYAMLValue(lines []string, node configMapRolloutYAMLNode) string {
	return strings.Join(append([]string{node.Inline}, lines[node.Start+1:node.End]...), "\n")
}

// configMapRolloutYAMLMove is node's lines with its key's line moved to indent and every line
// below it by as much.
func configMapRolloutYAMLMove(lines []string, node configMapRolloutYAMLNode, indent int) []string {
	pad := strings.Repeat(" ", indent)
	moved := make([]string, 0, node.End-node.Start)
	for _, line := range lines[node.Start:node.End] {
		if strings.TrimSpace(line) == "" {
			moved = append(moved, "")
			continue
		}
		moved = append(moved, pad+line[min(node.Indent, configMapRolloutYAMLIndent(line)):])
	}
	return moved
}

// configMapRolloutSubstitute is the producer's legion.yaml with each environment setting
// (configMapRolloutEnvironmentKeys) as the fixture's legion.yaml writes it: replaced where both set
// it, removed where the fixture sets none, and added under its parent where the producer sets none,
// each key's node moved to the producer's indentation. It answers the substitutions, in the keys'
// order, and the producer's top-level keys it kept, in file order. A key whose path the producer
// writes in a form the derivation does not edit is an error, never a key left as it was.
func configMapRolloutSubstitute(producer, fixture string) (string, []configMapRolloutSubstitution, []string, error) {
	lines, own := strings.Split(producer, "\n"), strings.Split(fixture, "\n")
	var substitutions []configMapRolloutSubstitution
	for _, key := range configMapRolloutEnvironmentKeys {
		path := strings.Split(key, ".")
		mine, ownDepth, err := configMapRolloutYAMLFind(own, path)
		if err != nil {
			return "", nil, nil, fmt.Errorf("the run's own legion.yaml: %w", err)
		}
		node, depth, err := configMapRolloutYAMLFind(lines, path)
		if err != nil {
			return "", nil, nil, err
		}
		owned, set := ownDepth == len(path), depth == len(path)
		substitution := configMapRolloutSubstitution{Key: key}
		if owned {
			substitution.Fixture = configMapRolloutYAMLValue(own, mine)
		}
		if set {
			substitution.ProducerSHA256 = configMapRolloutSHA256([]byte(configMapRolloutYAMLValue(lines, node)))
		}
		switch {
		case set && owned:
			substitution.Action = "replaced"
			lines = slices.Concat(lines[:node.Start], configMapRolloutYAMLMove(own, mine, node.Indent), lines[node.End:])
		case set:
			substitution.Action = "removed"
			lines = slices.Delete(lines, node.Start, node.End)
		case owned:
			if depth < len(path)-1 {
				return "", nil, nil, fmt.Errorf("it has no %s to add %s under", strings.Join(path[:len(path)-1], "."), key)
			}
			at, indent := len(lines), 0
			if depth == 0 {
				for at > 0 && strings.TrimSpace(lines[at-1]) == "" {
					at--
				}
			} else {
				at, indent = node.End, node.Indent+2
				for i := node.Start + 1; i < node.End; i++ {
					if configMapRolloutYAMLContent(lines[i]) {
						indent = configMapRolloutYAMLIndent(lines[i])
						break
					}
				}
			}
			substitution.Action = "added"
			lines = slices.Insert(lines, at, configMapRolloutYAMLMove(own, mine, indent)...)
		default:
			continue
		}
		substitutions = append(substitutions, substitution)
	}
	top, err := configMapRolloutYAMLChildren(lines, 0, len(lines))
	if err != nil {
		return "", nil, nil, err
	}
	kept := []string{}
	for _, node := range top {
		if !slices.Contains(configMapRolloutEnvironmentKeys, node.Key) {
			kept = append(kept, node.Key)
		}
	}
	return strings.Join(lines, "\n"), substitutions, kept, nil
}

// The ConfigMap rollout proof's files pass the daemon's loader as a `controller: daemon` deployment
// with the run's environment, for each project a run deploys and each stage, each stage's
// configured digest is the canonical digest of what its pods consume and its project's bundle
// passes configdigest.ReadBundle, the stage's mounts cover every route and every family the proof
// reads, each stage differs from before in its ConfigMap values and its digest alone, after
// changes every family's values and hold the provider file's alone, each stage's operator route
// serves the model its overlay selects, every invalid bundle the bundle-refusals check builds is
// refused with its cause's sentinel, which configMapRolloutSentinels names, both canonical vectors
// are reproduced, the published mode's stale-digest control differs from the after stage in its
// config_digest line alone and loads at the before digest, the published mode's derivation of a
// producer's bundle (the proof's own, written for other addresses and another image) substitutes
// exactly the environment settings, keeps the binding and loads as the run's fixture, the runtime
// the file configures builds through sandboxOptions and sandbox.New against an API server standing
// in for the kind cluster, its launches pass the spawn-spec checks, and a receipt each setup hook
// prints reads back. Every step is the one the driver's stage, control and bundle-refusals acts
// take before anything reaches the cluster.
func TestTheConfigMapRolloutKindProofBuildsItsRuntimeFromItsConfiguration(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	server := httptest.NewServer(newIssueSandboxAPI())
	t.Cleanup(func() { cancel(); server.Close() })
	work := t.TempDir()
	kubeconfig := writeKubeconfig(t, server.URL, "")
	runOf := func(project string) configMapRolloutRun {
		return configMapRolloutRun{
			Work: work, Host: "192.0.2.10", Image: "ghcr.io/cybermonklabs/legion-worker@sha256:" + strings.Repeat("a", 64),
			Kubeconfig: kubeconfig, KubeContext: "test", KindNode: "legion-cmroll-1-control-plane",
			Commit: strings.Repeat("c", 40), Project: project,
			StoreDSN: "postgres://postgres@192.0.2.10:5432/" + strings.ToLower(project) + "?sslmode=disable",
		}
	}
	var cfg config.Config
	digests := map[string]bool{}
	for _, project := range configMapRolloutProjects {
		run := runOf(project)
		if err := writeConfigMapRolloutDaemonEnv(run); err != nil {
			t.Fatal(err)
		}
		for _, name := range configMapRolloutTokens {
			if err := os.WriteFile(filepath.Join(run.secretsDir(), name), []byte("placeholder-"+name+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		env, err := configMapRolloutEnvLookup(run.daemonEnv())
		if err != nil {
			t.Fatal(err)
		}
		if got := env("LEGION_POSTGRES_DSN"); got != run.StoreDSN {
			t.Fatalf("%s's daemon environment names the store %q, want %q", project, got, run.StoreDSN)
		}
		written := map[string]configMapRolloutStageFiles{}
		for _, stage := range configMapRolloutStages {
			files, err := writeConfigMapRolloutStage(run, stage)
			if err != nil {
				t.Fatalf("write %s's stage %s: %v", project, stage, err)
			}
			written[stage] = files
		}
		if err := writeConfigMapRolloutBundle(run, configMapRolloutStages); err != nil {
			t.Fatal(err)
		}
		beforeFile, err := os.ReadFile(written["before"].LegionYAML)
		if err != nil {
			t.Fatal(err)
		}
		for _, stage := range configMapRolloutStages {
			files := written[stage]
			loaded, err := config.Load(files.LegionYAML, env)
			if err != nil {
				t.Fatalf("load %s's stage %s's %s: %v", project, stage, files.LegionYAML, err)
			}
			if loaded.Project != project || loaded.DispatchURL != run.url(run.dispatchPort()) {
				t.Fatalf("%s's stage %s is project %s on Dispatch %s, want %s on %s", project, stage, loaded.Project, loaded.DispatchURL,
					project, run.url(run.dispatchPort()))
			}
			if loaded.ControllerLaunch != config.ControllerLaunchDaemon {
				t.Fatalf("%s's stage %s launches the controller as %q, want %q", project, stage, loaded.ControllerLaunch, config.ControllerLaunchDaemon)
			}
			k := loaded.Runtime.Kubernetes
			if k == nil || k.Pod.ConfigDigest == "" {
				t.Fatalf("%s's stage %s sets no runtime.kubernetes.pod.config_digest", project, stage)
			}
			objects, err := readConfigMapRolloutObjects(files.ConfigMaps)
			if err != nil {
				t.Fatal(err)
			}
			records, err := configdigest.Records(k.Namespace, k.Pod.Volumes, k.Pod.VolumeMounts, objects)
			if err != nil {
				t.Fatalf("%s's stage %s's records: %v", project, stage, err)
			}
			digest, err := configdigest.Digest(records)
			if err != nil {
				t.Fatal(err)
			}
			if digest != k.Pod.ConfigDigest || digest != files.Digest {
				t.Fatalf("%s's stage %s sets config_digest %s; its records digest to %s, and its write digested %s", project, stage, k.Pod.ConfigDigest, digest, files.Digest)
			}
			if digests[digest] {
				t.Fatalf("%s's stage %s has the digest %s of another stage", project, stage, digest)
			}
			digests[digest] = true
			if err := configMapRolloutCovers(loaded, objects, records); err != nil {
				t.Fatalf("%s's stage %s does not cover what the proof reads:\n%v", project, stage, err)
			}
			file, err := os.ReadFile(files.LegionYAML)
			if err != nil {
				t.Fatal(err)
			}
			if err := configMapRolloutSameShape(beforeFile, file, written["before"].Objects, objects); err != nil {
				t.Fatalf("%s's stage %s differs from before in more than its ConfigMap values and its config_digest line:\n%v", project, stage, err)
			}
			if rule, ok := configMapRolloutChanges[stage]; ok {
				if err := configMapRolloutChangesFrom(run, stage, written[rule.over].Objects, objects); err != nil {
					t.Fatal(err)
				}
			}
			route := objects[slices.IndexFunc(objects, func(o corev1.ConfigMap) bool { return o.Name == run.mapName(configMapRolloutRoutePart) })]
			if !strings.Contains(route.Data[configMapRolloutModelsKey], "- id: "+run.model(stage)+"\n") ||
				!strings.Contains(route.Data["overlay.yml"], "default: "+configMapRolloutModelProvider+"/"+run.model(stage)+"\n") {
				t.Fatalf("%s's stage %s's operator route does not serve and select the model %s:\n%s\n%s", project, stage, run.model(stage),
					route.Data[configMapRolloutModelsKey], route.Data["overlay.yml"])
			}
			if project == configMapRolloutProject && stage == "before" {
				cfg = loaded
			}
		}
		bundle, err := configdigest.ReadBundle(run.manifest())
		if err != nil {
			t.Fatalf("%s's own bundle: %v", project, err)
		}
		if bundle.Before.Digest != written["before"].Digest || len(bundle.After) != len(configMapRolloutStages)-1 {
			t.Fatalf("%s's bundle's before payload digests to %s with %d after cases, want %s with %d",
				project, bundle.Before.Digest, len(bundle.After), written["before"].Digest, len(configMapRolloutStages)-1)
		}
		for i, after := range bundle.Manifest.After {
			if bundle.After[i].Digest != written[after.Family].Digest {
				t.Fatalf("%s's bundle reads its after case %s at %s, and the stage's write digested %s", project, after.Family, bundle.After[i].Digest, written[after.Family].Digest)
			}
		}
		refusals, err := configMapRolloutRefusals(run, filepath.Join(work, "refusals", run.key()))
		if err != nil {
			t.Fatal(err)
		}
		if len(refusals) != 9 {
			t.Fatalf("%s's invalid bundles are %d, want the eight cases and Digest's duplicate record: %+v", project, len(refusals), refusals)
		}
		for _, refusal := range refusals {
			if !refusal.Refused {
				t.Fatalf("%s's invalid bundle %s (%s) was answered %q, not %s", project, refusal.Case, refusal.Cause, refusal.Error, refusal.Want)
			}
			if refusal.Manifest == "" {
				continue
			}
			if _, err := configdigest.ReadBundle(refusal.Manifest); !slices.Contains(configMapRolloutSentinels(err), refusal.Want) {
				t.Fatalf("%s's invalid bundle %s is refused naming the sentinels %v, which leave out %s", project, refusal.Case, configMapRolloutSentinels(err), refusal.Want)
			}
		}
	}
	for _, vector := range configMapRolloutVectors() {
		if vector.Error != "" || vector.Digest != vector.Want {
			t.Fatalf("configdigest.Digest over the %d-record canonical vector is %s (%s), want %s", vector.Records, vector.Digest, vector.Error, vector.Want)
		}
	}

	// The published mode's stale-digest control over the proof's own bundle: the after stage's
	// legion.yaml with its config_digest line alone set to the before stage's digest, which loads.
	published := runOf(configMapRolloutProject)
	publishedEnv, err := configMapRolloutEnvLookup(published.daemonEnv())
	if err != nil {
		t.Fatal(err)
	}
	control, err := writeConfigMapRolloutControl(published, "after")
	if err != nil {
		t.Fatalf("the stale-digest control of the after stage: %v", err)
	}
	afterFile, err := os.ReadFile(published.legionYAML("after"))
	if err != nil {
		t.Fatal(err)
	}
	controlFile, err := os.ReadFile(control.LegionYAML)
	if err != nil {
		t.Fatal(err)
	}
	afterObjects, err := readConfigMapRolloutObjects(control.ConfigMaps)
	if err != nil {
		t.Fatal(err)
	}
	if err := configMapRolloutSameShape(afterFile, controlFile, afterObjects, afterObjects); err != nil {
		t.Fatalf("the stale-digest control differs from the after stage beyond its config_digest line:\n%v", err)
	}
	afterLines, controlLines := strings.Split(string(afterFile), "\n"), strings.Split(string(controlFile), "\n")
	for i := range afterLines {
		if afterLines[i] != controlLines[i] && i+1 != control.Line {
			t.Fatalf("the stale-digest control differs from the after stage at line %d, and its write names line %d", i+1, control.Line)
		}
	}
	loadedControl, err := config.Load(control.LegionYAML, publishedEnv)
	if err != nil {
		t.Fatalf("load the stale-digest control: %v", err)
	}
	if got := loadedControl.Runtime.Kubernetes.Pod.ConfigDigest; got != control.BeforeDigest || got == control.AfterDigest {
		t.Fatalf("the stale-digest control configures config_digest %s, want the before stage's %s, not the after stage's %s", got, control.BeforeDigest, control.AfterDigest)
	}

	// The published mode's derivation, over the proof's own bundle written for other addresses and
	// another image, as a producer's bundle names its own deployment, with a top-level port, which
	// the fixture removes, and no setup hook, which the fixture adds; neither is part of the binding,
	// so the producer's bundle stays valid.
	producer := runOf(configMapRolloutProject)
	producer.Work, producer.Host, producer.Image = t.TempDir(), "192.0.2.20", "ghcr.io/cybermonklabs/legion-worker@sha256:"+strings.Repeat("b", 64)
	for _, stage := range configMapRolloutStages {
		if _, err := writeConfigMapRolloutStage(producer, stage); err != nil {
			t.Fatalf("write the producer's stage %s: %v", stage, err)
		}
		raw, err := os.ReadFile(producer.legionYAML(stage))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(raw), "\n")
		node, depth, err := configMapRolloutYAMLFind(lines, []string{"runtime", "kubernetes", "setup"})
		if err != nil || depth != 3 {
			t.Fatalf("the producer's stage %s holds no runtime.kubernetes.setup to leave out (%d keys found): %v", stage, depth, err)
		}
		edited := "port: 18080\n" + strings.Join(slices.Delete(lines, node.Start, node.End), "\n")
		if err := os.WriteFile(producer.legionYAML(stage), []byte(edited), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeConfigMapRolloutBundle(producer, configMapRolloutStages); err != nil {
		t.Fatal(err)
	}
	genuine, err := configdigest.ReadBundle(producer.manifest())
	if err != nil {
		t.Fatalf("the producer's bundle: %v", err)
	}
	fixture := runOf(configMapRolloutProject)
	fixture.Work = t.TempDir()
	if err := writeConfigMapRolloutDaemonEnv(fixture); err != nil {
		t.Fatal(err)
	}
	for _, name := range configMapRolloutTokens {
		if err := os.WriteFile(filepath.Join(fixture.secretsDir(), name), []byte("placeholder-"+name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fixtureEnv, err := configMapRolloutEnvLookup(fixture.daemonEnv())
	if err != nil {
		t.Fatal(err)
	}
	derivation, err := deriveConfigMapRolloutBundle(fixture, producer.manifest())
	if err != nil {
		t.Fatalf("derive the fixture from the producer's bundle: %v", err)
	}
	actions := map[string]string{}
	for _, substitution := range derivation.Substitutions {
		actions[substitution.Key] = substitution.Action
		if (substitution.Action == "added") != (substitution.ProducerSHA256 == "") || (substitution.Action == "removed") != (substitution.Fixture == "") {
			t.Fatalf("the substitution record of %s, %s, names the producer's value's sha256 %q and the fixture's value %q", substitution.Key, substitution.Action, substitution.ProducerSHA256, substitution.Fixture)
		}
	}
	want := map[string]string{"port": "removed", "runtime.kubernetes.setup": "added"}
	for _, key := range []string{"state_dir", "bind", "advertise_host", "daemon_url", "operator_token_file", "dispatch_url", "dispatch_token_file",
		"envoy_url", "envoy_token_file", "nats_urls", "github_apps", "runtime.kubernetes.image", "runtime.kubernetes.storage_class",
		"runtime.kubernetes.kubeconfig", "runtime.kubernetes.context", "runtime.kubernetes.resources", "runtime.kubernetes.session_store",
		"runtime.kubernetes.session_dsn_secret", "runtime.kubernetes.repository_cache"} {
		want[key] = "replaced"
	}
	if !maps.Equal(actions, want) {
		t.Fatalf("the derivation substituted %v, want %v", actions, want)
	}
	for _, key := range []string{"project", "controller", "projects", "role_config_files", "pod_update_grace_minutes", "runtime"} {
		if !slices.Contains(derivation.Kept, key) {
			t.Fatalf("the derivation kept the producer's keys %v, which leave out %s", derivation.Kept, key)
		}
	}
	if len(derivation.Payloads) != len(configMapRolloutStages) {
		t.Fatalf("the derivation holds %d payloads, want %d", len(derivation.Payloads), len(configMapRolloutStages))
	}
	setup := configMapRolloutHashSetup(genuine)
	for i, stage := range configMapRolloutStages {
		held := derivation.Payloads[i]
		if held.Case != stage || !held.BindingIdentical || held.ProducerYAML == held.FixtureYAML {
			t.Fatalf("the derivation's payload %d is %+v, want the stage %s with its binding identical and its legion.yaml substituted", i, held, stage)
		}
		loaded, err := config.Load(fixture.legionYAML(stage), fixtureEnv)
		if err != nil {
			t.Fatalf("load the fixture of the producer's stage %s: %v", stage, err)
		}
		if err := configMapRolloutFixtureHolds(fixture, loaded, setup); err != nil {
			t.Fatalf("the fixture of the producer's stage %s:\n%v", stage, err)
		}
	}
	if _, err := writeConfigMapRolloutControl(fixture, "hold"); err != nil {
		t.Fatalf("the stale-digest control of the fixture's hold case: %v", err)
	}
	if err := configMapRolloutFamilyRefused("Hold"); err == nil {
		t.Fatal("the family Hold was taken as a stage name")
	}
	run := runOf(configMapRolloutProject)

	rc, err := kubeClient(*cfg.Runtime.Kubernetes)
	if err != nil {
		t.Fatal(err)
	}
	refuse := func(string) (claim.Token, uint64, bool, bool, error) { return "", 0, false, false, nil }
	listener, err := stream.Listen(ctx, "tcp://127.0.0.1:0", refuse, stream.Options{RPCTimeout: cfg.WorkerRPCTimeout, Log: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := burstableLiveRuntime(ctx, cfg, rc, listener, serveLiveLeakCheck(t), quietLogger(), burstableLiveRepository); err != nil {
		t.Fatalf("the proof's runtime: %v", err)
	}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	implementer, err := claim.NewToken(project, run.issue(), claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	prompt := filepath.Join(run.Work, "role.md")
	spec := liveRootSpec(project, run.issue(), implementer, "boot-token", prompt, burstableLiveRepository, "master")
	spec.Role = claim.RoleImplementer
	for _, launch := range []runtime.SpawnSpec{spec, controllerSweepKindSpec(project, "boot-token", prompt)} {
		if err := runtime.ValidateSpawnSpec(launch, nil); err != nil {
			t.Fatalf("the proof's %s launch: %v", launch.Role, err)
		}
	}

	objects, err := configMapRolloutConfigMaps(run, "before")
	if err != nil {
		t.Fatal(err)
	}
	value := []byte(objects[0].Data[configMapRolloutModelsKey])
	sum := sha256.Sum256(value)
	log := fmt.Sprintf("implementer: %s 0f3c %s 1 %s %s %s\nimplementer: %s 0f3c %s 1 %s\n",
		configMapRolloutReceiptMark, claim.RoleImplementer, configMapRolloutModelsPath, hex.EncodeToString(sum[:]),
		base64.StdEncoding.EncodeToString(value), configMapRolloutConfigMark, claim.RoleImplementer,
		base64.StdEncoding.EncodeToString([]byte(configMapRolloutOperatorOverlay+":"+configMapRolloutRoleOverlay)))
	receipts, err := parseConfigMapRolloutReceipts([]byte(log))
	if err != nil {
		t.Fatal(err)
	}
	if len(receipts) != 2 || !bytes.Equal(receipts[0].Bytes, value) || receipts[0].PodUID != "0f3c" ||
		!slices.Equal(receipts[1].Files, []string{configMapRolloutOperatorOverlay, configMapRolloutRoleOverlay}) {
		t.Fatalf("the receipts read back as %+v", receipts)
	}
	// The hash-only reader a run on a producer's bundle names prints "-" where the bytes would be.
	hashed, err := parseConfigMapRolloutReceipts([]byte(fmt.Sprintf("controller: %s 0f3c %s 2 %s %s -\n",
		configMapRolloutReceiptMark, claim.RoleController, configMapRolloutModelsPath, hex.EncodeToString(sum[:]))))
	if err != nil {
		t.Fatal(err)
	}
	if len(hashed) != 1 || len(hashed[0].Bytes) != 0 || hashed[0].SHA256 != hex.EncodeToString(sum[:]) || hashed[0].Generation != "2" {
		t.Fatalf("the hash-only receipt reads back as %+v", hashed)
	}
}
