package aws_test

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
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
	"time"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/sjawhar/envoy/infra/core"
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
	return constructBrokerNamed(t, "agent-secrets", overrides, tailnet)
}

func constructBrokerNamed(t *testing.T, name string, overrides map[string]property.Value, tailnet bool) (*pulumitest.Mocks, p.ConstructResponse, error) {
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
	response, err := pulumitest.Construct(t, m, secretsBrokerType, name, in, false,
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

func TestSecretsBrokerRendersAllServiceAccounts(t *testing.T) {
	const service = "queue-reader"
	accounts := []string{"system:serviceaccount:legacy:queue", "system:serviceaccount:current:worker"}
	m, _, err := constructBroker(t, map[string]property.Value{
		"eksOidcIssuerUrl": property.New("https://issuer.example.org"),
		"services":         property.New(map[string]property.Value{service: property.New(accounts[0])}),
		"serviceBindings": property.New([]property.Value{property.New(map[string]property.Value{
			"service": property.New(service), "account": property.New(accounts[1]),
		})}),
	}, false)
	require.NoError(t, err)
	broker := renderedContainerOf(t, brokerConstructChildren(t, m), "agent-secrets-broker-task", "agent-secrets-broker")
	require.ElementsMatch(t, []string{service + "=" + accounts[0], service + "=" + accounts[1]},
		strings.Fields(broker.env()["BROKER_SERVICES"]))
}

func TestSecretsBrokerRollsTwoReplicasWithoutDroppingTheReadyOne(t *testing.T) {
	const replicas = 2
	m, _, err := constructBroker(t, map[string]property.Value{"replicas": property.New(float64(replicas))}, false)
	require.NoError(t, err)
	children := brokerConstructChildren(t, m)
	serviceResource, ok := children["agent-secrets-broker-service"]
	require.True(t, ok, "Construct creates an Elastic Container Service (ECS) broker service")
	service := serviceResource.Inputs
	desired := service["desiredCount"].NumberValue()
	require.EqualValues(t, replicas, desired)
	minimumReady := int(math.Ceil(desired * service["deploymentMinimumHealthyPercent"].NumberValue() / 100))
	maximumTasks := int(math.Floor(desired * service["deploymentMaximumPercent"].NumberValue() / 100))
	if controller := service["deploymentController"]; controller.IsObject() {
		require.Equal(t, "ECS", controller.ObjectValue()["type"].StringValue(), "the task limits govern a rolling ECS deployment")
	}
	canStart := func(tasks int) bool { return tasks < maximumTasks }
	canRetire := func(ready int) bool { return ready-1 >= minimumReady }

	target := children["agent-secrets-broker-target-group"]
	require.Equal(t, "aws:lb/targetGroup:TargetGroup", target.Type)
	attachments := service["loadBalancers"].ArrayValue()
	require.Len(t, attachments, 1)
	attach := attachments[0].ObjectValue()
	require.Equal(t, "arn:aws:test::"+target.Name, attach["targetGroupArn"].StringValue())
	port := attach["containerPort"].NumberValue()
	containerName := attach["containerName"].StringValue()
	containers := containerDefinitions(t, children, "agent-secrets-broker-task")
	index := slices.IndexFunc(containers, func(c map[string]any) bool { return c["name"] == containerName })
	require.GreaterOrEqual(t, index, 0, "ECS needs a container to register with the target group")
	require.True(t, slices.ContainsFunc(containers[index]["portMappings"].([]any), func(mapping any) bool {
		return mapping.(map[string]any)["containerPort"] == port
	}), "the task exposes the port ECS registers")
	require.Equal(t, port, target.Inputs["port"].NumberValue())
	check := target.Inputs["healthCheck"].ObjectValue()
	require.True(t, check["enabled"].BoolValue())
	if probePort := check["port"].StringValue(); probePort != "traffic-port" {
		require.Equal(t, strconv.Itoa(int(port)), probePort, "the load balancer must probe the broker's API port")
	}
	require.Equal(t, "HTTP", check["protocol"].StringValue())

	var ready atomic.Bool
	probeMux := http.NewServeMux()
	probeMux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		if !ready.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	probe := httptest.NewServer(probeMux)
	defer probe.Close()

	tasks, healthy := replicas, replicas
	for range replicas {
		require.True(t, canStart(tasks), "ECS can start a replacement while all current tasks are ready")
		require.False(t, canRetire(healthy), "a deployment cannot remove a serving task before its replacement")
		tasks++
		require.False(t, canStart(tasks), "only one replacement can be in flight")

		ready.Store(false)
		require.False(t, brokerTargetPasses(t, probe, check), "a live but unready replacement cannot count as healthy")
		require.False(t, canRetire(healthy))

		ready.Store(true)
		require.True(t, brokerTargetPasses(t, probe, check), "a ready replacement counts toward the healthy minimum")
		healthy++
		require.True(t, canRetire(healthy))
		tasks--
		healthy--
	}
	require.Equal(t, replicas, healthy)
	breaker := service["deploymentCircuitBreaker"].ObjectValue()
	require.True(t, breaker["enable"].BoolValue() && breaker["rollback"].BoolValue(), "a failed deployment returns to its previous revision")
}

func brokerTargetPasses(t *testing.T, probe *httptest.Server, settings resource.PropertyMap) bool {
	t.Helper()
	resp, err := probe.Client().Get(probe.URL + settings["path"].StringValue())
	require.NoError(t, err)
	defer resp.Body.Close()

	for _, codes := range strings.Split(settings["matcher"].StringValue(), ",") {
		start, end, ranged := strings.Cut(codes, "-")
		first, err := strconv.Atoi(start)
		require.NoError(t, err)
		last := first
		if ranged {
			last, err = strconv.Atoi(end)
			require.NoError(t, err)
		}
		if resp.StatusCode >= first && resp.StatusCode <= last {
			return true
		}
	}
	return false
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
	m, _, err := constructBroker(t, map[string]property.Value{"replicas": property.New(1.0)}, true)
	require.NoError(t, err)
	service := brokerConstructChildren(t, m)["agent-secrets-broker-service"]
	require.Equal(t, 1.0, service.Inputs["desiredCount"].NumberValue())

	m, _, err = constructBroker(t, map[string]property.Value{"replicas": property.New(2.0)}, true)
	require.Error(t, err)
	require.NotContains(t, m.Types(), "aws:ecs/service:Service", "a refused second writer cannot start a service")
}

func TestSecretsBrokerBackupUsesTheConfiguredDatabaseClient(t *testing.T) {
	const bootstrapImage = "example.registry/broker-bootstrap:psql-only@sha256:" +
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	backupImage := "postgres:18.1-alpine@sha256:" + strings.Repeat("a", 64)
	m, _, err := constructBroker(t, map[string]property.Value{
		"databaseClientImage": property.New(bootstrapImage),
		"backupClientImage":   property.New(backupImage),
	}, false)
	require.NoError(t, err)
	children := brokerConstructChildren(t, m)
	bootstrap := renderedContainerOf(t, children, "agent-secrets-db-bootstrap-task", "agent-secrets-db-bootstrap")
	dump := renderedContainerOf(t, children, "agent-secrets-backup-task", "agent-secrets-backup-dump")
	require.Equal(t, bootstrapImage, bootstrap.Image)
	require.Equal(t, backupImage, dump.Image, "pg_dump must support the server's PostgreSQL major")
}

func TestSecretsBrokerKeepsTheDefaultDumpWithAPinnedBootstrapOverride(t *testing.T) {
	defaults, err := runDefaultBroker(t, certificateBrokerArgs())
	require.NoError(t, err)
	defaultDump := renderedContainerOf(t, defaults, "agent-secrets-backup-task", "agent-secrets-backup-dump")
	args := certificateBrokerArgs()
	args.DatabaseClientImage = "example.registry/broker-bootstrap:psql-only@sha256:" + strings.Repeat("b", 64)
	children, err := runDefaultBroker(t, args)
	require.NoError(t, err)
	bootstrap := renderedContainerOf(t, children, "agent-secrets-db-bootstrap-task", "agent-secrets-db-bootstrap")
	dump := renderedContainerOf(t, children, "agent-secrets-backup-task", "agent-secrets-backup-dump")
	require.Equal(t, args.DatabaseClientImage, bootstrap.Image)
	require.Equal(t, defaultDump.Image, dump.Image, "a psql-only bootstrap image cannot run pg_dump")
}

func TestSecretsBrokerRefusesAnUnpinnedBackupClient(t *testing.T) {
	for _, image := range []string{"postgres:18.1-alpine", "postgres:18.1-alpine@sha256:abcd"} {
		t.Run(image, func(t *testing.T) {
			m, _, err := constructBroker(t, map[string]property.Value{"backupClientImage": property.New(image)}, false)
			require.ErrorContains(t, err, "backupClientImage must be pinned by digest")
			require.Empty(t, m.Registrations())
		})
	}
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

type brokerScrape struct {
	metrics string
	ready   bool
}

type brokerMetricReport struct {
	namespace  string
	dimensions map[string]string
	samples    map[string]float64
}

func scrapeBrokerMetrics(t *testing.T, watch renderedContainer, scrapes []brokerScrape) []brokerMetricReport {
	t.Helper()
	var count atomic.Int32
	metrics := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metrics" {
			t.Errorf("unexpected scrape path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		i := int(count.Add(1)) - 1
		if i >= len(scrapes) || scrapes[i].metrics == "" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, scrapes[i].metrics)
	}))
	defer metrics.Close()
	var probe atomic.Int32
	ready := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Errorf("unexpected readiness path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if i := int(probe.Add(1)) - 1; i >= len(scrapes) || !scrapes[i].ready {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer ready.Close()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sleep"), []byte(`#!/bin/sh
remaining=$(cat "$BROKER_METRICS_TEST_COUNT")
[ "$remaining" -gt 1 ] || exit 9
printf '%s' "$((remaining - 1))" > "$BROKER_METRICS_TEST_COUNT"
`), 0700))
	counter := filepath.Join(dir, "count")
	require.NoError(t, os.WriteFile(counter, []byte(strconv.Itoa(len(scrapes))), 0600))
	env := watch.env()
	env["BROKER_METRICS_URL"] = metrics.URL + "/metrics"
	env["BROKER_READINESS_URL"] = ready.URL + "/healthz"
	env["BROKER_METRICS_TEST_COUNT"] = counter
	env["PATH"] = dir + ":" + os.Getenv("PATH")
	cmd := exec.CommandContext(t.Context(), watch.EntryPoint[0], append(slices.Clone(watch.EntryPoint[1:]), watch.Command...)...)
	for name, value := range env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	out, runErr := cmd.Output()
	var exit *exec.ExitError
	require.ErrorAs(t, runErr, &exit, "%s", out)
	require.Equal(t, 9, exit.ExitCode(), "%s: %s", out, exit.Stderr)
	require.Equal(t, len(scrapes), int(count.Load()))
	require.Equal(t, len(scrapes), int(probe.Load()))
	require.NotContains(t, string(out), "private-fixture")
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	require.Len(t, lines, len(scrapes))
	reports := make([]brokerMetricReport, 0, len(lines))
	for _, line := range lines {
		var event map[string]json.RawMessage
		require.NoError(t, json.Unmarshal([]byte(line), &event))
		var emf struct {
			CloudWatchMetrics []struct {
				Namespace  string
				Dimensions [][]string
				Metrics    []struct{ Name string }
			}
		}
		require.NoError(t, json.Unmarshal(event["_aws"], &emf))
		require.Len(t, emf.CloudWatchMetrics, 1)
		directive := emf.CloudWatchMetrics[0]
		require.Len(t, directive.Dimensions, 1)
		report := brokerMetricReport{directive.Namespace, make(map[string]string), make(map[string]float64)}
		for _, name := range directive.Dimensions[0] {
			var value string
			require.NoError(t, json.Unmarshal(event[name], &value))
			report.dimensions[name] = value
		}
		for _, metric := range directive.Metrics {
			require.NotContains(t, report.samples, metric.Name)
			var value *float64
			require.NoError(t, json.Unmarshal(event[metric.Name], &value), "EMF sample %s", metric.Name)
			require.NotNil(t, value, "EMF sample %s must be a number", metric.Name)
			report.samples[metric.Name] = *value
		}
		reports = append(reports, report)
	}
	return reports
}

func TestSecretsBrokerPrivatelyScrapesAndPublishesHealthMetrics(t *testing.T) {
	children, err := runDefaultBroker(t, certificateBrokerArgs())
	require.NoError(t, err)
	watch := renderedContainerOf(t, children, "agent-secrets-broker-task", "agent-secrets-broker-metrics")
	scrapes := []brokerScrape{
		{`broker_answers_total{outcome="refused",code="NOT_ALLOWED",caller_class="pod"} 12
broker_answers_total{outcome="failed",code="HTTP_500",caller_class="pod"} 8
broker_answers_total{port="edge",outcome="refused",code="BAD_TOKEN"} 15
broker_policy_age_seconds 42
broker_unservable_secrets{secret="private-fixture-name",owner="private-fixture-owner",reason="owner-tag-missing"} 1
`, true},
		{"", true},
		{`broker_answers_total{outcome="refused",code="NOT_ALLOWED",caller_class="pod"} 18
broker_answers_total{outcome="failed",code="HTTP_500",caller_class="pod"} 9
broker_answers_total{port="edge",outcome="refused",code="BAD_TOKEN"} 456
broker_policy_age_seconds 602
`, true},
		{`broker_answers_total{outcome="refused",code="NOT_ALLOWED",caller_class="pod"} 2
broker_answers_total{outcome="failed",code="HTTP_500",caller_class="pod"} 2
broker_policy_age_seconds NaN
`, false},
		{"# metrics server is up, without an age sample\n", false},
	}
	reports := scrapeBrokerMetrics(t, watch, scrapes)
	for i, want := range []map[string]float64{
		{"UnservableSecrets": 1, "RefusedRequests": 0, "FailedRequests": 0, "PendingRequests": 0, "PolicyFresh": 1, "BrokerReady": 1},
		{"BrokerReady": 1},
		{"UnservableSecrets": 0, "RefusedRequests": 6, "FailedRequests": 1, "PendingRequests": 0, "PolicyFresh": 0, "BrokerReady": 1},
		{"UnservableSecrets": 0, "RefusedRequests": 2, "FailedRequests": 2, "PendingRequests": 0, "PolicyFresh": 0, "BrokerReady": 0},
		{"BrokerReady": 0},
	} {
		require.Equal(t, "SecretsBroker/agent-secrets", reports[i].namespace)
		require.Equal(t, map[string]string{"Environment": "agent-secrets"}, reports[i].dimensions)
		require.Equal(t, want, reports[i].samples, "scrape %d", i+1)
	}
}

func TestSecretsBrokerSeparatesPendingFromRefusals(t *testing.T) {
	children, err := runDefaultBroker(t, certificateBrokerArgs())
	require.NoError(t, err)
	watch := renderedContainerOf(t, children, "agent-secrets-broker-task", "agent-secrets-broker-metrics")
	metrics := func(refused, pending, challenge, failed, edgePending int) string {
		return fmt.Sprintf(`broker_policy_age_seconds 30
broker_answers_total{outcome="refused",code="UNKNOWN_SECRET",caller_class="pod"} %d
broker_answers_total{outcome="refused",code="REQUEST_PENDING",caller_class="pod"} %d
broker_answers_total{outcome="refused",code="PROXY_CREDENTIAL_INVALID",caller_class="airlock"} %d
broker_answers_total{outcome="failed",code="DATABASE",caller_class="pod"} %d
broker_answers_total{outcome="refused",code="REQUEST_PENDING",port="edge",caller_class="pod"} %d
`, refused, pending, challenge, failed, edgePending)
	}
	const pendingMinimum = core.BrokerPendingRefusalMinimum
	reports := scrapeBrokerMetrics(t, watch, []brokerScrape{
		{metrics(200, 40, 30, 8, 100), true},
		{metrics(202, 40+pendingMinimum-1, 80, 9, 200), true},
		{metrics(202, 40+pendingMinimum, 180, 9, 300), true},
		{metrics(202, 40+pendingMinimum, 300, 9, 400), true},
	})
	require.Equal(t, float64(2), reports[1].samples["RefusedRequests"], "a proxy challenge and pending requests do not count as refusals")
	require.Equal(t, float64(1), reports[1].samples["FailedRequests"], "the database failure is counted separately")
	require.Contains(t, reports[1].samples, "PendingRequests")
	require.Equal(t, float64(pendingMinimum-1), reports[1].samples["PendingRequests"], "only private pending requests count")
	require.Equal(t, float64(1), reports[2].samples["PendingRequests"])
	require.Zero(t, reports[2].samples["RefusedRequests"], "further proxy challenges and pending requests cannot keep the refusal signal up")
	require.Zero(t, reports[3].samples["PendingRequests"], "a flat private counter has no new pending requests")

	pending := requireBrokerAlarm(t, children, "agent-secrets-pending-requests")
	const windowMinutes = int(core.BrokerPendingRefusalWindow / time.Minute)
	window := make([][]brokerMetricReport, windowMinutes+1)
	window[0] = []brokerMetricReport{reports[1]}
	window[windowMinutes-1] = []brokerMetricReport{reports[2]}
	window[windowMinutes] = []brokerMetricReport{reports[3]}
	require.False(t, brokerAlarmBreaches(t, pending, window[:windowMinutes-1]), "one below the minimum leaves the alarm clear")
	require.True(t, brokerAlarmBreaches(t, pending, window[:windowMinutes]), "the minimum within the window trips the dedicated alarm")
	require.False(t, brokerAlarmBreaches(t, pending, window), "the alarm clears after the pending requests age out")
	require.False(t, brokerAlarmBreaches(t, pending, make([][]brokerMetricReport, windowMinutes)), "silence does not indicate pending traffic")
}

func TestSecretsBrokerStaleReplicaAlarms(t *testing.T) {
	children, err := runDefaultBroker(t, certificateBrokerArgs())
	require.NoError(t, err)
	watch := renderedContainerOf(t, children, "agent-secrets-broker-task", "agent-secrets-broker-metrics")

	fresh := brokerScrape{"broker_policy_age_seconds 299\n", true}
	freshReplica := scrapeBrokerMetrics(t, watch, slices.Repeat([]brokerScrape{fresh}, 9))
	reloadingReplica := scrapeBrokerMetrics(t, watch, []brokerScrape{
		fresh, fresh, {"broker_policy_age_seconds 599\n", true},
		{"broker_policy_age_seconds 600\n", true},
		{"broker_policy_age_seconds 601\n", true},
		{"broker_policy_age_seconds 602\n", true},
		fresh,
		{"# policy age unavailable\n", true},
		{"broker_policy_age_seconds NaN\n", true},
	})
	stale := requireBrokerAlarm(t, children, "agent-secrets-stale-policy")
	minutes := make([][]brokerMetricReport, len(freshReplica))
	for i := range minutes {
		minutes[i] = []brokerMetricReport{freshReplica[i], reloadingReplica[i]}
	}
	for _, step := range []struct {
		name  string
		last  int
		alarm bool
	}{
		{"both fresh", 2, false},
		{"one stale minute", 3, false},
		{"two stale minutes", 4, false},
		{"three stale minutes beside a healthy replica", 5, true},
		{"policy recovered", 6, false},
	} {
		t.Run(step.name, func(t *testing.T) {
			require.Equal(t, step.alarm, brokerAlarmBreaches(t, stale, minutes[:step.last+1]))
		})
	}

	t.Run("a reporting replica with an unknown revision", func(t *testing.T) {
		unknown := []brokerMetricReport{freshReplica[8], reloadingReplica[8]}
		require.True(t, brokerAlarmBreaches(t, stale, slices.Repeat([][]brokerMetricReport{unknown}, 5)))
	})
	t.Run("policy samples are absent after extended silence", func(t *testing.T) {
		absent := []brokerMetricReport{reloadingReplica[7]}
		require.True(t, brokerAlarmBreaches(t, stale, slices.Repeat([][]brokerMetricReport{absent}, 10)))
		ready := requireBrokerAlarm(t, children, "agent-secrets-broker-unavailable")
		require.False(t, brokerAlarmBreaches(t, ready, slices.Repeat([][]brokerMetricReport{absent}, 10)))
	})
}

func TestSecretsBrokerRequestAndReadinessAlarms(t *testing.T) {
	const topic = "arn:aws:sns:us-west-2:123456789012:trial-notices"
	args := certificateBrokerArgs()
	replicas := 2
	args.Replicas = &replicas
	args.MetricNamespace = "trial/broker-observations"
	args.Environment = "isolated-test"
	args.AlarmTopicArn = pulumi.String(topic)
	children, err := runDefaultBroker(t, args)
	require.NoError(t, err)
	watch := renderedContainerOf(t, children, "agent-secrets-broker-task", "agent-secrets-broker-metrics")
	metrics := func(refused, failed, edge, unservable int) string {
		return fmt.Sprintf(`broker_policy_age_seconds 299
broker_answers_total{outcome="refused",code="NOT_ALLOWED",caller_class="pod"} %d
broker_answers_total{outcome="failed",code="HTTP_500",caller_class="pod"} %d
broker_answers_total{port="edge",outcome="refused",code="BAD_TOKEN"} %d
%s`, refused, failed, edge, brokerUnservableSamples(unservable))
	}
	replicaA := scrapeBrokerMetrics(t, watch, []brokerScrape{
		{metrics(12, 8, 100, 0), true},
		{metrics(13, 8, 200, core.BrokerUnservableMinimum), true},
		{metrics(15, 9, 300, 0), true},
		{metrics(18, 9, 400, 0), false},
		{metrics(21, 9, 500, 0), false},
		{metrics(24, 9, 600, 0), false},
		{metrics(24, 9, 700, 0), false},
		{metrics(24, 9, 800, 0), false},
		{metrics(24, 9, 900, 0), false},
		{metrics(24, 9, 1000, 0), true},
	})
	replicaB := scrapeBrokerMetrics(t, watch, []brokerScrape{
		{metrics(8, 0, 1, 0), true},
		{metrics(9, 0, 1, 0), true},
		{metrics(10, 0, 1, 0), true},
		{metrics(12, 0, 1, 0), true},
		{metrics(14, 0, 1, 0), true},
		{metrics(16, 0, 1, 0), true},
		{metrics(16, 0, 1, 0), false},
		{metrics(16, 0, 1, 0), false},
		{metrics(16, 0, 1, 0), false},
		{metrics(16, 0, 1, 0), false},
	})
	const unservableWindow = int(core.BrokerUnservableWindow / time.Minute)
	minutes := make([][]brokerMetricReport, max(len(replicaA), unservableWindow+2))
	for i := range minutes {
		scrape := min(i, len(replicaA)-1)
		minutes[i] = []brokerMetricReport{replicaA[scrape], replicaB[scrape]}
	}
	for _, scenario := range []struct {
		name       string
		noAlarm    int
		firstAlarm int
		recovered  int
		absent     bool
	}{
		{"broker-unavailable", 7, 8, 9, true},
		{"unservable-secrets", 0, 1, unservableWindow + 1, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			alarm := requireBrokerAlarm(t, children, "agent-secrets-"+scenario.name)
			before := brokerAlarmBreaches(t, alarm, minutes[:scenario.noAlarm+1])
			opened := brokerAlarmBreaches(t, alarm, minutes[:scenario.firstAlarm+1])
			recovered := brokerAlarmBreaches(t, alarm, minutes[:scenario.recovered+1])
			requireBrokerAlarmIncident(t, alarm, topic, before, opened, recovered)
			require.Equal(t, scenario.absent, brokerAlarmBreaches(t, alarm, make([][]brokerMetricReport, 10)), "no observations")
		})
	}
	readiness := requireBrokerAlarm(t, children, "agent-secrets-broker-unavailable")
	require.False(t, brokerAlarmBreaches(t, readiness, minutes[:6]), "one ready target still serves requests")
	require.False(t, brokerAlarmBreaches(t, readiness, minutes[:3]), "a private 5xx can occur while both replicas remain ready")
}

func TestSecretsBrokerRequestAlarmBoundaries(t *testing.T) {
	const topic = "arn:aws:sns:us-west-2:123456789012:trial-notices"
	const noiseCount = max(core.BrokerRefusalMinimum, core.BrokerPendingRefusalMinimum, core.BrokerFailedAnswerMinimum) + 1
	for _, mode := range []struct {
		name, failureAlarm string
	}{
		{"load-balanced", "broker-failed-answers"},
		{"tailnet", "broker-5xx"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			args := certificateBrokerArgs()
			if mode.name == "tailnet" {
				args = minimalBrokerArgs()
			}
			args.AlarmTopicArn = pulumi.String(topic)
			children, err := runDefaultBroker(t, args)
			require.NoError(t, err)
			watch := renderedContainerOf(t, children, "agent-secrets-broker-task", "agent-secrets-broker-metrics")
			rules := []struct {
				name, part, outcome, firstCode, secondCode string
				window                                     time.Duration
				minimum                                    int
			}{
				{"refusals", "refusal-rate", "refused", "UNKNOWN_SECRET", "NOT_ALLOWED", core.BrokerRefusalWindow, core.BrokerRefusalMinimum},
				{"pending", "pending-requests", "refused", "REQUEST_PENDING", "REQUEST_PENDING", core.BrokerPendingRefusalWindow, core.BrokerPendingRefusalMinimum},
				{"failures", mode.failureAlarm, "failed", "HTTP_503", "HTTP_500", core.BrokerFailedAnswerWindow, core.BrokerFailedAnswerMinimum},
			}
			for _, rule := range rules {
				t.Run(rule.name, func(t *testing.T) {
					alarm := requireBrokerAlarm(t, children, "agent-secrets-"+rule.part)
					windowMinutes := int(rule.window / time.Minute)
					for _, boundary := range []struct {
						name   string
						count  int
						alerts bool
					}{
						{"low", rule.minimum - 1, false},
						{"equal", rule.minimum, true},
						{"high", rule.minimum + 1, true},
					} {
						t.Run(boundary.name, func(t *testing.T) {
							scrape := func(code string, count, otherCount int) brokerScrape {
								var metrics strings.Builder
								fmt.Fprintf(&metrics, `broker_policy_age_seconds 30
broker_answers_total{outcome=%q,code=%q,caller_class="pod"} %d
broker_answers_total{outcome=%q,code=%q,caller_class="public",port="edge"} %d
broker_answers_total{outcome="refused",code="PROXY_CREDENTIAL_INVALID",caller_class="airlock"} %d
broker_answers_total{outcome="cancelled",code="HTTP_503",caller_class="pod"} %d
`, rule.outcome, code, count, rule.outcome, code, otherCount, otherCount, otherCount)
								for _, other := range rules {
									if other.name != rule.name {
										fmt.Fprintf(&metrics, "broker_answers_total{outcome=%q,code=%q,caller_class=\"pod\"} %d\n", other.outcome, other.firstCode, otherCount)
									}
								}
								return brokerScrape{metrics.String(), true}
							}
							replica := func(code string, count int) []brokerMetricReport {
								after := scrape(code, 100+count, noiseCount)
								return scrapeBrokerMetrics(t, watch, []brokerScrape{scrape(code, 100, 0), after, after})
							}
							a := replica(rule.firstCode, boundary.count/2)
							b := replica(rule.secondCode, boundary.count-boundary.count/2)
							quiet := []brokerMetricReport{a[2], b[2]}
							minutes := slices.Repeat([][]brokerMetricReport{quiet}, windowMinutes+2)
							minutes[0] = []brokerMetricReport{a[0], b[0]}
							minutes[1] = []brokerMetricReport{a[1], b[1]}
							before := brokerAlarmBreaches(t, alarm, minutes[:1])
							opened := brokerAlarmBreaches(t, alarm, minutes[:2])
							recovered := brokerAlarmBreaches(t, alarm, minutes)
							require.False(t, before, "first scrapes establish a baseline")
							require.Equal(t, boundary.alerts, opened, "sum the new answers from both replicas")
							require.Equal(t, boundary.alerts, brokerAlarmBreaches(t, alarm, minutes[:windowMinutes+1]), "the observation remains in its window")
							require.False(t, recovered, "the observation aged out")
							if boundary.alerts {
								requireBrokerAlarmIncident(t, alarm, topic, before, opened, recovered)
							}
						})
					}
					require.False(t, brokerAlarmBreaches(t, alarm, make([][]brokerMetricReport, windowMinutes+1)), "silence cannot report new answers")
				})
			}
			if mode.name == "load-balanced" {
				alb := requireBrokerAlarm(t, children, "agent-secrets-broker-5xx")
				targetResponses := [][]brokerMetricReport{{{
					namespace: "AWS/ApplicationELB",
					dimensions: map[string]string{
						"TargetGroup":  "targetgroup/agent-secrets-broker-target-group/test",
						"LoadBalancer": "app/agent-secrets-broker-alb/test",
					},
					samples: map[string]float64{"HTTPCode_Target_5XX_Count": 1},
				}}}
				require.True(t, brokerAlarmBreaches(t, alb, targetResponses), "the load balancer reports a target response")
				require.False(t, brokerAlarmBreaches(t, requireBrokerAlarm(t, children, "agent-secrets-broker-failed-answers"), targetResponses),
					"a target response alone cannot establish a failed private broker answer")
			}
		})
	}
}

func TestSecretsBrokerUnservableAlarmBoundaries(t *testing.T) {
	children, err := runDefaultBroker(t, certificateBrokerArgs())
	require.NoError(t, err)
	watch := renderedContainerOf(t, children, "agent-secrets-broker-task", "agent-secrets-broker-metrics")
	alarm := requireBrokerAlarm(t, children, "agent-secrets-unservable-secrets")
	const windowMinutes = int(core.BrokerUnservableWindow / time.Minute)
	const minimum = core.BrokerUnservableMinimum
	for _, row := range []struct {
		name   string
		count  int
		alerts bool
	}{
		{"low", minimum - 1, false},
		{"equal", minimum, true},
		{"high", minimum + 1, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const healthy = "broker_policy_age_seconds 30\n"
			body := healthy + brokerUnservableSamples(row.count)
			reports := scrapeBrokerMetrics(t, watch, []brokerScrape{{healthy, true}, {body, true}, {healthy, true}})
			minutes := slices.Repeat([][]brokerMetricReport{{reports[2]}}, windowMinutes+1)
			minutes[0] = []brokerMetricReport{reports[0], reports[1]}
			require.False(t, brokerAlarmBreaches(t, alarm, [][]brokerMetricReport{{reports[0]}}))
			require.Equal(t, row.alerts, brokerAlarmBreaches(t, alarm, minutes[:1]))
			require.Equal(t, row.alerts, brokerAlarmBreaches(t, alarm, minutes[:windowMinutes]), "the observation remains in its window")
			require.False(t, brokerAlarmBreaches(t, alarm, minutes), "the observation aged out")
			require.False(t, brokerAlarmBreaches(t, alarm, make([][]brokerMetricReport, windowMinutes)), "silence does not report an unservable secret")
		})
	}
}

func brokerUnservableSamples(count int) string {
	var samples strings.Builder
	for i := range count {
		fmt.Fprintf(&samples, "broker_unservable_secrets{secret=\"private-fixture-%d\",reason=\"owner-tag-missing\",owner=\"\"} 1\n", i)
	}
	return samples.String()
}

func TestSecretsBrokerOutboundRoleTokenAlarm(t *testing.T) {
	const name = "agent-secrets-outbound-role-token-stale"
	const topic = "arn:aws:sns:us-west-2:123456789012:token-notices"
	args := certificateBrokerArgs()
	args.MetricNamespace = "trial/outbound"
	args.Environment = "isolated-test"
	args.AlarmTopicArn = pulumi.String(topic)
	children, err := runDefaultBroker(t, args)
	require.NoError(t, err)
	for _, child := range children {
		if child.Type == "aws:cloudwatch/metricAlarm:MetricAlarm" && child.Inputs["metricName"].IsString() {
			require.NotEqual(t, "RoleTokenFresh", child.Inputs["metricName"].StringValue(), "a broker without a sender cannot observe role tokens")
		}
	}
	require.NotContains(t, children, name)

	args.ProjectAccessUrl = pulumi.String("https://dispatch.example.com")
	args.ProjectAccessAudience = "dispatch-project-check"
	listener := *args
	listener.ProjectAccessUrl, listener.ProjectAccessAudience = nil, ""
	listener.EnvoyUrl = pulumi.String("https://listener.example.com")
	listener.EnvoyAudience = "listener-notices"
	listenerChildren, err := runDefaultBroker(t, &listener)
	require.NoError(t, err)
	requireBrokerAlarm(t, listenerChildren, name)

	children, err = runDefaultBroker(t, args)
	require.NoError(t, err)
	alarm := requireBrokerAlarm(t, children, name)

	dimensions := map[string]string{"Environment": "isolated-test"}
	const namespace = "trial/outbound"
	fresh := brokerMetricReport{namespace, dimensions, map[string]float64{"RoleTokenFresh": 1}}
	stale := brokerMetricReport{namespace, dimensions, map[string]float64{"RoleTokenFresh": 0}}
	foreign := brokerMetricReport{namespace, map[string]string{"Environment": "outside"}, stale.samples}
	minutes := [][]brokerMetricReport{{fresh, fresh, foreign}, {fresh, fresh, foreign}, {fresh, fresh, foreign}}
	before := brokerAlarmBreaches(t, alarm, minutes)
	for range 3 {
		minutes = append(minutes, []brokerMetricReport{fresh, stale})
	}
	require.False(t, brokerAlarmBreaches(t, alarm, minutes[:5]), "two stale minutes")
	opened := brokerAlarmBreaches(t, alarm, minutes)
	minutes = append(minutes, []brokerMetricReport{fresh, fresh})
	recovered := brokerAlarmBreaches(t, alarm, minutes)
	requireBrokerAlarmIncident(t, alarm, topic, before, opened, recovered)
	require.True(t, brokerAlarmBreaches(t, alarm, make([][]brokerMetricReport, 10)), "configured senders have stopped reporting")
}

func requireBrokerAlarmIncident(t *testing.T, alarm resource.PropertyMap, topic string, before, opened, recovered bool) {
	t.Helper()
	require.False(t, before, "before the incident")
	require.True(t, opened, "during the incident")
	require.False(t, recovered, "after recovery")
	require.Equal(t, []string{topic}, brokerAlarmDeliveries(alarm, before, opened))
	require.Equal(t, []string{topic}, brokerAlarmDeliveries(alarm, opened, recovered))
	require.Empty(t, brokerAlarmDeliveries(alarm, opened, opened))
}

func brokerAlarmDeliveries(alarm resource.PropertyMap, before, after bool) []string {
	if enabled := alarm["actionsEnabled"]; before == after || enabled.IsBool() && !enabled.BoolValue() {
		return nil
	}
	action := resource.PropertyKey("okActions")
	if after {
		action = "alarmActions"
	}
	var topics []string
	if destinations := alarm[action]; destinations.IsArray() {
		for _, destination := range destinations.ArrayValue() {
			topics = append(topics, destination.StringValue())
		}
	}
	return topics
}

func requireBrokerAlarm(t *testing.T, children map[string]pulumitest.Registration, name string) resource.PropertyMap {
	t.Helper()
	alarm, ok := children[name]
	require.True(t, ok, "alarm %s is registered", name)
	require.Equal(t, "aws:cloudwatch/metricAlarm:MetricAlarm", alarm.Type, name)
	return alarm.Inputs
}

func brokerAlarmBreaches(t *testing.T, alarm resource.PropertyMap, minutes [][]brokerMetricReport) bool {
	t.Helper()
	name := alarm["metricName"].StringValue()
	namespace := alarm["namespace"].StringValue()
	dimensions := map[string]string{}
	if value := alarm["dimensions"]; value.IsObject() {
		for key, value := range value.ObjectValue() {
			dimensions[string(key)] = value.StringValue()
		}
	}
	period := int(alarm["period"].NumberValue())
	require.Positive(t, period)
	require.NotEmpty(t, minutes)
	evaluations := int(alarm["evaluationPeriods"].NumberValue())
	require.Positive(t, evaluations)
	toAlarm := evaluations
	if value := alarm["datapointsToAlarm"]; value.IsNumber() {
		toAlarm = int(value.NumberValue())
	}
	points := make(map[int][]float64)
	lastMinute := len(minutes) - 1
	for i, reports := range minutes {
		for _, report := range reports {
			if sample, ok := report.samples[name]; ok && report.namespace == namespace && maps.Equal(report.dimensions, dimensions) {
				bucket := (lastMinute - i) * 60 / period
				points[bucket] = append(points[bucket], sample)
			}
		}
	}

	breaches := 0
	for bucket := 0; bucket <= lastMinute*60/period && bucket < evaluations; bucket++ {
		samples := points[bucket]
		if len(samples) == 0 {
			switch alarm["treatMissingData"].StringValue() {
			case "breaching":
				breaches++
			case "notBreaching":
			default:
				t.Fatalf("unsupported missing-data policy for %s", name)
			}
			continue
		}
		var value float64
		switch alarm["statistic"].StringValue() {
		case "Minimum":
			value = slices.Min(samples)
		case "Maximum":
			value = slices.Max(samples)
		case "Sum":
			for _, sample := range samples {
				value += sample
			}
		default:
			t.Fatalf("unsupported statistic for %s", name)
		}
		threshold := alarm["threshold"].NumberValue()
		switch alarm["comparisonOperator"].StringValue() {
		case "LessThanThreshold":
			if value < threshold {
				breaches++
			}
		case "GreaterThanOrEqualToThreshold":
			if value >= threshold {
				breaches++
			}
		case "GreaterThanThreshold":
			if value > threshold {
				breaches++
			}
		default:
			t.Fatalf("unsupported comparison for %s", name)
		}
	}
	return breaches >= toAlarm
}
