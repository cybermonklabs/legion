package gcp_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/stretchr/testify/require"
)

func googleBrokerBackupFilterAccepts(t *testing.T, filter, project, instance string, statuses ...string) {
	t.Helper()
	match := func(record map[string]string) bool {
		for _, clause := range strings.Split(filter, " AND ") {
			field, expr, ok := strings.Cut(clause, "=")
			require.True(t, ok, clause)
			var matched bool
			for _, literal := range strings.Split(strings.Trim(expr, "()"), " OR ") {
				value, err := strconv.Unquote(literal)
				require.NoError(t, err)
				matched = matched || record[field] == value
			}
			if !matched {
				return false
			}
		}
		return true
	}
	for _, status := range statuses {
		record := map[string]string{
			"logName":       "projects/" + project + "/logs/cloudaudit.googleapis.com%2Fsystem_event",
			"resource.type": "cloudsql_database", "protoPayload.methodName": "cloudsql.instances.automatedBackup",
			"protoPayload.resourceName": "projects/" + project + "/instances/" + instance, "protoPayload.metadata.windowStatus": status,
		}
		require.True(t, match(record), "the scheduled %s log contributes to the metric", status)
		for field, wrong := range map[string]string{
			"resource.type": "gce_instance", "protoPayload.methodName": "cloudsql.instances.onDemandBackup",
			"protoPayload.resourceName": record["protoPayload.resourceName"] + "-foreign", "protoPayload.metadata.windowStatus": "STATUS_ATTEMPT_FAILED",
		} {
			original := record[field]
			record[field] = wrong
			require.False(t, match(record), "changing %s must exclude a log", field)
			record[field] = original
		}
	}
}

func TestGoogleSecretsBrokerPolicyAlertEvaluatesActualPromQL(t *testing.T) {
	promtool := googleBrokerPromtool(t)
	m, _, err := constructGoogleBroker(t, googleBrokerInputs())
	require.NoError(t, err)
	policy := m.Named(t, "gcp:monitoring/alertPolicy:AlertPolicy", "sample-broker-alert-policy-age")
	condition := normalizedProperty(policy.Inputs["conditions"]).([]any)[0].(map[string]any)["conditionPrometheusQueryLanguage"].(map[string]any)
	query, duration := condition["query"].(string), condition["duration"].(string)
	var cases strings.Builder
	cases.WriteString("rule_files: [rules.yml]\nevaluation_interval: 30s\ntests:\n")
	for _, scenario := range []struct {
		second  string
		foreign bool
		alerts  bool
	}{
		{"599", false, false},
		{"600", false, true},
		{"NaN", false, true},
		{"900", true, false},
	} {
		secondJob := "sample-broker-pod-monitoring"
		if scenario.foreign {
			secondJob += "-foreign"
		}
		cases.WriteString("- interval: 30s\n  input_series:\n")
		for i, pair := range [][2]string{{"sample-broker-pod-monitoring", "30"}, {secondJob, scenario.second}} {
			fmt.Fprintf(&cases, "  - series: 'broker_policy_age_seconds{project_id=\"sample-secrets\",location=\"us-central1\",cluster=\"sample-cluster\",namespace=\"sample-tenant\",job=\"%s\",pod=\"replica-%d\"}'\n    values: '%s %s %s %s'\n", pair[0], i, pair[1], pair[1], pair[1], pair[1])
		}
		cases.WriteString("  alert_rule_test:\n  - eval_time: 90s\n    alertname: StalePolicy\n    exp_alerts:")
		if scenario.alerts {
			cases.WriteString("\n    - exp_labels: {}\n      exp_annotations: {}\n")
		} else {
			cases.WriteString(" []\n")
		}
	}
	runGoogleBrokerPromtool(t, promtool, "StalePolicy", query, duration, cases.String())
}

func TestGoogleSecretsBrokerAnswerAlertsEvaluateActualPromQL(t *testing.T) {
	promtool := googleBrokerPromtool(t)
	m, _, err := constructGoogleBroker(t, googleBrokerInputs())
	require.NoError(t, err)
	const scrapeInterval = 30 * time.Second
	const increaseAt = 2 * time.Minute
	const noiseCount = max(core.BrokerRefusalMinimum, core.BrokerPendingRefusalMinimum, core.BrokerFailedAnswerMinimum) + 1
	rules := []struct {
		suffix, alert, outcome, firstCode, secondCode string
		window                                        time.Duration
		minimum                                       int
	}{
		{"refusals", "GeneralRefusal", "refused", "UNKNOWN_SECRET", "NOT_ALLOWED", core.BrokerRefusalWindow, core.BrokerRefusalMinimum},
		{"pending", "PendingRequests", "refused", "REQUEST_PENDING", "REQUEST_PENDING", core.BrokerPendingRefusalWindow, core.BrokerPendingRefusalMinimum},
		{"server-errors", "FailedRequests", "failed", "HTTP_503", "HTTP_500", core.BrokerFailedAnswerWindow, core.BrokerFailedAnswerMinimum},
	}
	for _, rule := range rules {
		t.Run(rule.suffix, func(t *testing.T) {
			policy := m.Named(t, "gcp:monitoring/alertPolicy:AlertPolicy", "sample-broker-alert-"+rule.suffix)
			condition := normalizedProperty(policy.Inputs["conditions"]).([]any)[0].(map[string]any)["conditionPrometheusQueryLanguage"].(map[string]any)
			repeats := int(rule.window / scrapeInterval)
			stableAge := fmt.Sprintf("30+0x%d", int(increaseAt/scrapeInterval)+repeats)
			ageAfterIncrease := fmt.Sprintf("30+0x%d", repeats)
			expiresAt := increaseAt + rule.window
			for _, scenario := range []struct {
				name   string
				count  int
				start  string
				before int
				age    string
				alerts bool
			}{
				{"low", rule.minimum - 1, "100+0x3", 100, stableAge, false},
				{"equal", rule.minimum, "100+0x3", 100, stableAge, true},
				{"high", rule.minimum + 1, "100+0x3", 100, stableAge, true},
				{"new-label", rule.minimum, "_ _ _ _", 0, stableAge, true},
				{"new-replica", rule.minimum + 1, "_ _ _ _", 100, "_ _ _ _ " + ageAfterIncrease, false},
				{"reset", rule.minimum, "100+0x3", 0, stableAge, true},
				{"missing-scrapes-low", rule.minimum - 1, "100 _ _ _", 100, "30 _ _ _ " + ageAfterIncrease, false},
				{"missing-scrapes-equal", rule.minimum, "100 _ _ _", 100, "30 _ _ _ " + ageAfterIncrease, true},
			} {
				t.Run(scenario.name, func(t *testing.T) {
					var cases strings.Builder
					cases.WriteString("rule_files: [rules.yml]\nevaluation_interval: 30s\ntests:\n- interval: 30s\n  input_series:\n")
					answer := func(instance, job, outcome, code, port, values string) {
						fmt.Fprintf(&cases, "  - series: 'broker_answers_total{%s,job=%q,instance=%q,outcome=%q,code=%q,caller_class=\"pod\"%s}'\n    values: '%s'\n",
							brokerPromtoolScope, job, instance, outcome, code, port, values)
					}
					const job = "sample-broker-pod-monitoring"
					fmt.Fprintf(&cases, "  - series: 'broker_policy_age_seconds{%s,job=%q,instance=\"other-replica:metrics\"}'\n    values: '%s'\n",
						brokerPromtoolScope, job, stableAge)
					for i, code := range []string{rule.firstCode, rule.secondCode} {
						instance := fmt.Sprintf("replica-%d:metrics", i)
						fmt.Fprintf(&cases, "  - series: 'broker_policy_age_seconds{%s,job=%q,instance=%q}'\n    values: '%s'\n",
							brokerPromtoolScope, job, instance, scenario.age)
						count := (scenario.count + i) / 2
						answer(instance, job, rule.outcome, code, "", fmt.Sprintf("%s %d+0x%d", scenario.start, scenario.before+count, repeats))
					}
					otherValues := fmt.Sprintf("100+0x3 %d+0x%d", 100+noiseCount, repeats)
					answer("replica-0:metrics", job, rule.outcome, rule.firstCode, `,port="edge"`, otherValues)
					answer("replica-0:metrics", job, "refused", "PROXY_CREDENTIAL_INVALID", "", otherValues)
					answer("replica-0:metrics", job, "cancelled", "HTTP_503", "", otherValues)
					answer("replica-0:metrics", job+"-foreign", rule.outcome, rule.firstCode, "", otherValues)
					for _, other := range rules {
						if other.suffix != rule.suffix {
							answer("replica-0:metrics", job, other.outcome, other.firstCode, "", otherValues)
						}
					}
					cases.WriteString("  alert_rule_test:\n")
					googleBrokerAlertExpectation(&cases, rule.alert, (increaseAt - scrapeInterval).String(), false)
					googleBrokerAlertExpectation(&cases, rule.alert, increaseAt.String(), scenario.alerts)
					googleBrokerAlertExpectation(&cases, rule.alert, (expiresAt - scrapeInterval).String(), scenario.alerts)
					googleBrokerAlertExpectation(&cases, rule.alert, expiresAt.String(), false)
					runGoogleBrokerPromtool(t, promtool, rule.alert, condition["query"].(string), condition["duration"].(string), cases.String())
				})
			}
			t.Run("no-observations", func(t *testing.T) {
				var cases strings.Builder
				cases.WriteString("rule_files: [rules.yml]\nevaluation_interval: 30s\ntests:\n- interval: 30s\n  input_series: []\n  alert_rule_test:\n")
				googleBrokerAlertExpectation(&cases, rule.alert, expiresAt.String(), false)
				runGoogleBrokerPromtool(t, promtool, rule.alert, condition["query"].(string), condition["duration"].(string), cases.String())
			})
		})
	}
}

const brokerPromtoolScope = `project_id="sample-secrets",location="us-central1",cluster="sample-cluster",namespace="sample-tenant"`

func googleBrokerAlertExpectation(cases *strings.Builder, alert, at string, fires bool) {
	fmt.Fprintf(cases, "  - eval_time: %s\n    alertname: %s\n    exp_alerts:", at, alert)
	if fires {
		cases.WriteString("\n    - exp_labels: {}\n      exp_annotations: {}\n")
	} else {
		cases.WriteString(" []\n")
	}
}

func TestGoogleSecretsBrokerUnservableAlertEvaluatesActualPromQL(t *testing.T) {
	promtool := googleBrokerPromtool(t)
	m, _, err := constructGoogleBroker(t, googleBrokerInputs())
	require.NoError(t, err)
	policy := m.Named(t, "gcp:monitoring/alertPolicy:AlertPolicy", "sample-broker-alert-unservable")
	condition := normalizedProperty(policy.Inputs["conditions"]).([]any)[0].(map[string]any)["conditionPrometheusQueryLanguage"].(map[string]any)
	query, duration := condition["query"].(string), condition["duration"].(string)
	const scrapeInterval = 30 * time.Second
	const observedAt = time.Minute
	const expiresAt = observedAt + core.BrokerUnservableWindow
	const minimum = core.BrokerUnservableMinimum

	type series struct {
		instance, values string
		count            int
	}
	for _, row := range []struct {
		name               string
		series             []series
		peak               int
		alertsEarly, fires bool
	}{
		{"low", []series{
			{"replica-0", "_ _ 1 stale", minimum - 1},
			{"replica-0", "_ _ 0 stale", 1},
		}, minimum - 1, false, false},
		{"equal", []series{{"replica-0", "_ _ 1 stale", minimum}}, minimum, false, true},
		{"high", []series{{"replica-0", "_ _ 1 stale", minimum + 1}}, minimum + 1, false, true},
		{"split-replicas", []series{
			{"replica-0", "_ _ 1 stale", minimum},
			{"replica-1", "_ _ 1 stale", minimum},
		}, minimum, false, true},
		{"separate-scrapes", []series{
			{"replica-0", "_ 1 _ stale", minimum},
			{"replica-0", "_ _ 1 stale", minimum},
		}, minimum, true, true},
		{"one-series-above-one", []series{
			{"replica-0", "_ _ 1 stale", minimum - 1},
			{"replica-0", "_ _ 2 stale", 1},
		}, minimum, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var cases strings.Builder
			cases.WriteString("rule_files: [rules.yml]\nevaluation_interval: 30s\ntests:\n- interval: 30s\n  input_series:\n")
			for group, sample := range row.series {
				for i := range sample.count {
					fmt.Fprintf(&cases, "  - series: 'broker_unservable_secrets{%s,job=\"sample-broker-pod-monitoring\",instance=\"%s:metrics\",secret=\"example-%d-%d\",reason=\"owner-tag-missing\",owner=\"\"}'\n    values: '%s'\n",
						brokerPromtoolScope, sample.instance, group, i, sample.values)
				}
			}
			for i := range minimum {
				fmt.Fprintf(&cases, "  - series: 'broker_unservable_secrets{%s,job=\"sample-broker-pod-monitoring-foreign\",instance=\"replica-0:metrics\",secret=\"example-foreign-%d\",reason=\"owner-tag-missing\"}'\n    values: '1+0x%d'\n",
					brokerPromtoolScope, i, int(expiresAt/scrapeInterval))
			}
			cases.WriteString("  alert_rule_test:\n")
			const alert = "Unservable"
			googleBrokerAlertExpectation(&cases, alert, (observedAt - scrapeInterval).String(), row.alertsEarly)
			googleBrokerAlertExpectation(&cases, alert, observedAt.String(), row.fires)
			googleBrokerAlertExpectation(&cases, alert, (expiresAt - scrapeInterval).String(), row.fires)
			googleBrokerAlertExpectation(&cases, alert, expiresAt.String(), false)
			cases.WriteString("  promql_expr_test:\n")
			fmt.Fprintf(&cases, "  - expr: %s\n    eval_time: %s\n", strconv.Quote(query), observedAt)
			if row.fires {
				fmt.Fprintf(&cases, "    exp_samples:\n    - labels: '{}'\n      value: %d\n", row.peak)
			} else {
				cases.WriteString("    exp_samples: []\n")
			}
			fmt.Fprintf(&cases, "  - expr: %s\n    eval_time: %s\n    exp_samples: []\n", strconv.Quote(query), expiresAt)
			runGoogleBrokerPromtool(t, promtool, alert, query, duration, cases.String())
		})
	}
}

func TestGoogleSecretsBrokerBackupAlertEvaluatesActualPromQL(t *testing.T) {
	promtool := googleBrokerPromtool(t)
	inputs := googleBrokerInputs()
	database := inputs["database"].AsMap().AsMap()
	database["project"] = property.New("sample-database")
	database["backupStartTime"] = property.New("19:30")
	inputs["database"] = property.New(property.NewMap(database))
	m, _, err := constructGoogleBroker(t, inputs)
	require.NoError(t, err)
	policy := m.Named(t, "gcp:monitoring/alertPolicy:AlertPolicy", "sample-broker-alert-backup-missing")
	condition := normalizedProperty(policy.Inputs["conditions"]).([]any)[0].(map[string]any)["conditionPrometheusQueryLanguage"].(map[string]any)
	cases := `rule_files: [rules.yml]
evaluation_interval: 1m
tests:
- interval: 1m
  input_series: []
  alert_rule_test:
    - eval_time: 31m
      alertname: MissingBackup
      exp_alerts: []
`
	const metric = `{__name__="logging.googleapis.com/user/sample-broker-backup-probe-results",monitored_resource="k8s_container",project_id="sample-secrets",location="us-central1",cluster_name="sample-cluster",namespace_name="sample-tenant",result="%s"}`
	observations := func(result, values string) string {
		return fmt.Sprintf("    - series: '%s'\n      values: '%s'\n", fmt.Sprintf(metric, result), values)
	}
	cases += "- interval: 1m\n  input_series:\n"
	cases += observations("missing", strings.Repeat("_ ", 30)+"1")
	cases += observations("unknown", strings.Repeat("_ ", 35)+"1")
	cases += `  alert_rule_test:
    - eval_time: 31m
      alertname: MissingBackup
      exp_alerts:
        - exp_labels: {}
          exp_annotations: {}
    - eval_time: 36m
      alertname: MissingBackup
      exp_alerts: []
    - eval_time: 46m
      alertname: MissingBackup
      exp_alerts: []
`
	cases += "- interval: 1m\n  input_series:\n"
	cases += observations("missing", strings.Repeat("_ ", 30)+"1")
	cases += observations("ok", strings.Repeat("_ ", 35)+"1")
	cases += `  alert_rule_test:
    - eval_time: 36m
      alertname: MissingBackup
      exp_alerts: []
`
	runGoogleBrokerPromtool(t, promtool, "MissingBackup", condition["query"].(string), condition["duration"].(string), cases)

	policy = m.Named(t, "gcp:monitoring/alertPolicy:AlertPolicy", "sample-broker-alert-backup-probe-unavailable")
	condition = normalizedProperty(policy.Inputs["conditions"]).([]any)[0].(map[string]any)["conditionPrometheusQueryLanguage"].(map[string]any)
	cases = `rule_files: [rules.yml]
evaluation_interval: 1m
tests:
- interval: 1m
  input_series: []
  alert_rule_test:
    - eval_time: 9m
      alertname: BackupProbeUnavailable
      exp_alerts: []
    - eval_time: 31m
      alertname: BackupProbeUnavailable
      exp_alerts:
        - exp_labels: {}
          exp_annotations: {}
`
	cases += "- interval: 1m\n  input_series:\n"
	cases += observations("ok", strings.Repeat("_ ", 10)+"1")
	cases += observations("unknown", strings.Repeat("_ ", 15)+"1 _ _ _ _ 1 _ _ _ _ 1 _ _ _ _ 1")
	cases += observations("not_due", strings.Repeat("_ ", 45)+"1")
	cases += `  alert_rule_test:
    - eval_time: 25m
      alertname: BackupProbeUnavailable
      exp_alerts: []
    - eval_time: 36m
      alertname: BackupProbeUnavailable
      exp_alerts:
        - exp_labels: {}
          exp_annotations: {}
    - eval_time: 46m
      alertname: BackupProbeUnavailable
      exp_alerts: []
`
	runGoogleBrokerPromtool(t, promtool, "BackupProbeUnavailable", condition["query"].(string), condition["duration"].(string), cases)
}

func googleBrokerPromtool(t *testing.T) string {
	t.Helper()
	if runfile := os.Getenv("PROMTOOL_RUNFILE"); runfile != "" && runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
		if !filepath.IsAbs(runfile) {
			runfile = filepath.Join(os.Getenv("TEST_SRCDIR"), runfile)
		}
		promtool, err := exec.LookPath(runfile)
		require.NoError(t, err, "resolve declared promtool runfile")
		return promtool
	}
	promtool, err := exec.LookPath("promtool")
	if err != nil {
		t.Skip("run this test with Prometheus' promtool on PATH")
	}
	return promtool
}

func runGoogleBrokerPromtool(t *testing.T, promtool, alert, query, duration, cases string) {
	t.Helper()
	dir := t.TempDir()
	rules := fmt.Sprintf("groups:\n- name: broker\n  rules:\n  - alert: %s\n    expr: %s\n    for: %s\n", alert, strconv.Quote(query), strconv.Quote(duration))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "rules.yml"), []byte(rules), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "test.yml"), []byte(cases), 0o600))
	cmd := exec.CommandContext(t.Context(), promtool, "test", "rules", "test.yml")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}
