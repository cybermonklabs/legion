package gcp_test

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"
)

func googleBrokerTestCertificate(t *testing.T) string {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
}

func TestGoogleSecretsBrokerChecksLiteralAdoptionBeforeRegistration(t *testing.T) {
	for _, fixture := range []struct {
		name   string
		change func(map[string]property.Value)
	}{
		{"latest sign-in version", func(inputs map[string]property.Value) {
			signIn := inputs["signIn"].AsMap().AsMap()
			signIn["secretVersion"] = property.New("projects/sample-secrets/secrets/sample-oauth/versions/latest")
			inputs["signIn"] = property.New(property.NewMap(signIn))
		}},
		{"invalid existing database address", func(inputs map[string]property.Value) {
			inputs["database"] = property.New(property.NewMap(map[string]property.Value{
				"instanceName": property.New("existing-instance"), "existingInstance": property.New(true),
				"privateAddress": property.New("10.0.0.0/24"), "existingUrlSecret": property.New("existing-database"),
			}))
		}},
		{"misspelled physical name key", func(inputs map[string]property.Value) {
			inputs["names"] = property.New(property.NewMap(map[string]property.Value{"serviceAcccount": property.New("existing-account")}))
		}},
		{"wildcard alias key", func(inputs map[string]property.Value) {
			inputs["adopt"] = property.New(property.NewMap(map[string]property.Value{"database*": property.New("old-instance")}))
		}},
		{"invalid legacy binding", func(inputs map[string]property.Value) {
			inputs["runtimeEnvironment"] = property.New(property.NewMap(map[string]property.Value{
				"BROKER_SERVICE_ACCOUNT_MINT_SOURCES": property.New("READ_TEST=fixture@example-project.iam.gserviceaccount.com"),
			}))
		}},
		{"CA bundle contains a second noncertificate PEM block", func(inputs map[string]property.Value) {
			inputs["airlock"] = property.New(property.NewMap(map[string]property.Value{
				"profiles": property.New(`{"profiles":[]}`), "proxyUrl": property.New("http://proxy.example.org:13381"),
				"caCertificate":    property.New(googleBrokerTestCertificate(t) + string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("synthetic")}))),
				"existingCaSecret": property.New("example-ca"), "clusterRanges": stringArray("10.12.0.0/16"),
			}))
		}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			inputs := googleBrokerInputs()
			fixture.change(inputs)
			m, _, err := constructGoogleBroker(t, inputs)
			require.Error(t, err)
			require.Empty(t, m.Types(), "pure validation must run before any cloud or Kubernetes child registers")
		})
	}
	m, _, err := constructGoogleBroker(t, googleBrokerInputs())
	require.NoError(t, err)
	require.NotEmpty(t, m.Types())
}

func TestGoogleSecretsBrokerKeyAndNamespaceProtectTheStore(t *testing.T) {
	m, _, err := constructGoogleBroker(t, googleBrokerInputs())
	require.NoError(t, err)
	for _, token := range []string{"gcp:kms/cryptoKeyIAMMember:CryptoKeyIAMMember", "kubernetes:core/v1:Namespace"} {
		child := m.One(t, token)
		require.True(t, child.RPC.GetProtect(), token)
		require.True(t, child.RPC.GetRetainOnDelete(), token)
	}
}

func TestGoogleSecretsBrokerMonitorsAnExistingDatabaseWithAKnownWindow(t *testing.T) {
	inputs := googleBrokerInputs()
	inputs["database"] = property.New(property.NewMap(map[string]property.Value{
		"instanceName": property.New("existing-instance"), "project": property.New("sample-database"),
		"existingInstance": property.New(true), "privateAddress": property.New("10.23.4.71"),
		"existingUrlSecret": property.New("existing-database"), "backupStartTime": property.New("19:30"),
	}))
	m, _, err := constructGoogleBroker(t, inputs)
	require.NoError(t, err)
	require.NotContains(t, m.Types(), "gcp:sql/databaseInstance:DatabaseInstance")
	var monitored bool
	for _, r := range m.Registrations() {
		if r.Type != "gcp:logging/metric:Metric" {
			continue
		}
		if r.Inputs["project"].StringValue() == "sample-database" && strings.Contains(r.Inputs["filter"].StringValue(), "projects/sample-database/instances/existing-instance") {
			monitored = true
		}
	}
	require.True(t, monitored, "the broker must monitor the existing database without creating an instance")
}
