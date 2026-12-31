package gcp_test

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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

func constructGoogleBroker(t *testing.T, inputs map[string]property.Value, passwords ...string) (*pulumitest.Mocks, p.ConstructResponse, error) {
	t.Helper()
	return constructGoogleBrokerRPC(t, inputs, false, passwords...)
}

func constructGoogleBrokerRPC(t *testing.T, inputs map[string]property.Value, dryRun bool, passwords ...string) (*pulumitest.Mocks, p.ConstructResponse, error) {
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
		case "random:index/randomPassword:RandomPassword":
			if len(passwords) != 0 {
				outputs["result"] = resource.MakeSecret(resource.NewProperty(passwords[0]))
			}
		}
		return id, outputs
	}
	providers := map[tokens.Package]p.ProviderReference{
		"gcp":        {Urn: "urn:pulumi:s::p::pulumi:providers:gcp::sample-gcp", ID: "sample-gcp-id"},
		"kubernetes": {Urn: "urn:pulumi:s::p::pulumi:providers:kubernetes::sample-kube", ID: "sample-kube-id"},
		"random":     {Urn: "urn:pulumi:s::p::pulumi:providers:random::sample-random", ID: "sample-random-id"},
	}
	result, err := pulumitest.Construct(t, m, googleBrokerToken, "sample-broker", inputs, dryRun, providers)
	return m, result, err
}

func googleBrokerPodTemplate(t *testing.T, m *pulumitest.Mocks) map[string]any {
	t.Helper()
	deployment := m.One(t, "kubernetes:apps/v1:Deployment")
	return normalizedProperty(deployment.Inputs["spec"]).(map[string]any)["template"].(map[string]any)
}

func googleBrokerEnv(t *testing.T, m *pulumitest.Mocks) []any {
	t.Helper()
	pod := googleBrokerPodTemplate(t, m)["spec"].(map[string]any)
	return pod["containers"].([]any)[0].(map[string]any)["env"].([]any)
}

func TestGoogleSecretsBrokerRollsAfterGeneratedDatabaseURLChanges(t *testing.T) {
	annotation := func(password string) resource.PropertyValue {
		m, _, err := constructGoogleBroker(t, googleBrokerInputs(), password)
		require.NoError(t, err)
		deployment := m.One(t, "kubernetes:apps/v1:Deployment")
		metadata := deployment.Inputs["spec"].ObjectValue()["template"].ObjectValue()["metadata"].ObjectValue()
		value := metadata["annotations"].ObjectValue()["envoy-infra/database-url-sha256"]
		require.True(t, value.IsSecret(), "the generated database URL's rollout annotation stays secret in Pulumi")
		require.Regexp(t, `^[0-9a-f]{64}$`, value.SecretValue().Element.StringValue())
		return value
	}
	first := annotation("generated-test-password-one")
	require.Equal(t, first, annotation("generated-test-password-one"), "an unchanged URL must not roll the Deployment")
	require.NotEqual(t, first, annotation("generated-test-password-two"), "rotating the password must roll the Deployment")
}

func TestGoogleSecretsBrokerKeepsAnExternalDatabaseSecretWithItsRevision(t *testing.T) {
	inputs := googleBrokerInputs()
	const secretName = "external-database-connection"
	inputs["database"] = property.New(property.NewMap(map[string]property.Value{
		"instanceName":             property.New("existing-instance"),
		"existingInstance":         property.New(true),
		"privateAddress":           property.New("10.23.4.71"),
		"existingUrlSecret":        property.New(secretName),
		"existingUrlSecretVersion": property.New("830374").WithDependencies([]resource.URN{upstream}),
	}))
	m, _, err := constructGoogleBroker(t, inputs)
	require.NoError(t, err)
	require.NotContains(t, m.Types(), "kubernetes:core/v1:Secret")
	template := googleBrokerPodTemplate(t, m)
	require.Equal(t, "830374", template["metadata"].(map[string]any)["annotations"].(map[string]any)["envoy-infra/database-url-secret-version"])
	deployment := m.One(t, "kubernetes:apps/v1:Deployment")
	require.Contains(t, deployment.RPC.GetPropertyDependencies()["spec"].GetUrns(), string(upstream))
	require.Contains(t, googleBrokerEnv(t, m), map[string]any{"name": "BROKER_DATABASE_URL", "valueFrom": map[string]any{
		"secretKeyRef": map[string]any{"name": secretName, "key": "BROKER_DATABASE_URL"},
	}})
}

func TestGoogleSecretsBrokerBindsSeveralAccountsToOneService(t *testing.T) {
	const service, first, second = "example-reader", "system:serviceaccount:origin:reader", "system:serviceaccount:secondary:reader"
	for _, account := range []string{second, first} {
		t.Run(account, func(t *testing.T) {
			inputs := googleBrokerInputs()
			inputs["kubernetesIssuer"] = property.New("https://issuer.example.org")
			inputs["kubernetesAudience"] = property.New("test-broker")
			inputs["settings"] = property.New(property.NewMap(map[string]property.Value{
				"services": property.New(property.NewMap(map[string]property.Value{service: property.New(first)})),
				"serviceBindings": property.New(property.NewArray([]property.Value{
					property.New(property.NewMap(map[string]property.Value{"service": property.New(service), "account": property.New(account)})),
				})),
			}))
			m, _, err := constructGoogleBroker(t, inputs)
			if account == first {
				require.Error(t, err)
				require.Empty(t, m.Types())
				return
			}
			require.NoError(t, err)
			require.Contains(t, googleBrokerEnv(t, m), map[string]any{"name": "BROKER_SERVICES", "value": service + "=" + first + " " + service + "=" + second})
		})
	}
}

func TestGoogleSecretsBrokerRefusesTypedIdentityInRuntimeEnvironment(t *testing.T) {
	for setting, value := range map[string]string{
		"BROKER_API_ACCOUNTS":       "dispatch=system:serviceaccount:example:dispatch",
		"BROKER_K8S_OIDC_ISSUER":    "https://issuer.example.org",
		"BROKER_NATS_SERVICES":      "edge-listener/fixture/TEST=google:edge@example-project.iam.gserviceaccount.com",
		"BROKER_PROJECT_ACCESS_URL": "https://dispatch.example.org/access",
	} {
		t.Run(setting, func(t *testing.T) {
			inputs := googleBrokerInputs()
			inputs["runtimeEnvironment"] = property.New(property.NewMap(map[string]property.Value{setting: property.New(value)}))
			m, _, err := constructGoogleBroker(t, inputs)
			require.Error(t, err)
			require.NotContains(t, err.Error(), value)
			require.Empty(t, m.Types())
		})
	}
}

func assertGoogleBrokerLegacyRuntime(t *testing.T, runtime map[string]string, refused, redacted string) {
	t.Helper()
	inputs := googleBrokerInputs()
	inputs["kubernetesIssuer"] = property.New("example-cluster=https://issuer.example.org")
	inputs["kubernetesAudience"] = property.New("test-broker")
	env := make(map[string]property.Value, len(runtime))
	for setting, value := range runtime {
		env[setting] = property.New(value)
	}
	inputs["runtimeEnvironment"] = property.New(property.NewMap(env))
	m, _, err := constructGoogleBrokerRPC(t, inputs, refused != "")
	if refused != "" {
		require.ErrorContains(t, err, refused)
		if redacted != "" {
			require.NotContains(t, err.Error(), redacted)
		}
		require.Empty(t, m.Types())
		return
	}
	require.NoError(t, err)
	rendered := googleBrokerEnv(t, m)
	for setting, value := range runtime {
		require.Contains(t, rendered, map[string]any{"name": setting, "value": value})
	}
}

func TestGoogleSecretsBrokerParsesLegacySessionAndKMSSettings(t *testing.T) {
	const (
		handovers = "BROKER_SESSION_HANDOVERS"
		pairs     = "BROKER_SESSION_ACCOUNT_PAIRS"
		keys      = "BROKER_KMS_APP_SECRETS"
		first     = "system:serviceaccount:example-ns:fixture-worker"
		second    = "system:serviceaccount:example-ns:other-worker"
		third     = "system:serviceaccount:other-ns:third-worker"
		version   = "projects/example-project/locations/global/keyRings/example-ring/cryptoKeys/example-app/cryptoKeyVersions/2"
		toPerson  = `{"session":"kept-person-session","from":"google:dev-box@example-project.iam.gserviceaccount.com","to":"person:ada@example.org"}`
		toPod     = `{"session":"kept-worker-session","from":"person:ada@example.org","to":"account:` + first + `","registrar":"system:serviceaccount:example-ns:example-daemon"}`
		marker    = "fixture-private-entry"
	)
	for _, row := range []struct {
		name, setting, value string
		refuse               bool
		redact               string
	}{
		{name: "handovers to a person and a pod", setting: handovers, value: "[" + toPerson + "," + toPod + "]"},
		{name: "empty handover list", setting: handovers, value: " [ ] "},
		{name: "blank handovers", setting: handovers, value: " \t "},
		{name: "handover with missing fields", setting: handovers, value: "[{}]", refuse: true},
		{name: "handover with unknown field", setting: handovers, value: "[" + strings.TrimSuffix(toPerson, "}") + `,"extra":"` + marker + `"}]`, refuse: true, redact: marker},
		{name: "handover with nonstring field", setting: handovers, value: `[{"session":"kept-person-session","from":{"` + marker + `":1},"to":"person:ada@example.org"}]`, refuse: true, redact: marker},
		{name: "handover to a pod without a registrar", setting: handovers, value: `[{"session":"kept-worker-session","from":"person:ada@example.org","to":"account:` + first + `"}]`, refuse: true, redact: first},
		{name: "account pairs sharing an account", setting: pairs, value: first + "=" + second + "\t" + second + "=" + third},
		{name: "blank account pairs", setting: pairs, value: " \t "},
		{name: "account paired with itself", setting: pairs, value: first + "=" + first, refuse: true, redact: first},
		{name: "repeated account pair in reverse order", setting: pairs, value: first + "=" + second + " " + second + "=" + first, refuse: true, redact: first},
		{name: "pair with invalid account", setting: pairs, value: first + "=" + marker, refuse: true, redact: marker},
		{name: "qualified app name and legacy secret name", setting: keys, value: "github.example=" + version + "\tEXAMPLE_APP=" + version},
		{name: "blank KMS app secrets", setting: keys, value: " \t "},
		{name: "KMS app binding without a version", setting: keys, value: "github.example=" + strings.TrimSuffix(version, "/cryptoKeyVersions/2"), refuse: true, redact: "example-ring"},
		{name: "repeated KMS app binding", setting: keys, value: "github.example=" + version + " github.example=" + version, refuse: true, redact: version},
	} {
		t.Run(row.name, func(t *testing.T) {
			refused := ""
			if row.refuse {
				refused = row.setting
			}
			assertGoogleBrokerLegacyRuntime(t, map[string]string{row.setting: row.value}, refused, row.redact)
		})
	}
}

func TestGoogleSecretsBrokerParsesLegacyPersonSettings(t *testing.T) {
	const (
		roster    = "BROKER_PERSON_ROSTER_GROUPS"
		issuer    = "BROKER_PERSON_POD_ISSUER"
		api       = "BROKER_PERSON_POD_API"
		account   = "BROKER_PERSON_POD_ACCOUNT"
		domain    = "BROKER_PERSON_DOMAIN"
		directory = "BROKER_DIRECTORY_ACCOUNT"
		cutoff    = "BROKER_PERSON_POD_ATTESTED_AFTER"
	)
	for _, row := range []struct {
		name, setting, value string
		refuse, redact       string
	}{
		{name: "person pods with a roster and directory reader"},
		{name: "person settings with padding", setting: account, value: " \tpod-reader@example-project.iam.gserviceaccount.com "},
		{name: "person roster with malformed entry", setting: roster, value: "fixture-private-roster", refuse: roster, redact: "fixture-private-roster"},
		{name: "person roster with a different issuer", setting: issuer, value: "fixture-private-issuer", refuse: issuer, redact: "fixture-private-issuer"},
		{name: "person pod API with a path", setting: api, value: "https://cluster.example.org/fixture-private-path", refuse: api, redact: "fixture-private-path"},
		{name: "person pod API with credentials", setting: api, value: "https://fixture-private-password@cluster.example.org", refuse: api, redact: "fixture-private-password"},
		{name: "person pods without a directory reader", setting: directory, value: "", refuse: directory},
		{name: "person domain with a non-ASCII label", setting: domain, value: "café.example.org", refuse: domain, redact: "café"},
		{name: "cutoff for a namespace missing from the roster", setting: cutoff, value: "fixture-private-namespace=2026-01-01T00:00:00Z", refuse: cutoff, redact: "fixture-private-namespace"},
		{name: "person reader also bound to a broker secret", setting: "BROKER_SERVICE_ACCOUNT_SECRETS", value: "POD_READER=pod-reader@example-project.iam.gserviceaccount.com", refuse: account, redact: "pod-reader@example-project.iam.gserviceaccount.com"},
		{name: "directory reader also bound to a broker secret", setting: "BROKER_SERVICE_ACCOUNT_SECRETS", value: "GROUP_READER=group-reader@example-project.iam.gserviceaccount.com", refuse: directory, redact: "group-reader@example-project.iam.gserviceaccount.com"},
	} {
		t.Run(row.name, func(t *testing.T) {
			runtime := map[string]string{
				roster:    "research=research@example.org",
				issuer:    "example-cluster",
				api:       "https://cluster.example.org/",
				account:   "pod-reader@example-project.iam.gserviceaccount.com",
				domain:    "example.org",
				directory: "group-reader@example-project.iam.gserviceaccount.com",
				cutoff:    "research=2026-01-01T00:00:00Z",
			}
			if row.setting != "" {
				runtime[row.setting] = row.value
			}
			assertGoogleBrokerLegacyRuntime(t, runtime, row.refuse, row.redact)
		})
	}
}

func TestGoogleSecretsBrokerConfiguresSourceIPTrustForPodTLS(t *testing.T) {
	inputs := googleBrokerInputs()
	delete(inputs, "ingressClassName")
	inputs["podTlsImage"] = property.New("containers.example/nginx@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	m, _, err := constructGoogleBroker(t, inputs)
	require.NoError(t, err)
	require.Contains(t, googleBrokerEnv(t, m), map[string]any{"name": "BROKER_TRUSTED_PROXY_HEADER", "value": "X-Forwarded-For"})
	policy := m.Named(t, "kubernetes:networking.k8s.io/v1:NetworkPolicy", "sample-broker-ingress-policy")
	rules := normalizedProperty(policy.Inputs["spec"]).(map[string]any)["ingress"].([]any)
	for _, raw := range rules {
		for _, declared := range raw.(map[string]any)["ports"].([]any) {
			require.NotEqualValues(t, 13380, declared.(map[string]any)["port"], "pod clients must go through the TLS proxy")
		}
	}
}

func TestGoogleSecretsBrokerKeepsExistingProducerListeners(t *testing.T) {
	inputs := googleBrokerInputs()
	delete(inputs, "ingressClassName")
	inputs["existingService"] = property.New(true)
	inputs["podTlsImage"] = property.New("containers.example/nginx@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	inputs["podTlsProxyProtocolCidrs"] = stringArray("127.0.0.2/32")
	inputs["ingressCidrs"] = stringArray("198.51.100.64/28")
	inputs["machineLoginUrl"] = property.New("https://dispatch.example.org/login")
	inputs["edge"] = property.New(property.NewMap(map[string]property.Value{
		"url":             property.New("https://edge.example.org"),
		"machineLoginUrl": property.New("https://dispatch.example.org/edge-login"),
		"ingressCidrs":    stringArray("127.0.0.4/32"),
	}))
	inputs["airlock"] = property.New(property.NewMap(map[string]property.Value{
		"profiles":         property.New(`{"profiles":[]}`),
		"proxyUrl":         property.New("http://proxy.example.org:13381"),
		"caCertificate":    property.New(googleBrokerTestCertificate(t)),
		"existingCaSecret": property.New("example-ca"),
		"clusterRanges":    stringArray("10.12.0.0/16"),
	}))
	m, _, err := constructGoogleBroker(t, inputs)
	require.NoError(t, err)
	require.NotContains(t, m.Types(), "kubernetes:core/v1:Service", "the existing producers still own their Services")
	env := googleBrokerEnv(t, m)
	for _, entry := range env {
		for _, setting := range []string{"BROKER_AIRLOCK_LISTEN_ADDR", "BROKER_EDGE_LISTEN_ADDR"} {
			item := entry.(map[string]any)
			if item["name"] == setting {
				require.True(t, strings.HasPrefix(item["value"].(string), "127.0.0.1:"), "%s must be reachable only through its producer", setting)
			}
		}
	}
	require.Contains(t, env, map[string]any{"name": "BROKER_EDGE_URL", "value": inputs["edge"].AsMap().AsMap()["url"].AsString()})
	policy := m.Named(t, "kubernetes:networking.k8s.io/v1:NetworkPolicy", "sample-broker-ingress-policy")
	rules := normalizedProperty(policy.Inputs["spec"]).(map[string]any)["ingress"].([]any)
	source := func(port float64, cidr string) bool {
		for _, raw := range rules {
			rule := raw.(map[string]any)
			for _, declared := range rule["ports"].([]any) {
				if declared.(map[string]any)["port"] != port {
					continue
				}
				for _, rawPeer := range rule["from"].([]any) {
					if block, ok := rawPeer.(map[string]any)["ipBlock"].(map[string]any); ok && block["cidr"] == cidr {
						return true
					}
				}
			}
		}
		return false
	}
	require.True(t, source(8443, "127.0.0.2/32"))
	require.True(t, source(13381, "127.0.0.2/32"))
	require.True(t, source(13383, "127.0.0.4/32"))
	require.False(t, source(13383, "127.0.0.2/32"))
	proxy := m.Named(t, "kubernetes:core/v1:ConfigMap", "sample-broker-tls-config")
	config := proxy.Inputs["data"].ObjectValue()["nginx.conf"].StringValue()
	if path := os.Getenv("BROKER_TEST_NGINX_CONFIG_OUT"); path != "" {
		require.NoError(t, os.WriteFile(path, []byte(config), 0o600))
	}
}

func TestGoogleSecretsBrokerRefusesAnUnboundedProxyProtocolSource(t *testing.T) {
	inputs := googleBrokerInputs()
	delete(inputs, "ingressClassName")
	inputs["podTlsImage"] = property.New("containers.example/nginx@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	inputs["podTlsProxyProtocolCidrs"] = stringArray("0.0.0.0/0")
	m, _, err := constructGoogleBroker(t, inputs)
	require.Error(t, err)
	require.Empty(t, m.Types())
	inputs["podTlsProxyProtocolCidrs"] = stringArray("198.51.100.8/32")
	m, _, err = constructGoogleBroker(t, inputs)
	require.NoError(t, err)
	require.NotEmpty(t, m.Types())
}

func TestGoogleSecretsBrokerMountsNumberedExchangeAccounts(t *testing.T) {
	inputs := googleBrokerInputs()
	delete(inputs, "signIn")
	inputs["kubernetesIssuer"] = property.New("https://issuer.example.org")
	inputs["kubernetesAudience"] = property.New("test-broker")
	version := "projects/fixture-secrets/secrets/example-exchange/versions/19"
	inputs["exchangeAccountsSecretVersion"] = property.New(version).WithDependencies([]resource.URN{upstream})
	inputs["settings"] = property.New(property.NewMap(map[string]property.Value{
		"exchange": property.New(property.NewMap(map[string]property.Value{"audience": property.New("test-exchange")})),
	}))
	m, _, err := constructGoogleBroker(t, inputs)
	require.NoError(t, err)
	class := m.One(t, "kubernetes:secrets-store.csi.x-k8s.io/v1:SecretProviderClass")
	selection := class.Inputs["spec"].ObjectValue()["parameters"].ObjectValue()["secrets"].StringValue()
	require.Contains(t, selection, version)
	require.Contains(t, class.RPC.GetPropertyDependencies()["spec"].GetUrns(), string(upstream))
	grant := m.One(t, "gcp:secretmanager/secretIamMember:SecretIamMember")
	require.Equal(t, strings.Split(version, "/versions/")[0], grant.Inputs["secretId"].StringValue())
	template := googleBrokerPodTemplate(t, m)
	require.Contains(t, template["metadata"].(map[string]any)["annotations"], "envoy-infra/exchange-accounts-version")
	pod := template["spec"].(map[string]any)
	container := pod["containers"].([]any)[0].(map[string]any)
	command := container["command"].([]any)
	require.GreaterOrEqual(t, len(command), 5)
	require.Equal(t, "/bin/sh", command[0])
	require.Contains(t, selection, filepath.Base(command[4].(string)))
	require.Contains(t, container["volumeMounts"], map[string]any{
		"name": "exchange-accounts", "mountPath": filepath.Dir(command[4].(string)), "readOnly": true,
	})
	require.Contains(t, googleBrokerEnv(t, m), map[string]any{"name": "BROKER_EXCHANGE_K8S_AUDIENCE", "value": "test-exchange"})

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "envoy-broker"), []byte("#!/bin/sh\nprintf 'broker received %s\\n' \"$BROKER_EXCHANGE_ACCOUNTS\"\n"), 0o700))
	file := filepath.Join(dir, "accounts")
	const accounts = "system:serviceaccount:tenant:worker=TEST=reader@example.org"
	run := func() ([]byte, error) {
		cmd := exec.Command("/bin/sh", "-c", command[2].(string), command[3].(string), file)
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
		return cmd.CombinedOutput()
	}
	require.NoError(t, os.WriteFile(file, []byte(accounts+"\n"), 0o600))
	out, err := run()
	require.NoError(t, err)
	require.Equal(t, "broker received "+accounts+"\n", string(out))
	require.NoError(t, os.WriteFile(file, []byte(" \n\t"), 0o600))
	out, err = run()
	require.Error(t, err)
	require.NotContains(t, string(out), "broker received")
}

func TestGoogleSecretsBrokerChecksForAMissingScheduledDatabaseBackup(t *testing.T) {
	inputs := googleBrokerInputs()
	database := inputs["database"].AsMap().AsMap()
	database["project"] = property.New("sample-database")
	database["backupStartTime"] = property.New("19:30")
	inputs["database"] = property.New(property.NewMap(database))
	m, _, err := constructGoogleBroker(t, inputs)
	require.NoError(t, err)
	success := m.Named(t, "gcp:logging/metric:Metric", "sample-broker-backup-successes")
	require.Equal(t, database["project"].AsString(), success.Inputs["project"].StringValue())
	filter := success.Inputs["filter"].StringValue()
	googleBrokerBackupFilterAccepts(t, filter, "sample-database", "kept-sql-instance", "STATUS_SUCCEEDED")
	policy := m.Named(t, "gcp:monitoring/alertPolicy:AlertPolicy", "sample-broker-alert-backup-missing")
	conditions := normalizedProperty(policy.Inputs["conditions"]).([]any)
	require.Len(t, conditions, 1)
	query := conditions[0].(map[string]any)["conditionPrometheusQueryLanguage"].(map[string]any)["query"].(string)
	require.NotEmpty(t, query)
	require.Equal(t, true, conditions[0].(map[string]any)["conditionPrometheusQueryLanguage"].(map[string]any)["disableMetricValidation"], "the success time series may not exist when the alert is first deployed")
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
	filter := backupMetric.Inputs["filter"].StringValue()
	googleBrokerBackupFilterAccepts(t, filter, "sample-database", "kept-sql-instance", "STATUS_FAILED", "STATUS_SKIPPED")
	backupAlert := m.Named(t, "gcp:monitoring/alertPolicy:AlertPolicy", "sample-broker-alert-backup")
	require.Equal(t, "sample-secrets", backupAlert.Inputs["project"].StringValue())
	backupConditions := normalizedProperty(backupAlert.Inputs["conditions"]).([]any)
	require.Len(t, backupConditions, 1)
	backupThreshold := backupConditions[0].(map[string]any)["conditionThreshold"].(map[string]any)
	require.Contains(t, backupThreshold["filter"], backupMetric.Inputs["name"].StringValue())
	require.Contains(t, backupThreshold["filter"], database["project"].AsString())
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
	require.Error(t, err)
	require.Empty(t, m.Types())
	inputs["secretPrefix"] = property.New("bounded-")
	m, _, err = constructGoogleBroker(t, inputs)
	require.NoError(t, err)
	require.NotEmpty(t, m.Types())
}

func TestGoogleSecretsBrokerRefusesAnInlineClientSecret(t *testing.T) {
	inputs := googleBrokerInputs()
	inputs["runtimeEnvironment"] = property.New(property.NewMap(map[string]property.Value{
		"BROKER_SIGNIN_CLIENT_SECRET": property.New("inline-fixture"),
	}))
	m, _, err := constructGoogleBroker(t, inputs)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "inline-fixture")
	require.Empty(t, m.Types())
}

func TestGoogleSecretsBrokerScopesAccessAndMonitorsTheTLSAddress(t *testing.T) {
	inputs := googleBrokerInputs()
	inputs["metricsNamespaces"] = stringArray("metrics-west", "metrics-central")
	inputs["secretAccessExclusions"] = stringArray("tenant-fixture-private")
	inputs["googleAudience"] = property.New("fixture-api-client")
	inputs["runtimeEnvironment"] = property.New(property.NewMap(map[string]property.Value{
		"BROKER_SIGNIN_DEVICE_AUDIENCE": property.New("fixture-device-client"),
		"BROKER_VM_SERVICES":            property.New("fixture-device=fixture-device@example-project.iam.gserviceaccount.com"),
		"BROKER_VM_UNIQUE_IDS":          property.New("fixture-device@example-project.iam.gserviceaccount.com=100000000000000000001"),
	}))
	m, _, err := constructGoogleBroker(t, inputs)
	require.NoError(t, err)

	access := m.Named(t, "gcp:projects/iAMMember:IAMMember", "sample-broker-secret-accessor")
	require.Equal(t, "principal://iam.googleapis.com/projects/700000000081/locations/global/workloadIdentityPools/sample-secrets.svc.id.goog/subject/ns/sample-tenant/sa/sample-broker-service-account", access.Inputs["member"].StringValue())
	condition := access.Inputs["condition"].ObjectValue()
	expression := condition["expression"].StringValue()
	storePath := fmt.Sprintf("projects/%s/secrets/", inputs["projectNumber"].AsString())
	require.Contains(t, expression, fmt.Sprintf(`resource.name.startsWith(%q)`, storePath+inputs["secretPrefix"].AsString()))
	excluded := storePath + "tenant-fixture-private"
	require.Contains(t, expression, fmt.Sprintf(`resource.name != %q`, excluded))
	require.Contains(t, expression, fmt.Sprintf(`!resource.name.startsWith(%q)`, excluded+"/"))
	require.NotContains(t, expression, fmt.Sprintf(`!resource.name.startsWith(%q)`, excluded))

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

	probe := m.Named(t, "kubernetes:batch/v1:CronJob", "sample-broker-probe")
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
	var namespaces []string
	for _, raw := range collectors {
		match := raw.(map[string]any)["namespaceSelector"].(map[string]any)["matchLabels"].(map[string]any)
		namespaces = append(namespaces, match["kubernetes.io/metadata.name"].(string))
	}
	require.ElementsMatch(t, []string{"metrics-west", "metrics-central"}, namespaces)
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
	publicCA := googleBrokerTestCertificate(t)
	inputs["airlock"] = property.New(property.NewMap(map[string]property.Value{
		"profiles":          property.New(`{"profiles":[]}`),
		"proxyUrl":          property.New("http://broker.sample-tenant.svc:13381"),
		"caCertificate":     property.New(publicCA).WithSecret(true),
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
	require.Equal(t, publicCA, authority.AsString())
	ca := m.Named(t, "kubernetes:core/v1:ConfigMap", "sample-broker-airlock-public-ca")
	require.Equal(t, "sample-dispatch", ca.Inputs["metadata"].ObjectValue()["namespace"].StringValue())
	require.Equal(t, publicCA, normalizedProperty(ca.Inputs["data"]).(map[string]any)["ca.crt"])

	service := m.One(t, "kubernetes:core/v1:Service")
	ports := normalizedProperty(service.Inputs["spec"]).(map[string]any)["ports"].([]any)
	pod := googleBrokerPodTemplate(t, m)["spec"].(map[string]any)
	var tlsPort any
	for _, raw := range pod["initContainers"].([]any) {
		container := raw.(map[string]any)
		if container["name"] == "tls-terminator" {
			tlsPort = container["ports"].([]any)[0].(map[string]any)["containerPort"]
		}
	}
	require.NotNil(t, tlsPort, "HTTPS must reach the TLS sidecar")
	require.Len(t, ports, 2)
	https := ports[0].(map[string]any)
	require.Equal(t, "https", https["name"])
	require.EqualValues(t, 443, https["port"])
	require.Equal(t, tlsPort, https["targetPort"])
	airlock := ports[1].(map[string]any)
	address, parseErr := url.Parse(inputs["airlock"].AsMap().AsMap()["proxyUrl"].AsString())
	require.NoError(t, parseErr)
	publicPort, parseErr := strconv.Atoi(address.Port())
	require.NoError(t, parseErr)
	require.Equal(t, "airlock", airlock["name"])
	require.EqualValues(t, publicPort, airlock["port"])
	var listen string
	for _, raw := range googleBrokerEnv(t, m) {
		entry := raw.(map[string]any)
		if entry["name"] == "BROKER_AIRLOCK_LISTEN_ADDR" {
			listen = entry["value"].(string)
		}
	}
	require.True(t, strings.HasSuffix(listen, fmt.Sprintf(":%v", airlock["targetPort"])), "Airlock's Service port must reach the broker's proxy listener")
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
