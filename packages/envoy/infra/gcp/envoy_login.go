package gcp

import (
	"fmt"
	"maps"
	"slices"

	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/internal/bus"
)

const envoyLoginType = "envoy-infra:gcp:EnvoyLogin"

const maxEnvoyLoginNameBytes = 52 - len(core.EnvoyLoginSuffix)

const (
	envoyLoginCPU    = "2"
	envoyLoginMemory = "2Gi"
)

// EnvoyLoginArgs are the inputs of gcp:EnvoyLogin. Kubeconfig or GkeCluster names the cluster, as on
// gcp:ClusteredNatsHub, and NativeNatsUrls is empty where the hub has one set of servers.
//
// AuthCallout is the hub's own input of that name, and LoginUser the entry of the hub's users that its
// serviceUser names: give both the same values as the hub. Exactly one of Cipher and SignInService is set.
// SecretName is a Secret that the operator makes, and the component never reads what is in it. Settings
// are the program's settings that no other input gives, each by its name. They have to hold the projects, the
// listeners, and the issuer and the audience by which the program checks the tokens of the cluster's accounts.
// ProgramRecords is required where they let in Dispatch.
type EnvoyLoginArgs struct {
	Kubeconfig        pulumi.StringInput            `pulumi:"kubeconfig,optional" provider:"secret"`
	GkeCluster        *ClusteredHubGkeClusterArgs   `pulumi:"gkeCluster,optional"`
	Namespace         string                        `pulumi:"namespace"`
	Name              string                        `pulumi:"name"`
	Image             string                        `pulumi:"image"`
	NatsUrls          pulumi.StringArrayInput       `pulumi:"natsUrls"`
	NativeNatsUrls    pulumi.StringArrayInput       `pulumi:"nativeNatsUrls,optional"`
	NatsAudience      string                        `pulumi:"natsAudience"`
	AuthCallout       nats.AuthCalloutArgs          `pulumi:"authCallout"`
	LoginUser         NATSUserArgs                  `pulumi:"loginUser"`
	Cipher            *EnvoyLoginCipherArgs         `pulumi:"cipher,optional"`
	SignInService     *EnvoyLoginSignInServiceArgs  `pulumi:"signInService,optional"`
	DatabaseId        string                        `pulumi:"databaseId,optional"`
	SecretName        string                        `pulumi:"secretName"`
	Settings          map[string]pulumi.StringInput `pulumi:"settings"`
	ProgramRecords    *EnvoyLoginProgramRecordsArgs `pulumi:"programRecords,optional"`
	RoutesNamespaces  []string                      `pulumi:"routesNamespaces,optional"`
	Replicas          *int                          `pulumi:"replicas,optional"`
	Cpu               *string                       `pulumi:"cpu,optional"`
	Memory            *string                       `pulumi:"memory,optional"`
	MetricsNamespaces []string                      `pulumi:"metricsNamespaces,optional"`
}

// EnvoyLoginCipherArgs is the broker that the program asks about tokens (core.EnvoyLoginCipher).
type EnvoyLoginCipherArgs struct {
	Url              string   `pulumi:"url"`
	PublicUrl        string   `pulumi:"publicUrl"`
	Audience         string   `pulumi:"audience"`
	ExchangeAudience string   `pulumi:"exchangeAudience"`
	Accounts         []string `pulumi:"accounts"`
}

// Annotate names the type in the schema.
func (c *EnvoyLoginCipherArgs) Annotate(a infer.Annotator) { a.SetToken("gcp", "EnvoyLoginCipher") }

// EnvoyLoginSignInServiceArgs is the service that answers about tokens where there is no Cipher.
type EnvoyLoginSignInServiceArgs struct {
	Url      string `pulumi:"url"`
	Audience string `pulumi:"audience"`
}

// Annotate names the type in the schema.
func (s *EnvoyLoginSignInServiceArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "EnvoyLoginSignInService")
}

// EnvoyLoginProgramRecordsArgs is the entry Key of a ConfigMap in the component's namespace. Its text is the
// file of the program records, which say what Dispatch and other programs may do at the hub.
//
// The component mounts it as a directory and not by subPath: the program reads a change of the records while it
// runs, and Kubernetes never renews a file that is mounted by subPath.
type EnvoyLoginProgramRecordsArgs struct {
	ConfigMapName string `pulumi:"configMapName"`
	Key           string `pulumi:"key"`
}

// Annotate names the type in the schema.
func (r *EnvoyLoginProgramRecordsArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "EnvoyLoginProgramRecords")
}

// EnvoyLogin is the login of the NATS hub, envoy-login, on GKE. ServiceAccount is the account with which
// it signs in at the hub and asks about tokens, and it follows from Namespace and Name alone.
type EnvoyLogin struct {
	pulumi.ResourceState
	ServiceAccount pulumi.StringOutput `pulumi:"serviceAccount"`
}

type envoyLoginSettings struct {
	core.EnvoyLoginWorkload
	release, namespace, secretName      string
	routesNamespaces, metricsNamespaces []string
	programRecords                      *EnvoyLoginProgramRecordsArgs
}

func (s envoyLoginSettings) account() string {
	return "system:serviceaccount:" + s.namespace + ":" + s.Name
}

func envoyLoginConfig(args *EnvoyLoginArgs) core.EnvoyLoginConfig {
	c := core.EnvoyLoginConfig{
		Name: args.Name, Image: args.Image, Replicas: args.Replicas, CPU: envoyLoginCPU, Memory: envoyLoginMemory,
		HubTokens:   core.EnvoyLoginHubTokens{Kubernetes: &core.EnvoyLoginKubernetesTokens{Audience: args.NatsAudience}},
		AuthCallout: *args.AuthCallout.Core(),
		LoginUser:   core.User{Name: args.LoginUser.Name, NKey: args.LoginUser.NKey},
		DatabaseID:  args.DatabaseId,
	}
	if args.Cpu != nil {
		c.CPU = *args.Cpu
	}
	if args.Memory != nil {
		c.Memory = *args.Memory
	}
	if s := args.Cipher; s != nil {
		c.Cipher = &core.EnvoyLoginCipher{URL: s.Url, PublicURL: s.PublicUrl, Audience: s.Audience, ExchangeAudience: s.ExchangeAudience, Accounts: s.Accounts}
	}
	if s := args.SignInService; s != nil {
		c.SignInService = &core.EnvoyLoginSignInService{URL: s.Url, Audience: s.Audience}
	}
	return c
}

func envoyLoginSeededInput(args *EnvoyLoginArgs) (string, bool) {
	type field struct{ path, value string }
	fields := []field{{"namespace", args.Namespace}, {"secretName", args.SecretName}}
	if r := args.ProgramRecords; r != nil {
		fields = append(fields, field{"programRecords.configMapName", r.ConfigMapName}, field{"programRecords.key", r.Key})
	}
	for i, namespace := range args.RoutesNamespaces {
		fields = append(fields, field{fmt.Sprintf("routesNamespaces[%d]", i), namespace})
	}
	for i, namespace := range args.MetricsNamespaces {
		fields = append(fields, field{fmt.Sprintf("metricsNamespaces[%d]", i), namespace})
	}
	for _, f := range fields {
		if bus.HoldsSeed(f.value) {
			return f.path, true
		}
	}
	return "", false
}

func newEnvoyLoginSettings(args *EnvoyLoginArgs) (envoyLoginSettings, error) {
	if input, ok := envoyLoginSeededInput(args); ok {
		return envoyLoginSettings{}, core.InputErrorf(seedInput(input), "%w", core.SeedRefusal(input))
	}
	if err := refuseCluster("the login", args.Kubeconfig, args.GkeCluster); err != nil {
		return envoyLoginSettings{}, err
	}
	workload, err := envoyLoginConfig(args).Workload()
	if err != nil {
		return envoyLoginSettings{}, err
	}
	if err := workload.CheckSettings(slices.Sorted(maps.Keys(args.Settings))); err != nil {
		return envoyLoginSettings{}, err
	}
	if args.NatsUrls == nil {
		return envoyLoginSettings{}, core.InputErrorf("natsUrls", "natsUrls is required: the login answers the sign-ins at those NATS servers")
	}
	if len(args.Name) > maxEnvoyLoginNameBytes || !dns1035LabelRule.MatchString(args.Name) {
		return envoyLoginSettings{}, core.InputErrorf("name", "name %q must be a DNS-1035 label of at most %d bytes, a letter first: <name>%s must stay within the 52 bytes a Deployment's name may have",
			args.Name, maxEnvoyLoginNameBytes, core.EnvoyLoginSuffix)
	}
	if !dnsLabel(args.Namespace) {
		return envoyLoginSettings{}, core.InputErrorf("namespace", "namespace %q must be a DNS label", args.Namespace)
	}
	if !imageRule.MatchString(args.Image) {
		return envoyLoginSettings{}, core.InputErrorf("image", "image %q must be pinned by digest, as <name>@sha256:<64 lowercase hex digits>", args.Image)
	}
	if !dnsSubdomain(args.SecretName) {
		return envoyLoginSettings{}, core.InputErrorf("secretName", "secretName %q must be the name of a Secret in the component's namespace", args.SecretName)
	}
	if r := args.ProgramRecords; r != nil {
		if !dnsSubdomain(r.ConfigMapName) {
			return envoyLoginSettings{}, core.InputErrorf("programRecords.configMapName", "programRecords.configMapName %q must be the name of a ConfigMap in the component's namespace", r.ConfigMapName)
		}
		if !isSecretKey(r.Key) {
			return envoyLoginSettings{}, core.InputErrorf("programRecords.key", "programRecords.key %q must be the name of an entry of a ConfigMap: letters, digits, \"-\", \"_\" and \".\"", r.Key)
		}
	}
	if _, _, err := autopilotPodSize(autopilotPod{
		name:     "a copy",
		cpuInput: "cpu", memoryInput: "memory",
		cpu: args.Cpu, memory: args.Memory,
		defaultCPU: envoyLoginCPU, defaultMemory: envoyLoginMemory,
		memoryExamples: "1Gi or 1024Mi",
	}); err != nil {
		return envoyLoginSettings{}, err
	}
	if args.Cipher != nil && len(args.RoutesNamespaces) == 0 {
		return envoyLoginSettings{}, core.InputErrorf("routesNamespaces", "routesNamespaces is required with cipher: without its namespace Cipher cannot ask for the path of a session")
	}
	if err := checkNamespaces("routesNamespaces", args.RoutesNamespaces); err != nil {
		return envoyLoginSettings{}, err
	}
	s := envoyLoginSettings{
		EnvoyLoginWorkload: workload, release: args.Name, namespace: args.Namespace, secretName: args.SecretName,
		routesNamespaces: args.RoutesNamespaces, metricsNamespaces: defaultClusteredHubMetricsNamespaces(),
		programRecords: args.ProgramRecords,
	}
	if len(args.MetricsNamespaces) > 0 {
		s.metricsNamespaces = args.MetricsNamespaces
	}
	return s, checkNamespaces("metricsNamespaces", s.metricsNamespaces)
}

// NewEnvoyLogin runs the login of the NATS hub on a GKE cluster.
func NewEnvoyLogin(ctx *pulumi.Context, name string, args *EnvoyLoginArgs, opts ...pulumi.ResourceOption) (*EnvoyLogin, error) {
	if bus.HoldsSeed(name) {
		return nil, fmt.Errorf("%s: %w", envoyLoginType, core.SeedRefusal("the component's name"))
	}
	s, err := newEnvoyLoginSettings(args)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", envoyLoginType, name, err)
	}
	comp := &EnvoyLogin{}
	if err := ctx.RegisterComponentResource(envoyLoginType, name, comp, opts...); err != nil {
		return nil, err
	}
	if warning := s.CutWarning(slices.Collect(maps.Keys(args.Settings)), args.NativeNatsUrls != nil); warning != "" {
		if err := ctx.Log.Warn(warning, &pulumi.LogArgs{Resource: comp}); err != nil {
			return nil, err
		}
	}
	comp.ServiceAccount = pulumi.String(s.account()).ToStringOutput()
	return comp, newEnvoyLoginKubernetes(ctx, comp, name, args, s)
}
