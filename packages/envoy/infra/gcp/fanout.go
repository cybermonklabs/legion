package gcp

import (
	"fmt"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
)

const fanoutType = "envoy-infra:gcp:Fanout"

const maxFanoutNameBytes = 52 - len(core.FanoutSuffix)

// FanoutArgs are the inputs of gcp:Fanout. Kubeconfig or GkeCluster names the cluster, as on
// gcp:ClusteredNatsHub, and NativeNatsUrls is empty where the servers of the log hold the mailboxes too.
type FanoutArgs struct {
	Kubeconfig        pulumi.StringInput          `pulumi:"kubeconfig,optional" provider:"secret"`
	GkeCluster        *ClusteredHubGkeClusterArgs `pulumi:"gkeCluster,optional"`
	Namespace         string                      `pulumi:"namespace"`
	Name              string                      `pulumi:"name"`
	Image             string                      `pulumi:"image"`
	NatsUrls          pulumi.StringArrayInput     `pulumi:"natsUrls"`
	NativeNatsUrls    pulumi.StringArrayInput     `pulumi:"nativeNatsUrls,optional"`
	NatsAudience      string                      `pulumi:"natsAudience"`
	InstructionsFrom  *string                     `pulumi:"instructionsFrom,optional"`
	QuietCopies       *int                        `pulumi:"quietCopies,optional"`
	SourceCheck       bool                        `pulumi:"sourceCheck,optional"`
	Replicas          *int                        `pulumi:"replicas,optional"`
	Cpu               *string                     `pulumi:"cpu,optional"`
	Memory            *string                     `pulumi:"memory,optional"`
	MetricsNamespaces []string                    `pulumi:"metricsNamespaces,optional"`
}

// Fanout is Envoy's fan-out on GKE. ServiceAccount is the account that the auth service has to admit
// for both of its logins, in the form of a BROKER_NATS_SERVICES entry.
type Fanout struct {
	pulumi.ResourceState
	ServiceAccount pulumi.StringOutput `pulumi:"serviceAccount"`
}

type fanoutSettings struct {
	core.FanoutWorkload
	release, namespace string
	natsAudience       string
	metricsNamespaces  []string
}

func fanoutSeededInput(args *FanoutArgs) (string, bool) {
	type field struct{ path, value string }
	fields := []field{
		{"namespace", args.Namespace}, {"name", args.Name}, {"image", args.Image}, {"natsAudience", args.NatsAudience},
	}
	for path, value := range map[string]*string{"instructionsFrom": args.InstructionsFrom, "cpu": args.Cpu, "memory": args.Memory} {
		if value != nil {
			fields = append(fields, field{path, *value})
		}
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

func newFanoutSettings(args *FanoutArgs) (fanoutSettings, error) {
	if input, ok := fanoutSeededInput(args); ok {
		return fanoutSettings{}, core.InputErrorf(seedInput(input), "%w", core.SeedRefusal(input))
	}
	if err := refuseCluster("fan-out", args.Kubeconfig, args.GkeCluster); err != nil {
		return fanoutSettings{}, err
	}
	if args.NatsUrls == nil {
		return fanoutSettings{}, core.InputErrorf("natsUrls", "natsUrls is required: fan-out reads the log from those NATS servers")
	}
	if len(args.Name) > maxFanoutNameBytes || !dns1035LabelRule.MatchString(args.Name) {
		return fanoutSettings{}, core.InputErrorf("name", "name %q must be a DNS-1035 label of at most %d bytes, a letter first: <name>%s must stay within the 52 bytes a Deployment's name may have",
			args.Name, maxFanoutNameBytes, core.FanoutSuffix)
	}
	if !dnsLabel(args.Namespace) {
		return fanoutSettings{}, core.InputErrorf("namespace", "namespace %q must be a DNS label", args.Namespace)
	}
	if !imageRule.MatchString(args.Image) {
		return fanoutSettings{}, core.InputErrorf("image", "image %q must be pinned by digest, as <name>@sha256:<64 lowercase hex digits>", args.Image)
	}
	if args.NatsAudience == "" {
		return fanoutSettings{}, core.InputErrorf("natsAudience", "natsAudience is empty: both logins of fan-out present a token of its ServiceAccount, minted for the audience of the auth service")
	}
	if err := checkNatsAudience("natsAudience", args.NatsAudience); err != nil {
		return fanoutSettings{}, err
	}
	if _, _, err := autopilotPodSize(autopilotPod{
		name:     "a replica",
		cpuInput: "cpu", memoryInput: "memory",
		cpu: args.Cpu, memory: args.Memory,
		defaultCPU: core.FanoutCPU, defaultMemory: core.FanoutMemory,
		memoryExamples: "8Gi or 8192Mi",
	}); err != nil {
		return fanoutSettings{}, err
	}
	workload, err := core.FanoutConfig{
		Name: args.Name, Image: args.Image, Replicas: args.Replicas, CPU: args.Cpu, Memory: args.Memory,
		InstructionsFrom: args.InstructionsFrom, QuietCopies: args.QuietCopies, SourceCheck: args.SourceCheck,
	}.Workload()
	if err != nil {
		return fanoutSettings{}, err
	}
	s := fanoutSettings{
		FanoutWorkload: workload, release: args.Name, namespace: args.Namespace, natsAudience: args.NatsAudience,
		metricsNamespaces: defaultClusteredHubMetricsNamespaces(),
	}
	if len(args.MetricsNamespaces) > 0 {
		s.metricsNamespaces = args.MetricsNamespaces
	}
	return s, checkNamespaces("metricsNamespaces", s.metricsNamespaces)
}

// NewFanout runs fan-out on a GKE cluster.
func NewFanout(ctx *pulumi.Context, name string, args *FanoutArgs, opts ...pulumi.ResourceOption) (*Fanout, error) {
	if bus.HoldsSeed(name) {
		return nil, fmt.Errorf("%s: %w", fanoutType, core.SeedRefusal("the component's name"))
	}
	s, err := newFanoutSettings(args)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", fanoutType, name, err)
	}
	comp := &Fanout{}
	if err := ctx.RegisterComponentResource(fanoutType, name, comp, opts...); err != nil {
		return nil, err
	}
	comp.ServiceAccount = pulumi.String("system:serviceaccount:" + s.namespace + ":" + s.Name).ToStringOutput()
	return comp, newFanoutKubernetes(ctx, comp, name, args, s)
}
