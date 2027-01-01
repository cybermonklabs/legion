package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/testwait"
)

//go:embed ci-backfill-job.jq
var ciBackfillJobFilter []byte

const backfillDeployment = `{
  "apiVersion": "apps/v1",
  "kind": "Deployment",
  "metadata": {"name": "example-dispatch", "namespace": "dispatch", "labels": {"app": "example-dispatch"}},
  "spec": {
    "replicas": 2,
    "selector": {"matchLabels": {"app": "example-dispatch"}},
    "strategy": {"type": "Recreate"},
    "template": {
      "metadata": {
        "labels": {"app": "example-dispatch"},
        "annotations": {"checksum/example-dispatch-dispatch": "example-dispatch-dispatch-resource-version"}
      },
      "spec": {
        "serviceAccountName": "example-dispatch",
        "securityContext": {"fsGroup": 1000, "runAsNonRoot": true},
        "terminationGracePeriodSeconds": 35,
        "enableServiceLinks": false,
        "affinity": {"podAntiAffinity": {"requiredDuringSchedulingIgnoredDuringExecution": [
          {"labelSelector": {"matchLabels": {"app": "example-dispatch"}}, "topologyKey": "kubernetes.io/hostname"}
        ]}},
        "topologySpreadConstraints": [{
          "labelSelector": {"matchLabels": {"app": "example-dispatch"}},
          "maxSkew": 1, "topologyKey": "topology.kubernetes.io/zone", "whenUnsatisfiable": "DoNotSchedule"
        }],
        "initContainers": [
          {
            "name": "seed-stat",
            "image": "example.invalid/envoy@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
            "command": ["/bin/sh", "-c", "for path do stat -L \"$path\"; done; exit 0", "seed-stat", "/var/run/secrets/envoy/nats-token"],
            "volumeMounts": [{"mountPath": "/var/run/secrets/envoy", "name": "nats-token", "readOnly": true}]
          },
          {
            "name": "cloud-sql-proxy",
            "image": "example.invalid/cloud-sql-proxy@sha256:00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff",
            "args": ["--private-ip", "--structured-logs", "--address=127.0.0.1", "--port=5432", "--health-check",
              "--http-address=0.0.0.0", "--http-port=9801", "example-project:us-central1:example-dispatch"],
            "restartPolicy": "Always",
            "resources": {"limits": {"cpu": "1", "memory": "2Gi"}, "requests": {"cpu": "1", "memory": "2Gi"}},
            "securityContext": {"runAsNonRoot": true},
            "startupProbe": {"failureThreshold": 60, "httpGet": {"path": "/startup", "port": 9801}, "periodSeconds": 1, "timeoutSeconds": 5},
            "livenessProbe": {"failureThreshold": 3, "httpGet": {"path": "/liveness", "port": 9801}, "periodSeconds": 10, "timeoutSeconds": 5}
          }
        ],
        "containers": [{
          "name": "envoy-dispatch",
          "image": "example.invalid/envoy@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
          "command": ["/usr/local/bin/envoy-dispatch"],
          "securityContext": {"allowPrivilegeEscalation": false},
          "resources": {"limits": {"cpu": "1", "memory": "4Gi"}, "requests": {"cpu": "1", "memory": "4Gi"}},
          "readinessProbe": {"exec": {"command": ["curl", "-fsS", "http://127.0.0.1:8766/healthz"]}, "periodSeconds": 10},
          "env": [
            {"name": "HOME", "value": "/home/envoy"},
            {"name": "DATABASE_URL", "valueFrom": {"secretKeyRef": {"key": "DATABASE_URL", "name": "example-dispatch-dispatch"}}},
            {"name": "DISPATCH_AGENT_TOKEN", "valueFrom": {"secretKeyRef": {"key": "DISPATCH_AGENT_TOKEN", "name": "example-dispatch-dispatch"}}},
            {"name": "DISPATCH_SIGNING_KEY", "valueFrom": {"secretKeyRef": {"key": "DISPATCH_SIGNING_KEY", "name": "example-dispatch-dispatch"}}},
            {"name": "DISPATCH_SERVER_URL", "value": "https://example-dispatch.example-tailnet.ts.net"},
            {"name": "DISPATCH_LISTEN_HOST", "value": "0.0.0.0"},
            {"name": "NATS_URLS", "value": "nats://example-hub.example-tailnet.ts.net:4222"},
            {"name": "ENVOY_ALLOW_REMOTE_NATS", "value": "1"},
            {"name": "NATS_SERVICE_TOKEN_FILE", "value": "/var/run/secrets/envoy/nats-token"},
            {"name": "ENVOY_MESSAGE_ID_KEY_FILE", "value": "/var/run/secrets/envoy-message-id/key"},
            {"name": "ENVOY_NATS_SOCKS5_PROXY", "value": "example-dispatch-tailnet.dispatch.svc.cluster.local:1055"},
            {"name": "ENVOY_ACCOUNT_TOKEN_FILE", "value": "/var/run/secrets/envoy-listener/token"},
            {"name": "ENVOY_TOKEN", "valueFrom": {"secretKeyRef": {"key": "ENVOY_API_TOKEN", "name": "example-dispatch-listener"}}},
            {"name": "DISPATCH_APP_CLIENT_ID", "value": "example-app-client-id"},
            {"name": "DISPATCH_APP_ID", "value": "123456"},
            {"name": "DISPATCH_APP_PEM_B64", "valueFrom": {"secretKeyRef": {"key": "private-key.b64", "name": "example-app-key"}}}
          ],
          "volumeMounts": [
            {"mountPath": "/var/run/secrets/envoy", "name": "nats-token", "readOnly": true},
            {"mountPath": "/var/run/secrets/envoy-message-id", "name": "message-id-key", "readOnly": true},
            {"mountPath": "/var/run/secrets/envoy-listener", "name": "envoy-listener-account-token", "readOnly": true},
            {"mountPath": "/tmp", "name": "tmp"}
          ]
        }],
        "volumes": [
          {"name": "nats-token", "projected": {"sources": [
            {"serviceAccountToken": {"audience": "example-nats-audience", "expirationSeconds": 3600, "path": "nats-token"}}
          ]}},
          {"name": "message-id-key", "secret": {"secretName": "example-message-id-key"}},
          {"name": "envoy-listener-account-token", "projected": {"sources": [
            {"serviceAccountToken": {"audience": "http://example-dispatch-listener.dispatch.svc.cluster.local:9020", "expirationSeconds": 3600, "path": "token"}}
          ]}},
          {"name": "tmp", "emptyDir": {}}
        ]
      }
    }
  }
}`

func renderBackfillJob(t *testing.T, deployment string, args ...string) map[string]any {
	t.Helper()
	filter := filepath.Join(t.TempDir(), "ci-backfill-job.jq")
	if err := os.WriteFile(filter, ciBackfillJobFilter, 0o600); err != nil {
		t.Fatalf("write the filter: %v", err)
	}
	command := exec.Command("jq", append([]string{"-f", filter, "--args", "--"}, args...)...)
	command.Stdin = strings.NewReader(deployment)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		t.Fatalf("jq -f ci-backfill-job.jq: %v\n%s", err, stderr.String())
	}
	var job map[string]any
	if err := json.Unmarshal(out, &job); err != nil {
		t.Fatalf("decode the one Job jq wrote: %v\n%s", err, out)
	}
	return job
}

func jsonAt(v any, path ...any) any {
	for _, step := range path {
		switch step := step.(type) {
		case string:
			object, _ := v.(map[string]any)
			v = object[step]
		case int:
			array, _ := v.([]any)
			if step < 0 || step >= len(array) {
				return nil
			}
			v = array[step]
		}
	}
	return v
}

func jsonNamed(list any, name string) any {
	array, _ := list.([]any)
	for _, element := range array {
		if jsonAt(element, "name") == name {
			return element
		}
	}
	return nil
}

func jsonText(v any) string {
	text, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%#v", v)
	}
	return string(text)
}

func sameJSON(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %s\nwant %s", what, jsonText(got), jsonText(want))
	}
}

func takesNoOtherValue(t *testing.T, what string, got, app any, compared ...string) {
	t.Helper()
	fields, _ := app.(map[string]any)
	for key, value := range fields {
		if !slices.Contains(compared, key) && reflect.DeepEqual(jsonAt(got, key), value) {
			t.Errorf("%s takes the app's %s %s", what, key, jsonText(value))
		}
	}
}

func backfillJobCarries(t *testing.T, alsoSet ...any) []string {
	t.Helper()
	var names []string
	for _, row := range settings() {
		names = append(names, row.Name)
		if row.File {
			names = append(names, row.fileVariable())
		}
	}
	for _, entry := range alsoSet {
		if name, _ := jsonAt(entry, "name").(string); name != "" {
			names = append(names, name)
		}
	}
	var env []any
	for _, name := range slices.Compact(slices.Sorted(slices.Values(names))) {
		env = append(env, map[string]any{"name": name, "value": "set"})
	}
	deployment, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"namespace": "dispatch"},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
			"containers": []any{map[string]any{"name": "envoy-dispatch", "image": "example.invalid/envoy", "env": env}},
		}}},
	})
	if err != nil {
		t.Fatalf("encode the Deployment: %v", err)
	}
	var carried []string
	entries, _ := jsonAt(renderBackfillJob(t, string(deployment)), "spec", "template", "spec", "containers", 0, "env").([]any)
	for _, entry := range entries {
		name, _ := jsonAt(entry, "name").(string)
		carried = append(carried, name)
	}
	if len(carried) == 0 || len(carried) >= len(env) {
		t.Fatalf("the Job carries %d of the %d settings the server reads, want some and not all: %v", len(carried), len(env), carried)
	}
	return carried
}

func TestTheBackfillJobNeverRestarts(t *testing.T) {
	job := renderBackfillJob(t, backfillDeployment)
	if kind := jsonAt(job, "kind"); kind != "Job" {
		t.Errorf("kind %v, want Job", kind)
	}
	spec, _ := jsonAt(job, "spec").(map[string]any)
	if limit, set := spec["backoffLimit"]; !set || limit != float64(0) {
		t.Errorf("backoffLimit %v, want 0 set: unset, Kubernetes starts a failed Job again up to 6 times", limit)
	}
	if got := jsonAt(job, "spec", "template", "spec", "restartPolicy"); got != "Never" {
		t.Errorf("restartPolicy %v, want Never", got)
	}
	containers, _ := jsonAt(job, "spec", "template", "spec", "containers").([]any)
	command, _ := jsonAt(containers, 0, "command").([]any)
	if program, _ := jsonAt(command, 0).(string); len(containers) != 1 || len(command) != 2 ||
		filepath.Base(program) != "envoy-dispatch" || command[1] != "ci-backfill" {
		t.Errorf("the containers %s, want one that runs envoy-dispatch ci-backfill", jsonText(containers))
	}
}

func TestTheBackfillJobTakesTheAppsSettingsProxyAndNATSCredentialAlone(t *testing.T) {
	args := []string{"--hours", "00-06", "--statuses-only"}
	job := renderBackfillJob(t, backfillDeployment, args...)
	var deployment any
	if err := json.Unmarshal([]byte(backfillDeployment), &deployment); err != nil {
		t.Fatalf("decode the fixture: %v", err)
	}
	app := jsonAt(deployment, "spec", "template", "spec")
	appContainer := jsonNamed(jsonAt(app, "containers"), "envoy-dispatch")

	sameJSON(t, "the apiVersion", jsonAt(job, "apiVersion"), "batch/v1")
	sameJSON(t, "the Job's namespace", jsonAt(job, "metadata", "namespace"), jsonAt(deployment, "metadata", "namespace"))
	if name, _ := jsonAt(job, "metadata", "generateName").(string); name == "" || !strings.HasSuffix(name, "-") {
		t.Errorf("the Job's generateName %q, want a prefix that ends in -", name)
	}
	takesNoOtherValue(t, "the Job's metadata", jsonAt(job, "metadata"), jsonAt(deployment, "metadata"), "namespace")
	pod := jsonAt(job, "spec", "template", "spec")
	takesNoOtherValue(t, "the pod", pod, app, "serviceAccountName", "securityContext")
	sameJSON(t, "the service account", jsonAt(pod, "serviceAccountName"), jsonAt(app, "serviceAccountName"))
	sameJSON(t, "the pod's security context", jsonAt(pod, "securityContext"), jsonAt(app, "securityContext"))
	sameJSON(t, "the init containers", jsonAt(pod, "initContainers"), []any{jsonNamed(jsonAt(app, "initContainers"), "cloud-sql-proxy")})

	if containers, _ := jsonAt(pod, "containers").([]any); len(containers) != 1 {
		t.Fatalf("the containers %s, want one", jsonText(containers))
	}
	container := jsonAt(pod, "containers", 0)
	takesNoOtherValue(t, "the container", container, appContainer, "image", "securityContext")
	sameJSON(t, "the image", jsonAt(container, "image"), jsonAt(appContainer, "image"))
	sameJSON(t, "the container's security context", jsonAt(container, "securityContext"), jsonAt(appContainer, "securityContext"))
	var wantArgs []any
	for _, arg := range args {
		wantArgs = append(wantArgs, arg)
	}
	sameJSON(t, "the run's arguments", jsonAt(container, "args"), wantArgs)
	appEnv, _ := jsonAt(appContainer, "env").([]any)
	carried := backfillJobCarries(t, appEnv...)
	var wantEnv []any
	for _, entry := range appEnv {
		if name, _ := jsonAt(entry, "name").(string); slices.Contains(carried, name) {
			wantEnv = append(wantEnv, entry)
		}
	}
	if len(wantEnv) == 0 || len(wantEnv) == len(appEnv) {
		t.Fatalf("the fixture's app holds %d of the Job's %d settings among its %d, want some and not all", len(wantEnv), len(carried), len(appEnv))
	}
	sameJSON(t, "the settings", jsonAt(container, "env"), wantEnv)
	sameJSON(t, "the mounts", jsonAt(container, "volumeMounts"), []any{
		jsonNamed(jsonAt(appContainer, "volumeMounts"), "nats-token"),
		jsonNamed(jsonAt(appContainer, "volumeMounts"), "message-id-key"),
	})
	sameJSON(t, "the volumes", jsonAt(pod, "volumes"), []any{
		jsonNamed(jsonAt(app, "volumes"), "nats-token"),
		jsonNamed(jsonAt(app, "volumes"), "message-id-key"),
	})
}

func TestTheBackfillJobCarriesEverySettingTheCommandReads(t *testing.T) {
	carried := settingValues{}
	names := backfillJobCarries(t)

	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	testwait.Until(t, "the activated stream's CI intake checkpoint", func() (string, bool) {
		var matches bool
		err := rig.db.Pool.QueryRow(t.Context(), `
			select exists (select from ci_event_positions p
				join ci_lane_controls c on c.stream_epoch = p.stream_epoch
				where p.durable = $1 and p.worker = 0 and c.generation = 1)`,
			cievidence.NotificationsDurable).Scan(&matches)
		return fmt.Sprintf("matches=%t, err=%v", matches, err), err == nil && matches
	})
	rig.github.installation("acme", 7, 15000)
	rig.openPR(1, backfillSHA(1))
	rig.env["ENVOY_MESSAGE_ID_KEY_FILE"] = writeFile(t, "public-message-id-key", strings.Repeat("a", 64))
	for _, name := range names {
		value, set := rig.env[name]
		carried[name] = settingValue{value: value, set: set}
	}
	code, out, unread := runBackfillWithSettings(t, rig, carried, nil)
	if unread != nil {
		t.Fatalf("the backfill read a setting the Job does not carry (the Job carries %v): %v\n%s", slices.Sorted(maps.Keys(carried)), unread, out)
	}
	if code != 0 {
		t.Fatalf("the backfill with the Job's settings alone exited %d:\n%s", code, out)
	}
	if _, compared, unread := runBackfillWithSettings(t, rig, carried, []string{"--compare"}); unread != nil || !strings.Contains(compared, "1 heads read") {
		t.Fatalf("the comparison with the Job's settings alone: panic %v, output %q; want the one open head read", unread, compared)
	}
	for _, forbidden := range []string{rig.env["ENVOY_MESSAGE_ID_KEY_FILE"], strings.Repeat("a", 64)} {
		if strings.Contains(out, forbidden) {
			t.Error("the backfill printed the key path or contents")
		}
	}
	carried["ENVOY_MESSAGE_ID_KEY_FILE"] = settingValue{
		value: writeFile(t, "invalid-message-id-key", strings.Repeat("!", 64)),
		set:   true,
	}
	code, out, unread = runBackfillWithSettings(t, rig, carried, nil)
	if unread != nil || code != 1 || !strings.Contains(out, "ENVOY_MESSAGE_ID_KEY_FILE") {
		t.Fatalf("the backfill with an invalid key: exit %d, panic %v, output %q; want a refusal naming the setting", code, unread, out)
	}
	for _, forbidden := range []string{carried["ENVOY_MESSAGE_ID_KEY_FILE"].value, strings.Repeat("!", 64)} {
		if strings.Contains(out, forbidden) {
			t.Error("the backfill refusal printed the key path or contents")
		}
	}
}

func runBackfillWithSettings(t *testing.T, rig *backfillRig, values settingValues, args []string) (code int, out string, panicked any) {
	t.Helper()
	var buffer bytes.Buffer
	defer func() {
		if recovered := recover(); recovered != nil {
			code, out, panicked = -1, buffer.String(), recovered
		}
	}()
	code = runCIBackfill(t.Context(), args, values, &buffer, &buffer, rig.clock, rig.network, rig.natsLog)
	return code, buffer.String(), nil
}
