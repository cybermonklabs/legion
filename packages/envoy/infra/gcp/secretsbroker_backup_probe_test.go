package gcp_test

import (
	"encoding/json"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

func TestGoogleSecretsBrokerBackupProbeIsolatedWorkload(t *testing.T) {
	inputs := googleBrokerInputs()
	database := inputs["database"].AsMap().AsMap()
	database["project"] = property.New("fixture-sql")
	database["backupStartTime"] = property.New("19:30")
	inputs["database"] = property.New(property.NewMap(database))
	m, _, err := constructGoogleBroker(t, inputs)
	require.NoError(t, err)

	cron := m.Named(t, "kubernetes:batch/v1:CronJob", "sample-broker-backup-probe")
	spec := normalizedProperty(cron.Inputs["spec"]).(map[string]any)
	job := spec["jobTemplate"].(map[string]any)["spec"].(map[string]any)
	template := job["template"].(map[string]any)
	pod := template["spec"].(map[string]any)
	account := m.Named(t, "kubernetes:core/v1:ServiceAccount", "sample-broker-backup-probe-service-account")
	metadata := normalizedProperty(account.Inputs["metadata"]).(map[string]any)
	require.Equal(t, metadata["name"], pod["serviceAccountName"])
	require.NotEqual(t, googleBrokerPodTemplate(t, m)["spec"].(map[string]any)["serviceAccountName"], pod["serviceAccountName"])
	require.Equal(t, false, pod["automountServiceAccountToken"])
	require.Empty(t, pod["volumes"])
	require.Equal(t, "*/5 * * * *", spec["schedule"])
	require.Equal(t, "Forbid", spec["concurrencyPolicy"])
	require.Zero(t, job["backoffLimit"])
	require.Less(t, job["activeDeadlineSeconds"].(float64), float64(300))
	containers := pod["containers"].([]any)
	require.Len(t, containers, 1)
	container := containers[0].(map[string]any)
	require.Equal(t, inputs["image"].AsString(), container["image"])
	argv := backupProbeArgv(t, container)
	target, err := core.ParseCloudSQLBackupProbeArgs(argv[2:])
	require.NoError(t, err)
	require.Equal(t, database["project"].AsString(), target.Project)
	require.Equal(t, database["instanceName"].AsString(), target.Instance)
	require.Equal(t, database["backupStartTime"].AsString(), target.StartTime.Format("15:04"))
	require.Empty(t, container["volumeMounts"])

	role := m.One(t, "gcp:projects/iAMCustomRole:IAMCustomRole")
	require.Equal(t, target.Project, role.Inputs["project"].StringValue())
	grant := m.Named(t, "gcp:projects/iAMMember:IAMMember", "sample-broker-backup-probe-grant")
	require.Equal(t, target.Project, grant.Inputs["project"].StringValue())
	require.Equal(t, "projects/"+target.Project+"/roles/"+role.Inputs["roleId"].StringValue(), grant.Inputs["role"].StringValue())
	require.Equal(t, "principal://iam.googleapis.com/projects/700000000081/locations/global/workloadIdentityPools/sample-secrets.svc.id.goog/subject/ns/sample-tenant/sa/"+metadata["name"].(string), grant.Inputs["member"].StringValue())
	var permissions []string
	for _, permission := range role.Inputs["permissions"].ArrayValue() {
		permissions = append(permissions, permission.StringValue())
	}
	require.Len(t, permissions, 1, "the backup inventory needs one Cloud SQL permission")
	expression := grant.Inputs["condition"].ObjectValue()["expression"].StringValue()
	instance := "projects/" + target.Project + "/instances/" + target.Instance
	const (
		sql     = "sqladmin.googleapis.com"
		sqlType = sql + "/Instance"
	)
	for _, request := range []struct {
		name, operation, resource, service, kind string
		allowed                                  bool
	}{
		{"list the configured instance's backups", "list", instance, sql, sqlType, true},
		{"list a sibling instance's backups", "list", instance + "-other", sql, sqlType, false},
		{"list a different project's backups", "list", "projects/other-project/instances/" + target.Instance, sql, sqlType, false},
		{"list every instance's backups", "list", "projects/" + target.Project + "/instances/-", sql, sqlType, false},
		{"list a resource from another service", "list", instance, "compute.googleapis.com", sqlType, false},
		{"list a different Cloud SQL resource kind", "list", instance, sql, sql + "/BackupRun", false},
		{"read one backup by ID", "get", instance, sql, sqlType, false},
		{"create a backup", "create", instance, sql, sqlType, false},
		{"delete a backup", "delete", instance, sql, sqlType, false},
		{"list without a resource name", "list", "", sql, sqlType, false},
	} {
		t.Run(request.name, func(t *testing.T) {
			attributes := map[string]string{"resource.service": request.service, "resource.type": request.kind}
			if request.resource != "" {
				attributes["resource.name"] = request.resource
			}
			inScope := cloudSQLBackupConditionMatches(t, expression, attributes)
			allowed := slices.Contains(permissions, "cloudsql.backupRuns."+request.operation) && inScope
			require.Equal(t, request.allowed, allowed)
		})
	}
	require.True(t, containsGoogleBrokerDependency(grant.RPC.GetDependencies(), role.Name))
	for _, r := range m.Registrations() {
		if r.Name != grant.Name && r.Inputs["member"].IsString() {
			require.NotEqual(t, grant.Inputs["member"].StringValue(), r.Inputs["member"].StringValue(), r.Name)
		}
	}

	egress := m.Named(t, "kubernetes:networking.k8s.io/v1:NetworkPolicy", "sample-broker-backup-probe-egress-policy")
	policy := normalizedProperty(egress.Inputs["spec"]).(map[string]any)
	podLabels := template["metadata"].(map[string]any)["labels"]
	require.Equal(t, podLabels, policy["podSelector"].(map[string]any)["matchLabels"])
	for _, child := range []string{grant.Name, egress.Name, "sample-broker-backup-probe-results"} {
		require.True(t, containsGoogleBrokerDependency(cron.RPC.GetDependencies(), child), child)
	}
}

func backupProbeArgv(t *testing.T, container map[string]any) []string {
	t.Helper()
	var argv []string
	for _, key := range []string{"command", "args"} {
		if container[key] == nil {
			continue
		}
		for _, value := range container[key].([]any) {
			argv = append(argv, value.(string))
		}
	}
	require.GreaterOrEqual(t, len(argv), 2)
	return argv
}

func cloudSQLBackupConditionMatches(t *testing.T, expression string, attributes map[string]string) bool {
	t.Helper()
	matches := true
	for _, clause := range strings.Split(expression, "&&") {
		field, value, ok := strings.Cut(clause, "==")
		require.True(t, ok, "the fixture evaluates conjunctions of resource attribute equalities: %q", clause)
		value = strings.TrimSpace(value)
		require.True(t, strings.HasPrefix(value, `"`), "expected a string literal: %q", value)
		want, err := strconv.Unquote(value)
		require.NoError(t, err, "unsupported resource attribute equality: %q", clause)
		got, present := attributes[strings.TrimSpace(field)]
		matches = matches && present && got == want
	}
	return matches
}

func TestGoogleSecretsBrokerBackupProbeUsesAdoptedNamesAndUID(t *testing.T) {
	inputs := googleBrokerInputs()
	inputs["clusterLocation"] = property.New("us-central1-a")
	inputs["workloadPrincipalByUid"] = property.New(true)
	inputs["names"] = property.New(property.NewMap(map[string]property.Value{
		"backupProbe":               property.New("adopted-sql-check"),
		"backupProbeServiceAccount": property.New("adopted-sql-reader"),
		"backupProbeResults":        property.New("adopted-sql-results"),
	}))
	inputs["adopt"] = property.New(property.NewMap(map[string]property.Value{
		"alert-backup-missing": property.New("previous-missing-backup"),
		"backupProbe":          property.New("previous-probe"),
	}))
	m, _, err := constructGoogleBroker(t, inputs)
	require.NoError(t, err)
	cron := m.Named(t, "kubernetes:batch/v1:CronJob", "sample-broker-backup-probe")
	require.Equal(t, "adopted-sql-check", cron.Inputs["metadata"].ObjectValue()["name"].StringValue())
	require.Equal(t, "previous-probe", cron.RPC.GetAliases()[0].GetSpec().GetName())

	grant := m.Named(t, "gcp:projects/iAMMember:IAMMember", "sample-broker-backup-probe-grant")
	require.Equal(t, "principal://iam.googleapis.com/projects/700000000081/locations/global/workloadIdentityPools/sample-secrets.svc.id.goog/kubernetes.serviceaccount.uid/"+mockServiceAccountUID("sample-broker-backup-probe-service-account"), grant.Inputs["member"].StringValue())

	metric := m.Named(t, "gcp:logging/metric:Metric", "sample-broker-backup-probe-results")
	require.Equal(t, "adopted-sql-results", metric.Inputs["name"].StringValue())
	require.Equal(t, inputs["project"].AsString(), metric.Inputs["project"].StringValue())
	job := cron.Inputs["spec"].ObjectValue()["jobTemplate"].ObjectValue()["spec"].ObjectValue()
	template := job["template"].ObjectValue()
	labels := template["metadata"].ObjectValue()["labels"].ObjectValue()
	containers := template["spec"].ObjectValue()["containers"].ArrayValue()
	require.Len(t, containers, 1)
	record := map[string]string{
		"resource.type":                  "k8s_container",
		"resource.labels.project_id":     inputs["project"].AsString(),
		"resource.labels.location":       inputs["clusterLocation"].AsString(),
		"resource.labels.cluster_name":   inputs["clusterName"].AsString(),
		"resource.labels.namespace_name": inputs["namespace"].AsString(),
		"resource.labels.container_name": containers[0].ObjectValue()["name"].StringValue(),
		`labels."k8s-pod/app"`:           labels["app"].StringValue(),
	}
	argv := backupProbeArgv(t, normalizedProperty(containers[0]).(map[string]any))
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-infra", Dir: filepath.Join("..", "cmd", "envoy-infra")})
	require.Equal(t, filepath.Join("/usr/local/bin", filepath.Base(binary)), argv[0])
	cmd := exec.CommandContext(t.Context(), binary, append(argv[1:], "--", "unexpected")...)
	cmd.Env = []string{}
	out, err := cmd.Output()
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit)
	require.Equal(t, 2, exit.ExitCode(), "stdout: %s\nstderr: %s", out, exit.Stderr)
	require.Empty(t, exit.Stderr)
	var emitted map[string]string
	require.NoError(t, json.Unmarshal(out, &emitted))
	require.Equal(t, "configuration", emitted["stage"])
	require.Equal(t, string(core.BrokerBackupProbeUnknown), emitted["result"])
	for key, value := range emitted {
		record["jsonPayload."+key] = value
	}
	filter := metric.Inputs["filter"].StringValue()
	extractor := metric.Inputs["labelExtractors"].ObjectValue()["result"].StringValue()
	field, open := strings.CutPrefix(extractor, "EXTRACT(")
	field, close := strings.CutSuffix(field, ")")
	require.True(t, open && close, "the result label must extract a log field")
	require.True(t, backupProbeLogMatches(t, filter, record), "the metric must count the actual probe output")
	for _, outcome := range core.BrokerBackupProbeResults() {
		record["jsonPayload.result"] = string(outcome)
		require.True(t, backupProbeLogMatches(t, filter, record), "the metric must count %s from the adopted probe", outcome)
		require.Equal(t, string(outcome), record[field], "the alert must receive the probe outcome as its result label")
	}
	for field, other := range map[string]string{
		"resource.type":                  "gce_instance",
		"resource.labels.project_id":     "other-project",
		"resource.labels.location":       "us-central1-b",
		"resource.labels.cluster_name":   "other-cluster",
		"resource.labels.namespace_name": "other-namespace",
		"resource.labels.container_name": "sidecar",
		`labels."k8s-pod/app"`:           "different-probe",
		"jsonPayload.message":            "broker HTTPS probe",
		"jsonPayload.result":             "unrecognized",
	} {
		foreign := maps.Clone(record)
		foreign[field] = other
		require.False(t, backupProbeLogMatches(t, filter, foreign), "the metric counted an unrelated %s", field)
	}
	delete(record, "jsonPayload.result")
	require.False(t, backupProbeLogMatches(t, filter, record), "an unstructured log must not count as a result")
	missing := m.Named(t, "gcp:monitoring/alertPolicy:AlertPolicy", "sample-broker-alert-backup-missing")
	require.Equal(t, "previous-missing-backup", missing.RPC.GetAliases()[0].GetSpec().GetName())
	require.True(t, containsGoogleBrokerDependency(missing.RPC.GetDependencies(), metric.Name))
	require.False(t, containsGoogleBrokerDependency(missing.RPC.GetDependencies(), "sample-broker-backup-successes"))
}

func backupProbeLogMatches(t *testing.T, filter string, record map[string]string) bool {
	t.Helper()
	matches := true
	for _, clause := range strings.Split(filter, " AND ") {
		field, value, ok := strings.Cut(clause, "=")
		require.True(t, ok, "the fixture evaluates conjunctions of Logging field equalities: %q", clause)
		value = strings.TrimSpace(value)
		if list, ok := strings.CutPrefix(value, "("); ok {
			value, ok = strings.CutSuffix(list, ")")
			require.True(t, ok, "invalid grouped Logging comparison: %q", clause)
		}
		actual, present := record[strings.TrimSpace(field)]
		matchedValue := false
		for _, option := range strings.Split(value, " OR ") {
			require.True(t, strings.HasPrefix(option, `"`), "expected a Logging string literal: %q", option)
			want, err := strconv.Unquote(option)
			require.NoError(t, err, "expected a Logging string literal: %q", option)
			matchedValue = matchedValue || strings.EqualFold(actual, want)
		}
		matches = matches && present && matchedValue
	}
	return matches
}

func TestGoogleSecretsBrokerBackupProbeLeavesExternalGrantsWithTheirOwner(t *testing.T) {
	for _, tc := range []struct {
		name, start string
		wantProbe   bool
	}{
		{"external instance without a known schedule", "", false},
		{"external instance with a known schedule", "19:30", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inputs := googleBrokerInputs()
			inputs["existingWorkloadGrants"] = property.New(true)
			inputs["database"] = property.New(property.NewMap(map[string]property.Value{
				"instanceName":      property.New("kept-sql-instance"),
				"existingInstance":  property.New(true),
				"existingUrlSecret": property.New("kept-broker-dsn"),
				"privateAddress":    property.New("10.23.4.71"),
				"backupStartTime":   property.New(tc.start),
			}))
			m, _, err := constructGoogleBroker(t, inputs)
			require.NoError(t, err)
			require.NotContains(t, m.Types(), "gcp:projects/iAMCustomRole:IAMCustomRole")
			require.NotContains(t, m.Types(), "gcp:projects/iAMMember:IAMMember")
			var present bool
			for _, r := range m.Registrations() {
				present = present || r.Name == "sample-broker-backup-probe"
			}
			require.Equal(t, tc.wantProbe, present)
		})
	}
}

func containsGoogleBrokerDependency(urns []string, name string) bool {
	for _, urn := range urns {
		if strings.HasSuffix(urn, "::"+name) {
			return true
		}
	}
	return false
}
