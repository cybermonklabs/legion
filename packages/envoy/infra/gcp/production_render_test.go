package gcp_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/integration/fake"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource/plugin"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/propertyrpc"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	comProvider "github.com/pulumi/pulumi/sdk/v3/go/pulumi/provider"
	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const (
	prodRenderOutEnv     = "PRODUCTION_RENDER_OUT"
	prodRenderGolden     = "production-render.golden"
	prodRenderRegenerate = prodRenderOutEnv + "=$PWD/gcp/testdata/" + prodRenderGolden + " go test $(../scripts/nats-server-stamp.sh) ./gcp -run '^TestProductionRender$'"
)

const prodRenderConsumer = "urn:pulumi:s::p::"

const (
	prodRenderKeyDispatch    = "UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD"
	prodRenderKeyDaemon      = "UCYF4CJJNU55NFRALQXGPOAZRM5R5JBXI6OAZB2BHWJ4QTTB5XHFENDG"
	prodRenderKeyListener    = "UCKA5BQ7T62SA4THAXWQYT3TKRWD6SGKDXMPYZR2D7EQBYBTWA4RPYVW"
	prodRenderKeyMeasure     = "UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO"
	prodRenderKeyMove        = "UD466L6EBCM3YY5HEGHJANNTN4LSKTSUXTH7RILHCKEQMQHTBNLHJJXT"
	prodRenderKeySessions    = "UCNPQVMRWOOJWCD7XDVLH6MEOVFBMTV4LAQSKZYROSETYJVFAWDMNKVA"
	prodRenderKeyHubListener = "UBZEZDPQNFYMZ4J4XOLTB2IN5PBPZ6FZEGY55R623A4GPBPZLTQFKDYV"
)

var (
	prodRenderEnvoyImage     = "example.invalid/envoy@sha256:" + strings.Repeat("1", 64)
	prodRenderTailscaleImage = "example.invalid/tailscale:v1.0.0@sha256:" + strings.Repeat("2", 64)
	prodRenderProxyImage     = "example.invalid/cloud-sql-proxy:2.0.0@sha256:" + strings.Repeat("3", 64)
	prodRenderToolsImage     = "example.invalid/envoy@sha256:" + strings.Repeat("4", 64)
	prodRenderNatsImage      = "example.invalid/nats:2.0.0-alpine@sha256:" + strings.Repeat("5", 64)
	prodRenderReloaderImage  = "example.invalid/nats-server-config-reloader:0.1.0@sha256:" + strings.Repeat("6", 64)
	prodRenderExporterImage  = "example.invalid/prometheus-nats-exporter:0.1.0@sha256:" + strings.Repeat("7", 64)
	prodRenderHubEnvoyImage  = "example.invalid/envoy@sha256:" + strings.Repeat("8", 64)
)

const prodRenderKubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: example-cluster
  cluster:
    server: https://192.0.2.1
    certificate-authority-data: ZXhhbXBsZS1jYQ==
contexts:
- name: example-cluster
  context:
    cluster: example-cluster
    user: example-cluster
current-context: example-cluster
users:
- name: example-cluster
  user:
    exec:
      apiVersion: client.authentication.k8s.io/v1beta1
      command: gke-gcloud-auth-plugin
      provideClusterInfo: true
`

var (
	prodRenderMeasurePublish = []string{
		"$JS.API.INFO",
		"$JS.API.STREAM.NAMES",
		"$JS.API.STREAM.LIST",
		"$JS.API.STREAM.INFO.*",
		"$JS.API.CONSUMER.NAMES.*",
		"$JS.API.CONSUMER.LIST.*",
		"$JS.API.CONSUMER.INFO.*.*",
		"$JS.API.DIRECT.GET.KV_example_bucket.$KV.example_bucket.lease.>",
		"$JS.API.STREAM.CREATE.EXAMPLE_MEASURE",
		"$JS.API.STREAM.UPDATE.EXAMPLE_MEASURE",
		"$JS.API.STREAM.DELETE.EXAMPLE_MEASURE",
		"example-measure.>",
	}
	prodRenderMeasureSubscribe = []string{"_INBOX_example_measure.>"}
	prodRenderMoveSource       = []string{
		"$JS.API.INFO",
		"$JS.API.STREAM.NAMES",
		"$JS.API.STREAM.LIST",
		"$JS.API.STREAM.INFO.*",
		"$JS.API.STREAM.UPDATE.*",
		"$JS.API.STREAM.SNAPSHOT.*",
		"$JS.SNAPSHOT.ACK.>",
		"$JS.API.CONSUMER.NAMES.*",
		"$JS.API.CONSUMER.LIST.*",
		"$JS.API.CONSUMER.INFO.*.*",
	}
	prodRenderMoveDestination = []string{
		"$JS.API.INFO",
		"$JS.API.STREAM.NAMES",
		"$JS.API.STREAM.LIST",
		"$JS.API.STREAM.INFO.*",
		"$JS.API.STREAM.UPDATE.*",
		"$JS.API.STREAM.RESTORE.*",
		"$JS.SNAPSHOT.RESTORE.>",
		"$JS.API.STREAM.DELETE.*",
		"$JS.API.CONSUMER.NAMES.*",
		"$JS.API.CONSUMER.LIST.*",
		"$JS.API.CONSUMER.INFO.*.*",
	}
	prodRenderMoveSubscribe = []string{"_INBOX_example_move.>"}
)

type prodRenderShape struct {
	shape     string
	typ       string
	name      string
	parent    string
	inputs    map[string]property.Value
	providers map[tokens.Package]p.ProviderReference
	dependsOn []resource.URN
}

func prodRenderShapes() []prodRenderShape {
	withAudience := prodRenderDispatchInputs()
	withAudience["oidcAudience"] = prodRenderString("example-dispatch-audience")
	hubKey := prodRenderShape{
		shape: "clustered-hub-with-tailnet", typ: "envoy-infra:gcp:ClusteredNatsHub", name: "example-clustered-hub",
		inputs:    prodRenderClusteredTailnetInputs(),
		dependsOn: []resource.URN{prodRenderFromConsumer("kubernetes:batch/v1:Job", "example-cutover-switch")},
	}
	hubIdentity := hubKey
	hubIdentity.shape = "clustered-hub-with-tailnet-identity"
	hubIdentity.inputs = maps.Clone(hubKey.inputs)
	delete(hubIdentity.inputs, "tailnetAuthKey")
	hubIdentity.inputs["tailnetIdentity"] = prodRenderObject(map[string]property.Value{
		"clientId":             prodRenderString(clusteredTailnetClientID),
		"audience":             prodRenderString(clusteredTailnetAudience),
		"googleServiceAccount": prodRenderString(clusteredTailnetGoogleAccount),
	})
	dispatchKey := prodRenderDispatch("dispatch", prodRenderDispatchInputs())
	dispatchIdentity := dispatchKey
	dispatchIdentity.shape = "dispatch-with-tailnet-identity"
	dispatchIdentity.inputs = maps.Clone(dispatchKey.inputs)
	delete(dispatchIdentity.inputs, "tailnetAuthKey")
	dispatchIdentity.inputs["tailnetIdentity"] = prodRenderObject(map[string]property.Value{
		"clientId":             prodRenderString(dispatchTailnetClientID),
		"audience":             prodRenderString(dispatchTailnetAudience),
		"googleServiceAccount": prodRenderString(dispatchTailnetGoogleAccount),
	})
	return []prodRenderShape{
		dispatchKey,
		prodRenderDispatch("dispatch-with-oidc-audience", withAudience),
		{
			shape: "clustered-hub", typ: "envoy-infra:gcp:ClusteredNatsHub", name: "example-clustered-hub",
			inputs: prodRenderClusteredInputs(),
		},
		hubKey,
		{
			shape: "vm-hub", typ: "envoy-infra:gcp:NatsHub", name: "example-hub",
			inputs:    prodRenderVMHubInputs(),
			providers: map[tokens.Package]p.ProviderReference{"gcp": prodRenderProvider("gcp")},
			dependsOn: []resource.URN{prodRenderFromConsumer("gcp:secretmanager/secret:Secret", "example-nats-seed-example-hub")},
		},
		hubIdentity,
		dispatchIdentity,
	}
}

func prodRenderDispatch(shape string, inputs map[string]property.Value) prodRenderShape {
	return prodRenderShape{
		shape: shape, typ: "envoy-infra:gcp:Dispatch", name: "example-dispatch",
		inputs: inputs,
		providers: map[tokens.Package]p.ProviderReference{
			"gcp": prodRenderProvider("gcp"), "random": prodRenderProvider("random"), "tailscale": prodRenderProvider("tailscale"),
		},
		dependsOn: []resource.URN{
			prodRenderFromConsumer("kubernetes:batch/v1:Job", "example-dispatch-census"),
			prodRenderFromConsumer("kubernetes:secret-sync.gke.io/v1:SecretSync", "example-dispatch-github-app-key"),
			prodRenderFromConsumer("kubernetes:secret-sync.gke.io/v1:SecretSync", "example-dispatch-decision-key"),
		},
	}
}

func prodRenderDispatchInputs() map[string]property.Value {
	return map[string]property.Value{
		"region":         prodRenderString("us-central1"),
		"hostname":       prodRenderString("example-dispatch"),
		"namespace":      prodRenderString("example-dispatch"),
		"tailnetDnsName": prodRenderString("example-tailnet.ts.net"),
		"tags":           prodRenderStrings("tag:example-dispatch", "tag:example-dispatch-front-door"),
		"tailnetAuthKey": property.New("example-tailnet-auth-key").WithSecret(true).
			WithDependencies([]resource.URN{prodRenderFromConsumer("tailscale:index/tailnetKey:TailnetKey", "example-dispatch")}),
		"envoyImage":               prodRenderString(prodRenderEnvoyImage),
		"tailscaleImage":           prodRenderString(prodRenderTailscaleImage),
		"frontDoorToolsImage":      prodRenderString(prodRenderToolsImage),
		"cloudSqlProxyImage":       prodRenderString(prodRenderProxyImage),
		"replicas":                 prodRenderInt(1),
		"frontDoorReplicas":        prodRenderInt(2),
		"listenerReplicas":         prodRenderInt(1),
		"appPdbMinAvailable":       prodRenderInt(1),
		"frontDoorPdbMinAvailable": prodRenderInt(1),
		"listenerPdbMinAvailable":  prodRenderInt(1),
		"priorityClassName":        prodRenderString("example-shared-infra"),
		"natsUrl":                  prodRenderString("nats://example-hub.envoy.svc.cluster.local:4222"),
		"natsSeedSecret":           prodRenderString("projects/example-project/secrets/example-nats-seed-example-dispatch"),
		"natsInCluster":            property.New(true),
		"signInClientId":           prodRenderString("000000000000-example.apps.googleusercontent.com"),
		"signInClientSecret":       property.New("example-client-secret").WithSecret(true),
		"signInDomain":             prodRenderString("example.com"),
		"deletionProtection":       property.New(true),
		"databaseVersion":          prodRenderString("POSTGRES_18"),
		"databaseTier":             prodRenderString("db-custom-4-15360"),
		"databaseAvailabilityType": prodRenderString("REGIONAL"),
		"appCpu":                   prodRenderString("8"),
		"appMemory":                prodRenderString("12Gi"),
		"appEphemeralStorage":      prodRenderString("4Gi"),
		"proxyCpu":                 prodRenderString("250m"),
		"proxyMemory":              prodRenderString("512Mi"),
		"pprofPort":                prodRenderInt(6060),
		"existingNamespace":        property.New(true),
		"allowedNamespaces": prodRenderStrings("envoy", "example-legion", "example-batch-a", "example-batch-b",
			"example-batch-c", "example-sessions"),
		"agentSecretsUrl":           prodRenderString("https://example-secrets.example-tailnet.ts.net"),
		"agentSecretsAudience":      prodRenderString("example-secrets-audience"),
		"azureEmbedEndpoint":        prodRenderString("https://example-models.services.ai.azure.com/models"),
		"azureEmbedDeployment":      prodRenderString("example-embed"),
		"azureEmbedTokensPerMinute": prodRenderInt(500000),
		"azureTenantId":             prodRenderString("00000000-0000-4000-8000-000000000001"),
		"azureClientId":             prodRenderString("00000000-0000-4000-8000-000000000002"),
		"appId":                     prodRenderString("123456"),
		"appClientId":               prodRenderString("Iv23example0000000000"),
		"appPrivateKeySecretName":   prodRenderString("example-dispatch-github-app-key"),
		"appPrivateKeySecretKey":    prodRenderString("private-key.pem"),
	}
}

func prodRenderClusteredInputs() map[string]property.Value {
	return map[string]property.Value{
		"kubeconfig":        property.New(prodRenderKubeconfig).WithSecret(true),
		"namespace":         prodRenderString("envoy"),
		"name":              prodRenderString("example-nats"),
		"serviceName":       prodRenderString("example-nats"),
		"natsImage":         prodRenderString(prodRenderNatsImage),
		"reloaderImage":     prodRenderString(prodRenderReloaderImage),
		"exporterImage":     prodRenderString(prodRenderExporterImage),
		"priorityClassName": prodRenderString("example-shared-infra"),
		"clientNamespaces":  prodRenderStrings("envoy", "example-legion", "example-dispatch", "example-sessions"),
		"monitorNamespaces": prodRenderStrings("example-legion"),
		"streamMaxBytes":    prodRenderInt(40 << 30),
		"natsCpu":           prodRenderString("1"),
		"natsMemory":        prodRenderString("5Gi"),
		"users":             prodRenderUsers(prodRenderMoveDestination),
		"protectedConsumers": prodRenderObject(map[string]property.Value{
			"projects":           prodRenderStrings("INFRA"),
			"listenerMachineIds": prodRenderStrings("example-hub", "example-dispatch", "example-listener"),
		}),
		"sessionUser": prodRenderSessionUser(),
	}
}

func prodRenderClusteredTailnetInputs() map[string]property.Value {
	inputs := prodRenderClusteredInputs()
	inputs["tailnet"] = prodRenderObject(map[string]property.Value{
		"serviceName":    prodRenderString("example-hub"),
		"tailnetDnsName": prodRenderString("example-tailnet.ts.net"),
		"tags":           prodRenderStrings("tag:example-hub-host"),
		"replicas":       prodRenderInt(2),
		"tailscaleImage": prodRenderString(prodRenderTailscaleImage),
		"listener": prodRenderObject(map[string]property.Value{
			"image":          prodRenderString(prodRenderHubEnvoyImage),
			"machineId":      prodRenderString("example-hub"),
			"nkey":           prodRenderString(prodRenderKeyHubListener),
			"seedSecretName": prodRenderString("example-hub-listener-seed"),
			"seedSecretKey":  prodRenderString("nats-seed"),
			"cpu":            prodRenderString("500m"),
			"memory":         prodRenderString("1Gi"),
		}),
	})
	inputs["tailnetAuthKey"] = property.New("example-tailnet-auth-key").WithSecret(true).
		WithDependencies([]resource.URN{prodRenderFromConsumer("tailscale:index/tailnetKey:TailnetKey", "example-hub-host")})
	inputs["natsReplicas"] = prodRenderInt(3)
	return inputs
}

func prodRenderVMHubInputs() map[string]property.Value {
	return map[string]property.Value{
		"users": prodRenderUsers(prodRenderMoveSource),
		"protectedConsumers": prodRenderObject(map[string]property.Value{
			"projects":           prodRenderStrings("INFRA"),
			"listenerMachineIds": prodRenderStrings("example-hub", "example-dispatch", "example-listener"),
		}),
		"tailnetAuthKey": property.New("example-tailnet-auth-key").WithSecret(true).
			WithDependencies([]resource.URN{prodRenderFromConsumer("tailscale:index/tailnetKey:TailnetKey", "example-hub")}),
		"hostname":       prodRenderString("example-hub"),
		"tags":           prodRenderStrings("tag:example-hub"),
		"zone":           prodRenderString("us-central1-a"),
		"machineType":    prodRenderString("e2-standard-4"),
		"natsImage":      prodRenderString(prodRenderNatsImage),
		"tailscaleImage": prodRenderString(prodRenderTailscaleImage),
		"tailnetDnsName": prodRenderString("example-tailnet.ts.net"),
		"listener": prodRenderObject(map[string]property.Value{
			"image":      prodRenderString(prodRenderHubEnvoyImage),
			"seedSecret": prodRenderString("example-nats-seed-example-hub"),
			"nkey":       prodRenderString(prodRenderKeyHubListener),
		}),
		"sessionUser": prodRenderSessionUser(),
	}
}

func prodRenderUsers(move []string) property.Value {
	return property.New(property.NewArray([]property.Value{
		prodRenderObject(map[string]property.Value{
			"name": prodRenderString("example-dispatch"), "nkey": prodRenderString(prodRenderKeyDispatch),
			"dispatchMachineId": prodRenderString("example-dispatch"),
		}),
		prodRenderObject(map[string]property.Value{
			"name": prodRenderString("example-daemon"), "nkey": prodRenderString(prodRenderKeyDaemon),
			"daemon": property.New(true),
		}),
		prodRenderObject(map[string]property.Value{
			"name": prodRenderString("example-listener"), "nkey": prodRenderString(prodRenderKeyListener),
			"listenerMachineId": prodRenderString("example-listener"),
		}),
		prodRenderObject(map[string]property.Value{
			"name": prodRenderString("example-measure"), "nkey": prodRenderString(prodRenderKeyMeasure),
			"permissions": prodRenderPermissions(prodRenderMeasurePublish, prodRenderMeasureSubscribe),
		}),
		prodRenderObject(map[string]property.Value{
			"name": prodRenderString("example-move"), "nkey": prodRenderString(prodRenderKeyMove),
			"permissions": prodRenderPermissions(move, prodRenderMoveSubscribe),
		}),
	}))
}

func prodRenderSessionUser() property.Value {
	return prodRenderObject(map[string]property.Value{
		"name": prodRenderString("example-members"), "nkey": prodRenderString(prodRenderKeySessions),
	})
}

func prodRenderPermissions(publish, subscribe []string) property.Value {
	return prodRenderObject(map[string]property.Value{
		"publish":   prodRenderObject(map[string]property.Value{"allow": prodRenderStrings(publish...)}),
		"subscribe": prodRenderObject(map[string]property.Value{"allow": prodRenderStrings(subscribe...)}),
	})
}

func prodRenderString(s string) property.Value { return property.New(s) }

func prodRenderInt(n int) property.Value { return property.New(float64(n)) }

func prodRenderObject(fields map[string]property.Value) property.Value {
	return property.New(property.NewMap(fields))
}

func prodRenderStrings(values ...string) property.Value {
	array := make([]property.Value, len(values))
	for i, v := range values {
		array[i] = property.New(v)
	}
	return property.New(property.NewArray(array))
}

func prodRenderFromConsumer(typ, name string) resource.URN {
	return resource.URN(prodRenderConsumer + typ + "::" + name)
}

func prodRenderProvider(pkg string) p.ProviderReference {
	return p.ProviderReference{
		Urn: prodRenderFromConsumer("pulumi:providers:"+pkg, pkg+"-example"),
		ID:  resource.ID(pkg + "-example-id"),
	}
}

type prodRenderEngine struct {
	mocks   *pulumitest.Mocks
	mu      sync.Mutex
	invokes []pulumi.MockCallArgs
}

func newProdRenderEngine() *prodRenderEngine {
	e := &prodRenderEngine{}
	e.mocks = &pulumitest.Mocks{Computed: prodRenderComputed, CallResult: e.call}
	return e
}

func (e *prodRenderEngine) call(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
	e.mu.Lock()
	e.invokes = append(e.invokes, args)
	e.mu.Unlock()
	if args.Token == "gcp:organizations/getProject:getProject" {
		return resource.PropertyMap{
			"projectId": resource.NewProperty("example-project"),
			"number":    resource.NewProperty("123456789012"),
		}, nil
	}
	return args.Args, nil
}

func prodRenderComputed(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
	out := resource.PropertyMap{}
	switch args.TypeToken {
	case "gcp:serviceaccount/account:Account":
		if id, ok := args.Inputs["accountId"]; ok && id.IsString() {
			email := id.StringValue() + "@example-project.iam.gserviceaccount.com"
			out["email"] = resource.NewProperty(email)
			out["member"] = resource.NewProperty("serviceAccount:" + email)
		}
	case "gcp:compute/network:Network", "gcp:compute/healthCheck:HealthCheck":
		out["selfLink"] = resource.NewProperty(args.Name + "-self-link")
	case "gcp:compute/instanceTemplate:InstanceTemplate":
		out["selfLinkUnique"] = resource.NewProperty(args.Name + "-self-link-unique")
	case "gcp:compute/instanceGroupManager:InstanceGroupManager":
		out["name"] = resource.NewProperty(args.Name + "-group")
	case "gcp:container/cluster:Cluster":
		out["endpoint"] = resource.NewProperty("example-endpoint")
		out["masterAuth"] = resource.NewProperty(resource.PropertyMap{
			"clusterCaCertificate": resource.NewProperty("ZXhhbXBsZS1jYQ=="),
		})
		out["name"] = resource.NewProperty(args.Name)
	case "gcp:sql/databaseInstance:DatabaseInstance":
		out["connectionName"] = resource.NewProperty("example-project:us-central1:example-dispatch")
	case "random:index/randomPassword:RandomPassword":
		out["result"] = resource.NewProperty(args.Name + "-result")
	case dispatchVAPIDKeyType:
		out["base64"] = resource.MakeSecret(resource.NewProperty(dispatchVAPIDFixtureBase64))
	case "kubernetes:core/v1:Secret":
		out["metadata"] = resource.NewProperty(registeredMetadataWith(args, "resourceVersion", args.Name+"-resource-version"))
	case "kubernetes:core/v1:ServiceAccount":
		out["metadata"] = resource.NewProperty(registeredMetadataWith(args, "uid", mockServiceAccountUID(args.Name)))
	}
	return "", out
}

func prodRenderDocument(t *testing.T, shapes []prodRenderShape) []byte {
	t.Helper()
	components := make([]any, 0, len(shapes))
	for _, shape := range shapes {
		components = append(components, prodRenderComponent(t, shape))
	}
	return prodRenderEncode(t, map[string]any{"components": components})
}

func constructWithRenderMonitor(t *testing.T, mocks *pulumitest.Mocks, shape prodRenderShape) (p.ConstructResponse, error) {
	t.Helper()
	return newProdRenderConstructor(t, mocks, nil)(shape)
}

func newProdRenderConstructor(t *testing.T, mocks *pulumitest.Mocks,
	checkErrorHook func(context.Context, *pulumirpc.Callback, *pulumirpc.RegisterResourceRequest) error,
) func(prodRenderShape) (p.ConstructResponse, error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	envoyInfra, err := pulumitest.Provider()
	require.NoError(t, err, "provider.New")
	engineAddr, _, err := fake.StartEngineServer(ctx, fake.NewEngineServer())
	require.NoError(t, err, "serve the fake engine")
	host, err := comProvider.NewHostClient(engineAddr)
	require.NoError(t, err, "dial the fake engine")
	t.Cleanup(func() {
		if err := host.Close(); err != nil {
			t.Errorf("close the fake engine's client: %v", err)
		}
	})
	monitor := &prodRenderMonitor{
		ResourceMonitorServer: fake.NewResourceMonitorServer(mocks), mocks: mocks,
		errorHooks: make(map[string]*pulumirpc.Callback), checkErrorHook: checkErrorHook,
	}
	monitorAddr, _, err := fake.StartMonitorServer(ctx, monitor)
	require.NoError(t, err, "serve the monitor")
	server, err := p.RawServer("envoy-infra", "0.0.1", envoyInfra)(host)
	require.NoError(t, err, "serve the plugin")
	return func(shape prodRenderShape) (p.ConstructResponse, error) {
		providers := make(map[string]string, len(shape.providers))
		for pkg, ref := range shape.providers {
			providers[string(pkg)] = string(ref.Urn) + "::" + string(ref.ID)
		}
		dependencies := make([]string, len(shape.dependsOn))
		for i, urn := range shape.dependsOn {
			dependencies[i] = string(urn)
		}
		response, err := server.Construct(ctx, &pulumirpc.ConstructRequest{
			Project: "p", Stack: "s", Config: map[string]string{}, ConfigSecretKeys: []string{},
			Parallel: 1, MonitorEndpoint: monitorAddr, DryRun: mocks.Preview,
			Type: shape.typ, Name: shape.name, Parent: shape.parent, Inputs: propertyrpc.Marshal(property.NewMap(shape.inputs)),
			Providers: providers, Dependencies: dependencies, AcceptsOutputValues: true,
		})
		if err != nil {
			return p.ConstructResponse{}, err
		}
		state, err := propertyrpc.Unmarshal(response.GetState())
		if err != nil {
			return p.ConstructResponse{}, err
		}
		return p.ConstructResponse{Urn: resource.URN(response.GetUrn()), State: state}, nil
	}
}

type prodRenderMonitor struct {
	*fake.ResourceMonitorServer
	mocks          pulumi.MockResourceMonitor
	mu             sync.Mutex
	errorHooks     map[string]*pulumirpc.Callback
	checkErrorHook func(context.Context, *pulumirpc.Callback, *pulumirpc.RegisterResourceRequest) error
}

func (m *prodRenderMonitor) RegisterErrorHook(_ context.Context, req *pulumirpc.RegisterErrorHookRequest) (*emptypb.Empty, error) {
	m.mu.Lock()
	name := req.GetName()
	if _, exists := m.errorHooks[name]; exists {
		m.mu.Unlock()
		return nil, fmt.Errorf("error hook %q is already registered", name)
	}
	m.errorHooks[name] = req.GetCallback()
	m.mu.Unlock()
	return &emptypb.Empty{}, nil
}

func (m *prodRenderMonitor) RegisterResource(ctx context.Context, req *pulumirpc.RegisterResourceRequest) (*pulumirpc.RegisterResourceResponse, error) {
	for _, name := range req.GetHooks().GetOnError() {
		m.mu.Lock()
		callback := m.errorHooks[name]
		m.mu.Unlock()
		if callback == nil {
			return nil, fmt.Errorf("error hook %q was not registered", name)
		}
		if m.checkErrorHook != nil {
			if err := m.checkErrorHook(ctx, callback, req); err != nil {
				return nil, err
			}
		}
	}
	return m.ResourceMonitorServer.RegisterResource(ctx, req)
}

func (m *prodRenderMonitor) ReadResource(_ context.Context, in *pulumirpc.ReadResourceRequest) (*pulumirpc.ReadResourceResponse, error) {
	stateIn, err := plugin.UnmarshalProperties(in.GetProperties(), plugin.MarshalOptions{KeepSecrets: true, KeepResources: true})
	if err != nil {
		return nil, err
	}
	_, state, err := m.mocks.NewResource(pulumi.MockResourceArgs{
		TypeToken: in.GetType(), Name: in.GetName(), Inputs: stateIn, Provider: in.GetProvider(), ID: in.GetId(), ReadRPC: in,
	})
	if err != nil {
		return nil, err
	}
	stateOut, err := plugin.MarshalProperties(state, plugin.MarshalOptions{KeepSecrets: true, KeepResources: true})
	if err != nil {
		return nil, err
	}
	return &pulumirpc.ReadResourceResponse{
		Urn: prodRenderURN("stack", "project", in.GetParent(), in.GetType(), in.GetName()), Properties: stateOut,
	}, nil
}

func prodRenderComponent(t *testing.T, shape prodRenderShape) map[string]any {
	t.Helper()
	engine := newProdRenderEngine()
	response, err := constructWithRenderMonitor(t, engine.mocks, shape)
	require.NoError(t, err, "construct %s, %s %s", shape.shape, shape.typ, shape.name)
	registrations := engine.mocks.Registrations()
	require.NotEmpty(t, registrations, "construct %s registered nothing", shape.shape)

	var stack tokens.QName
	var project tokens.PackageName
	for _, r := range registrations {
		if parent := resource.URN(prodRenderParent(r)); parent != "" {
			stack, project = parent.Stack(), parent.Project()
			break
		}
	}
	require.NotEmpty(t, stack, "no registration of %s names a parent, so no URN can be named", shape.shape)

	type entry struct {
		urn, key string
		doc      map[string]any
	}
	entries := make([]entry, 0, len(registrations))
	for _, r := range registrations {
		urn, doc := prodRenderRegistration(t, stack, project, r)
		entries = append(entries, entry{urn: urn, key: prodRenderKey(t, doc), doc: doc})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].urn != entries[j].urn {
			return entries[i].urn < entries[j].urn
		}
		return entries[i].key < entries[j].key
	})
	rendered := make([]any, len(entries))
	for i, e := range entries {
		rendered[i] = e.doc
	}

	engine.mu.Lock()
	calls := slices.Clone(engine.invokes)
	engine.mu.Unlock()
	invokes := make([]map[string]any, 0, len(calls))
	for _, call := range calls {
		invokes = append(invokes, map[string]any{
			"token": call.Token, "provider": call.Provider, "args": prodRenderProperties(t, call.Args),
		})
	}
	sort.Slice(invokes, func(i, j int) bool { return prodRenderKey(t, invokes[i]) < prodRenderKey(t, invokes[j]) })

	return map[string]any{
		"shape":         shape.shape,
		"type":          shape.typ,
		"name":          shape.name,
		"constructUrn":  string(response.Urn),
		"state":         prodRenderProperties(t, resource.ToResourcePropertyMap(response.State)),
		"registrations": rendered,
		"invokes":       invokes,
	}
}

func prodRenderParent(r pulumitest.Registration) string {
	if r.RPC != nil {
		return r.RPC.GetParent()
	}
	if r.ReadRPC != nil {
		return r.ReadRPC.GetParent()
	}
	return ""
}

func prodRenderURN(stack tokens.QName, project tokens.PackageName, parent, typ, name string) string {
	parentType := tokens.Type("")
	if u := resource.URN(parent); u != "" && u.QualifiedType() != resource.RootStackType {
		parentType = u.QualifiedType()
	}
	return string(resource.NewURN(stack, project, parentType, tokens.Type(typ), name))
}

func prodRenderRegistration(t *testing.T, stack tokens.QName, project tokens.PackageName,
	r pulumitest.Registration,
) (string, map[string]any) {
	t.Helper()
	switch {
	case r.RPC != nil:
		request := proto.Clone(r.RPC).(*pulumirpc.RegisterResourceRequest)
		request.SourcePosition, request.StackTrace = nil, nil
		for _, callback := range request.GetTransforms() {
			callback.Target, callback.Token = "", ""
		}
		if request.GetType() == chartType {
			fields := request.GetObject().GetFields()
			if archive := fields["chart"].GetStringValue(); archive != "" {
				fields["chart"] = structpb.NewStringValue(filepath.Base(archive))
			}
		}
		slices.Sort(request.Dependencies)
		for _, deps := range request.GetPropertyDependencies() {
			slices.Sort(deps.Urns)
		}
		urn := prodRenderURN(stack, project, request.GetParent(), request.GetType(), request.GetName())
		return urn, map[string]any{"urn": urn, "register": prodRenderProto(t, request)}
	case r.ReadRPC != nil:
		request := proto.Clone(r.ReadRPC).(*pulumirpc.ReadResourceRequest)
		request.SourcePosition, request.StackTrace = nil, nil
		slices.Sort(request.Dependencies)
		urn := prodRenderURN(stack, project, request.GetParent(), request.GetType(), request.GetName())
		return urn, map[string]any{"urn": urn, "read": prodRenderProto(t, request)}
	}
	t.Fatalf("the registration of %s %s carries neither a register nor a read request", r.Type, r.Name)
	return "", nil
}

func prodRenderProperties(t *testing.T, m resource.PropertyMap) any {
	t.Helper()
	s, err := plugin.MarshalProperties(m, plugin.MarshalOptions{
		KeepUnknowns: true, KeepSecrets: true, KeepResources: true, KeepOutputValues: true,
	})
	require.NoError(t, err)
	return prodRenderProto(t, s)
}

func prodRenderProto(t *testing.T, m proto.Message) any {
	t.Helper()
	raw, err := protojson.MarshalOptions{Multiline: true, Indent: "  ", EmitUnpopulated: false}.Marshal(m)
	require.NoError(t, err)
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var v any
	require.NoError(t, decoder.Decode(&v))
	return prodRenderSplitLines(prodRenderHideSecrets(t, v))
}

const (
	prodRenderSecretSigKey   = "4dabf18193072939515e22adb298388d"
	prodRenderSecretSigValue = "1b47061264138c4ac30d75fd1eb44270"
)

func prodRenderHideSecrets(t *testing.T, v any) any {
	t.Helper()
	switch v := v.(type) {
	case []any:
		for i := range v {
			v[i] = prodRenderHideSecrets(t, v[i])
		}
		return v
	case map[string]any:
		if v[prodRenderSecretSigKey] == prodRenderSecretSigValue {
			if value, ok := v["value"]; ok {
				sum := sha256.Sum256([]byte(prodRenderKey(t, value)))
				v["value"] = "<secret sha256:" + hex.EncodeToString(sum[:]) + ">"
			}
			return v
		}
		for key, value := range v {
			v[key] = prodRenderHideSecrets(t, value)
		}
		return v
	}
	return v
}

func prodRenderSplitLines(v any) any {
	switch v := v.(type) {
	case string:
		if !strings.Contains(v, "\n") {
			return v
		}
		lines := strings.Split(v, "\n")
		out := make([]any, len(lines))
		for i, line := range lines {
			out[i] = line
		}
		return map[string]any{"$lines": out}
	case []any:
		for i := range v {
			v[i] = prodRenderSplitLines(v[i])
		}
		return v
	case map[string]any:
		for key, value := range v {
			v[key] = prodRenderSplitLines(value)
		}
		return v
	}
	return v
}

func prodRenderEncode(t *testing.T, v any) []byte {
	t.Helper()
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	require.NoError(t, encoder.Encode(v))
	return buf.Bytes()
}

func prodRenderKey(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

// If this test fails because it is brittle, delete it.
func TestProductionRender(t *testing.T) {
	t.Parallel()
	got := prodRenderDocument(t, prodRenderShapes())
	require.Equal(t, string(got), string(prodRenderDocument(t, prodRenderShapes())), "two renders in one process differ, so the render is not deterministic")
	if out := os.Getenv(prodRenderOutEnv); out != "" {
		require.NoError(t, os.WriteFile(out, got, 0o644))
		t.Logf("wrote the production render, %d bytes, to %s", len(got), out)
		return
	}
	golden := filepath.Join("testdata", prodRenderGolden)
	want, err := os.ReadFile(golden)
	require.NoError(t, err, "read the golden; run %s from packages/envoy/infra to write it", prodRenderRegenerate)
	if !prodRenderCompare(t, golden, want, got) {
		t.FailNow()
	}
}

func prodRenderCompare(t assert.TestingT, golden string, want, got []byte) bool {
	return assert.Equal(t, string(want), string(got), "production's render differs from %s; if the change is meant to move it, run %s from packages/envoy/infra and commit the golden it writes", golden, prodRenderRegenerate)
}

// Production runs the clustered hub with no nats-server feature flag, so js_ack_fc_v2 is off and a
// flow-control reply takes the first form. The VM hub stands in this render too, because the
// component is offered. No hub shape of the production render names
// feature_flags in an object key or a string, in any letter case, since nats-server reads its
// option keys in any letter case: neither a clustered hub's chart values, from which the chart
// renders nats.conf, nor the auth.conf they carry, which nats.conf includes, nor the VM hub's
// nats-server.conf sets one. The same walk reaches what it reads: each hub's authorization block,
// and each clustered hub's chart config.merge, whose $include of auth.conf a merged option would
// sit beside.
func TestProductionRenderSetsNoFeatureFlag(t *testing.T) {
	t.Parallel()
	var doc struct {
		Components []map[string]any `json:"components"`
	}
	require.NoError(t, json.Unmarshal(prodRenderDocument(t, prodRenderShapes()), &doc))
	var hubs []string
	for _, component := range doc.Components {
		typ, shape := component["type"].(string), component["shape"].(string)
		if typ != clusteredHubType && typ != hubType {
			continue
		}
		hubs = append(hubs, shape)
		t.Run(shape, func(t *testing.T) {
			texts := prodRenderTexts(nil, component)
			lines := make([]string, len(texts))
			for i, text := range texts {
				lines[i] = strings.TrimSpace(text)
			}
			require.Contains(t, lines, "authorization {", "the walk reaches no authorization block of %s", shape)
			if typ == clusteredHubType {
				require.Contains(t, texts, "$include", "the walk reaches no chart config.merge of %s", shape)
			}
			var flags []string
			for _, text := range texts {
				if strings.Contains(strings.ToLower(text), "feature_flags") {
					flags = append(flags, text)
				}
			}
			require.Empty(t, flags, "%s's render sets a nats-server feature flag", shape)
		})
	}
	require.Equal(t, []string{"clustered-hub", "clustered-hub-with-tailnet", "vm-hub", "clustered-hub-with-tailnet-identity"}, hubs)
}

func prodRenderTexts(texts []string, v any) []string {
	switch v := v.(type) {
	case string:
		return append(texts, v)
	case []any:
		for _, e := range v {
			texts = prodRenderTexts(texts, e)
		}
	case map[string]any:
		for key, value := range v {
			texts = prodRenderTexts(append(texts, key), value)
		}
	}
	return texts
}
