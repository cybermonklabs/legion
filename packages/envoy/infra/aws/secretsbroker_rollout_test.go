package aws_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/stretchr/testify/require"
)

func newBrokerConstructMocks(t *testing.T) *pulumitest.Mocks {
	t.Helper()
	m := newBrokerMocks(t)
	computed := m.Computed
	m.Computed = func(a pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		id, out := computed(a)
		switch a.TypeToken {
		case "aws:ec2/eip:Eip":
			out["allocationId"] = resource.NewProperty(a.Name + "-allocation")
		case "aws:ec2/vpc:Vpc":
			out["cidrBlock"] = a.Inputs["cidrBlock"]
		case "aws:kms/key:Key":
			out["arn"] = resource.NewProperty("arn:aws:kms:us-west-2:123456789012:key/" + a.Name)
		}
		return id, out
	}
	call := m.CallResult
	m.CallResult = func(a pulumi.MockCallArgs) (resource.PropertyMap, error) {
		if a.Token == "aws:index/getAvailabilityZones:getAvailabilityZones" || a.Token == "aws:ec2/getVpc:getVpc" {
			return mockAnswer(a)
		}
		return call(a)
	}
	return m
}

func constructBroker(t *testing.T, overrides map[string]property.Value, tailnet bool) (*pulumitest.Mocks, p.ConstructResponse, error) {
	t.Helper()
	args := certificateBrokerArgs()
	if tailnet {
		args = minimalBrokerArgs()
	}
	in := inputs(t, *args, fromUpstream)
	for key, value := range overrides {
		in[key] = value
	}
	m := newBrokerConstructMocks(t)
	response, err := pulumitest.Construct(t, m, secretsBrokerType, "agent-secrets", in, false,
		map[tokens.Package]p.ProviderReference{
			"aws":     {Urn: resource.URN(providerURN), ID: "example-aws-id"},
			"command": {Urn: "urn:pulumi:s::p::pulumi:providers:command::example-command", ID: "example-command-id"},
		})
	return m, response, err
}

func brokerConstructChildren(t *testing.T, m *pulumitest.Mocks) map[string]pulumitest.Registration {
	t.Helper()
	children := make(map[string]pulumitest.Registration)
	for _, registration := range m.Registrations() {
		if registration.RPC != nil && strings.HasSuffix(registration.RPC.GetParent(), "::agent-secrets") {
			require.NotContains(t, children, registration.Name)
			children[registration.Name] = registration
		}
	}
	require.NotEmpty(t, children, "Construct registers the agent-secrets component's children")
	return children
}

func TestSecretsBrokerRollsTwoReplicasWithoutDroppingTheReadyOne(t *testing.T) {
	m, _, err := constructBroker(t, map[string]property.Value{"replicas": property.New(2.0)}, false)
	require.NoError(t, err)
	children := brokerConstructChildren(t, m)
	serviceResource, ok := children["agent-secrets-broker-service"]
	require.True(t, ok, "Construct creates an ECS broker service")
	service := serviceResource.Inputs
	require.True(t, service["desiredCount"].IsNumber(), "ECS must have a desired task count")
	require.Equal(t, 2.0, service["desiredCount"].NumberValue())
	require.Equal(t, 100.0, service["deploymentMinimumHealthyPercent"].NumberValue())
	require.Equal(t, 150.0, service["deploymentMaximumPercent"].NumberValue())
	require.True(t, service["deploymentCircuitBreaker"].ObjectValue()["rollback"].BoolValue())
	target := children["agent-secrets-broker-target-group"].Inputs
	require.Equal(t, "/healthz", target["healthCheck"].ObjectValue()["path"].StringValue())
}

func TestSecretsBrokerProbesLivenessApartFromTheDatabaseAndCanDrain(t *testing.T) {
	children, err := runDefaultBroker(t, certificateBrokerArgs())
	require.NoError(t, err)
	containers := containerDefinitions(t, children, "agent-secrets-broker-task")
	index := slices.IndexFunc(containers, func(c map[string]any) bool { return c["name"] == "agent-secrets-broker" })
	require.GreaterOrEqual(t, index, 0)
	broker := containers[index]
	probe := broker["healthCheck"].(map[string]any)["command"].([]any)
	require.Contains(t, probe[1], "127.0.0.1:13382/livez")
	require.GreaterOrEqual(t, broker["stopTimeout"], 65.0)
	for _, mapping := range broker["portMappings"].([]any) {
		require.NotEqual(t, 13382.0, mapping.(map[string]any)["containerPort"], "the scrape port stays in the task")
	}
}

func TestSecretsBrokerKeepsOneTailnetWriter(t *testing.T) {
	_, _, err := constructBroker(t, map[string]property.Value{"replicas": property.New(2.0)}, true)
	require.ErrorContains(t, err, "replicas")
}

func TestSecretsBrokerBackupUsesTheConfiguredDatabaseClient(t *testing.T) {
	args := certificateBrokerArgs()
	args.DatabaseClientImage = "postgres:18.1-alpine@sha256:" + strings.Repeat("a", 64)
	children, err := runDefaultBroker(t, args)
	require.NoError(t, err)
	dump := renderedContainerOf(t, children, "agent-secrets-backup-task", "agent-secrets-backup-dump")
	require.Equal(t, args.DatabaseClientImage, dump.Image, "pg_dump must support the server's PostgreSQL major")
}

func TestSecretsBrokerTaskWaitsForDatabaseAuthorization(t *testing.T) {
	children, err := runDefaultBroker(t, certificateBrokerArgs())
	require.NoError(t, err)
	task := children["agent-secrets-broker-task"]
	require.Contains(t, children, "agent-secrets-broker-task-database-connect")
	require.True(t, slices.ContainsFunc(task.RPC.GetDependencies(), func(urn string) bool {
		return strings.HasSuffix(urn, "::agent-secrets-broker-task-database-connect")
	}), "the service can start cipherd as soon as its task is registered")
}

func TestSecretsBrokerPrivatelyScrapesAndPublishesHealthMetrics(t *testing.T) {
	children, err := runDefaultBroker(t, certificateBrokerArgs())
	require.NoError(t, err)
	watch := renderedContainerOf(t, children, "agent-secrets-broker-task", "agent-secrets-broker-metrics")
	var count atomic.Int32
	metrics := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metrics" {
			t.Errorf("unexpected scrape path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch count.Add(1) {
		case 1:
			io.WriteString(w, `broker_answers_total{outcome="refused",code="NOT_ALLOWED",caller_class="pod"} 12
broker_answers_total{port="edge",outcome="refused",code="BAD_TOKEN"} 15
broker_policy_age_seconds 42
broker_unservable_secrets{secret="private-fixture-name",owner="private-fixture-owner",reason="owner-tag-missing"} 1
`)
		case 2:
			io.WriteString(w, `broker_answers_total{outcome="refused",code="NOT_ALLOWED",caller_class="pod"} 18
broker_answers_total{port="edge",outcome="refused",code="BAD_TOKEN"} 456
broker_policy_age_seconds 602
`)
		case 3:
			io.WriteString(w, `broker_answers_total{outcome="refused",code="NOT_ALLOWED",caller_class="pod"} 2
broker_policy_age_seconds NaN
`)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer metrics.Close()
	var probe atomic.Int32
	ready := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Errorf("unexpected readiness path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if probe.Add(1) > 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer ready.Close()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sleep"), []byte(`#!/bin/sh
[ "$(cat "$BROKER_METRICS_TEST_COUNT" 2>/dev/null || printf 0)" -lt 3 ] || exit 9
printf '%s' "$(($(cat "$BROKER_METRICS_TEST_COUNT" 2>/dev/null || printf 0) + 1))" > "$BROKER_METRICS_TEST_COUNT"
`), 0700))
	env := watch.env()
	env["BROKER_METRICS_URL"] = metrics.URL + "/metrics"
	env["BROKER_READINESS_URL"] = ready.URL + "/healthz"
	env["BROKER_METRICS_TEST_COUNT"] = filepath.Join(dir, "count")
	env["PATH"] = dir + ":" + os.Getenv("PATH")
	cmd := exec.CommandContext(t.Context(), watch.EntryPoint[0], append(slices.Clone(watch.EntryPoint[1:]), watch.Command...)...)
	for name, value := range env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	out, runErr := cmd.Output()
	var exit *exec.ExitError
	require.ErrorAs(t, runErr, &exit, "%s", out)
	require.Equal(t, 9, exit.ExitCode(), "%s: %s", out, exit.Stderr)
	require.Equal(t, int32(4), count.Load())
	require.Equal(t, int32(4), probe.Load())
	require.NotContains(t, string(out), "private-fixture")
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	require.Len(t, lines, 4)
	for i, want := range []map[string]float64{
		{"UnservableSecrets": 1, "RefusedRequests": 0, "PolicyFresh": 1, "BrokerReady": 1},
		{"UnservableSecrets": 0, "RefusedRequests": 6, "PolicyFresh": 0, "BrokerReady": 1},
		{"UnservableSecrets": 0, "RefusedRequests": 2, "PolicyFresh": 0, "BrokerReady": 0},
		{"BrokerReady": 0},
	} {
		var event map[string]json.RawMessage
		require.NoError(t, json.Unmarshal([]byte(lines[i]), &event))
		for name, value := range want {
			require.JSONEq(t, strconv.FormatFloat(value, 'f', -1, 64), string(event[name]), "%s in scrape %d", name, i+1)
		}
		var emf struct {
			CloudWatchMetrics []struct {
				Namespace string
				Metrics   []struct{ Name string }
			}
		}
		require.NoError(t, json.Unmarshal(event["_aws"], &emf))
		require.Len(t, emf.CloudWatchMetrics, 1)
		require.Equal(t, "SecretsBroker/agent-secrets", emf.CloudWatchMetrics[0].Namespace)
		var published []string
		for _, metric := range emf.CloudWatchMetrics[0].Metrics {
			published = append(published, metric.Name)
		}
		require.Len(t, published, len(want))
		for metric := range want {
			require.Contains(t, published, metric)
		}
	}
	for _, deployment := range []bool{true, false} {
		t.Run("alarms/tailnet="+strconv.FormatBool(deployment), func(t *testing.T) {
			if deployment {
				var err error
				children, err = runDefaultBroker(t, minimalBrokerArgs())
				require.NoError(t, err)
			}
			for alarm, condition := range map[string]struct {
				metric, statistic, missing string
				threshold                  float64
			}{
				"unservable-secrets": {"UnservableSecrets", "Maximum", "notBreaching", 1},
				"refusal-rate":       {"RefusedRequests", "Sum", "notBreaching", 5},
				"stale-policy":       {"PolicyFresh", "Maximum", "breaching", 1},
				"broker-unavailable": {"BrokerReady", "Maximum", "breaching", 1},
			} {
				a, ok := children["agent-secrets-"+alarm]
				require.True(t, ok, "%s", alarm)
				require.Equal(t, condition.metric, a.Inputs["metricName"].StringValue())
				require.Equal(t, condition.statistic, a.Inputs["statistic"].StringValue())
				require.Equal(t, condition.missing, a.Inputs["treatMissingData"].StringValue())
				require.Equal(t, condition.threshold, a.Inputs["threshold"].NumberValue())
				require.NotEmpty(t, a.Inputs["alarmActions"].ArrayValue())
			}
		})
	}
}
