package pulumitest

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/integration/fake"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/propertyrpc"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	comProvider "github.com/pulumi/pulumi/sdk/v3/go/pulumi/provider"
	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"

	"github.com/cybermonklabs/legion/packages/envoy/infra/provider"
)

type Registration struct {
	Type, Name, ID string
	Inputs         resource.PropertyMap
	RPC            *pulumirpc.RegisterResourceRequest
	ReadRPC        *pulumirpc.ReadResourceRequest
}

type Mocks struct {
	Computed          func(args pulumi.MockResourceArgs) (id string, outputs resource.PropertyMap)
	RegistrationError func(args pulumi.MockResourceArgs) error
	CallResult        func(args pulumi.MockCallArgs) (resource.PropertyMap, error)
	Preview           bool
	ProviderVersions  map[string]string

	mu         sync.Mutex
	registered []Registration
}

func providerPackage(typ string) (string, bool) {
	return strings.CutPrefix(typ, "pulumi:providers:")
}

func (m *Mocks) NewResource(args pulumi.MockResourceArgs) (string, resource.PropertyMap, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.registered = append(m.registered, Registration{
		Type: args.TypeToken, Name: args.Name, ID: args.ID, Inputs: args.Inputs, RPC: args.RegisterRPC, ReadRPC: args.ReadRPC,
	})
	if m.RegistrationError != nil && args.RegisterRPC != nil {
		if err := m.RegistrationError(args); err != nil {
			return "", nil, err
		}
	}
	state := resource.PropertyMap{}
	for k, v := range args.Inputs {
		if !v.ContainsUnknowns() {
			state[k] = v
		}
	}
	if pkg, ok := providerPackage(args.TypeToken); ok {
		version, listed := m.ProviderVersions[pkg]
		if !listed {
			version = args.RegisterRPC.GetVersion()
		}
		if version != "" {
			state["version"] = resource.NewProperty(version)
		}
	}
	id := args.Name + "-id"
	if m.Computed != nil {
		computedID, outputs := m.Computed(args)
		if computedID != "" {
			id = computedID
		}
		for k, v := range outputs {
			state[k] = v
		}
	}
	if m.Preview && args.ReadRPC == nil {
		id = ""
	}
	return id, state, nil
}

func (m *Mocks) Call(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
	if args.Token == "pulumi:pulumi:getResource" && args.Args["urn"].IsString() &&
		resource.URN(args.Args["urn"].StringValue()).IsValid() {
		urn := resource.URN(args.Args["urn"].StringValue())
		if pkg, ok := providerPackage(string(urn.Type())); ok {
			if version, listed := m.ProviderVersions[pkg]; listed {
				state := resource.PropertyMap{}
				if version != "" {
					state["version"] = resource.NewProperty(version)
				}
				return resource.PropertyMap{"urn": args.Args["urn"], "state": resource.NewProperty(state)}, nil
			}
		}
	}
	if m.CallResult != nil {
		return m.CallResult(args)
	}
	return args.Args, nil
}

func (m *Mocks) one(t testing.TB, match func(Registration) bool, format string, args ...any) Registration {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	var found []Registration
	for _, r := range m.registered {
		if match(r) {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		t.Fatalf(format, append([]any{len(found)}, args...)...)
	}
	return found[0]
}

func (m *Mocks) One(t testing.TB, typ string) Registration {
	t.Helper()
	return m.one(t, func(r Registration) bool { return r.Type == typ }, "%d registrations of %s, want 1", typ)
}

func (m *Mocks) Named(t testing.TB, typ, name string) Registration {
	t.Helper()
	return m.one(t, func(r Registration) bool { return r.Type == typ && r.Name == name },
		"%d registrations of %s named %s, want 1", typ, name)
}

func (m *Mocks) Registrations() []Registration {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.registered)
}

func (m *Mocks) Types() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	types := make([]string, 0, len(m.registered))
	for _, r := range m.registered {
		types = append(types, r.Type)
	}
	return types
}

func (m *Mocks) Run(program pulumi.RunFunc) error {
	opts := []pulumi.RunOption{pulumi.WithMocks("p", "s", m)}
	if m.Preview {
		opts = append(opts, func(info *pulumi.RunInfo) { info.DryRun = true })
	}
	return pulumi.RunErr(program, opts...)
}

// Provider is the provider of envoy-infra, the same one at each call: like the plugin's own process,
// a test binary generates the provider's schema once.
var Provider = sync.OnceValues(provider.New)

// Engine answers as the engine of a Pulumi CLI whose version every component takes. The engine that it stands on
// does not know RequirePulumiVersion, as that of a CLI before 3.217.0.
type Engine struct{ *fake.EngineServer }

// NewEngine is an Engine with nothing logged yet.
func NewEngine() Engine { return Engine{fake.NewEngineServer()} }

// RequirePulumiVersion refuses no version.
func (Engine) RequirePulumiVersion(context.Context, *pulumirpc.RequirePulumiVersionRequest) (*pulumirpc.RequirePulumiVersionResponse, error) {
	return &pulumirpc.RequirePulumiVersionResponse{}, nil
}

// Construct has the plugin construct a component whose children m takes.
func Construct(t testing.TB, m *Mocks, typ, name string, inputs map[string]property.Value, dryRun bool,
	providers map[tokens.Package]p.ProviderReference, dependsOn ...resource.URN,
) (p.ConstructResponse, error) {
	t.Helper()
	return ConstructOn(t, NewEngine(), fake.NewResourceMonitorServer(m), typ, name, inputs, dryRun, providers, dependsOn...)
}

// ConstructOn is Construct on the engine and the monitor that it is given.
func ConstructOn(t testing.TB, engine pulumirpc.EngineServer, monitor pulumirpc.ResourceMonitorServer, typ, name string,
	inputs map[string]property.Value, dryRun bool, providers map[tokens.Package]p.ProviderReference, dependsOn ...resource.URN,
) (p.ConstructResponse, error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	served := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("serve %s: %v", what, err)
		}
	}
	prov, err := Provider()
	served("the plugin's provider", err)
	engineAddr, _, err := fake.StartEngineServer(ctx, engine)
	served("the engine", err)
	host, err := comProvider.NewHostClient(engineAddr)
	served("the engine's client", err)
	defer func() {
		if err := host.Close(); err != nil {
			t.Errorf("close the engine's client: %v", err)
		}
	}()
	monitorAddr, _, err := fake.StartMonitorServer(ctx, monitor)
	served("the monitor", err)
	server, err := p.RawServer("envoy-infra", "0.0.1", prov)(host)
	served("the plugin", err)
	given := make(map[string]string, len(providers))
	for pkg, ref := range providers {
		given[string(pkg)] = string(ref.Urn) + "::" + string(ref.ID)
	}
	dependencies := make([]string, len(dependsOn))
	for i, urn := range dependsOn {
		dependencies[i] = string(urn)
	}
	response, err := server.Construct(ctx, &pulumirpc.ConstructRequest{
		Project: "p", Stack: "s", Config: map[string]string{}, ConfigSecretKeys: []string{},
		DryRun: dryRun, Parallel: 1, MonitorEndpoint: monitorAddr,
		Type: typ, Name: name, Inputs: propertyrpc.Marshal(property.NewMap(inputs)),
		Providers: given, Dependencies: dependencies, AcceptsOutputValues: true,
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

func Plain(v resource.PropertyValue) (resource.PropertyValue, bool) {
	if v.IsSecret() {
		return v.SecretValue().Element, true
	}
	return v, false
}
