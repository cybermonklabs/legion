package gcp_test

import (
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const googleBrokerToken = "envoy-infra:gcp:SecretsBroker"

func googleBrokerInputs() map[string]property.Value {
	return map[string]property.Value{
		"project":            property.New("sample-secrets"),
		"projectNumber":      property.New("700000000081"),
		"region":             property.New("us-central1"),
		"namespace":          property.New("sample-tenant"),
		"clusterName":        property.New("sample-cluster"),
		"image":              property.New("containers.example/cipher@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"),
		"cloudSqlProxyImage": property.New("containers.example/sql-proxy@sha256:abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"),
		"hostname":           property.New("broker.example.org"),
		"secretPrefix":       property.New("tenant-fixture-"),
		"tlsSecretName":      property.New("sample-server-tls"),
		"ingressClassName":   property.New("sample-private"),
		"ingressNamespace":   property.New("sample-ingress"),
		"database": property.New(property.NewMap(map[string]property.Value{
			"instanceName": property.New("kept-sql-instance"),
			"network":      property.New("projects/sample-secrets/global/networks/sample-vpc").WithDependencies([]resource.URN{upstream}),
		})),
		"signIn": property.New(property.NewMap(map[string]property.Value{
			"issuer":        property.New("https://accounts.google.com"),
			"clientId":      property.New("sample-client"),
			"domain":        property.New("example.org"),
			"secretVersion": property.New("projects/sample-secrets/secrets/sample-oauth/versions/7").WithDependencies([]resource.URN{upstream}),
		})),
	}
}

func constructGoogleBroker(t *testing.T, inputs map[string]property.Value) (*pulumitest.Mocks, p.ConstructResponse, error) {
	t.Helper()
	m := newMocks()
	delegate := m.Computed
	m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		id, outputs := delegate(args)
		switch args.TypeToken {
		case "gcp:sql/databaseInstance:DatabaseInstance":
			project := args.Inputs["project"].StringValue()
			outputs["connectionName"] = resource.NewProperty(project + ":us-central1:kept-sql-instance")
			outputs["privateIpAddress"] = resource.NewProperty("10.23.4.71")
		case "gcp:projects/serviceIdentity:ServiceIdentity":
			outputs["member"] = resource.NewProperty("serviceAccount:service-700000000081@gcp-sa-secretmanager.iam.gserviceaccount.com")
		}
		return id, outputs
	}
	providers := map[tokens.Package]p.ProviderReference{
		"gcp":        {Urn: "urn:pulumi:s::p::pulumi:providers:gcp::sample-gcp", ID: "sample-gcp-id"},
		"kubernetes": {Urn: "urn:pulumi:s::p::pulumi:providers:kubernetes::sample-kube", ID: "sample-kube-id"},
		"random":     {Urn: "urn:pulumi:s::p::pulumi:providers:random::sample-random", ID: "sample-random-id"},
	}
	result, err := pulumitest.Construct(t, m, googleBrokerToken, "sample-broker", inputs, false, providers)
	return m, result, err
}

func TestGoogleSecretsBrokerConstructsTheServiceWithProtectedPostgres(t *testing.T) {
	inputs := googleBrokerInputs()
	const oldInstance = "urn:pulumi:s::p::example:index:OldBroker$gcp:sql/databaseInstance:DatabaseInstance::previous-sql"
	database := inputs["database"].AsMap().AsMap()
	database["project"] = property.New("sample-database")
	inputs["database"] = property.New(property.NewMap(database))
	inputs["adopt"] = property.New(property.NewMap(map[string]property.Value{
		"databaseInstance": property.New(oldInstance),
		"deployment":       property.New("previous-app"),
	}))
	m, result, err := constructGoogleBroker(t, inputs)
	require.NoError(t, err, "the public provider must construct the Google broker")

	url, ok := result.State.GetOk("url")
	require.True(t, ok)
	require.Equal(t, "https://broker.example.org", url.AsString())

	instance := m.One(t, "gcp:sql/databaseInstance:DatabaseInstance")
	require.Equal(t, "kept-sql-instance", instance.Inputs["name"].StringValue())
	require.True(t, instance.RPC.GetProtect())
	require.Contains(t, instance.RPC.GetPropertyDependencies()["settings"].GetUrns(), string(upstream))
	settings := normalizedProperty(instance.Inputs["settings"]).(map[string]any)
	backup := settings["backupConfiguration"].(map[string]any)
	require.Equal(t, true, backup["enabled"])
	require.Equal(t, true, backup["pointInTimeRecoveryEnabled"])
	require.Len(t, instance.RPC.GetAliases(), 1)
	require.Equal(t, oldInstance, instance.RPC.GetAliases()[0].GetUrn())
	backupMetric := m.Named(t, "gcp:logging/metric:Metric", "sample-broker-backup-failures")
	require.Equal(t, "sample-database", backupMetric.Inputs["project"].StringValue())
	require.Equal(t,
		`logName="projects/sample-database/logs/cloudaudit.googleapis.com%2Fsystem_event" AND resource.type="cloudsql_database" AND protoPayload.methodName="cloudsql.instances.automatedBackup" AND protoPayload.resourceName="projects/sample-database/instances/kept-sql-instance" AND protoPayload.metadata.windowStatus=("STATUS_FAILED" OR "STATUS_SKIPPED")`,
		backupMetric.Inputs["filter"].StringValue())
	backupAlert := m.Named(t, "gcp:monitoring/alertPolicy:AlertPolicy", "sample-broker-alert-backup")
	require.Equal(t, "sample-secrets", backupAlert.Inputs["project"].StringValue())
	backupConditions := normalizedProperty(backupAlert.Inputs["conditions"]).([]any)
	require.Len(t, backupConditions, 1)
	backupThreshold := backupConditions[0].(map[string]any)["conditionThreshold"].(map[string]any)
	require.Equal(t, `metric.type="logging.googleapis.com/user/sample-broker-backup-failures" AND resource.type="cloudsql_database" AND resource.labels.project_id="sample-database"`, backupThreshold["filter"])
	require.Contains(t, backupAlert.RPC.GetDependencies(), "urn:pulumi:stack::project::envoy-infra:gcp:SecretsBroker$gcp:logging/metric:Metric::sample-broker-backup-failures")

	app := m.One(t, "kubernetes:apps/v1:Deployment")
	var rootAlias bool
	for _, alias := range app.RPC.GetAliases() {
		spec := alias.GetSpec()
		rootAlias = rootAlias || spec.GetNoParent() && spec.GetName() == "previous-app"
	}
	require.True(t, rootAlias, "the deployment adopts the previous root-level name")
	pod := normalizedProperty(app.Inputs["spec"]).(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	require.GreaterOrEqual(t, pod["terminationGracePeriodSeconds"].(float64), float64(65))
	broker := pod["containers"].([]any)[0].(map[string]any)
	require.Equal(t, "/livez", broker["livenessProbe"].(map[string]any)["httpGet"].(map[string]any)["path"])
	require.Equal(t, "/healthz", broker["readinessProbe"].(map[string]any)["httpGet"].(map[string]any)["path"])
	m.One(t, "kubernetes:core/v1:Service")
	ingress := m.One(t, "kubernetes:networking.k8s.io/v1:Ingress")
	tls := normalizedProperty(ingress.Inputs["spec"]).(map[string]any)["tls"].([]any)
	require.Equal(t, "sample-server-tls", tls[0].(map[string]any)["secretName"])
}

func TestGoogleSecretsBrokerRefusesAnUnboundedPrefix(t *testing.T) {
	inputs := googleBrokerInputs()
	inputs["secretPrefix"] = property.New("")
	m, _, err := constructGoogleBroker(t, inputs)
	require.ErrorContains(t, err, "secretPrefix")
	require.Empty(t, m.Types())
}

func TestGoogleSecretsBrokerRefusesAnInlineClientSecret(t *testing.T) {
	inputs := googleBrokerInputs()
	inputs["runtimeEnvironment"] = property.New(property.NewMap(map[string]property.Value{
		"BROKER_SIGNIN_CLIENT_SECRET": property.New("inline-fixture"),
	}))
	m, _, err := constructGoogleBroker(t, inputs)
	require.ErrorContains(t, err, "BROKER_SIGNIN_CLIENT_SECRET")
	require.NotContains(t, err.Error(), "inline-fixture")
	require.Empty(t, m.Types())
}

func TestGoogleSecretsBrokerScopesAccessAndMonitorsTheTLSAddress(t *testing.T) {
	inputs := googleBrokerInputs()
	inputs["secretAccessExclusions"] = stringArray("tenant-fixture-private")
	inputs["runtimeEnvironment"] = property.New(property.NewMap(map[string]property.Value{
		"BROKER_SIGNIN_DEVICE_AUDIENCE": property.New("fixture-device-client"),
	}))
	m, _, err := constructGoogleBroker(t, inputs)
	require.NoError(t, err)

	access := m.Named(t, "gcp:projects/iAMMember:IAMMember", "sample-broker-secret-accessor")
	require.Equal(t, "principal://iam.googleapis.com/projects/700000000081/locations/global/workloadIdentityPools/sample-secrets.svc.id.goog/subject/ns/sample-tenant/sa/sample-broker-service-account", access.Inputs["member"].StringValue())
	condition := access.Inputs["condition"].ObjectValue()
	require.Equal(t, `resource.name.startsWith("projects/700000000081/secrets/tenant-fixture-") && resource.name != "projects/700000000081/secrets/tenant-fixture-private" && !resource.name.startsWith("projects/700000000081/secrets/tenant-fixture-private/")`, condition["expression"].StringValue())

	keyGrant := m.One(t, "gcp:kms/cryptoKeyIAMMember:CryptoKeyIAMMember")
	require.Equal(t, "serviceAccount:service-700000000081@gcp-sa-secretmanager.iam.gserviceaccount.com", keyGrant.Inputs["member"].StringValue())
	signInGrant := m.One(t, "gcp:secretmanager/secretIamMember:SecretIamMember")
	require.Equal(t, "projects/sample-secrets/secrets/sample-oauth", signInGrant.Inputs["secretId"].StringValue())
	require.Contains(t, signInGrant.RPC.GetPropertyDependencies()["secretId"].GetUrns(), string(upstream))

	dep := m.One(t, "kubernetes:apps/v1:Deployment")
	pod := normalizedProperty(dep.Inputs["spec"]).(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	env := pod["containers"].([]any)[0].(map[string]any)["env"].([]any)
	require.Contains(t, env, map[string]any{"name": "BROKER_SIGNIN_DEVICE_AUDIENCE", "value": "fixture-device-client"})
	require.Contains(t, env, map[string]any{"name": "BROKER_SIGNIN_CLIENT_SECRET_FILE", "value": "/var/run/secrets/broker-signin/client-secret"})
	var found bool
	for _, raw := range pod["volumes"].([]any) {
		volume := raw.(map[string]any)
		if volume["name"] == "signin" {
			found = true
			csi := volume["csi"].(map[string]any)
			require.Equal(t, "secrets-store-gke.csi.k8s.io", csi["driver"])
			require.Equal(t, true, csi["readOnly"])
		}
	}
	require.True(t, found, "the broker reads its sign-in credential through a CSI mount")

	probe := m.One(t, "kubernetes:batch/v1:CronJob")
	spec := normalizedProperty(probe.Inputs["spec"]).(map[string]any)
	require.Equal(t, "* * * * *", spec["schedule"])
	job := spec["jobTemplate"].(map[string]any)["spec"].(map[string]any)
	probePod := job["template"].(map[string]any)["spec"].(map[string]any)
	command := probePod["containers"].([]any)[0].(map[string]any)["command"].([]any)
	require.Contains(t, command, "https://broker.example.org/healthz")
	require.Equal(t, false, probePod["automountServiceAccountToken"])
	policy := m.Named(t, "gcp:monitoring/alertPolicy:AlertPolicy", "sample-broker-alert-downtime")
	ingress := m.Named(t, "kubernetes:networking.k8s.io/v1:NetworkPolicy", "sample-broker-ingress-policy")
	rules := normalizedProperty(ingress.Inputs["spec"]).(map[string]any)["ingress"].([]any)
	collectors := rules[1].(map[string]any)["from"].([]any)
	require.Equal(t, []any{
		map[string]any{"namespaceSelector": map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": "gmp-system"}}},
		map[string]any{"namespaceSelector": map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": "gke-gmp-system"}}},
	}, collectors)
	require.Contains(t, policy.RPC.GetDependencies(), "urn:pulumi:stack::project::envoy-infra:gcp:SecretsBroker$gcp:logging/metric:Metric::sample-broker-https-probe-failures")
}

func TestGoogleSecretsBrokerPreservesAnExistingDatabaseAndMountsAirlock(t *testing.T) {
	inputs := googleBrokerInputs()
	delete(inputs, "ingressClassName")
	delete(inputs, "signIn")
	inputs["podTlsImage"] = property.New("containers.example/nginx@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	inputs["database"] = property.New(property.NewMap(map[string]property.Value{
		"instanceName":      property.New("kept-sql-instance"),
		"existingInstance":  property.New(true),
		"existingUrlSecret": property.New("kept-broker-dsn"),
		"privateAddress":    property.New("10.23.4.71").WithDependencies([]resource.URN{upstream}),
	}))
	inputs["airlock"] = property.New(property.NewMap(map[string]property.Value{
		"profiles":          property.New(`{"profiles":[]}`),
		"proxyUrl":          property.New("http://broker.sample-tenant.svc:13381"),
		"caCertificate":     property.New("fixture-public-trust-root"),
		"existingCaSecret":  property.New("kept-airlock-ca"),
		"caConfigNamespace": property.New("sample-dispatch"),
		"clientNamespaces":  stringArray("sample-dispatch"),
		"clusterRanges":     stringArray("10.38.0.0/20", "10.72.0.0/16"),
	}))
	m, response, err := constructGoogleBroker(t, inputs)
	require.NoError(t, err)
	for _, typ := range []string{"gcp:sql/databaseInstance:DatabaseInstance", "gcp:sql/database:Database",
		"gcp:sql/user:User", "random:index/randomPassword:RandomPassword", "kubernetes:core/v1:Secret",
		"kubernetes:networking.k8s.io/v1:Ingress"} {
		require.NotContains(t, m.Types(), typ)
	}
	db, ok := response.State.GetOk("databaseInstanceName")
	require.True(t, ok)
	require.Equal(t, "kept-sql-instance", db.AsString())
	authority, ok := response.State.GetOk("caCertificate")
	require.True(t, ok)
	require.False(t, authority.Secret())
	require.Equal(t, "fixture-public-trust-root", authority.AsString())
	ca := m.Named(t, "kubernetes:core/v1:ConfigMap", "sample-broker-airlock-public-ca")
	require.Equal(t, "sample-dispatch", ca.Inputs["metadata"].ObjectValue()["namespace"].StringValue())
	require.Equal(t, map[string]any{"ca.crt": "fixture-public-trust-root"}, normalizedProperty(ca.Inputs["data"]))

	service := m.One(t, "kubernetes:core/v1:Service")
	ports := normalizedProperty(service.Inputs["spec"]).(map[string]any)["ports"].([]any)
	require.Equal(t, []any{
		map[string]any{"name": "https", "port": float64(443), "targetPort": float64(8443)},
		map[string]any{"name": "airlock", "port": float64(13381), "targetPort": float64(13381)},
	}, ports)
	app := m.One(t, "kubernetes:apps/v1:Deployment")
	pod := normalizedProperty(app.Inputs["spec"]).(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	var mounted bool
	for _, raw := range pod["volumes"].([]any) {
		volume := raw.(map[string]any)
		if volume["name"] == "airlock-ca" {
			mounted = true
			require.Equal(t, "kept-airlock-ca", volume["secret"].(map[string]any)["secretName"])
		}
	}
	require.True(t, mounted, "Airlock uses the original trust root's private key volume")
}
