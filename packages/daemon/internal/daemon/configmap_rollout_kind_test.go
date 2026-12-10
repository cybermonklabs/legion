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
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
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
// environment the daemon's container starts with. They are untagged so `go test` holds those files
// to the loader, to configdigest and to the proof's coverage rules on every run: a change that
// refuses a stage's file, moves its digest off its data or drops a consumed input fails this
// package's tests, not the live proof the next time a kind cluster runs it.

// configMapRolloutProject is the proof's project, and configMapRolloutIssue its one issue: a root
// handed to Legion, implementing, on burstableLiveRepository, a public repository every pod clones
// with no credential.
const (
	configMapRolloutProject   = "CMROLL"
	configMapRolloutIssue     = configMapRolloutProject + "-1"
	configMapRolloutNamespace = "legion"
)

// The ports of the services every pod and the daemon reach, each on the run's one services address
// (configMapRolloutRun.Host): the script puts every service of the run in one network namespace on
// the kind network, so every daemon container it starts on a stage's file finds each at the
// address the last one did, and no pod's recorded address moves under a restart. The worker stream
// is the daemon's port plus one, the default.
const (
	configMapRolloutAPIPort      = "13370"
	configMapRolloutListenerPort = "9020"
	configMapRolloutNATSPort     = "4222"
	configMapRolloutPostgresPort = "5432"
	configMapRolloutDispatchPort = "8090"
	configMapRolloutModelPort    = "8091"
	configMapRolloutProxyPort    = "3128"
)

// configMapRolloutModelProvider is the operator route's one provider, the scripted model the run
// serves, and configMapRolloutModelID its one model, which the route's overlay selects for every
// model role: the model a request Oh My Pi makes of the stand-in names (live_agent_proof_test.go's
// standinModel spells the same pair).
const (
	configMapRolloutModelProvider = "cmroll"
	configMapRolloutModelID       = configMapRolloutModelProvider + "-model"
)

// The ConfigMaps a stage applies, all in configMapRolloutNamespace. configMapRolloutNamespaceMap is
// the name a deployment's namespace ConfigMap has, whose `namespace` key a projected volume carries.
const (
	configMapRolloutRouteMap     = "cmroll-operator-route"
	configMapRolloutProjectMap   = "cmroll-project"
	configMapRolloutWholeMap     = "cmroll-whole"
	configMapRolloutNamespaceMap = "legion-kube-namespace"
	configMapRolloutClusterMap   = "cmroll-kubeconfigs"
)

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

// configMapRolloutStages are the stages the proof writes: one pod configuration, and the ConfigMap
// data each stage's ConfigMaps hold under it. before is the deployment the run boots on.
var configMapRolloutStages = []string{"before"}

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

// configMapRolloutPod is the stage's runtime.kubernetes.pod volumes and mounts, the same in every
// stage. Between them they read ConfigMap data by every route the canonical records cover: a file
// sub_path mount whose key is not its projected path (the operator route's models.yml), a directory
// mount with selected items (the project's overlays), a whole-map mount holding a binaryData key,
// a projected volume of two ConfigMap sources, one the namespace ConfigMap's `namespace` key, and
// the project rules volume, mounted by sub_path at the profile's RULES.md.
const configMapRolloutPod = `      volumes:
        - name: cmroll-operator-route
          config_map:
            name: ` + configMapRolloutRouteMap + `
            items: [{key: operator-models, path: models.yml}, {key: overlay.yml, path: overlay.yml}]
        - name: cmroll-project
          config_map:
            name: ` + configMapRolloutProjectMap + `
            items:
              - {key: project-overlay.yml, path: project.yml}
              - {key: role-overlay-implementer.yml, path: roles/implementer.yml}
              - {key: role-overlay-controller.yml, path: roles/controller.yml}
              - {key: memory-overlay.yml, path: memory.yml}
              - {key: experiment.arm-a.yml, path: experiments/arm-a.yml}
        - name: cmroll-rules
          config_map:
            name: ` + configMapRolloutProjectMap + `
            items: [{key: rules.md, path: rules.md}]
        - name: cmroll-whole
          config_map: {name: ` + configMapRolloutWholeMap + `}
        - name: cmroll-cluster
          projected:
            sources:
              - config_map: {name: ` + configMapRolloutNamespaceMap + `, items: [{key: namespace, path: namespace}]}
              - config_map: {name: ` + configMapRolloutClusterMap + `, items: [{key: central, path: kubeconfigs/central}]}
      volume_mounts:
        - {volume: cmroll-operator-route, mount_path: ` + configMapRolloutModelsPath + `, sub_path: models.yml}
        - {volume: cmroll-operator-route, mount_path: ` + configMapRolloutOperatorOverlay + `, sub_path: overlay.yml}
        - {volume: cmroll-project, mount_path: ` + configMapRolloutProjectDir + `}
        - {volume: cmroll-rules, mount_path: ` + configMapRolloutRulesPath + `, sub_path: rules.md}
        - {volume: cmroll-whole, mount_path: ` + configMapRolloutWholeDir + `}
        - {volume: cmroll-cluster, mount_path: ` + configMapRolloutClusterDir + `}
`

// configMapRolloutRun is what one run's files are written from: its work directory, the services
// address, the worker image, the cluster as the internal kubeconfig's context names it with its
// node's name, the checkout's commit, which the bundle names as its producer, and the daemon
// store's URL, which reaches the daemon through its environment and never its file.
type configMapRolloutRun struct {
	Work, Host, Image, Kubeconfig, KubeContext, KindNode, Commit, StoreDSN string
}

func (run configMapRolloutRun) stagesDir() string  { return filepath.Join(run.Work, "stages") }
func (run configMapRolloutRun) secretsDir() string { return filepath.Join(run.Work, "secrets") }

// manifest is the run's own bundle's manifest: the stages directory holds the manifest and each
// stage's payload, so its paths are the stages' own relative ones.
func (run configMapRolloutRun) manifest() string {
	return filepath.Join(run.stagesDir(), "manifest.json")
}

func (run configMapRolloutRun) legionYAML(stage string) string {
	return filepath.Join(run.stagesDir(), stage, "legion.yaml")
}

// daemonEnv is the environment file every daemon container of the run starts with, in the secrets
// directory, which the evidence never copies: it holds the store's URL.
func (run configMapRolloutRun) daemonEnv() string {
	return filepath.Join(run.secretsDir(), "daemon.env")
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

// configMapRolloutDaemonEnv is the environment of every daemon container of the run, as KEY=VALUE
// lines a `docker run --env-file` reads: the store's URL (LEGION_POSTGRES_DSN, which the file then
// leaves out), and GitHub's REST root reached through the stand-in's CONNECT proxy under the
// stand-in's certificate alone, as delivery_rank_base_live_test.go's startBase reaches its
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

// configMapRolloutConfigMaps is the stage's ConfigMaps, every one of them nonsecret: the operator
// route (models.yml on the run's scripted model, and the overlay that selects its model for every
// model role), the project's overlays, role overlays, memory and experiment overlays and its
// subagent rules, a whole map of a text and a binary key, the namespace ConfigMap, and a kubeconfig
// ConfigMap. Each value opens with the stage's mark, so another stage's bytes, and so its digest,
// differ from this one's while every name, key and mount stays.
func configMapRolloutConfigMaps(stage, host string) ([]corev1.ConfigMap, error) {
	if !slices.Contains(configMapRolloutStages, stage) {
		return nil, fmt.Errorf("the proof writes no stage %q: its stages are %v", stage, configMapRolloutStages)
	}
	mark := func(what string) string { return "# configmap-rollout-kind " + stage + ": " + what + "\n" }
	model := configMapRolloutModelProvider + "/" + configMapRolloutModelID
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
		object(configMapRolloutRouteMap, map[string]string{
			"operator-models": mark("the operator route's provider file") + "providers:\n" +
				"  " + configMapRolloutModelProvider + ":\n" +
				"    baseUrl: http://" + host + ":" + configMapRolloutModelPort + "\n" +
				"    api: anthropic-messages\n" +
				"    apiKey: a-literal-key-the-stand-in-never-checks\n" +
				"    models:\n" +
				"      - id: " + configMapRolloutModelID + "\n" +
				"        name: ConfigMap rollout stand-in\n" +
				"        input: [text]\n" +
				"        contextWindow: 200000\n" +
				"        maxTokens: 8192\n",
			"overlay.yml": mark("the operator route's settings overlay") +
				"enabledModels:\n  - " + model + "\n" +
				"disabledProviders: [amazon-bedrock, bedrock-mantle, google, ollama, llama.cpp, lm-studio, openai]\n" +
				"modelRoles:\n" + roles.String() +
				"retry:\n  modelFallback: true\n" +
				"extensionHandlers:\n  toolCallTimeoutMs: 120000\n",
		}, nil),
		object(configMapRolloutProjectMap, map[string]string{
			"project-overlay.yml":          mark("the project's overlay") + "compaction:\n  keepRecentTokens: 20000\n",
			"role-overlay-implementer.yml": mark("the implementer's role overlay") + "retry:\n  enabled: true\n",
			"role-overlay-controller.yml":  mark("the controller's role overlay") + "retry:\n  enabled: true\n",
			"memory-overlay.yml":           mark("the memory group's overlay") + "task:\n  softRequestBudget: 100\n",
			"experiment.arm-a.yml":         mark("the rollout experiment's arm-a overlay") + "task:\n  softRequestBudget: 101\n",
			"rules.md":                     mark("the project's subagent rules") + "\nRun one build at a time.\n",
		}, nil),
		object(configMapRolloutWholeMap,
			map[string]string{"notes.txt": mark("a whole-map mount's text key")},
			map[string][]byte{"blob.bin": append([]byte{0x00, 0x01, 0x02, 0xff}, stage...)}),
		object(configMapRolloutNamespaceMap, map[string]string{"namespace": configMapRolloutNamespace}, nil),
		object(configMapRolloutClusterMap, map[string]string{
			"central": mark("a kubeconfig ConfigMap") + "apiVersion: v1\nkind: Config\nclusters: []\ncontexts: []\nusers: []\n",
		}, nil),
	}, nil
}

// configMapRolloutLegionYAML is a stage's legion.yaml: a `controller: daemon` deployment on the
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
		configMapRolloutProject, filepath.Join(run.Work, "state"), run.Host, run.url(configMapRolloutAPIPort),
		run.url(configMapRolloutListenerPort), secret("envoy-token"), secret("operator-token"),
		run.url(configMapRolloutDispatchPort), secret("dispatch-token"), configMapRolloutNATSPort,
		configMapRolloutRoleOverlay, configMapRolloutControlOverlay, configMapRolloutMemoryOverlay, configMapRolloutArmOverlay,
		implement, review, configMapRolloutNamespace, run.Image, run.Kubeconfig, run.KubeContext,
		setupLine, configMapRolloutOperatorOverlay, configMapRolloutProjectOverlay, digestLine, configMapRolloutPod), nil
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

// writeConfigMapRolloutStage writes stage's payload under the run's stages directory. It writes the
// legion.yaml first with neither setup nor digest, reads its kubernetes block back with the
// daemon's own reader (config.ReadKubernetesFile), resolves the records its pods consume against
// the stage's ConfigMaps (configdigest.Records) and digests them (configdigest.Digest), then
// writes the file again with the setup hook reading every one of those destinations and the
// digest, and the ConfigMaps and the input references beside it as the bundle's payload files.
// The records come from what the daemon loads, never from this file's own idea of its mounts.
func writeConfigMapRolloutStage(run configMapRolloutRun, stage string) (configMapRolloutStageFiles, error) {
	objects, err := configMapRolloutConfigMaps(stage, run.Host)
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

// writeConfigMapRolloutBundle writes the run's own bundle's manifest over the stages written:
// before, and each other stage as an after case of the family it is named for.
func writeConfigMapRolloutBundle(run configMapRolloutRun, stages []string) error {
	payload := func(stage string) configdigest.Files {
		return configdigest.Files{
			LegionYAML: path.Join(stage, "legion.yaml"), ConfigMaps: path.Join(stage, "configmaps.json"), Inputs: path.Join(stage, "inputs.json"),
		}
	}
	manifest := configdigest.Manifest{
		SchemaVersion: 1, Project: configMapRolloutProject, ProducerCommit: run.Commit,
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

// writeConfigMapRolloutDaemonEnv writes the run's daemon environment (configMapRolloutDaemonEnv),
// readable by the run's user alone.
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

// The ConfigMap rollout proof's files pass the daemon's loader as a `controller: daemon` deployment
// with the run's environment, each stage's configured digest is the canonical digest of what its
// pods consume and its bundle passes configdigest.ReadBundle, the stage's mounts cover every route
// and every family the proof reads, each stage differs from before in its ConfigMap values and its
// digest alone, the runtime the file configures builds through sandboxOptions and sandbox.New
// against an API server standing in for the kind cluster, its launches pass the spawn-spec checks,
// and a receipt the setup hook prints reads back. Every step is the one the driver's stage act
// takes before anything reaches the cluster.
func TestTheConfigMapRolloutKindProofBuildsItsRuntimeFromItsConfiguration(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	server := httptest.NewServer(newIssueSandboxAPI())
	t.Cleanup(func() { cancel(); server.Close() })
	run := configMapRolloutRun{
		Work: t.TempDir(), Host: "192.0.2.10", Image: "ghcr.io/cybermonklabs/legion-worker@sha256:" + strings.Repeat("a", 64),
		Kubeconfig: writeKubeconfig(t, server.URL, ""), KubeContext: "test", KindNode: "legion-cmroll-1-control-plane",
		Commit: strings.Repeat("c", 40), StoreDSN: "postgres://postgres@192.0.2.10:5432/legion?sslmode=disable",
	}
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
		t.Fatalf("the daemon's environment names the store %q, want %q", got, run.StoreDSN)
	}
	written := map[string]configMapRolloutStageFiles{}
	for _, stage := range configMapRolloutStages {
		files, err := writeConfigMapRolloutStage(run, stage)
		if err != nil {
			t.Fatalf("write stage %s: %v", stage, err)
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
	var cfg config.Config
	for _, stage := range configMapRolloutStages {
		files := written[stage]
		loaded, err := config.Load(files.LegionYAML, env)
		if err != nil {
			t.Fatalf("load stage %s's %s: %v", stage, files.LegionYAML, err)
		}
		if loaded.ControllerLaunch != config.ControllerLaunchDaemon {
			t.Fatalf("stage %s's file launches the controller as %q, want %q", stage, loaded.ControllerLaunch, config.ControllerLaunchDaemon)
		}
		k := loaded.Runtime.Kubernetes
		if k == nil || k.Pod.ConfigDigest == "" {
			t.Fatalf("stage %s's file sets no runtime.kubernetes.pod.config_digest", stage)
		}
		objects, err := readConfigMapRolloutObjects(files.ConfigMaps)
		if err != nil {
			t.Fatal(err)
		}
		records, err := configdigest.Records(k.Namespace, k.Pod.Volumes, k.Pod.VolumeMounts, objects)
		if err != nil {
			t.Fatalf("stage %s's records: %v", stage, err)
		}
		digest, err := configdigest.Digest(records)
		if err != nil {
			t.Fatal(err)
		}
		if digest != k.Pod.ConfigDigest || digest != files.Digest {
			t.Fatalf("stage %s's file sets config_digest %s; its records digest to %s, and its write digested %s", stage, k.Pod.ConfigDigest, digest, files.Digest)
		}
		if err := configMapRolloutCovers(loaded, objects, records); err != nil {
			t.Fatalf("stage %s does not cover what the proof reads:\n%v", stage, err)
		}
		file, err := os.ReadFile(files.LegionYAML)
		if err != nil {
			t.Fatal(err)
		}
		if err := configMapRolloutSameShape(beforeFile, file, written["before"].Objects, objects); err != nil {
			t.Fatalf("stage %s differs from before in more than its ConfigMap values and its config_digest line:\n%v", stage, err)
		}
		if stage == "before" {
			cfg = loaded
		}
	}
	bundle, err := configdigest.ReadBundle(run.manifest())
	if err != nil {
		t.Fatalf("the run's own bundle: %v", err)
	}
	if bundle.Before.Digest != written["before"].Digest || len(bundle.After) != len(configMapRolloutStages)-1 {
		t.Fatalf("the bundle's before payload digests to %s with %d after cases, want %s with %d",
			bundle.Before.Digest, len(bundle.After), written["before"].Digest, len(configMapRolloutStages)-1)
	}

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
	implementer, err := claim.NewToken(project, configMapRolloutIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	prompt := filepath.Join(run.Work, "role.md")
	spec := liveRootSpec(project, configMapRolloutIssue, implementer, "boot-token", prompt, burstableLiveRepository, "master")
	spec.Role = claim.RoleImplementer
	for _, launch := range []runtime.SpawnSpec{spec, controllerSweepKindSpec(project, "boot-token", prompt)} {
		if err := runtime.ValidateSpawnSpec(launch, nil); err != nil {
			t.Fatalf("the proof's %s launch: %v", launch.Role, err)
		}
	}

	value := written["before"].Records[0].Value
	sum := sha256.Sum256(value)
	log := fmt.Sprintf("implementer: %s 0f3c %s 1 %s %s %s\nimplementer: %s 0f3c %s 1 %s\n",
		configMapRolloutReceiptMark, claim.RoleImplementer, written["before"].Records[0].Destination, hex.EncodeToString(sum[:]),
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
}
