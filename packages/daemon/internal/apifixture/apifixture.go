package apifixture

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func Path(name string) string {
	return filepath.Join("..", "..", "..", "contracts", "fixtures", "daemon-api", name)
}

const StateFixturesRewrite = "go test ./internal/daemon/ -run '^TestTheStateFixturesAreTheDaemonsCompositionOfTheirSeeds$' -update, " +
	"then go test ./internal/api/ -run Golden -update"

func WithoutContractMarks(t testing.TB, body []byte, names ...string) (json.RawMessage, map[string]int) {
	t.Helper()
	var state jsonObject
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state: %v", err)
	}
	taken := map[string]int{}
	at := slices.IndexFunc(state, func(member jsonMember) bool { return member.key == "contract" })
	if at < 0 {
		return body, taken
	}
	var marks jsonObject
	if err := json.Unmarshal(state[at].value, &marks); err != nil {
		t.Fatalf("decode the state's contract mark: %v", err)
	}
	marks = slices.DeleteFunc(marks, func(member jsonMember) bool {
		if !slices.Contains(names, member.key) {
			return false
		}
		var number int
		if err := json.Unmarshal(member.value, &number); err != nil {
			t.Fatalf("decode the state's %s mark %s: %v", member.key, member.value, err)
		}
		taken[member.key] = number
		return true
	})
	if len(marks) == 0 {
		state = slices.Delete(state, at, at+1)
	} else {
		encoded, err := json.Marshal(marks)
		if err != nil {
			t.Fatalf("encode the state's contract mark: %v", err)
		}
		state[at].value = encoded
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("encode the state: %v", err)
	}
	return encoded, taken
}

type jsonMember struct {
	key   string
	value json.RawMessage
}

type jsonObject []jsonMember

func (o *jsonObject) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return fmt.Errorf("a JSON object begins with {, not %v (%v)", open, err)
	}
	members := jsonObject{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		key, isKey := token.(string)
		if !isKey {
			return fmt.Errorf("a JSON object's key is a string, not %v", token)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		members = append(members, jsonMember{key: key, value: value})
	}
	*o = members
	return nil
}

func (o jsonObject) MarshalJSON() ([]byte, error) {
	var encoded bytes.Buffer
	encoded.WriteByte('{')
	for i, member := range o {
		if i > 0 {
			encoded.WriteByte(',')
		}
		key, err := json.Marshal(member.key)
		if err != nil {
			return nil, err
		}
		encoded.Write(key)
		encoded.WriteByte(':')
		encoded.Write(member.value)
	}
	encoded.WriteByte('}')
	return encoded.Bytes(), nil
}

func LoadSettings(t testing.TB, body string) config.Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legion.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write legion.yaml: %v", err)
	}
	cfg, err := config.Load(path, func(string) string { return "" })
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	return cfg
}

const SettingsFile = `project: LEGION
port: 13370
bind: 0.0.0.0
advertise_host: legion-daemon.internal.example
postgres_dsn: postgres://legion:fixture-dsn-password@postgres.internal.example:5432/legion
state_dir: /var/lib/legion
admission_cap: 7
admission_p0_bound: 4
daemon_url: http://legion-daemon.internal.example:13370
worker_stream_port: 13371
provider_keys: {ANTHROPIC_API_KEY: ANTHROPIC_API_KEY_FIXTURE, GEMINI_API_KEY: GEMINI_API_KEY_FIXTURE}
instructions: /etc/legion/deployment-instructions.md
plan_guidance: /etc/legion/plan-guidance.md
private_name_rules_file: /etc/legion/private-names.toml
worker_boot_timeout_seconds: 180
worker_boot_registration_deadline_intervals: 2
worker_rpc_timeout_seconds: 8
worker_stop_timeout_seconds: 30
tree_stop_timeout_seconds: 90
slow_command_timeout_seconds: 600
probe_interval_seconds: 20
controller_wake_interval_seconds: 1800
launch_failure_limit: 4
prompt_failure_limit: 5
prompt_retire_limit: 3
worker_wakes_per_minute: 12
worker_wake_burst: 2
operator_token_file: /var/run/legion/OPERATOR_TOKEN
envoy_url: http://legion:fixture-envoy-password@envoy-listener.internal.example:9020
nats_urls: ["nats://fixture-nats-user@nats.internal.example:4222", nats://nats-2.internal.example:4222]
envoy_token_file: /var/run/legion/ENVOY_TOKEN
nats_nkey_seed_file: /var/run/legion/NATS_NKEY_SEED
nats_daemon_nkey_seed_file: /var/run/legion/NATS_DAEMON_NKEY_SEED
dispatch_url: https://dispatch.internal.example
dispatch_token_file: /var/run/legion/DISPATCH_TOKEN
projects:
  LEGION:
    slack_channels: [C0123ABCD, C0123ABCE]
    deploys:
      - {repo: sjawhar/legion, workflow: .github/workflows/release.yaml, step: Apply}
  WIDGETS:
    production_check: off
    default_steps: [implementer, reviewer]
gates:
  design: root-issues
github_apps:
  implement:
    app_id: "1001"
    private_key: |
      -----BEGIN PRIVATE KEY-----
      fixture
      -----END PRIVATE KEY-----
    installations: {sjawhar: "2001", acme: "2002"}
  review:
    app_id: "1002"
    private_key: |
      -----BEGIN PRIVATE KEY-----
      fixture
      -----END PRIVATE KEY-----
    installations: {sjawhar: "2003"}
linger_hours: 1.5
production_check_hours: 240
worker_silence_minutes: 45
worker_background_hours: 6
pod_update_max_open_rounds: 6
pod_update_rounds_per_minute: 2
controller: daemon
consumer_names: fresh
worker_backends: {tester: omp}
repository_renames:
  - {from: acme/widgets-legacy, to: acme/widgets}
  - {from: sjawhar/legion, to: cybermonklabs/legion}
capabilities:
  decided:
    pool-capacity: "the pool is sized by hand for the admission cap"
hooks:
  - name: back-to-implementing
    on: work_back
    moves: [reviewing-implementing, testing-implementing]
    every: 2
    roles: [implementer]
    prompt_file: /etc/legion/hooks/back-to-implementing.md
runtime:
  kubernetes:
    namespace: legion
    image: ghcr.io/cybermonklabs/legion-worker@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
    storage_class: gp3
    issue_volume: 30Gi
    kubeconfig: /etc/legion/kubeconfig
    context: legion-daemon@fixture-cluster
    session_store: postgres
    session_dsn_secret: SESSION_DSN_FIXTURE
    capture_session_evidence: true
    scheduling:
      node_selector: {node.kubernetes.io/instance-type: m7i.xlarge}
      tolerations:
        - {key: dedicated, operator: Equal, value: legion, effect: NoSchedule}
        - {key: spot, operator: Exists, effect: NoExecute}
      priority_class: legion-workers
    resources:
      issue: {cpu: 4, memory: 24Gi}
      controller: {cpu: 2, cpu_request: 1, memory: 6Gi, memory_request: 4Gi}
    pod:
      env: {PI_CONFIG_FILES: /etc/legion-operator/overlay.yml, OPERATOR_FIXTURE_FLAG: operator-fixture-value}
      service_account: fixture-operator-account
      volumes:
        - name: operator-creds
          secret: {name: fixture-operator-creds}
      volume_mounts:
        - {volume: operator-creds, mount_path: /etc/legion-operator/creds}
    agent_secrets:
      url: https://agent-secrets.internal.example
      token_file: /var/run/secrets/agent-secrets/token
      audience: fixture-broker-audience
      token_expiry_seconds: 1800
      exchange_audience: fixture-exchange-audience
    plugins:
      pi_legion: 10.4.0
      pi_envoy: https://legion:fixture-plugin-password@plugins.internal.example/pi-envoy-10.4.0.tgz?token=fixture-plugin-token
    setup: [/bin/sh, -c, 'echo fixture-setup']
    test_postgres: true
    test_postgres_disk: 8Gi
    repository_cache:
      volume: 40Gi
      refresh_minutes: 15
      retain_hours: 48
      resources: {cpu: 500m, memory: 1Gi}
    memory_guard:
      issue_pods:
        enabled: true
        act_percent: 80
        floor_percent: 15
        wait_seconds: 8
        interval_milliseconds: 250
    volume_trim:
      enabled: true
      high_percent: 90
      low_percent: 60
      min_age_minutes: 120
      interval_seconds: 30
`

const MinimalSettingsFile = `project: LEGION
postgres_dsn: postgres://legion:fixture-dsn-password@127.0.0.1:5432/legion
state_dir: /var/lib/legion
`

var (
	pauseSince = time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	pauseEnded = time.Date(2026, 11, 15, 9, 41, 30, 0, time.UTC)
)

func Pause(ended bool) store.Pause {
	p := store.Pause{ID: 7, Project: "LEGION", Since: pauseSince, By: store.PauseActor{Kind: store.PauseByOperator},
		Reason: "the model provider is refusing every turn"}
	if ended {
		p.EndedAt, p.EndedBy = pauseEnded, store.PauseActor{Kind: store.PauseByController, Session: "ses_controller"}
	}
	return p
}
