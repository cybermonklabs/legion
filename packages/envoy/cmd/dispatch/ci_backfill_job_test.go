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
)

//go:embed ci-backfill-job.jq
var ciBackfillJobFilter []byte

// backfillDeployment is a Dispatch app's Deployment as `kubectl get deployment -o json` prints it,
// shaped as packages/envoy/infra/gcp/dispatch_kube.go renders it in the token mode with the App
// (testdata/dispatch-pod-with-service-identity.golden and dispatch-pod-with-broker-and-app.golden
// there): the NATS credential a projected ServiceAccount token, which NATS_SERVICE_TOKEN_FILE names;
// DATABASE_URL, the App key and two other settings from Secrets; the Cloud SQL Auth Proxy sidecar;
// and settings, mounts and volumes the backfill reads none of. It also holds seed-stat, which only
// the seeded mode runs, there on the seed's volume and here on the credential's, so one fixture
// holds both init containers.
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
            {"name": "ENVOY_NATS_SOCKS5_PROXY", "value": "example-dispatch-tailnet.dispatch.svc.cluster.local:1055"},
            {"name": "ENVOY_ACCOUNT_TOKEN_FILE", "value": "/var/run/secrets/envoy-listener/token"},
            {"name": "ENVOY_TOKEN", "valueFrom": {"secretKeyRef": {"key": "ENVOY_API_TOKEN", "name": "example-dispatch-listener"}}},
            {"name": "DISPATCH_APP_CLIENT_ID", "value": "example-app-client-id"},
            {"name": "DISPATCH_APP_ID", "value": "123456"},
            {"name": "DISPATCH_APP_PEM_B64", "valueFrom": {"secretKeyRef": {"key": "private-key.b64", "name": "example-app-key"}}}
          ],
          "volumeMounts": [
            {"mountPath": "/var/run/secrets/envoy", "name": "nats-token", "readOnly": true},
            {"mountPath": "/var/run/secrets/envoy-listener", "name": "envoy-listener-account-token", "readOnly": true},
            {"mountPath": "/tmp", "name": "tmp"}
          ]
        }],
        "volumes": [
          {"name": "nats-token", "projected": {"sources": [
            {"serviceAccountToken": {"audience": "example-nats-audience", "expirationSeconds": 3600, "path": "nats-token"}}
          ]}},
          {"name": "envoy-listener-account-token", "projected": {"sources": [
            {"serviceAccountToken": {"audience": "http://example-dispatch-listener.dispatch.svc.cluster.local:9020", "expirationSeconds": 3600, "path": "token"}}
          ]}},
          {"name": "tmp", "emptyDir": {}}
        ]
      }
    }
  }
}`

// backfillJobSettings are the entries of backfillDeployment's app container that the backfill
// reads (ci_backfill.go: HOME through os.UserHomeDir, DATABASE_URL, the App, envoy.json's
// DISPATCH_SERVER_URL and NATS_URLS, and bus.Connect's remote server, credential and proxy), in
// the app's order.
var backfillJobSettings = []string{
	"HOME", "DATABASE_URL", "DISPATCH_SERVER_URL", "NATS_URLS", "ENVOY_ALLOW_REMOTE_NATS", "NATS_SERVICE_TOKEN_FILE",
	"ENVOY_NATS_SOCKS5_PROXY", "DISPATCH_APP_CLIENT_ID", "DISPATCH_APP_ID", "DISPATCH_APP_PEM_B64",
}

// renderBackfillJob runs ci-backfill-job.jq over deployment with args as the run's arguments, as
// the operator does (docs/site/src/content/docs/dispatch/server/ci-backfill.md):
// `jq -f ci-backfill-job.jq --args -- <args>`, with the Deployment on its standard input. It
// answers the one Job jq wrote, decoded.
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

// jsonAt is the value at path in v, decoded JSON: a string steps into an object, an int into an
// array; nil where the path leads nowhere.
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

// jsonNamed is the element of list, decoded JSON, whose name is name; nil where there is none.
func jsonNamed(list any, name string) any {
	array, _ := list.([]any)
	for _, element := range array {
		if jsonAt(element, "name") == name {
			return element
		}
	}
	return nil
}

// jsonText is v as compact JSON, for a failure's message.
func jsonText(v any) string {
	text, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%#v", v)
	}
	return string(text)
}

// sameJSON fails the test where got, decoded JSON, is not want.
func sameJSON(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %s\nwant %s", what, jsonText(got), jsonText(want))
	}
}

// onlyKeys fails the test where object, a decoded JSON object, holds a key other than keys or
// lacks one of them.
func onlyKeys(t *testing.T, what string, object any, keys ...string) {
	t.Helper()
	fields, _ := object.(map[string]any)
	var got []string
	for key := range fields {
		got = append(got, key)
	}
	slices.Sort(got)
	slices.Sort(keys)
	if !slices.Equal(got, keys) {
		t.Errorf("%s holds the keys %v, want %v", what, got, keys)
	}
}

// The backfill's Job never runs it a second time: backoffLimit is 0, set and not left to
// Kubernetes' default of 6, and the pod's restartPolicy is Never.
func TestTheBackfillJobNeverRestarts(t *testing.T) {
	job := renderBackfillJob(t, backfillDeployment, "--steady-hour", "acme=5400")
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

// The Job reaches the database, NATS and GitHub as the deployed app does, and takes nothing else
// of it: from the app's Deployment it takes the service account, the pod's security context, the
// Cloud SQL Auth Proxy sidecar as deployed and not seed-stat, the app container's image and
// security context, the entries of the settings the backfill reads as the app declares them (a
// value from a Secret stays a reference to it), and the NATS credential's mount and volume; the
// run's arguments are the filter's. Control: the Job manifest this filter replaced, which took
// every setting from one Secret by envFrom, fails each of these.
func TestTheBackfillJobTakesTheAppsSettingsProxyAndNATSCredentialAlone(t *testing.T) {
	args := []string{"--steady-hour", "acme=5400", "--steady-hour", "beta=120", "--hours", "00-06"}
	job := renderBackfillJob(t, backfillDeployment, args...)
	var deployment any
	if err := json.Unmarshal([]byte(backfillDeployment), &deployment); err != nil {
		t.Fatalf("decode the fixture: %v", err)
	}
	app := jsonAt(deployment, "spec", "template", "spec")
	appContainer := jsonNamed(jsonAt(app, "containers"), "envoy-dispatch")

	sameJSON(t, "the apiVersion", jsonAt(job, "apiVersion"), "batch/v1")
	sameJSON(t, "the Job's metadata", jsonAt(job, "metadata"), map[string]any{"generateName": "dispatch-ci-backfill-", "namespace": "dispatch"})
	pod := jsonAt(job, "spec", "template", "spec")
	onlyKeys(t, "the pod", pod, "restartPolicy", "serviceAccountName", "securityContext", "initContainers", "containers", "volumes")
	sameJSON(t, "the service account", jsonAt(pod, "serviceAccountName"), jsonAt(app, "serviceAccountName"))
	sameJSON(t, "the pod's security context", jsonAt(pod, "securityContext"), jsonAt(app, "securityContext"))
	sameJSON(t, "the init containers", jsonAt(pod, "initContainers"), []any{jsonNamed(jsonAt(app, "initContainers"), "cloud-sql-proxy")})

	if containers, _ := jsonAt(pod, "containers").([]any); len(containers) != 1 {
		t.Fatalf("the containers %s, want one", jsonText(containers))
	}
	container := jsonAt(pod, "containers", 0)
	onlyKeys(t, "the container", container, "name", "image", "command", "args", "env", "volumeMounts", "securityContext")
	sameJSON(t, "the image", jsonAt(container, "image"), jsonAt(appContainer, "image"))
	sameJSON(t, "the container's security context", jsonAt(container, "securityContext"), jsonAt(appContainer, "securityContext"))
	var wantArgs []any
	for _, arg := range args {
		wantArgs = append(wantArgs, arg)
	}
	sameJSON(t, "the run's arguments", jsonAt(container, "args"), wantArgs)
	var wantEnv []any
	for _, name := range backfillJobSettings {
		wantEnv = append(wantEnv, jsonNamed(jsonAt(appContainer, "env"), name))
	}
	sameJSON(t, "the settings", jsonAt(container, "env"), wantEnv)
	sameJSON(t, "the mounts", jsonAt(container, "volumeMounts"), []any{jsonNamed(jsonAt(appContainer, "volumeMounts"), "nats-token")})
	sameJSON(t, "the volumes", jsonAt(pod, "volumes"), []any{jsonNamed(jsonAt(app, "volumes"), "nats-token")})
}

// The Job carries every setting the backfill reads: from a Deployment whose app container sets
// each variable of the settings table, the filter takes a set of them, and a run whose settings
// hold that set alone ends with exit 0 on the backfill's rig. A read of any other setting is a
// lookup of a name the run's settings do not hold, which panics (settingValues.lookup), so a
// setting the command reads and the filter drops fails the test by name. The run's arguments are
// the test's own: TestTheBackfillJobTakesTheAppsSettingsProxyAndNATSCredentialAlone holds the
// Job's.
func TestTheBackfillJobCarriesEverySettingTheCommandReads(t *testing.T) {
	var env []any
	for _, row := range settings() {
		env = append(env, map[string]any{"name": row.Name, "value": "set"})
		if row.File {
			env = append(env, map[string]any{"name": row.fileVariable(), "value": "set"})
		}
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
	job := renderBackfillJob(t, string(deployment))

	rig := newBackfillRig(t, backfillStart)
	rig.github.installation("acme", 7, 15000)
	rig.openPR(1, backfillSHA(1))
	carried := settingValues{}
	entries, _ := jsonAt(job, "spec", "template", "spec", "containers", 0, "env").([]any)
	for _, entry := range entries {
		name, _ := jsonAt(entry, "name").(string)
		value, set := rig.env[name]
		carried[name] = settingValue{value: value, set: set}
	}
	code, out, unread := runBackfillWithSettings(t, rig, carried, []string{"--steady-hour", "acme=0"})
	if unread != nil {
		t.Fatalf("the backfill read a setting the Job does not carry (the Job carries %v): %v\n%s", slices.Sorted(maps.Keys(carried)), unread, out)
	}
	if code != 0 {
		t.Fatalf("the backfill with the Job's settings alone exited %d:\n%s", code, out)
	}
}

// runBackfillWithSettings runs `envoy-dispatch ci-backfill args` on the rig with values as its
// settings, and answers its exit code, its output, and what it panicked with, nil where it did not.
func runBackfillWithSettings(t *testing.T, rig *backfillRig, values settingValues, args []string) (code int, out string, panicked any) {
	t.Helper()
	var buffer bytes.Buffer
	defer func() {
		if recovered := recover(); recovered != nil {
			code, out, panicked = -1, buffer.String(), recovered
		}
	}()
	code = runCIBackfill(t.Context(), args, values, &buffer, &buffer, rig.clock, rig.network)
	return code, buffer.String(), nil
}
