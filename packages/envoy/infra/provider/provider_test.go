package provider_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/blang/semver"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/integration"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	pproperty "github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/infra/provider"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/testnats"
)

func schemaJSON(t *testing.T) string {
	t.Helper()
	prov, err := provider.New()
	require.NoError(t, err)
	server, err := integration.NewServer(t.Context(), "envoy-infra", semver.MustParse("0.0.1"),
		integration.WithProvider(prov))
	require.NoError(t, err)
	resp, err := server.GetSchema(p.GetSchemaRequest{})
	require.NoError(t, err)
	return resp.Schema
}

type schemaProperty struct {
	Type   string `json:"type"`
	Secret bool   `json:"secret"`
	Plain  bool   `json:"plain"`
	Ref    string `json:"$ref"`
	Items  struct {
		Type string `json:"type"`
		Ref  string `json:"$ref"`
	} `json:"items"`
	AdditionalProperties struct {
		Type string `json:"type"`
	} `json:"additionalProperties"`
}

type schemaObject struct {
	Type       string                    `json:"type"`
	Properties map[string]schemaProperty `json:"properties"`
	Required   []string                  `json:"required"`
}

type schema struct {
	PluginDownloadURL string `json:"pluginDownloadURL"`
	Language          struct {
		Go struct {
			ImportBasePath string `json:"importBasePath"`
		} `json:"go"`
	} `json:"language"`
	Functions map[string]json.RawMessage `json:"functions"`
	Resources map[string]struct {
		IsComponent     bool                      `json:"isComponent"`
		InputProperties map[string]schemaProperty `json:"inputProperties"`
		RequiredInputs  []string                  `json:"requiredInputs"`
		Properties      map[string]schemaProperty `json:"properties"`
		Required        []string                  `json:"required"`
	} `json:"resources"`
	Types map[string]schemaObject `json:"types"`
}

func servedSchema(t *testing.T) schema {
	t.Helper()
	var s schema
	require.NoError(t, json.Unmarshal([]byte(schemaJSON(t)), &s))
	return s
}

// If this test fails because it is brittle, delete it.
func TestSchemaNamesTheReleaseDownloadURLAndTheGoImportPath(t *testing.T) {
	s := servedSchema(t)
	require.Equal(t, "https://github.com/cybermonklabs/legion/releases/download/envoy-infra-v${VERSION}", s.PluginDownloadURL)
	require.Equal(t, "github.com/sjawhar/envoy/infra/sdk/go/envoyinfra", s.Language.Go.ImportBasePath)
}

// If this test fails because it is brittle, delete it.
func TestSchemaTypes(t *testing.T) {
	s := servedSchema(t)
	protected := s.Types["envoy-infra:gcp:ProtectedConsumers"]
	require.ElementsMatch(t, []string{"projects", "listenerMachineIds"}, slices.Collect(maps.Keys(protected.Properties)))
	require.ElementsMatch(t, []string{"projects", "listenerMachineIds"}, protected.Required)
	for name, field := range protected.Properties {
		require.Equal(t, "array", field.Type, name)
		require.Equal(t, "string", field.Items.Type, name)
		require.False(t, field.Secret, name)
	}
	callout := s.Types["envoy-infra:nats:AuthCallout"]
	require.ElementsMatch(t, []string{"issuer", "xkey", "serviceUser"}, slices.Collect(maps.Keys(callout.Properties)))
	require.ElementsMatch(t, []string{"issuer", "xkey", "serviceUser"}, callout.Required)
	token := s.Types["envoy-infra:gcp:DispatchLegionStateToken"]
	require.ElementsMatch(t, []string{"project", "stateUrl", "secret"}, token.Required)
	require.True(t, token.Properties["secret"].Secret)
	require.False(t, token.Properties["stateUrl"].Secret)
	client := s.Types["envoy-infra:aws:TaskClient"]
	require.ElementsMatch(t, []string{"key", "securityGroupId"}, slices.Collect(maps.Keys(client.Properties)))
	require.ElementsMatch(t, []string{"key", "securityGroupId"}, client.Required)
	for _, component := range []string{"envoy-infra:aws:NatsService", "envoy-infra:aws:WebhookListener"} {
		require.Equal(t, "#/types/envoy-infra:aws:TaskClient", s.Resources[component].InputProperties["clients"].Items.Ref)
	}
}

func TestSchemaKeepsEveryNameItServes(t *testing.T) {
	s := servedSchema(t)
	require.Subset(t, slices.Collect(maps.Keys(s.Functions)), []string{"envoy-infra:index:declaredGraphDigest"})
	require.Subset(t, slices.Collect(maps.Keys(s.Resources)), []string{
		"envoy-infra:aws:Dispatch",
		"envoy-infra:aws:EventStore",
		"envoy-infra:aws:NatsService",
		"envoy-infra:aws:RoleService",
		"envoy-infra:aws:SecretsBroker",
		"envoy-infra:aws:WebhookIntake",
		"envoy-infra:aws:WebhookListener",
		"envoy-infra:gcp:ClusteredNatsHub",
		"envoy-infra:gcp:Dispatch",
		"envoy-infra:gcp:EventStore",
		"envoy-infra:gcp:Fanout",
		"envoy-infra:gcp:NatsHub",
		"envoy-infra:gcp:WebhookIntake",
		"envoy-infra:host:Listener",
		"envoy-infra:index:CensusGate",
	})
	require.Subset(t, slices.Collect(maps.Keys(s.Types)), []string{
		"envoy-infra:aws:Authorization",
		"envoy-infra:aws:DispatchBroker",
		"envoy-infra:aws:DispatchDatabaseServer",
		"envoy-infra:aws:DispatchEventStore",
		"envoy-infra:aws:DispatchListener",
		"envoy-infra:aws:DispatchPeer",
		"envoy-infra:aws:DispatchPrivateDns",
		"envoy-infra:aws:DispatchSignIn",
		"envoy-infra:aws:DispatchTailnet",
		"envoy-infra:aws:SecretsBrokerAccessLogs",
		"envoy-infra:aws:SecretsBrokerAccessTag",
		"envoy-infra:aws:SecretsBrokerDatabase",
		"envoy-infra:aws:SecretsBrokerPrivateDns",
		"envoy-infra:aws:SecretsBrokerTailnet",
		"envoy-infra:aws:TaskClient",
		"envoy-infra:aws:User",
		"envoy-infra:gcp:ClusteredHubGkeCluster",
		"envoy-infra:gcp:ClusteredHubListener",
		"envoy-infra:gcp:ClusteredHubRouteAuthorization",
		"envoy-infra:gcp:ClusteredHubTailnet",
		"envoy-infra:gcp:ClusteredHubWebsocket",
		"envoy-infra:gcp:DispatchAutoscaler",
		"envoy-infra:gcp:DispatchCluster",
		"envoy-infra:gcp:DispatchConnectionBudget",
		"envoy-infra:gcp:DispatchEventStore",
		"envoy-infra:gcp:DispatchLegionStateToken",
		"envoy-infra:gcp:DispatchPoolSizes",
		"envoy-infra:gcp:DispatchProcess",
		"envoy-infra:gcp:DispatchRole",
		"envoy-infra:gcp:EventStoreBackup",
		"envoy-infra:gcp:HubListener",
		"envoy-infra:gcp:NatsUser",
		"envoy-infra:gcp:Permissions",
		"envoy-infra:gcp:ProtectedConsumers",
		"envoy-infra:gcp:SessionUser",
		"envoy-infra:gcp:TailnetIdentity",
		"envoy-infra:host:Adopt",
		"envoy-infra:host:Watchdog",
		"envoy-infra:index:CensusLive",
		"envoy-infra:nats:AuthCallout",
		"envoy-infra:nats:Rules",
	})
}

func TestSchemaServesGoogleSecretsBrokerAdoptionAndCredentials(t *testing.T) {
	const component = "envoy-infra:gcp:SecretsBroker"
	s := servedSchema(t)
	broker, exists := s.Resources[component]
	require.True(t, exists)
	require.True(t, broker.IsComponent)
	require.Contains(t, broker.InputProperties, "adopt")
	require.Contains(t, broker.Properties, "caConfigMapName")
	inputProperty := func(fields map[string]schemaProperty, name string) schemaProperty {
		t.Helper()
		property, exists := fields[name]
		require.True(t, exists, "schema property %s", name)
		return property
	}
	resolveObject := func(ref, path string) schemaObject {
		t.Helper()
		name, local := strings.CutPrefix(ref, "#/types/")
		require.True(t, local, "%s must reference a type in the broker provider", path)
		declared, exists := s.Types[name]
		require.True(t, exists, "the schema resolves %s to %s", path, name)
		require.Equal(t, "object", declared.Type, path)
		return declared
	}
	inputField := func(input, field string) schemaProperty {
		t.Helper()
		property := inputProperty(broker.InputProperties, input)
		return inputProperty(resolveObject(property.Ref, input).Properties, field)
	}
	settings := resolveObject(inputProperty(broker.InputProperties, "settings").Ref, "settings")
	require.NotContains(t, broker.RequiredInputs, "settings")
	require.Empty(t, settings.Required)
	aws, exists := s.Resources["envoy-infra:aws:SecretsBroker"]
	require.True(t, exists)
	require.False(t, inputField("database", "network").Plain, "an installer may pass a network output")
	require.False(t, inputField("signIn", "secretVersion").Plain, "an installer may pass a secret version output")
	require.True(t, inputField("airlock", "caPrivateKey").Secret)
	require.False(t, inputField("airlock", "caCertificate").Secret)

	const (
		project     = "example-broker"
		appName     = "adopted-broker"
		oldSQL      = "urn:pulumi:s::p::fixture:index:FormerBroker$gcp:sql/databaseInstance:DatabaseInstance::retained-sql"
		instance    = "retained-instance"
		network     = "projects/example-broker/global/networks/broker-network"
		networkURN  = resource.URN("urn:pulumi:s::p::gcp:compute/network:Network::broker-network")
		oauthSecret = "projects/example-broker/secrets/oauth-login"
		version     = oauthSecret + "/versions/17"
		versionURN  = resource.URN("urn:pulumi:s::p::gcp:secretmanager/secretVersion:SecretVersion::oauth-login-v17")
		publicCA    = "dispatch-broker-ca"
		service     = "fixture-reader"
		account     = "system:serviceaccount:fixture-client:reader"
	)
	const (
		caller       = "dispatch"
		apiAccount   = "system:serviceaccount:fixture-client:dispatch"
		launcher     = "fixture-launcher"
		registrar    = "system:serviceaccount:fixture-client:launcher"
		audience     = "fixture-exchange"
		personPod    = "system:serviceaccount:fixture-client:person"
		person       = "fixture@example.org"
		readSession  = "fixture-read-session"
		jobPod       = "system:serviceaccount:fixture-client:job"
		jobProject   = "FIXTURE"
		otherProject = "EXAMPLE"
		listenerID   = "fixture listener"
		otherID      = "fixture-listener-backup"
	)
	certificate, privateKey := brokerFixtureCA(t)
	object := func(fields map[string]pproperty.Value) pproperty.Value {
		return pproperty.New(pproperty.NewMap(fields))
	}
	entry := func(fields map[string]string) pproperty.Value {
		input := make(map[string]pproperty.Value, len(fields))
		for key, value := range fields {
			input[key] = pproperty.New(value)
		}
		return pproperty.New(pproperty.NewArray([]pproperty.Value{object(input)}))
	}
	stringArray := func(values ...string) pproperty.Value {
		items := make([]pproperty.Value, 0, len(values))
		for _, value := range values {
			items = append(items, pproperty.New(value))
		}
		return pproperty.New(pproperty.NewArray(items))
	}
	bindings := map[string]pproperty.Value{
		"apiAccountBindings": entry(map[string]string{"caller": caller, "account": apiAccount}),
		"serviceBindings":    entry(map[string]string{"service": service, "account": account}),
		"podRegistrars":      entry(map[string]string{"registrar": registrar, "pod": account}),
		"serviceEnrollers":   entry(map[string]string{"enroller": launcher, "service": service}),
	}
	for name := range bindings {
		item := inputProperty(settings.Properties, name).Items.Ref
		require.Equal(t, item, inputProperty(aws.InputProperties, name).Items.Ref, name)
		resolveObject(item, "settings."+name+"[]")
	}
	exchangeProperty := inputProperty(settings.Properties, "exchange")
	require.Equal(t, exchangeProperty.Ref, inputProperty(aws.InputProperties, "exchange").Ref)
	resolveObject(exchangeProperty.Ref, "settings.exchange")

	brokerSettings := maps.Clone(bindings)
	brokerSettings["serviceLogins"] = object(map[string]pproperty.Value{registrar: pproperty.New(launcher)})
	brokerSettings["exchange"] = object(map[string]pproperty.Value{
		"audience":     pproperty.New(audience),
		"accounts":     entry(map[string]string{"account": personPod, "project": jobProject, "person": person}),
		"readAccounts": entry(map[string]string{"account": account, "service": service, "session": readSession}),
		"jobAccounts": pproperty.New(pproperty.NewArray([]pproperty.Value{object(map[string]pproperty.Value{
			"account": pproperty.New(jobPod), "projects": stringArray("public", jobProject, otherProject),
		})})),
	})
	brokerSettings["nats"] = object(map[string]pproperty.Value{
		"legionProjects":     stringArray(jobProject, otherProject),
		"listenerMachineIds": stringArray(listenerID, otherID),
	})
	inputs := map[string]pproperty.Value{
		"project":            pproperty.New(project),
		"projectNumber":      pproperty.New("700000000081"),
		"region":             pproperty.New("us-central1"),
		"namespace":          pproperty.New("broker"),
		"clusterName":        pproperty.New("example-cluster"),
		"image":              pproperty.New("registry.example/cipher@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"),
		"cloudSqlProxyImage": pproperty.New("registry.example/sql-proxy@sha256:abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"),
		"hostname":           pproperty.New("broker.example.org"),
		"secretPrefix":       pproperty.New("fixture-broker-"),
		"tlsSecretName":      pproperty.New("existing-https-certificate"),
		"ingressClassName":   pproperty.New("private"),
		"ingressNamespace":   pproperty.New("ingress"),
		"existingKmsKey":     pproperty.New("projects/example-broker/locations/global/keyRings/broker/cryptoKeys/secrets"),
		"kubernetesIssuer":   pproperty.New("https://issuer.example.org"),
		"kubernetesAudience": pproperty.New("fixture-broker"),
		"nats": object(map[string]pproperty.Value{
			"urls":              stringArray("nats://fixture-hub.example.org:4222"),
			"seedVersion":       pproperty.New("projects/example-broker/secrets/nats-user/versions/1"),
			"issuerSeedVersion": pproperty.New("projects/example-broker/secrets/nats-issuer/versions/2"),
			"xkeySeedVersion":   pproperty.New("projects/example-broker/secrets/nats-curve/versions/3"),
		}),
		"settings": object(brokerSettings),
		"adopt": object(map[string]pproperty.Value{
			"databaseInstance": pproperty.New(oldSQL),
			"deployment":       pproperty.New("former-root-broker"),
		}),
		"names": object(map[string]pproperty.Value{"airlockPublicCA": pproperty.New(publicCA)}),
		"database": object(map[string]pproperty.Value{
			"instanceName": pproperty.New(instance),
			"network":      pproperty.New(network).WithDependencies([]resource.URN{networkURN}),
		}),
		"signIn": object(map[string]pproperty.Value{
			"issuer":        pproperty.New("https://accounts.google.com"),
			"clientId":      pproperty.New("fixture-oauth-client"),
			"domain":        pproperty.New("example.org"),
			"secretVersion": pproperty.New(version).WithDependencies([]resource.URN{versionURN}),
		}),
		"airlock": object(map[string]pproperty.Value{
			"profiles":      pproperty.New(`{"profiles":[]}`),
			"proxyUrl":      pproperty.New("http://broker.broker.svc:13381"),
			"clusterRanges": pproperty.New(pproperty.NewArray([]pproperty.Value{pproperty.New("10.40.0.0/20")})),
			"caCertificate": pproperty.New(certificate).WithSecret(true),
			"caPrivateKey":  pproperty.New(privateKey),
		}),
	}
	m := &pulumitest.Mocks{
		Computed: func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
			switch args.TypeToken {
			case "gcp:sql/databaseInstance:DatabaseInstance":
				return "", resource.PropertyMap{
					"connectionName":   resource.NewProperty(project + ":us-central1:" + instance),
					"privateIpAddress": resource.NewProperty("10.80.4.19"),
				}
			case "random:index/randomPassword:RandomPassword":
				return "", resource.PropertyMap{"result": resource.MakeSecret(resource.NewProperty("independent-fixture-password"))}
			default:
				return "", nil
			}
		},
	}
	providers := map[tokens.Package]p.ProviderReference{
		"gcp":        {Urn: "urn:pulumi:s::p::pulumi:providers:gcp::fixture-gcp", ID: "fixture-gcp-id"},
		"kubernetes": {Urn: "urn:pulumi:s::p::pulumi:providers:kubernetes::fixture-kube", ID: "fixture-kube-id"},
		"random":     {Urn: "urn:pulumi:s::p::pulumi:providers:random::fixture-random", ID: "fixture-random-id"},
	}
	result, err := pulumitest.Construct(t, m, component, appName, inputs, false, providers)
	require.NoError(t, err)
	m.One(t, component)

	database := m.One(t, "gcp:sql/databaseInstance:DatabaseInstance")
	require.Equal(t, instance, database.Inputs["name"].StringValue())
	require.True(t, database.RPC.GetProtect())
	require.Len(t, database.RPC.GetAliases(), 1)
	require.Equal(t, oldSQL, database.RPC.GetAliases()[0].GetUrn())
	ip := database.Inputs["settings"].ObjectValue()["ipConfiguration"].ObjectValue()
	require.Equal(t, network, ip["privateNetwork"].StringValue())
	require.Contains(t, database.RPC.GetPropertyDependencies()["settings"].GetUrns(), string(networkURN))
	require.NotContains(t, database.RPC.GetPropertyDependencies()["settings"].GetUrns(), string(versionURN))

	deployment := m.One(t, "kubernetes:apps/v1:Deployment")
	pod := deployment.Inputs["spec"].ObjectValue()["template"].ObjectValue()["spec"].ObjectValue()
	env := make(map[string]string)
	for _, container := range pod["containers"].ArrayValue() {
		fields := container.ObjectValue()
		if fields["name"].StringValue() != "envoy-broker" {
			continue
		}
		for _, entry := range fields["env"].ArrayValue() {
			fields := entry.ObjectValue()
			if value := fields["value"]; value.IsString() {
				name := fields["name"].StringValue()
				env[name] = value.StringValue()
			}
		}
	}
	seedDir := t.TempDir()
	require.NoError(t, testnats.NewCalloutKeys(t).WriteSeeds(seedDir))
	mounts := map[string]string{
		"BROKER_NATS_SEED_FILE":            "service.seed",
		"BROKER_NATS_ISSUER_SEED_FILE":     "issuer.seed",
		"BROKER_NATS_XKEY_SEED_FILE":       "xkey.seed",
		"BROKER_SIGNIN_CLIENT_SECRET_FILE": "client-secret",
	}
	require.NoError(t, os.WriteFile(filepath.Join(seedDir, "client-secret"), []byte("fixture-oauth-credential"), 0o600))
	for setting, path := range mounts {
		require.NotEmpty(t, env[setting], "%s must name a mounted file", setting)
		env[setting] = filepath.Join(seedDir, path)
	}
	env["BROKER_DATABASE_URL"] = "postgres://fixture:fixture@127.0.0.1:5432/fixture?sslmode=disable"
	configured, err := config.Load(func(name string) string { return env[name] })
	require.NoError(t, err)

	require.Equal(t, map[string]string{account: service}, configured.ServicesByAccount)
	require.Len(t, configured.APIAccounts, 1)
	require.Equal(t, caller, configured.APIAccounts[identity.Account{Kind: kubernetes.Kind, Address: apiAccount}].Name)
	require.Len(t, configured.ServiceLogins, 1)
	require.Equal(t, launcher, configured.ServiceLogins[registrar].Service)
	require.Len(t, configured.PodRegistrars, 1)
	require.True(t, configured.PodRegistrars.Lists(registrar, account))
	require.Equal(t, map[string][]string{launcher: {service}}, configured.ServiceEnrollers)

	pods, loaded := boot.ConfigOf[kubernetes.Config](configured.Identity, kubernetes.Kind)
	require.True(t, loaded, "the broker needs Kubernetes identity for these bindings")
	require.Equal(t, audience, pods.ExchangeAudience)
	require.Len(t, pods.Accounts, 2)
	for _, binding := range pods.Accounts {
		switch binding.Account {
		case personPod:
			require.Equal(t, jobProject, binding.Project)
			require.Equal(t, person, binding.Person)
		case jobPod:
			require.Equal(t, exchange.ProjectScopePublic, binding.Job.Scope())
			require.ElementsMatch(t, []string{jobProject, otherProject}, binding.Job.Projects())
		default:
			t.Fatalf("unknown exchange account %q", binding.Account)
		}
	}
	require.NotEqual(t, pods.Accounts[0].Account, pods.Accounts[1].Account)
	require.Len(t, pods.Reads, 1)
	require.Equal(t, account, pods.Reads[0].Account)
	require.Equal(t, service, pods.Reads[0].Service)
	require.Equal(t, readSession, pods.Reads[0].Session)
	require.NotNil(t, configured.NATS.Protected)
	require.ElementsMatch(t, []string{jobProject, otherProject}, configured.NATS.Protected.Projects())
	require.ElementsMatch(t, []string{listenerID, otherID}, configured.NATS.Protected.ListenerMachineIDs())
	legacyRootAliases := 0
	for _, alias := range deployment.RPC.GetAliases() {
		spec := alias.GetSpec()
		if spec.GetNoParent() && spec.GetName() == "former-root-broker" {
			legacyRootAliases++
		}
	}
	require.Equal(t, 1, legacyRootAliases, "the deployment must adopt the former root resource")
	grant := m.Named(t, "gcp:secretmanager/secretIamMember:SecretIamMember", appName+"-sign-in-grant")
	require.Equal(t, oauthSecret, grant.Inputs["secretId"].StringValue())
	require.Contains(t, grant.RPC.GetPropertyDependencies()["secretId"].GetUrns(), string(versionURN))
	require.NotContains(t, grant.RPC.GetPropertyDependencies()["secretId"].GetUrns(), string(networkURN))
	mount := m.Named(t, "kubernetes:secrets-store.csi.x-k8s.io/v1:SecretProviderClass", appName+"-sign-in-class")
	selection := mount.Inputs["spec"].ObjectValue()["parameters"].ObjectValue()["secrets"].StringValue()
	require.Contains(t, selection, version)
	require.Contains(t, mount.RPC.GetPropertyDependencies()["spec"].GetUrns(), string(versionURN))

	tlsSecret := m.Named(t, "kubernetes:core/v1:Secret", appName+"-airlock-ca")
	require.Equal(t, "kubernetes.io/tls", tlsSecret.Inputs["type"].StringValue())
	data, secretMap := pulumitest.Plain(tlsSecret.Inputs["stringData"])
	key, secretKey := pulumitest.Plain(data.ObjectValue()["tls.key"])
	require.True(t, secretMap || secretKey, "the TLS private key must be secret in the monitor request")
	require.True(t, key.IsString() && key.StringValue() == privateKey, "the TLS Secret must hold the supplied key")
	cert, _ := pulumitest.Plain(data.ObjectValue()["tls.crt"])
	require.Equal(t, certificate, cert.StringValue())

	out, exists := result.State.GetOk("caConfigMapName")
	require.True(t, exists)
	require.False(t, out.Secret())
	require.Equal(t, publicCA, out.AsString())
	public := m.Named(t, "kubernetes:core/v1:ConfigMap", appName+"-airlock-public-ca")
	require.Equal(t, out.AsString(), public.Inputs["metadata"].ObjectValue()["name"].StringValue())
	publicData := public.Inputs["data"]
	require.False(t, publicData.ContainsSecrets())
	require.Len(t, publicData.ObjectValue(), 1)
	require.Equal(t, certificate, publicData.ObjectValue()["ca.crt"].StringValue())
}

func brokerFixtureCA(t *testing.T) (certificate, privateKey string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	now := time.Now()
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	certDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
}

func TestSchemaServesTheListenerComponentWithASecretSeed(t *testing.T) {
	listener, ok := servedSchema(t).Resources["envoy-infra:host:Listener"]
	require.True(t, ok, "the schema lists envoy-infra:host:Listener")
	require.True(t, listener.IsComponent)
	require.True(t, listener.InputProperties["seed"].Secret, "seed is a secret input")

	require.Equal(t, "#/types/envoy-infra:host:Watchdog", listener.InputProperties["watchdog"].Ref)
	require.Equal(t, "#/types/envoy-infra:host:Adopt", listener.InputProperties["adopt"].Ref)
	for _, input := range []string{"senderMessagesPerMinute", "senderMessageBurst"} {
		require.Equal(t, "integer", listener.InputProperties[input].Type, input)
		require.NotContains(t, listener.RequiredInputs, input)
	}
}

// If this test fails because it is brittle, delete it.
func TestSchemaServesTheNatsHubComponentWithASecretAuthKey(t *testing.T) {
	s := servedSchema(t)
	hub, ok := s.Resources["envoy-infra:gcp:NatsHub"]
	require.True(t, ok, "the schema lists envoy-infra:gcp:NatsHub")
	require.True(t, hub.IsComponent)
	require.ElementsMatch(t, []string{
		"users", "tailnetAuthKey", "hostname", "tailnetDnsName", "tags", "zone", "machineType", "diskType",
		"diskSizeGb", "natsImage", "tailscaleImage", "network", "subnetwork", "listener", "sessionUser",
		"authCallout", "privateProjects", "protectedConsumers",
	}, slices.Collect(maps.Keys(hub.InputProperties)))
	require.ElementsMatch(t, []string{"tailnetAuthKey", "hostname", "tags", "zone", "natsImage", "tailscaleImage"},
		hub.RequiredInputs)
	for name, in := range hub.InputProperties {
		require.Equal(t, name == "tailnetAuthKey", in.Secret, "only tailnetAuthKey is a secret input, not %s", name)
	}
	require.Equal(t, "#/types/envoy-infra:gcp:NatsUser", hub.InputProperties["users"].Items.Ref)
	require.Equal(t, "#/types/envoy-infra:gcp:HubListener", hub.InputProperties["listener"].Ref)
	require.Equal(t, "#/types/envoy-infra:gcp:SessionUser", hub.InputProperties["sessionUser"].Ref)
	require.Equal(t, "#/types/envoy-infra:nats:AuthCallout", hub.InputProperties["authCallout"].Ref)
	require.Equal(t, "boolean", hub.InputProperties["privateProjects"].Type)
	require.Equal(t, "#/types/envoy-infra:gcp:ProtectedConsumers", hub.InputProperties["protectedConsumers"].Ref)
	listener := s.Types["envoy-infra:gcp:HubListener"]
	require.ElementsMatch(t, []string{
		"image", "seedSecret", "nkey", "allowedHosts", "senderMessagesPerMinute", "senderMessageBurst",
		"agentSecretsUrl", "agentSecretsAudience", "publicUrl", "alarms",
	}, slices.Collect(maps.Keys(listener.Properties)))
	require.ElementsMatch(t, []string{"image", "seedSecret", "nkey"}, listener.Required)
	const alarmsType = "envoy-infra:gcp:HubListenerAlarms"
	require.Equal(t, "#/types/"+alarmsType, listener.Properties["alarms"].Ref)
	alarms := s.Types[alarmsType]
	require.Empty(t, alarms.Required)
	require.ElementsMatch(t, []string{"notificationChannels"}, slices.Collect(maps.Keys(alarms.Properties)))
	channels := alarms.Properties["notificationChannels"]
	require.Equal(t, "array", channels.Type)
	require.NotNil(t, channels.Items)
	require.Equal(t, "string", channels.Items.Type)
	require.ElementsMatch(t, []string{"name", "nkey"}, s.Types["envoy-infra:gcp:SessionUser"].Required)
	require.ElementsMatch(t, []string{"natsUrl", "instanceGroup"}, slices.Collect(maps.Keys(hub.Properties)))

	user := s.Types["envoy-infra:gcp:NatsUser"]
	require.Equal(t, "#/types/envoy-infra:gcp:Permissions", user.Properties["permissions"].Ref)
	require.Contains(t, user.Properties, "nkey")
	require.NotContains(t, user.Properties, "publicKey")
	require.Contains(t, user.Properties, "dispatchMachineId")
	require.Contains(t, user.Properties, "listenerMachineId")
	require.Equal(t, "boolean", user.Properties["daemon"].Type)
	require.Equal(t, "boolean", user.Properties["clickHouse"].Type)
	require.NotContains(t, user.Required, "clickHouse")
	require.Equal(t, "boolean", user.Properties["githubWebhook"].Type)
	require.NotContains(t, user.Required, "githubWebhook")
	for _, direction := range []string{"publish", "subscribe"} {
		require.Equal(t, "#/types/envoy-infra:nats:Rules",
			s.Types["envoy-infra:gcp:Permissions"].Properties[direction].Ref)
	}
	require.ElementsMatch(t, []string{"allow"}, s.Types["envoy-infra:nats:Rules"].Required)
}

// If this test fails because it is brittle, delete it.
func TestSchemaServesTheClusteredNatsHubComponent(t *testing.T) {
	s := servedSchema(t)
	hub, ok := s.Resources["envoy-infra:gcp:ClusteredNatsHub"]
	require.True(t, ok, "the schema lists envoy-infra:gcp:ClusteredNatsHub")
	require.True(t, hub.IsComponent)
	const bucketInput = "bucketProvisioning"
	bucket, ok := hub.InputProperties[bucketInput]
	require.True(t, ok, "the schema admits the installer's bucket operator")
	require.NotContains(t, hub.RequiredInputs, bucketInput, "existing hubs can omit bucket provisioning")
	require.True(t, strings.HasPrefix(bucket.Ref, "#/types/"))
	bucketType, ok := s.Types[strings.TrimPrefix(bucket.Ref, "#/types/")]
	require.True(t, ok, "the schema resolves the bucket operator input")
	require.NotEmpty(t, bucketType.Required, "the bucket operator needs a Secret reference")
	for _, field := range bucketType.Required {
		require.Equal(t, "string", bucketType.Properties[field].Type, field)
		require.False(t, bucketType.Properties[field].Secret, "%s identifies the Kubernetes Secret or its key", field)
	}
	for name, in := range hub.InputProperties {
		require.Equal(t, name == "kubeconfig" || name == "tailnetAuthKey", in.Secret, "%s: kubeconfig and tailnetAuthKey are the only secret inputs", name)
	}
	require.Equal(t, "string", hub.InputProperties["kubeconfig"].Type)
	require.NotContains(t, hub.RequiredInputs, "kubeconfig", "the caller can supply gkeCluster instead")
	require.NotContains(t, hub.RequiredInputs, "gkeCluster", "the caller can supply kubeconfig instead")
	require.Equal(t, "#/types/envoy-infra:gcp:ClusteredHubGkeCluster", hub.InputProperties["gkeCluster"].Ref)
	gkeCluster := s.Types["envoy-infra:gcp:ClusteredHubGkeCluster"]
	gkeClusterFields := []string{"endpoint", "clusterCaCertificate", "name"}
	require.ElementsMatch(t, gkeClusterFields, slices.Collect(maps.Keys(gkeCluster.Properties)))
	require.ElementsMatch(t, gkeClusterFields, gkeCluster.Required)
	for name, in := range gkeCluster.Properties {
		require.Equal(t, "string", in.Type, "gkeCluster.%s", name)
		require.False(t, in.Plain, "gkeCluster.%s may come from another resource", name)
		require.False(t, in.Secret, "gkeCluster.%s is no secret", name)
	}
	for _, input := range []string{"natsReplicas", "streamMaxBytes", "maxFileStoreGb", "diskSizeGb", "loginLevel"} {
		require.Equal(t, "integer", hub.InputProperties[input].Type, input)
	}
	for _, input := range []string{"streamsOperatorMade", "loginJudge"} {
		require.Equal(t, "boolean", hub.InputProperties[input].Type, input)
	}
	require.Equal(t, "string", hub.InputProperties["notificationsRetention"].Type)
	require.True(t, hub.InputProperties["notificationsRetention"].Plain)
	staticPublishDeny := hub.InputProperties["staticPublishDeny"]
	require.Equal(t, "array", staticPublishDeny.Type)
	require.Equal(t, "string", staticPublishDeny.Items.Type)
	require.Equal(t, "#/types/envoy-infra:gcp:NatsUser", hub.InputProperties["users"].Items.Ref)
	require.Equal(t, "#/types/envoy-infra:gcp:SessionUser", hub.InputProperties["sessionUser"].Ref)
	require.Equal(t, "#/types/envoy-infra:nats:AuthCallout", hub.InputProperties["authCallout"].Ref)
	require.Equal(t, "#/types/envoy-infra:gcp:ProtectedConsumers", hub.InputProperties["protectedConsumers"].Ref)
	require.Equal(t, "#/types/envoy-infra:gcp:ClusteredHubWebsocket", hub.InputProperties["websocket"].Ref)
	websocket := s.Types["envoy-infra:gcp:ClusteredHubWebsocket"]
	require.ElementsMatch(t, []string{"hostname", "tlsSecretName"}, websocket.Required)
	require.ElementsMatch(t, []string{"hostname", "tlsSecretName"}, slices.Collect(maps.Keys(websocket.Properties)))
	require.Equal(t, "string", websocket.Properties["hostname"].Type)
	require.Equal(t, "string", websocket.Properties["tlsSecretName"].Type)
	require.Equal(t, "boolean", hub.InputProperties["privateProjects"].Type)
	require.Equal(t, "string", hub.InputProperties["privateProjectsDaemon"].Type)
	require.Equal(t, "string", hub.InputProperties["accountLayout"].Type)
	require.Equal(t, "array", hub.InputProperties["accountLayoutEdgeMachines"].Type)
	require.Equal(t, "string", hub.InputProperties["accountLayoutEdgeMachines"].Items.Type)
	require.Equal(t, "boolean", hub.InputProperties["heldRender"].Type)
	require.Equal(t, "#/types/envoy-infra:gcp:ClusteredHubTailnet", hub.InputProperties["tailnet"].Ref)
	require.Equal(t, "#/types/envoy-infra:gcp:ClusteredHubListener", hub.InputProperties["listener"].Ref)
	tailnet := s.Types["envoy-infra:gcp:ClusteredHubTailnet"]
	require.Equal(t, "#/types/envoy-infra:gcp:ClusteredHubListener", tailnet.Properties["listener"].Ref)
	require.ElementsMatch(t, []string{"serviceName", "tailnetDnsName", "tags", "replicas", "tailscaleImage", "listener"},
		slices.Collect(maps.Keys(tailnet.Properties)))
	require.ElementsMatch(t, []string{"serviceName", "tailnetDnsName", "tags", "tailscaleImage"}, tailnet.Required)
	require.Equal(t, "integer", tailnet.Properties["replicas"].Type)
	require.Equal(t, "#/types/envoy-infra:gcp:TailnetIdentity", hub.InputProperties["tailnetIdentity"].Ref)
	identity := s.Types["envoy-infra:gcp:TailnetIdentity"]
	identityFields := []string{"clientId", "audience", "googleServiceAccount"}
	require.ElementsMatch(t, identityFields, slices.Collect(maps.Keys(identity.Properties)))
	require.ElementsMatch(t, identityFields, identity.Required)
	for name, in := range identity.Properties {
		require.Equal(t, "string", in.Type, "tailnetIdentity.%s", name)
		require.False(t, in.Secret, "tailnetIdentity.%s is no secret", name)
	}
	listener := s.Types["envoy-infra:gcp:ClusteredHubListener"]
	require.ElementsMatch(t, []string{
		"image", "machineId", "nkey", "seedSecretName", "seedSecretKey", "natsAudience", "clientNamespaces", "allowedHosts",
		"oidcIssuer", "oidcAudience", "oidcAccounts", "senderMessagesPerMinute", "senderMessageBurst", "cpu", "memory",
		"consumerNames", "replaceUnderHold", "sourceCheck", "alarms",
	}, slices.Collect(maps.Keys(listener.Properties)))
	require.ElementsMatch(t, []string{"image"}, listener.Required)
	require.Equal(t, "string", listener.Properties["natsAudience"].Type)
	require.False(t, listener.Properties["natsAudience"].Secret, "natsAudience is an audience, no secret")
	require.Equal(t, "string", listener.Properties["consumerNames"].Type)
	require.Equal(t, "boolean", listener.Properties["replaceUnderHold"].Type)
	require.Equal(t, "boolean", listener.Properties["sourceCheck"].Type)
	const alarmsType = "envoy-infra:gcp:ListenerAlarms"
	require.Equal(t, "#/types/"+alarmsType, listener.Properties["alarms"].Ref)
	alarms := s.Types[alarmsType]
	require.ElementsMatch(t, []string{"project", "clusterName", "clusterLocation"}, alarms.Required)
	require.Equal(t, "array", alarms.Properties["notificationChannels"].Type)
	require.Equal(t, "string", alarms.Properties["notificationChannels"].Items.Type)
	require.Equal(t, "#/types/envoy-infra:gcp:ClusteredHubRouteAuthorization", hub.InputProperties["routeAuthorization"].Ref)
	route := s.Types["envoy-infra:gcp:ClusteredHubRouteAuthorization"]
	require.ElementsMatch(t, []string{"secretName", "secretKey", "stage"}, slices.Collect(maps.Keys(route.Properties)))
	require.ElementsMatch(t, []string{"secretName", "secretKey", "stage"}, route.Required)
	for name, in := range route.Properties {
		require.False(t, in.Secret, "routeAuthorization.%s is no secret", name)
	}

	require.ElementsMatch(t, []string{"serviceUrl", "podSelector", "statefulSetName", "tailnetNatsUrl", "tailnetEnvoyUrl", "accounts", "fileConfigMapName", "chartValuesHash"},
		slices.Collect(maps.Keys(hub.Properties)))
	for name, out := range hub.Properties {
		require.False(t, out.Secret, "%s is no secret", name)
	}
	require.Equal(t, "object", hub.Properties["podSelector"].Type)
	require.Equal(t, "string", hub.Properties["tailnetNatsUrl"].Type)
	require.ElementsMatch(t, []string{"serviceUrl", "podSelector", "statefulSetName", "tailnetNatsUrl", "tailnetEnvoyUrl", "accounts", "fileConfigMapName", "chartValuesHash"},
		hub.Required)
}

func TestSchemaServesTheEventStoreComponent(t *testing.T) {
	store, ok := servedSchema(t).Resources["envoy-infra:gcp:EventStore"]
	require.True(t, ok, "the schema lists envoy-infra:gcp:EventStore")
	require.True(t, store.IsComponent)
	require.ElementsMatch(t, []string{
		"kubeconfig", "namespace", "name", "image", "readerImage", "diskSizeGb", "storageClassName", "cpu", "memory",
		"natsUrls", "natsSeedSecretName", "natsSeedSecretKey", "clientNamespaces", "replicas", "backup",
	}, slices.Collect(maps.Keys(store.InputProperties)))
	require.ElementsMatch(t, []string{
		"kubeconfig", "namespace", "image", "readerImage", "natsUrls", "natsSeedSecretName", "natsSeedSecretKey", "clientNamespaces",
	}, store.RequiredInputs)
	for name, in := range store.InputProperties {
		require.Equal(t, name == "kubeconfig", in.Secret, "only kubeconfig is a secret input, not %s", name)
	}
	require.Equal(t, "integer", store.InputProperties["diskSizeGb"].Type)
	require.Equal(t, "integer", store.InputProperties["replicas"].Type)
	require.Equal(t, "array", store.InputProperties["natsUrls"].Type)
	require.Equal(t, "string", store.InputProperties["natsUrls"].Items.Type)
	require.True(t, store.InputProperties["image"].Plain)
	require.Equal(t, "#/types/envoy-infra:gcp:EventStoreBackup", store.InputProperties["backup"].Ref)
	backup := servedSchema(t).Types["envoy-infra:gcp:EventStoreBackup"]
	require.ElementsMatch(t, []string{"schedule", "keep", "bucket", "location", "prefix", "accountId"}, slices.Collect(maps.Keys(backup.Properties)))
	require.ElementsMatch(t, []string{"schedule"}, backup.Required)

	outputs := []string{
		"namespace", "httpUrl", "nativeAddress", "schemaUser", "schemaPassword", "readerUser", "readerPassword",
		"dispatchReaderUser", "dispatchReaderPassword", "backupBucket", "backupPrefix",
	}
	require.ElementsMatch(t, outputs, slices.Collect(maps.Keys(store.Properties)))
	require.ElementsMatch(t, outputs, store.Required)
	for name, out := range store.Properties {
		require.Equal(t, strings.HasSuffix(name, "Password"), out.Secret, "only the passwords are secret outputs, not %s", name)
	}
}

func TestSchemaServesTheFanoutComponent(t *testing.T) {
	fanout, ok := servedSchema(t).Resources["envoy-infra:gcp:Fanout"]
	require.True(t, ok, "the schema lists envoy-infra:gcp:Fanout")
	require.True(t, fanout.IsComponent)
	required := []string{"namespace", "name", "image", "natsUrls", "natsAudience"}
	require.ElementsMatch(t, required, fanout.RequiredInputs)
	require.ElementsMatch(t, append(required, "kubeconfig", "gkeCluster", "nativeNatsUrls", "instructionsFrom", "quietCopies", "replicas", "cpu", "memory", "metricsNamespaces"),
		slices.Collect(maps.Keys(fanout.InputProperties)))
	require.True(t, fanout.InputProperties["kubeconfig"].Secret)
	require.Equal(t, []string{"serviceAccount"}, slices.Collect(maps.Keys(fanout.Properties)))
}

func TestSchemaServesTheDispatchComponentWithItsSecrets(t *testing.T) {
	s := servedSchema(t)
	dispatch, ok := s.Resources["envoy-infra:gcp:Dispatch"]
	require.True(t, ok, "the schema lists envoy-infra:gcp:Dispatch")
	require.True(t, dispatch.IsComponent)
	require.True(t, dispatch.InputProperties["tailnetAuthKey"].Secret)
	require.NotContains(t, dispatch.RequiredInputs, "tailnetAuthKey")
	require.Contains(t, dispatch.InputProperties, "tailnetIdentity")
	identity := dispatch.InputProperties["tailnetIdentity"]
	require.Equal(t, "#/types/envoy-infra:gcp:TailnetIdentity", identity.Ref)
	require.False(t, identity.Secret)
	require.NotContains(t, dispatch.RequiredInputs, "tailnetIdentity")
	require.True(t, dispatch.InputProperties["signInClientSecret"].Secret)
	require.Contains(t, dispatch.InputProperties, "agentSecretsAudience")
	require.False(t, dispatch.InputProperties["agentSecretsAudience"].Secret)
	for _, input := range []string{"githubReadBrokerProfile", "githubReadRepository", "githubReadBrokerService", "mergeWindowContentsBrokerProfile"} {
		require.Equal(t, "string", dispatch.InputProperties[input].Type, input)
		require.True(t, dispatch.InputProperties[input].Plain, input)
		require.False(t, dispatch.InputProperties[input].Secret, input)
		require.NotContains(t, dispatch.RequiredInputs, input)
	}
	require.NotContains(t, dispatch.InputProperties, "agentSecretsTokenSecret")
	require.NotContains(t, dispatch.InputProperties, "agentSecretsToken")
	require.NotContains(t, dispatch.InputProperties, "appPrivateKey")
	for _, input := range []string{"appClientId", "appId", "appPrivateKeySecretName", "appPrivateKeySecretKey"} {
		require.False(t, dispatch.InputProperties[input].Secret, input)
	}
	require.Equal(t, "string", dispatch.InputProperties["verdictAppId"].Type)
	require.False(t, dispatch.InputProperties["verdictAppId"].Secret)
	require.NotContains(t, dispatch.RequiredInputs, "verdictAppId")
	require.Equal(t, "string", dispatch.InputProperties["natsAudience"].Type)
	require.True(t, dispatch.InputProperties["natsAudience"].Plain)
	require.False(t, dispatch.InputProperties["natsAudience"].Secret)
	require.NotContains(t, dispatch.RequiredInputs, "natsAudience")
	for _, input := range []string{
		"azureEmbedEndpoint", "azureEmbedDeployment", "azureEmbedHedgeDeployment", "azureEmbedKeepWarmInterval",
		"azureEmbedKeepWarmDeployment", "azureEmbedTokensPerMinute", "azureEmbedKeySecret",
		"azureTenantId", "azureClientId", "azureFederationAudience",
	} {
		require.Contains(t, dispatch.InputProperties, input)
		require.False(t, dispatch.InputProperties[input].Secret, input)
		require.NotContains(t, dispatch.RequiredInputs, input)
	}
	require.Equal(t, "string", dispatch.InputProperties["azureEmbedKeepWarmInterval"].Type)
	require.True(t, dispatch.InputProperties["azureEmbedKeepWarmInterval"].Plain)
	for _, input := range []string{"azureEmbedHedgeDeployment", "azureEmbedKeepWarmDeployment"} {
		require.Equal(t, "string", dispatch.InputProperties[input].Type, input)
		require.False(t, dispatch.InputProperties[input].Plain, input)
	}
	require.Equal(t, "string", dispatch.InputProperties["consumerNames"].Type)
	require.Equal(t, "boolean", dispatch.InputProperties["replaceUnderHold"].Type)
	require.Equal(t, "boolean", dispatch.InputProperties["sourceCheck"].Type)
	for _, input := range []string{"consumerNames", "replaceUnderHold", "sourceCheck"} {
		require.False(t, dispatch.InputProperties[input].Secret, input)
		require.NotContains(t, dispatch.RequiredInputs, input)
	}
	require.NotContains(t, dispatch.InputProperties, "notificationsRetention")
	require.NotContains(t, dispatch.InputProperties, "azureEmbedKey")
	for _, input := range []struct{ name, typ string }{
		{"mergeBotRunnerGoogleServiceAccount", "string"},
		{"azureChatEndpoint", "string"}, {"azureChatDeployment", "string"},
		{"azureChatApiVersion", "string"}, {"azureChatScope", "string"},
		{"azureChatTokensPerMinute", "integer"},
		{"azureRerankEndpoint", "string"}, {"azureRerankDeployment", "string"}, {"rerankTimeout", "string"},
		{"rerankEverySearch", "boolean"},
		{"chatEndpoint", "string"}, {"chatModel", "string"}, {"chatTokenSecret", "string"},
	} {
		require.Equal(t, input.typ, dispatch.InputProperties[input.name].Type, input.name)
		require.Equal(t, input.name == "chatTokenSecret", dispatch.InputProperties[input.name].Secret, input.name)
		require.NotContains(t, dispatch.RequiredInputs, input.name)
	}
	for _, input := range []string{"webSearchKind", "webSearchEndpoint", "webSearchKeySecret"} {
		require.Equal(t, "string", dispatch.InputProperties[input].Type, input)
		require.Equal(t, input == "webSearchKind", dispatch.InputProperties[input].Plain, input)
		require.Equal(t, input == "webSearchKeySecret", dispatch.InputProperties[input].Secret, input)
		require.NotContains(t, dispatch.RequiredInputs, input)
	}
	require.Equal(t, "integer", dispatch.InputProperties["pprofPort"].Type)
	require.False(t, dispatch.InputProperties["pprofPort"].Secret)
	require.NotContains(t, dispatch.RequiredInputs, "pprofPort")
	for _, input := range []string{"appCpu", "appMemory", "proxyCpu", "proxyMemory", "appEphemeralStorage", "proxyEphemeralStorage"} {
		require.Equal(t, "string", dispatch.InputProperties[input].Type, input)
		require.False(t, dispatch.InputProperties[input].Secret, input)
		require.NotContains(t, dispatch.RequiredInputs, input)
	}
	for input, typ := range map[string]string{
		"priorityClassName": "string", "appPdbMinAvailable": "integer",
		"frontDoorPdbMinAvailable": "integer", "listenerPdbMinAvailable": "integer",
		"frontDoorReplicas": "integer", "listenerReplicas": "integer",
		"senderMessagesPerMinute": "integer", "senderMessageBurst": "integer",
		"databaseAvailabilityType": "string", "frontDoorToolsImage": "string",
		"preStopSeconds": "integer", "terminationGracePeriodSeconds": "integer",
	} {
		require.Equal(t, typ, dispatch.InputProperties[input].Type, input)
		require.True(t, dispatch.InputProperties[input].Plain, input)
		require.False(t, dispatch.InputProperties[input].Secret, input)
		require.NotContains(t, dispatch.RequiredInputs, input)
	}
	for _, input := range []string{"servedOrigins", "formerOrigins", "conversationFrameOrigins", "trustedProxyRanges", "issueCreateOutageProjects", "sessionMoveConsumers", "nativeNatsUrls"} {
		require.Equal(t, "array", dispatch.InputProperties[input].Type, input)
		require.Equal(t, "string", dispatch.InputProperties[input].Items.Type, input)
		require.False(t, dispatch.InputProperties[input].Secret, input)
		require.NotContains(t, dispatch.RequiredInputs, input)
	}
	require.Equal(t, "boolean", dispatch.InputProperties["clusterOnly"].Type)
	require.True(t, dispatch.InputProperties["clusterOnly"].Plain)
	require.False(t, dispatch.InputProperties["clusterOnly"].Secret)
	require.Equal(t, "boolean", dispatch.InputProperties["migrateStep"].Type)
	require.True(t, dispatch.InputProperties["migrateStep"].Plain)
	require.False(t, dispatch.InputProperties["migrateStep"].Secret)
	require.NotContains(t, dispatch.RequiredInputs, "migrateStep")
	require.Equal(t, "boolean", dispatch.InputProperties["issueCreateScope"].Type)
	require.True(t, dispatch.InputProperties["issueCreateScope"].Plain)
	require.False(t, dispatch.InputProperties["issueCreateScope"].Secret)
	require.NotContains(t, dispatch.RequiredInputs, "issueCreateScope")
	for input, typ := range map[string]string{
		"meaningGraphBuildMemory": "string", "meaningGraphBuildCpus": "integer", "meaningGraphBuildWorkers": "integer",
		"meaningVectorArms": "boolean", "meaningSlots": "integer", "meaningPrewarmScope": "string", "meaningPrewarmSessions": "integer",
	} {
		require.Equal(t, typ, dispatch.InputProperties[input].Type, input)
		require.True(t, dispatch.InputProperties[input].Plain, input)
		require.False(t, dispatch.InputProperties[input].Secret, input)
		require.NotContains(t, dispatch.RequiredInputs, input)
	}
	outsideTake := dispatch.InputProperties["requireOutsideTaskArchitectSession"]
	require.Equal(t, "boolean", outsideTake.Type)
	require.True(t, outsideTake.Plain)
	require.False(t, outsideTake.Secret)
	require.NotContains(t, dispatch.RequiredInputs, "requireOutsideTaskArchitectSession")
	manualResults := dispatch.InputProperties["forwardMergeManualResults"]
	require.Equal(t, "boolean", manualResults.Type)
	require.True(t, manualResults.Plain)
	require.False(t, manualResults.Secret)
	require.NotContains(t, dispatch.RequiredInputs, "forwardMergeManualResults")
	require.Equal(t, "array", dispatch.InputProperties["signingKeys"].Type)
	require.Equal(t, "#/types/envoy-infra:gcp:DispatchSigningKey", dispatch.InputProperties["signingKeys"].Items.Ref)
	require.NotContains(t, dispatch.RequiredInputs, "signingKeys")
	for _, input := range []string{"pushKeySecretName", "pushKeySecretKey", "keepGeneratedPushKey", "signInClientSecretName", "signInClientSecretKey", "listenerSharedToken"} {
		require.True(t, dispatch.InputProperties[input].Plain, input)
		require.False(t, dispatch.InputProperties[input].Secret, input)
		require.NotContains(t, dispatch.RequiredInputs, input)
	}
	require.NotContains(t, dispatch.InputProperties, "nativeRemovalStep")
	existingCluster := dispatch.InputProperties["existingCluster"]
	require.Equal(t, "#/types/envoy-infra:gcp:DispatchCluster", existingCluster.Ref)
	require.False(t, existingCluster.Secret)
	require.NotContains(t, dispatch.RequiredInputs, "existingCluster")
	cluster := s.Types["envoy-infra:gcp:DispatchCluster"]
	require.ElementsMatch(t, []string{"name", "location"}, slices.Collect(maps.Keys(cluster.Properties)))
	for _, field := range []string{"name", "location"} {
		require.Equal(t, "string", cluster.Properties[field].Type, field)
	}
	require.ElementsMatch(t, []string{"name", "location"}, cluster.Required)

	roles := dispatch.InputProperties["roles"]
	require.Equal(t, "array", roles.Type)
	require.Equal(t, "#/types/envoy-infra:gcp:DispatchRole", roles.Items.Ref)
	require.NotContains(t, dispatch.RequiredInputs, "roles")
	role := s.Types["envoy-infra:gcp:DispatchRole"]
	require.ElementsMatch(t, []string{"name", "roles"}, role.Required)
	require.Equal(t, "string", role.Properties["name"].Type)
	require.Equal(t, "array", role.Properties["roles"].Type)
	require.Equal(t, "string", role.Properties["roles"].Items.Type)
	require.Equal(t, "integer", role.Properties["replicas"].Type)
	require.Equal(t, "integer", role.Properties["pdbMinAvailable"].Type)
	require.Equal(t, "integer", role.Properties["maxSurge"].Type)
	require.Equal(t, "string", role.Properties["cpu"].Type)
	require.Equal(t, "string", role.Properties["memory"].Type)
	require.Equal(t, "#/types/envoy-infra:gcp:DispatchAutoscaler", role.Properties["autoscaler"].Ref)
	require.Equal(t, "#/types/envoy-infra:gcp:DispatchPoolSizes", role.Properties["poolSizes"].Ref)
	autoscaler := s.Types["envoy-infra:gcp:DispatchAutoscaler"]
	require.ElementsMatch(t, []string{"minReplicas", "maxReplicas", "targetCpuUtilization"}, autoscaler.Required)
	for _, field := range autoscaler.Required {
		require.Equal(t, "integer", autoscaler.Properties[field].Type, field)
	}
	poolSizes := s.Types["envoy-infra:gcp:DispatchPoolSizes"]
	require.Empty(t, poolSizes.Required)
	require.ElementsMatch(t, []string{"shared", "rooms", "roomAppends", "compaction", "eventHorizon", "outbox", "textTrees", "leases"}, slices.Collect(maps.Keys(poolSizes.Properties)))
	for field, spec := range poolSizes.Properties {
		require.Equal(t, "integer", spec.Type, field)
	}

	connectionBudget := dispatch.InputProperties["connectionBudget"]
	require.Equal(t, "#/types/envoy-infra:gcp:DispatchConnectionBudget", connectionBudget.Ref)
	require.False(t, connectionBudget.Secret)
	require.NotContains(t, dispatch.RequiredInputs, "connectionBudget")
	budget := s.Types["envoy-infra:gcp:DispatchConnectionBudget"]
	require.ElementsMatch(t, []string{"maxConnections", "otherDatabases", "roles", "otherProcesses", "previousReplicas"}, slices.Collect(maps.Keys(budget.Properties)))
	require.Equal(t, "integer", budget.Properties["maxConnections"].Type)
	require.Equal(t, "integer", budget.Properties["otherDatabases"].Type)
	for _, field := range []string{"roles", "previousReplicas"} {
		require.Equal(t, "object", budget.Properties[field].Type, field)
		require.Equal(t, "integer", budget.Properties[field].AdditionalProperties.Type, field)
	}
	require.Equal(t, "array", budget.Properties["otherProcesses"].Type)
	require.Equal(t, "#/types/envoy-infra:gcp:DispatchProcess", budget.Properties["otherProcesses"].Items.Ref)
	require.ElementsMatch(t, []string{"maxConnections", "otherDatabases", "roles"}, budget.Required)
	process := s.Types["envoy-infra:gcp:DispatchProcess"]
	require.ElementsMatch(t, []string{"kind", "count", "connections"}, slices.Collect(maps.Keys(process.Properties)))
	require.Equal(t, "string", process.Properties["kind"].Type)
	require.Equal(t, "integer", process.Properties["count"].Type)
	require.Equal(t, "integer", process.Properties["connections"].Type)
	require.ElementsMatch(t, []string{"kind", "count", "connections"}, process.Required)

	signInFrontend := dispatch.InputProperties["signInFrontend"]
	require.Equal(t, "#/types/envoy-infra:gcp:DispatchSignInFrontend", signInFrontend.Ref)
	require.False(t, signInFrontend.Secret)
	require.NotContains(t, dispatch.RequiredInputs, "signInFrontend")
	frontend := s.Types["envoy-infra:gcp:DispatchSignInFrontend"]
	require.ElementsMatch(t, []string{
		"name", "stagingOnly", "issuer", "clientId", "clientSecret", "clientSecretName", "clientSecretKey", "group", "origin",
		"tlsSecretName", "tlsImage", "allowNamespaces", "replicas",
	}, slices.Collect(maps.Keys(frontend.Properties)))
	require.ElementsMatch(t, []string{"name", "stagingOnly", "issuer", "clientId", "group", "origin", "tlsSecretName", "tlsImage", "allowNamespaces"}, frontend.Required)
	require.Equal(t, "boolean", frontend.Properties["stagingOnly"].Type)
	require.Equal(t, "string", frontend.Properties["clientSecret"].Type)
	require.True(t, frontend.Properties["clientSecret"].Secret)
	for _, field := range []string{"name", "issuer", "clientId", "clientSecretName", "clientSecretKey", "group", "origin", "tlsSecretName", "tlsImage"} {
		require.Equal(t, "string", frontend.Properties[field].Type, field)
		require.False(t, frontend.Properties[field].Secret, field)
	}
	require.Equal(t, "array", frontend.Properties["allowNamespaces"].Type)
	require.Equal(t, "string", frontend.Properties["allowNamespaces"].Items.Type)
	require.Equal(t, "integer", frontend.Properties["replicas"].Type)
	for output, typ := range map[string]string{"signInFrontendService": "string", "signInFrontendPort": "integer", "signInFrontendClusterIp": "string"} {
		require.Equal(t, typ, dispatch.Properties[output].Type, output)
		require.False(t, dispatch.Properties[output].Secret, output)
	}

	existingDatabaseInstance := dispatch.InputProperties["existingDatabaseInstance"]
	require.Equal(t, "string", existingDatabaseInstance.Type)
	require.False(t, existingDatabaseInstance.Plain)
	require.False(t, existingDatabaseInstance.Secret)
	require.NotContains(t, dispatch.RequiredInputs, "existingDatabaseInstance")
	require.Equal(t, "boolean", dispatch.InputProperties["regionalNetwork"].Type)
	require.True(t, dispatch.InputProperties["regionalNetwork"].Plain)
	require.False(t, dispatch.InputProperties["regionalNetwork"].Secret)
	require.NotContains(t, dispatch.RequiredInputs, "regionalNetwork")
	for _, input := range []string{"callerOwnsNetworkAdmissionAndSeedIam", "natsSeedGrantsByUid", "ownReplyInbox", "dispatchEndpoints", "sharedAgentToken"} {
		require.Equal(t, "boolean", dispatch.InputProperties[input].Type, input)
		require.True(t, dispatch.InputProperties[input].Plain, input)
		require.False(t, dispatch.InputProperties[input].Secret, input)
		require.NotContains(t, dispatch.RequiredInputs, input)
	}
	for _, input := range []string{"existingNetwork", "databaseName", "databaseUser", "roleDelivery", "sessionDelivery"} {
		require.Equal(t, "string", dispatch.InputProperties[input].Type, input)
		require.True(t, dispatch.InputProperties[input].Plain, input)
		require.False(t, dispatch.InputProperties[input].Secret, input)
		require.NotContains(t, dispatch.RequiredInputs, input)
	}
	databasePassword := dispatch.InputProperties["databasePassword"]
	require.Equal(t, "string", databasePassword.Type)
	require.False(t, databasePassword.Plain)
	require.True(t, databasePassword.Secret)
	require.NotContains(t, dispatch.RequiredInputs, "databasePassword")
	eventStore := dispatch.InputProperties["eventStore"]
	require.Equal(t, "#/types/envoy-infra:gcp:DispatchEventStore", eventStore.Ref)
	require.False(t, eventStore.Secret)
	require.NotContains(t, dispatch.RequiredInputs, "eventStore")
	store := s.Types["envoy-infra:gcp:DispatchEventStore"]
	eventStoreFields := []string{"url", "schemaUser", "schemaPassword", "readUser", "readPassword"}
	require.ElementsMatch(t, eventStoreFields, slices.Collect(maps.Keys(store.Properties)))
	require.ElementsMatch(t, []string{"url", "schemaUser", "schemaPassword"}, store.Required, "the read login is an optional pair")
	for field, secret := range map[string]bool{"url": false, "schemaUser": false, "schemaPassword": true, "readUser": false, "readPassword": true} {
		require.Equal(t, "string", store.Properties[field].Type, field)
		require.False(t, store.Properties[field].Plain, field)
		require.Equal(t, secret, store.Properties[field].Secret, field)
	}
	require.ElementsMatch(t, []string{"region", "hostname"}, dispatch.RequiredInputs)
	require.True(t, dispatch.Properties["agentToken"].Secret)
	for _, output := range []string{"serviceAccountIssuer", "serviceAccountSubject", "serviceAccountUid", "listenerServiceAccountUid"} {
		require.Equal(t, "string", dispatch.Properties[output].Type, output)
		require.False(t, dispatch.Properties[output].Secret, output)
	}
}

// If this test fails because it is brittle, delete it.
func TestSchemaServesTheNatsServiceComponentWithNoSecretInput(t *testing.T) {
	s := servedSchema(t)
	nats, ok := s.Resources["envoy-infra:aws:NatsService"]
	require.True(t, ok, "the schema lists envoy-infra:aws:NatsService")
	require.True(t, nats.IsComponent)
	for name, input := range nats.InputProperties {
		require.False(t, input.Secret, "%s is not a secret input", name)
	}
	require.Equal(t, "#/types/envoy-infra:aws:Authorization", nats.InputProperties["authorization"].Ref)
	for _, direction := range []string{"publish", "subscribe"} {
		require.Equal(t, "#/types/envoy-infra:nats:Rules", s.Types["envoy-infra:aws:User"].Properties[direction].Ref, "aws:User's %s", direction)
	}
	require.Equal(t, "#/types/envoy-infra:nats:AuthCallout", s.Types["envoy-infra:aws:Authorization"].Properties["callout"].Ref)
	require.Equal(t, "boolean", s.Types["envoy-infra:aws:Authorization"].Properties["privateProjects"].Type)
	require.ElementsMatch(t, []string{
		"natsImage", "tailscaleImage", "tailnetHostname", "tailnetTags", "tailnetClientSecretArn",
	}, nats.RequiredInputs)
	for _, output := range []string{"vpcId", "securityGroupId", "clusterArn", "cloudMapNamespaceId", "cloudMapNamespaceName", "executionRoleArn", "taskRoleArn"} {
		require.Equal(t, "string", nats.Properties[output].Type, output)
	}
	require.Equal(t, "array", nats.Properties["subnetIds"].Type)
}

// If this test fails because it is brittle, delete it.
func TestSchemaServesTheWebhookListenerComponentWithNoSecretInput(t *testing.T) {
	listener, ok := servedSchema(t).Resources["envoy-infra:aws:WebhookListener"]
	require.True(t, ok, "the schema lists envoy-infra:aws:WebhookListener")
	require.True(t, listener.IsComponent)
	for name, input := range listener.InputProperties {
		require.False(t, input.Secret, "%s is not a secret input", name)
	}
	require.ElementsMatch(t, []string{"machineId", "natsUrls", "image", "webhooks"}, listener.RequiredInputs)
	require.Equal(t, "array", listener.InputProperties["administrators"].Type)
	require.Equal(t, "string", listener.InputProperties["administrators"].Items.Type)
	require.NotContains(t, listener.RequiredInputs, "administrators")
	for _, output := range []string{"vpcId", "securityGroupId", "clusterArn", "cloudMapNamespaceId", "cloudMapNamespaceName", "executionRoleArn", "taskRoleArn", "apiTokenSecretArn"} {
		require.Equal(t, "string", listener.Properties[output].Type, output)
	}
	require.Equal(t, "array", listener.Properties["subnetIds"].Type)
}

// If this test fails because it is brittle, delete it.
func TestSchemaServesTheAWSDispatchComponent(t *testing.T) {
	schema := servedSchema(t)
	dispatch, ok := schema.Resources["envoy-infra:aws:Dispatch"]
	require.True(t, ok, "the schema lists envoy-infra:aws:Dispatch")
	require.True(t, dispatch.IsComponent)
	require.ElementsMatch(t, []string{"image", "natsUrl", "envoyUrl", "envoyApiTokenSecretArn"}, dispatch.RequiredInputs)
	for name, input := range dispatch.InputProperties {
		require.False(t, input.Secret, "%s is not a secret input", name)
	}
	for _, in := range []string{"listener", "tailnet", "existingDatabaseServer", "signIn", "broker", "privateDns"} {
		require.NotEmpty(t, dispatch.InputProperties[in].Ref, in)
	}
	require.Equal(t, "#/types/envoy-infra:aws:DispatchListener", dispatch.InputProperties["listener"].Ref)
	require.Equal(t, "string", dispatch.InputProperties["image"].Type)
	require.Equal(t, "boolean", dispatch.InputProperties["deletionProtection"].Type)
	require.Equal(t, "boolean", dispatch.InputProperties["ownReplyInbox"].Type)
	require.Equal(t, "array", dispatch.InputProperties["nativeNatsUrls"].Type)
	require.Equal(t, "string", dispatch.InputProperties["nativeNatsUrls"].Items.Type)
	for _, output := range []string{"url", "executionRoleArn", "taskSecurityGroupId", "databaseCredentialsSecretArn", "backupBucket"} {
		require.Equal(t, "string", dispatch.Properties[output].Type, output)
	}
	require.Equal(t, "array", dispatch.InputProperties["subnetIds"].Type)
	require.Equal(t, "string", dispatch.InputProperties["subnetIds"].Items.Type)
	require.False(t, dispatch.InputProperties["subnetIds"].Plain, "a generated SDK takes an output for the whole list")
	require.Equal(t, "array", dispatch.Properties["subnetIds"].Type)
	require.NotContains(t, dispatch.InputProperties, "censusReportOnly")
	require.NotContains(t, dispatch.Properties, "censusReport")
	awsEventStoreFields := []string{"url", "schemaUser", "schemaPasswordSecretArn", "readUser", "readPasswordSecretArn"}
	require.Equal(t, "#/types/envoy-infra:aws:DispatchEventStore", dispatch.InputProperties["eventStore"].Ref)
	require.NotContains(t, dispatch.RequiredInputs, "eventStore")
	eventStore := schema.Types["envoy-infra:aws:DispatchEventStore"]
	require.ElementsMatch(t, awsEventStoreFields, slices.Collect(maps.Keys(eventStore.Properties)))
	require.ElementsMatch(t, []string{"url", "schemaUser", "schemaPasswordSecretArn"}, eventStore.Required, "the read login is an optional pair")
	for _, field := range awsEventStoreFields {
		require.Equal(t, "string", eventStore.Properties[field].Type, field)
		require.False(t, eventStore.Properties[field].Plain, field)
		require.False(t, eventStore.Properties[field].Secret, "%s is no secret: the passwords stay in Secrets Manager", field)
	}
}

// If this test fails because it is brittle, delete it.
func TestSchemaServesTheAWSSecretsBrokerComponent(t *testing.T) {
	schema := servedSchema(t)
	broker, ok := schema.Resources["envoy-infra:aws:SecretsBroker"]
	require.True(t, ok, "the schema lists envoy-infra:aws:SecretsBroker")
	require.True(t, broker.IsComponent)
	require.ElementsMatch(t, []string{"image"}, broker.RequiredInputs)
	for name, input := range broker.InputProperties {
		require.False(t, input.Secret, "%s is not a secret input", name)
	}
	for in, ref := range map[string]string{
		"existingDatabase": "SecretsBrokerDatabase", "tailnet": "SecretsBrokerTailnet", "privateDns": "SecretsBrokerPrivateDns",
		"accessLogs": "SecretsBrokerAccessLogs", "keyUserAccessTag": "SecretsBrokerAccessTag",
	} {
		require.Equal(t, "#/types/envoy-infra:aws:"+ref, broker.InputProperties[in].Ref, in)
	}
	require.Equal(t, "string", broker.InputProperties["bootstrapSql"].Type)
	require.Equal(t, "string", broker.InputProperties["auroraMonitoringRolePath"].Type)
	require.Equal(t, "#/types/envoy-infra:core:BrokerExchange", broker.InputProperties["exchange"].Ref)
	require.Equal(t, "boolean", broker.InputProperties["retainRolesOnDelete"].Type)
	for _, output := range []string{"brokerUrl", "kmsKeyArn", "executionRoleArn", "taskRoleArn", "serviceName", "albListenerArn"} {
		require.Equal(t, "string", broker.Properties[output].Type, output)
	}
	require.Equal(t, "array", broker.InputProperties["subnetIds"].Type)
	require.Equal(t, "string", broker.InputProperties["subnetIds"].Items.Type)
	require.False(t, broker.InputProperties["subnetIds"].Plain, "a generated SDK takes an output for the whole list")
}

func TestSchemaServesTheAWSEventStoreComponent(t *testing.T) {
	store, ok := servedSchema(t).Resources["envoy-infra:aws:EventStore"]
	require.True(t, ok, "the schema lists envoy-infra:aws:EventStore")
	require.True(t, store.IsComponent)
	require.ElementsMatch(t, []string{"image", "readerImage", "natsUrls", "natsSeedSecretArn"}, store.RequiredInputs)
	for name, input := range store.InputProperties {
		require.False(t, input.Secret, "%s is not a secret input", name)
	}
	require.Equal(t, "#/types/envoy-infra:aws:TaskClient", store.InputProperties["clients"].Items.Ref)
	for _, login := range []string{"schema", "reader", "dispatchReader"} {
		require.True(t, store.Properties[login+"Password"].Secret, "%sPassword is a secret output", login)
		require.False(t, store.Properties[login+"PasswordSecretArn"].Secret, "%sPasswordSecretArn", login)
		require.Equal(t, "string", store.Properties[login+"User"].Type, login+"User")
	}
}

func TestConstructRefusesAFractionInEveryIntegerInput(t *testing.T) {
	var covered int
	for typ, component := range servedSchema(t).Resources {
		if !component.IsComponent {
			continue
		}
		for input, spec := range component.InputProperties {
			if spec.Type != "integer" {
				continue
			}
			covered++
			t.Run(typ+"/"+input, func(t *testing.T) {
				m := &pulumitest.Mocks{}
				_, err := pulumitest.Construct(t, m, typ, "example", map[string]pproperty.Value{input: pproperty.New(2.5)}, false, nil)
				require.EqualError(t, err, typ+" example: "+input+" 2.5 must be a whole number")
				require.Empty(t, m.Types())
			})
			t.Run(typ+"/"+input+"/a seed as the name", func(t *testing.T) {
				seed, _ := testnats.User(t)
				m := &pulumitest.Mocks{}
				_, err := pulumitest.Construct(t, m, typ, seed, map[string]pproperty.Value{input: pproperty.New(2.5)}, false, nil)
				require.ErrorContains(t, err, "nkey seed")
				require.NotContains(t, err.Error(), seed)
				require.Empty(t, m.Types())
			})
		}
	}
	require.GreaterOrEqual(t, covered, 20)
}
