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

	"github.com/pulumi/pulumi/sdk/v3/go/property"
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
	for _, rule := range []struct {
		suffix string
		alert  string
	}{
		{"refusals", "GeneralRefusal"},
		{"pending", "PendingRequests"},
		{"server-errors", "FailedRequests"},
	} {
		t.Run(rule.suffix, func(t *testing.T) {
			policy := m.Named(t, "gcp:monitoring/alertPolicy:AlertPolicy", "sample-broker-alert-"+rule.suffix)
			condition := normalizedProperty(policy.Inputs["conditions"]).([]any)[0].(map[string]any)["conditionPrometheusQueryLanguage"].(map[string]any)
			var cases strings.Builder
			cases.WriteString("rule_files: [rules.yml]\nevaluation_interval: 30s\ntests:\n")
			for _, scenario := range []struct {
				edge    bool
				outcome string
				code    string
				foreign bool
				alert   string
			}{
				{false, "refused", "REQUEST_PENDING", false, "PendingRequests"},
				{false, "refused", "PROXY_CREDENTIAL_INVALID", false, ""},
				{false, "refused", "UNKNOWN_SECRET", false, "GeneralRefusal"},
				{false, "failed", "DATABASE", false, "FailedRequests"},
				{true, "refused", "REQUEST_PENDING", false, ""},
				{true, "refused", "UNKNOWN_SECRET", false, ""},
				{false, "refused", "REQUEST_PENDING", true, ""},
			} {
				job := "sample-broker-pod-monitoring"
				if scenario.foreign {
					job += "-foreign"
				}
				port := ""
				if scenario.edge {
					port = `,port="edge"`
				}
				cases.WriteString("- interval: 30s\n  input_series:\n")
				fmt.Fprintf(&cases, "  - series: 'broker_answers_total{project_id=\"sample-secrets\",location=\"us-central1\",cluster=\"sample-cluster\",namespace=\"sample-tenant\",job=\"%s\",outcome=\"%s\",code=\"%s\"%s}'\n    values: '0+4x15 60+0x40'\n",
					job, scenario.outcome, scenario.code, port)
				fmt.Fprintf(&cases, "  alert_rule_test:\n  - eval_time: 7m\n    alertname: %s\n    exp_alerts:", rule.alert)
				switch {
				case scenario.alert != rule.alert:
					cases.WriteString(" []\n")
				case rule.alert == "GeneralRefusal":
					fmt.Fprintf(&cases, "\n    - exp_labels: {code: %s}\n      exp_annotations: {}\n", scenario.code)
				default:
					cases.WriteString("\n    - exp_labels: {}\n      exp_annotations: {}\n")
				}
				fmt.Fprintf(&cases, "  - eval_time: 25m\n    alertname: %s\n    exp_alerts: []\n", rule.alert)
			}
			runGoogleBrokerPromtool(t, promtool, rule.alert, condition["query"].(string), condition["duration"].(string), cases.String())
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
