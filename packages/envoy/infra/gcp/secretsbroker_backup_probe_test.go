package gcp_test

import (
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"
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
	require.Equal(t, []any{"/usr/local/bin/envoy-infra", "cloudsql-backup-probe", "--project", "fixture-sql", "--instance", "kept-sql-instance", "--backup-start-time", "19:30"}, container["command"])
	require.Empty(t, container["volumeMounts"])

	role := m.One(t, "gcp:projects/iAMCustomRole:IAMCustomRole")
	require.Equal(t, "fixture-sql", role.Inputs["project"].StringValue())
	require.Equal(t, []any{"cloudsql.backupRuns.list"}, normalizedProperty(role.Inputs["permissions"]))
	grant := m.Named(t, "gcp:projects/iAMMember:IAMMember", "sample-broker-backup-probe-grant")
	require.Equal(t, "fixture-sql", grant.Inputs["project"].StringValue())
	require.Equal(t, "projects/fixture-sql/roles/"+role.Inputs["roleId"].StringValue(), grant.Inputs["role"].StringValue())
	require.Equal(t, "principal://iam.googleapis.com/projects/700000000081/locations/global/workloadIdentityPools/sample-secrets.svc.id.goog/subject/ns/sample-tenant/sa/"+metadata["name"].(string), grant.Inputs["member"].StringValue())
	require.Equal(t, `resource.service == "sqladmin.googleapis.com" && resource.type == "sqladmin.googleapis.com/Instance" && resource.name == "projects/fixture-sql/instances/kept-sql-instance"`,
		grant.Inputs["condition"].ObjectValue()["expression"].StringValue())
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

func TestGoogleSecretsBrokerBackupProbeUsesAdoptedNamesAndUID(t *testing.T) {
	inputs := googleBrokerInputs()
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
	filter := metric.Inputs["filter"].StringValue()
	require.Contains(t, filter, `labels."k8s-pod/app"="adopted-sql-check"`)
	require.Contains(t, filter, `jsonPayload.message="broker Cloud SQL backup probe"`)
	require.Equal(t, "EXTRACT(jsonPayload.result)", metric.Inputs["labelExtractors"].ObjectValue()["result"].StringValue())
	missing := m.Named(t, "gcp:monitoring/alertPolicy:AlertPolicy", "sample-broker-alert-backup-missing")
	require.Equal(t, "previous-missing-backup", missing.RPC.GetAliases()[0].GetSpec().GetName())
	require.True(t, containsGoogleBrokerDependency(missing.RPC.GetDependencies(), metric.Name))
	require.False(t, containsGoogleBrokerDependency(missing.RPC.GetDependencies(), "sample-broker-backup-successes"))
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
